// Package ews implements the EWS SOAP protocol adapter.
package ews

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/fault"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

const (
	nsSoap11 = "http://schemas.xmlsoap.org/soap/envelope/"
	nsSoap12 = "http://www.w3.org/2003/05/soap-envelope"
	nsTypes  = "http://schemas.microsoft.com/exchange/services/2006/types"
	nsMsgs   = "http://schemas.microsoft.com/exchange/services/2006/messages"
)

type Server struct {
	cfg    *config.Store
	ms     *mailbox.Store
	id     *identity.Service
	sched  *scheduler.Scheduler
	obs    *metrics.Registry
	logger *slog.Logger

	mu   sync.Mutex
	ntlm map[string]ntlmEntry
	subs map[string]*subscription

	EventHeartbeat time.Duration
}

type ntlmEntry struct {
	state   *identity.NTLMState
	expires time.Time
}

type subscription struct {
	id      string
	email   string
	expires time.Time
	cancel  func()
}

func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		cfg: cfg, ms: ms, id: id, sched: sched, obs: obs, logger: logger,
		ntlm: make(map[string]ntlmEntry),
		subs: make(map[string]*subscription), EventHeartbeat: 15 * time.Second,
	}
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

type xmlNode struct {
	Name     string
	Attr     map[string]string
	Text     string
	Children []*xmlNode
}

func parseXML(data []byte) (*xmlNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var stack []*xmlNode
	var root *xmlNode
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xmlNode{Name: t.Name.Local, Attr: make(map[string]string)}
			for _, a := range t.Attr {
				n.Attr[a.Name.Local] = a.Value
			}
			if len(stack) > 0 {
				stack[len(stack)-1].Children = append(stack[len(stack)-1].Children, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
			}
		}
	}
	if root == nil {
		return nil, errors.New("empty xml")
	}
	return root, nil
}

func (n *xmlNode) child(name string) *xmlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if strings.EqualFold(c.Name, name) {
			return c
		}
	}
	return nil
}

func (n *xmlNode) childrenNamed(name string) []*xmlNode {
	if n == nil {
		return nil
	}
	var out []*xmlNode
	for _, c := range n.Children {
		if strings.EqualFold(c.Name, name) {
			out = append(out, c)
		}
	}
	return out
}

func (n *xmlNode) find(name string) *xmlNode {
	if n == nil {
		return nil
	}
	if strings.EqualFold(n.Name, name) {
		return n
	}
	for _, c := range n.Children {
		if got := c.find(name); got != nil {
			return got
		}
	}
	return nil
}

func (n *xmlNode) findAll(name string) []*xmlNode {
	if n == nil {
		return nil
	}
	var out []*xmlNode
	var walk func(*xmlNode)
	walk = func(cur *xmlNode) {
		if strings.EqualFold(cur.Name, name) {
			out = append(out, cur)
		}
		for _, c := range cur.Children {
			walk(c)
		}
	}
	walk(n)
	return out
}

func (n *xmlNode) text() string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.Text)
}

func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := s.cfg.Current()
	if r.URL.Path != cfg.Protocols.EWS.Path {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	soap12 := strings.Contains(r.Header.Get("Content-Type"), "soap+xml")
	email, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	user := s.ms.GetOrCreate(email)
	s.sched.Touch(email)
	fc := fault.ConnFromContext(r.Context())
	if fc != nil {
		fc.SetProfileGetter(func() config.Profile { return user.Profile() })
		if fc.CheckConnectReject() {
			s.hijackClose(w)
			return
		}
		fc.DelayConnectGreeting(r.Context())
		switch fc.BeforeCommand(r.Context()) {
		case fault.FaultConnection:
			if s.obs != nil {
				s.obs.IncCommand("ews", "error")
			}
			s.hijackClose(w)
			return
		case fault.FaultCommandError:
			if s.obs != nil {
				s.obs.IncCommand("ews", "injected_error")
			}
			s.writeErrorSOAP(w, r, soap12, cfg.Protocols.EWS.ExchangeVersion, "ErrorServerBusy", "injected command error")
			return
		}
	}
	root, err := parseXML(body)
	if err != nil {
		s.writeSOAP(w, r, soap12, http.StatusBadRequest, soapFault(soap12, "Client", "malformed XML"))
		return
	}
	envBody := root.child("Body")
	if envBody == nil || len(envBody.Children) == 0 {
		s.writeSOAP(w, r, soap12, http.StatusBadRequest, soapFault(soap12, "Client", "missing SOAP body"))
		return
	}
	actionNode := envBody.Children[0]
	action := actionNode.Name
	if h := r.Header.Get("SOAPAction"); h != "" {
		// Use the body element name when the header is a URL; otherwise header atom.
		if strings.Count(action, `"`) == 0 && action == "" {
			action = h
		}
	}
	if action == "GetEvents" {
		s.opGetEvents(w, r, actionNode, user, email, cfg)
		return
	}
	var response string
	switch action {
	case "GetFolder":
		response = s.opGetFolder(actionNode, user)
	case "FindFolder":
		response = s.opFindFolder(actionNode, user)
	case "GetItem":
		s.writeGetItemResponse(w, r, actionNode, user, soap12, cfg, fc)
		if s.obs != nil {
			s.obs.IncCommand("ews", "ok")
		}
		return
	case "FindItem":
		response = s.opFindItem(actionNode, user)
	case "GetAttachment":
		s.writeGetAttachmentResponse(w, r, actionNode, user, soap12, cfg, fc)
		if s.obs != nil {
			s.obs.IncCommand("ews", "ok")
		}
		return
	case "GetPasswordExpirationDate":
		response = fmt.Sprintf(`<m:GetPasswordExpirationDateResponse><m:PasswordExpirationDate>%s</m:PasswordExpirationDate></m:GetPasswordExpirationDateResponse>`, time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339))
	case "SyncFolderHierarchy":
		response = s.opSyncFolderHierarchy(actionNode, user)
	case "SyncFolderItems":
		response = s.opSyncFolderItems(actionNode, user)
	case "Subscribe":
		response = s.opSubscribe(actionNode, user, email)
	case "Unsubscribe":
		response = s.opUnsubscribe(actionNode, email)
	case "CreateFolder", "UpdateFolder", "DeleteFolder":
		response = s.opFolderWrite(action, actionNode, user)
	case "CreateItem", "UpdateItem", "MoveItem", "CopyItem", "DeleteItem":
		response = s.opItemWrite(action, actionNode, user)
	default:
		s.writeSOAP(w, r, soap12, http.StatusBadRequest, soapFault(soap12, "Client", fmt.Sprintf("unsupported action %q", action)))
		return
	}
	if s.obs != nil {
		s.obs.IncCommand("ews", "ok")
	}
	s.writeSOAP(w, r, soap12, http.StatusOK, soapEnvelope(soap12, cfg.Protocols.EWS.ExchangeVersion, response))
}

func (s *Server) writeErrorSOAP(w http.ResponseWriter, r *http.Request, soap12 bool, version, code, msg string) {
	inner := fmt.Sprintf(`<m:ResponseMessages><m:ErrorResponseMessage ResponseClass="Error"><m:MessageText>%s</m:MessageText><m:ResponseCode>%s</m:ResponseCode></m:ErrorResponseMessage></m:ResponseMessages>`, esc(msg), esc(code))
	s.writeSOAP(w, r, soap12, http.StatusOK, soapEnvelope(soap12, version, inner))
}

func (s *Server) writeSOAP(w http.ResponseWriter, r *http.Request, soap12 bool, status int, body string) {
	if soap12 {
		w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func soapEnvelopeParts(soap12 bool, version string) (string, string) {
	ns, prefix := nsSoap11, "s"
	if soap12 {
		ns = nsSoap12
	}
	open := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><%s:Envelope xmlns:%s="%s" xmlns:h="%s" xmlns:m="%s" xmlns:t="%s"><%s:Header><h:ServerVersionInfo MajorVersion="15" MinorVersion="1" MajorBuildNumber="0" MinorBuildNumber="0" Version="%s"/></%s:Header><%s:Body>`,
		prefix, prefix, ns, nsTypes, nsMsgs, nsTypes, prefix, esc(version), prefix, prefix)
	closeTag := fmt.Sprintf(`</%s:Body></%s:Envelope>`, prefix, prefix)
	return open, closeTag
}

func soapEnvelope(soap12 bool, version, body string) string {
	open, closeTag := soapEnvelopeParts(soap12, version)
	return open + body + closeTag
}

func soapFault(soap12 bool, code, message string) string {
	if soap12 {
		return fmt.Sprintf(`<s:Envelope xmlns:s="%s"><s:Body><s:Fault><s:Code><s:Value>s:%s</s:Value></s:Code><s:Reason><s:Text xml:lang="en">%s</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`, nsSoap12, esc(code), esc(message))
	}
	return fmt.Sprintf(`<s:Envelope xmlns:s="%s"><s:Body><s:Fault><faultcode>s:%s</faultcode><faultstring>%s</faultstring></s:Fault></s:Body></s:Envelope>`, nsSoap11, esc(code), esc(message))
}

func (s *Server) hijackClose(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	connectKey := r.RemoteAddr
	if auth == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="EWS", NTLM`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return "", false
	}
	switch {
	case strings.HasPrefix(strings.ToLower(auth), "basic "):
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[6:]))
		if err != nil {
			s.unauthorized(w)
			return "", false
		}
		parts := strings.SplitN(string(raw), ":", 2)
		if len(parts) != 2 {
			s.unauthorized(w)
			return "", false
		}
		ident, err := s.id.AuthenticatePassword(parts[0], parts[1])
		if err != nil {
			s.unauthorized(w)
			return "", false
		}
		return ident.Email, true
	case strings.HasPrefix(strings.ToLower(auth), "bearer "):
		ident, err := s.id.AuthenticateToken(strings.TrimSpace(auth[7:]), "")
		if err != nil {
			s.unauthorized(w)
			return "", false
		}
		return ident.Email, true
	case strings.HasPrefix(strings.ToLower(auth), "ntlm "):
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[5:]))
		if err != nil || len(raw) < 12 {
			s.unauthorized(w)
			return "", false
		}
		msgType := uint32(raw[8]) | uint32(raw[9])<<8 | uint32(raw[10])<<16 | uint32(raw[11])<<24
		switch msgType {
		case 1:
			state, challenge, err := s.id.StartNTLM(raw)
			if err != nil {
				s.unauthorized(w)
				return "", false
			}
			now := time.Now()
			s.mu.Lock()
			for key, ent := range s.ntlm {
				if now.After(ent.expires) {
					delete(s.ntlm, key)
				}
			}
			if len(s.ntlm) >= 1024 {
				// Bound memory from abandoned NTLM handshakes.
				for key := range s.ntlm {
					delete(s.ntlm, key)
					break
				}
			}
			s.ntlm[connectKey] = ntlmEntry{state: state, expires: now.Add(time.Minute)}
			s.mu.Unlock()
			w.Header().Set("WWW-Authenticate", "NTLM "+base64.StdEncoding.EncodeToString(challenge))
			http.Error(w, "NTLM challenge", http.StatusUnauthorized)
			return "", false
		case 3:
			s.mu.Lock()
			ent, ok := s.ntlm[connectKey]
			delete(s.ntlm, connectKey)
			s.mu.Unlock()
			if !ok || time.Now().After(ent.expires) {
				s.unauthorized(w)
				return "", false
			}
			ident, err := s.id.FinishNTLM(ent.state, raw)
			if err != nil {
				s.unauthorized(w)
				return "", false
			}
			return ident.Email, true
		default:
			s.unauthorized(w)
			return "", false
		}
	default:
		s.unauthorized(w)
		return "", false
	}
}

func (s *Server) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="EWS", NTLM`)
	http.Error(w, "authentication failed", http.StatusUnauthorized)
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func encItemID(folderID string, id mailbox.MessageID) string {
	return base64.RawURLEncoding.EncodeToString([]byte("m|" + folderID + "|" + strconv.FormatUint(uint64(id), 10)))
}

func decItemID(s string) (string, mailbox.MessageID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", 0, err
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 || parts[0] != "m" {
		return "", 0, errors.New("invalid item id")
	}
	id, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return "", 0, err
	}
	return parts[1], mailbox.MessageID(id), nil
}

func encAttID(msgID mailbox.MessageID, attID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte("a|" + strconv.FormatUint(uint64(msgID), 10) + "|" + attID))
}

func decAttID(s string) (mailbox.MessageID, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, "", err
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 || parts[0] != "a" {
		return 0, "", errors.New("invalid attachment id")
	}
	id, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, "", err
	}
	return mailbox.MessageID(id), parts[2], nil
}

var _ = fmt.Sprintf
