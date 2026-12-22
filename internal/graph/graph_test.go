package graph_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/graph"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

const graphTestConfig = `
auth:
  password: "secret"
  bearer_tokens:
    - { token: "alice-token", user: "alice@example.com" }
  oauth:
    enabled: true
    token_ttl: 1m
    clients:
      - { client_id: "migration-client", client_secret: "client-secret", user: "alice@example.com" }
protocols:
  graph:
    listen_addr: "127.0.0.1:0"
    base_path: "/v1.0"
    tls: { mode: off }
defaults:
  initial_mail:
    mail_size_min: 1024
    mail_size_max: 2048
    buckets:
      - { min_count: 5, max_count: 5, weight: 1 }
  new_mail:
    rate: 0
`

type graphEnv struct {
	ms  *mailbox.Store
	ts  *httptest.Server
	now time.Time
}

func startGraph(t *testing.T, yaml string) *graphEnv {
	t.Helper()
	if yaml == "" {
		yaml = graphTestConfig
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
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
	srv := graph.New(cfg, ms, id, sched, obs, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &graphEnv{ms: ms, ts: ts, now: now}
}

func (e *graphEnv) do(t *testing.T, method, path, token string, body any) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		case []byte:
			reader = bytes.NewReader(v)
		default:
			b, _ := json.Marshal(body)
			reader = bytes.NewReader(b)
		}
	}
	target := path
	if strings.HasPrefix(path, "http") {
		target = path
	} else {
		target = e.ts.URL + path
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil && method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data
}

func decodeJSON(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("invalid JSON %s: %v", data, err)
	}
	return m
}

func TestGraphAuthAndTokenEndpoint(t *testing.T) {
	e := startGraph(t, "")
	// client_credentials
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"migration-client"}, "client_secret": {"client-secret"}}
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("token status=%d body=%s", resp.StatusCode, data)
	}
	tok := decodeJSON(t, data)
	if tok["access_token"] == "" || tok["token_type"] != "Bearer" || tok["expires_in"].(float64) != 60 {
		t.Fatalf("token=%v", tok)
	}
	status, _, body := e.do(t, http.MethodGet, "/v1.0/me", tok["access_token"].(string), nil)
	if status != 200 || decodeJSON(t, body)["mail"] != "alice@example.com" {
		t.Fatalf("me status=%d body=%s", status, body)
	}
	// bad client secret
	form.Set("client_secret", "bad")
	req, _ = http.NewRequest(http.MethodPost, e.ts.URL+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, _ = http.DefaultClient.Do(req)
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(string(data), "invalid_client") {
		t.Fatalf("bad client status=%d body=%s", resp.StatusCode, data)
	}
	// password + refresh
	form = url.Values{"grant_type": {"password"}, "username": {"alice@example.com"}, "password": {"secret"}}
	req, _ = http.NewRequest(http.MethodPost, e.ts.URL+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, _ = http.DefaultClient.Do(req)
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	pw := decodeJSON(t, data)
	if resp.StatusCode != 200 || pw["refresh_token"] == "" {
		t.Fatalf("password grant status=%d body=%s", resp.StatusCode, data)
	}
	form = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {pw["refresh_token"].(string)}}
	req, _ = http.NewRequest(http.MethodPost, e.ts.URL+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, _ = http.DefaultClient.Do(req)
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeJSON(t, data)["access_token"] != pw["access_token"] && false {
		// refreshed token can differ; just ensure 200 and non-empty
	}
	if resp.StatusCode != 200 || decodeJSON(t, data)["access_token"] == "" {
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, data)
	}
	// missing/invalid auth
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me", "", nil)
	if status != 401 || !strings.Contains(string(body), "InvalidAuthenticationToken") {
		t.Fatalf("missing token status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me", "bad", nil)
	if status != 401 || !strings.Contains(string(body), "InvalidAuthenticationToken") {
		t.Fatalf("bad token status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/users/bob@example.com", "alice-token", nil)
	if status != 403 || !strings.Contains(string(body), "AccessDenied") {
		t.Fatalf("other user status=%d body=%s", status, body)
	}
}

func TestGraphFolders(t *testing.T) {
	e := startGraph(t, "")
	status, _, body := e.do(t, http.MethodGet, "/v1.0/me/mailFolders", "alice-token", nil)
	if status != 200 {
		t.Fatalf("folders status=%d body=%s", status, body)
	}
	list := decodeJSON(t, body)["value"].([]any)
	if len(list) != 5 {
		t.Fatalf("folders=%v", list)
	}
	var inboxID string
	for _, it := range list {
		f := it.(map[string]any)
		if f["displayName"] == "Inbox" {
			inboxID = f["id"].(string)
			if f["wellKnownFolderName"] != "inbox" || f["totalItemCount"].(float64) != 5 {
				t.Fatalf("inbox folder=%v", f)
			}
		}
	}
	if inboxID == "" {
		t.Fatal("inbox not found")
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/"+inboxID, "alice-token", nil)
	if status != 200 || decodeJSON(t, body)["displayName"] != "Inbox" {
		t.Fatalf("get folder status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/mailFolders", "alice-token", map[string]any{"displayName": "Projects"})
	if status != 201 {
		t.Fatalf("create folder status=%d body=%s", status, body)
	}
	created := decodeJSON(t, body)
	pid := created["id"].(string)
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/mailFolders", "alice-token", map[string]any{"displayName": "2026", "parentFolderId": pid})
	if status != 201 {
		t.Fatalf("create child status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/"+pid+"/childFolders", "alice-token", nil)
	if status != 200 || len(decodeJSON(t, body)["value"].([]any)) != 1 {
		t.Fatalf("child folders status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodPatch, "/v1.0/me/mailFolders/"+pid, "alice-token", map[string]any{"displayName": "Renamed"})
	if status != 200 || decodeJSON(t, body)["displayName"] != "Renamed" {
		t.Fatalf("patch folder status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodDelete, "/v1.0/me/mailFolders/"+pid, "alice-token", nil)
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("delete non-empty folder status=%d body=%s", status, body)
	}
	// Delete child then parent.
	_, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/"+pid+"/childFolders", "alice-token", nil)
	children := decodeJSON(t, body)["value"].([]any)
	cid := children[0].(map[string]any)["id"].(string)
	if status, _, body = e.do(t, http.MethodDelete, "/v1.0/me/mailFolders/"+cid, "alice-token", nil); status != 204 {
		t.Fatalf("delete child status=%d body=%s", status, body)
	}
	if status, _, body = e.do(t, http.MethodDelete, "/v1.0/me/mailFolders/"+pid, "alice-token", nil); status != 204 {
		t.Fatalf("delete parent status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/missing", "alice-token", nil)
	if status != 404 || !strings.Contains(string(body), "ErrorFolderNotFound") {
		t.Fatalf("missing folder status=%d body=%s", status, body)
	}
}

func TestGraphMessagesQueryAndValue(t *testing.T) {
	e := startGraph(t, "")
	base := "/v1.0/me/mailFolders/inbox/messages"
	status, _, body := e.do(t, http.MethodGet, base, "alice-token", nil)
	if status != 200 {
		t.Fatalf("list status=%d body=%s", status, body)
	}
	resp := decodeJSON(t, body)
	list := resp["value"].([]any)
	if len(list) != 5 {
		t.Fatalf("value len=%d", len(list))
	}
	first := list[0].(map[string]any)
	for _, field := range []string{"id", "createdDateTime", "lastModifiedDateTime", "receivedDateTime", "sentDateTime", "subject", "bodyPreview", "importance", "isRead", "isDraft", "hasAttachments", "from", "toRecipients", "internetMessageId", "internetMessageHeaders", "body"} {
		if _, ok := first[field]; !ok {
			t.Errorf("message missing field %s: %v", field, first)
		}
	}
	// Pagination with $top and nextLink.
	_, _, b1 := e.do(t, http.MethodGet, base+"?$top=2", "alice-token", nil)
	r1 := decodeJSON(t, b1)
	if len(r1["value"].([]any)) != 2 || r1["@odata.nextLink"] == nil {
		t.Fatalf("top page=%v", r1)
	}
	nextURL := r1["@odata.nextLink"].(string)
	// Follow nextLink; replace scheme/host handled by helper absolute.
	status, _, b2 := e.do(t, http.MethodGet, nextURL, "alice-token", nil)
	if status != 200 || len(decodeJSON(t, b2)["value"].([]any)) != 2 {
		t.Fatalf("second page status=%d body=%s", status, b2)
	}
	// skip/count/select/orderby/filter
	_, _, b3 := e.do(t, http.MethodGet, "/v1.0/me/messages?$skip=2&$top=2&$count=true", "alice-token", nil)
	r3 := decodeJSON(t, b3)
	if len(r3["value"].([]any)) != 2 || r3["@odata.count"].(float64) != 5 {
		t.Fatalf("skip/count=%v", r3)
	}
	_, _, b4 := e.do(t, http.MethodGet, "/v1.0/me/messages?$filter="+url.QueryEscape("isRead eq false")+"&$select=id,subject,isRead", "alice-token", nil)
	r4 := decodeJSON(t, b4)
	vals := r4["value"].([]any)
	if len(vals) != 5 {
		t.Fatalf("filtered len=%d body=%s", len(vals), b4)
	}
	m0 := vals[0].(map[string]any)
	if len(m0) != 3 || m0["id"] == nil || m0["subject"] == nil || m0["isRead"] == nil {
		t.Fatalf("projection=%v", m0)
	}
	_, _, b5 := e.do(t, http.MethodGet, "/v1.0/me/messages?$filter="+url.QueryEscape("subject contains 'mail-chaos' and isDraft eq false"), "alice-token", nil)
	if len(decodeJSON(t, b5)["value"].([]any)) != 5 {
		t.Fatalf("contains filter body=%s", b5)
	}
	_, _, b6 := e.do(t, http.MethodGet, "/v1.0/me/messages?$orderby="+url.QueryEscape("receivedDateTime desc"), "alice-token", nil)
	ordered := decodeJSON(t, b6)["value"].([]any)
	if len(ordered) != 5 {
		t.Fatalf("ordered=%v", b6)
	}
	for _, p := range []string{
		"?$filter=" + url.QueryEscape("badfield eq 1"),
		"?$top=1001",
		"?$select=" + url.QueryEscape("badfield"),
		"?$unknown=1",
	} {
		status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages"+p, "alice-token", nil)
		if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
			t.Fatalf("query %s status=%d body=%s", p, status, body)
		}
	}
	// Detail + raw MIME
	msgID := m0["id"].(string)
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID, "alice-token", nil)
	if status != 200 || decodeJSON(t, body)["subject"] == "" {
		t.Fatalf("message detail status=%d body=%s", status, body)
	}
	status, hdr, raw := e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID+"/$value", "alice-token", nil)
	if status != 200 || len(raw) == 0 || !strings.Contains(string(raw), "Subject:") || hdr.Get("Content-Type") == "" {
		t.Fatalf("raw value status=%d len=%d", status, len(raw))
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/badid", "alice-token", nil)
	if status != 404 || !strings.Contains(string(body), "ErrorItemNotFound") {
		t.Fatalf("bad id status=%d body=%s", status, body)
	}
}

func TestGraphAttachmentsAndBatch(t *testing.T) {
	e := startGraph(t, "")
	u := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	mixed := messagegen.Generate(messagegen.Spec{UserSeed: 1, MessageSeed: 2, Size: 12000, Date: e.now, From: "a@b.com", To: "alice@example.com"})
	appended, err := u.Append(inbox.ID, 0, time.Time{}, mixed)
	if err != nil {
		t.Fatal(err)
	}
	_, _, body := e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	var target map[string]any
	for _, it := range decodeJSON(t, body)["value"].([]any) {
		m := it.(map[string]any)
		if m["hasAttachments"] == true {
			target = m
		}
	}
	if target == nil {
		t.Fatal("attachment message not found")
	}
	msgID := target["id"].(string)
	_ = appended
	status, _, body := e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID+"/attachments", "alice-token", nil)
	if status != 200 {
		t.Fatalf("attachments status=%d body=%s", status, body)
	}
	attList := decodeJSON(t, body)["value"].([]any)
	if len(attList) != 1 {
		t.Fatalf("attachments=%v", attList)
	}
	att := attList[0].(map[string]any)
	if _, has := att["contentBytes"]; has {
		t.Fatal("attachment list must not include contentBytes")
	}
	aid := att["id"].(string)
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID+"/attachments/"+aid, "alice-token", nil)
	if status != 200 {
		t.Fatalf("attachment detail status=%d body=%s", status, body)
	}
	ad := decodeJSON(t, body)
	decoded, err := base64.StdEncoding.DecodeString(ad["contentBytes"].(string))
	if err != nil || len(decoded) == 0 || float64(len(decoded)) != ad["size"].(float64) {
		t.Fatalf("contentBytes len=%d size=%v err=%v", len(decoded), ad["size"], err)
	}
	status, _, raw := e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID+"/attachments/"+aid+"/$value", "alice-token", nil)
	if status != 200 || !bytes.Equal(raw, decoded) {
		t.Fatalf("attachment value status=%d len=%d", status, len(raw))
	}

	// Batch
	batchBody := map[string]any{"requests": []any{
		map[string]any{"id": "1", "method": "GET", "url": "/me"},
		map[string]any{"id": "2", "method": "GET", "url": "/me/mailFolders"},
		map[string]any{"id": "3", "method": "GET", "url": "/me/messages/badid"},
	}}
	status, _, body = e.do(t, http.MethodPost, "/v1.0/$batch", "alice-token", batchBody)
	if status != 200 {
		t.Fatalf("batch status=%d body=%s", status, body)
	}
	responses := decodeJSON(t, body)["responses"].([]any)
	if len(responses) != 3 || responses[0].(map[string]any)["id"] != "1" || responses[2].(map[string]any)["status"].(float64) != 404 {
		t.Fatalf("batch responses=%v", responses)
	}
	big := map[string]any{}
	var reqs []any
	for i := 0; i < 21; i++ {
		reqs = append(reqs, map[string]any{"id": url.Values{"i": {string(rune('a' + i))}}.Get("i"), "method": "GET", "url": "/me"})
	}
	big["requests"] = reqs
	status, _, body = e.do(t, http.MethodPost, "/v1.0/$batch", "alice-token", big)
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("batch too big status=%d body=%s", status, body)
	}
}
