// Package imapchaos serves the read-only IMAP command set used by the mock.
package imapchaos

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/emersion/go-message/textproto"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"imap-chaos/internal/chaos"
	"imap-chaos/internal/config"
	"imap-chaos/internal/message"
	"imap-chaos/internal/store"
)

const inbox = "INBOX"

// NewServer builds the IMAP server. Connections must already be wrapped by
// the accept loop so read faults apply before the library stores the conn.
func NewServer(cfg config.Config, users *store.Users) *imapserver.Server {
	return imapserver.New(&imapserver.Options{
		NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &session{cfg: cfg, users: users, conn: conn.NetConn()}, &imapserver.GreetingData{}, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: struct{}{}},
		InsecureAuth: true,
	})
}

// Accept screens connections, wraps them, and hands each one to server.
func Accept(ln net.Listener, server *imapserver.Server, cfg config.Config) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		if chaos.Hit(cfg.Global.PreAuthConnect.RejectRate) {
			conn.Close()
			continue
		}
		wrapped := newHangConn(conn, cfg, func() {
			if chaos.Hit(cfg.Global.Connect.RejectRate) {
				conn.Write([]byte("* BYE injected\r\n"))
				conn.Close()
			}
		})
		l := &singleListener{conn: wrapped, done: make(chan struct{})}
		go func() {
			defer l.Close()
			defer wrapped.Close()
			server.Serve(l)
		}()
	}
}

// singleListener yields one connection and then waits until closed.
type singleListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
}

func (l *singleListener) Accept() (net.Conn, error) {
	var conn net.Conn
	l.once.Do(func() {
		conn = l.conn
		l.conn = nil
	})
	if conn != nil {
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleListener) Close() error {
	if l.done != nil {
		select {
		case <-l.done:
		default:
			close(l.done)
		}
	}
	return nil
}

func (l *singleListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

type session struct {
	cfg      config.Config
	users    *store.Users
	conn     net.Conn
	box      *store.Mailbox
	selected int
	open     bool
}

func (s *session) Close() error { return nil }

func (s *session) Login(username, password string) error {
	if err := s.gate(false); err != nil {
		return err
	}
	want := s.cfg.AuthPassword
	if want != "" && subtle.ConstantTimeCompare([]byte(password), []byte(want)) != 1 {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "authentication failed"}
	}
	s.box = s.users.Login(username)
	return nil
}

func (s *session) Select(mailbox string, _ *imap.SelectOptions) (*imap.SelectData, error) {
	if err := s.gate(true); err != nil {
		return nil, err
	}
	if !strings.EqualFold(mailbox, inbox) {
		return nil, unsupported("mailbox not found")
	}
	records, validity, next := s.box.Snapshot()
	s.selected = len(records)
	s.open = true
	return &imap.SelectData{
		Flags:          []imap.Flag{imap.FlagSeen},
		PermanentFlags: []imap.Flag{imap.FlagSeen},
		NumMessages:    uint32(len(records)),
		UIDNext:        imap.UID(next),
		UIDValidity:    validity,
	}, nil
}

func (s *session) List(w *imapserver.ListWriter, ref string, patterns []string, _ *imap.ListOptions) error {
	if err := s.gate(true); err != nil {
		return err
	}
	for _, pattern := range patterns {
		if imapserver.MatchList(inbox, '/', ref, pattern) {
			if err := w.WriteList(&imap.ListData{Delim: '/', Mailbox: inbox}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *session) Status(mailbox string, options *imap.StatusOptions) (*imap.StatusData, error) {
	if err := s.gate(true); err != nil {
		return nil, err
	}
	if !strings.EqualFold(mailbox, inbox) {
		return nil, unsupported("mailbox not found")
	}
	if options.NumRecent || options.NumDeleted || options.Size || options.AppendLimit || options.DeletedStorage || options.HighestModSeq {
		return nil, unsupported("unsupported status item")
	}
	records, validity, next := s.box.Snapshot()
	data := &imap.StatusData{Mailbox: inbox, UIDNext: imap.UID(next), UIDValidity: validity}
	if options.NumMessages {
		n := uint32(len(records))
		data.NumMessages = &n
	}
	if options.NumUnseen {
		n := uint32(s.box.Unseen())
		data.NumUnseen = &n
	}
	return data, nil
}

func (s *session) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, _ *imap.SearchOptions) (*imap.SearchData, error) {
	if err := s.gate(true); err != nil {
		return nil, err
	}
	if !searchSupported(criteria) {
		return nil, unsupported("unsupported search")
	}
	records, _, _ := s.box.Snapshot()
	unseenOnly := len(criteria.NotFlag) == 1 && criteria.NotFlag[0] == imap.FlagSeen
	var nums []uint32
	for i, rec := range records {
		if !matchesSet(criteria, kind, uint32(i+1), rec.UID) {
			continue
		}
		if unseenOnly && rec.Seen {
			continue
		}
		if kind == imapserver.NumKindUID {
			nums = append(nums, rec.UID)
		} else {
			nums = append(nums, uint32(i+1))
		}
	}
	data := &imap.SearchData{}
	if kind == imapserver.NumKindUID {
		var set imap.UIDSet
		for _, n := range nums {
			set.AddNum(imap.UID(n))
		}
		data.All = set
	} else {
		var set imap.SeqSet
		for _, n := range nums {
			set.AddNum(n)
		}
		data.All = set
	}
	return data, nil
}

func matchesSet(c *imap.SearchCriteria, kind imapserver.NumKind, seq, uid uint32) bool {
	for _, set := range c.UID {
		if !set.Contains(imap.UID(uid)) {
			return false
		}
	}
	// A UID command numbers its sequence set by UID. A plain SEARCH numbers it
	// by sequence, even when the key is UID.
	number := seq
	if kind == imapserver.NumKindUID {
		number = uid
	}
	for _, set := range c.SeqNum {
		if !set.Contains(number) {
			return false
		}
	}
	return true
}

func searchSupported(c *imap.SearchCriteria) bool {
	if len(c.Header) > 0 || len(c.Body) > 0 || len(c.Text) > 0 {
		return false
	}
	if len(c.Flag) > 0 || len(c.Not) > 0 || len(c.Or) > 0 || c.ModSeq != nil {
		return false
	}
	if !c.Since.IsZero() || !c.Before.IsZero() || !c.SentSince.IsZero() || !c.SentBefore.IsZero() {
		return false
	}
	if c.Larger != 0 || c.Smaller != 0 {
		return false
	}
	if len(c.NotFlag) > 1 || (len(c.NotFlag) == 1 && c.NotFlag[0] != imap.FlagSeen) {
		return false
	}
	return true
}

func (s *session) Fetch(w *imapserver.FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error {
	if err := s.gate(true); err != nil {
		return err
	}
	if !fetchSupported(options) {
		return unsupported("unsupported fetch item")
	}
	records, _, _ := s.box.Snapshot()
	for i, rec := range records {
		seq := uint32(i + 1)
		if !containsNum(numSet, seq, rec.UID) {
			continue
		}
		msg := w.CreateMessage(seq)
		if options.UID {
			msg.WriteUID(imap.UID(rec.UID))
		}
		if options.Flags {
			msg.WriteFlags(flagsOf(rec))
		}
		if options.InternalDate {
			msg.WriteInternalDate(rec.Internal)
		}
		if options.RFC822Size {
			msg.WriteRFC822Size(int64(rec.Size))
		}
		body := message.Generate(rec.UID, rec.Size)
		if options.Envelope {
			msg.WriteEnvelope(imapserver.ExtractEnvelope(headerOf(body)))
		}
		if options.BodyStructure != nil {
			msg.WriteBodyStructure(imapserver.ExtractBodyStructure(bytesReader(body)))
		}
		markSeen := false
		for _, section := range options.BodySection {
			chunk := sliceBody(body, section)
			writer := msg.WriteBodySection(section, int64(len(chunk)))
			faults := bodyFaults{
				Reset: func() { resetConn(s.conn) },
				Close: func() error {
					if s.conn != nil {
						s.conn.Write([]byte("* BYE injected\r\n"))
						s.conn.Close()
					}
					return net.ErrClosed
				},
			}
			if err := writeBody(writer, chunk, s.cfg.Global.BodyTransfer, s.cfg.Global.Network, faults); err != nil {
				writer.Close()
				return err
			}
			if err := writer.Close(); err != nil {
				return err
			}
			if !section.Peek && len(section.Part) == 0 {
				markSeen = true
			}
		}
		if err := msg.Close(); err != nil {
			return err
		}
		if markSeen {
			s.box.SetSeen(rec.UID, true)
		}
	}
	return nil
}

func fetchSupported(o *imap.FetchOptions) bool {
	if len(o.BinarySection) > 0 || len(o.BinarySectionSize) > 0 || o.ModSeq || o.ChangedSince != 0 {
		return false
	}
	for _, section := range o.BodySection {
		if section.Specifier != imap.PartSpecifierNone && section.Specifier != imap.PartSpecifierText && section.Specifier != imap.PartSpecifierHeader {
			return false
		}
		if len(section.Part) > 0 {
			return false
		}
	}
	return true
}

func sliceBody(body []byte, section *imap.FetchItemBodySection) []byte {
	split := bytes.Index(body, []byte("\r\n\r\n"))
	switch section.Specifier {
	case imap.PartSpecifierHeader:
		if split < 0 {
			body = nil
			break
		}
		header := body[:split]
		if len(section.HeaderFields) > 0 || len(section.HeaderFieldsNot) > 0 {
			header = filterHeader(header, section.HeaderFields, section.HeaderFieldsNot)
		}
		body = append(header, "\r\n"...)
	case imap.PartSpecifierText:
		if split < 0 {
			body = nil
		} else {
			body = body[split+4:]
		}
	}
	if section.Partial == nil {
		return body
	}
	offset := int(section.Partial.Offset)
	if offset >= len(body) {
		return nil
	}
	end := offset + int(section.Partial.Size)
	if end > len(body) {
		end = len(body)
	}
	return body[offset:end]
}

func headerOf(body []byte) textproto.Header {
	h, err := textproto.ReadHeader(bufio.NewReader(bytes.NewReader(body)))
	if err != nil {
		return textproto.Header{}
	}
	return h
}

func containsNum(numSet imap.NumSet, seq, uid uint32) bool {
	switch set := numSet.(type) {
	case imap.UIDSet:
		return set.Contains(imap.UID(uid))
	case imap.SeqSet:
		return set.Contains(seq)
	default:
		return false
	}
}

func bytesReader(body []byte) io.Reader { return bytes.NewReader(body) }

func filterHeader(header []byte, want, skip []string) []byte {
	keep := func(name string) bool {
		if len(want) > 0 {
			for _, field := range want {
				if strings.EqualFold(field, name) {
					return true
				}
			}
			return false
		}
		for _, field := range skip {
			if strings.EqualFold(field, name) {
				return false
			}
		}
		return true
	}
	var out []byte
	for _, line := range bytes.Split(header, []byte("\r\n")) {
		if len(line) == 0 {
			continue
		}
		name, _, _ := strings.Cut(string(line), ":")
		if keep(strings.TrimSpace(name)) {
			out = append(out, line...)
			out = append(out, "\r\n"...)
		}
	}
	return out
}

func flagsOf(rec store.Record) []imap.Flag {
	if rec.Seen {
		return []imap.Flag{imap.FlagSeen}
	}
	return nil
}

func (s *session) Store(w *imapserver.FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, options *imap.StoreOptions) error {
	if err := s.gate(true); err != nil {
		return err
	}
	if options != nil && options.UnchangedSince != 0 {
		return unsupported("unsupported store modifier")
	}
	if flags.Op == imap.StoreFlagsSet || len(flags.Flags) != 1 || flags.Flags[0] != imap.FlagSeen {
		return unsupported("only \\Seen may be stored")
	}
	seen := flags.Op == imap.StoreFlagsAdd
	records, _, _ := s.box.Snapshot()
	for i, rec := range records {
		if !containsNum(numSet, uint32(i+1), rec.UID) {
			continue
		}
		s.box.SetSeen(rec.UID, seen)
		if flags.Silent {
			continue
		}
		msg := w.CreateMessage(uint32(i + 1))
		msg.WriteUID(imap.UID(rec.UID))
		updated := rec
		updated.Seen = seen
		msg.WriteFlags(flagsOf(updated))
		if err := msg.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Poll(w *imapserver.UpdateWriter, _ bool) error {
	if s.box == nil || !s.open {
		return nil
	}
	records, _, _ := s.box.Snapshot()
	if len(records) != s.selected {
		s.selected = len(records)
		return w.WriteNumMessages(uint32(len(records)))
	}
	return nil
}

func (s *session) refuse() error {
	if err := s.gate(true); err != nil {
		return err
	}
	return unsupported("not supported")
}

func (s *session) Create(string, *imap.CreateOptions) error { return s.refuse() }
func (s *session) Delete(string) error                      { return s.refuse() }
func (s *session) Rename(string, string, *imap.RenameOptions) error {
	return s.refuse()
}
func (s *session) Subscribe(string) error   { return s.refuse() }
func (s *session) Unsubscribe(string) error { return s.refuse() }
func (s *session) Append(string, imap.LiteralReader, *imap.AppendOptions) (*imap.AppendData, error) {
	return nil, s.refuse()
}
func (s *session) Idle(*imapserver.UpdateWriter, <-chan struct{}) error {
	return s.refuse()
}
func (s *session) Unselect() error {
	if err := s.gate(true); err != nil {
		return err
	}
	s.open = false
	return nil
}
func (s *session) Expunge(*imapserver.ExpungeWriter, *imap.UIDSet) error {
	return s.refuse()
}
func (s *session) Copy(imap.NumSet, string) (*imap.CopyData, error) {
	return nil, s.refuse()
}

func unsupported(text string) error {
	return &imap.Error{Type: imap.StatusResponseTypeNo, Text: text}
}
