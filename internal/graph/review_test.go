package graph_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func TestGraphDeltaPaginationFilterAndScope(t *testing.T) {
	e := startGraph(t, "")
	next := "/v1.0/me/mailFolders/inbox/messages/delta?$top=1"
	seen := map[string]bool{}
	var deltaLink string
	pages := 0
	for next != "" && pages < 20 {
		status, _, body := e.do(t, http.MethodGet, next, "alice-token", nil)
		if status != 200 {
			t.Fatalf("delta page status=%d body=%s", status, body)
		}
		r := decodeJSON(t, body)
		vals := r["value"].([]any)
		if len(vals) > 1 {
			t.Fatalf("top=1 page returned %d items", len(vals))
		}
		for _, it := range vals {
			seen[it.(map[string]any)["id"].(string)] = true
		}
		pages++
		if dl, ok := r["@odata.deltaLink"].(string); ok && dl != "" {
			deltaLink = dl
			break
		}
		nl, _ := r["@odata.nextLink"].(string)
		if nl == "" {
			t.Fatal("missing nextLink before deltaLink")
		}
		next = nl
	}
	if len(seen) != 5 || pages < 5 || deltaLink == "" {
		t.Fatalf("initial pagination seen=%d pages=%d deltaLink=%q", len(seen), pages, deltaLink)
	}
	if strings.Contains(deltaLink, "skiptoken") || strings.Contains(deltaLink, "%24skip") || strings.Contains(deltaLink, "top=") || strings.Contains(deltaLink, "%24top") {
		t.Fatalf("deltaLink carries stale pagination params: %s", deltaLink)
	}
	status, _, body := e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages/delta?$skip=1", "alice-token", nil)
	if status != 400 {
		t.Fatalf("delta with $skip status=%d body=%s", status, body)
	}
	u, err := url.Parse(deltaLink)
	if err != nil {
		t.Fatal(err)
	}
	tok := u.Query().Get("$deltatoken")
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/drafts/messages/delta?$deltatoken="+url.QueryEscape(tok), "alice-token", nil)
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("wrong-scope delta status=%d body=%s", status, body)
	}

	// Incremental changes paginate with $top and terminate with deltaLink.
	user := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := user.StandardFolder(mailbox.FolderInbox)
	if _, err := user.SetFlags(inbox.ID, 1, mailbox.FlagSeen); err != nil {
		t.Fatal(err)
	}
	if _, err := user.SetFlags(inbox.ID, 2, mailbox.FlagFlagged); err != nil {
		t.Fatal(err)
	}
	if _, err := user.AddGeneratedInbox(1200, e.now); err != nil {
		t.Fatal(err)
	}
	next = deltaLink + "&$top=1"
	incPages := 0
	incSeen := map[string]bool{}
	var nextDelta string
	for next != "" && incPages < 20 {
		status, _, body := e.do(t, http.MethodGet, next, "alice-token", nil)
		if status != 200 {
			t.Fatalf("incremental page status=%d body=%s", status, body)
		}
		r := decodeJSON(t, body)
		vals := r["value"].([]any)
		if len(vals) > 1 {
			t.Fatalf("incremental top=1 returned %d", len(vals))
		}
		for _, it := range vals {
			incSeen[it.(map[string]any)["id"].(string)] = true
		}
		incPages++
		if dl, ok := r["@odata.deltaLink"].(string); ok && dl != "" {
			nextDelta = dl
			break
		}
		next, _ = r["@odata.nextLink"].(string)
		if next == "" {
			t.Fatal("missing incremental nextLink")
		}
	}
	if len(incSeen) < 3 || incPages < 3 || nextDelta == "" {
		t.Fatalf("incremental pagination seen=%d pages=%d nextDelta=%q", len(incSeen), incPages, nextDelta)
	}
	status, _, body = e.do(t, http.MethodGet, nextDelta, "alice-token", nil)
	if status != 200 || len(decodeJSON(t, body)["value"].([]any)) != 0 {
		t.Fatalf("delta after catch-up status=%d body=%s", status, body)
	}
}

func TestGraphDeltaIncrementalFilter(t *testing.T) {
	e := startGraph(t, "")
	_, _, body := e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages/delta", "alice-token", nil)
	deltaLink := decodeJSON(t, body)["@odata.deltaLink"].(string)
	user := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := user.StandardFolder(mailbox.FolderInbox)
	if _, err := user.SetFlags(inbox.ID, 1, mailbox.FlagSeen); err != nil {
		t.Fatal(err)
	}
	if _, err := user.SetFlags(inbox.ID, 2, mailbox.FlagFlagged); err != nil {
		t.Fatal(err)
	}
	if _, err := user.AddGeneratedInbox(1200, e.now); err != nil {
		t.Fatal(err)
	}
	filter := url.QueryEscape("isRead eq true")
	status, _, body := e.do(t, http.MethodGet, deltaLink+"&$filter="+filter, "alice-token", nil)
	if status != 200 {
		t.Fatalf("filtered delta status=%d body=%s", status, body)
	}
	vals := decodeJSON(t, body)["value"].([]any)
	if len(vals) != 1 {
		t.Fatalf("filtered delta len=%d body=%s", len(vals), body)
	}
	m := vals[0].(map[string]any)
	if m["isRead"] != true {
		t.Fatalf("filtered delta returned unread item: %v", m)
	}
}

func TestGraphMovedTombstoneUsesOldID(t *testing.T) {
	e := startGraph(t, "")
	_, _, body := e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages/delta", "alice-token", nil)
	deltaLink := decodeJSON(t, body)["@odata.deltaLink"].(string)
	_, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	msgs := decodeJSON(t, body)["value"].([]any)
	oldID := msgs[0].(map[string]any)["id"].(string)
	status, _, body := e.do(t, http.MethodPost, "/v1.0/me/messages/"+oldID+"/move", "alice-token", map[string]any{"destinationId": "deleteditems"})
	if status != 201 {
		t.Fatalf("move status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, deltaLink, "alice-token", nil)
	if status != 200 {
		t.Fatalf("delta status=%d body=%s", status, body)
	}
	found := false
	for _, it := range decodeJSON(t, body)["value"].([]any) {
		m := it.(map[string]any)
		if _, ok := m["@removed"]; ok {
			if m["id"] == oldID {
				found = true
			} else {
				t.Fatalf("tombstone uses id %v, want %s", m["id"], oldID)
			}
		}
	}
	if !found {
		t.Fatalf("moved item tombstone missing old id %s: %s", oldID, body)
	}
}

func TestGraphFolderAttachmentValidation(t *testing.T) {
	e := startGraph(t, "")
	status, _, body := e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "Draft", "isDraft": true,
		"body": map[string]any{"contentType": "text", "content": "draft body"},
	})
	if status != 201 {
		t.Fatalf("create draft status=%d body=%s", status, body)
	}
	draftID := decodeJSON(t, body)["id"].(string)
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/drafts/messages/"+draftID, "alice-token", nil)
	if status != 200 {
		t.Fatalf("draft in drafts status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages/"+draftID, "alice-token", nil)
	if status != 404 || !strings.Contains(string(body), "ErrorItemNotFound") {
		t.Fatalf("draft fetched through inbox status=%d body=%s", status, body)
	}

	user := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := user.StandardFolder(mailbox.FolderInbox)
	mixed := messagegen.Generate(messagegen.Spec{UserSeed: 1, MessageSeed: 2, Size: 12000, Date: e.now, From: "a@b.com", To: "alice@example.com"})
	if _, err := user.Append(inbox.ID, 0, time.Time{}, mixed); err != nil {
		t.Fatal(err)
	}
	_, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	var msgID string
	for _, it := range decodeJSON(t, body)["value"].([]any) {
		m := it.(map[string]any)
		if m["hasAttachments"] == true {
			msgID = m["id"].(string)
		}
	}
	if msgID == "" {
		t.Fatal("mixed message not found")
	}
	_, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/"+msgID+"/attachments", "alice-token", nil)
	atts := decodeJSON(t, body)["value"].([]any)
	if len(atts) != 1 {
		t.Fatalf("attachments=%v", atts)
	}
	attID := atts[0].(map[string]any)["id"].(string)
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/"+draftID+"/attachments/"+attID, "alice-token", nil)
	if status != 404 {
		t.Fatalf("attachment fetched through unrelated message status=%d body=%s", status, body)
	}
}

func TestGraphHeaderInjectionBodyLimitAndPreview(t *testing.T) {
	e := startGraph(t, "")
	status, _, body := e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "Hi", "isDraft": true,
		"body": map[string]any{"contentType": "text", "content": "hello preview"},
	})
	if status != 201 {
		t.Fatalf("create status=%d body=%s", status, body)
	}
	created := decodeJSON(t, body)
	if created["bodyPreview"] == "Hi" || !strings.HasPrefix(created["bodyPreview"].(string), "hello") {
		t.Fatalf("bodyPreview=%v", created["bodyPreview"])
	}
	if _, ok := created["bodyPreviewText"]; ok {
		t.Fatalf("nonstandard bodyPreviewText still returned: %v", created)
	}

	user := e.ms.GetOrCreate("alice@example.com")
	drafts, _ := user.StandardFolder(mailbox.FolderDrafts)
	before, _ := user.Counts(drafts.ID)
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "Hi\r\nX-Evil: yes", "isDraft": true,
		"body": map[string]any{"contentType": "text", "content": "x"},
	})
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("header injection status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "ok", "isDraft": true,
		"toRecipients": []any{map[string]any{"emailAddress": map[string]any{"address": "bob@example.com\r\nCc: evil@example.com"}}},
		"body":         map[string]any{"contentType": "text", "content": "x"},
	})
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("recipient injection status=%d body=%s", status, body)
	}
	after, _ := user.Counts(drafts.ID)
	if after.Messages != before.Messages {
		t.Fatalf("rejected message stored: before=%d after=%d", before.Messages, after.Messages)
	}

	big := strings.Repeat("a", (8<<20)+1024)
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "big", "isDraft": true,
		"body": map[string]any{"contentType": "text", "content": big},
	})
	if status != 413 {
		t.Fatalf("oversized message status=%d body=%.200s", status, body)
	}
	// Oversized token form and batch bodies must also be rejected.
	form := "grant_type=password&username=alice%40example.com&password=" + big
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/oauth2/v2.0/token", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 413 {
		t.Fatalf("oversized token form status=%d", resp.StatusCode)
	}
	status, _, body = e.do(t, http.MethodPost, "/v1.0/$batch", "alice-token", big)
	if status != 413 {
		t.Fatalf("oversized batch status=%d body=%.200s", status, body)
	}
}
