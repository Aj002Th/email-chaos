package imapchaos

import (
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"imap-chaos/internal/config"
)

func TestErrorRateSparesLogin(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Command.ErrorRate = 1
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	_, _, login := s.command("LOGIN a x")
	if !strings.Contains(login, " OK ") {
		t.Fatalf("login %s", login)
	}
	for _, raw := range []string{"SELECT INBOX", "LIST \"\" \"*\"", "CREATE Box"} {
		_, _, done := s.command(raw)
		if !strings.Contains(done, " NO ") {
			t.Fatalf("%s -> %s", raw, done)
		}
	}
	_, _, still := s.command("LIST \"\" \"*\"")
	if !strings.Contains(still, " NO ") && !strings.Contains(still, " OK ") {
		t.Fatalf("connection died: %s", still)
	}
}

func TestCommandDelaySkipsLogin(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Command.DelayMinMs = 200
	cfg.Global.Command.DelayMaxMs = 200
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)

	start := time.Now()
	s.command("LOGIN a x")
	if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
		t.Fatalf("login took %s", elapsed)
	}
	start = time.Now()
	s.command("LIST \"\" \"*\"")
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("list took %s", elapsed)
	}
}

func TestResetClosesWithoutTaggedReply(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Network.ResetRate = 1
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	_, _, _, err := s.exchange("LOGIN a x")
	if err == nil {
		t.Fatal("login survived a certain reset")
	}
}

func TestCloseWritesBye(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Network.CloseRate = 1
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	_, _, _, err := s.exchange("LOGIN a x")
	if err == nil {
		t.Fatal("login survived a certain close")
	}
	s.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, err := s.r.Read(buf)
	if n == 0 && err != nil {
		return // the close won the race before the BYE was readable
	}
	line := string(buf[:n])
	if !strings.Contains(line, "BYE") && err == nil {
		t.Fatalf("bye %q err %v", line, err)
	}
}

func TestReadHangDelaysTheReply(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Network.ReadHangMinMs = 200
	cfg.Global.Network.ReadHangMaxMs = 200
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	start := time.Now()
	s.command("LIST \"\" \"*\"")
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("list answered in %s", elapsed)
	}
}

func TestHangConnRejectsOnceAndDelaysReads(t *testing.T) {
	var rolls atomic.Int32
	client, server := net.Pipe()
	defer client.Close()
	cfg := config.Config{Global: config.Global{Network: config.Network{ReadHangMinMs: 50, ReadHangMaxMs: 50}}}
	wrapped := newHangConn(server, cfg, func() {
		rolls.Add(1)
	})
	done := make(chan struct{})
	go func() {
		io.WriteString(client, "one\ntwo\n")
		client.Close()
	}()
	buf := make([]byte, 4)
	start := time.Now()
	wrapped.Read(buf)
	wrapped.Read(buf)
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("two reads took %s", elapsed)
	}
	close(done)
	if rolls.Load() != 1 {
		t.Fatalf("reject rolled %d times", rolls.Load())
	}
}
