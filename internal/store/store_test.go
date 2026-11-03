package store

import (
	"sync"
	"testing"
	"time"

	"imap-chaos/internal/config"
)

func fixedInitial() config.InitialMail {
	return config.InitialMail{
		MailSizeMin: 100, MailSizeMax: 100,
		Buckets: []config.Bucket{{MinCount: 3, MaxCount: 3, Weight: 1}},
	}
}

func TestLoginIsStablePerUser(t *testing.T) {
	users := New(fixedInitial(), config.NewMail{})
	first := users.Login("Alice")
	second := users.Login("Alice")
	other := users.Login("alice")
	a, validity, next := first.Snapshot()
	b, _, _ := second.Snapshot()
	c, _, _ := other.Snapshot()
	if len(a) != 3 || len(b) != 3 || len(c) != 3 {
		t.Fatalf("counts %d %d %d", len(a), len(b), len(c))
	}
	if &a[0] == &b[0] {
		t.Fatal("snapshot shares storage")
	}
	if first != second || first == other {
		t.Fatal("identity")
	}
	if validity == 0 || next != 4 || a[0].UID != 1 || a[2].UID != 3 {
		t.Fatalf("uids %+v validity %d next %d", a, validity, next)
	}
}

func TestSetSeenAndUnseen(t *testing.T) {
	box := New(fixedInitial(), config.NewMail{}).Login("a")
	if !box.SetSeen(2, true) || box.Unseen() != 2 {
		t.Fatalf("unseen %d", box.Unseen())
	}
	if box.SetSeen(9, true) {
		t.Fatal("missing uid")
	}
}

func TestConcurrentLoginCreatesOnce(t *testing.T) {
	users := New(fixedInitial(), config.NewMail{})
	var wg sync.WaitGroup
	got := make([]*Mailbox, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = users.Login("same")
		}(i)
	}
	wg.Wait()
	for _, box := range got[1:] {
		if box != got[0] {
			t.Fatal("concurrent login created a second mailbox")
		}
	}
}

func TestNewMailAppends(t *testing.T) {
	users := New(fixedInitial(), config.NewMail{Rate: 100, MailSizeMin: 50, MailSizeMax: 50})
	box := users.Login("a")
	box.Start()
	defer box.Stop()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		records, _, _ := box.Snapshot()
		if len(records) > 3 {
			if records[len(records)-1].UID != uint32(len(records)) {
				t.Fatalf("uids = %+v", records)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no new mail")
}
