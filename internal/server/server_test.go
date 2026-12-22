package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/metrics"
)

const serverTestYAML = `
log: { level: error, format: text }
admin: { listen_addr: "127.0.0.1:0" }
auth:
  password: "supersecret"
protocols:
  imap: { listen_addr: "127.0.0.1:0", starttls: false, tls: { mode: off } }
  ews: { listen_addr: "127.0.0.1:0", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: off } }
  graph: { listen_addr: "127.0.0.1:0", base_path: "/v1.0", tls: { mode: off } }
mailbox: { change_history: 10 }
shutdown_timeout: 1s
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 1, max_count: 1, weight: 1 }
  new_mail: { rate: 0 }
`

func startServer(t *testing.T, yaml string) (*Server, Endpoints) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := config.NewStore(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, logger, metrics.New())
	eps, err := srv.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, eps
}

func TestStartEndpointsAndShutdown(t *testing.T) {
	srv, eps := startServer(t, serverTestYAML)
	for name, addr := range map[string]string{"imap": eps.IMAP, "ews": eps.EWS, "graph": eps.Graph, "admin": eps.Admin} {
		if addr == "" {
			t.Fatalf("%s endpoint empty", name)
		}
	}
	resp, err := http.Get("http://" + eps.Admin + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok\n" {
		t.Fatalf("healthz status=%d body=%q", resp.StatusCode, body)
	}
	resp, err = http.Get("http://" + eps.Admin + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "mailchaos_active_connections") {
		t.Fatalf("metrics body=%s", body)
	}
	resp, err = http.Get("http://" + eps.Admin + "/debug/config/effective?domain=example.com")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "reset_rate") || strings.Contains(string(body), "supersecret") {
		t.Fatalf("debug config body=%s", body)
	}
	// IMAP greeting works.
	conn, err := net.Dial("tcp", eps.IMAP)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 128)
	n, err := conn.Read(buf)
	conn.Close()
	if err != nil || !strings.Contains(string(buf[:n]), "* OK") {
		t.Fatalf("imap greeting n=%d err=%v", n, err)
	}
	// Shutdown closes listeners.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get("http://" + eps.Admin + "/healthz"); err == nil {
		t.Fatal("admin still reachable after shutdown")
	}
}

func TestShutdownCancelsHangingConnections(t *testing.T) {
	yaml := strings.Replace(serverTestYAML, "new_mail: { rate: 0 }", "new_mail: { rate: 0 }\n  network:\n    read_hang_min_ms: 5000\n    read_hang_max_ms: 5000", 1)
	srv, eps := startServer(t, yaml)
	conn, err := net.Dial("tcp", eps.IMAP)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	buf := make([]byte, 128)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = conn.Read(buf)
	// Trigger a read hang by sending a command; server should be sleeping before reading.
	_, _ = conn.Write([]byte("a1 LOGIN a@b.com supersecret\r\n"))
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 800*time.Millisecond {
		t.Fatalf("shutdown took too long: %v", elapsed)
	}
}
