// Package graph implements the Microsoft Graph mail v1.0 style REST adapter.
package graph

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/fault"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

type Server struct {
	cfg    *config.Store
	ms     *mailbox.Store
	id     *identity.Service
	sched  *scheduler.Scheduler
	obs    *metrics.Registry
	logger *slog.Logger
}

func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{cfg: cfg, ms: ms, id: id, sched: sched, obs: obs, logger: logger}
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

type graphQuery struct {
	filter     *filterNode
	selectF    []string
	top        int
	skip       int
	count      bool
	order      []orderSpec
	deltaToken string
	skipToken  string
}

type orderSpec struct {
	field string
	desc  bool
}

func parseQuery(v url.Values) (*graphQuery, error) {
	allowed := map[string]bool{"$filter": true, "$select": true, "$top": true, "$skip": true, "$count": true, "$orderby": true, "$deltatoken": true, "$skiptoken": true}
	for k := range v {
		if strings.HasPrefix(k, "$") && !allowed[k] {
			return nil, fmt.Errorf("unsupported query option %s", k)
		}
	}
	q := &graphQuery{top: 10}
	if s := v.Get("$filter"); s != "" {
		f, err := parseFilter(s)
		if err != nil {
			return nil, err
		}
		q.filter = f
	}
	if s := v.Get("$select"); s != "" {
		for _, f := range strings.Split(s, ",") {
			f = strings.TrimSpace(f)
			if f != "" {
				q.selectF = append(q.selectF, f)
			}
		}
	}
	if s := v.Get("$top"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			return nil, errors.New("$top must be between 1 and 1000")
		}
		q.top = n
	}
	if s := v.Get("$skip"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, errors.New("$skip must be >= 0")
		}
		q.skip = n
	}
	if s := v.Get("$count"); s != "" {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, errors.New("invalid $count")
		}
		q.count = b
	}
	if s := v.Get("$orderby"); s != "" {
		for _, part := range strings.Split(s, ",") {
			fields := strings.Fields(strings.TrimSpace(part))
			if len(fields) == 0 {
				continue
			}
			spec := orderSpec{field: fields[0]}
			if len(fields) > 1 {
				switch strings.ToLower(fields[1]) {
				case "asc":
				case "desc":
					spec.desc = true
				default:
					return nil, errors.New("invalid $orderby direction")
				}
			}
			switch spec.field {
			case "receivedDateTime", "createdDateTime", "sentDateTime":
			default:
				return nil, fmt.Errorf("unsupported $orderby field %s", spec.field)
			}
			q.order = append(q.order, spec)
		}
	}
	q.deltaToken = v.Get("$deltatoken")
	q.skipToken = v.Get("$skiptoken")
	return q, nil
}

func validateSelect(fields []string, allowed map[string]bool) error {
	for _, f := range fields {
		if !allowed[f] {
			return fmt.Errorf("unsupported $select field %s", f)
		}
	}
	return nil
}

func project(m map[string]any, fields []string) map[string]any {
	if len(fields) == 0 {
		return m
	}
	out := map[string]any{"id": m["id"]}
	for _, f := range fields {
		if v, ok := m[f]; ok {
			out[f] = v
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

func hijackClose(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Current()
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token") && r.Method == http.MethodPost {
		s.handleToken(w, r)
		return
	}
	base := strings.TrimRight(cfg.Protocols.Graph.BasePath, "/")
	if base == "" {
		base = "/v1.0"
	}
	if !strings.HasPrefix(r.URL.Path, base+"/") && r.URL.Path != base {
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "resource not found")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, base)
	if rel == "" {
		rel = "/"
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		writeError(w, http.StatusUnauthorized, "InvalidAuthenticationToken", "missing bearer token")
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	ident, err := s.id.AuthenticateToken(token, "")
	if err != nil {
		writeError(w, http.StatusUnauthorized, "InvalidAuthenticationToken", "invalid or expired token")
		return
	}
	user := s.ms.GetOrCreate(ident.Email)
	s.sched.Touch(ident.Email)
	fc := fault.ConnFromContext(r.Context())
	if fc != nil {
		fc.SetProfileGetter(func() config.Profile { return user.Profile() })
		if fc.CheckConnectReject() {
			hijackClose(w)
			return
		}
		fc.DelayConnectGreeting(r.Context())
		switch fc.BeforeCommand(r.Context()) {
		case fault.FaultConnection:
			if s.obs != nil {
				s.obs.IncCommand("graph", "error")
			}
			hijackClose(w)
			return
		case fault.FaultCommandError:
			if s.obs != nil {
				s.obs.IncCommand("graph", "injected_error")
			}
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "TooManyRequests", "injected command error")
			return
		}
		w = fault.NewResponseWriter(w, fc, r.Context())
	}

	if rel == "/$batch" && r.Method == http.MethodPost {
		s.handleBatch(w, r)
		if s.obs != nil {
			s.obs.IncCommand("graph", "ok")
		}
		return
	}
	q, err := parseQuery(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	segs := splitPath(rel)
	var targetEmail string
	if len(segs) >= 1 && (segs[0] == "me" || segs[0] == "users") {
		if segs[0] == "me" {
			targetEmail = ident.Email
			segs = segs[1:]
		} else {
			if len(segs) < 2 {
				writeError(w, http.StatusBadRequest, "InvalidRequest", "missing user id")
				return
			}
			targetEmail = identity.NormalizeEmail(segs[1])
			if targetEmail != ident.Email {
				writeError(w, http.StatusForbidden, "AccessDenied", "access denied")
				return
			}
			segs = segs[2:]
		}
	} else {
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "resource not found")
		return
	}
	if len(segs) == 0 {
		if s.obs != nil {
			s.obs.IncCommand("graph", "ok")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": ident.Email, "displayName": ident.Email, "mail": ident.Email, "userPrincipalName": ident.Email,
		})
		return
	}
	switch segs[0] {
	case "mailFolders":
		s.handleFolders(w, r, user, segs[1:], q, fc)
	case "messages":
		s.handleMessages(w, r, user, segs[1:], q, fc)
	default:
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "resource not found")
		return
	}
	if s.obs != nil {
		s.obs.IncCommand("graph", "ok")
	}
}

func splitPath(rel string) []string {
	trimmed := strings.Trim(rel, "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid JSON")
		return false
	}
	return true
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "invalid_request", "error_description": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "form parse error"})
		return
	}
	resp, err := s.id.Token(identity.TokenRequest{
		GrantType: r.Form.Get("grant_type"), ClientID: r.Form.Get("client_id"), ClientSecret: r.Form.Get("client_secret"),
		Username: r.Form.Get("username"), Password: r.Form.Get("password"), RefreshToken: r.Form.Get("refresh_token"),
	})
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		switch {
		case errors.Is(err, identity.ErrInvalidCredentials):
			status, code = http.StatusUnauthorized, "invalid_client"
		case errors.Is(err, identity.ErrInvalidToken):
			status, code = http.StatusUnauthorized, "invalid_grant"
		case errors.Is(err, identity.ErrUnsupportedGrant):
			status, code = http.StatusBadRequest, "unsupported_grant_type"
		}
		writeJSON(w, status, map[string]any{"error": code, "error_description": err.Error()})
		return
	}
	out := map[string]any{"token_type": resp.TokenType, "expires_in": resp.ExpiresIn, "access_token": resp.AccessToken}
	if resp.RefreshToken != "" {
		out["refresh_token"] = resp.RefreshToken
	}
	writeJSON(w, http.StatusOK, out)
}

func graphDisplayName(f mailbox.Folder) string {
	switch f.Kind {
	case mailbox.FolderInbox:
		return "Inbox"
	case mailbox.FolderSent:
		return "Sent Items"
	case mailbox.FolderDrafts:
		return "Drafts"
	case mailbox.FolderJunk:
		return "Junk Email"
	case mailbox.FolderTrash:
		return "Deleted Items"
	default:
		return f.Name
	}
}

func wellKnownName(f mailbox.Folder) string {
	switch f.Kind {
	case mailbox.FolderInbox:
		return "inbox"
	case mailbox.FolderSent:
		return "sentitems"
	case mailbox.FolderDrafts:
		return "drafts"
	case mailbox.FolderJunk:
		return "junkemail"
	case mailbox.FolderTrash:
		return "deleteditems"
	default:
		return ""
	}
}

func folderDTO(user *mailbox.User, f mailbox.Folder) map[string]any {
	counts, _ := user.Counts(f.ID)
	children := 0
	for _, other := range user.Folders() {
		if other.ParentID == f.ID {
			children++
		}
	}
	dto := map[string]any{
		"id": f.ID, "displayName": graphDisplayName(f), "parentFolderId": f.ParentID,
		"childFolderCount": children, "totalItemCount": counts.Messages, "unreadItemCount": counts.Unseen,
	}
	if wk := wellKnownName(f); wk != "" {
		dto["wellKnownFolderName"] = wk
	}
	return dto
}

func resolveFolder(user *mailbox.User, id string) (mailbox.Folder, bool) {
	if f, ok := user.Folder(id); ok {
		return f, true
	}
	switch strings.ToLower(id) {
	case "inbox":
		return user.StandardFolder(mailbox.FolderInbox)
	case "sentitems":
		return user.StandardFolder(mailbox.FolderSent)
	case "drafts":
		return user.StandardFolder(mailbox.FolderDrafts)
	case "junkemail":
		return user.StandardFolder(mailbox.FolderJunk)
	case "deleteditems":
		return user.StandardFolder(mailbox.FolderTrash)
	}
	return mailbox.Folder{}, false
}

func encMsgID(folderID string, id mailbox.MessageID) string {
	return base64.RawURLEncoding.EncodeToString([]byte("m|" + folderID + "|" + strconv.FormatUint(uint64(id), 10)))
}

func decMsgID(s string) (string, mailbox.MessageID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", 0, err
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 || parts[0] != "m" {
		return "", 0, errors.New("invalid id")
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

func validHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\r' || c == '\n' || c == 0 || c == 0x7f || (c < 0x20 && c != '\t') {
			return false
		}
	}
	return true
}

func partText(content messagegen.Message, contentType string) string {
	if content == nil {
		return ""
	}
	root := content.Structure()
	var found *messagegen.Part
	var walk func(*messagegen.Part)
	walk = func(p *messagegen.Part) {
		if found != nil || p == nil {
			return
		}
		if strings.HasPrefix(strings.ToLower(p.ContentType), contentType) && p.BodyLen > 0 {
			found = p
			return
		}
		for _, c := range p.Children {
			walk(c)
		}
	}
	walk(root)
	if found == nil {
		return ""
	}
	buf := make([]byte, found.BodyLen)
	_, _ = content.ReadAt(buf, found.BodyStart)
	return strings.TrimSpace(string(buf))
}

func messageDTO(meta mailbox.MessageMeta, content messagegen.Message) map[string]any {
	date := meta.InternalDate.UTC().Format(time.RFC3339)
	sent := meta.Envelope.Date.UTC().Format(time.RFC3339)
	mailboxAddr := func(addr string) map[string]any {
		return map[string]any{"emailAddress": map[string]any{"address": addr, "name": addr}}
	}
	plain := partText(content, "text/plain")
	preview := content.Preview()
	if len(preview) > 255 {
		preview = preview[:255]
	}
	headers := []map[string]any{
		{"name": "Subject", "value": meta.Envelope.Subject},
		{"name": "From", "value": meta.Envelope.From},
		{"name": "To", "value": meta.Envelope.To},
		{"name": "Date", "value": meta.Envelope.Date.UTC().Format(time.RFC1123Z)},
		{"name": "Message-ID", "value": "<" + meta.Envelope.MessageID + ">"},
	}
	body := map[string]any{"contentType": "text", "content": plain}
	return map[string]any{
		"id": encMsgID(meta.FolderID, meta.ID), "createdDateTime": date, "lastModifiedDateTime": date,
		"receivedDateTime": date, "sentDateTime": sent, "subject": meta.Envelope.Subject,
		"bodyPreview": preview, "importance": "normal",
		"isRead": meta.Flags&mailbox.FlagSeen != 0, "isDraft": meta.Flags&mailbox.FlagDraft != 0,
		"hasAttachments": meta.HasAttachments,
		"sender":         mailboxAddr(meta.Envelope.From), "from": mailboxAddr(meta.Envelope.From),
		"toRecipients": []any{mailboxAddr(meta.Envelope.To)}, "ccRecipients": []any{}, "bccRecipients": []any{}, "replyTo": []any{},
		"internetMessageId": "<" + meta.Envelope.MessageID + ">", "internetMessageHeaders": headers,
		"body": body, "uniqueBody": map[string]any{"contentType": "text", "content": plain},
	}
}

type msgEntry struct {
	meta    mailbox.MessageMeta
	content messagegen.Message
}

func collectMessages(user *mailbox.User, folderID string, q *graphQuery) ([]msgEntry, error) {
	var entries []msgEntry
	var folders []mailbox.Folder
	if folderID != "" {
		f, ok := resolveFolder(user, folderID)
		if !ok {
			return nil, errors.New("folder not found")
		}
		folders = []mailbox.Folder{f}
	} else {
		folders = user.Folders()
	}
	for _, f := range folders {
		err := user.Iterate(f.ID, func(m mailbox.MessageMeta) bool {
			meta, content, err := user.MessageByID(m.ID)
			if err != nil {
				return true
			}
			if q != nil && q.filter != nil && !q.filter.match(msgView{meta: meta, content: content}) {
				return true
			}
			entries = append(entries, msgEntry{meta: meta, content: content})
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if len(q.order) > 0 {
			a, b := orderValue(entries[i].meta, q.order[0].field), orderValue(entries[j].meta, q.order[0].field)
			if q.order[0].desc {
				return a.After(b)
			}
			return a.Before(b)
		}
		if !entries[i].meta.InternalDate.Equal(entries[j].meta.InternalDate) {
			return entries[i].meta.InternalDate.Before(entries[j].meta.InternalDate)
		}
		return entries[i].meta.UID < entries[j].meta.UID
	})
	return entries, nil
}

func orderValue(meta mailbox.MessageMeta, field string) time.Time {
	if field == "sentDateTime" {
		return meta.Envelope.Date
	}
	return meta.InternalDate
}

func nextLink(r *http.Request, set map[string]string) string {
	q := r.URL.Query()
	for k, v := range set {
		q.Set(k, v)
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u := url.URL{Scheme: scheme, Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}
	return u.String()
}

func encodeToken(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeToken(s string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request, user *mailbox.User, segs []string, q *graphQuery, fc *fault.Conn) {
	allowed := map[string]bool{"id": true, "displayName": true, "parentFolderId": true, "childFolderCount": true, "totalItemCount": true, "unreadItemCount": true, "wellKnownFolderName": true}
	if err := validateSelect(q.selectF, allowed); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	if len(segs) == 0 {
		switch r.Method {
		case http.MethodGet:
			folders := user.Folders()
			var topFolders []mailbox.Folder
			for _, f := range folders {
				if f.ParentID == "" {
					topFolders = append(topFolders, f)
				}
			}
			s.writeFolderList(w, r, user, topFolders, q)
		case http.MethodPost:
			var req struct {
				DisplayName    string `json:"displayName"`
				ParentFolderID string `json:"parentFolderId"`
			}
			if !decodeJSONBody(w, r, &req) {
				return
			}
			f, err := user.CreateFolder(req.DisplayName, req.ParentFolderID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, project(folderDTO(user, f), q.selectF))
		default:
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		}
		return
	}
	if segs[0] == "delta" {
		folders := user.Folders()
		value := []any{}
		for _, f := range folders {
			value = append(value, project(folderDTO(user, f), q.selectF))
		}
		resp := map[string]any{"value": value, "@odata.deltaLink": nextLink(r, map[string]string{"$deltatoken": encodeToken(map[string]any{"folderDelta": true})})}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	f, ok := resolveFolder(user, segs[0])
	if !ok {
		writeError(w, http.StatusNotFound, "ErrorFolderNotFound", "folder not found")
		return
	}
	if len(segs) == 1 {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, project(folderDTO(user, f), q.selectF))
		case http.MethodPatch:
			var req map[string]any
			if !decodeJSONBody(w, r, &req) {
				return
			}
			for k := range req {
				if k != "displayName" {
					writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported property "+k)
					return
				}
			}
			if v, ok := req["displayName"].(string); ok {
				if err := user.RenameFolder(f.ID, v); err != nil {
					writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
					return
				}
			}
			f, _ = user.Folder(f.ID)
			writeJSON(w, http.StatusOK, project(folderDTO(user, f), q.selectF))
		case http.MethodDelete:
			if err := user.DeleteFolder(f.ID); err != nil {
				writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		}
		return
	}
	switch segs[1] {
	case "childFolders":
		var children []mailbox.Folder
		for _, other := range user.Folders() {
			if other.ParentID == f.ID {
				children = append(children, other)
			}
		}
		s.writeFolderList(w, r, user, children, q)
	case "messages":
		if len(segs) >= 3 && segs[2] == "delta" {
			s.handleDelta(w, r, user, f.ID, q)
			return
		}
		s.handleFolderMessages(w, r, user, f, segs[2:], q, fc)
	default:
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "resource not found")
	}
}

func (s *Server) writeFolderList(w http.ResponseWriter, r *http.Request, user *mailbox.User, folders []mailbox.Folder, q *graphQuery) {
	sort.SliceStable(folders, func(i, j int) bool { return folders[i].ID < folders[j].ID })
	total := len(folders)
	start := q.skip
	if start > total {
		start = total
	}
	end := start + q.top
	if end > total {
		end = total
	}
	var value []any
	for _, f := range folders[start:end] {
		value = append(value, project(folderDTO(user, f), q.selectF))
	}
	resp := map[string]any{"value": value}
	if q.count {
		resp["@odata.count"] = total
	}
	if end < total {
		resp["@odata.nextLink"] = nextLink(r, map[string]string{"$skip": strconv.Itoa(end), "$top": strconv.Itoa(q.top)})
	} else {
		resp["@odata.nextLink"] = nil
		delete(resp, "@odata.nextLink")
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleFolderMessages(w http.ResponseWriter, r *http.Request, user *mailbox.User, folder mailbox.Folder, rest []string, q *graphQuery, fc *fault.Conn) {
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			s.listMessages(w, r, user, folder.ID, q)
		case http.MethodPost:
			s.createMessage(w, r, user, folder, q)
		default:
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		}
		return
	}
	// Support nested message paths under /mailFolders/{id}/messages/{mid}.
	meta, content, err := s.lookupMessage(user, rest[0])
	if err != nil || meta.FolderID != folder.ID {
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "message not found")
		return
	}
	s.serveMessageResource(w, r, user, meta, content, rest[1:], q, fc)
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request, user *mailbox.User, folderID string, q *graphQuery) {
	if err := validateSelect(q.selectF, messageFields); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	entries, err := collectMessages(user, folderID, q)
	if err != nil {
		writeError(w, http.StatusNotFound, "ErrorFolderNotFound", err.Error())
		return
	}
	s.writeMessageList(w, r, entries, q)
}

func (s *Server) writeMessageList(w http.ResponseWriter, r *http.Request, entries []msgEntry, q *graphQuery) {
	total := len(entries)
	start := q.skip
	if start > total {
		start = total
	}
	end := start + q.top
	if end > total {
		end = total
	}
	var value []any
	for _, e := range entries[start:end] {
		value = append(value, project(messageDTO(e.meta, e.content), q.selectF))
	}
	resp := map[string]any{"value": value}
	if q.count {
		resp["@odata.count"] = total
	}
	if end < total {
		resp["@odata.nextLink"] = nextLink(r, map[string]string{"$skip": strconv.Itoa(end), "$top": strconv.Itoa(q.top)})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) lookupMessage(user *mailbox.User, id string) (mailbox.MessageMeta, messagegen.Message, error) {
	folderID, msgID, err := decMsgID(id)
	if err != nil {
		return mailbox.MessageMeta{}, nil, err
	}
	meta, content, err := user.MessageByID(msgID)
	if err != nil {
		return mailbox.MessageMeta{}, nil, err
	}
	if meta.FolderID != folderID {
		return mailbox.MessageMeta{}, nil, errors.New("message not found")
	}
	return meta, content, nil
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request, user *mailbox.User, segs []string, q *graphQuery, fc *fault.Conn) {
	if len(segs) == 0 {
		switch r.Method {
		case http.MethodGet:
			s.listMessages(w, r, user, "", q)
		case http.MethodPost:
			if f, ok := user.StandardFolder(mailbox.FolderDrafts); ok {
				s.createMessage(w, r, user, f, q)
			}
		default:
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		}
		return
	}
	if segs[0] == "delta" {
		s.handleDelta(w, r, user, "", q)
		return
	}
	meta, content, err := s.lookupMessage(user, segs[0])
	if err != nil {
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "message not found")
		return
	}
	s.serveMessageResource(w, r, user, meta, content, segs[1:], q, fc)
}

func (s *Server) serveMessageResource(w http.ResponseWriter, r *http.Request, user *mailbox.User, meta mailbox.MessageMeta, content messagegen.Message, rest []string, q *graphQuery, fc *fault.Conn) {
	if err := validateSelect(q.selectF, messageFields); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, project(messageDTO(meta, content), q.selectF))
		case http.MethodPatch:
			var req map[string]any
			if !decodeJSONBody(w, r, &req) {
				return
			}
			for k, v := range req {
				switch k {
				case "isRead":
					b, ok := v.(bool)
					if !ok {
						writeError(w, http.StatusBadRequest, "InvalidRequest", "isRead must be boolean")
						return
					}
					var err error
					if b {
						meta, err = user.AddFlags(meta.FolderID, meta.UID, mailbox.FlagSeen)
					} else {
						meta, err = user.ClearFlags(meta.FolderID, meta.UID, mailbox.FlagSeen)
					}
					if err != nil {
						writeError(w, http.StatusNotFound, "ErrorItemNotFound", "message not found")
						return
					}
				default:
					writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported property "+k)
					return
				}
			}
			writeJSON(w, http.StatusOK, project(messageDTO(meta, content), q.selectF))
		case http.MethodDelete:
			trash, _ := user.StandardFolder(mailbox.FolderTrash)
			if meta.FolderID == trash.ID {
				_ = user.DeleteMessage(meta.FolderID, meta.UID)
			} else {
				if _, err := user.MoveMessage(meta.FolderID, meta.UID, trash.ID); err != nil {
					writeError(w, http.StatusNotFound, "ErrorItemNotFound", "message not found")
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		}
		return
	}
	switch rest[0] {
	case "$value":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
			return
		}
		s.writeRawContent(w, r, content, "application/octet-stream", fc)
	case "attachments":
		if len(rest) == 1 {
			var value []any
			for i := range content.Attachments() {
				att := content.Attachments()[i]
				value = append(value, map[string]any{
					"id": encAttID(meta.ID, att.ID), "lastModifiedDateTime": meta.InternalDate.UTC().Format(time.RFC3339),
					"contentType": att.ContentType, "size": att.Size, "name": att.Name, "isInline": false,
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{"value": value})
			return
		}
		attMsgID, attID, err := decAttID(rest[1])
		if err != nil || attMsgID != meta.ID {
			writeError(w, http.StatusNotFound, "ErrorItemNotFound", "attachment not found")
			return
		}
		var target *messagegen.Attachment
		for i := range content.Attachments() {
			att := content.Attachments()[i]
			if att.ID == attID {
				target = &att
				break
			}
		}
		if target == nil || target.Part == nil {
			writeError(w, http.StatusNotFound, "ErrorItemNotFound", "attachment not found")
			return
		}
		if len(rest) > 2 && rest[2] == "$value" {
			data := make([]byte, target.Part.BodyLen)
			_, _ = content.ReadAt(data, target.Part.BodyStart)
			s.writeRawBytes(w, data, target.ContentType, fc)
			return
		}
		s.writeAttachmentDetail(w, meta, target, content)
		return
	case "move":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
			return
		}
		var req struct {
			DestinationID string `json:"destinationId"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		dest, ok := resolveFolder(user, req.DestinationID)
		if !ok {
			writeError(w, http.StatusNotFound, "ErrorFolderNotFound", "destination folder not found")
			return
		}
		moved, err := user.MoveMessage(meta.FolderID, meta.UID, dest.ID)
		if err != nil {
			writeError(w, http.StatusNotFound, "ErrorItemNotFound", "message not found")
			return
		}
		writeJSON(w, http.StatusCreated, messageDTO(moved, content))
	default:
		writeError(w, http.StatusNotFound, "ErrorItemNotFound", "resource not found")
	}
}

func (s *Server) writeAttachmentDetail(w http.ResponseWriter, meta mailbox.MessageMeta, att *messagegen.Attachment, content messagegen.Message) {
	dto := map[string]any{
		"id": encAttID(meta.ID, att.ID), "lastModifiedDateTime": meta.InternalDate.UTC().Format(time.RFC3339),
		"contentType": att.ContentType, "size": att.Size, "name": att.Name, "isInline": false,
	}
	b, err := json.Marshal(dto)
	if err != nil || len(b) < 2 {
		writeError(w, http.StatusInternalServerError, "InternalServerError", "encode failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b[:len(b)-1])
	_, _ = w.Write([]byte(`,"contentBytes":"`))
	enc := base64.NewEncoder(base64.StdEncoding, w)
	if att.Part != nil && att.Part.BodyLen > 0 {
		buf := make([]byte, 32*1024)
		_, _ = io.CopyBuffer(enc, io.NewSectionReader(content, att.Part.BodyStart, att.Part.BodyLen), buf)
	}
	_ = enc.Close()
	_, _ = w.Write([]byte(`"}`))
}

func (s *Server) writeRawContent(w http.ResponseWriter, r *http.Request, content messagegen.Message, contentType string, _ *fault.Conn) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(content.Size(), 10))
	w.WriteHeader(http.StatusOK)
	buf := make([]byte, 32*1024)
	_, _ = io.CopyBuffer(w, io.NewSectionReader(content, 0, content.Size()), buf)
}

func (s *Server) writeRawBytes(w http.ResponseWriter, data []byte, contentType string, _ *fault.Conn) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) createMessage(w http.ResponseWriter, r *http.Request, user *mailbox.User, folder mailbox.Folder, q *graphQuery) {
	var req struct {
		Subject string `json:"subject"`
		IsDraft *bool  `json:"isDraft"`
		Body    struct {
			ContentType string `json:"contentType"`
			Content     string `json:"content"`
		} `json:"body"`
		ToRecipients []struct {
			EmailAddress struct {
				Address string `json:"address"`
			} `json:"emailAddress"`
		} `json:"toRecipients"`
	}
	if decodeJSONBody(w, r, &req) {
		// decoding succeeded
	} else {
		return
	}
	to := ""
	if len(req.ToRecipients) > 0 {
		to = req.ToRecipients[0].EmailAddress.Address
	}
	if !validHeaderValue(req.Subject) || !validHeaderValue(to) {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid header value")
		return
	}
	now := time.Now().UTC()
	mime := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s",
		user.Email(), to, req.Subject, now.Format(time.RFC1123Z), req.Body.Content)
	content, err := messagegen.ParseRaw([]byte(mime))
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid message")
		return
	}
	var flags mailbox.Flags
	if req.IsDraft == nil || *req.IsDraft {
		flags |= mailbox.FlagDraft
	}
	meta, err := user.Append(folder.ID, flags, now, content)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, project(messageDTO(meta, content), q.selectF))
}

type deltaTokenState struct {
	Seq    uint64 `json:"seq"`
	Folder string `json:"folder"`
	Offset int    `json:"offset,omitempty"`
}

type deltaSkipState struct {
	Init   bool   `json:"init"`
	Offset int    `json:"offset"`
	Seq    uint64 `json:"seq,omitempty"`
	Folder string `json:"folder,omitempty"`
}

func deltaURL(r *http.Request, tokenKey, token string, keepTop bool) string {
	q := url.Values{}
	keys := []string{"$filter", "$select", "$orderby"}
	if keepTop {
		keys = append(keys, "$top")
	}
	for _, k := range keys {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	q.Set(tokenKey, token)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u := url.URL{Scheme: scheme, Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}
	return u.String()
}

func (s *Server) handleDelta(w http.ResponseWriter, r *http.Request, user *mailbox.User, scope string, q *graphQuery) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "unsupported method")
		return
	}
	if q.skip > 0 {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "$skip is not supported for delta queries")
		return
	}
	if q.deltaToken != "" && q.skipToken != "" {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "conflicting delta tokens")
		return
	}
	if err := validateSelect(q.selectF, messageFields); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	value := []any{}
	var next, delta string
	if q.deltaToken != "" {
		var tok deltaTokenState
		if err := decodeToken(q.deltaToken, &tok); err != nil {
			writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid delta token")
			return
		}
		if tok.Folder != scope {
			writeError(w, http.StatusBadRequest, "InvalidRequest", "delta token does not match resource scope")
			return
		}
		entries, snapshotSeq, ok := user.Journal().SinceSeq(tok.Seq)
		if !ok {
			writeError(w, http.StatusGone, "SyncStateNotFound", "sync state not found")
			return
		}
		changes := []any{}
		for _, e := range entries {
			switch e.Kind {
			case "mail_added", "mail_updated":
				if scope != "" && e.FolderID != scope {
					continue
				}
				meta, content, err := user.MessageByID(mailbox.MessageID(e.MessageID))
				if err != nil {
					continue
				}
				if q.filter != nil && !q.filter.match(msgView{meta: meta, content: content}) {
					continue
				}
				changes = append(changes, project(messageDTO(meta, content), q.selectF))
			case "mail_removed":
				if scope != "" && e.FolderID != scope {
					continue
				}
				changes = append(changes, map[string]any{"id": encMsgID(e.FolderID, mailbox.MessageID(e.MessageID)), "@removed": map[string]any{"reason": "deleted"}})
			case "mail_moved":
				if scope == "" || e.FolderID == scope {
					if meta, content, err := user.MessageByID(mailbox.MessageID(e.MessageID)); err == nil {
						if q.filter == nil || q.filter.match(msgView{meta: meta, content: content}) {
							changes = append(changes, project(messageDTO(meta, content), q.selectF))
						}
					}
				}
				if scope == "" || e.OldFolderID == scope {
					oldID := e.OldMessageID
					if oldID == 0 {
						oldID = e.MessageID
					}
					changes = append(changes, map[string]any{"id": encMsgID(e.OldFolderID, mailbox.MessageID(oldID)), "@removed": map[string]any{"reason": "deleted"}})
				}
			}
		}
		if len(q.order) > 0 && len(changes) > 1 {
			field := q.order[0].field
			desc := q.order[0].desc
			sort.SliceStable(changes, func(i, j int) bool {
				mi, iok := changes[i].(map[string]any)
				mj, jok := changes[j].(map[string]any)
				if !iok || !jok {
					return iok && !jok
				}
				vi, _ := mi[field].(string)
				vj, _ := mj[field].(string)
				if vi == vj {
					return false
				}
				if desc {
					return vi > vj
				}
				return vi < vj
			})
		}
		offset := tok.Offset
		if offset < 0 {
			offset = 0
		}
		if offset > len(changes) {
			offset = len(changes)
		}
		end := offset + q.top
		if end > len(changes) {
			end = len(changes)
		}
		value = changes[offset:end]
		if end < len(changes) {
			nextTok := encodeToken(deltaTokenState{Seq: tok.Seq, Folder: scope, Offset: end})
			next = deltaURL(r, "$deltatoken", nextTok, true)
		} else {
			delta = deltaURL(r, "$deltatoken", encodeToken(deltaTokenState{Seq: snapshotSeq, Folder: scope}), false)
		}
	} else {
		offset := 0
		baseSeq := user.Journal().CurrentSeq()
		if q.skipToken != "" {
			var tok deltaSkipState
			if err := decodeToken(q.skipToken, &tok); err != nil || !tok.Init {
				writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid skip token")
				return
			}
			if tok.Folder != scope {
				writeError(w, http.StatusBadRequest, "InvalidRequest", "skip token does not match resource scope")
				return
			}
			offset = tok.Offset
			if tok.Seq != 0 {
				baseSeq = tok.Seq
			}
		}
		entries, err := collectMessages(user, scope, &graphQuery{filter: q.filter, order: q.order})
		if err != nil {
			writeError(w, http.StatusNotFound, "ErrorFolderNotFound", err.Error())
			return
		}
		total := len(entries)
		if offset < 0 {
			offset = 0
		}
		if offset > total {
			offset = total
		}
		end := offset + q.top
		if end > total {
			end = total
		}
		for _, e := range entries[offset:end] {
			value = append(value, project(messageDTO(e.meta, e.content), q.selectF))
		}
		if end < total {
			next = deltaURL(r, "$skiptoken", encodeToken(deltaSkipState{Init: true, Offset: end, Seq: baseSeq, Folder: scope}), true)
		} else {
			delta = deltaURL(r, "$deltatoken", encodeToken(deltaTokenState{Seq: baseSeq, Folder: scope}), false)
		}
	}
	resp := map[string]any{"value": value}
	if next != "" {
		resp["@odata.nextLink"] = next
	}
	if delta != "" {
		resp["@odata.deltaLink"] = delta
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid body")
		return
	}
	var req struct {
		Requests []struct {
			ID      string            `json:"id"`
			Method  string            `json:"method"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Body    json.RawMessage   `json:"body"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "invalid JSON")
		return
	}
	if len(req.Requests) > 20 {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "batch supports at most 20 requests")
		return
	}
	base := strings.TrimRight(s.cfg.Current().Protocols.Graph.BasePath, "/")
	if base == "" {
		base = "/v1.0"
	}
	responses := make([]any, 0, len(req.Requests))
	for _, sub := range req.Requests {
		u := sub.URL
		if !strings.HasPrefix(u, base+"/") && u != base {
			if !strings.HasPrefix(u, "/") {
				u = "/" + u
			}
			u = base + u
		}
		var bodyReader io.Reader
		if len(sub.Body) > 0 && string(sub.Body) != "null" {
			bodyReader = bytes.NewReader(sub.Body)
		}
		innerReq, err := http.NewRequest(sub.Method, u, bodyReader)
		if err != nil {
			responses = append(responses, map[string]any{"id": sub.ID, "status": http.StatusBadRequest, "body": map[string]any{"error": map[string]any{"code": "InvalidRequest", "message": err.Error()}}})
			continue
		}
		for k, v := range sub.Headers {
			innerReq.Header.Set(k, v)
		}
		if innerReq.Header.Get("Authorization") == "" {
			innerReq.Header.Set("Authorization", r.Header.Get("Authorization"))
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, innerReq)
		respBody := rec.Body.Bytes()
		var parsed any
		if strings.Contains(rec.Header().Get("Content-Type"), "json") && json.Unmarshal(respBody, &parsed) == nil {
		} else {
			parsed = string(respBody)
		}
		headers := map[string]string{}
		for k, vals := range rec.Header() {
			if len(vals) > 0 {
				headers[k] = vals[0]
			}
		}
		responses = append(responses, map[string]any{"id": sub.ID, "status": rec.Code, "headers": headers, "body": parsed})
	}
	writeJSON(w, http.StatusOK, map[string]any{"responses": responses})
}
