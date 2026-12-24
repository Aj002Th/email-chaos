package scheduler

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
)

func TestTouchKeepsHTTPUsersActiveUntilExpiry(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(schedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	obs := metrics.New()
	ms := mailbox.NewStore(cfg, func() time.Time { return now }, obs)
	s := New(ms, cfg, func() time.Time { return now }, rand.New(rand.NewSource(1)), obs)

	s.Touch("alice@example.com")
	if got := s.EffectiveRate("example.com"); got != 10 {
		t.Fatalf("touched active rate=%v want 10", got)
	}
	s.Tick(now)
	u := ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	if counts, _ := u.Counts(inbox.ID); counts.Messages != 1 {
		t.Fatalf("touch did not drive scheduler: messages=%d", counts.Messages)
	}
	now = now.Add(touchTTL + time.Second)
	if got := s.EffectiveRate("example.com"); got != 0 {
		t.Fatalf("expired touch rate=%v want 0", got)
	}
	s.Tick(now)
	if counts, _ := u.Counts(inbox.ID); counts.Messages != 1 {
		t.Fatalf("expired touch still generated mail: messages=%d", counts.Messages)
	}
}
