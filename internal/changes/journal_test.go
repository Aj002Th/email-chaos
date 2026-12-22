package changes

import (
	"sync"
	"testing"
)

func TestJournalAssignsMonotonicSeq(t *testing.T) {
	j := NewJournal(10)
	if j.CurrentSeq() != 0 {
		t.Fatalf("initial seq = %d", j.CurrentSeq())
	}
	e1 := j.Append(Entry{Kind: MailAdded, MessageID: 1, UID: 1})
	e2 := j.Append(Entry{Kind: MailUpdated, MessageID: 1, UID: 1})
	e3 := j.Append(Entry{Kind: MailRemoved, MessageID: 2, UID: 2})
	if e1.Seq != 1 || e2.Seq != 2 || e3.Seq != 3 || j.CurrentSeq() != 3 {
		t.Fatalf("seqs = %d %d %d current %d", e1.Seq, e2.Seq, e3.Seq, j.CurrentSeq())
	}
	got, ok := j.Since(1)
	if !ok || len(got) != 2 || got[0].Seq != 2 || got[1].Seq != 3 {
		t.Fatalf("Since(1) = %+v ok=%v", got, ok)
	}
	if got, ok := j.Since(3); !ok || len(got) != 0 {
		t.Fatalf("Since(3) = %+v ok=%v", got, ok)
	}
}

func TestJournalTrimsWindow(t *testing.T) {
	j := NewJournal(3)
	for i := 0; i < 5; i++ {
		j.Append(Entry{Kind: MailAdded, MessageID: uint64(i + 1)})
	}
	if got, ok := j.Since(0); ok || len(got) != 0 {
		t.Fatalf("Since(0) = %+v ok=%v, want expired", got, ok)
	}
	if got, ok := j.Since(1); ok || len(got) != 0 {
		t.Fatalf("Since(1) = %+v ok=%v, want expired (oldest retained is 3)", got, ok)
	}
	got, ok := j.Since(2)
	if !ok || len(got) != 3 || got[0].Seq != 3 || got[2].Seq != 5 {
		t.Fatalf("Since(2) = %+v ok=%v", got, ok)
	}
}

func TestJournalSetLimit(t *testing.T) {
	j := NewJournal(10)
	for i := 0; i < 5; i++ {
		j.Append(Entry{Kind: MailAdded})
	}
	j.SetLimit(2)
	if got, ok := j.Since(2); ok {
		t.Fatalf("Since(2) = %+v ok=%v, want expired after shrink", got, ok)
	}
	got, ok := j.Since(3)
	if !ok || len(got) != 2 || got[0].Seq != 4 || got[1].Seq != 5 {
		t.Fatalf("Since(3) = %+v ok=%v", got, ok)
	}
}

func TestJournalSubscribeDropSlowConsumer(t *testing.T) {
	j := NewJournal(10)
	ch, cancel := j.Subscribe(1)
	for i := 0; i < 5; i++ {
		j.Append(Entry{Kind: MailAdded, MessageID: uint64(i)})
	}
	select {
	case e := <-ch:
		if e.Seq != 1 {
			t.Fatalf("first event seq = %d", e.Seq)
		}
	default:
		t.Fatal("expected first event buffered")
	}
	select {
	case e := <-ch:
		t.Fatalf("unexpected second event (buffer should have dropped): %+v", e)
	default:
	}
	cancel()
	cancel()
	if _, open := <-ch; open {
		t.Fatal("channel still open after cancel")
	}
}

func TestJournalConcurrentAppendSubscribe(t *testing.T) {
	j := NewJournal(100)
	ch, cancel := j.Subscribe(4)
	defer cancel()
	done := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-ch:
			case <-done:
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				j.Append(Entry{Kind: MailAdded})
				_, _ = j.Since(0)
				_ = j.CurrentSeq()
			}
		}()
	}
	wg.Wait()
	close(done)
	<-readerDone
	if j.CurrentSeq() != 400 {
		t.Fatalf("seq = %d", j.CurrentSeq())
	}
}
