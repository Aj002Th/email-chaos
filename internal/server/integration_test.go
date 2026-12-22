package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"mail-chaos/internal/config"
)

const integrationYAML = `
log: { level: error, format: text }
admin: { listen_addr: "127.0.0.1:0" }
auth:
  password: "secret"
  bearer_tokens:
    - { token: "alice-token", user: "alice@example.com" }
protocols:
  imap: { listen_addr: "127.0.0.1:0", starttls: false, tls: { mode: off } }
  ews: { listen_addr: "127.0.0.1:0", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: off } }
  graph: { listen_addr: "127.0.0.1:0", base_path: "/v1.0", tls: { mode: off } }
mailbox: { change_history: 100 }
shutdown_timeout: 1s
defaults:
  initial_mail:
    mail_size_min: 1024
    mail_size_max: 1024
    buckets:
      - { min_count: 3, max_count: 3, weight: 1 }
  new_mail: { rate: 0 }
`

func startIntegrationServer(t *testing.T, yaml string) (*Server, Endpoints, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := configStore(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, logger, nil)
	ctx, cancel := context.WithCancel(context.Background())
	eps, err := srv.Start(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		shCtx, shCancel := context.WithTimeout(context.Background(), time.Second)
		defer shCancel()
		_ = srv.Shutdown(shCtx)
	})
	return srv, eps, path
}

func configStore(path string, logger *slog.Logger) (*config.Store, error) {
	return config.NewStore(path, logger)
}

func ewsSOAP(inner string) string {
	return `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><s:Body>` + inner + `</s:Body></s:Envelope>`
}

func ewsPost(t *testing.T, addr, inner string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/EWS/Exchange.asmx", strings.NewReader(ewsSOAP(inner)))
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.SetBasicAuth("alice@example.com", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func graphReq(t *testing.T, method, addr, path, token string, body any) (int, http.Header, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+addr+path, r)
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func TestCrossProtocolConsistency(t *testing.T) {
	_, eps, _ := startIntegrationServer(t, integrationYAML)
	imapC, err := imapclient.DialInsecure(eps.IMAP, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer imapC.Close()
	if err := imapC.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := imapC.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	imapMsgs, err := imapC.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{UID: true, Envelope: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(imapMsgs) != 1 || len(imapMsgs[0].BodySection) != 1 {
		t.Fatalf("imap fetch msgs=%+v err=%v", imapMsgs, err)
	}
	imapRaw := imapMsgs[0].BodySection[0].Bytes
	if len(imapRaw) != 1024 {
		t.Fatalf("imap raw len=%d", len(imapRaw))
	}
	// Graph list first message and raw $value bytes equal IMAP bytes.
	status, _, body := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	if status != 200 {
		t.Fatalf("graph list status=%d body=%s", status, body)
	}
	var list struct {
		Value []map[string]any `json:"value"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Value) != 3 {
		t.Fatalf("graph list err=%v body=%s", err, body)
	}
	msgID := list.Value[0]["id"].(string)
	status, _, graphRaw := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/messages/"+msgID+"/$value", "alice-token", nil)
	if status != 200 || !bytes.Equal(graphRaw, imapRaw) {
		t.Fatalf("graph raw status=%d len=%d imapLen=%d", status, len(graphRaw), len(imapRaw))
	}
	// EWS MIME content equals IMAP bytes.
	status, ewsBody := ewsPost(t, eps.EWS, `<m:FindItem><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`)
	if status != 200 {
		t.Fatalf("ews find status=%d body=%s", status, ewsBody)
	}
	itemIDs := findXMLAttrs(ewsBody, "ItemId", "Id")
	if len(itemIDs) != 3 {
		t.Fatalf("ews item ids=%v", itemIDs)
	}
	status, ewsBody = ewsPost(t, eps.EWS, `<m:GetItem><m:ItemShape><t:BaseShape>Default</t:BaseShape><t:IncludeMimeContent>true</t:IncludeMimeContent></m:ItemShape><m:ItemIds><t:ItemId Id="`+itemIDs[0]+`"/></m:ItemIds></m:GetItem>`)
	if status != 200 {
		t.Fatalf("ews get status=%d body=%s", status, ewsBody)
	}
	re := regexp.MustCompile(`<t:MimeContent[^>]*>([^<]+)</t:MimeContent>`)
	m := re.FindStringSubmatch(ewsBody)
	if len(m) != 2 {
		t.Fatalf("ews mime missing body=%s", ewsBody)
	}
	ewsRaw, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil || !bytes.Equal(ewsRaw, imapRaw) {
		t.Fatalf("ews mime mismatch err=%v len=%d", err, len(ewsRaw))
	}
	// IMAP mark seen -> Graph and EWS reflect true.
	if err := imapC.Store(imap.SeqSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	_, _, gbody := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/messages/"+msgID, "alice-token", nil)
	if !strings.Contains(string(gbody), `"isRead":true`) {
		t.Fatalf("graph did not reflect seen: %s", gbody)
	}
	_, ewsBody = ewsPost(t, eps.EWS, `<m:GetItem><m:ItemIds><t:ItemId Id="`+itemIDs[0]+`"/></m:ItemIds></m:GetItem>`)
	if !strings.Contains(ewsBody, "<t:IsRead>true</t:IsRead>") {
		t.Fatalf("ews did not reflect seen: %s", ewsBody)
	}
	// Graph PATCH isRead=false -> EWS and IMAP reflect.
	status, _, _ = graphReq(t, http.MethodPatch, eps.Graph, "/v1.0/me/messages/"+msgID, "alice-token", map[string]any{"isRead": false})
	if status != 200 {
		t.Fatalf("graph patch status=%d", status)
	}
	_, ewsBody = ewsPost(t, eps.EWS, `<m:GetItem><m:ItemIds><t:ItemId Id="`+itemIDs[0]+`"/></m:ItemIds></m:GetItem>`)
	if !strings.Contains(ewsBody, "<t:IsRead>false</t:IsRead>") {
		t.Fatalf("ews did not reflect unread: %s", ewsBody)
	}
	imsgs, err := imapC.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{Flags: true}).Collect()
	if err != nil || len(imsgs) != 1 {
		t.Fatalf("imap flags fetch err=%v", err)
	}
	for _, f := range imsgs[0].Flags {
		if f == imap.FlagSeen {
			t.Fatalf("imap still seen: %v", imsgs[0].Flags)
		}
	}
	// Graph creates folder; IMAP LIST and EWS FindFolder see it.
	status, _, fbody := graphReq(t, http.MethodPost, eps.Graph, "/v1.0/me/mailFolders", "alice-token", map[string]any{"displayName": "CrossFolder"})
	if status != 201 {
		t.Fatalf("graph create folder status=%d body=%s", status, fbody)
	}
	boxes, err := imapC.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range boxes {
		if b.Mailbox == "CrossFolder" {
			found = true
		}
	}
	if !found {
		t.Fatalf("IMAP list missing CrossFolder: %+v", boxes)
	}
	_, ewsBody = ewsPost(t, eps.EWS, `<m:FindFolder><m:Traversal>Deep</m:Traversal></m:FindFolder>`)
	if !strings.Contains(ewsBody, ">CrossFolder<") {
		t.Fatalf("EWS findfolder missing CrossFolder: %s", ewsBody)
	}
}

func findXMLAttrs(xmlText, element, attr string) []string {
	dec := xml.NewDecoder(strings.NewReader(xmlText))
	var out []string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == element {
			for _, a := range se.Attr {
				if a.Name.Local == attr {
					out = append(out, a.Value)
				}
			}
		}
	}
	return out
}

func TestInProcessFaultMatrix(t *testing.T) {
	// Command error injection across protocols.
	cmdErrYAML := strings.Replace(integrationYAML, "  new_mail: { rate: 0 }", "  new_mail: { rate: 0 }\n  command:\n    error_rate: 1", 1)
	_, eps, _ := startIntegrationServer(t, cmdErrYAML)
	imapC, err := imapclient.DialInsecure(eps.IMAP, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer imapC.Close()
	if err := imapC.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := imapC.Select("INBOX", nil).Wait(); err == nil {
		t.Fatal("IMAP SELECT succeeded under command.error_rate=1")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNAVAILABLE") {
		t.Fatalf("unexpected IMAP error: %v", err)
	}
	status, ewsBody := ewsPost(t, eps.EWS, `<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds></m:GetFolder>`)
	if status != 200 || !strings.Contains(ewsBody, "ErrorServerBusy") {
		t.Fatalf("EWS command fault status=%d body=%s", status, ewsBody)
	}
	status, hdr, gbody := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/mailFolders", "alice-token", nil)
	if status != http.StatusTooManyRequests || hdr.Get("Retry-After") != "1" || !strings.Contains(string(gbody), "TooManyRequests") {
		t.Fatalf("Graph command fault status=%d retry=%q body=%s", status, hdr.Get("Retry-After"), gbody)
	}

	// Pre-auth rejection emits no bytes.
	rejectYAML := strings.Replace(integrationYAML, "  new_mail: { rate: 0 }", "  new_mail: { rate: 0 }\n  pre_auth_connect:\n    reject_rate: 1", 1)
	_, eps2, _ := startIntegrationServer(t, rejectYAML)
	conn, err := net.Dial("tcp", eps2.IMAP)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 1)
	n, readErr := conn.Read(buf)
	conn.Close()
	if n != 0 || readErr == nil {
		t.Fatalf("pre-auth reject read n=%d err=%v", n, readErr)
	}
	if _, _, err := graphReqNoFatal(http.MethodGet, eps2.Graph, "/v1.0/me", "alice-token"); err == nil {
		t.Fatal("Graph request succeeded under pre-auth reject")
	}
	// Raw TCP script read for admin endpoint unaffected.
	resp, err := http.Get("http://" + eps2.Admin + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("admin affected by reject: err=%v", err)
	}
	resp.Body.Close()
	_ = bufio.NewReader(strings.NewReader(""))
}

func graphReqNoFatal(method, addr, path, token string) (int, http.Header, error) {
	req, _ := http.NewRequest(method, "http://"+addr+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, nil
}

var _ = fmt.Sprintf
