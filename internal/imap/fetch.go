package imap

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func (s *Session) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return nil, err
	}
	var seqNums []uint32
	var uidNums []imap.UID
	for i, meta := range metas {
		seq := uint32(i + 1)
		_, content, err := s.user.MessageByUID(s.selectedID, meta.UID)
		if err != nil {
			continue
		}
		if matchSearch(meta, content, criteria, seq, meta.UID) {
			if kind == imapserver.NumKindUID {
				uidNums = append(uidNums, imap.UID(meta.UID))
			} else {
				seqNums = append(seqNums, seq)
			}
		}
	}
	data := &imap.SearchData{}
	if kind == imapserver.NumKindUID {
		var set imap.UIDSet
		for _, u := range uidNums {
			set.AddNum(u)
		}
		data.All = set
		data.Count = uint32(len(uidNums))
	} else {
		var set imap.SeqSet
		for _, n := range seqNums {
			set.AddNum(n)
		}
		data.All = set
		data.Count = uint32(len(seqNums))
	}
	return data, nil
}

func matchSearch(meta mailbox.MessageMeta, content messagegen.Message, c *imap.SearchCriteria, seq, uid uint32) bool {
	if c == nil {
		return true
	}
	for _, set := range c.SeqNum {
		copySet := set
		if !copySet.Contains(seq) {
			return false
		}
	}
	for _, set := range c.UID {
		copySet := set
		if !copySet.Contains(imap.UID(uid)) {
			return false
		}
	}
	for _, flag := range c.Flag {
		if meta.Flags&fromIMAPFlags([]imap.Flag{flag}) == 0 {
			return false
		}
	}
	for _, flag := range c.NotFlag {
		if meta.Flags&fromIMAPFlags([]imap.Flag{flag}) != 0 {
			return false
		}
	}
	if c.Larger > 0 && meta.Size <= int64(c.Larger) {
		return false
	}
	if c.Smaller > 0 && meta.Size >= int64(c.Smaller) {
		return false
	}
	internalDate := dateOnly(meta.InternalDate)
	sentDate := dateOnly(content.Envelope().Date)
	if !c.Since.IsZero() && internalDate.Before(dateOnly(c.Since)) {
		return false
	}
	if !c.Before.IsZero() && !internalDate.Before(dateOnly(c.Before)) {
		return false
	}
	if !c.SentSince.IsZero() && sentDate.Before(dateOnly(c.SentSince)) {
		return false
	}
	if !c.SentBefore.IsZero() && !sentDate.Before(dateOnly(c.SentBefore)) {
		return false
	}
	for _, hf := range c.Header {
		key := strings.ToLower(hf.Key)
		var val string
		env := meta.Envelope
		switch key {
		case "subject":
			val = env.Subject
		case "from":
			val = env.From
		case "to":
			val = env.To
		case "message-id":
			val = env.MessageID
		case "date":
			val = env.Date.UTC().Format("Mon, 02 Jan 2006 15:04:05 -0700")
		}
		if !strings.Contains(strings.ToLower(val), strings.ToLower(hf.Value)) {
			return false
		}
	}
	if len(c.Body) > 0 || len(c.Text) > 0 {
		full := make([]byte, content.Size())
		_, _ = content.ReadAt(full, 0)
		lower := strings.ToLower(string(full))
		for _, term := range append(append([]string{}, c.Body...), c.Text...) {
			if !strings.Contains(lower, strings.ToLower(term)) {
				return false
			}
		}
	}
	for _, sub := range c.Not {
		if matchSearch(meta, content, &sub, seq, uid) {
			return false
		}
	}
	for _, pair := range c.Or {
		a, b := pair[0], pair[1]
		if !matchSearch(meta, content, &a, seq, uid) && !matchSearch(meta, content, &b, seq, uid) {
			return false
		}
	}
	return true
}

func dateOnly(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func (s *Session) Fetch(w *imapserver.FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error {
	if err := s.gate(); err != nil {
		return err
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return err
	}
	for i, meta := range metas {
		seq := uint32(i + 1)
		if !selectedBySet(numSet, seq, meta.UID) {
			continue
		}
		_, content, err := s.user.MessageByUID(s.selectedID, meta.UID)
		if err != nil {
			continue
		}
		fw := w.CreateMessage(seq)
		if options.UID {
			fw.WriteUID(imap.UID(meta.UID))
		}
		if options.Flags {
			fw.WriteFlags(toIMAPFlags(meta.Flags))
		}
		if options.InternalDate {
			fw.WriteInternalDate(meta.InternalDate)
		}
		if options.RFC822Size {
			fw.WriteRFC822Size(content.Size())
		}
		if options.Envelope {
			env := content.Envelope()
			fw.WriteEnvelope(&imap.Envelope{
				Date: env.Date, Subject: env.Subject,
				From:      []imap.Address{parseIMAPAddress(env.From)},
				To:        []imap.Address{parseIMAPAddress(env.To)},
				MessageID: env.MessageID,
			})
		}
		if options.BodyStructure != nil {
			fw.WriteBodyStructure(toIMAPBody(content.Structure()))
		}
		markSeen := false
		for _, section := range options.BodySection {
			start, length, err := sectionSpan(content, section)
			if err != nil {
				_ = fw.Close()
				return err
			}
			start, length = applyPartial(start, length, section.Partial)
			wc := fw.WriteBodySection(section, length)
			var dst io.Writer = wc
			if s.fc != nil {
				dst = s.fc.NewBodyWriter(context.Background(), wc)
			}
			if length > 0 {
				buf := make([]byte, 32*1024)
				_, err = io.CopyBuffer(dst, io.NewSectionReader(content, start, length), buf)
			}
			closeErr := wc.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			if !section.Peek {
				markSeen = true
			}
		}
		if err := fw.Close(); err != nil {
			return err
		}
		if markSeen && meta.Flags&mailbox.FlagSeen == 0 && !s.readOnly {
			_, _ = s.user.SetFlags(s.selectedID, meta.UID, meta.Flags|mailbox.FlagSeen)
		}
	}
	return nil
}

func parseIMAPAddress(addr string) imap.Address {
	addr = strings.TrimSpace(strings.Trim(addr, "<>"))
	if i := strings.LastIndexByte(addr, '@'); i >= 0 {
		return imap.Address{Mailbox: addr[:i], Host: addr[i+1:]}
	}
	return imap.Address{Mailbox: addr}
}

func toIMAPBody(p *messagegen.Part) imap.BodyStructure {
	if p == nil {
		return &imap.BodyStructureSinglePart{Type: "text", Subtype: "plain", Encoding: "7BIT", Size: 0, Extended: &imap.BodyStructureSinglePartExt{}}
	}
	if strings.HasPrefix(p.ContentType, "multipart/") || len(p.Children) > 0 {
		subtype := strings.TrimPrefix(p.ContentType, "multipart/")
		if subtype == p.ContentType || subtype == "" {
			subtype = "mixed"
		}
		var children []imap.BodyStructure
		for _, c := range p.Children {
			children = append(children, toIMAPBody(c))
		}
		return &imap.BodyStructureMultiPart{Subtype: subtype, Children: children, Extended: &imap.BodyStructureMultiPartExt{}}
	}
	ct := p.ContentType
	if ct == "" {
		ct = "text/plain"
	}
	parts := strings.SplitN(ct, "/", 2)
	typ := parts[0]
	sub := "plain"
	if len(parts) == 2 {
		sub = parts[1]
	}
	params := map[string]string{}
	if p.Charset != "" {
		params["charset"] = p.Charset
	}
	if p.Filename != "" {
		params["name"] = p.Filename
	}
	enc := strings.ToUpper(p.Encoding)
	if enc == "" {
		enc = "7BIT"
	}
	single := &imap.BodyStructureSinglePart{
		Type: typ, Subtype: sub, Params: params, Encoding: enc, Size: uint32(p.BodyLen),
		Extended: &imap.BodyStructureSinglePartExt{},
	}
	if p.Disposition != "" || p.Filename != "" {
		disp := p.Disposition
		if disp == "" {
			disp = "attachment"
		}
		dparams := map[string]string{}
		if p.Filename != "" {
			dparams["filename"] = p.Filename
		}
		single.Extended.Disposition = &imap.BodyStructureDisposition{Value: disp, Params: dparams}
	}
	if strings.EqualFold(typ, "text") {
		single.Text = &imap.BodyStructureText{NumLines: int64(bytes.Count([]byte{}, []byte("\n")))}
	}
	return single
}

func findPart(root *messagegen.Part, path []int) *messagegen.Part {
	if root == nil {
		return nil
	}
	if len(path) == 0 {
		return root
	}
	for _, child := range root.Children {
		if len(child.Path) == len(path) {
			equal := true
			for i := range path {
				if child.Path[i] != path[i] {
					equal = false
					break
				}
			}
			if equal {
				return child
			}
		}
		if sub := findPart(child, path); sub != nil {
			return sub
		}
	}
	return nil
}

func sectionSpan(content messagegen.Message, section *imap.FetchItemBodySection) (int64, int64, error) {
	root := content.Structure()
	if len(section.Part) == 0 {
		switch section.Specifier {
		case imap.PartSpecifierHeader, imap.PartSpecifierMIME:
			raw := make([]byte, root.HeaderLen)
			_, _ = content.ReadAt(raw, root.HeaderStart)
			if len(section.HeaderFields) > 0 || len(section.HeaderFieldsNot) > 0 {
				raw = filterHeaderFields(raw, section.HeaderFields, section.HeaderFieldsNot)
				// For filtered headers we cannot use a contiguous section safely;
				// store in a temporary buffer-backed message is overkill, so only
				// support filters by returning a synthetic raw message span.
				tmp := &sliceMessage{data: raw}
				content = tmp
				return 0, int64(len(raw)), nil
			}
			return root.HeaderStart, root.HeaderLen, nil
		case imap.PartSpecifierText:
			return root.BodyStart, root.BodyLen, nil
		default:
			return 0, content.Size(), nil
		}
	}
	part := findPart(root, section.Part)
	if part == nil {
		return 0, 0, nil
	}
	switch section.Specifier {
	case imap.PartSpecifierHeader, imap.PartSpecifierMIME:
		return part.HeaderStart, part.HeaderLen, nil
	case imap.PartSpecifierText, imap.PartSpecifierNone:
		return part.BodyStart, part.BodyLen, nil
	default:
		return part.BodyStart, part.BodyLen, nil
	}
}

func applyPartial(start, length int64, partial *imap.SectionPartial) (int64, int64) {
	if partial == nil {
		return start, length
	}
	if partial.Offset >= length {
		return start + length, 0
	}
	start += partial.Offset
	length -= partial.Offset
	if partial.Size >= 0 && partial.Size < length {
		length = partial.Size
	}
	return start, length
}

func filterHeaderFields(raw []byte, fields, fieldsNot []string) []byte {
	matching := map[string]bool{}
	for _, f := range fields {
		matching[strings.ToLower(f)] = true
	}
	exclude := map[string]bool{}
	for _, f := range fieldsNot {
		exclude[strings.ToLower(f)] = true
	}
	var out bytes.Buffer
	lines := bytes.SplitAfter(raw, []byte("\r\n"))
	for _, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			out.Write(line)
			continue
		}
		i := bytes.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		name := strings.ToLower(string(line[:i]))
		if len(matching) > 0 && !matching[name] {
			continue
		}
		if exclude[name] {
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}

// sliceMessage exposes a filtered header slice as a messagegen.Message.
type sliceMessage struct{ data []byte }

func (m *sliceMessage) Size() int64 { return int64(len(m.data)) }
func (m *sliceMessage) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m.data)) {
		return 0, io.EOF
	}
	n := copy(p, m.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (m *sliceMessage) Envelope() messagegen.Envelope { return messagegen.Envelope{} }
func (m *sliceMessage) Structure() *messagegen.Part {
	return &messagegen.Part{ContentType: "text/plain", BodyStart: 0, BodyLen: int64(len(m.data))}
}
func (m *sliceMessage) Attachments() []messagegen.Attachment { return nil }
func (m *sliceMessage) Preview() string                      { return "" }

var _ = base64.RawURLEncoding
var _ = fmt.Sprintf
