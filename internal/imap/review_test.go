package imap_test

import (
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/messagegen"
)

func TestIMAPHeaderFieldsFiltering(t *testing.T) {
	addr, ms := startTestServer(t)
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
	// Root HEADER.FIELDS.
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{
		Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Subject"}, Peek: true,
	}}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("header fields fetch=%v err=%v", msgs, err)
	}
	got := string(msgs[0].BodySection[0].Bytes)
	if !strings.Contains(got, "Subject: mail-chaos") || strings.Contains(got, "Date:") || strings.Contains(got, "From:") {
		t.Fatalf("HEADER.FIELDS (Subject) returned %q", got)
	}
	// HEADER.FIELDS.NOT.
	msgs, err = c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{
		Specifier: imap.PartSpecifierHeader, HeaderFieldsNot: []string{"Date"}, Peek: true,
	}}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("header fields not fetch=%v err=%v", msgs, err)
	}
	got = string(msgs[0].BodySection[0].Bytes)
	if strings.Contains(got, "Date:") || !strings.Contains(got, "Subject:") || !strings.Contains(got, "From:") {
		t.Fatalf("HEADER.FIELDS.NOT (Date) returned %q", got)
	}
	// Part-level filters.
	u := ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	raw, err := messagegen.ParseRaw([]byte("From: a@b.com\r\nTo: c@d.com\r\nSubject: multi\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\nX-Part: one\r\n\r\nbody\r\n--b--\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(inbox.ID, 0, time.Now(), raw); err != nil {
		t.Fatal(err)
	}
	partSec := &imap.FetchItemBodySection{Part: []int{1}, Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"X-Part"}, Peek: true}
	msgs, err = c.Fetch(imap.SeqSetNum(6), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{partSec}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("part header fields fetch=%v err=%v", msgs, err)
	}
	got = string(msgs[0].BodySection[0].Bytes)
	if !strings.Contains(got, "X-Part: one") || strings.Contains(got, "Content-Type") {
		t.Fatalf("part HEADER.FIELDS returned %q", got)
	}
	partSecNot := &imap.FetchItemBodySection{Part: []int{1}, Specifier: imap.PartSpecifierHeader, HeaderFieldsNot: []string{"X-Part"}, Peek: true}
	msgs, err = c.Fetch(imap.SeqSetNum(6), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{partSecNot}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("part header fields not fetch=%v err=%v", msgs, err)
	}
	got = string(msgs[0].BodySection[0].Bytes)
	if strings.Contains(got, "X-Part") || !strings.Contains(got, "Content-Type") {
		t.Fatalf("part HEADER.FIELDS.NOT returned %q", got)
	}
}

func TestIMAPCapabilityDoesNotAdvertiseID(t *testing.T) {
	addr, _ := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	caps, err := c.Capability().Wait()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := caps[imap.CapID]; ok {
		t.Fatal("CAPABILITY advertises unsupported ID")
	}
	if _, ok := caps[imap.CapIdle]; !ok {
		t.Fatal("CAPABILITY missing IDLE")
	}
}

func TestIMAPExamineReadOnly(t *testing.T) {
	addr, ms := startTestServer(t)
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(imap.SeqSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err == nil {
		t.Fatal("STORE succeeded under EXAMINE")
	}
	if err := c.Expunge().Close(); err == nil {
		t.Fatal("EXPUNGE succeeded under EXAMINE")
	}
	if _, err := c.Move(imap.SeqSetNum(1), "Trash").Wait(); err == nil {
		t.Fatal("MOVE succeeded under EXAMINE")
	}
	u := ms.GetOrCreate("alice@example.com")
	inbox, _ := u.StandardFolder(mailbox.FolderInbox)
	counts, _ := u.Counts(inbox.ID)
	if counts.Messages != 5 || counts.Deleted != 0 {
		t.Fatalf("EXAMINE mutated mailbox: %+v", counts)
	}
}

func TestIMAPCopyMoveUIDValidityAndSameMailboxMove(t *testing.T) {
	addr, ms := startTestServer(t)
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
	u := ms.GetOrCreate("alice@example.com")
	sent, _ := u.StandardFolder(mailbox.FolderSent)
	trash, _ := u.StandardFolder(mailbox.FolderTrash)
	copyData, err := c.Copy(imap.SeqSetNum(1), "Sent").Wait()
	if err != nil {
		t.Fatal(err)
	}
	if copyData.UIDValidity != sent.UIDValidity {
		t.Fatalf("COPYUID uidvalidity=%d want destination %d", copyData.UIDValidity, sent.UIDValidity)
	}
	moveData, err := c.Move(imap.SeqSetNum(2), "Trash").Wait()
	if err != nil {
		t.Fatal(err)
	}
	if moveData.UIDValidity != trash.UIDValidity {
		t.Fatalf("MOVE COPYUID uidvalidity=%d want destination %d", moveData.UIDValidity, trash.UIDValidity)
	}
	if _, err := c.Move(imap.SeqSetNum(1), "INBOX").Wait(); err == nil {
		t.Fatal("same-mailbox MOVE succeeded")
	}
	sel, err := c.Select("INBOX", nil).Wait()
	if err != nil || sel.NumMessages != 4 {
		t.Fatalf("inbox after same-mailbox move=%+v err=%v", sel, err)
	}
}
