// Package imap adapts the shared mailbox core to the IMAP protocol.
package imap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-sasl"

	"mail-chaos/internal/config"
	"mail-chaos/internal/fault"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
	"mail-chaos/internal/tlsutil"
)

type Server struct {
	inner  *imapserver.Server
	cfg    *config.Store
	ms     *mailbox.Store
	id     *identity.Service
	sched  *scheduler.Scheduler
	obs    *metrics.Registry
	logger *slog.Logger
}

func New(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) (*Server, error) {
	return newServer(cfg, ms, id, sched, obs, logger, true)
}

// NewImplicitTLS creates a server for an implicit-TLS listener. STARTTLS is
// never advertised there because the connection is already encrypted.
func NewImplicitTLS(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger) (*Server, error) {
	return newServer(cfg, ms, id, sched, obs, logger, false)
}

func newServer(cfg *config.Store, ms *mailbox.Store, id *identity.Service, sched *scheduler.Scheduler, obs *metrics.Registry, logger *slog.Logger, allowStartTLS bool) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cur := cfg.Current()
	tlsCfg, _, err := tlsutil.Setup(cur.Protocols.IMAP.TLS, nil)
	if err != nil {
		return nil, err
	}
	if !allowStartTLS || !cur.Protocols.IMAP.StartTLS {
		tlsCfg = nil
	}
	caps := imap.CapSet{
		imap.CapIMAP4rev1:  {},
		imap.CapNamespace:  {},
		imap.CapUIDPlus:    {},
		imap.CapMove:       {},
		imap.CapSpecialUse: {},
		imap.CapIdle:       {},
		imap.CapUnselect:   {},
	}
	srv := &Server{cfg: cfg, ms: ms, id: id, sched: sched, obs: obs, logger: logger}
	srv.inner = imapserver.New(&imapserver.Options{
		Caps:         caps,
		TLSConfig:    tlsCfg,
		InsecureAuth: true,
		NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			fc, _ := conn.NetConn().(*fault.Conn)
			s := &Session{cfg: cfg, ms: ms, id: id, sched: sched, obs: obs, logger: logger, fc: fc}
			s.subscribed = map[string]bool{"inbox": true}
			if obs != nil {
				obs.IncActive("imap", 1)
				s.activeCounted = true
			}
			return s, &imapserver.GreetingData{}, nil
		},
	})
	return srv, nil
}

func (s *Server) Serve(ln net.Listener) error {
	defaultProfile := func() config.Profile { return s.cfg.ProfileFor("") }
	wrapped := fault.NewListener(ln, "imap", defaultProfile, s.obs)
	return s.inner.Serve(wrapped)
}

func (s *Server) Close() error { return s.inner.Close() }

// Session implements one IMAP connection.
type Session struct {
	cfg    *config.Store
	ms     *mailbox.Store
	id     *identity.Service
	sched  *scheduler.Scheduler
	obs    *metrics.Registry
	logger *slog.Logger
	fc     *fault.Conn

	user       *mailbox.User
	release    func()
	selectedID string
	readOnly   bool
	snapshot   []uint32
	subscribed map[string]bool

	activeCounted bool
	activeOnce    sync.Once
}

func (s *Session) Close() error {
	s.activeOnce.Do(func() {
		if s.activeCounted && s.obs != nil {
			s.obs.IncActive("imap", -1)
		}
	})
	if s.release != nil {
		s.release()
		s.release = nil
	}
	if s.fc != nil {
		_ = s.fc.Close()
	}
	return nil
}

func (s *Session) setUser(email string) error {
	u := s.ms.GetOrCreate(email)
	s.user = u
	s.release = s.sched.Acquire(email)
	if s.fc != nil {
		s.fc.SetProfileGetter(func() config.Profile { return u.Profile() })
		s.fc.OnClose(s.release)
		if s.fc.CheckConnectReject() {
			_, _ = s.fc.Write([]byte("* BYE injected\r\n"))
			_ = s.fc.Close()
			return errors.New("connection rejected")
		}
		s.fc.DelayConnectGreeting(context.Background())
	}
	return nil
}

func (s *Session) Login(username, password string) error {
	ident, err := s.id.AuthenticatePassword(username, password)
	if err != nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "authentication failed"}
	}
	if err := s.setUser(ident.Email); err != nil {
		return err
	}
	return nil
}

func (s *Session) AuthenticateMechanisms() []string { return []string{"PLAIN", "XOAUTH2"} }

func (s *Session) Authenticate(mech string) (sasl.Server, error) {
	switch strings.ToUpper(mech) {
	case "PLAIN":
		return sasl.NewPlainServer(func(identityStr, username, password string) error {
			if identityStr != "" && identityStr != username {
				return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthorizationFailed, Text: "identity not supported"}
			}
			return s.Login(username, password)
		}), nil
	case "XOAUTH2":
		return &xoauth2Server{sess: s}, nil
	case "LOGIN":
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "unsupported mechanism"}
	default:
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "unsupported mechanism"}
	}
}

type xoauth2Server struct {
	sess *Session
	done bool
}

func (x *xoauth2Server) Next(resp []byte) ([]byte, bool, error) {
	if x.done {
		return nil, true, errors.New("xoauth2: unexpected response")
	}
	x.done = true
	parts := strings.Split(string(resp), "\x01")
	var user, token string
	for _, p := range parts {
		if strings.HasPrefix(p, "user=") {
			user = strings.TrimPrefix(p, "user=")
		}
		if strings.HasPrefix(p, "auth=Bearer ") {
			token = strings.TrimPrefix(p, "auth=Bearer ")
		}
	}
	if token == "" {
		return nil, false, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "invalid token"}
	}
	ident, err := x.sess.id.AuthenticateToken(token, user)
	if err != nil {
		return nil, false, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "authentication failed"}
	}
	if err := x.sess.setUser(ident.Email); err != nil {
		return nil, false, err
	}
	return nil, true, nil
}

func (s *Session) gate() error {
	if s.fc == nil {
		return nil
	}
	switch s.fc.BeforeCommand(context.Background()) {
	case fault.FaultCommandError:
		if s.obs != nil {
			s.obs.IncCommand("imap", "injected_error")
		}
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeUnavailable, Text: "injected command error"}
	case fault.FaultConnection:
		if s.obs != nil {
			s.obs.IncCommand("imap", "error")
		}
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeUnavailable, Text: "connection closed"}
	}
	if s.obs != nil {
		s.obs.IncCommand("imap", "ok")
	}
	return nil
}

func (s *Session) Namespace() (*imap.NamespaceData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	return &imap.NamespaceData{Personal: []imap.NamespaceDescriptor{{Prefix: "", Delim: '/'}}}, nil
}

func standardIMAPName(kind mailbox.FolderKind) string {
	switch kind {
	case mailbox.FolderInbox:
		return "INBOX"
	case mailbox.FolderSent:
		return "Sent"
	case mailbox.FolderDrafts:
		return "Drafts"
	case mailbox.FolderJunk:
		return "Junk"
	case mailbox.FolderTrash:
		return "Trash"
	default:
		return ""
	}
}

func (s *Session) folderName(f mailbox.Folder) string {
	if name := standardIMAPName(f.Kind); name != "" {
		return name
	}
	if f.ParentID == "" {
		return f.Name
	}
	parent, ok := s.user.Folder(f.ParentID)
	if !ok {
		return f.Name
	}
	return s.folderName(parent) + "/" + f.Name
}

func (s *Session) resolveFolder(name string) (mailbox.Folder, error) {
	if s.user == nil {
		return mailbox.Folder{}, errors.New("not authenticated")
	}
	for _, f := range s.user.Folders() {
		if strings.EqualFold(s.folderName(f), name) {
			return f, nil
		}
	}
	return mailbox.Folder{}, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent, Text: "no such mailbox"}
}

func (s *Session) Select(name string, options *imap.SelectOptions) (*imap.SelectData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return nil, err
	}
	counts, err := s.user.Counts(f.ID)
	if err != nil {
		return nil, err
	}
	metas, _ := s.messages(f.ID)
	uids := make([]uint32, len(metas))
	for i, m := range metas {
		uids[i] = m.UID
	}
	s.selectedID = f.ID
	s.snapshot = uids
	s.readOnly = options != nil && options.ReadOnly
	return &imap.SelectData{
		Flags:          []imap.Flag{imap.FlagSeen, imap.FlagAnswered, imap.FlagFlagged, imap.FlagDraft, imap.FlagDeleted},
		PermanentFlags: []imap.Flag{imap.FlagSeen, imap.FlagAnswered, imap.FlagFlagged, imap.FlagDraft, imap.FlagDeleted, imap.FlagWildcard},
		NumMessages:    uint32(counts.Messages),
		NumRecent:      0,
		UIDNext:        imap.UID(counts.UIDNext),
		UIDValidity:    counts.UIDValidity,
	}, nil
}

func (s *Session) Unselect() error {
	s.selectedID = ""
	s.snapshot = nil
	return nil
}

func (s *Session) Create(name string, options *imap.CreateOptions) error {
	if err := s.gate(); err != nil {
		return err
	}
	segments := strings.Split(name, "/")
	parent := ""
	for _, seg := range segments {
		if seg == "" {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "invalid mailbox name"}
		}
		var found *mailbox.Folder
		for _, f := range s.user.Folders() {
			if f.ParentID == parent && strings.EqualFold(f.Name, seg) {
				ff := f
				found = &ff
				break
			}
		}
		if found == nil {
			f, err := s.user.CreateFolder(seg, parent)
			if err != nil {
				return mapMailboxErr(err)
			}
			found = &f
		}
		parent = found.ID
	}
	return nil
}

func (s *Session) Delete(name string) error {
	if err := s.gate(); err != nil {
		return err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return err
	}
	if err := s.user.DeleteFolder(f.ID); err != nil {
		return mapMailboxErr(err)
	}
	return nil
}

func (s *Session) Rename(name, newName string, options *imap.RenameOptions) error {
	if err := s.gate(); err != nil {
		return err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return err
	}
	if strings.Contains(newName, "/") {
		newName = newName[strings.LastIndexByte(newName, '/')+1:]
	}
	if err := s.user.RenameFolder(f.ID, newName); err != nil {
		return mapMailboxErr(err)
	}
	return nil
}

func (s *Session) Subscribe(name string) error {
	if err := s.gate(); err != nil {
		return err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return err
	}
	s.subscribed[f.ID] = true
	return nil
}

func (s *Session) Unsubscribe(name string) error {
	if err := s.gate(); err != nil {
		return err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return err
	}
	delete(s.subscribed, f.ID)
	return nil
}

func (s *Session) List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	if err := s.gate(); err != nil {
		return err
	}
	if len(patterns) == 0 {
		patterns = []string{"*"}
	}
	all := s.user.Folders()
	hasChildren := map[string]bool{}
	for _, f := range all {
		if f.ParentID != "" {
			hasChildren[f.ParentID] = true
		}
	}
	for _, f := range all {
		if options != nil && options.SelectSubscribed && !s.subscribed[f.ID] {
			continue
		}
		name := s.folderName(f)
		matched := false
		for _, p := range patterns {
			if imapserver.MatchList(name, '/', ref, p) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		attrs := []imap.MailboxAttr{}
		switch f.Kind {
		case mailbox.FolderInbox:
			attrs = append(attrs, imap.MailboxAttr("\\Inbox"))
		case mailbox.FolderSent:
			attrs = append(attrs, imap.MailboxAttrSent)
		case mailbox.FolderDrafts:
			attrs = append(attrs, imap.MailboxAttrDrafts)
		case mailbox.FolderJunk:
			attrs = append(attrs, imap.MailboxAttrJunk)
		case mailbox.FolderTrash:
			attrs = append(attrs, imap.MailboxAttrTrash)
		}
		if hasChildren[f.ID] {
			attrs = append(attrs, imap.MailboxAttrHasChildren)
		} else {
			attrs = append(attrs, imap.MailboxAttrHasNoChildren)
		}
		if err := w.WriteList(&imap.ListData{Attrs: attrs, Delim: '/', Mailbox: name}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) Status(name string, options *imap.StatusOptions) (*imap.StatusData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return nil, err
	}
	if options.HighestModSeq || options.AppendLimit || options.DeletedStorage {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "unsupported status item"}
	}
	counts, err := s.user.Counts(f.ID)
	if err != nil {
		return nil, mapMailboxErr(err)
	}
	data := &imap.StatusData{Mailbox: name, UIDNext: imap.UID(counts.UIDNext), UIDValidity: counts.UIDValidity}
	setU32 := func(v int) *uint32 { u := uint32(v); return &u }
	if options.NumMessages {
		data.NumMessages = setU32(counts.Messages)
	}
	if options.NumRecent {
		data.NumRecent = setU32(counts.Recent)
	}
	if options.NumUnseen {
		data.NumUnseen = setU32(counts.Unseen)
	}
	if options.NumDeleted {
		data.NumDeleted = setU32(counts.Deleted)
	}
	if options.Size {
		sz := counts.Size
		data.Size = &sz
	}
	return data, nil
}

func (s *Session) Append(name string, r imap.LiteralReader, options *imap.AppendOptions) (*imap.AppendData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	f, err := s.resolveFolder(name)
	if err != nil {
		return nil, err
	}
	const maxAppend = 64 << 20
	if r.Size() > maxAppend {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeTooBig, Text: "message too large"}
	}
	data, err := readAllLiteral(r, maxAppend)
	if err != nil {
		return nil, err
	}
	content, err := messagegen.ParseRaw(data)
	if err != nil {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "invalid message"}
	}
	var flags mailbox.Flags
	if options != nil {
		flags = fromIMAPFlags(options.Flags)
	}
	var date time.Time
	if options != nil {
		date = options.Time
	}
	meta, err := s.user.Append(f.ID, flags, date, content)
	if err != nil {
		return nil, mapMailboxErr(err)
	}
	return &imap.AppendData{UID: imap.UID(meta.UID), UIDValidity: f.UIDValidity}, nil
}

func readAllLiteral(r imap.LiteralReader, max int64) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
			if int64(len(out)) > max {
				return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeTooBig, Text: "message too large"}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	return out, nil
}

func (s *Session) messages(folderID string) ([]mailbox.MessageMeta, error) {
	var out []mailbox.MessageMeta
	err := s.user.Iterate(folderID, func(m mailbox.MessageMeta) bool { out = append(out, m); return true })
	return out, err
}

func (s *Session) selectedMessages() ([]mailbox.MessageMeta, error) {
	if s.selectedID == "" {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "no mailbox selected"}
	}
	return s.messages(s.selectedID)
}

func selectedBySet(set imap.NumSet, seq uint32, uid uint32) bool {
	switch v := set.(type) {
	case imap.SeqSet:
		return v.Contains(seq)
	case imap.UIDSet:
		return v.Contains(imap.UID(uid))
	default:
		return false
	}
}

func (s *Session) requireWritable() error {
	if s.readOnly {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "mailbox is read-only"}
	}
	return nil
}

func (s *Session) Expunge(w *imapserver.ExpungeWriter, uids *imap.UIDSet) error {
	if err := s.gate(); err != nil {
		return err
	}
	if err := s.requireWritable(); err != nil {
		return err
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return err
	}
	var targets []uint32
	for _, m := range metas {
		if m.Flags&mailbox.FlagDeleted == 0 {
			continue
		}
		if uids != nil && !uids.Contains(imap.UID(m.UID)) {
			continue
		}
		targets = append(targets, m.UID)
	}
	if len(targets) == 0 {
		return nil
	}
	removed, err := s.user.Expunge(s.selectedID, targets)
	if err != nil {
		return mapMailboxErr(err)
	}
	removedSet := map[uint32]bool{}
	for _, u := range removed {
		removedSet[u] = true
	}
	removedBefore := 0
	for i, m := range metas {
		if !removedSet[m.UID] {
			continue
		}
		if err := w.WriteExpunge(uint32(i+1) - uint32(removedBefore)); err != nil {
			return err
		}
		removedBefore++
	}
	// Keep the selected view in sync so the post-command Poll does not emit duplicates.
	s.snapshot = filterUIDs(s.snapshot, removedSet)
	return nil
}

func (s *Session) Store(w *imapserver.FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, options *imap.StoreOptions) error {
	if err := s.gate(); err != nil {
		return err
	}
	if err := s.requireWritable(); err != nil {
		return err
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return err
	}
	incoming := fromIMAPFlags(flags.Flags)
	for i, m := range metas {
		seq := uint32(i + 1)
		if !selectedBySet(numSet, seq, m.UID) {
			continue
		}
		var updated mailbox.MessageMeta
		var err error
		switch flags.Op {
		case imap.StoreFlagsSet:
			updated, err = s.user.SetFlags(s.selectedID, m.UID, incoming)
		case imap.StoreFlagsAdd:
			updated, err = s.user.AddFlags(s.selectedID, m.UID, incoming)
		case imap.StoreFlagsDel:
			updated, err = s.user.ClearFlags(s.selectedID, m.UID, incoming)
		default:
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "unsupported store operation"}
		}
		if err != nil {
			return mapMailboxErr(err)
		}
		if !flags.Silent {
			fw := w.CreateMessage(seq)
			fw.WriteFlags(toIMAPFlags(updated.Flags))
			if err := fw.Close(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Session) Copy(numSet imap.NumSet, dest string) (*imap.CopyData, error) {
	if err := s.gate(); err != nil {
		return nil, err
	}
	if _, err := s.resolveSelected(); err != nil {
		return nil, err
	}
	dst, err := s.resolveFolder(dest)
	if err != nil {
		var ie *imap.Error
		if errors.As(err, &ie) {
			ie.Code = imap.ResponseCodeTryCreate
		}
		return nil, err
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return nil, err
	}
	var srcUIDs, dstUIDs imap.UIDSet
	for i, m := range metas {
		if !selectedBySet(numSet, uint32(i+1), m.UID) {
			continue
		}
		cp, err := s.user.CopyMessage(s.selectedID, m.UID, dst.ID)
		if err != nil {
			return nil, mapMailboxErr(err)
		}
		srcUIDs.AddNum(imap.UID(m.UID))
		dstUIDs.AddNum(imap.UID(cp.UID))
	}
	return &imap.CopyData{UIDValidity: dst.UIDValidity, SourceUIDs: srcUIDs, DestUIDs: dstUIDs}, nil
}

func (s *Session) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
	if err := s.gate(); err != nil {
		return err
	}
	if err := s.requireWritable(); err != nil {
		return err
	}
	src, err := s.resolveSelected()
	if err != nil {
		return err
	}
	dst, err := s.resolveFolder(dest)
	if err != nil {
		var ie *imap.Error
		if errors.As(err, &ie) {
			ie.Code = imap.ResponseCodeTryCreate
		}
		return err
	}
	if src.ID == dst.ID {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "cannot move messages to the selected mailbox"}
	}
	metas, err := s.selectedMessages()
	if err != nil {
		return err
	}
	var srcUIDs, dstUIDs imap.UIDSet
	var movedSeqs []int
	movedUIDs := make(map[uint32]bool)
	for i, m := range metas {
		if !selectedBySet(numSet, uint32(i+1), m.UID) {
			continue
		}
		mv, err := s.user.MoveMessage(s.selectedID, m.UID, dst.ID)
		if err != nil {
			return mapMailboxErr(err)
		}
		srcUIDs.AddNum(imap.UID(m.UID))
		dstUIDs.AddNum(imap.UID(mv.UID))
		movedSeqs = append(movedSeqs, i+1)
		movedUIDs[m.UID] = true
	}
	if err := w.WriteCopyData(&imap.CopyData{UIDValidity: dst.UIDValidity, SourceUIDs: srcUIDs, DestUIDs: dstUIDs}); err != nil {
		return err
	}
	// Original sequence numbers in descending order remain valid while messages are removed.
	for i := len(movedSeqs) - 1; i >= 0; i-- {
		if err := w.WriteExpunge(uint32(movedSeqs[i])); err != nil {
			return err
		}
	}
	s.snapshot = filterUIDs(s.snapshot, movedUIDs)
	return nil
}

func filterUIDs(uids []uint32, removed map[uint32]bool) []uint32 {
	out := make([]uint32, 0, len(uids))
	for _, uid := range uids {
		if !removed[uid] {
			out = append(out, uid)
		}
	}
	return out
}

func (s *Session) resolveSelected() (mailbox.Folder, error) {
	if s.selectedID == "" {
		return mailbox.Folder{}, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "no mailbox selected"}
	}
	f, ok := s.user.Folder(s.selectedID)
	if !ok {
		return mailbox.Folder{}, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "no mailbox selected"}
	}
	return f, nil
}

func (s *Session) Poll(w *imapserver.UpdateWriter, allowExpunge bool) error {
	return s.syncUpdates(w, allowExpunge)
}

func (s *Session) Idle(w *imapserver.UpdateWriter, stop <-chan struct{}) error {
	if s.user == nil {
		return errors.New("not authenticated")
	}
	ch, cancel := s.user.Journal().Subscribe(16)
	defer cancel()
	for {
		select {
		case <-stop:
			return nil
		case <-ch:
			if err := s.syncUpdates(w, true); err != nil {
				return err
			}
		}
	}
}

func (s *Session) syncUpdates(w *imapserver.UpdateWriter, allowExpunge bool) error {
	if s.selectedID == "" {
		return nil
	}
	metas, err := s.messages(s.selectedID)
	if err != nil {
		return err
	}
	current := make([]uint32, len(metas))
	inCurrent := map[uint32]bool{}
	for i, m := range metas {
		current[i] = m.UID
		inCurrent[m.UID] = true
	}
	if allowExpunge {
		for i := len(s.snapshot) - 1; i >= 0; i-- {
			if !inCurrent[s.snapshot[i]] {
				if err := w.WriteExpunge(uint32(i + 1)); err != nil {
					return err
				}
			}
		}
	}
	if len(current) != len(s.snapshot) {
		if err := w.WriteNumMessages(uint32(len(current))); err != nil {
			return err
		}
	}
	s.snapshot = current
	return nil
}

func toIMAPFlags(f mailbox.Flags) []imap.Flag {
	var out []imap.Flag
	if f&mailbox.FlagSeen != 0 {
		out = append(out, imap.FlagSeen)
	}
	if f&mailbox.FlagAnswered != 0 {
		out = append(out, imap.FlagAnswered)
	}
	if f&mailbox.FlagFlagged != 0 {
		out = append(out, imap.FlagFlagged)
	}
	if f&mailbox.FlagDraft != 0 {
		out = append(out, imap.FlagDraft)
	}
	if f&mailbox.FlagDeleted != 0 {
		out = append(out, imap.FlagDeleted)
	}
	return out
}

func fromIMAPFlags(flags []imap.Flag) mailbox.Flags {
	var f mailbox.Flags
	for _, flag := range flags {
		switch flag {
		case imap.FlagSeen:
			f |= mailbox.FlagSeen
		case imap.FlagAnswered:
			f |= mailbox.FlagAnswered
		case imap.FlagFlagged:
			f |= mailbox.FlagFlagged
		case imap.FlagDraft:
			f |= mailbox.FlagDraft
		case imap.FlagDeleted:
			f |= mailbox.FlagDeleted
		}
	}
	return f
}

func mapMailboxErr(err error) error {
	switch {
	case errors.Is(err, mailbox.ErrFolderNotFound):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent, Text: "no such mailbox"}
	case errors.Is(err, mailbox.ErrFolderNotEmpty):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "mailbox not empty"}
	case errors.Is(err, mailbox.ErrStandardFolder):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "cannot modify standard mailbox"}
	case errors.Is(err, mailbox.ErrFolderExists):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAlreadyExists, Text: "mailbox exists"}
	case errors.Is(err, mailbox.ErrInvalidName):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "invalid mailbox name"}
	case errors.Is(err, mailbox.ErrNotFound):
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "not found"}
	default:
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: err.Error()}
	}
}
