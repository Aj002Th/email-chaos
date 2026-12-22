package ews_test

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/ews"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

const ewsTestConfig = `
auth:
  password: "secret"
  bearer_tokens:
    - { token: "token-alice", user: "alice@example.com" }
protocols:
  ews:
    listen_addr: "127.0.0.1:0"
    path: "/EWS/Exchange.asmx"
    exchange_version: "Exchange2016"
    tls: { mode: off }
defaults:
  initial_mail:
    mail_size_min: 2048
    mail_size_max: 4096
    buckets:
      - { min_count: 5, max_count: 5, weight: 1 }
  new_mail:
    rate: 0
`

type ewsEnv struct {
	srv *ews.Server
	ms  *mailbox.Store
	ts  *httptest.Server
}

func startEWS(t *testing.T, cfgYAML string) *ewsEnv {
	t.Helper()
	if cfgYAML == "" {
		cfgYAML = ewsTestConfig
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	obs := metrics.New()
	ms := mailbox.NewStore(cfg, func() time.Time { return now }, obs)
	id := identity.NewService(cfg, func() time.Time { return now })
	sched := scheduler.New(ms, cfg, func() time.Time { return now }, nil, obs)
	srv := ews.New(cfg, ms, id, sched, obs, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &ewsEnv{srv: srv, ms: ms, ts: ts}
}

func soapEnv(inner string, soap12 bool) string {
	ns := "http://schemas.xmlsoap.org/soap/envelope/"
	if soap12 {
		ns = "http://www.w3.org/2003/05/soap-envelope"
	}
	return `<?xml version="1.0"?><s:Envelope xmlns:s="` + ns + `" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><s:Body>` + inner + `</s:Body></s:Envelope>`
}

func (e *ewsEnv) do(t *testing.T, auth, inner string, soap12 bool) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/EWS/Exchange.asmx", strings.NewReader(soapEnv(inner, soap12)))
	if err != nil {
		t.Fatal(err)
	}
	if soap12 {
		req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	} else {
		req.Header.Set("Content-Type", "text/xml; charset=utf-8")
		req.Header.Set("SOAPAction", `"http://schemas.microsoft.com/exchange/services/2006/messages/Test"`)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func basicAuth(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func findAttrValues(xmlText, element, attr string) []string {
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

func TestEWSAuthAndVersions(t *testing.T) {
	e := startEWS(t, "")
	inner := `<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds></m:GetFolder>`
	if status, _, _ := e.do(t, "", inner, false); status != http.StatusUnauthorized {
		t.Fatalf("no auth status=%d", status)
	}
	if status, _, _ := e.do(t, basicAuth("alice@example.com", "bad"), inner, false); status != http.StatusUnauthorized {
		t.Fatalf("bad auth status=%d", status)
	}
	status, body, hdr := e.do(t, basicAuth("alice@example.com", "secret"), inner, false)
	if status != 200 || !strings.Contains(hdr.Get("Content-Type"), "text/xml") || !strings.Contains(body, "Exchange2016") || !strings.Contains(body, "GetFolderResponseMessage") {
		t.Fatalf("basic status=%d ct=%s body=%s", status, hdr.Get("Content-Type"), body)
	}
	status, body, hdr2 := e.do(t, "Bearer token-alice", inner, true)
	if status != 200 || !strings.Contains(hdr2.Get("Content-Type"), "application/soap+xml") || !strings.Contains(body, "Exchange2016") || !strings.Contains(body, "http://www.w3.org/2003/05/soap-envelope") {
		t.Fatalf("bearer/soap12 status=%d ct=%s body=%s", status, hdr2.Get("Content-Type"), body)
	}
}

func TestEWSGetFolderFindFolder(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	status, body, _ := e.do(t, auth, `<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds></m:GetFolder>`, false)
	if status != 200 || !strings.Contains(body, ">Inbox<") || !strings.Contains(body, "<t:TotalCount>5</t:TotalCount>") {
		t.Fatalf("getfolder status=%d body=%s", status, body)
	}
	u := e.ms.GetOrCreate("alice@example.com")
	custom, err := u.CreateFolder("Projects", "")
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = e.do(t, auth, `<m:GetFolder><m:FolderIds><t:FolderId Id="`+custom.ID+`"/></m:FolderIds></m:GetFolder>`, false)
	if status != 200 || !strings.Contains(body, ">Projects<") {
		t.Fatalf("custom getfolder status=%d body=%s", status, body)
	}
	status, body, _ = e.do(t, auth, `<m:GetFolder><m:FolderIds><t:FolderId Id="missing"/></m:FolderIds></m:GetFolder>`, false)
	if status != 200 || !strings.Contains(body, "ErrorFolderNotFound") || !strings.Contains(body, `ResponseClass="Error"`) {
		t.Fatalf("missing folder status=%d body=%s", status, body)
	}
	status, body, _ = e.do(t, auth, `<m:FindFolder><m:Traversal>Deep</m:Traversal><m:FolderShape><t:BaseShape>AllProperties</t:BaseShape></m:FolderShape></m:FindFolder>`, false)
	if status != 200 || !strings.Contains(body, "FindFolderResponseMessage") || !strings.Contains(body, ">Projects<") || !strings.Contains(body, ">Deleted Items<") {
		t.Fatalf("findfolder status=%d body=%s", status, body)
	}
}

func TestEWSGetItemFindItem(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	// Attach an extra mixed message with an attachment.
	u := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	mixed := messagegen.Generate(messagegen.Spec{UserSeed: 1, MessageSeed: 2, Size: 12000, Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), From: "a@b.com", To: "alice@example.com"})
	if _, err := u.Append(inbox.ID, 0, time.Time{}, mixed); err != nil {
		t.Fatal(err)
	}
	status, body, _ := e.do(t, auth, `<m:FindItem><m:ItemShape><t:BaseShape>Default</t:BaseShape></m:ItemShape><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds><m:IndexedPageItemView MaxEntriesReturned="2" Offset="0" BasePoint="Beginning"/></m:FindItem>`, false)
	if status != 200 || !strings.Contains(body, "FindItemResponseMessage") || !strings.Contains(body, `TotalItemsInView="6"`) {
		t.Fatalf("finditem status=%d body=%s", status, body)
	}
	if got := len(findAttrValues(body, "ItemId", "Id")); got != 2 {
		t.Fatalf("page items=%d body=%s", got, body)
	}
	// Find read unflagged then mark one read.
	status, body, _ = e.do(t, auth, `<m:FindItem><m:Restriction><t:IsEqualTo><t:FieldURI FieldURI="message:IsRead"/><t:FieldValue>false</t:FieldValue></t:IsEqualTo></m:Restriction><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`, false)
	if status != 200 || !strings.Contains(body, `TotalItemsInView="6"`) {
		t.Fatalf("filter unread body=%s", body)
	}
	_, body, _ = e.do(t, auth, `<m:FindItem><m:ItemShape><t:BaseShape>Default</t:BaseShape></m:ItemShape><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`, false)
	ids := findAttrValues(body, "ItemId", "Id")
	if len(ids) != 6 {
		t.Fatalf("ids=%v body=%s", ids, body)
	}
	// Get the attached message item.
	_, fullBody, _ := e.do(t, auth, `<m:FindItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape></m:ItemShape><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`, false)
	attItemID := ""
	for _, id := range findAttrValues(fullBody, "ItemId", "Id") {
		// Fetch each until one has attachments.
		_, ib, _ := e.do(t, auth, `<m:GetItem><m:ItemShape><t:BaseShape>Default</t:BaseShape><t:IncludeMimeContent>true</t:IncludeMimeContent></m:ItemShape><m:ItemIds><t:ItemId Id="`+id+`"/></m:ItemIds></m:GetItem>`, false)
		if strings.Contains(ib, `<t:HasAttachments>true</t:HasAttachments>`) {
			attItemID = id
			if !strings.Contains(ib, "<t:MimeContent") || !strings.Contains(ib, "<t:Attachments>") {
				t.Fatalf("getitem attachment body=%s", ib)
			}
			attIDs := findAttrValues(ib, "AttachmentId", "Id")
			if len(attIDs) == 0 {
				t.Fatal("missing attachment id")
			}
			_, ab, _ := e.do(t, auth, `<m:GetAttachment><m:AttachmentIds><t:AttachmentId Id="`+attIDs[0]+`"/></m:AttachmentIds></m:GetAttachment>`, false)
			if !strings.Contains(ab, "<t:Content>") || !strings.Contains(ab, "GetAttachmentResponseMessage") {
				t.Fatalf("getattachment body=%s", ab)
			}
			break
		}
	}
	if attItemID == "" {
		t.Fatal("did not find attachment message")
	}
	_, body, _ = e.do(t, auth, `<m:GetItem><m:ItemIds><t:ItemId Id="bad"/></m:ItemIds></m:GetItem>`, false)
	if !strings.Contains(body, "ErrorItemNotFound") || !strings.Contains(body, `ResponseClass="Error"`) {
		t.Fatalf("bad item body=%s", body)
	}
	_, body, _ = e.do(t, auth, `<m:GetPasswordExpirationDate><m:Mailbox>alice@example.com</m:Mailbox></m:GetPasswordExpirationDate>`, false)
	if !strings.Contains(body, "PasswordExpirationDate") {
		t.Fatalf("password expiration body=%s", body)
	}
}

var _ = bytes.NewReader
