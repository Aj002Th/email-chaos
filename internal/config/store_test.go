package config

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T, initial string) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := NewStore(path, logger)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return st, path
}

func TestStoreReloadChangesProfile(t *testing.T) {
	initial := "defaults:\n  network:\n    reset_rate: 0\n"
	st, path := newTestStore(t, initial)
	if got := st.ProfileFor("example.com").Network.ResetRate; got != 0 {
		t.Fatalf("initial reset_rate = %v", got)
	}
	next := "defaults:\n  network:\n    reset_rate: 0.3\n"
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := st.ProfileFor("example.com").Network.ResetRate; got != 0.3 {
		t.Fatalf("reloaded reset_rate = %v", got)
	}
	if got := st.Current().Defaults.Network.ResetRate; got != 0.3 {
		t.Fatalf("Current defaults reset_rate = %v", got)
	}
}

func TestStoreReloadInvalidKeepsOld(t *testing.T) {
	initial := "defaults:\n  network:\n    reset_rate: 0.2\n"
	st, path := newTestStore(t, initial)
	for _, bad := range []string{
		"defaults: [\n",
		"defaults:\n  pre_auth_connect:\n    reject_rate: 2\n",
	} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := st.Reload(); err == nil {
			t.Fatalf("Reload(%q) succeeded, want error", bad)
		}
		if got := st.ProfileFor("example.com").Network.ResetRate; got != 0.2 {
			t.Fatalf("after failed reload reset_rate = %v, want 0.2", got)
		}
	}
}

func TestReloadIgnoresStartupFixedFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	initial := "protocols:\n  imap:\n    listen_addr: 127.0.0.1:1143\ndefaults:\n  network:\n    reset_rate: 0\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	var logBuf strings.Builder
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	st, err := NewStore(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	next := "protocols:\n  imap:\n    listen_addr: 127.0.0.1:2143\ndefaults:\n  network:\n    reset_rate: 0.4\n"
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := st.Current().Protocols.IMAP.ListenAddr; got != "127.0.0.1:1143" {
		t.Fatalf("listen_addr changed to %q", got)
	}
	if got := st.ProfileFor("").Network.ResetRate; got != 0.4 {
		t.Fatalf("reset_rate = %v, want 0.4", got)
	}
	if !strings.Contains(logBuf.String(), "IMAP") && !strings.Contains(logBuf.String(), "listen_addr") {
		t.Fatalf("expected warning about ignored startup field, got %q", logBuf.String())
	}
}

func TestStoreWatchReloads(t *testing.T) {
	oldInterval := watchInterval
	watchInterval = 10 * time.Millisecond
	defer func() { watchInterval = oldInterval }()

	st, path := newTestStore(t, "defaults:\n  network:\n    reset_rate: 0\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go st.Watch(ctx)

	if err := os.WriteFile(path, []byte("defaults:\n  network:\n    reset_rate: 0.7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st.ProfileFor("example.com").Network.ResetRate == 0.7 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Watch did not reload changed config")
}
