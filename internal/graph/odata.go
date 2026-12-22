package graph

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

var messageFields = map[string]bool{
	"id": true, "createdDateTime": true, "lastModifiedDateTime": true, "receivedDateTime": true, "sentDateTime": true,
	"subject": true, "bodyPreview": true, "importance": true, "isRead": true, "isDraft": true, "hasAttachments": true,
	"sender": true, "from": true, "toRecipients": true, "ccRecipients": true, "bccRecipients": true, "replyTo": true,
	"internetMessageId": true, "internetMessageHeaders": true, "body": true, "uniqueBody": true,
}

var filterFields = map[string]bool{
	"receivedDateTime": true, "createdDateTime": true, "sentDateTime": true,
	"isRead": true, "isDraft": true, "hasAttachments": true, "subject": true,
	"from/emailAddress/address": true, "sender/emailAddress/address": true,
}

type filterNode struct {
	op          string
	field       string
	value       string
	left, right *filterNode
}

type msgView struct {
	meta    mailbox.MessageMeta
	content messagegen.Message
}

func (n *filterNode) match(v msgView) bool {
	if n == nil {
		return true
	}
	switch n.op {
	case "and":
		return n.left.match(v) && n.right.match(v)
	case "or":
		return n.left.match(v) || n.right.match(v)
	case "not":
		return !n.left.match(v)
	case "contains", "startswith":
		actual := strings.ToLower(fieldString(n.field, v))
		want := strings.ToLower(n.value)
		if n.op == "contains" {
			return strings.Contains(actual, want)
		}
		return strings.HasPrefix(actual, want)
	case "eq", "ne", "gt", "ge", "lt", "le":
		return compareField(n.field, n.op, n.value, v)
	}
	return false
}

func fieldString(field string, v msgView) string {
	switch field {
	case "subject":
		return v.meta.Envelope.Subject
	case "from/emailAddress/address":
		return v.meta.Envelope.From
	case "sender/emailAddress/address":
		return v.meta.Envelope.From
	}
	return ""
}

func fieldBool(field string, v msgView) bool {
	switch field {
	case "isRead":
		return v.meta.Flags&mailbox.FlagSeen != 0
	case "isDraft":
		return v.meta.Flags&mailbox.FlagDraft != 0
	case "hasAttachments":
		return v.meta.HasAttachments
	}
	return false
}

func fieldTime(field string, v msgView) time.Time {
	switch field {
	case "receivedDateTime", "createdDateTime":
		return v.meta.InternalDate
	case "sentDateTime":
		return v.meta.Envelope.Date
	}
	return time.Time{}
}

func compareField(field, op, want string, v msgView) bool {
	switch field {
	case "isRead", "isDraft", "hasAttachments":
		w, err := strconv.ParseBool(want)
		if err != nil {
			return false
		}
		a := fieldBool(field, v)
		switch op {
		case "eq":
			return a == w
		case "ne":
			return a != w
		}
		return false
	case "receivedDateTime", "createdDateTime", "sentDateTime":
		w, err := parseDateTime(want)
		if err != nil {
			return false
		}
		a := fieldTime(field, v)
		switch op {
		case "eq":
			return a.Equal(w)
		case "ne":
			return !a.Equal(w)
		case "gt":
			return a.After(w)
		case "ge":
			return !a.Before(w)
		case "lt":
			return a.Before(w)
		case "le":
			return !a.After(w)
		}
	case "subject", "from/emailAddress/address", "sender/emailAddress/address":
		a := fieldString(field, v)
		switch op {
		case "eq":
			return a == want
		case "ne":
			return a != want
		case "gt":
			return a > want
		case "ge":
			return a >= want
		case "lt":
			return a < want
		case "le":
			return a <= want
		}
	}
	return false
}

func parseDateTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

type filterParser struct {
	s string
	i int
}

func parseFilter(s string) (*filterNode, error) {
	p := &filterParser{s: strings.TrimSpace(s)}
	if p.s == "" {
		return nil, errors.New("empty filter")
	}
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipSpaces()
	if p.i != len(p.s) {
		return nil, fmt.Errorf("unexpected input at %q", p.s[p.i:])
	}
	return n, nil
}

func (p *filterParser) skipSpaces() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *filterParser) word(w string) bool {
	p.skipSpaces()
	if len(p.s)-p.i < len(w) {
		return false
	}
	if !strings.EqualFold(p.s[p.i:p.i+len(w)], w) {
		return false
	}
	end := p.i + len(w)
	if end < len(p.s) {
		c := p.s[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			return false
		}
	}
	p.i = end
	return true
}

func (p *filterParser) parseOr() (*filterNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.word("or") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &filterNode{op: "or", left: left, right: right}
	}
	return left, nil
}

func (p *filterParser) parseAnd() (*filterNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.word("and") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &filterNode{op: "and", left: left, right: right}
	}
	return left, nil
}

func (p *filterParser) parseNot() (*filterNode, error) {
	p.skipSpaces()
	if p.word("not") {
		child, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &filterNode{op: "not", left: child}, nil
	}
	return p.parsePrimary()
}

func (p *filterParser) parsePrimary() (*filterNode, error) {
	p.skipSpaces()
	if p.i < len(p.s) && p.s[p.i] == '(' {
		p.i++
		n, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if p.i >= len(p.s) || p.s[p.i] != ')' {
			return nil, errors.New("missing )")
		}
		p.i++
		return n, nil
	}
	ident, err := p.readIdent()
	if err != nil {
		return nil, err
	}
	low := strings.ToLower(ident)
	if low == "contains" || low == "startswith" || low == "endswith" {
		p.skipSpaces()
		if p.i >= len(p.s) || p.s[p.i] != '(' {
			return nil, errors.New("expected (")
		}
		p.i++
		field, err := p.readIdent()
		if err != nil {
			return nil, err
		}
		if !filterFields[field] {
			return nil, fmt.Errorf("unsupported field %q", field)
		}
		p.skipSpaces()
		if p.i >= len(p.s) || p.s[p.i] != ',' {
			return nil, errors.New("expected ,")
		}
		p.i++
		val, err := p.readValue()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if p.i >= len(p.s) || p.s[p.i] != ')' {
			return nil, errors.New("expected )")
		}
		p.i++
		op := "contains"
		if low == "startswith" {
			op = "startswith"
		}
		if low == "endswith" {
			return nil, errors.New("unsupported function endswith")
		}
		return &filterNode{op: op, field: field, value: val}, nil
	}
	field := ident
	if !filterFields[field] {
		return nil, fmt.Errorf("unsupported field %q", field)
	}
	p.skipSpaces()
	opStr, err := p.readIdent()
	if err != nil {
		return nil, err
	}
	op := strings.ToLower(opStr)
	switch op {
	case "eq", "ne", "gt", "ge", "lt", "le", "contains", "startswith":
	default:
		return nil, fmt.Errorf("unsupported operator %q", opStr)
	}
	val, err := p.readValue()
	if err != nil {
		return nil, err
	}
	return &filterNode{op: op, field: field, value: val}, nil
}

func (p *filterParser) readIdent() (string, error) {
	p.skipSpaces()
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '/' || c == '$' {
			p.i++
			continue
		}
		break
	}
	if p.i == start {
		return "", fmt.Errorf("expected identifier at %q", p.s[p.i:])
	}
	return p.s[start:p.i], nil
}

func (p *filterParser) readValue() (string, error) {
	p.skipSpaces()
	if p.i >= len(p.s) {
		return "", errors.New("missing value")
	}
	if p.s[p.i] == '\'' {
		p.i++
		var b strings.Builder
		for p.i < len(p.s) {
			if p.s[p.i] == '\'' {
				if p.i+1 < len(p.s) && p.s[p.i+1] == '\'' {
					b.WriteByte('\'')
					p.i += 2
					continue
				}
				p.i++
				return b.String(), nil
			}
			b.WriteByte(p.s[p.i])
			p.i++
		}
		return "", errors.New("unterminated string")
	}
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == ' ' || c == '\t' || c == ')' || c == '(' {
			break
		}
		p.i++
	}
	if p.i == start {
		return "", errors.New("missing value")
	}
	return p.s[start:p.i], nil
}
