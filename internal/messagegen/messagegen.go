// Package messagegen deterministically generates streamable RFC 5322/MIME messages.
package messagegen

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"strings"
	"time"
)

type Spec struct {
	UserSeed    uint64
	MessageSeed uint64
	Size        int64
	Date        time.Time
	From        string
	To          string
}

type Envelope struct {
	Date      time.Time
	Subject   string
	From      string
	To        string
	MessageID string
}

type Part struct {
	Path        []int
	ContentType string
	Charset     string
	Encoding    string
	Disposition string
	Filename    string
	HeaderStart int64
	HeaderLen   int64
	BodyStart   int64
	BodyLen     int64
	Children    []*Part
}

type Attachment struct {
	ID          string
	Name        string
	ContentType string
	Size        int64
	Part        *Part
}

type Message interface {
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	Envelope() Envelope
	Structure() *Part
	Attachments() []Attachment
	Preview() string
}

type segment struct {
	start  int64
	length int64
	data   []byte
	seed   uint64
}

type generated struct {
	size        int64
	segs        []segment
	root        *Part
	attachments []Attachment
	env         Envelope
	preview     string
}

func (g *generated) Size() int64               { return g.size }
func (g *generated) Envelope() Envelope        { return g.env }
func (g *generated) Structure() *Part          { return g.root }
func (g *generated) Attachments() []Attachment { return g.attachments }
func (g *generated) Preview() string           { return g.preview }

func (g *generated) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("messagegen: negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= g.size {
		return 0, io.EOF
	}
	end := off + int64(len(p))
	if end > g.size {
		end = g.size
	}
	written := 0
	for _, s := range g.segs {
		sEnd := s.start + s.length
		if sEnd <= off || s.start >= end {
			continue
		}
		from := off
		if from < s.start {
			from = s.start
		}
		to := end
		if to > sEnd {
			to = sEnd
		}
		dst := p[written : written+int(to-from)]
		if s.data != nil {
			copy(dst, s.data[from-s.start:to-s.start])
		} else {
			for i := range dst {
				dst[i] = fillByte(s.seed, from-s.start+int64(i))
			}
		}
		written += int(to - from)
	}
	if written < len(p) {
		return written, io.EOF
	}
	return written, nil
}

const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .,:;-_"

func fillByte(seed uint64, offset int64) byte {
	x := seed ^ uint64(offset)*0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return alphabet[x%uint64(len(alphabet))]
}

type builder struct {
	off  int64
	segs []segment
}

func (b *builder) addConst(s string) (start, end int64) {
	data := []byte(s)
	start = b.off
	b.segs = append(b.segs, segment{start: start, length: int64(len(data)), data: data})
	b.off += int64(len(data))
	return start, b.off
}

func (b *builder) addFill(n int64, seed uint64) (start, end int64) {
	start = b.off
	if n > 0 {
		b.segs = append(b.segs, segment{start: start, length: n, seed: seed})
		b.off += n
	}
	return start, b.off
}

func sanitizeHeaderValue(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\r' || c == '\n' || c == 0 {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func commonHeader(spec Spec, contentType string) string {
	date := spec.Date
	if date.IsZero() {
		date = time.Unix(0, 0).UTC()
	}
	subject := fmt.Sprintf("mail-chaos %d", spec.MessageSeed)
	msgID := fmt.Sprintf("%016x@mail-chaos.local", spec.MessageSeed)
	from := sanitizeHeaderValue(spec.From)
	to := sanitizeHeaderValue(spec.To)
	return fmt.Sprintf("Date: %s\r\nFrom: %s\r\nTo: %s\r\nSubject: %s\r\nMessage-ID: <%s>\r\nMIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n",
		date.UTC().Format(time.RFC1123Z), from, to, subject, msgID, contentType)
}

func baseEnvelope(spec Spec) Envelope {
	date := spec.Date
	if date.IsZero() {
		date = time.Unix(0, 0).UTC()
	}
	return Envelope{
		Date:      date,
		Subject:   fmt.Sprintf("mail-chaos %d", spec.MessageSeed),
		From:      sanitizeHeaderValue(spec.From),
		To:        sanitizeHeaderValue(spec.To),
		MessageID: fmt.Sprintf("%016x@mail-chaos.local", spec.MessageSeed),
	}
}

func Generate(spec Spec) Message {
	size := spec.Size
	if size < 1 {
		size = 1
	}
	seed := spec.MessageSeed
	switch seed % 3 {
	case 1:
		if g, ok := buildAlternative(spec, size, seed); ok {
			return g
		}
	case 2:
		if g, ok := buildMixed(spec, size, seed); ok {
			return g
		}
	}
	return buildPlain(spec, size, seed)
}

func buildPlain(spec Spec, size int64, seed uint64) *generated {
	header := commonHeader(spec, "text/plain; charset=us-ascii")
	b := &builder{}
	if int64(len(header)) >= size {
		b.addConst(header[:int(size)])
		p := &Part{ContentType: "text/plain", Charset: "us-ascii", Encoding: "7bit", HeaderStart: 0, HeaderLen: size, BodyStart: size, BodyLen: 0}
		return &generated{size: size, segs: b.segs, root: p, attachments: nil, env: baseEnvelope(spec), preview: ""}
	}
	hstart, hend := b.addConst(header)
	bstart, _ := b.addFill(size-hend, seed)
	p := &Part{ContentType: "text/plain", Charset: "us-ascii", Encoding: "7bit", HeaderStart: hstart, HeaderLen: hend - hstart, BodyStart: bstart, BodyLen: size - bstart}
	prevLen := int64(120)
	if p.BodyLen < prevLen {
		prevLen = p.BodyLen
	}
	prev := make([]byte, prevLen)
	for i := range prev {
		prev[i] = fillByte(seed, int64(i))
	}
	return &generated{size: size, segs: b.segs, root: p, attachments: nil, env: baseEnvelope(spec), preview: string(prev)}
}

func buildAlternative(spec Spec, size int64, seed uint64) (*generated, bool) {
	boundary := fmt.Sprintf("=_mailchaos_%016x_alt", seed)
	rootHeader := commonHeader(spec, fmt.Sprintf("multipart/alternative; boundary=%q", boundary))
	const p1Header = "Content-Type: text/plain; charset=us-ascii\r\nContent-Transfer-Encoding: 7bit\r\n\r\n"
	const p2Header = "Content-Type: text/html; charset=us-ascii\r\nContent-Transfer-Encoding: 7bit\r\n\r\n"
	prefix := "--" + boundary + "\r\n"
	middle := "\r\n--" + boundary + "\r\n"
	trailing := "\r\n--" + boundary + "--\r\n"
	skeleton := int64(len(rootHeader) + len(prefix) + len(p1Header) + len(p2Header) + len(middle) + len(trailing))
	leftover := size - skeleton
	if leftover < 2 {
		return nil, false
	}
	p1Len := leftover / 2
	p2Len := leftover - p1Len
	if p1Len < 1 || p2Len < 1 {
		return nil, false
	}
	b := &builder{}
	b.addConst(rootHeader)
	b.addConst(prefix)
	p1hStart, p1hEnd := b.addConst(p1Header)
	p1SampleSeed := seed ^ 0x1111
	p1BodyStart, _ := b.addFill(p1Len, p1SampleSeed)
	p1 := &Part{Path: []int{1}, ContentType: "text/plain", Charset: "us-ascii", Encoding: "7bit", HeaderStart: p1hStart, HeaderLen: p1hEnd - p1hStart, BodyStart: p1BodyStart, BodyLen: p1Len}
	b.addConst(middle)
	p2hStart, p2hEnd := b.addConst(p2Header)
	p2BodyStart, _ := b.addFill(p2Len, seed^0x2222)
	p2 := &Part{Path: []int{2}, ContentType: "text/html", Charset: "us-ascii", Encoding: "7bit", HeaderStart: p2hStart, HeaderLen: p2hEnd - p2hStart, BodyStart: p2BodyStart, BodyLen: p2Len}
	b.addConst(trailing)
	rootHeaderLen := int64(len(rootHeader))
	root := &Part{ContentType: "multipart/alternative", Encoding: "7bit", HeaderStart: 0, HeaderLen: rootHeaderLen, BodyStart: rootHeaderLen, BodyLen: size - rootHeaderLen, Children: []*Part{p1, p2}}
	prevLen := int64(120)
	if p1Len < prevLen {
		prevLen = p1Len
	}
	prev := make([]byte, prevLen)
	for i := range prev {
		prev[i] = fillByte(p1SampleSeed, int64(i))
	}
	return &generated{size: size, segs: b.segs, root: root, attachments: nil, env: baseEnvelope(spec), preview: string(prev)}, true
}

func buildMixed(spec Spec, size int64, seed uint64) (*generated, bool) {
	boundary := fmt.Sprintf("=_mailchaos_%016x_mix", seed)
	rootHeader := commonHeader(spec, fmt.Sprintf("multipart/mixed; boundary=%q", boundary))
	const p1Header = "Content-Type: text/plain; charset=us-ascii\r\nContent-Transfer-Encoding: 7bit\r\n\r\n"
	filename := fmt.Sprintf("attachment-%d.bin", seed)
	p2Header := fmt.Sprintf("Content-Type: application/octet-stream; name=%q\r\nContent-Disposition: attachment; filename=%q\r\nContent-Transfer-Encoding: 7bit\r\n\r\n", filename, filename)
	prefix := "--" + boundary + "\r\n"
	middle := "\r\n--" + boundary + "\r\n"
	trailing := "\r\n--" + boundary + "--\r\n"
	skeleton := int64(len(rootHeader) + len(prefix) + len(p1Header) + len(p2Header) + len(middle) + len(trailing))
	leftover := size - skeleton
	attachLen := leftover / 3
	textLen := leftover - attachLen
	if attachLen < 1 || textLen < 1 {
		return nil, false
	}
	b := &builder{}
	b.addConst(rootHeader)
	b.addConst(prefix)
	p1hStart, p1hEnd := b.addConst(p1Header)
	textSeed := seed ^ 0x3333
	p1BodyStart, _ := b.addFill(textLen, textSeed)
	p1 := &Part{Path: []int{1}, ContentType: "text/plain", Charset: "us-ascii", Encoding: "7bit", HeaderStart: p1hStart, HeaderLen: p1hEnd - p1hStart, BodyStart: p1BodyStart, BodyLen: textLen}
	b.addConst(middle)
	p2hStart, p2hEnd := b.addConst(p2Header)
	attSeed := seed ^ 0x4444
	p2BodyStart, _ := b.addFill(attachLen, attSeed)
	p2 := &Part{Path: []int{2}, ContentType: "application/octet-stream", Encoding: "7bit", Disposition: "attachment", Filename: filename, HeaderStart: p2hStart, HeaderLen: p2hEnd - p2hStart, BodyStart: p2BodyStart, BodyLen: attachLen}
	b.addConst(trailing)
	rootHeaderLen := int64(len(rootHeader))
	root := &Part{ContentType: "multipart/mixed", Encoding: "7bit", HeaderStart: 0, HeaderLen: rootHeaderLen, BodyStart: rootHeaderLen, BodyLen: size - rootHeaderLen, Children: []*Part{p1, p2}}
	att := Attachment{ID: "att-0", Name: filename, ContentType: "application/octet-stream", Size: attachLen, Part: p2}
	prevLen := int64(120)
	if textLen < prevLen {
		prevLen = textLen
	}
	prev := make([]byte, prevLen)
	for i := range prev {
		prev[i] = fillByte(textSeed, int64(i))
	}
	return &generated{size: size, segs: b.segs, root: root, attachments: []Attachment{att}, env: baseEnvelope(spec), preview: string(prev)}, true
}

type rawMessage struct {
	raw         []byte
	part        *Part
	attachments []Attachment
	env         Envelope
	preview     string
}

func (r *rawMessage) Size() int64               { return int64(len(r.raw)) }
func (r *rawMessage) Envelope() Envelope        { return r.env }
func (r *rawMessage) Structure() *Part          { return r.part }
func (r *rawMessage) Attachments() []Attachment { return r.attachments }
func (r *rawMessage) Preview() string           { return r.preview }

func (r *rawMessage) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("messagegen: negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= int64(len(r.raw)) {
		return 0, io.EOF
	}
	n := copy(p, r.raw[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func ParseRaw(raw []byte) (Message, error) {
	if len(raw) == 0 {
		return nil, errors.New("messagegen: empty message")
	}
	cp := append([]byte(nil), raw...)
	root, err := parseEntity(cp, 0, int64(len(cp)), []int{})
	if err != nil {
		return nil, err
	}
	msg, err := mail.ReadMessage(bytes.NewReader(cp))
	if err != nil {
		return nil, err
	}
	env := parseEnvelope(msg.Header)
	var atts []Attachment
	collectAttachments(root, &atts)
	preview := findPreview(cp, root)
	return &rawMessage{raw: cp, part: root, attachments: atts, env: env, preview: preview}, nil
}

func headerEnd(seg []byte) int64 {
	if i := bytes.Index(seg, []byte("\r\n\r\n")); i >= 0 {
		return int64(i + 4)
	}
	if i := bytes.Index(seg, []byte("\n\n")); i >= 0 {
		return int64(i + 2)
	}
	return int64(len(seg))
}

func parseEntity(raw []byte, absStart, absEnd int64, path []int) (*Part, error) {
	if absStart < 0 || absEnd > int64(len(raw)) || absStart >= absEnd {
		return nil, errors.New("messagegen: invalid raw entity range")
	}
	seg := raw[absStart:absEnd]
	hEnd := headerEnd(seg)
	if len(seg[:hEnd]) == 0 {
		return nil, errors.New("messagegen: missing headers")
	}
	msg, err := mail.ReadMessage(bytes.NewReader(seg))
	if err != nil {
		return nil, err
	}
	ct := msg.Header.Get("Content-Type")
	if ct == "" {
		ct = "text/plain; charset=us-ascii"
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = "application/octet-stream"
		params = map[string]string{}
	}
	disposition, dparams, _ := mime.ParseMediaType(msg.Header.Get("Content-Disposition"))
	filename := dparams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	encoding := msg.Header.Get("Content-Transfer-Encoding")
	if encoding == "" {
		encoding = "7bit"
	}
	p := &Part{
		Path:        path,
		ContentType: mediaType,
		Charset:     params["charset"],
		Encoding:    encoding,
		Disposition: disposition,
		Filename:    filename,
		HeaderStart: absStart,
		HeaderLen:   hEnd,
		BodyStart:   absStart + hEnd,
		BodyLen:     absEnd - (absStart + hEnd),
	}
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		children, err := parseMultipart(raw, p.BodyStart, absEnd, params["boundary"], path)
		if err == nil {
			p.Children = children
		}
	}
	return p, nil
}

func parseMultipart(raw []byte, bodyStart, bodyEnd int64, boundary string, path []int) ([]*Part, error) {
	delim := []byte("--" + boundary)
	var children []*Part
	search := bodyStart
	for search < bodyEnd {
		idx := bytes.Index(raw[search:bodyEnd], delim)
		if idx < 0 {
			break
		}
		abs := search + int64(idx)
		after := abs + int64(len(delim))
		if after+2 <= bodyEnd && raw[after] == '-' && raw[after+1] == '-' {
			break
		}
		nl := bytes.IndexByte(raw[after:bodyEnd], '\n')
		if nl < 0 {
			break
		}
		partStart := after + int64(nl) + 1
		crlfDelim := append([]byte("\r\n"), delim...)
		nextRel := bytes.Index(raw[partStart:bodyEnd], crlfDelim)
		skip := int64(2)
		if nextRel < 0 {
			nextRel = bytes.Index(raw[partStart:bodyEnd], append([]byte("\n"), delim...))
			skip = 1
			if nextRel < 0 {
				break
			}
		}
		partEnd := partStart + int64(nextRel)
		child, err := parseEntity(raw, partStart, partEnd, append(append([]int{}, path...), len(children)+1))
		if err != nil {
			return nil, err
		}
		children = append(children, child)
		search = partEnd + skip
	}
	return children, nil
}

func parseEnvelope(h mail.Header) Envelope {
	env := Envelope{Subject: h.Get("Subject"), MessageID: strings.Trim(h.Get("Message-ID"), "<>")}
	if d, err := mail.ParseDate(h.Get("Date")); err == nil {
		env.Date = d
	}
	if list, err := mail.ParseAddressList(h.Get("From")); err == nil && len(list) > 0 {
		env.From = list[0].Address
	} else {
		env.From = strings.TrimSpace(h.Get("From"))
	}
	if list, err := mail.ParseAddressList(h.Get("To")); err == nil && len(list) > 0 {
		env.To = list[0].Address
	} else {
		env.To = strings.TrimSpace(h.Get("To"))
	}
	return env
}

func collectAttachments(p *Part, out *[]Attachment) {
	if p.Disposition == "attachment" || p.Filename != "" {
		*out = append(*out, Attachment{
			ID:          fmt.Sprintf("att-%d", len(*out)),
			Name:        p.Filename,
			ContentType: p.ContentType,
			Size:        p.BodyLen,
			Part:        p,
		})
		return
	}
	for _, c := range p.Children {
		collectAttachments(c, out)
	}
}

func findPreview(raw []byte, root *Part) string {
	var text *Part
	var walk func(*Part)
	walk = func(p *Part) {
		if text != nil {
			return
		}
		if p.ContentType == "text/plain" && p.BodyLen > 0 {
			text = p
			return
		}
		for _, c := range p.Children {
			walk(c)
		}
	}
	walk(root)
	if text == nil {
		return ""
	}
	n := text.BodyLen
	if n > 120 {
		n = 120
	}
	return string(raw[text.BodyStart : text.BodyStart+n])
}
