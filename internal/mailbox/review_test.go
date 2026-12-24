package mailbox

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/messagegen"
	"mail-chaos/internal/metrics"
)

func TestMessageByIDNoTruncation(t *testing.T) {
	s, _ := newTestStore(t, 5, 5)
	u := s.GetOrCreate("alice@example.com")
	if meta, _, err := u.MessageByID(MessageID((uint64(1) << 32) + 1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MessageByID((1<<32)+1) = %+v err=%v, want ErrNotFound", meta, err)
	}
}

func TestMovedJournalRecordsOldMessageID(t *testing.T) {
	s, _ := newTestStore(t, 3, 3)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	trash, _ := u.StandardFolder(FolderTrash)
	old, _, err := u.MessageByUID(inbox.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := u.MoveMessage(inbox.ID, 2, trash.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := u.Journal().Since(0)
	var found bool
	for _, e := range entries {
		if e.Kind == "mail_moved" {
			found = true
			if e.OldMessageID != uint64(old.ID) {
				t.Fatalf("OldMessageID=%d want %d", e.OldMessageID, old.ID)
			}
			if e.MessageID != uint64(moved.ID) || e.MessageID == e.OldMessageID {
				t.Fatalf("new MessageID=%d moved=%d old=%d", e.MessageID, moved.ID, old.ID)
			}
			if e.OldFolderID != inbox.ID || e.FolderID != trash.ID {
				t.Fatalf("folders old=%s new=%s", e.OldFolderID, e.FolderID)
			}
		}
	}
	if !found {
		t.Fatal("mail_moved entry missing")
	}
}

func TestAtomicFlagUpdatesConcurrent(t *testing.T) {
	s, _ := newTestStore(t, 3, 3)
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = u.AddFlags(inbox.ID, 1, FlagSeen) }()
		go func() { defer wg.Done(); _, _ = u.AddFlags(inbox.ID, 1, FlagFlagged) }()
	}
	wg.Wait()
	meta, _, err := u.MessageByUID(inbox.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Flags&FlagSeen == 0 || meta.Flags&FlagFlagged == 0 {
		t.Fatalf("concurrent AddFlags lost a flag: %+v", meta.Flags)
	}
	if _, err := u.ClearFlags(inbox.ID, 1, FlagSeen); err != nil {
		t.Fatal(err)
	}
	meta, _, _ = u.MessageByUID(inbox.ID, 1)
	if meta.Flags&FlagSeen != 0 || meta.Flags&FlagFlagged == 0 {
		t.Fatalf("ClearFlags touched unrelated flags: %+v", meta.Flags)
	}
}

func TestHotReloadChangeHistoryUpdatesExistingUsers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	write := func(limit string) {
		yaml := "mailbox:\n  change_history: " + limit + "\ndefaults:\n  initial_mail:\n    mail_size_min: 100\n    mail_size_max: 200\n    buckets:\n      - { min_count: 2, max_count: 2, weight: 1 }\n"
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("1")
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := NewStore(cfg, func() time.Time { return now }, metrics.New())
	u := s.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(FolderInbox)
	raw, err := messagegen.ParseRaw([]byte("Subject: raw\r\n\r\nbody"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(inbox.ID, 0, now, raw); err != nil {
		t.Fatal(err)
	}
	write("10")
	if err := cfg.Reload(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := u.Append(inbox.ID, 0, now, raw); err != nil {
			t.Fatal(err)
		}
	}
	entries, ok := u.Journal().Since(0)
	if !ok || len(entries) != 4 {
		t.Fatalf("journal after hot reload ok=%v len=%d entries=%+v", ok, len(entries), entries)
	}
}
