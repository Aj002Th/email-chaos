package mailbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
)

func newTestStore(t *testing.T, initialMin, initialMax int) (*Store, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	yaml := "defaults:\n  initial_mail:\n    mail_size_min: 100\n    mail_size_max: 200\n    buckets:\n      - { min_count: " + itoa(initialMin) + ", max_count: " + itoa(initialMax) + ", weight: 1 }\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(cfg, func() time.Time { return now }, metrics.New()), now
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestUserCreateNormalizedAndStandardFolders(t *testing.T) {
	s, now := newTestStore(t, 5, 5)
	u := s.GetOrCreate(" Alice@Example.COM ")
	if u.Email() != "alice@example.com" || u.Domain() != "example.com" {
		t.Fatalf("user = %q domain=%q", u.Email(), u.Domain())
	}
	if u2 := s.GetOrCreate("alice@example.com"); u2 != u {
		t.Fatal("same email returned different user")
	}
	if len(u.Folders()) != 5 {
		t.Fatalf("folders = %+v", u.Folders())
	}
	for _, kind := range []FolderKind{FolderInbox, FolderSent, FolderDrafts, FolderJunk, FolderTrash} {
		f, ok := u.StandardFolder(kind)
		if !ok {
			t.Errorf("missing standard folder %q", kind)
			continue
		}
		if f.Kind != kind || f.UIDValidity == 0 {
			t.Errorf("folder = %+v", f)
		}
	}
	if got := u.Journal().CurrentSeq(); got != 0 {
		t.Fatalf("initial journal seq = %d", got)
	}
	inbox, _ := u.StandardFolder(FolderInbox)
	counts, err := u.Counts(inbox.ID)
	if err != nil || counts.Messages != 5 || counts.Unseen != 5 || counts.Size < 500 || counts.Size > 1000 {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}
	_ = now
}

func TestInitialMailSparseAndDeterministic(t *testing.T) {
	s1, now := newTestStore(t, 5, 5)
	u1 := s1.GetOrCreate("alice@example.com")
	inbox, _ := u1.StandardFolder(FolderInbox)
	st1 := u1.folders[inbox.ID]
	if st1.initialCount != 5 || len(st1.appended) != 0 || len(st1.overrides) != 0 {
		t.Fatalf("initial state not sparse: count=%d appended=%d overrides=%d", st1.initialCount, len(st1.appended), len(st1.overrides))
	}
	var metas1 []MessageMeta
	if err := u1.Iterate(inbox.ID, func(m MessageMeta) bool { metas1 = append(metas1, m); return true }); err != nil {
		t.Fatal(err)
	}
	if len(metas1) != 5 {
		t.Fatalf("iterated %d", len(metas1))
	}
	for i, m := range metas1 {
		if m.UID != uint32(i+1) || m.InternalDate.After(now) || m.InternalDate.Before(now.Add(-730*24*time.Hour)) {
			t.Errorf("meta = %+v", m)
		}
		if i > 0 && m.InternalDate.Before(metas1[i-1].InternalDate) {
			t.Errorf("dates not monotonic: %v then %v", metas1[i-1].InternalDate, m.InternalDate)
		}
		if m.Size < 100 || m.Size > 200 || m.Envelope.Subject == "" {
			t.Errorf("meta = %+v", m)
		}
	}
	s2, _ := newTestStore(t, 5, 5)
	u2 := s2.GetOrCreate("alice@example.com")
	var metas2 []MessageMeta
	_ = u2.Iterate(inbox.ID, func(m MessageMeta) bool { metas2 = append(metas2, m); return true })
	for i := range metas1 {
		if metas1[i].Size != metas2[i].Size || !metas1[i].InternalDate.Equal(metas2[i].InternalDate) || metas1[i].Envelope != metas2[i].Envelope {
			t.Fatalf("not deterministic at %d: %+v vs %+v", i, metas1[i], metas2[i])
		}
	}
	if _, content, err := u1.MessageByUID(inbox.ID, 3); err != nil || content.Size() != metas1[2].Size {
		t.Fatalf("MessageByUID err=%v", err)
	}
}

func TestFlagsSparseOverrideAndVersion(t *testing.T) {
	s, _ := newTestStore(t, 5, 5)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	m, err := u.SetFlags(inbox.ID, 3, FlagSeen|FlagFlagged)
	if err != nil {
		t.Fatal(err)
	}
	if m.Flags != FlagSeen|FlagFlagged || m.Version != 2 {
		t.Fatalf("meta = %+v", m)
	}
	st := u.folders[inbox.ID]
	if len(st.overrides) != 1 || len(st.appended) != 0 {
		t.Fatalf("overrides=%d appended=%d", len(st.overrides), len(st.appended))
	}
	entries, ok := u.Journal().Since(0)
	if !ok || len(entries) != 1 || entries[0].Kind != "mail_updated" || entries[0].MessageID != uint64(m.ID) || entries[0].Flags != uint32(m.Flags) {
		t.Fatalf("journal = %+v ok=%v", entries, ok)
	}
	if _, err := u.SetFlags(inbox.ID, 99, FlagSeen); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing uid err=%v", err)
	}
	if _, err := u.SetFlags("nope", 1, FlagSeen); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("missing folder err=%v", err)
	}
}

func TestFolderCRUDAndCrossMapping(t *testing.T) {
	s, _ := newTestStore(t, 2, 2)
	u := s.GetOrCreate("alice@example.com")
	if _, err := u.CreateFolder("", ""); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := u.CreateFolder("a/b", ""); err == nil {
		t.Fatal("slash name accepted")
	}
	if _, err := u.CreateFolder("Projects", "missing"); err == nil {
		t.Fatal("missing parent accepted")
	}
	projects, err := u.CreateFolder("Projects", "")
	if err != nil || projects.Kind != FolderCustom || projects.UIDValidity == 0 {
		t.Fatalf("create=%+v err=%v", projects, err)
	}
	if _, err := u.CreateFolder("Projects", ""); err == nil {
		t.Fatal("duplicate accepted")
	}
	child, err := u.CreateFolder("2026", projects.ID)
	if err != nil || child.ParentID != projects.ID {
		t.Fatalf("child=%+v err=%v", child, err)
	}
	inbox, _ := u.StandardFolder(FolderInbox)
	if err := u.RenameFolder(inbox.ID, "X"); !errors.Is(err, ErrStandardFolder) {
		t.Fatalf("rename inbox err=%v", err)
	}
	if err := u.DeleteFolder(inbox.ID); !errors.Is(err, ErrStandardFolder) {
		t.Fatalf("delete inbox err=%v", err)
	}
	if err := u.DeleteFolder(projects.ID); !errors.Is(err, ErrFolderNotEmpty) {
		t.Fatalf("delete non-empty err=%v", err)
	}
	if err := u.RenameFolder(child.ID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteFolder(child.ID); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteFolder(projects.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := u.Folder(projects.ID); ok {
		t.Fatal("deleted folder still present")
	}
}

func TestAppendMoveCopyExpunge(t *testing.T) {
	s, _ := newTestStore(t, 3, 3)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	sent, _ := u.StandardFolder(FolderSent)
	trash, _ := u.StandardFolder(FolderTrash)
	raw := messagegen.Generate(messagegen.Spec{MessageSeed: 77, Size: 500, Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), From: "a@b.com", To: "alice@example.com"})
	appended, err := u.Append(sent.ID, FlagDraft, time.Time{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if appended.UID != 1 || appended.Flags != FlagDraft || appended.InternalDate.IsZero() {
		t.Fatalf("appended=%+v", appended)
	}
	if _, _, err := u.MessageByID(appended.ID); err != nil {
		t.Fatal(err)
	}
	// Copy initial inbox mail to Sent.
	copied, err := u.CopyMessage(inbox.ID, 1, sent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if copied.FolderID != sent.ID || copied.UID != 2 || copied.ID == appended.ID {
		t.Fatalf("copied=%+v", copied)
	}
	if _, _, err := u.MessageByUID(inbox.ID, 1); err != nil {
		t.Fatal("copy removed source")
	}
	// Move initial inbox mail 2 to Trash.
	moved, err := u.MoveMessage(inbox.ID, 2, trash.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.FolderID != trash.ID || moved.UID != 1 || moved.ID == 0 {
		t.Fatalf("moved=%+v", moved)
	}
	if _, _, err := u.MessageByUID(inbox.ID, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("source still present err=%v", err)
	}
	if _, err := u.MoveMessage(inbox.ID, 1, "missing"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("missing dest err=%v", err)
	}
	// Delete appended UID 1 in Sent, then expunge flagged messages.
	if _, err := u.SetFlags(sent.ID, 1, FlagDeleted); err != nil {
		t.Fatal(err)
	}
	removed, err := u.Expunge(sent.ID, []uint32{1})
	if err != nil || len(removed) != 1 || removed[0] != 1 {
		t.Fatalf("expunge removed=%v err=%v", removed, err)
	}
	if err := u.DeleteMessage(sent.ID, 2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := u.MessageByID(copied.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted id err=%v", err)
	}
	entries, _ := u.Journal().Since(0)
	kinds := map[string]bool{}
	for _, e := range entries {
		kinds[string(e.Kind)] = true
	}
	for _, k := range []string{"mail_added", "mail_updated", "mail_moved", "mail_removed"} {
		if !kinds[k] {
			t.Errorf("journal missing kind %s: %+v", k, entries)
		}
	}
}

func TestExpungeRenumbersUIDs(t *testing.T) {
	s, _ := newTestStore(t, 5, 5)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	for _, uid := range []uint32{2, 4} {
		if _, err := u.SetFlags(inbox.ID, uid, FlagDeleted); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := u.Expunge(inbox.ID, nil)
	if err != nil || len(removed) != 2 || removed[0] != 2 || removed[1] != 4 {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	var uids []uint32
	_ = u.Iterate(inbox.ID, func(m MessageMeta) bool { uids = append(uids, m.UID); return true })
	if len(uids) != 3 || uids[0] != 1 || uids[1] != 3 || uids[2] != 5 {
		t.Fatalf("remaining uids=%v", uids)
	}
}

func TestUIDNextNeverReused(t *testing.T) {
	s, _ := newTestStore(t, 5, 5)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	c, _ := messagegen.ParseRaw([]byte("Subject: raw\r\n\r\nbody"))
	m1, err := u.Append(inbox.ID, 0, time.Time{}, c)
	if err != nil || m1.UID != 6 {
		t.Fatalf("append1=%+v err=%v", m1, err)
	}
	if err := u.DeleteMessage(inbox.ID, m1.UID); err != nil {
		t.Fatal(err)
	}
	m2, err := u.Append(inbox.ID, 0, time.Time{}, c)
	if err != nil || m2.UID != 7 {
		t.Fatalf("append2=%+v err=%v", m2, err)
	}
	counts, _ := u.Counts(inbox.ID)
	if counts.UIDNext != 8 {
		t.Fatalf("UIDNext=%d", counts.UIDNext)
	}
}

func TestInitialMailboxSparseStorage(t *testing.T) {
	s, _ := newTestStore(t, 20000, 20000)
	u := s.GetOrCreate("big@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	st := u.folders[inbox.ID]
	if st.initialCount != 20000 || len(st.appended) != 0 || len(st.overrides) != 0 {
		t.Fatalf("not sparse: initial=%d appended=%d overrides=%d", st.initialCount, len(st.appended), len(st.overrides))
	}
	var count int
	_ = u.Iterate(inbox.ID, func(m MessageMeta) bool { count++; return count < 10 })
	if count != 10 {
		t.Fatalf("iterated %d", count)
	}
	if _, _, err := u.MessageByUID(inbox.ID, 19999); err != nil {
		t.Fatal(err)
	}
}
