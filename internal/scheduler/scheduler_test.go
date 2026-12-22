package scheduler

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
)

const schedConfig = `
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 0, max_count: 0, weight: 1 }
  new_mail:
    rate: 10
    mail_size_min: 100
    mail_size_max: 200
    burst_probability: 0
    min_virtual_users: 1
`

func newSched(t *testing.T, yaml string, now time.Time, seed int64) (*Scheduler, *mailbox.Store, *metrics.Registry) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	obs := metrics.New()
	ms := mailbox.NewStore(cfg, func() time.Time { return now }, obs)
	return New(ms, cfg, func() time.Time { return now }, rand.New(rand.NewSource(seed)), obs), ms, obs
}

func TestEffectiveRateFormula(t *testing.T) {
	yaml := strings.Replace(schedConfig, "rate: 10", "rate: 2", 1)
	yaml = strings.Replace(yaml, "min_virtual_users: 1", "min_virtual_users: 100", 1)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, _, _ := newSched(t, yaml, now, 1)
	if got := s.EffectiveRate("example.com"); got != 0 {
		t.Fatalf("no active rate = %v", got)
	}
	release := s.Acquire("alice@example.com")
	if got := s.EffectiveRate("example.com"); got != 0.02 {
		t.Fatalf("1 active rate = %v, want 0.02", got)
	}
	var releases []func()
	for i := 0; i < 199; i++ {
		releases = append(releases, s.Acquire("u"+strings.Repeat("x", i+1)+"@example.com"))
	}
	if got := s.EffectiveRate("example.com"); got != 2.0 {
		t.Fatalf("200 active rate = %v, want 2.0", got)
	}
	release()
	for _, r := range releases {
		r()
	}
	if got := s.EffectiveRate("example.com"); got != 0 {
		t.Fatalf("after release rate = %v", got)
	}
}

func TestAcquireReleaseDedup(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, _, _ := newSched(t, schedConfig, now, 1)
	r1 := s.Acquire("alice@example.com")
	r2 := s.Acquire("alice@example.com")
	if got := s.EffectiveRate("example.com"); got != 10 {
		t.Fatalf("dedup active rate = %v", got)
	}
	r1()
	if got := s.EffectiveRate("example.com"); got != 10 {
		t.Fatalf("one connection released rate = %v", got)
	}
	r2()
	r2()
	if got := s.EffectiveRate("example.com"); got != 0 {
		t.Fatalf("all released rate = %v", got)
	}
}

func TestTickAddsGeneratedMail(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, ms, obs := newSched(t, schedConfig, now, 1)
	release := s.Acquire("alice@example.com")
	defer release()
	s.Tick(now)
	u := ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	var metas []mailbox.MessageMeta
	if err := u.Iterate(inbox.ID, func(m mailbox.MessageMeta) bool { metas = append(metas, m); return true }); err != nil {
		t.Fatal(err)
	}
	if len(metas) != 1 {
		t.Fatalf("messages = %d, want 1", len(metas))
	}
	m := metas[0]
	if m.Size < 100 || m.Size > 200 || !m.InternalDate.Equal(now) || m.UID != 1 {
		t.Fatalf("meta = %+v", m)
	}
	entries, ok := u.Journal().Since(0)
	if !ok || len(entries) != 1 || entries[0].Kind != "mail_added" {
		t.Fatalf("journal = %+v ok=%v", entries, ok)
	}
	if !strings.Contains(prometheus(obs), `mailchaos_generated_mails_total{domain="example.com"} 1`) {
		t.Fatalf("generated metric missing:\n%s", prometheus(obs))
	}
}

func prometheus(obs *metrics.Registry) string {
	var b strings.Builder
	obs.WritePrometheus(&b)
	return b.String()
}

func TestBurstProduces2To10(t *testing.T) {
	yaml := strings.Replace(schedConfig, "burst_probability: 0", "burst_probability: 1", 1)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, ms, _ := newSched(t, yaml, now, 7)
	release := s.Acquire("alice@example.com")
	defer release()
	s.Tick(now)
	u := ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	var uids []uint32
	_ = u.Iterate(inbox.ID, func(m mailbox.MessageMeta) bool { uids = append(uids, m.UID); return true })
	if len(uids) < 2 || len(uids) > 10 {
		t.Fatalf("burst count = %d, uids=%v", len(uids), uids)
	}
	for i := 1; i < len(uids); i++ {
		if uids[i] <= uids[i-1] {
			t.Fatalf("uids not increasing: %v", uids)
		}
	}
}

func TestNoActiveNoMail(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, ms, _ := newSched(t, schedConfig, now, 1)
	s.Tick(now)
	if len(ms.Users()) != 0 {
		t.Fatalf("users created without active session: %v", ms.Users())
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, _, _ := newSched(t, schedConfig, now, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after context cancel")
	}
}
