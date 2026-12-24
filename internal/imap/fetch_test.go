package imap_test

import (
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"

	"mail-chaos/internal/config"
	"mail-chaos/internal/identity"
	imapserver "mail-chaos/internal/imap"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
)

func TestIMAPFetchPeekPartialSearch(t *testing.T) {
	addr, _ := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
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
	// PEEK does not mark seen.
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(msgs) != 1 || len(msgs[0].BodySection) != 1 || len(msgs[0].BodySection[0].Bytes) == 0 {
		t.Fatalf("peek fetch=%+v err=%v", msgs, err)
	}
	full := msgs[0].BodySection[0].Bytes
	// Partial read matches full slice.
	part, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true, Partial: &imap.SectionPartial{Offset: 10, Size: 40}}}}).Collect()
	if err != nil || len(part) != 1 || len(part[0].BodySection) != 1 {
		t.Fatalf("partial=%+v err=%v", part, err)
	}
	if string(part[0].BodySection[0].Bytes) != string(full[10:50]) {
		t.Fatalf("partial mismatch len=%d", len(part[0].BodySection[0].Bytes))
	}
	// Non-peek body fetch marks seen.
	if _, err := c.Fetch(imap.SeqSetNum(2), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Specifier: imap.PartSpecifierText}}}).Collect(); err != nil {
		t.Fatal(err)
	}
	// Search flags, headers, UID and NOT/OR.
	seen, err := c.Search(&imap.SearchCriteria{Flag: []imap.Flag{imap.FlagSeen}}, &imap.SearchOptions{}).Wait()
	if err != nil || seen.All == nil || seen.All.String() == "" {
		t.Fatalf("seen search=%+v err=%v", seen, err)
	}
	unseen, err := c.Search(&imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, &imap.SearchOptions{}).Wait()
	if err != nil || unseen.All == nil || unseen.All.String() == "" {
		t.Fatalf("unseen search=%+v err=%v", unseen, err)
	}
	hdr, err := c.Search(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "mail-chaos"}}}, &imap.SearchOptions{}).Wait()
	if err != nil || hdr.All == nil || hdr.All.String() == "" {
		t.Fatalf("header search=%+v err=%v", hdr, err)
	}
	pair := [2]imap.SearchCriteria{
		{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "definitely-not-present"}}},
		{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "mail-chaos"}}},
	}
	orRes, err := c.Search(&imap.SearchCriteria{Or: [][2]imap.SearchCriteria{pair}}, &imap.SearchOptions{}).Wait()
	if err != nil || orRes.All == nil || orRes.All.String() == "" {
		t.Fatalf("or search=%+v err=%v", orRes, err)
	}
	uidSearch, err := c.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{imap.UIDSetNum(1, 2)}}, &imap.SearchOptions{}).Wait()
	if err != nil || uidSearch.All == nil || uidSearch.All.String() == "" {
		t.Fatalf("uid search=%+v err=%v", uidSearch, err)
	}
}

func TestIMAPSASLPlain(t *testing.T) {
	addr, _ := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Authenticate(sasl.NewPlainClient("", "alice@example.com", "secret")); err != nil {
		t.Fatalf("SASL PLAIN: %v", err)
	}
	if _, err := c.List("", "*", nil).Collect(); err != nil {
		t.Fatal(err)
	}
}

func TestIMAPStartTLS(t *testing.T) {
	yaml := `
auth:
  password: "secret"
protocols:
  imap:
    listen_addr: "127.0.0.1:0"
    starttls: true
    tls: { mode: auto }
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 1, max_count: 1, weight: 1 }
  new_mail:
    rate: 0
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
	c, err := imapclient.DialStartTLS(ln.Addr().String(), &imapclient.Options{TLSConfig: &tls.Config{InsecureSkipVerify: true}})
	if err != nil {
		t.Fatalf("STARTTLS dial: %v", err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatalf("login after STARTTLS: %v", err)
	}
}

func TestIMAPBodyTransferRate(t *testing.T) {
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
    mail_size_min: 30000
    mail_size_max: 30000
    buckets:
      - { min_count: 1, max_count: 1, weight: 1 }
  new_mail:
    rate: 0
  body_transfer:
    bytes_per_sec: 40000
    chunk_min_bytes: 1000
    chunk_max_bytes: 2000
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
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	elapsed := time.Since(start)
	if err != nil || len(msgs) != 1 || len(msgs[0].BodySection[0].Bytes) != 30000 {
		t.Fatalf("fetch len=%d err=%v", len(msgs), err)
	}
	if elapsed < 400*time.Millisecond {
		t.Fatalf("body transfer not rate limited: %v", elapsed)
	}
}

func TestIMAPMoveMultipleMessages(t *testing.T) {
	addr, _ := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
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
	if _, err := c.Move(imap.SeqSetNum(1, 2), "Trash").Wait(); err != nil {
		t.Fatalf("move multiple: %v", err)
	}
	sel, err := c.Select("INBOX", nil).Wait()
	if err != nil || sel.NumMessages != 3 {
		t.Fatalf("inbox after move: %+v err=%v", sel, err)
	}
	trash, err := c.Select("Trash", nil).Wait()
	if err != nil || trash.NumMessages != 2 {
		t.Fatalf("trash after move: %+v err=%v", trash, err)
	}
}
