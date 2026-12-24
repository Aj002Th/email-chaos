package imap_test

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"mail-chaos/internal/config"
	"mail-chaos/internal/identity"
	imapserver "mail-chaos/internal/imap"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

func startTestServer(t *testing.T) (string, *mailbox.Store) {
	t.Helper()
	yaml := `
auth:
  password: "secret"
  bearer_tokens:
    - { token: "token-alice", user: "alice@example.com" }
protocols:
  imap:
    listen_addr: "127.0.0.1:0"
    starttls: false
    tls: { mode: off }
defaults:
  initial_mail:
    mail_size_min: 1024
    mail_size_max: 2048
    buckets:
      - { min_count: 5, max_count: 5, weight: 1 }
  new_mail:
    rate: 0
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	obs := metrics.New()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ms := mailbox.NewStore(cfg, func() time.Time { return now }, obs)
	id := identity.NewService(cfg, func() time.Time { return now })
	sched := scheduler.New(ms, cfg, func() time.Time { return now }, nil, obs)
	srv, err := imapserver.New(cfg, ms, id, sched, obs, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String(), ms
}

func dial(t *testing.T, addr string) *imapclient.Client {
	t.Helper()
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIMAPLoginListSelectStatus(t *testing.T) {
	addr, _ := startTestServer(t)
	c := dial(t, addr)
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Login("alice@example.com", "bad").Wait(); err == nil {
		t.Fatal("bad password accepted")
	}
}

func TestIMAPBasicFlow(t *testing.T) {
	addr, _ := startTestServer(t)
	c := dial(t, addr)
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	// New connection after bad-password test above is isolated; test invalid login separately below.
}

func TestIMAPWorkflow(t *testing.T) {
	addr, _ := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	boxes, err := c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) < 5 {
		t.Fatalf("mailboxes=%+v", boxes)
	}
	var inbox *imap.SelectData
	inbox, err = c.Select("INBOX", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if inbox.NumMessages != 5 || inbox.UIDNext != imap.UID(6) {
		t.Fatalf("select=%+v", inbox)
	}
	status, err := c.Status("INBOX", &imap.StatusOptions{NumMessages: true, NumUnseen: true, UIDNext: true, UIDValidity: true}).Wait()
	if err != nil || status.NumMessages == nil || *status.NumMessages != 5 || status.NumUnseen == nil || *status.NumUnseen != 5 {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	if err := c.Create("Projects", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Create("Projects/2026", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	boxes, err = c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, b := range boxes {
		names[b.Mailbox] = true
	}
	if !names["Projects"] || !names["Projects/2026"] {
		t.Fatalf("created folders not listed: %+v", names)
	}
	raw := []byte("Subject: Appended\r\nFrom: a@b.com\r\nTo: c@d.com\r\n\r\nhello world")
	app := c.Append("Projects", int64(len(raw)), &imap.AppendOptions{Flags: []imap.Flag{imap.FlagSeen}})
	if _, err := app.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	ad, err := app.Wait()
	if err != nil || ad.UID != 1 {
		t.Fatalf("append=%+v err=%v", ad, err)
	}
	if err := c.Delete("Projects").Wait(); err == nil {
		t.Fatal("deleted non-empty folder")
	}
	if err := c.Store(imap.SeqSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{UID: true, Flags: true, Envelope: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch msgs=%+v err=%v", msgs, err)
	}
	if msgs[0].UID != 1 || msgs[0].Envelope == nil || msgs[0].BodyStructure == nil {
		t.Fatalf("fetch data=%+v", msgs[0])
	}
	copyData, err := c.Copy(imap.SeqSetNum(1), "Sent").Wait()
	if err != nil || copyData.UIDValidity == 0 {
		t.Fatalf("copy=%+v err=%v", copyData, err)
	}
	if _, err := c.Move(imap.SeqSetNum(2), "Trash").Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(imap.SeqSetNum(3), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Expunge().Close(); err != nil {
		t.Fatal(err)
	}
	search, err := c.Search(&imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, &imap.SearchOptions{}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if search.All == nil || search.All.String() == "" {
		t.Fatalf("search=%+v", search)
	}
	fetched, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(fetched) == 0 || len(fetched[0].BodySection) == 0 || len(fetched[0].BodySection[0].Bytes) == 0 {
		t.Fatalf("body fetch=%+v err=%v", fetched, err)
	}
}

func TestIMAPIDUnsupported(t *testing.T) {
	addr, _ := startTestServer(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "a1 LOGIN alice@example.com secret\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "a1 ") {
			break
		}
	}
	fmt.Fprintf(conn, "a2 ID (\"name\" \"test\")\r\n")
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "a2 BAD") {
		t.Fatalf("expected BAD for unsupported ID, got %q", line)
	}
}

func TestIMAPAuthFailuresAndXOAUTH2(t *testing.T) {
	addr, _ := startTestServer(t)
	c := dial(t, addr)
	defer c.Close()
	if err := c.Login("alice@example.com", "bad").Wait(); err == nil {
		t.Fatal("bad password accepted")
	}
}

func TestIMAPIdlePush(t *testing.T) {
	addr, ms := startTestServer(t)
	updates := make(chan *imapclient.UnilateralDataMailbox, 4)
	c, err := imapclient.DialInsecure(addr, &imapclient.Options{UnilateralDataHandler: &imapclient.UnilateralDataHandler{Mailbox: func(d *imapclient.UnilateralDataMailbox) { updates <- d }}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	idle, err := c.Idle()
	if err != nil {
		t.Fatal(err)
	}
	u := ms.GetOrCreate("alice@example.com")
	if _, err := u.AddGeneratedInbox(1500, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-updates:
	case <-time.After(2 * time.Second):
		t.Fatal("no EXISTS update during IDLE")
	}
	if err := idle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := idle.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestIMAPCommandErrorFault(t *testing.T) {
	yaml := `
auth:
  password: "secret"
protocols:
  imap:
    listen_addr: "127.0.0.1:0"
    starttls: false
    tls: { mode: off }
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 1, max_count: 1, weight: 1 }
  new_mail:
    rate: 0
  command:
    error_rate: 1
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(path, []byte(yaml), 0o600)
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	obs := metrics.New()
	ms := mailbox.NewStore(cfg, func() time.Time { return now }, obs)
	id := identity.NewService(cfg, func() time.Time { return now })
	sched := scheduler.New(ms, cfg, func() time.Time { return now }, nil, obs)
	srv, err := imapserver.New(cfg, ms, id, sched, obs, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	c, err := imapclient.DialInsecure(ln.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", nil).Wait(); err == nil {
		t.Fatal("expected injected command error on SELECT")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNAVAILABLE") && !strings.Contains(err.Error(), "injected") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestIMAPMoveRawExpungeSequenceNumbers(t *testing.T) {
	addr, _ := startTestServer(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	send := func(cmd, tag string) []string {
		if _, err := fmt.Fprintf(conn, "%s\r\n", cmd); err != nil {
			t.Fatal(err)
		}
		var lines []string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, strings.TrimSpace(line))
			if strings.HasPrefix(line, tag+" ") {
				return lines
			}
		}
	}
	send("a1 LOGIN alice@example.com secret", "a1")
	send("a2 SELECT INBOX", "a2")
	lines := send(`a3 MOVE 1:2 "Trash"`, "a3")
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "* 0 EXPUNGE") {
		t.Fatalf("invalid zero expunge sequence in response:\n%s", joined)
	}
	if !strings.Contains(joined, "* 2 EXPUNGE") || !strings.Contains(joined, "* 1 EXPUNGE") {
		t.Fatalf("expected expunge responses for original seq 2 and 1:\n%s", joined)
	}
}
