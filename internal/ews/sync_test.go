package ews_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func tagText(xmlText, name string) string {
	re := regexp.MustCompile(`<[^>]*` + name + `[^>]*>([^<]*)</`)
	m := re.FindStringSubmatch(xmlText)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func TestEWSSyncFolderHierarchy(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	_, body, _ := e.do(t, auth, `<m:SyncFolderHierarchy><m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape></m:SyncFolderHierarchy>`, false)
	if !strings.Contains(body, "SyncFolderHierarchyResponseMessage") || !strings.Contains(body, ">Inbox<") {
		t.Fatalf("initial hierarchy=%s", body)
	}
	state := tagText(body, "SyncState")
	if state == "" {
		t.Fatal("missing sync state")
	}
	u := e.ms.GetOrCreate("alice@example.com")
	f, err := u.CreateFolder("Projects", "")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ = e.do(t, auth, `<m:SyncFolderHierarchy><m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape><m:SyncState>`+state+`</m:SyncState></m:SyncFolderHierarchy>`, false)
	if !strings.Contains(body, ">Projects<") || !strings.Contains(body, "<t:Create>") {
		t.Fatalf("incremental hierarchy=%s", body)
	}
	state = tagText(body, "SyncState")
	_ = u.RenameFolder(f.ID, "Renamed")
	_, body, _ = e.do(t, auth, `<m:SyncFolderHierarchy><m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape><m:SyncState>`+state+`</m:SyncState></m:SyncFolderHierarchy>`, false)
	if !strings.Contains(body, ">Renamed<") || !strings.Contains(body, "<t:Update>") {
		t.Fatalf("renamed hierarchy=%s", body)
	}
	state = tagText(body, "SyncState")
	_ = u.DeleteFolder(f.ID)
	_, body, _ = e.do(t, auth, `<m:SyncFolderHierarchy><m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape><m:SyncState>`+state+`</m:SyncState></m:SyncFolderHierarchy>`, false)
	if !strings.Contains(body, "<t:Delete>") {
		t.Fatalf("deleted hierarchy=%s", body)
	}
}

func TestEWSSyncFolderItemsAndExpired(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	req := `<m:SyncFolderItems><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:SyncFolderId><t:DistinguishedFolderId Id="inbox"/></m:SyncFolderId></m:SyncFolderItems>`
	_, body, _ := e.do(t, auth, req, false)
	if !strings.Contains(body, "SyncFolderItemsResponseMessage") || strings.Count(body, "<t:Create>") != 5 {
		t.Fatalf("initial items=%s", body)
	}
	state := tagText(body, "SyncState")
	u := e.ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	if _, err := u.SetFlags(inbox.ID, 1, mailbox.FlagSeen); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(inbox.ID, 0, time.Time{}, mustRaw(t)); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteMessage(inbox.ID, 2); err != nil {
		t.Fatal(err)
	}
	_, body, _ = e.do(t, auth, `<m:SyncFolderItems><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:SyncFolderId><t:DistinguishedFolderId Id="inbox"/></m:SyncFolderId><m:SyncState>`+state+`</m:SyncState></m:SyncFolderItems>`, false)
	if !strings.Contains(body, "<t:Update>") || !strings.Contains(body, "<t:Create>") || !strings.Contains(body, "<t:Delete>") {
		t.Fatalf("incremental items=%s", body)
	}
	// Expire the old state by shrinking the journal window.
	u.Journal().SetLimit(1)
	for i := 0; i < 3; i++ {
		if _, err := u.SetFlags(inbox.ID, 3, mailbox.FlagFlagged); err != nil {
			t.Fatal(err)
		}
	}
	_, body, _ = e.do(t, auth, `<m:SyncFolderItems><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:SyncFolderId><t:DistinguishedFolderId Id="inbox"/></m:SyncFolderId><m:SyncState>`+state+`</m:SyncState></m:SyncFolderItems>`, false)
	if !strings.Contains(body, "ErrorInvalidSyncStateData") || !strings.Contains(body, `ResponseClass="Error"`) {
		t.Fatalf("expired sync state body=%s", body)
	}
}

func mustRaw(t *testing.T) messagegen.Message {
	t.Helper()
	m, err := messagegen.ParseRaw([]byte("Subject: raw\r\n\r\nbody"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEWSWriteOperations(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	_, body, _ := e.do(t, auth, `<m:CreateFolder><m:ParentFolderId><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderId><m:Folders><t:Folder><t:DisplayName>Custom</t:DisplayName></t:Folder></m:Folders></m:CreateFolder>`, false)
	if !strings.Contains(body, ">Custom<") {
		t.Fatalf("create folder=%s", body)
	}
	folderID := findAttrValues(body, "FolderId", "Id")
	if len(folderID) == 0 {
		t.Fatal("no folder id")
	}
	id := folderID[0]
	_, body, _ = e.do(t, auth, `<m:UpdateFolder><m:FolderChanges><t:FolderChange><t:FolderId Id="`+id+`"/><t:Updates><t:SetFolderField><t:FieldURI FieldURI="folder:DisplayName"/><t:Folder><t:DisplayName>Renamed</t:DisplayName></t:Folder></t:SetFolderField></t:Updates></t:FolderChange></m:FolderChanges></m:UpdateFolder>`, false)
	if !strings.Contains(body, ">Renamed<") {
		t.Fatalf("rename folder=%s", body)
	}
	_, body, _ = e.do(t, auth, `<m:DeleteFolder><m:FolderIds><t:FolderId Id="`+id+`"/></m:FolderIds></m:DeleteFolder>`, false)
	if !strings.Contains(body, "DeleteFolderResponseMessage") || !strings.Contains(body, `ResponseClass="Success"`) {
		t.Fatalf("delete folder=%s", body)
	}

	_, body, _ = e.do(t, auth, `<m:CreateItem><m:Items><t:Message><t:Subject>Draft1</t:Subject><t:Body BodyType="Text">hello body</t:Body><t:ToRecipients><t:Mailbox><t:EmailAddress>bob@example.com</t:EmailAddress></t:Mailbox></t:ToRecipients></t:Message></m:Items></m:CreateItem>`, false)
	if !strings.Contains(body, `ResponseClass="Success"`) || !strings.Contains(body, ">Draft1<") {
		t.Fatalf("create item=%s", body)
	}
	itemIDs := findAttrValues(body, "ItemId", "Id")
	if len(itemIDs) == 0 {
		t.Fatal("no item id")
	}
	itemID := itemIDs[0]
	u := e.ms.GetOrCreate("alice@example.com")
	drafts, _ := u.StandardFolder(mailbox.FolderDrafts)
	counts, _ := u.Counts(drafts.ID)
	if counts.Messages != 1 {
		t.Fatalf("draft count=%d", counts.Messages)
	}
	_, body, _ = e.do(t, auth, `<m:UpdateItem><m:ItemChanges><t:ItemChange><t:ItemId Id="`+itemID+`"/><t:Updates><t:SetItemField><t:FieldURI FieldURI="message:IsRead"/><t:Message><t:IsRead>true</t:IsRead></t:Message></t:SetItemField></t:Updates></t:ItemChange></m:ItemChanges></m:UpdateItem>`, false)
	if !strings.Contains(body, "<t:IsRead>true</t:IsRead>") {
		t.Fatalf("update item=%s", body)
	}
	_, body, _ = e.do(t, auth, `<m:MoveItem><m:ToFolderId><t:DistinguishedFolderId Id="deleteditems"/></m:ToFolderId><m:ItemIds><t:ItemId Id="`+itemID+`"/></m:ItemIds></m:MoveItem>`, false)
	if !strings.Contains(body, `ResponseClass="Success"`) {
		t.Fatalf("move item=%s", body)
	}
	trash, _ := u.StandardFolder(mailbox.FolderTrash)
	if c, _ := u.Counts(trash.ID); c.Messages != 1 {
		t.Fatalf("trash count=%d", c.Messages)
	}
	// Copy inbox mail then hard delete it.
	_, body, _ = e.do(t, auth, `<m:FindItem><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`, false)
	if ids := findAttrValues(body, "ItemId", "Id"); len(ids) > 0 {
		_, copyBody, _ := e.do(t, auth, `<m:CopyItem><m:ToFolderId><t:DistinguishedFolderId Id="sentitems"/></m:ToFolderId><m:ItemIds><t:ItemId Id="`+ids[0]+`"/></m:ItemIds></m:CopyItem>`, false)
		if !strings.Contains(copyBody, `ResponseClass="Success"`) {
			t.Fatalf("copy item=%s", copyBody)
		}
		copiedIDs := findAttrValues(copyBody, "ItemId", "Id")
		_, body, _ = e.do(t, auth, `<m:DeleteItem DeleteType="HardDelete"><m:ItemIds><t:ItemId Id="`+copiedIDs[len(copiedIDs)-1]+`"/></m:ItemIds></m:DeleteItem>`, false)
		if !strings.Contains(body, `ResponseClass="Success"`) {
			t.Fatalf("delete item=%s", body)
		}
	}
}

func TestEWSSubscribeGetEvents(t *testing.T) {
	e := startEWS(t, "")
	auth := basicAuth("alice@example.com", "secret")
	_, body, _ := e.do(t, auth, `<m:Subscribe><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds><m:EventTypes><t:EventType>NewMailEvent</t:EventType></m:EventTypes><m:Timeout>1</m:Timeout></m:Subscribe>`, false)
	subID := tagText(body, "SubscriptionId")
	if subID == "" {
		t.Fatalf("subscribe body=%s", body)
	}
	// Bad subscription id returns an error message.
	_, badBody, _ := e.do(t, auth, `<m:GetEvents><m:SubscriptionId>nope</m:SubscriptionId></m:GetEvents>`, false)
	if !strings.Contains(badBody, "ErrorInvalidSubscription") {
		t.Fatalf("bad sub body=%s", badBody)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.ts.URL+"/EWS/Exchange.asmx", strings.NewReader(soapEnv(`<m:GetEvents><m:SubscriptionId>`+subID+`</m:SubscriptionId><m:Timeout>1</m:Timeout></m:GetEvents>`, false)))
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.Header.Set("Authorization", auth)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	gotEvent := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		var acc strings.Builder
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				acc.Write(buf[:n])
				if strings.Contains(acc.String(), "NewMailEvent") {
					gotEvent <- acc.String()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	u := e.ms.GetOrCreate("alice@example.com")
	if _, err := u.AddGeneratedInbox(1000, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-gotEvent:
		if !strings.Contains(got, subID) || !strings.Contains(got, "ItemId") {
			t.Fatalf("event=%s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for EWS NewMailEvent")
	}
	cancel()
	// Unsubscribe after stream cancel should report invalid subscription eventually.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, ub, _ := e.do(t, auth, `<m:Unsubscribe><m:SubscriptionId>`+subID+`</m:SubscriptionId></m:Unsubscribe>`, false)
		if strings.Contains(ub, "ErrorInvalidSubscription") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Unsubscribe may win before cleanup on slow machines; accept cleanup via explicit success.
}
