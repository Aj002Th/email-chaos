package imapchaos

import (
	"testing"
	"time"

	"imap-chaos/internal/config"
)

func TestBodyRateLimitsFetch(t *testing.T) {
	limited := testConfig(0)
	limited.Global.InitialMail.MailSizeMin = 4000
	limited.Global.InitialMail.MailSizeMax = 4000
	limited.Global.BodyTransfer = config.BodyTransfer{BytesPerSec: 20000, ChunkMinBytes: 1000, ChunkMaxBytes: 1000}
	_, addr := startServer(t, limited)
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")
	start := time.Now()
	_, literals, done := s.command("UID FETCH 1 (BODY.PEEK[])")
	elapsed := time.Since(start)
	if len(literals) != 1 || len(literals[0]) != 4000 || !contains([]string{done}, "OK") {
		t.Fatalf("len %d done %s", len(literals), done)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("limited fetch took %s", elapsed)
	}

	open := testConfig(0)
	open.Global.InitialMail.MailSizeMin = 4000
	open.Global.InitialMail.MailSizeMax = 4000
	_, addr = startServer(t, open)
	s = dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")
	start = time.Now()
	s.command("UID FETCH 1 (BODY.PEEK[])")
	if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
		t.Fatalf("unlimited fetch took %s", elapsed)
	}
}

func TestWriteHangWaitsPerChunk(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.InitialMail.MailSizeMin = 2000
	cfg.Global.InitialMail.MailSizeMax = 2000
	cfg.Global.BodyTransfer = config.BodyTransfer{ChunkMinBytes: 1000, ChunkMaxBytes: 1000}
	cfg.Global.Network.WriteHangMinMs = 100
	cfg.Global.Network.WriteHangMaxMs = 100
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")
	start := time.Now()
	_, literals, _ := s.command("UID FETCH 1 (BODY.PEEK[])")
	if len(literals) != 1 || len(literals[0]) != 2000 {
		t.Fatalf("len %d", len(literals))
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("two chunks took %s", elapsed)
	}
}
