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
		terms := append(append([]string{}, c.Body...), c.Text...)
		if !contentContainsAll(content, terms) {
			return false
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

func contentContainsAll(content messagegen.Message, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	lowers := make([][]byte, len(terms))
	for i, t := range terms {
		lowers[i] = []byte(strings.ToLower(t))
	}
	found := make([]bool, len(terms))
	remaining := len(terms)
	for i, term := range lowers {
		if len(term) == 0 {
			found[i] = true
			remaining--
		}
	}
	if remaining == 0 {
		return true
	}
	maxLen := 1
	for _, t := range lowers {
		if len(t) > maxLen {
			maxLen = len(t)
		}
	}
	// Stream the message in bounded chunks, keeping only enough overlap to
	// match terms spanning a chunk boundary.
	buf := make([]byte, 32*1024)
	var tail []byte
	for off := int64(0); off < content.Size(); {
		n, err := content.ReadAt(buf, off)
		if n > 0 {
			chunk := bytes.ToLower(buf[:n])
			window := chunk
			if len(tail) > 0 {
				window = make([]byte, 0, len(tail)+len(chunk))
				window = append(window, tail...)
				window = append(window, chunk...)
			}
			for i := range lowers {
				if found[i] {
					continue
				}
				if bytes.Contains(window, lowers[i]) {
					found[i] = true
					remaining--
					if remaining == 0 {
						return true
					}
				}
			}
			keep := maxLen - 1
			if keep > len(chunk) {
				keep = len(chunk)
			}
			if keep > 0 {
				tail = append(tail[:0], chunk[len(chunk)-keep:]...)
			} else {
				tail = nil
			}
			off += int64(n)
		}
		if err != nil {
			break
		}
	}
	return remaining == 0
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
			fw.WriteBodyStructure(toIMAPBody(content, content.Structure()))
		}
		markSeen := false
		for _, section := range options.BodySection {
			ra, start, length, err := sectionSpan(content, section)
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
				_, err = io.CopyBuffer(dst, io.NewSectionReader(ra, start, length), buf)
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
			_, _ = s.user.AddFlags(s.selectedID, meta.UID, mailbox.FlagSeen)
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

func toIMAPBody(content messagegen.Message, p *messagegen.Part) imap.BodyStructure {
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
			children = append(children, toIMAPBody(content, c))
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
		single.Text = &imap.BodyStructureText{NumLines: countPartLines(content, p)}
	}
	return single
}

func countPartLines(content messagegen.Message, p *messagegen.Part) int64 {
	if content == nil || p == nil || p.BodyLen <= 0 {
		return 0
	}
	buf := make([]byte, 32*1024)
	var lines int64
	var last byte
	for off := int64(0); off < p.BodyLen; {
		n, err := content.ReadAt(buf, p.BodyStart+off)
		if n > 0 {
			chunk := buf[:n]
			lines += int64(bytes.Count(chunk, []byte{'\n'}))
			last = chunk[len(chunk)-1]
			off += int64(n)
		}
		if err != nil {
			break
		}
	}
	if last != '\n' {
		lines++
	}
	return lines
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

func sectionSpan(content messagegen.Message, section *imap.FetchItemBodySection) (io.ReaderAt, int64, int64, error) {
	root := content.Structure()
	filtered := len(section.HeaderFields) > 0 || len(section.HeaderFieldsNot) > 0
	if len(section.Part) == 0 {
		switch section.Specifier {
		case imap.PartSpecifierHeader, imap.PartSpecifierMIME:
			raw := make([]byte, root.HeaderLen)
			_, _ = content.ReadAt(raw, root.HeaderStart)
			if filtered {
				raw = filterHeaderFields(raw, section.HeaderFields, section.HeaderFieldsNot)
				return bytes.NewReader(raw), 0, int64(len(raw)), nil
			}
			return content, root.HeaderStart, root.HeaderLen, nil
		case imap.PartSpecifierText:
			return content, root.BodyStart, root.BodyLen, nil
		default:
			return content, 0, content.Size(), nil
		}
	}
	part := findPart(root, section.Part)
	if part == nil {
		return bytes.NewReader(nil), 0, 0, nil
	}
	switch section.Specifier {
	case imap.PartSpecifierHeader, imap.PartSpecifierMIME:
		if filtered {
			raw := make([]byte, part.HeaderLen)
			_, _ = content.ReadAt(raw, part.HeaderStart)
			raw = filterHeaderFields(raw, section.HeaderFields, section.HeaderFieldsNot)
			return bytes.NewReader(raw), 0, int64(len(raw)), nil
		}
		return content, part.HeaderStart, part.HeaderLen, nil
	case imap.PartSpecifierText, imap.PartSpecifierNone:
		return content, part.BodyStart, part.BodyLen, nil
	default:
		return content, part.BodyStart, part.BodyLen, nil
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

// filterHeaderFields keeps matching header lines (or excludes fieldsNot),
// preserving the terminating blank line when present.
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

var _ = base64.RawURLEncoding
var _ = fmt.Sprintf
