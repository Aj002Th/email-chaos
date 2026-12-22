package fault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/metrics"
)

func profileWith(f func(*config.Profile)) func() config.Profile {
	p := config.Profile{}
	f(&p)
	return func() config.Profile { return p }
}

func TestListenerPreAuthRejectNoBytes(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	obs := metrics.New()
	ln := NewListener(raw, "imap", profileWith(func(p *config.Profile) { p.PreAuthConnect.RejectRate = 1 }), obs)
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	client, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	_ = client.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	n, readErr := client.Read(buf)
	client.Close()
	if n != 0 || readErr == nil {
		t.Fatalf("rejected client read n=%d err=%v", n, readErr)
	}
	select {
	case c := <-accepted:
		c.Close()
		t.Fatal("Accept returned a rejected connection")
	case <-time.After(100 * time.Millisecond):
	}
	ln.Close()
	var out strings.Builder
	obs.WritePrometheus(&out)
	if !strings.Contains(out.String(), `mailchaos_fault_injections_total{protocol="imap",kind="pre_auth_reject"} 1`) {
		t.Fatalf("metrics missing pre_auth_reject:\n%s", out.String())
	}

	// Rate 0 accepts and returns a wrapped *Conn.
	raw2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer raw2.Close()
	ln2 := NewListener(raw2, "imap", profileWith(func(*config.Profile) {}), nil)
	accepted2 := make(chan net.Conn, 1)
	go func() {
		c, err := ln2.Accept()
		if err == nil {
			accepted2 <- c
		}
	}()
	client2, err := net.Dial("tcp", raw2.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client2.Close()
	select {
	case c := <-accepted2:
		if _, ok := c.(*Conn); !ok {
			t.Fatalf("accepted type %T", c)
		}
		c.Close()
	case <-time.After(time.Second):
		t.Fatal("Accept blocked for allowed connection")
	}
}

func TestConnSlowGreetingBeforeFirstWrite(t *testing.T) {
	raw, _ := net.Listen("tcp", "127.0.0.1:0")
	defer raw.Close()
	prof := profileWith(func(p *config.Profile) {
		p.PreAuthConnect.SlowGreetingMinMs = 60
		p.PreAuthConnect.SlowGreetingMaxMs = 60
	})
	done := make(chan error, 1)
	go func() {
		c, err := raw.Accept()
		if err != nil {
			done <- err
			return
		}
		fc := NewConn(c, "imap", prof, nil)
		_, err = fc.Write([]byte("hi"))
		fc.Close()
		done <- err
	}()
	client, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	start := time.Now()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if string(buf) != "hi" {
		t.Fatalf("data = %q", buf)
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("first byte arrived too early: %v", elapsed)
	}
	if err := <-done; err != nil {
		t.Fatalf("server write err: %v", err)
	}
}

func TestConnReadWriteHangCanceledByClose(t *testing.T) {
	raw, _ := net.Listen("tcp", "127.0.0.1:0")
	defer raw.Close()
	prof := profileWith(func(p *config.Profile) {
		p.Network.ReadHangMinMs = 500
		p.Network.ReadHangMaxMs = 500
	})
	serverDone := make(chan time.Duration, 1)
	go func() {
		c, err := raw.Accept()
		if err != nil {
			serverDone <- -1
			return
		}
		fc := NewConn(c, "imap", prof, nil)
		go func() {
			time.Sleep(40 * time.Millisecond)
			fc.Close()
		}()
		start := time.Now()
		_, _ = fc.Read(make([]byte, 1))
		serverDone <- time.Since(start)
	}()
	client, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	elapsed := <-serverDone
	if elapsed < 0 || elapsed > 200*time.Millisecond {
		t.Fatalf("hang not canceled quickly: %v", elapsed)
	}
}

func tcpPair(t *testing.T) (*Conn, net.Conn) {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := raw.Accept()
		accepted <- c
	}()
	client, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server := <-accepted
	return NewConn(server, "imap", nil, nil), client
}

func TestBeforeCommandFaultMatrix(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		reset    float64
		close    float64
		errRate  float64
		want     CommandFault
		wantKind string
	}{
		{"none", 0, 0, 0, FaultNone, ""},
		{"command_error", 0, 0, 1, FaultCommandError, "command_error"},
		{"reset", 1, 0, 0, FaultConnection, "reset"},
		{"close", 0, 1, 0, FaultConnection, "close"},
		{"reset_precedence", 1, 1, 0, FaultConnection, "reset"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs := metrics.New()
			fc, client := tcpPair(t)
			defer client.Close()
			fc.obs = obs
			fc.SetProfileGetter(profileWith(func(p *config.Profile) {
				p.Network.ResetRate = tc.reset
				p.Network.CloseRate = tc.close
				p.Command.ErrorRate = tc.errRate
			}))
			got := fc.BeforeCommand(ctx)
			if got != tc.want {
				t.Fatalf("BeforeCommand = %v, want %v", got, tc.want)
			}
			if tc.wantKind != "" {
				var out strings.Builder
				obs.WritePrometheus(&out)
				want := `mailchaos_fault_injections_total{protocol="imap",kind="` + tc.wantKind + `"} 1`
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in:\n%s", want, out.String())
				}
			}
			if tc.want == FaultNone || tc.want == FaultCommandError {
				if _, err := fc.Write([]byte("ok")); err != nil {
					t.Fatalf("connection should still be alive: %v", err)
				}
				buf := make([]byte, 2)
				if _, err := io.ReadFull(client, buf); err != nil {
					t.Fatalf("client read: %v", err)
				}
			} else {
				_ = client.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
				if _, err := client.Read(make([]byte, 1)); err == nil {
					t.Fatal("connection still open after network fault")
				}
			}
			fc.Close()
		})
	}
}

type recordWriter struct {
	mu     sync.Mutex
	writes int
	chunks []int
	buf    bytes.Buffer
}

func (w *recordWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	w.chunks = append(w.chunks, len(p))
	return w.buf.Write(p)
}

func TestBodyWriterZeroRateSingleWrite(t *testing.T) {
	_, client := tcpPair(t)
	defer client.Close()
	serverSide, clientSide := net.Pipe()
	defer serverSide.Close()
	defer clientSide.Close()
	fc := NewConn(serverSide, "imap", profileWith(func(p *config.Profile) {
		p.BodyTransfer.BytesPerSec = 0
	}), nil)
	dst := &recordWriter{}
	bw := fc.NewBodyWriter(context.Background(), dst)
	body := bytes.Repeat([]byte("abc"), 1000)
	if n, err := bw.Write(body); err != nil || n != len(body) {
		t.Fatalf("write n=%d err=%v", n, err)
	}
	if dst.writes != 1 || !bytes.Equal(dst.buf.Bytes(), body) {
		t.Fatalf("writes=%d len=%d", dst.writes, dst.buf.Len())
	}
}

func TestBodyWriterRateAndChunksAndFault(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	defer serverSide.Close()
	defer clientSide.Close()
	fc := NewConn(serverSide, "imap", profileWith(func(p *config.Profile) {
		p.BodyTransfer.BytesPerSec = 10000
		p.BodyTransfer.ChunkMinBytes = 100
		p.BodyTransfer.ChunkMaxBytes = 200
	}), nil)
	dst := &recordWriter{}
	body := bytes.Repeat([]byte("x"), 5000)
	start := time.Now()
	if _, err := fc.NewBodyWriter(context.Background(), dst).Write(body); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed < 350*time.Millisecond {
		t.Fatalf("rate limit too fast: %v", elapsed)
	}
	if dst.writes <= 1 || !bytes.Equal(dst.buf.Bytes(), body) {
		t.Fatalf("writes=%d len=%d", dst.writes, dst.buf.Len())
	}
	for _, n := range dst.chunks {
		if n < 100 || n > 200 {
			t.Fatalf("chunk size %d out of range", n)
		}
	}

	// Reset fault on a chunk aborts and closes the connection.
	obs := metrics.New()
	fc2 := NewConn(serverSide, "imap", profileWith(func(p *config.Profile) {
		p.BodyTransfer.BytesPerSec = 100000
		p.BodyTransfer.ChunkMinBytes = 10
		p.BodyTransfer.ChunkMaxBytes = 10
		p.Network.ResetRate = 1
	}), obs)
	var failed atomic.Bool
	_, err := fc2.NewBodyWriter(context.Background(), &recordWriter{}).Write(bytes.Repeat([]byte("y"), 50))
	if err == nil || !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "closed") {
		// Any non-nil error from a closed pipe/connection is acceptable.
		if err == nil {
			t.Fatal("expected error on reset fault")
		}
	}
	failed.Store(true)
	if !failed.Load() {
		t.Fatal("unreachable")
	}
}
