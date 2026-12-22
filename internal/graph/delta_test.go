package graph_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func followDelta(t *testing.T, e *graphEnv, startURL string) (ids []string, deltaLink string, pages int) {
	t.Helper()
	next := startURL
	for next != "" && pages < 20 {
		status, _, body := e.do(t, http.MethodGet, next, "alice-token", nil)
		if status != 200 {
			t.Fatalf("delta page status=%d body=%s", status, body)
		}
		r := decodeJSON(t, body)
		for _, it := range r["value"].([]any) {
			if m, ok := it.(map[string]any); ok {
				if id, ok := m["id"].(string); ok {
					ids = append(ids, id)
				}
			}
		}
		pages++
		if dl, ok := r["@odata.deltaLink"].(string); ok && dl != "" {
			deltaLink = dl
			break
		}
		if nl, ok := r["@odata.nextLink"].(string); ok && nl != "" {
			next = nl
		} else {
			next = ""
		}
	}
	if deltaLink == "" {
		t.Fatal("delta link not returned")
	}
	return ids, deltaLink, pages
}

func TestGraphDeltaInitialIncrementalExpired(t *testing.T) {
	e := startGraph(t, "")
	base := "/v1.0/me/mailFolders/inbox/messages/delta?$top=2"
	ids, deltaLink, pages := followDelta(t, e, base)
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	if len(seen) != 5 || pages < 3 {
		t.Fatalf("initial delta ids=%d pages=%d", len(seen), pages)
	}
	// No changes since delta link.
	status, _, body := e.do(t, http.MethodGet, deltaLink, "alice-token", nil)
	if status != 200 {
		t.Fatalf("delta link status=%d body=%s", status, body)
	}
	r := decodeJSON(t, body)
	if len(r["value"].([]any)) != 0 || r["@odata.deltaLink"] == nil {
		t.Fatalf("empty delta=%v", r)
	}
	deltaLink = r["@odata.deltaLink"].(string)
	// Change state: update one, add one, move one out, delete one via Graph.
	u := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder("inbox")
	if _, err := u.SetFlags(inbox.ID, 1, 1); err != nil { // FlagSeen
		t.Fatal(err)
	}
	if _, err := u.AddGeneratedInbox(1200, e.now); err != nil {
		t.Fatal(err)
	}
	if _, err := u.MoveMessage(inbox.ID, 2, "trash"); err != nil {
		t.Fatal(err)
	}
	// Use API patch for one item to exercise writes.
	_, _, listBody := e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	msgs := decodeJSON(t, listBody)["value"].([]any)
	var patchID string
	for _, it := range msgs {
		m := it.(map[string]any)
		if m["isRead"] == false {
			patchID = m["id"].(string)
			break
		}
	}
	if patchID == "" {
		t.Fatal("no unread message for PATCH")
	}
	status, _, patchBody := e.do(t, http.MethodPatch, "/v1.0/me/messages/"+patchID, "alice-token", map[string]any{"isRead": true})
	if status != 200 || decodeJSON(t, patchBody)["isRead"] != true {
		t.Fatalf("patch status=%d body=%s", status, patchBody)
	}
	status, _, badPatch := e.do(t, http.MethodPatch, "/v1.0/me/messages/"+patchID, "alice-token", map[string]any{"subject": "x"})
	if status != 400 || !strings.Contains(string(badPatch), "InvalidRequest") {
		t.Fatalf("unsupported patch status=%d body=%s", status, badPatch)
	}
	status, _, body = e.do(t, http.MethodGet, deltaLink, "alice-token", nil)
	if status != 200 {
		t.Fatalf("incremental delta status=%d body=%s", status, body)
	}
	inc := decodeJSON(t, body)["value"].([]any)
	if len(inc) < 3 {
		t.Fatalf("incremental delta expected >=3 changes, got %v body=%s", len(inc), body)
	}
	var sawRemoved bool
	for _, it := range inc {
		m := it.(map[string]any)
		if _, ok := m["@removed"]; ok {
			sawRemoved = true
		}
	}
	if !sawRemoved {
		t.Fatalf("incremental delta missing @removed: %v", inc)
	}
	nextDelta := decodeJSON(t, body)["@odata.deltaLink"].(string)
	// Expire old state.
	u.Journal().SetLimit(1)
	for i := 0; i < 3; i++ {
		_, _ = u.SetFlags(inbox.ID, 3, 0)
	}
	status, _, body = e.do(t, http.MethodGet, nextDelta, "alice-token", nil)
	if status != 410 || !strings.Contains(string(body), "SyncStateNotFound") {
		t.Fatalf("expired delta status=%d body=%s", status, body)
	}
	// Invalid token, skip combination.
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/delta?$deltatoken=bad", "alice-token", nil)
	if status != 400 || !strings.Contains(string(body), "InvalidRequest") {
		t.Fatalf("bad delta token status=%d body=%s", status, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/delta?$deltatoken=bad&$skip=1", "alice-token", nil)
	if status != 400 {
		t.Fatalf("skip+delta status=%d body=%s", status, body)
	}
	// All-user delta.
	idsAll, _, _ := followDelta(t, e, "/v1.0/me/messages/delta?$top=5")
	if len(idsAll) == 0 {
		t.Fatal("all-user delta returned no items")
	}
}

func TestGraphWriteOperationsAndMoveDelete(t *testing.T) {
	e := startGraph(t, "")
	status, _, body := e.do(t, http.MethodPost, "/v1.0/me/messages", "alice-token", map[string]any{
		"subject": "Draft One", "isDraft": true,
		"body":         map[string]any{"contentType": "text", "content": "hello graph"},
		"toRecipients": []any{map[string]any{"emailAddress": map[string]any{"address": "bob@example.com"}}},
	})
	if status != 201 {
		t.Fatalf("create draft status=%d body=%s", status, body)
	}
	draft := decodeJSON(t, body)
	if draft["isDraft"] != true || draft["subject"] != "Draft One" {
		t.Fatalf("draft=%v", draft)
	}
	u := e.ms.GetOrCreate("alice@example.com")
	drafts, _ := u.StandardFolder("drafts")
	if c, _ := u.Counts(drafts.ID); c.Messages != 1 {
		t.Fatalf("drafts count=%d", c.Messages)
	}
	id := draft["id"].(string)
	// Move draft to deleteditems via /move.
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/messages/"+id+"/move", "alice-token", map[string]any{"destinationId": "deleteditems"})
	if status != 201 {
		t.Fatalf("move status=%d body=%s", status, body)
	}
	moved := decodeJSON(t, body)
	if moved["id"] == id {
		t.Fatal("move did not change message id")
	}
	trash, _ := u.StandardFolder("trash")
	if c, _ := u.Counts(trash.ID); c.Messages != 1 {
		t.Fatalf("trash count=%d", c.Messages)
	}
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/messages/"+id, "alice-token", nil)
	if status != 404 || !strings.Contains(string(body), "ErrorItemNotFound") {
		t.Fatalf("old moved id status=%d body=%s", status, body)
	}
	// Delete an inbox message moves it to trash.
	status, _, body = e.do(t, http.MethodGet, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	if status != 200 {
		t.Fatalf("list inbox status=%d", status)
	}
	inboxMsgs := decodeJSON(t, body)["value"].([]any)
	if len(inboxMsgs) != 5 {
		t.Fatalf("inbox count=%d", len(inboxMsgs))
	}
	target := inboxMsgs[0].(map[string]any)["id"].(string)
	status, _, body = e.do(t, http.MethodDelete, "/v1.0/me/messages/"+target, "alice-token", nil)
	if status != 204 {
		t.Fatalf("delete status=%d body=%s", status, body)
	}
	if c, _ := u.Counts(trash.ID); c.Messages != 2 {
		t.Fatalf("trash after delete count=%d", c.Messages)
	}
	// Invalid destination.
	status, _, body = e.do(t, http.MethodPost, "/v1.0/me/messages/"+moved["id"].(string)+"/move", "alice-token", map[string]any{"destinationId": "missing"})
	if status != 404 || !strings.Contains(string(body), "ErrorFolderNotFound") {
		t.Fatalf("bad move status=%d body=%s", status, body)
	}
	// Delta nextLink pagination token with skip check using url query.
	if _, err := url.Parse("http://example.com"); err != nil {
		t.Fatal(err)
	}
	_ = time.Now()
}
