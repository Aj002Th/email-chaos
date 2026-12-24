// Package mailbox implements the protocol-neutral in-memory mailbox core.
package mailbox

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"mail-chaos/internal/changes"
	"mail-chaos/internal/config"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
)

type FolderKind string

const (
	FolderInbox  FolderKind = "inbox"
	FolderSent   FolderKind = "sent"
	FolderDrafts FolderKind = "drafts"
	FolderJunk   FolderKind = "junk"
	FolderTrash  FolderKind = "trash"
	FolderCustom FolderKind = "custom"
)

type Flags uint8

const (
	FlagSeen Flags = 1 << iota
	FlagAnswered
	FlagFlagged
	FlagDraft
	FlagDeleted
)

type Folder struct {
	ID          string
	Kind        FolderKind
	Name        string
	ParentID    string
	UIDValidity uint32
	UIDNext     uint32
}

type FolderCounts struct {
	Messages    int
	Unseen      int
	Deleted     int
	Recent      int
	Size        int64
	UIDNext     uint32
	UIDValidity uint32
}

type MessageID uint64

type MessageMeta struct {
	ID             MessageID
	FolderID       string
	UID            uint32
	Flags          Flags
	InternalDate   time.Time
	Size           int64
	Version        uint64
	Envelope       messagegen.Envelope
	HasAttachments bool
}

var (
	ErrNotFound       = errors.New("mailbox: not found")
	ErrFolderNotFound = errors.New("mailbox: folder not found")
	ErrFolderNotEmpty = errors.New("mailbox: folder not empty")
	ErrStandardFolder = errors.New("mailbox: standard folder")
	ErrFolderExists   = errors.New("mailbox: folder exists")
	ErrInvalidName    = errors.New("mailbox: invalid name")
)

type Store struct {
	cfg   *config.Store
	clock func() time.Time
	obs   *metrics.Registry
	mu    sync.Mutex
	users map[string]*User
}

func NewStore(cfg *config.Store, clock func() time.Time, obs *metrics.Registry) *Store {
	if clock == nil {
		clock = time.Now
	}
	s := &Store{cfg: cfg, clock: clock, obs: obs, users: make(map[string]*User)}
	if cfg != nil {
		cfg.OnReload(func(c config.Config) {
			s.SetChangeHistory(c.Mailbox.ChangeHistory)
		})
	}
	return s
}

// SetChangeHistory applies a new journal retention limit to all existing users.
func (s *Store) SetChangeHistory(limit int) {
	if limit < 1 {
		limit = 1
	}
	s.mu.Lock()
	users := make([]*User, 0, len(s.users))
	for _, u := range s.users {
		users = append(users, u)
	}
	s.mu.Unlock()
	for _, u := range users {
		u.journal.SetLimit(limit)
	}
}

func (s *Store) GetOrCreate(email string) *User {
	norm := normalizeEmail(email)
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[norm]; ok {
		return u
	}
	u := newUser(s, norm, s.clock())
	s.users[norm] = u
	if s.obs != nil {
		s.obs.SetUsers(len(s.users))
	}
	return u
}

func (s *Store) Lookup(email string) (*User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[normalizeEmail(email)]
	return u, ok
}

func (s *Store) Users() []*User {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].email < out[j].email })
	return out
}

func (s *Store) ProfileFor(domain string) config.Profile {
	return s.cfg.ProfileFor(domain)
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func seedEmail(email string) uint64 {
	sum := sha256.Sum256([]byte(email))
	return binary.LittleEndian.Uint64(sum[:8])
}

func hashString(s string) uint64 {
	var h uint64 = 1469598103934665603
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	return h
}

func mix64(v ...uint64) uint64 {
	var h uint64 = 0x9e3779b97f4a7c15
	for _, x := range v {
		h ^= x + 0x9e3779b97f4a7c15 + (h << 6) + (h >> 2)
		h *= 0xbf58476d1ce4e5b9
		h ^= h >> 29
	}
	return h
}

type override struct {
	flags   Flags
	version uint64
	deleted bool
}

type appendedMessage struct {
	meta    MessageMeta
	content messagegen.Message
}

type folderState struct {
	folder       Folder
	initialCount int
	overrides    map[uint32]override
	appended     []appendedMessage
}

type User struct {
	store         *Store
	email         string
	domain        string
	seed          uint64
	createdAt     time.Time
	journal       *changes.Journal
	mu            sync.Mutex
	folders       map[string]*folderState
	folderOrder   []string
	nextFolderSeq int
	nextMessageID MessageID
	genSeq        uint64
}

func newUser(s *Store, email string, now time.Time) *User {
	domain := ""
	if i := strings.IndexByte(email, '@'); i >= 0 {
		domain = email[i+1:]
	}
	seed := seedEmail(email)
	limit := s.cfg.Current().Mailbox.ChangeHistory
	u := &User{
		store:         s,
		email:         email,
		domain:        domain,
		seed:          seed,
		createdAt:     now,
		journal:       changes.NewJournal(limit),
		folders:       make(map[string]*folderState),
		nextFolderSeq: 1,
		nextMessageID: 1 << 63,
	}
	defaults := []struct {
		id   string
		kind FolderKind
		name string
	}{
		{"inbox", FolderInbox, "INBOX"},
		{"sent", FolderSent, "Sent"},
		{"drafts", FolderDrafts, "Drafts"},
		{"junk", FolderJunk, "Junk"},
		{"trash", FolderTrash, "Trash"},
	}
	for _, d := range defaults {
		u.addFolderLocked(d.id, d.kind, d.name, "")
	}
	profile := s.cfg.ProfileFor(domain)
	inbox := u.folders["inbox"]
	inbox.initialCount = drawInitialCount(profile.InitialMail.Buckets, seed)
	inbox.folder.UIDNext = uint32(inbox.initialCount + 1)
	if s.obs != nil {
		s.obs.AddMessages(string(FolderInbox), inbox.initialCount)
	}
	return u
}

func (u *User) addFolderLocked(id string, kind FolderKind, name, parent string) {
	validity := uint32(mix64(u.seed, hashString(id))) | 1
	if validity == 0 {
		validity = 1
	}
	f := Folder{ID: id, Kind: kind, Name: name, ParentID: parent, UIDValidity: validity, UIDNext: 1}
	u.folders[id] = &folderState{folder: f, overrides: make(map[uint32]override)}
	u.folderOrder = append(u.folderOrder, id)
}

func drawInitialCount(buckets []config.Bucket, seed uint64) int {
	if len(buckets) == 0 {
		return 0
	}
	total := 0
	for _, b := range buckets {
		if b.Weight > 0 {
			total += b.Weight
		}
	}
	if total <= 0 {
		return 0
	}
	r := rand.New(rand.NewPCG(seed, 0x6d61696c6368616f))
	roll := r.IntN(total)
	for _, b := range buckets {
		if b.Weight <= 0 {
			continue
		}
		if roll < b.Weight {
			if b.MaxCount <= b.MinCount {
				return b.MinCount
			}
			return b.MinCount + r.IntN(b.MaxCount-b.MinCount+1)
		}
		roll -= b.Weight
	}
	return buckets[len(buckets)-1].MaxCount
}

func (u *User) Email() string             { return u.email }
func (u *User) Domain() string            { return u.domain }
func (u *User) Journal() *changes.Journal { return u.journal }

func (u *User) Profile() config.Profile { return u.store.cfg.ProfileFor(u.domain) }

func (u *User) Folders() []Folder {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]Folder, 0, len(u.folderOrder))
	for _, id := range u.folderOrder {
		if st, ok := u.folders[id]; ok {
			out = append(out, st.folder)
		}
	}
	return out
}

func (u *User) Folder(id string) (Folder, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[id]
	if !ok {
		return Folder{}, false
	}
	return st.folder, true
}

func (u *User) StandardFolder(kind FolderKind) (Folder, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, id := range u.folderOrder {
		st, ok := u.folders[id]
		if ok && st.folder.Kind == kind {
			return st.folder, true
		}
	}
	return Folder{}, false
}

func (u *User) CreateFolder(name, parentID string) (Folder, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := validateFolderName(name); err != nil {
		return Folder{}, err
	}
	if parentID != "" {
		if _, ok := u.folders[parentID]; !ok {
			return Folder{}, ErrFolderNotFound
		}
	}
	for _, st := range u.folders {
		if st.folder.Kind == FolderCustom && st.folder.ParentID == parentID && st.folder.Name == name {
			return Folder{}, ErrFolderExists
		}
	}
	id := fmt.Sprintf("folder-%d", u.nextFolderSeq)
	u.nextFolderSeq++
	u.addFolderLocked(id, FolderCustom, name, parentID)
	f := u.folders[id].folder
	u.journal.Append(changes.Entry{Kind: changes.FolderChanged, FolderID: id, FolderOp: "created"})
	return f, nil
}

func validateFolderName(name string) error {
	if strings.TrimSpace(name) == "" || strings.Contains(name, "/") {
		return ErrInvalidName
	}
	return nil
}

func (u *User) RenameFolder(id, name string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[id]
	if !ok {
		return ErrFolderNotFound
	}
	if st.folder.Kind != FolderCustom {
		return ErrStandardFolder
	}
	if err := validateFolderName(name); err != nil {
		return err
	}
	for _, other := range u.folders {
		if other.folder.ID != id && other.folder.ParentID == st.folder.ParentID && other.folder.Name == name {
			return ErrFolderExists
		}
	}
	st.folder.Name = name
	u.journal.Append(changes.Entry{Kind: changes.FolderChanged, FolderID: id, FolderOp: "renamed"})
	return nil
}

func (u *User) DeleteFolder(id string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[id]
	if !ok {
		return ErrFolderNotFound
	}
	if st.folder.Kind != FolderCustom {
		return ErrStandardFolder
	}
	for _, other := range u.folders {
		if other.folder.ParentID == id {
			return ErrFolderNotEmpty
		}
	}
	if u.countLocked(st).Messages > 0 {
		return ErrFolderNotEmpty
	}
	delete(u.folders, id)
	for i, fid := range u.folderOrder {
		if fid == id {
			u.folderOrder = append(u.folderOrder[:i], u.folderOrder[i+1:]...)
			break
		}
	}
	u.journal.Append(changes.Entry{Kind: changes.FolderChanged, FolderID: id, FolderOp: "deleted"})
	return nil
}

func (u *User) Counts(folderID string) (FolderCounts, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return FolderCounts{}, ErrFolderNotFound
	}
	return u.countLocked(st), nil
}

func (u *User) countLocked(st *folderState) FolderCounts {
	c := FolderCounts{UIDNext: st.folder.UIDNext, UIDValidity: st.folder.UIDValidity}
	for uid := uint32(1); uid <= uint32(st.initialCount); uid++ {
		ov := st.overrides[uid]
		if ov.deleted {
			continue
		}
		size := u.initialSize(st.folder.ID, uid)
		c.Messages++
		c.Size += size
		if ov.flags&FlagSeen == 0 {
			c.Unseen++
		}
		if ov.flags&FlagDeleted != 0 {
			c.Deleted++
		}
	}
	for i := range st.appended {
		m := &st.appended[i].meta
		c.Messages++
		c.Size += m.Size
		if m.Flags&FlagSeen == 0 {
			c.Unseen++
		}
		if m.Flags&FlagDeleted != 0 {
			c.Deleted++
		}
	}
	return c
}

func (u *User) initialDate(uid uint32, count int, createdAt time.Time) time.Time {
	const span = 730 * 24 * time.Hour
	if count <= 1 {
		return createdAt.Add(-span)
	}
	if int(uid) > count {
		uid = uint32(count)
	}
	offset := (span * time.Duration(uid-1)) / time.Duration(count-1)
	return createdAt.Add(-span + offset)
}

func (u *User) initialSize(folderID string, uid uint32) int64 {
	p := u.Profile().InitialMail
	h := mix64(u.seed, hashString(folderID), uint64(uid), 0x73697a65)
	if p.MailSizeMax <= p.MailSizeMin {
		if p.MailSizeMin < 1 {
			return 1
		}
		return int64(p.MailSizeMin)
	}
	span := uint64(p.MailSizeMax - p.MailSizeMin + 1)
	size := int64(p.MailSizeMin) + int64(h%span)
	if size < 1 {
		size = 1
	}
	return size
}

func (u *User) initialMeta(st *folderState, uid uint32) (MessageMeta, messagegen.Message) {
	date := u.initialDate(uid, st.initialCount, u.createdAt)
	size := u.initialSize(st.folder.ID, uid)
	seed := mix64(u.seed, hashString(st.folder.ID), uint64(uid), 0x6d7367)
	from := fmt.Sprintf("sender-%d@%s", uid, u.domain)
	if u.domain == "" {
		from = fmt.Sprintf("sender-%d@localhost", uid)
	}
	content := messagegen.Generate(messagegen.Spec{
		UserSeed:    u.seed,
		MessageSeed: seed,
		Size:        size,
		Date:        date,
		From:        from,
		To:          u.email,
	})
	ov := st.overrides[uid]
	version := uint64(1)
	if ov.version != 0 {
		version = ov.version
	}
	meta := MessageMeta{
		ID:             MessageID(uid),
		FolderID:       st.folder.ID,
		UID:            uid,
		Flags:          ov.flags,
		InternalDate:   date,
		Size:           content.Size(),
		Version:        version,
		Envelope:       content.Envelope(),
		HasAttachments: len(content.Attachments()) > 0,
	}
	return meta, content
}

func (u *User) Iterate(folderID string, fn func(MessageMeta) bool) error {
	u.mu.Lock()
	st, ok := u.folders[folderID]
	if !ok {
		u.mu.Unlock()
		return ErrFolderNotFound
	}
	initialCount := st.initialCount
	// Copy the compact appended slice and release the lock; initial messages are
	// materialized in bounded batches so large sparse mailboxes do not allocate
	// every metadata object up front.
	appended := make([]MessageMeta, len(st.appended))
	for i := range st.appended {
		appended[i] = st.appended[i].meta
	}
	folderIDLocal := folderID
	u.mu.Unlock()

	const batch = 256
	for start := 0; start < initialCount; start += batch {
		end := start + batch
		if end > initialCount {
			end = initialCount
		}
		metas := make([]MessageMeta, 0, end-start)
		u.mu.Lock()
		for uid := uint32(start + 1); uid <= uint32(end); uid++ {
			st, ok := u.folders[folderIDLocal]
			if !ok {
				u.mu.Unlock()
				return ErrFolderNotFound
			}
			if st.overrides[uid].deleted {
				continue
			}
			m, _ := u.initialMeta(st, uid)
			metas = append(metas, m)
		}
		u.mu.Unlock()
		for _, m := range metas {
			if !fn(m) {
				return nil
			}
		}
	}
	for _, m := range appended {
		if !fn(m) {
			break
		}
	}
	return nil
}

func (u *User) initialLookupLocked(folderID string, uid uint32) (*folderState, bool) {
	st, ok := u.folders[folderID]
	if !ok || st.initialCount == 0 || uid == 0 || int(uid) > st.initialCount {
		return nil, false
	}
	if st.overrides[uid].deleted {
		return nil, false
	}
	return st, true
}

func (u *User) MessageByUID(folderID string, uid uint32) (MessageMeta, messagegen.Message, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return MessageMeta{}, nil, ErrFolderNotFound
	}
	if st, ok := u.initialLookupLocked(folderID, uid); ok {
		m, c := u.initialMeta(st, uid)
		return m, c, nil
	}
	for i := range st.appended {
		if st.appended[i].meta.UID == uid {
			return st.appended[i].meta, st.appended[i].content, nil
		}
	}
	return MessageMeta{}, nil, ErrNotFound
}

func (u *User) MessageByID(id MessageID) (MessageMeta, messagegen.Message, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if id > 0 && id <= MessageID(^uint32(0)) {
		if st, ok := u.initialLookupLocked("inbox", uint32(id)); ok {
			m, c := u.initialMeta(st, uint32(id))
			return m, c, nil
		}
		return MessageMeta{}, nil, ErrNotFound
	}
	for _, st := range u.folders {
		for i := range st.appended {
			if st.appended[i].meta.ID == id {
				return st.appended[i].meta, st.appended[i].content, nil
			}
		}
	}
	return MessageMeta{}, nil, ErrNotFound
}

func (u *User) newMessageIDLocked() MessageID {
	id := u.nextMessageID
	u.nextMessageID++
	return id
}

func (u *User) appendLocked(st *folderState, flags Flags, date time.Time, content messagegen.Message) MessageMeta {
	uid := st.folder.UIDNext
	if uid == 0 {
		uid = 1
	}
	st.folder.UIDNext = uid + 1
	if date.IsZero() {
		date = u.store.clock()
	}
	meta := MessageMeta{
		ID:             u.newMessageIDLocked(),
		FolderID:       st.folder.ID,
		UID:            uid,
		Flags:          flags,
		InternalDate:   date,
		Size:           content.Size(),
		Version:        1,
		Envelope:       content.Envelope(),
		HasAttachments: len(content.Attachments()) > 0,
	}
	st.appended = append(st.appended, appendedMessage{meta: meta, content: content})
	u.journal.Append(changes.Entry{
		Kind: changes.MailAdded, FolderID: st.folder.ID, MessageID: uint64(meta.ID),
		UID: meta.UID, Version: meta.Version, Flags: uint32(meta.Flags),
	})
	if u.store.obs != nil {
		u.store.obs.AddMessages(string(st.folder.Kind), 1)
	}
	return meta
}

func (u *User) Append(folderID string, flags Flags, date time.Time, content messagegen.Message) (MessageMeta, error) {
	if content == nil {
		return MessageMeta{}, errors.New("mailbox: nil content")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	return u.appendLocked(st, flags, date, content), nil
}

func (u *User) AddGeneratedInbox(size int64, date time.Time) (MessageMeta, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders["inbox"]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	u.genSeq++
	seed := mix64(u.seed, u.genSeq, 0x6e65776d61696c)
	if date.IsZero() {
		date = u.store.clock()
	}
	from := fmt.Sprintf("sender@%s", u.domain)
	if u.domain == "" {
		from = "sender@localhost"
	}
	content := messagegen.Generate(messagegen.Spec{
		UserSeed: u.seed, MessageSeed: seed, Size: size, Date: date, From: from, To: u.email,
	})
	return u.appendLocked(st, 0, date, content), nil
}

func (u *User) SetFlags(folderID string, uid uint32, flags Flags) (MessageMeta, error) {
	return u.updateFlags(folderID, uid, func(Flags) Flags { return flags }, true)
}

// AddFlags atomically adds flags without overwriting concurrent flag changes.
func (u *User) AddFlags(folderID string, uid uint32, flags Flags) (MessageMeta, error) {
	return u.updateFlags(folderID, uid, func(cur Flags) Flags { return cur | flags }, false)
}

// ClearFlags atomically removes flags without overwriting concurrent flag changes.
func (u *User) ClearFlags(folderID string, uid uint32, flags Flags) (MessageMeta, error) {
	return u.updateFlags(folderID, uid, func(cur Flags) Flags { return cur &^ flags }, false)
}

func (u *User) updateFlags(folderID string, uid uint32, mutate func(Flags) Flags, force bool) (MessageMeta, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	if st, ok := u.initialLookupLocked(folderID, uid); ok {
		ov := st.overrides[uid]
		next := mutate(ov.flags)
		if !force && next == ov.flags {
			meta, _ := u.initialMeta(st, uid)
			return meta, nil
		}
		version := ov.version
		if version == 0 {
			version = 1
		}
		version++
		ov.flags = next
		ov.version = version
		st.overrides[uid] = ov
		meta, _ := u.initialMeta(st, uid)
		u.journal.Append(changes.Entry{Kind: changes.MailUpdated, FolderID: folderID, MessageID: uint64(meta.ID), UID: uid, Version: meta.Version, Flags: uint32(meta.Flags)})
		return meta, nil
	}
	for i := range st.appended {
		if st.appended[i].meta.UID == uid {
			m := &st.appended[i].meta
			next := mutate(m.Flags)
			if !force && next == m.Flags {
				return *m, nil
			}
			m.Flags = next
			m.Version++
			u.journal.Append(changes.Entry{Kind: changes.MailUpdated, FolderID: folderID, MessageID: uint64(m.ID), UID: uid, Version: m.Version, Flags: uint32(m.Flags)})
			return *m, nil
		}
	}
	return MessageMeta{}, ErrNotFound
}

func (u *User) removeLocked(st *folderState, uid uint32) (MessageMeta, messagegen.Message, bool) {
	if st, ok := u.initialLookupLocked(st.folder.ID, uid); ok {
		m, c := u.initialMeta(st, uid)
		ov := st.overrides[uid]
		ov.deleted = true
		st.overrides[uid] = ov
		return m, c, true
	}
	for i := range st.appended {
		if st.appended[i].meta.UID == uid {
			m := st.appended[i].meta
			c := st.appended[i].content
			st.appended = append(st.appended[:i], st.appended[i+1:]...)
			return m, c, true
		}
	}
	return MessageMeta{}, nil, false
}

func (u *User) MoveMessage(folderID string, uid uint32, destFolderID string) (MessageMeta, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	src, ok := u.folders[folderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	dst, ok := u.folders[destFolderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	if folderID == destFolderID {
		m, _, err := u.MessageByUIDLocked(src, uid)
		return m, err
	}
	if st, ok := u.initialLookupLocked(folderID, uid); ok {
		m, c := u.initialMeta(st, uid)
		ov := st.overrides[uid]
		ov.deleted = true
		st.overrides[uid] = ov
		return u.appendMovedLocked(dst, m, c), nil
	}
	for i := range src.appended {
		if src.appended[i].meta.UID == uid {
			entry := src.appended[i]
			src.appended = append(src.appended[:i], src.appended[i+1:]...)
			return u.appendMovedLocked(dst, entry.meta, entry.content), nil
		}
	}
	return MessageMeta{}, ErrNotFound
}

func (u *User) MessageByUIDLocked(st *folderState, uid uint32) (MessageMeta, messagegen.Message, error) {
	if s2, ok := u.initialLookupLocked(st.folder.ID, uid); ok {
		m, c := u.initialMeta(s2, uid)
		return m, c, nil
	}
	for i := range st.appended {
		if st.appended[i].meta.UID == uid {
			return st.appended[i].meta, st.appended[i].content, nil
		}
	}
	return MessageMeta{}, nil, ErrNotFound
}

func (u *User) appendMovedLocked(dst *folderState, old MessageMeta, content messagegen.Message) MessageMeta {
	uid := dst.folder.UIDNext
	if uid == 0 {
		uid = 1
	}
	dst.folder.UIDNext = uid + 1
	meta := MessageMeta{
		ID: u.newMessageIDLocked(), FolderID: dst.folder.ID, UID: uid, Flags: old.Flags,
		InternalDate: old.InternalDate, Size: old.Size, Version: old.Version + 1,
		Envelope: old.Envelope, HasAttachments: old.HasAttachments,
	}
	dst.appended = append(dst.appended, appendedMessage{meta: meta, content: content})
	u.journal.Append(changes.Entry{
		Kind: changes.MailMoved, FolderID: dst.folder.ID, MessageID: uint64(meta.ID), UID: meta.UID,
		OldFolderID: old.FolderID, OldMessageID: uint64(old.ID), OldUID: old.UID, Version: meta.Version, Flags: uint32(meta.Flags),
	})
	if u.store.obs != nil {
		u.store.obs.AddMessages(string(dst.folder.Kind), 1)
		u.store.obs.AddMessages(string(oldFolderKind(u, old.FolderID)), -1)
	}
	return meta
}

func oldFolderKind(u *User, id string) FolderKind {
	if st, ok := u.folders[id]; ok {
		return st.folder.Kind
	}
	return FolderCustom
}

func (u *User) CopyMessage(folderID string, uid uint32, destFolderID string) (MessageMeta, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	src, ok := u.folders[folderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	dst, ok := u.folders[destFolderID]
	if !ok {
		return MessageMeta{}, ErrFolderNotFound
	}
	m, content, err := u.MessageByUIDLocked(src, uid)
	if err != nil {
		return MessageMeta{}, err
	}
	return u.appendLocked(dst, m.Flags, m.InternalDate, content), nil
}

func (u *User) DeleteMessage(folderID string, uid uint32) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return ErrFolderNotFound
	}
	m, _, ok := u.removeLocked(st, uid)
	if !ok {
		return ErrNotFound
	}
	u.journal.Append(changes.Entry{Kind: changes.MailRemoved, FolderID: folderID, MessageID: uint64(m.ID), UID: uid, Version: m.Version, Flags: uint32(m.Flags)})
	if u.store.obs != nil {
		u.store.obs.AddMessages(string(st.folder.Kind), -1)
	}
	return nil
}

func (u *User) Expunge(folderID string, uids []uint32) ([]uint32, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.folders[folderID]
	if !ok {
		return nil, ErrFolderNotFound
	}
	filter := make(map[uint32]bool, len(uids))
	for _, id := range uids {
		filter[id] = true
	}
	var candidates []uint32
	for uid := uint32(1); uid <= uint32(st.initialCount); uid++ {
		if st.overrides[uid].deleted {
			continue
		}
		if st.overrides[uid].flags&FlagDeleted != 0 && (uids == nil || filter[uid]) {
			candidates = append(candidates, uid)
		}
	}
	for i := range st.appended {
		m := &st.appended[i].meta
		if m.Flags&FlagDeleted != 0 && (uids == nil || filter[m.UID]) {
			candidates = append(candidates, m.UID)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })
	var removed []uint32
	for _, uid := range candidates {
		m, _, ok := u.removeLocked(st, uid)
		if !ok {
			continue
		}
		removed = append(removed, uid)
		u.journal.Append(changes.Entry{Kind: changes.MailRemoved, FolderID: folderID, MessageID: uint64(m.ID), UID: uid, Version: m.Version, Flags: uint32(m.Flags)})
		if u.store.obs != nil {
			u.store.obs.AddMessages(string(st.folder.Kind), -1)
		}
	}
	return removed, nil
}

func (u *User) String() string {
	return "mailbox.User(" + u.email + ")"
}
