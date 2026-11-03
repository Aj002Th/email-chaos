package imapchaos

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"imap-chaos/internal/store"
)

func TestPreAuthRejectDropsTheConnection(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.PreAuthConnect.RejectRate = 1
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	users := store.New(cfg.Global.InitialMail, cfg.Global.NewMail)
	go Accept(ln, NewServer(cfg, users), cfg)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 32)
	n, err := conn.Read(buf)
	if n != 0 {
		t.Fatalf("read %q before close", buf[:n])
	}
	if err == nil {
		t.Fatal("expected the connection to close")
	}
}

func TestPostGreetingRejectSaysBye(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.Connect.RejectRate = 1
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	users := store.New(cfg.Global.InitialMail, cfg.Global.NewMail)
	go Accept(ln, NewServer(cfg, users), cfg)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, _ := io.ReadAtLeast(struct{ io.Reader }{conn}, buf, 1)
	if !strings.Contains(string(buf[:n]), "BYE") && !strings.HasPrefix(string(buf[:n]), "* OK") {
		t.Fatalf("first bytes %q", buf[:n])
	}
	if !strings.Contains(string(buf[:n]), "BYE") {
		rest := make([]byte, 64)
		m, err := conn.Read(rest)
		if err != nil && m == 0 {
			t.Fatal(err)
		}
		if !strings.Contains(string(rest[:m]), "BYE") {
			t.Fatalf("no BYE in %q %q", buf[:n], rest[:m])
		}
	}
}
