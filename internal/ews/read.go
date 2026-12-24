package ews

import (
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func ewsDisplayName(f mailbox.Folder) string {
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

func kindForDistinguishedName(name string) (mailbox.FolderKind, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox":
		return mailbox.FolderInbox, true
	case "sentitems":
		return mailbox.FolderSent, true
	case "drafts":
		return mailbox.FolderDrafts, true
	case "junkemail":
		return mailbox.FolderJunk, true
	case "deleteditems":
		return mailbox.FolderTrash, true
	default:
		return "", false
	}
}

func resolveFolderRef(user *mailbox.User, n *xmlNode) (mailbox.Folder, error) {
	if n == nil {
		return mailbox.Folder{}, errors.New("missing folder id")
	}
	if fid := n.find("FolderId"); fid != nil {
		id := fid.Attr["Id"]
		if f, ok := user.Folder(id); ok {
			return f, nil
		}
		return mailbox.Folder{}, errors.New("ErrorFolderNotFound")
	}
	if df := n.find("DistinguishedFolderId"); df != nil {
		if kind, ok := kindForDistinguishedName(df.Attr["Id"]); ok {
			if f, ok := user.StandardFolder(kind); ok {
				return f, nil
			}
		}
		return mailbox.Folder{}, errors.New("ErrorFolderNotFound")
	}
	return mailbox.Folder{}, errors.New("ErrorFolderNotFound")
}

func folderXML(user *mailbox.User, f mailbox.Folder) string {
	counts, _ := user.Counts(f.ID)
	childCount := 0
	for _, other := range user.Folders() {
		if other.ParentID == f.ID {
			childCount++
		}
	}
	parent := f.ParentID
	return fmt.Sprintf(`<t:Folder><t:FolderId Id="%s"/><t:ParentFolderId Id="%s"/><t:DisplayName>%s</t:DisplayName><t:TotalCount>%d</t:TotalCount><t:UnreadCount>%d</t:UnreadCount><t:ChildFolderCount>%d</t:ChildFolderCount></t:Folder>`,
		esc(f.ID), esc(parent), esc(ewsDisplayName(f)), counts.Messages, counts.Unseen, childCount)
}

func itemResponseError(action, code, message string) string {
	return fmt.Sprintf(`<m:%sResponse><m:ResponseMessages><m:%sResponseMessage ResponseClass="Error"><m:MessageText>%s</m:MessageText><m:ResponseCode>%s</m:ResponseCode><m:DescriptiveLinkKey>0</m:DescriptiveLinkKey></m:%sResponseMessage></m:ResponseMessages></m:%sResponse>`,
		action, action, esc(message), esc(code), action, action)
}

func (s *Server) opGetFolder(actionNode *xmlNode, user *mailbox.User) string {
	idsNode := actionNode.find("FolderIds")
	var refs []*xmlNode
	if idsNode != nil {
		refs = append(refs, idsNode.findAll("FolderId")...)
		refs = append(refs, idsNode.findAll("DistinguishedFolderId")...)
	}
	if len(refs) == 0 {
		return itemResponseError("GetFolder", "ErrorInvalidRequest", "missing FolderIds")
	}
	var messages strings.Builder
	for _, ref := range refs {
		wrapper := &xmlNode{Children: []*xmlNode{ref}}
		f, err := resolveFolderRef(user, wrapper)
		if err != nil {
			messages.WriteString(fmt.Sprintf(`<m:GetFolderResponseMessage ResponseClass="Error"><m:MessageText>folder not found</m:MessageText><m:ResponseCode>ErrorFolderNotFound</m:ResponseCode></m:GetFolderResponseMessage>`))
			continue
		}
		messages.WriteString(fmt.Sprintf(`<m:GetFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Folders>%s</m:Folders></m:GetFolderResponseMessage>`, folderXML(user, f)))
	}
	return `<m:GetFolderResponse><m:ResponseMessages>` + messages.String() + `</m:ResponseMessages></m:GetFolderResponse>`
}

func (s *Server) opFindFolder(actionNode *xmlNode, user *mailbox.User) string {
	folders := user.Folders()
	var filtered []mailbox.Folder
	if parent := actionNode.find("ParentFolderIds"); parent != nil {
		pf, err := resolveFolderRef(user, parent)
		if err != nil {
			return itemResponseError("FindFolder", "ErrorFolderNotFound", "folder not found")
		}
		deep := false
		if tr := actionNode.find("Traversal"); tr != nil && strings.EqualFold(tr.text(), "Deep") {
			deep = true
		}
		if deep {
			seen := map[string]bool{pf.ID: true}
			changed := true
			for changed {
				changed = false
				for _, f := range folders {
					if !seen[f.ID] && seen[f.ParentID] {
						seen[f.ID] = true
						filtered = append(filtered, f)
						changed = true
					}
				}
			}
		} else {
			for _, f := range folders {
				if f.ParentID == pf.ID {
					filtered = append(filtered, f)
				}
			}
		}
	} else {
		filtered = folders
	}
	var body strings.Builder
	total := len(filtered)
	offset, maxEntries := 0, total
	if p := actionNode.find("IndexedPageFolderView"); p != nil {
		if v, err := strconv.Atoi(p.Attr["Offset"]); err == nil && v >= 0 {
			offset = v
		}
		if v, err := strconv.Atoi(p.Attr["MaxEntriesReturned"]); err == nil && v >= 0 {
			maxEntries = v
		}
	}
	if offset > total {
		offset = total
	}
	end := offset + maxEntries
	if end > total {
		end = total
	}
	for _, f := range filtered[offset:end] {
		body.WriteString(folderXML(user, f))
	}
	last := "true"
	if end < total {
		last = "false"
	}
	return fmt.Sprintf(`<m:FindFolderResponse><m:ResponseMessages><m:FindFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder TotalItemsInView="%d" IncludesLastItemInRange="%s"><t:Folders>%s</t:Folders></m:RootFolder></m:FindFolderResponseMessage></m:ResponseMessages></m:FindFolderResponse>`,
		total, last, body.String())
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
		if contentType == "text/html" {
			return partText(content, "text/plain")
		}
		found = root
	}
	if found.BodyLen <= 0 {
		return ""
	}
	buf := make([]byte, found.BodyLen)
	_, _ = content.ReadAt(buf, found.BodyStart)
	return strings.TrimSpace(string(buf))
}

func fullMessageBytes(content messagegen.Message) []byte {
	buf := make([]byte, content.Size())
	_, _ = content.ReadAt(buf, 0)
	return buf
}

func itemXML(user *mailbox.User, meta mailbox.MessageMeta, content messagegen.Message, includeMime bool, bodyType string) string {
	itemID := encItemID(meta.FolderID, meta.ID)
	changeKey := strconv.FormatUint(meta.Version, 10)
	var attBuilder strings.Builder
	for _, att := range content.Attachments() {
		attBuilder.WriteString(fmt.Sprintf(`<t:FileAttachment><t:AttachmentId Id="%s"/><t:Name>%s</t:Name><t:ContentType>%s</t:ContentType><t:Size>%d</t:Size></t:FileAttachment>`,
			esc(encAttID(meta.ID, att.ID)), esc(att.Name), esc(att.ContentType), att.Size))
	}
	attachments := ""
	if attBuilder.Len() > 0 {
		attachments = `<t:Attachments>` + attBuilder.String() + `</t:Attachments>`
	}
	var mime string
	if includeMime {
		mime = `<t:MimeContent CharacterSet="UTF-8">` + base64.StdEncoding.EncodeToString(fullMessageBytes(content)) + `</t:MimeContent>`
	}
	bodyContent := partText(content, "text/plain")
	bt := "Text"
	if strings.EqualFold(bodyType, "HTML") {
		bodyContent = partText(content, "text/html")
		bt = "HTML"
	}
	read := "false"
	if meta.Flags&mailbox.FlagSeen != 0 {
		read = "true"
	}
	env := meta.Envelope
	return fmt.Sprintf(`<t:Message><t:ItemId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:Subject>%s</t:Subject><t:DateTimeReceived>%s</t:DateTimeReceived><t:DateTimeCreated>%s</t:DateTimeCreated><t:Size>%d</t:Size><t:IsRead>%s</t:IsRead><t:HasAttachments>%t</t:HasAttachments><t:From><t:Mailbox><t:EmailAddress>%s</t:EmailAddress></t:Mailbox></t:From><t:ToRecipients><t:Mailbox><t:EmailAddress>%s</t:EmailAddress></t:Mailbox></t:ToRecipients>%s<t:Body BodyType="%s">%s</t:Body>%s</t:Message>`,
		esc(itemID), esc(changeKey), esc(meta.FolderID), esc(env.Subject),
		meta.InternalDate.UTC().Format(time.RFC3339), meta.InternalDate.UTC().Format(time.RFC3339),
		meta.Size, read, len(content.Attachments()) > 0,
		esc(env.From), esc(env.To), attachments, bt, esc(bodyContent), mime)
}

func (s *Server) opGetItem(actionNode *xmlNode, user *mailbox.User) string {
	includeMime := false
	if n := actionNode.find("IncludeMimeContent"); n != nil && strings.EqualFold(n.text(), "true") {
		includeMime = true
	}
	bodyType := ""
	if n := actionNode.find("BodyType"); n != nil {
		bodyType = n.text()
	}
	items := actionNode.findAll("ItemId")
	if len(items) == 0 {
		return itemResponseError("GetItem", "ErrorInvalidRequest", "missing ItemIds")
	}
	var messages strings.Builder
	for _, it := range items {
		_, id, err := decItemID(it.Attr["Id"])
		if err != nil {
			messages.WriteString(`<m:GetItemResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetItemResponseMessage>`)
			continue
		}
		meta, content, err := user.MessageByID(id)
		if err != nil {
			messages.WriteString(`<m:GetItemResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetItemResponseMessage>`)
			continue
		}
		messages.WriteString(fmt.Sprintf(`<m:GetItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>%s</m:Items></m:GetItemResponseMessage>`, itemXML(user, meta, content, includeMime, bodyType)))
	}
	return `<m:GetItemResponse><m:ResponseMessages>` + messages.String() + `</m:ResponseMessages></m:GetItemResponse>`
}

func equalMetaSort(a, b mailbox.MessageMeta, field string) bool {
	switch {
	case strings.Contains(field, "Subject"):
		return a.Envelope.Subject == b.Envelope.Subject
	case strings.Contains(field, "From"):
		return a.Envelope.From == b.Envelope.From
	case strings.Contains(field, "Size"):
		return a.Size == b.Size
	default:
		return a.InternalDate.Equal(b.InternalDate)
	}
}

func (s *Server) opFindItem(actionNode *xmlNode, user *mailbox.User) string {
	var folder mailbox.Folder
	if parent := actionNode.find("ParentFolderIds"); parent != nil {
		f, err := resolveFolderRef(user, parent)
		if err != nil {
			return itemResponseError("FindItem", "ErrorFolderNotFound", "folder not found")
		}
		folder = f
	} else if inbox, ok := user.StandardFolder(mailbox.FolderInbox); ok {
		folder = inbox
	} else {
		return itemResponseError("FindItem", "ErrorFolderNotFound", "folder not found")
	}
	var metas []mailbox.MessageMeta
	_ = user.Iterate(folder.ID, func(m mailbox.MessageMeta) bool { metas = append(metas, m); return true })
	if restriction := actionNode.find("Restriction"); restriction != nil {
		var filtered []mailbox.MessageMeta
		for _, m := range metas {
			_, content, err := user.MessageByID(m.ID)
			if err != nil {
				continue
			}
			if matchesRestriction(m, content, restriction) {
				filtered = append(filtered, m)
			}
		}
		metas = filtered
	}
	if sortNode := actionNode.find("SortOrder"); sortNode != nil {
		if fo := sortNode.find("FieldOrder"); fo != nil {
			field := ""
			if f := fo.find("FieldURI"); f != nil {
				field = f.Attr["FieldURI"]
			}
			desc := strings.EqualFold(fo.Attr["Order"], "Descending")
			sort.SliceStable(metas, func(i, j int) bool {
				var less bool
				switch {
				case strings.Contains(field, "Subject"):
					less = metas[i].Envelope.Subject < metas[j].Envelope.Subject
				case strings.Contains(field, "From"):
					less = metas[i].Envelope.From < metas[j].Envelope.From
				case strings.Contains(field, "Size"):
					less = metas[i].Size < metas[j].Size
				default:
					less = metas[i].InternalDate.Before(metas[j].InternalDate)
				}
				if desc {
					return !less && !equalMetaSort(metas[i], metas[j], field)
				}
				return less
			})
		}
	}
	total := len(metas)
	offset, max := 0, total
	if p := actionNode.find("IndexedPageItemView"); p != nil {
		if v, err := strconv.Atoi(p.Attr["Offset"]); err == nil && v >= 0 {
			offset = v
		}
		if v, err := strconv.Atoi(p.Attr["MaxEntriesReturned"]); err == nil && v >= 0 {
			max = v
		}
	}
	if offset > total {
		offset = total
	}
	end := offset + max
	if end > total {
		end = total
	}
	page := metas[offset:end]
	var body strings.Builder
	for _, m := range page {
		_, content, err := user.MessageByID(m.ID)
		if err != nil {
			continue
		}
		body.WriteString(itemXML(user, m, content, false, ""))
	}
	last := "false"
	if end >= total {
		last = "true"
	}
	return fmt.Sprintf(`<m:FindItemResponse><m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder TotalItemsInView="%d" IncludesLastItemInRange="%s"><m:Items>%s</m:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse>`,
		total, last, body.String())
}

func matchesRestriction(meta mailbox.MessageMeta, content messagegen.Message, restriction *xmlNode) bool {
	if restriction == nil {
		return true
	}
	for _, child := range restriction.Children {
		if !matchesRestrictionNode(meta, content, child) {
			return false
		}
	}
	return true
}

func matchesRestrictionNode(meta mailbox.MessageMeta, content messagegen.Message, n *xmlNode) bool {
	if n == nil {
		return true
	}
	switch strings.ToLower(n.Name) {
	case "and":
		for _, c := range n.Children {
			if !matchesRestrictionNode(meta, content, c) {
				return false
			}
		}
		return true
	case "or":
		if len(n.Children) == 0 {
			return false
		}
		for _, c := range n.Children {
			if matchesRestrictionNode(meta, content, c) {
				return true
			}
		}
		return false
	case "not":
		if len(n.Children) == 0 {
			return false
		}
		return !matchesRestrictionNode(meta, content, n.Children[0])
	case "isequalto", "isnotequalto", "isgreaterthan", "isgreaterthanorequalto", "islessthan", "islessthanorequalto", "contains":
	default:
		return true
	}
	field := ""
	if f := n.find("FieldURI"); f != nil {
		field = f.Attr["FieldURI"]
	}
	value := ""
	if v := n.find("FieldValue"); v != nil {
		value = v.text()
	} else if v := n.find("Constant"); v != nil {
		value = v.text()
	}
	var actual string
	switch {
	case strings.Contains(field, "IsRead"):
		if meta.Flags&mailbox.FlagSeen != 0 {
			actual = "true"
		} else {
			actual = "false"
		}
	case strings.Contains(field, "HasAttachments"):
		actual = strconv.FormatBool(len(content.Attachments()) > 0)
	case strings.Contains(field, "DateTimeReceived"):
		actual = meta.InternalDate.UTC().Format(time.RFC3339)
	case strings.Contains(field, "Subject"):
		actual = meta.Envelope.Subject
	case strings.Contains(field, "From"):
		actual = meta.Envelope.From
	default:
		actual = ""
	}
	op := strings.ToLower(n.Name)
	switch op {
	case "isequalto":
		return strings.EqualFold(actual, value)
	case "isnotequalto":
		return !strings.EqualFold(actual, value)
	case "contains":
		return strings.Contains(strings.ToLower(actual), strings.ToLower(value))
	case "isgreaterthan", "isgreaterthanorequalto", "islessthan", "islessthanorequalto":
		fieldTime, err1 := time.Parse(time.RFC3339, actual)
		want, err2 := time.Parse(time.RFC3339, value)
		if err1 != nil || err2 != nil {
			return false
		}
		switch op {
		case "isgreaterthan":
			return fieldTime.After(want)
		case "isgreaterthanorequalto":
			return !fieldTime.Before(want)
		case "islessthan":
			return fieldTime.Before(want)
		case "islessthanorequalto":
			return !fieldTime.After(want)
		}
	}
	return false
}

func (s *Server) opGetAttachment(actionNode *xmlNode, user *mailbox.User) string {
	ids := actionNode.findAll("AttachmentId")
	if len(ids) == 0 {
		return itemResponseError("GetAttachment", "ErrorInvalidRequest", "missing AttachmentId")
	}
	var messages strings.Builder
	for _, idNode := range ids {
		msgID, attID, err := decAttID(idNode.Attr["Id"])
		if err != nil {
			messages.WriteString(`<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
			continue
		}
		meta, content, err := user.MessageByID(msgID)
		if err != nil {
			messages.WriteString(`<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
			continue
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
			messages.WriteString(`<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
			continue
		}
		data := make([]byte, target.Part.BodyLen)
		_, _ = content.ReadAt(data, target.Part.BodyStart)
		_ = meta
		messages.WriteString(fmt.Sprintf(`<m:GetAttachmentResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Attachments><t:FileAttachment><t:AttachmentId Id="%s"/><t:Name>%s</t:Name><t:ContentType>%s</t:ContentType><t:Size>%d</t:Size><t:Content>%s</t:Content></t:FileAttachment></m:Attachments></m:GetAttachmentResponseMessage>`,
			esc(idNode.Attr["Id"]), esc(target.Name), esc(target.ContentType), target.Size, base64.StdEncoding.EncodeToString(data)))
	}
	return `<m:GetAttachmentResponse><m:ResponseMessages>` + messages.String() + `</m:ResponseMessages></m:GetAttachmentResponse>`
}
