package ews

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"mail-chaos/internal/config"
	"mail-chaos/internal/fault"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func ewsStreamWriter(w http.ResponseWriter, r *http.Request, soap12 bool, fc *fault.Conn) http.ResponseWriter {
	if fc != nil {
		w = fault.NewResponseWriter(w, fc, r.Context())
	}
	if soap12 {
		w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	return w
}

func streamBase64(out io.Writer, ra io.ReaderAt, start, length int64) error {
	enc := base64.NewEncoder(base64.StdEncoding, out)
	if length > 0 {
		buf := make([]byte, 32*1024)
		if _, err := io.CopyBuffer(enc, io.NewSectionReader(ra, start, length), buf); err != nil {
			_ = enc.Close()
			return err
		}
	}
	return enc.Close()
}

func (s *Server) writeGetAttachmentResponse(w http.ResponseWriter, r *http.Request, actionNode *xmlNode, user *mailbox.User, soap12 bool, cfg config.Config, fc *fault.Conn) {
	out := ewsStreamWriter(w, r, soap12, fc)
	open, closeTag := soapEnvelopeParts(soap12, cfg.Protocols.EWS.ExchangeVersion)
	_, _ = io.WriteString(out, open)
	_, _ = io.WriteString(out, `<m:GetAttachmentResponse><m:ResponseMessages>`)
	ids := actionNode.findAll("AttachmentId")
	if len(ids) == 0 {
		_, _ = io.WriteString(out, `<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>missing AttachmentId</m:MessageText><m:ResponseCode>ErrorInvalidRequest</m:ResponseCode></m:GetAttachmentResponseMessage>`)
	} else {
		for _, idNode := range ids {
			msgID, attID, err := decAttID(idNode.Attr["Id"])
			if err != nil {
				_, _ = io.WriteString(out, `<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
				continue
			}
			_, content, err := user.MessageByID(msgID)
			if err != nil {
				_, _ = io.WriteString(out, `<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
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
				_, _ = io.WriteString(out, `<m:GetAttachmentResponseMessage ResponseClass="Error"><m:MessageText>attachment not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetAttachmentResponseMessage>`)
				continue
			}
			_, _ = fmt.Fprintf(out, `<m:GetAttachmentResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Attachments><t:FileAttachment><t:AttachmentId Id="%s"/><t:Name>%s</t:Name><t:ContentType>%s</t:ContentType><t:Size>%d</t:Size><t:Content>`,
				esc(idNode.Attr["Id"]), esc(target.Name), esc(target.ContentType), target.Size)
			if err := streamBase64(out, content, target.Part.BodyStart, target.Part.BodyLen); err != nil {
				return
			}
			_, _ = io.WriteString(out, `</t:Content></t:FileAttachment></m:Attachments></m:GetAttachmentResponseMessage>`)
		}
	}
	_, _ = io.WriteString(out, `</m:ResponseMessages></m:GetAttachmentResponse>`)
	_, _ = io.WriteString(out, closeTag)
}

func findTextPart(content messagegen.Message, contentType string) *messagegen.Part {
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
			return findTextPart(content, "text/plain")
		}
		if root != nil && root.BodyLen > 0 {
			return root
		}
	}
	return found
}

func isSpaceByte(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

func writeEscapedTextPart(out io.Writer, content messagegen.Message, contentType string) {
	part := findTextPart(content, contentType)
	if part == nil || part.BodyLen <= 0 {
		return
	}
	reader := io.NewSectionReader(content, part.BodyStart, part.BodyLen)
	buf := make([]byte, 32*1024)
	var pending []byte
	var escBuf bytes.Buffer
	escapeWrite := func(p []byte) {
		if len(p) == 0 {
			return
		}
		escBuf.Reset()
		_ = xml.EscapeText(&escBuf, p)
		_, _ = out.Write(escBuf.Bytes())
	}
	flushPending := func() {
		if len(pending) > 0 {
			escapeWrite(pending)
			pending = pending[:0]
		}
	}
	started := false
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if !started {
				i := 0
				for i < len(chunk) && isSpaceByte(chunk[i]) {
					i++
				}
				if i == len(chunk) {
					if err != nil {
						break
					}
					continue
				}
				chunk = chunk[i:]
				started = true
			}
			end := len(chunk)
			for end > 0 && isSpaceByte(chunk[end-1]) {
				end--
			}
			if end == 0 {
				pending = append(pending, chunk...)
				if len(pending) > 64*1024 {
					flushPending()
				}
			} else {
				flushPending()
				escapeWrite(chunk[:end])
				pending = append(pending, chunk[end:]...)
				if len(pending) > 64*1024 {
					flushPending()
				}
			}
		}
		if err != nil {
			break
		}
	}
	// Drop trailing whitespace (matching strings.TrimSpace in partText).
	_ = pending
}

func writeMessageXML(out io.Writer, user *mailbox.User, meta mailbox.MessageMeta, content messagegen.Message, includeMime bool, bodyType string) {
	itemID := encItemID(meta.FolderID, meta.ID)
	changeKey := strconv.FormatUint(meta.Version, 10)
	var attBuilder strings.Builder
	for _, att := range content.Attachments() {
		fmt.Fprintf(&attBuilder, `<t:FileAttachment><t:AttachmentId Id="%s"/><t:Name>%s</t:Name><t:ContentType>%s</t:ContentType><t:Size>%d</t:Size></t:FileAttachment>`,
			esc(encAttID(meta.ID, att.ID)), esc(att.Name), esc(att.ContentType), att.Size)
	}
	attachments := ""
	if attBuilder.Len() > 0 {
		attachments = `<t:Attachments>` + attBuilder.String() + `</t:Attachments>`
	}
	bodyContentType := "text/plain"
	bt := "Text"
	if strings.EqualFold(bodyType, "HTML") {
		bodyContentType = "text/html"
		bt = "HTML"
	}
	read := "false"
	if meta.Flags&mailbox.FlagSeen != 0 {
		read = "true"
	}
	env := meta.Envelope
	_, _ = fmt.Fprintf(out, `<t:Message><t:ItemId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:Subject>%s</t:Subject><t:DateTimeReceived>%s</t:DateTimeReceived><t:DateTimeCreated>%s</t:DateTimeCreated><t:Size>%d</t:Size><t:IsRead>%s</t:IsRead><t:HasAttachments>%t</t:HasAttachments><t:From><t:Mailbox><t:EmailAddress>%s</t:EmailAddress></t:Mailbox></t:From><t:ToRecipients><t:Mailbox><t:EmailAddress>%s</t:EmailAddress></t:Mailbox></t:ToRecipients>%s<t:Body BodyType="%s">`,
		esc(itemID), esc(changeKey), esc(meta.FolderID), esc(env.Subject),
		meta.InternalDate.UTC().Format("2006-01-02T15:04:05Z07:00"), meta.InternalDate.UTC().Format("2006-01-02T15:04:05Z07:00"),
		meta.Size, read, len(content.Attachments()) > 0,
		esc(env.From), esc(env.To), attachments, bt)
	writeEscapedTextPart(out, content, bodyContentType)
	_, _ = io.WriteString(out, `</t:Body>`)
	if includeMime {
		_, _ = io.WriteString(out, `<t:MimeContent CharacterSet="UTF-8">`)
		if err := streamBase64(out, content, 0, content.Size()); err != nil {
			return
		}
		_, _ = io.WriteString(out, `</t:MimeContent>`)
	}
	_, _ = io.WriteString(out, `</t:Message>`)
	_ = user
}

func (s *Server) writeGetItemResponse(w http.ResponseWriter, r *http.Request, actionNode *xmlNode, user *mailbox.User, soap12 bool, cfg config.Config, fc *fault.Conn) {
	includeMime := false
	if n := actionNode.find("IncludeMimeContent"); n != nil && strings.EqualFold(n.text(), "true") {
		includeMime = true
	}
	bodyType := ""
	if n := actionNode.find("BodyType"); n != nil {
		bodyType = n.text()
	}
	items := actionNode.findAll("ItemId")
	out := ewsStreamWriter(w, r, soap12, fc)
	open, closeTag := soapEnvelopeParts(soap12, cfg.Protocols.EWS.ExchangeVersion)
	_, _ = io.WriteString(out, open)
	_, _ = io.WriteString(out, `<m:GetItemResponse><m:ResponseMessages>`)
	if len(items) == 0 {
		_, _ = io.WriteString(out, `<m:GetItemResponseMessage ResponseClass="Error"><m:MessageText>missing ItemIds</m:MessageText><m:ResponseCode>ErrorInvalidRequest</m:ResponseCode></m:GetItemResponseMessage>`)
	} else {
		for _, it := range items {
			_, id, err := decItemID(it.Attr["Id"])
			if err != nil {
				_, _ = io.WriteString(out, `<m:GetItemResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetItemResponseMessage>`)
				continue
			}
			meta, content, err := user.MessageByID(id)
			if err != nil {
				_, _ = io.WriteString(out, `<m:GetItemResponseMessage ResponseClass="Error"><m:MessageText>item not found</m:MessageText><m:ResponseCode>ErrorItemNotFound</m:ResponseCode></m:GetItemResponseMessage>`)
				continue
			}
			_, _ = io.WriteString(out, `<m:GetItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Items>`)
			writeMessageXML(out, user, meta, content, includeMime, bodyType)
			_, _ = io.WriteString(out, `</m:Items></m:GetItemResponseMessage>`)
		}
	}
	_, _ = io.WriteString(out, `</m:ResponseMessages></m:GetItemResponse>`)
	_, _ = io.WriteString(out, closeTag)
}
