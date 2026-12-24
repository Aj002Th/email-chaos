package ews_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/mailbox"
)

func TestEWSSyncFolderItemsInitialPagination(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	req := func(state string) string {
		s := ""
		if state != "" {
			s = `<m:SyncState>` + state + `</m:SyncState>`
		}
		return `<m:SyncFolderItems><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:SyncFolderId><t:DistinguishedFolderId Id="inbox"/></m:SyncFolderId><m:MaxChangesReturned>2</m:MaxChangesReturned>` + s + `</m:SyncFolderItems>`
	}
	_, body, _ := e.do(t, auth, req(""), false)
	if got := strings.Count(body, "<t:Create>"); got != 2 {
		t.Fatalf("page1 creates=%d body=%s", got, body)
	}
	if !strings.Contains(body, "<m:IncludesLastItemInRange>false</m:IncludesLastItemInRange>") {
		t.Fatalf("page1 should not include last: %s", body)
	}
	seen := map[string]bool{}
	for _, id := range findAttrValues(body, "ItemId", "Id") {
		seen[id] = true
	}
	state := tagText(body, "SyncState")
	for page := 0; page < 1; page++ {
		_, body, _ = e.do(t, auth, req(state), false)
		if got := strings.Count(body, "<t:Create>"); got != 2 {
			t.Fatalf("page2 creates=%d body=%s", got, body)
		}
		if !strings.Contains(body, "<m:IncludesLastItemInRange>false</m:IncludesLastItemInRange>") {
			t.Fatalf("page2 should not include last: %s", body)
		}
		for _, id := range findAttrValues(body, "ItemId", "Id") {
			seen[id] = true
		}
		state = tagText(body, "SyncState")
	}
	_, body, _ = e.do(t, auth, req(state), false)
	if got := strings.Count(body, "<t:Create>"); got != 1 {
		t.Fatalf("page3 creates=%d body=%s", got, body)
	}
	if !strings.Contains(body, "<m:IncludesLastItemInRange>true</m:IncludesLastItemInRange>") {
		t.Fatalf("page3 should include last: %s", body)
	}
	for _, id := range findAttrValues(body, "ItemId", "Id") {
		seen[id] = true
	}
	if len(seen) != 5 {
		t.Fatalf("pagination saw %d unique items, want 5", len(seen))
	}
	// After initial pagination completes, incremental sync from the returned
	// state must still observe changes.
	state = tagText(body, "SyncState")
	u := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	if _, err := u.Append(inbox.ID, 0, time.Time{}, mustRaw(t)); err != nil {
		t.Fatal(err)
	}
	_, body, _ = e.do(t, auth, req(state), false)
	if !strings.Contains(body, "<t:Create>") {
		t.Fatalf("incremental after initial pagination missed new mail: %s", body)
	}
}

func TestEWSMovedTombstoneUsesOldItemID(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	req := func(state string) string {
		s := ""
		if state != "" {
			s = `<m:SyncState>` + state + `</m:SyncState>`
		}
		return `<m:SyncFolderItems><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:SyncFolderId><t:DistinguishedFolderId Id="inbox"/></m:SyncFolderId>` + s + `</m:SyncFolderItems>`
	}
	_, body, _ := e.do(t, auth, req(""), false)
	state := tagText(body, "SyncState")
	ids := findAttrValues(body, "ItemId", "Id")
	if len(ids) == 0 {
		t.Fatalf("no initial item ids: %s", body)
	}
	oldID := ids[0]
	_, mvBody, _ := e.do(t, auth, `<m:MoveItem><m:ToFolderId><t:DistinguishedFolderId Id="deleteditems"/></m:ToFolderId><m:ItemIds><t:ItemId Id="`+oldID+`"/></m:ItemIds></m:MoveItem>`, false)
	if !strings.Contains(mvBody, `ResponseClass="Success"`) {
		t.Fatalf("move failed: %s", mvBody)
	}
	_, body, _ = e.do(t, auth, req(state), false)
	if !strings.Contains(body, `<t:Delete><t:ItemId Id="`+oldID+`"`) {
		t.Fatalf("moved tombstone did not use old item id %q: %s", oldID, body)
	}
}

func TestEWSHeaderInjectionAndPerItemErrors(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	u := e.ms.GetOrCreate("alice@example.com")
	drafts, _ := u.StandardFolder(mailbox.FolderDrafts)
	before, _ := u.Counts(drafts.ID)
	_, body, _ := e.do(t, auth, `<m:CreateItem><m:Items><t:Message><t:Subject>Hi&#13;&#10;X-Injected: yes</t:Subject><t:Body BodyType="Text">body</t:Body></t:Message></m:Items></m:CreateItem>`, false)
	if !strings.Contains(body, `ResponseClass="Error"`) || !strings.Contains(body, "ErrorInvalidRequest") {
		t.Fatalf("header injection not rejected: %s", body)
	}
	after, _ := u.Counts(drafts.ID)
	if after.Messages != before.Messages {
		t.Fatalf("rejected message was stored: before=%d after=%d", before.Messages, after.Messages)
	}
	// DeleteItem reports per-item errors instead of unconditional success.
	_, body, _ = e.do(t, auth, `<m:DeleteItem><m:ItemIds><t:ItemId Id="bad"/></m:ItemIds></m:DeleteItem>`, false)
	if !strings.Contains(body, `ResponseClass="Error"`) || !strings.Contains(body, "ErrorInvalidRequest") {
		t.Fatalf("bad delete id body=%s", body)
	}
	missing := base64.RawURLEncoding.EncodeToString([]byte("m|inbox|999999"))
	_, body, _ = e.do(t, auth, `<m:DeleteItem><m:ItemIds><t:ItemId Id="`+missing+`"/></m:ItemIds></m:DeleteItem>`, false)
	if !strings.Contains(body, `ResponseClass="Error"`) || !strings.Contains(body, "ErrorItemNotFound") {
		t.Fatalf("missing delete body=%s", body)
	}
	_, body, _ = e.do(t, auth, `<m:MoveItem><m:ToFolderId><t:DistinguishedFolderId Id="deleteditems"/></m:ToFolderId><m:ItemIds><t:ItemId Id="`+missing+`"/></m:ItemIds></m:MoveItem>`, false)
	if !strings.Contains(body, `ResponseClass="Error"`) || !strings.Contains(body, "ErrorItemNotFound") {
		t.Fatalf("missing move body=%s", body)
	}
}

func TestEWSSubscriptionOwnership(t *testing.T) {
	e := startEWS(t, "")
	alice := basicAuth("alice@example.com", "secret")
	bob := basicAuth("bob@example.com", "secret")
	_, body, _ := e.do(t, alice, `<m:Subscribe><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds><m:EventTypes><t:EventType>NewMailEvent</t:EventType></m:EventTypes><m:Timeout>1</m:Timeout></m:Subscribe>`, false)
	subID := tagText(body, "SubscriptionId")
	if subID == "" {
		t.Fatalf("subscribe body=%s", body)
	}
	_, body, _ = e.do(t, bob, `<m:Unsubscribe><m:SubscriptionId>`+subID+`</m:SubscriptionId></m:Unsubscribe>`, false)
	if !strings.Contains(body, "ErrorInvalidSubscription") {
		t.Fatalf("bob unsubscribed alice: %s", body)
	}
	_, body, _ = e.do(t, bob, `<m:GetEvents><m:SubscriptionId>`+subID+`</m:SubscriptionId><m:Timeout>1</m:Timeout></m:GetEvents>`, false)
	if !strings.Contains(body, "ErrorInvalidSubscription") {
		t.Fatalf("bob read alice events: %s", body)
	}
	_, body, _ = e.do(t, alice, `<m:Unsubscribe><m:SubscriptionId>`+subID+`</m:SubscriptionId></m:Unsubscribe>`, false)
	if !strings.Contains(body, `ResponseClass="Success"`) {
		t.Fatalf("alice unsubscribe failed: %s", body)
	}
}

func TestEWSFindFolderInvalidParentAndAndRestriction(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	_, body, _ := e.do(t, auth, `<m:FindFolder><m:ParentFolderIds><t:FolderId Id="missing"/></m:ParentFolderIds></m:FindFolder>`, false)
	if !strings.Contains(body, `ResponseClass="Error"`) || !strings.Contains(body, "ErrorFolderNotFound") {
		t.Fatalf("invalid FindFolder parent accepted: %s", body)
	}
	_, body, _ = e.do(t, auth, `<m:FindItem><m:Restriction><t:And><t:IsEqualTo><t:FieldURI FieldURI="message:IsRead"/><t:FieldValue>false</t:FieldValue></t:IsEqualTo><t:Contains><t:FieldURI FieldURI="message:Subject"/><t:Constant>mail-chaos</t:Constant></t:Contains></t:And></m:Restriction><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`, false)
	if !strings.Contains(body, `TotalItemsInView="5"`) {
		t.Fatalf("And restriction body=%s", body)
	}
}
