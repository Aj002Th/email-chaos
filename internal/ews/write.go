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
		entries, ok := user.Journal().Since(seq)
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
		newSeq = user.Journal().CurrentSeq()
	} else {
		for _, f := range user.Folders() {
			changesXML.WriteString(fmt.Sprintf(`<t:Create>%s</t:Create>`, folderXML(user, f)))
		}
		newSeq = user.Journal().CurrentSeq()
	}
	return fmt.Sprintf(`<m:SyncFolderHierarchyResponse><m:ResponseMessages><m:SyncFolderHierarchyResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SyncState>%s</m:SyncState><m:Changes>%s</m:Changes></m:SyncFolderHierarchyResponseMessage></m:ResponseMessages></m:SyncFolderHierarchyResponse>`,
		esc(encSync("h", newSeq)), changesXML.String())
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
	var newSeq uint64
	includesLast := true
	if st := actionNode.find("SyncState"); st != nil && strings.TrimSpace(st.text()) != "" {
		seq, ok := decSync(st.text(), "i")
		if !ok {
			return itemResponseError("SyncFolderItems", "ErrorInvalidSyncStateData", "invalid sync state")
		}
		entries, ok := user.Journal().Since(seq)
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
					id := encItemID(e.OldFolderID, mailbox.MessageID(e.MessageID))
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
		newSeq = user.Journal().CurrentSeq()
		if maxChanges > 0 && len(items) > maxChanges {
			items = items[:maxChanges]
			newSeq = items[len(items)-1].seq
			includesLast = false
		}
	} else {
		_ = user.Iterate(folder.ID, func(m mailbox.MessageMeta) bool {
			_, content, err := user.MessageByID(m.ID)
			if err == nil {
				items = append(items, changeItem{"create", itemXML(user, m, content, false, ""), 0})
			}
			return true
		})
		newSeq = user.Journal().CurrentSeq()
		if maxChanges > 0 && len(items) > maxChanges {
			items = items[:maxChanges]
			// For initial sync, keep the same state when truncated.
			includesLast = false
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
		esc(encSync("i", newSeq)), includesLast, body.String())
}

func (s *Server) opSubscribe(actionNode *xmlNode, user *mailbox.User, email string) string {
	id := randomID()
	s.mu.Lock()
	s.subs[id] = &subscription{id: id, email: email}
	s.mu.Unlock()
	return fmt.Sprintf(`<m:SubscribeResponse><m:ResponseMessages><m:SubscribeResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SubscriptionId>%s</m:SubscriptionId></m:SubscribeResponseMessage></m:ResponseMessages></m:SubscribeResponse>`, esc(id))
}

func (s *Server) opUnsubscribe(actionNode *xmlNode) string {
	id := actionNode.find("SubscriptionId")
	subID := ""
	if id != nil {
		subID = id.text()
	}
	s.mu.Lock()
	_, ok := s.subs[subID]
	if ok {
		delete(s.subs, subID)
	}
	s.mu.Unlock()
	if !ok {
		return itemResponseError("Unsubscribe", "ErrorInvalidSubscription", "subscription not found")
	}
	return `<m:UnsubscribeResponse><m:ResponseMessages><m:UnsubscribeResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:UnsubscribeResponseMessage></m:ResponseMessages></m:UnsubscribeResponse>`
}

func (s *Server) opGetEvents(w http.ResponseWriter, r *http.Request, actionNode *xmlNode, user *mailbox.User, cfg config.Config) {
	subNode := actionNode.find("SubscriptionId")
	subID := ""
	if subNode != nil {
		subID = subNode.text()
	}
	s.mu.Lock()
	sub := s.subs[subID]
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
	prefix := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="%s" xmlns:m="%s" xmlns:t="%s"><s:Body><m:GetEventsResponse>`, nsSoap11, nsMsgs, nsTypes)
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
			_, _ = w.Write([]byte(`</m:GetEventsResponse></s:Body></s:Envelope>`))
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
		flags := meta.Flags
		if n := actionNode.find("IsRead"); n != nil {
			if strings.EqualFold(n.text(), "true") {
				flags |= mailbox.FlagSeen
			} else {
				flags &^= mailbox.FlagSeen
			}
			meta, err = user.SetFlags(meta.FolderID, meta.UID, flags)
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
		var items strings.Builder
		for _, item := range actionNode.findAll("ItemId") {
			_, id, err := decItemID(item.Attr["Id"])
			if err != nil {
				continue
			}
			meta, content, err := user.MessageByID(id)
			if err != nil {
				continue
			}
			var newMeta mailbox.MessageMeta
			if action == "MoveItem" {
				newMeta, err = user.MoveMessage(meta.FolderID, meta.UID, dest.ID)
			} else {
				newMeta, err = user.CopyMessage(meta.FolderID, meta.UID, dest.ID)
			}
			if err == nil {
				items.WriteString(itemXML(user, newMeta, content, false, ""))
			}
		}
		return fmt.Sprintf(`<m:%sResponse><m:ResponseMessages><m:%sResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>%s</m:Items></m:%sResponseMessage></m:ResponseMessages></m:%sResponse>`, action, action, items.String(), action, action)
	default: // DeleteItem
		deleteType := actionNode.Attr["DeleteType"]
		if deleteType == "" {
			deleteType = "MoveToDeletedItems"
		}
		if n := actionNode.find("DeleteType"); n != nil {
			deleteType = n.text()
		}
		for _, item := range actionNode.findAll("ItemId") {
			_, id, err := decItemID(item.Attr["Id"])
			if err != nil {
				continue
			}
			meta, _, err := user.MessageByID(id)
			if err != nil {
				continue
			}
			if strings.EqualFold(deleteType, "HardDelete") {
				_ = user.DeleteMessage(meta.FolderID, meta.UID)
			} else if trash, ok := user.StandardFolder(mailbox.FolderTrash); ok {
				_, _ = user.MoveMessage(meta.FolderID, meta.UID, trash.ID)
			}
		}
		return `<m:DeleteItemResponse><m:ResponseMessages><m:DeleteItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:DeleteItemResponseMessage></m:ResponseMessages></m:DeleteItemResponse>`
	}
}

var _ = base64.StdEncoding
