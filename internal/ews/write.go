package ews

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mail-chaos/internal/changes"
	"mail-chaos/internal/config"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func encSync(prefix string, seq uint64) string {
	return prefix + ":" + strconv.FormatUint(seq, 10)
}

func decSync(s string, wantPrefix string) (uint64, bool) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 || parts[0] != wantPrefix {
		return 0, false
	}
	seq, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return seq, true
}

func (s *Server) opSyncFolderHierarchy(actionNode *xmlNode, user *mailbox.User) string {
	var changesXML strings.Builder
	var newSeq uint64
	if st := actionNode.find("SyncState"); st != nil && strings.TrimSpace(st.text()) != "" {
		seq, ok := decSync(st.text(), "h")
		if !ok {
			return itemResponseError("SyncFolderHierarchy", "ErrorInvalidSyncStateData", "invalid sync state")
		}
		entries, snapshotSeq, ok := user.Journal().SinceSeq(seq)
		if !ok {
			return itemResponseError("SyncFolderHierarchy", "ErrorInvalidSyncStateData", "sync state expired")
		}
		for _, e := range entries {
			if e.Kind != changes.FolderChanged {
				continue
			}
			switch e.FolderOp {
			case "deleted":
				changesXML.WriteString(fmt.Sprintf(`<t:Delete><t:FolderId Id="%s"/></t:Delete>`, esc(e.FolderID)))
			case "created", "renamed":
				f, ok := user.Folder(e.FolderID)
				if !ok {
					continue
				}
				tag := "Update"
				if e.FolderOp == "created" {
					tag = "Create"
				}
				changesXML.WriteString(fmt.Sprintf(`<t:%s>%s</t:%s>`, tag, folderXML(user, f), tag))
			}
		}
		newSeq = snapshotSeq
	} else {
		baseSeq := user.Journal().CurrentSeq()
		for _, f := range user.Folders() {
			changesXML.WriteString(fmt.Sprintf(`<t:Create>%s</t:Create>`, folderXML(user, f)))
		}
		newSeq = baseSeq
	}
	return fmt.Sprintf(`<m:SyncFolderHierarchyResponse><m:ResponseMessages><m:SyncFolderHierarchyResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SyncState>%s</m:SyncState><m:Changes>%s</m:Changes></m:SyncFolderHierarchyResponseMessage></m:ResponseMessages></m:SyncFolderHierarchyResponse>`,
		esc(encSync("h", newSeq)), changesXML.String())
}

func decInitialSync(s string) (uint64, int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 || parts[0] != "p" {
		return 0, 0, false
	}
	seq, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	off, err := strconv.Atoi(parts[2])
	if err != nil || off < 0 {
		return 0, 0, false
	}
	return seq, off, true
}

func encInitialSync(seq uint64, offset int) string {
	return fmt.Sprintf("p:%d:%d", seq, offset)
}

func initialFolderItems(user *mailbox.User, folderID string) []string {
	var items []string
	_ = user.Iterate(folderID, func(m mailbox.MessageMeta) bool {
		if _, content, err := user.MessageByID(m.ID); err == nil {
			items = append(items, itemXML(user, m, content, false, ""))
		}
		return true
	})
	return items
}

func (s *Server) opSyncFolderItems(actionNode *xmlNode, user *mailbox.User) string {
	folder, err := resolveFolderRef(user, actionNode)
	if err != nil {
		return itemResponseError("SyncFolderItems", "ErrorFolderNotFound", "folder not found")
	}
	maxChanges := 0
	if n := actionNode.find("MaxChangesReturned"); n != nil {
		if v, err := strconv.Atoi(n.text()); err == nil && v > 0 {
			maxChanges = v
		}
	}
	type changeItem struct {
		kind string // create, update, delete
		xml  string
		seq  uint64
	}
	var items []changeItem
	includesLast := true
	stateToken := ""
	syncState := ""
	if st := actionNode.find("SyncState"); st != nil {
		syncState = strings.TrimSpace(st.text())
	}
	if seq, ok := decSync(syncState, "i"); ok {
		entries, snapshotSeq, ok := user.Journal().SinceSeq(seq)
		if !ok {
			return itemResponseError("SyncFolderItems", "ErrorInvalidSyncStateData", "sync state expired")
		}
		for _, e := range entries {
			switch e.Kind {
			case changes.MailAdded:
				if e.FolderID != folder.ID {
					continue
				}
				meta, content, err := user.MessageByID(mailbox.MessageID(e.MessageID))
				if err != nil {
					continue
				}
				items = append(items, changeItem{"create", itemXML(user, meta, content, false, ""), e.Seq})
			case changes.MailUpdated:
				if e.FolderID != folder.ID {
					continue
				}
				meta, content, err := user.MessageByID(mailbox.MessageID(e.MessageID))
				if err != nil {
					continue
				}
				items = append(items, changeItem{"update", itemXML(user, meta, content, false, ""), e.Seq})
			case changes.MailRemoved:
				if e.FolderID != folder.ID {
					continue
				}
				id := encItemID(e.FolderID, mailbox.MessageID(e.MessageID))
				items = append(items, changeItem{"delete", fmt.Sprintf(`<t:ItemId Id="%s" ChangeKey="%d"/>`, esc(id), e.Version), e.Seq})
			case changes.MailMoved:
				if e.OldFolderID == folder.ID {
					oldID := e.OldMessageID
					if oldID == 0 {
						oldID = e.MessageID
					}
					id := encItemID(e.OldFolderID, mailbox.MessageID(oldID))
					items = append(items, changeItem{"delete", fmt.Sprintf(`<t:ItemId Id="%s" ChangeKey="%d"/>`, esc(id), e.Version), e.Seq})
				}
				if e.FolderID == folder.ID {
					meta, content, err := user.MessageByID(mailbox.MessageID(e.MessageID))
					if err == nil {
						items = append(items, changeItem{"create", itemXML(user, meta, content, false, ""), e.Seq})
					}
				}
			}
		}
		stateToken = encSync("i", snapshotSeq)
		if maxChanges > 0 && len(items) > maxChanges {
			items = items[:maxChanges]
			stateToken = encSync("i", items[len(items)-1].seq)
			includesLast = false
		}
	} else if baseSeq, offset, ok := decInitialSync(syncState); ok {
		initial := initialFolderItems(user, folder.ID)
		if offset > len(initial) {
			offset = len(initial)
		}
		end := len(initial)
		if maxChanges > 0 && offset+maxChanges < end {
			end = offset + maxChanges
		}
		for _, x := range initial[offset:end] {
			items = append(items, changeItem{"create", x, 0})
		}
		if end < len(initial) {
			includesLast = false
			stateToken = encInitialSync(baseSeq, end)
		} else {
			stateToken = encSync("i", baseSeq)
		}
	} else if syncState != "" {
		return itemResponseError("SyncFolderItems", "ErrorInvalidSyncStateData", "invalid sync state")
	} else {
		baseSeq := user.Journal().CurrentSeq()
		initial := initialFolderItems(user, folder.ID)
		end := len(initial)
		if maxChanges > 0 && maxChanges < end {
			end = maxChanges
			includesLast = false
			stateToken = encInitialSync(baseSeq, end)
		} else {
			stateToken = encSync("i", baseSeq)
		}
		for _, x := range initial[:end] {
			items = append(items, changeItem{"create", x, 0})
		}
	}
	var body strings.Builder
	for _, it := range items {
		switch it.kind {
		case "create":
			body.WriteString(`<t:Create>` + it.xml + `</t:Create>`)
		case "update":
			body.WriteString(`<t:Update>` + it.xml + `</t:Update>`)
		case "delete":
			body.WriteString(`<t:Delete>` + it.xml + `</t:Delete>`)
		}
	}
	return fmt.Sprintf(`<m:SyncFolderItemsResponse><m:ResponseMessages><m:SyncFolderItemsResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SyncState>%s</m:SyncState><m:IncludesLastItemInRange>%t</m:IncludesLastItemInRange><m:Changes>%s</m:Changes></m:SyncFolderItemsResponseMessage></m:ResponseMessages></m:SyncFolderItemsResponse>`,
		esc(stateToken), includesLast, body.String())
}

func (s *Server) opSubscribe(actionNode *xmlNode, user *mailbox.User, email string) string {
	id := randomID()
	now := time.Now()
	s.mu.Lock()
	for key, sub := range s.subs {
		if now.After(sub.expires) {
			delete(s.subs, key)
		}
	}
	s.subs[id] = &subscription{id: id, email: email, expires: now.Add(5 * time.Minute)}
	s.mu.Unlock()
	return fmt.Sprintf(`<m:SubscribeResponse><m:ResponseMessages><m:SubscribeResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SubscriptionId>%s</m:SubscriptionId></m:SubscribeResponseMessage></m:ResponseMessages></m:SubscribeResponse>`, esc(id))
}

func (s *Server) opUnsubscribe(actionNode *xmlNode, email string) string {
	id := actionNode.find("SubscriptionId")
	subID := ""
	if id != nil {
		subID = id.text()
	}
	now := time.Now()
	s.mu.Lock()
	sub, ok := s.subs[subID]
	if ok && (now.After(sub.expires) || sub.email != email) {
		ok = false
	}
	if ok {
		delete(s.subs, subID)
	}
	s.mu.Unlock()
	if !ok {
		return itemResponseError("Unsubscribe", "ErrorInvalidSubscription", "subscription not found")
	}
	return `<m:UnsubscribeResponse><m:ResponseMessages><m:UnsubscribeResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:UnsubscribeResponseMessage></m:ResponseMessages></m:UnsubscribeResponse>`
}

func (s *Server) opGetEvents(w http.ResponseWriter, r *http.Request, actionNode *xmlNode, user *mailbox.User, email string, cfg config.Config) {
	subNode := actionNode.find("SubscriptionId")
	subID := ""
	if subNode != nil {
		subID = subNode.text()
	}
	now := time.Now()
	s.mu.Lock()
	sub := s.subs[subID]
	if sub != nil && (now.After(sub.expires) || sub.email != email) {
		sub = nil
	}
	s.mu.Unlock()
	if sub == nil {
		s.writeSOAP(w, r, false, http.StatusOK, soapEnvelope(false, cfg.Protocols.EWS.ExchangeVersion, itemResponseError("GetEvents", "ErrorInvalidSubscription", "subscription not found")))
		return
	}
	timeout := time.Minute
	if n := actionNode.find("Timeout"); n != nil {
		if mins, err := strconv.Atoi(n.text()); err == nil && mins > 0 {
			timeout = time.Duration(mins) * time.Minute
		}
	}
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	prefix := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="%s" xmlns:m="%s" xmlns:t="%s"><s:Body><m:GetEventsResponse><m:ResponseMessages><m:GetEventsResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode>`, nsSoap11, nsMsgs, nsTypes)
	_, _ = w.Write([]byte(prefix))
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	subUser := s.ms.GetOrCreate(sub.email)
	ch, cancel := subUser.Journal().Subscribe(32)
	defer cancel()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	heartbeat := time.NewTicker(s.EventHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			s.removeSub(subID)
			return
		case <-deadline.C:
			s.removeSub(subID)
			_, _ = w.Write([]byte(`</m:GetEventsResponseMessage></m:ResponseMessages></m:GetEventsResponse></s:Body></s:Envelope>`))
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(`<!-- heartbeat -->`)); err != nil {
				s.removeSub(subID)
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		case e := <-ch:
			if e.Kind != changes.MailAdded {
				continue
			}
			itemID := encItemID(e.FolderID, mailbox.MessageID(e.MessageID))
			notif := fmt.Sprintf(`<m:Notification><m:SubscriptionId>%s</m:SubscriptionId><m:PreviousWatermark>%d</m:PreviousWatermark><m:MoreEvents>false</m:MoreEvents><m:NewMailEvent><t:Watermark>%d</t:Watermark><t:TimeStamp>%s</t:TimeStamp><t:ItemId Id="%s" ChangeKey="%d"/><t:ParentFolderId Id="%s"/></m:NewMailEvent></m:Notification>`,
				esc(subID), e.Seq-1, e.Seq, time.Now().UTC().Format(time.RFC3339), esc(itemID), e.Version, esc(e.FolderID))
			if _, err := w.Write([]byte(notif)); err != nil {
				s.removeSub(subID)
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		}
	}
}

func (s *Server) removeSub(id string) {
	s.mu.Lock()
	delete(s.subs, id)
	s.mu.Unlock()
}

func (s *Server) opFolderWrite(action string, actionNode *xmlNode, user *mailbox.User) string {
	switch action {
	case "CreateFolder":
		name := ""
		if n := actionNode.find("DisplayName"); n != nil {
			name = n.text()
		}
		parent := ""
		if p := actionNode.find("ParentFolderId"); p != nil {
			if pf, err := resolveFolderRef(user, p); err == nil {
				parent = pf.ID
			}
		}
		f, err := user.CreateFolder(name, parent)
		if err != nil {
			return itemResponseError(action, "ErrorInvalidOperation", err.Error())
		}
		return fmt.Sprintf(`<m:CreateFolderResponse><m:ResponseMessages><m:CreateFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Folders>%s</m:Folders></m:CreateFolderResponseMessage></m:ResponseMessages></m:CreateFolderResponse>`, folderXML(user, f))
	case "UpdateFolder":
		f, err := resolveFolderRef(user, actionNode)
		if err != nil {
			return itemResponseError(action, "ErrorFolderNotFound", "folder not found")
		}
		if n := actionNode.find("DisplayName"); n != nil {
			if err := user.RenameFolder(f.ID, n.text()); err != nil {
				return itemResponseError(action, "ErrorInvalidOperation", err.Error())
			}
		}
		f, _ = user.Folder(f.ID)
		return fmt.Sprintf(`<m:UpdateFolderResponse><m:ResponseMessages><m:UpdateFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Folders>%s</m:Folders></m:UpdateFolderResponseMessage></m:ResponseMessages></m:UpdateFolderResponse>`, folderXML(user, f))
	default: // DeleteFolder
		f, err := resolveFolderRef(user, actionNode)
		if err != nil {
			return itemResponseError(action, "ErrorFolderNotFound", "folder not found")
		}
		if err := user.DeleteFolder(f.ID); err != nil {
			return itemResponseError(action, "ErrorInvalidOperation", err.Error())
		}
		return `<m:DeleteFolderResponse><m:ResponseMessages><m:DeleteFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:DeleteFolderResponseMessage></m:ResponseMessages></m:DeleteFolderResponse>`
	}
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

func (s *Server) opItemWrite(action string, actionNode *xmlNode, user *mailbox.User) string {
	switch action {
	case "CreateItem":
		msg := actionNode.find("Message")
		if msg == nil {
			msg = actionNode
		}
		subject := ""
		if n := msg.find("Subject"); n != nil {
			subject = n.text()
		}
		to := ""
		if n := msg.find("ToRecipients"); n != nil {
			if e := n.find("EmailAddress"); e != nil {
				to = e.text()
			}
		}
		from := ""
		if n := msg.find("From"); n != nil {
			if e := n.find("EmailAddress"); e != nil {
				from = e.text()
			}
		}
		if !validHeaderValue(subject) || !validHeaderValue(to) || !validHeaderValue(from) {
			return itemResponseError(action, "ErrorInvalidRequest", "invalid header value")
		}
		body := ""
		if n := msg.find("Body"); n != nil {
			body = n.text()
		}
		isDraft := true
		if n := msg.find("IsDraft"); n != nil && strings.EqualFold(n.text(), "false") {
			isDraft = false
		}
		folder := mailbox.Folder{}
		if p := actionNode.find("SavedItemFolderId"); p != nil {
			if f, err := resolveFolderRef(user, p); err == nil {
				folder = f
			}
		}
		if folder.ID == "" {
			if f, ok := user.StandardFolder(mailbox.FolderDrafts); ok {
				folder = f
			} else {
				return itemResponseError(action, "ErrorFolderNotFound", "drafts folder not found")
			}
		}
		now := time.Now().UTC()
		mime := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s",
			from, to, subject, now.Format(time.RFC1123Z), body)
		content, err := messagegen.ParseRaw([]byte(mime))
		if err != nil {
			return itemResponseError(action, "ErrorInvalidRequest", err.Error())
		}
		var flags mailbox.Flags
		if isDraft {
			flags |= mailbox.FlagDraft
		}
		meta, err := user.Append(folder.ID, flags, now, content)
		if err != nil {
			return itemResponseError(action, "ErrorInvalidOperation", err.Error())
		}
		return fmt.Sprintf(`<m:CreateItemResponse><m:ResponseMessages><m:CreateItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>%s</m:Items></m:CreateItemResponseMessage></m:ResponseMessages></m:CreateItemResponse>`, itemXML(user, meta, content, false, ""))
	case "UpdateItem":
		item := actionNode.find("ItemId")
		if item == nil {
			return itemResponseError(action, "ErrorInvalidRequest", "missing ItemId")
		}
		_, id, err := decItemID(item.Attr["Id"])
		if err != nil {
			return itemResponseError(action, "ErrorItemNotFound", "item not found")
		}
		meta, content, err := user.MessageByID(id)
		if err != nil {
			return itemResponseError(action, "ErrorItemNotFound", "item not found")
		}
		if n := actionNode.find("IsRead"); n != nil {
			if strings.EqualFold(n.text(), "true") {
				meta, err = user.AddFlags(meta.FolderID, meta.UID, mailbox.FlagSeen)
			} else {
				meta, err = user.ClearFlags(meta.FolderID, meta.UID, mailbox.FlagSeen)
			}
			if err != nil {
				return itemResponseError(action, "ErrorInvalidOperation", err.Error())
			}
		}
		return fmt.Sprintf(`<m:UpdateItemResponse><m:ResponseMessages><m:UpdateItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>%s</m:Items></m:UpdateItemResponseMessage></m:ResponseMessages></m:UpdateItemResponse>`, itemXML(user, meta, content, false, ""))
	case "MoveItem", "CopyItem":
		destNode := actionNode.find("ToFolderId")
		if destNode == nil {
			destNode = actionNode
		}
		dest, err := resolveFolderRef(user, destNode)
		if err != nil {
			return itemResponseError(action, "ErrorFolderNotFound", "destination folder not found")
		}
		itemNodes := actionNode.findAll("ItemId")
		if len(itemNodes) == 0 {
			return itemResponseError(action, "ErrorInvalidRequest", "missing ItemIds")
		}
		var messages strings.Builder
		for _, item := range itemNodes {
			_, id, err := decItemID(item.Attr["Id"])
			if err != nil {
				messages.WriteString(fmt.Sprintf(`<m:%sResponseMessage ResponseClass="Error"><m:MessageText>invalid item id</m:MessageText><m:ResponseCode>ErrorInvalidRequest</m:ResponseCode></m:%sResponseMessage>`, action, action))
				continue
			}
			meta, content, err := user.MessageByID(id)
			if err != nil {
				messages.WriteString(fmt.Sprintf(`<m:%sResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:%sResponseMessage>`, action, action))
				continue
			}
			var newMeta mailbox.MessageMeta
			if action == "MoveItem" {
				newMeta, err = user.MoveMessage(meta.FolderID, meta.UID, dest.ID)
			} else {
				newMeta, err = user.CopyMessage(meta.FolderID, meta.UID, dest.ID)
			}
			if err != nil {
				messages.WriteString(fmt.Sprintf(`<m:%sResponseMessage ResponseClass="Error"><m:MessageText>%s</m:MessageText><m:ResponseCode>ErrorInvalidOperation</m:ResponseCode></m:%sResponseMessage>`, action, esc(err.Error()), action))
				continue
			}
			messages.WriteString(fmt.Sprintf(`<m:%sResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>%s</m:Items></m:%sResponseMessage>`, action, itemXML(user, newMeta, content, false, ""), action))
		}
		return fmt.Sprintf(`<m:%sResponse><m:ResponseMessages>%s</m:ResponseMessages></m:%sResponse>`, action, messages.String(), action)
	default: // DeleteItem
		deleteType := actionNode.Attr["DeleteType"]
		if deleteType == "" {
			deleteType = "MoveToDeletedItems"
		}
		if n := actionNode.find("DeleteType"); n != nil {
			deleteType = n.text()
		}
		itemNodes := actionNode.findAll("ItemId")
		if len(itemNodes) == 0 {
			return itemResponseError(action, "ErrorInvalidRequest", "missing ItemIds")
		}
		var messages strings.Builder
		for _, item := range itemNodes {
			_, id, err := decItemID(item.Attr["Id"])
			if err != nil {
				messages.WriteString(`<m:DeleteItemResponseMessage ResponseClass="Error"><m:MessageText>invalid item id</m:MessageText><m:ResponseCode>ErrorInvalidRequest</m:ResponseCode></m:DeleteItemResponseMessage>`)
				continue
			}
			meta, _, err := user.MessageByID(id)
			if err != nil {
				messages.WriteString(`<m:DeleteItemResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:DeleteItemResponseMessage>`)
				continue
			}
			if strings.EqualFold(deleteType, "HardDelete") {
				err = user.DeleteMessage(meta.FolderID, meta.UID)
			} else if trash, ok := user.StandardFolder(mailbox.FolderTrash); ok {
				_, err = user.MoveMessage(meta.FolderID, meta.UID, trash.ID)
			} else {
				err = mailbox.ErrFolderNotFound
			}
			if err != nil {
				messages.WriteString(fmt.Sprintf(`<m:DeleteItemResponseMessage ResponseClass="Error"><m:MessageText>%s</m:MessageText><m:ResponseCode>ErrorInvalidOperation</m:ResponseCode></m:DeleteItemResponseMessage>`, esc(err.Error())))
				continue
			}
			messages.WriteString(`<m:DeleteItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:DeleteItemResponseMessage>`)
		}
		return `<m:DeleteItemResponse><m:ResponseMessages>` + messages.String() + `</m:ResponseMessages></m:DeleteItemResponse>`
	}
}

var _ = base64.StdEncoding
