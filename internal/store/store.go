// Package store keeps one in-memory mailbox per username.
// Message bodies are not stored; only UID, size, date, and \Seen are.
package store

import (
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"imap-chaos/internal/chaos"
	"imap-chaos/internal/config"
)

// Users maps usernames to mailboxes. Usernames are case-sensitive.
type Users struct {
	mu      sync.Mutex
	boxes   map[string]*Mailbox
	initial config.InitialMail
	fresh   config.NewMail
}

// New returns an empty user map. Mailboxes appear on the first Login.
func New(initial config.InitialMail, fresh config.NewMail) *Users {
	return &Users{
		boxes:   map[string]*Mailbox{},
		initial: initial,
		fresh:   fresh,
	}
}

// Login returns the mailbox for username, creating it on first use.
// Creation starts new-mail generation exactly once.
func (u *Users) Login(username string) *Mailbox {
	u.mu.Lock()
	defer u.mu.Unlock()
	if box, ok := u.boxes[username]; ok {
		return box
	}
	box := newMailbox(u.initial, u.fresh)
	u.boxes[username] = box
	box.Start()
	return box
}

// Record is one message without its body.
type Record struct {
	UID      uint32
	Size     int
	Internal time.Time
	Seen     bool
}

// Mailbox is one user's INBOX.
type Mailbox struct {
	mu          sync.Mutex
	records     []Record
	uidValidity uint32
	uidNext     uint32
	fresh       config.NewMail

	stop    chan struct{}
	done    chan struct{}
	started bool
}

func newMailbox(initial config.InitialMail, fresh config.NewMail) *Mailbox {
	count := drawCount(initial.Buckets)
	records := make([]Record, count)
	for i := range records {
		records[i] = Record{
			UID:      uint32(i + 1),
			Size:     chaos.Int(initial.MailSizeMin, initial.MailSizeMax),
			Internal: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}
	}
	return &Mailbox{
		records:     records,
		uidValidity: uint32(time.Now().Unix()) | 1,
		uidNext:     uint32(count) + 1,
		fresh:       fresh,
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}
}

func drawCount(buckets []config.Bucket) int {
	total := 0
	for _, b := range buckets {
		total += b.Weight
	}
	roll := chaos.Int(1, total)
	for _, b := range buckets {
		roll -= b.Weight
		if roll <= 0 {
			return chaos.Int(b.MinCount, b.MaxCount)
		}
	}
	last := buckets[len(buckets)-1]
	return chaos.Int(last.MinCount, last.MaxCount)
}

// Snapshot copies the records so the caller can read them without the lock.
func (m *Mailbox) Snapshot() (records []Record, uidValidity uint32, uidNext uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Record, len(m.records))
	copy(out, m.records)
	return out, m.uidValidity, m.uidNext
}

// SetSeen changes \Seen for one UID. It returns false when the UID is absent.
func (m *Mailbox) SetSeen(uid uint32, seen bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.records {
		if m.records[i].UID == uid {
			m.records[i].Seen = seen
			return true
		}
	}
	return false
}

// Unseen counts messages that do not have \Seen.
func (m *Mailbox) Unseen() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.records {
		if !r.Seen {
			n++
		}
	}
	return n
}

// Start begins new-mail generation. Login calls it once. A second call, or a
// rate of zero, does nothing.
func (m *Mailbox) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.fresh.Rate <= 0 {
		return
	}
	m.started = true
	go m.generate()
}

// Stop ends new-mail generation and waits for it to finish.
func (m *Mailbox) Stop() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	m.started = false
	close(m.stop)
	done := m.done
	m.mu.Unlock()
	<-done
}

func (m *Mailbox) generate() {
	defer close(m.done)
	for {
		wait := time.Duration((-math.Log(1-rand.Float64()) / m.fresh.Rate) * float64(time.Second))
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-m.stop:
			timer.Stop()
			return
		case <-timer.C:
			m.appendBatch()
		}
	}
}

func (m *Mailbox) appendBatch() {
	n := 1
	if chaos.Hit(m.fresh.BurstProbability) {
		n = chaos.Int(2, 10)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := 0; i < n; i++ {
		m.records = append(m.records, Record{
			UID:      m.uidNext,
			Size:     chaos.Int(m.fresh.MailSizeMin, m.fresh.MailSizeMax),
			Internal: time.Now().UTC(),
		})
		m.uidNext++
	}
}
