// Package changes keeps a bounded per-user change journal and subscriptions.
package changes

import "sync"

// Kind classifies a change log entry.
type Kind string

const (
	MailAdded     Kind = "mail_added"
	MailUpdated   Kind = "mail_updated"
	MailRemoved   Kind = "mail_removed"
	MailMoved     Kind = "mail_moved"
	FolderChanged Kind = "folder_changed"
)

// Entry is one ordered mailbox change.
type Entry struct {
	Seq          uint64 `json:"seq"`
	Kind         Kind   `json:"kind"`
	FolderID     string `json:"folderID,omitempty"`
	MessageID    uint64 `json:"messageID,omitempty"`
	UID          uint32 `json:"uid,omitempty"`
	OldFolderID  string `json:"oldFolderID,omitempty"`
	OldMessageID uint64 `json:"oldMessageID,omitempty"`
	OldUID       uint32 `json:"oldUID,omitempty"`
	Version      uint64 `json:"version,omitempty"`
	Flags        uint32 `json:"flags,omitempty"`
	FolderOp     string `json:"folderOp,omitempty"`
}

// Journal is a bounded append-only change log with live subscribers.
type Journal struct {
	mu      sync.Mutex
	limit   int
	seq     uint64
	entries []Entry
	subs    map[int]chan Entry
	nextSub int
}

// NewJournal creates a journal retaining at most limit entries.
func NewJournal(limit int) *Journal {
	if limit < 1 {
		limit = 1
	}
	return &Journal{limit: limit, subs: make(map[int]chan Entry)}
}

// Append assigns the next sequence number, stores the entry and notifies subscribers.
func (j *Journal) Append(entry Entry) Entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.seq++
	entry.Seq = j.seq
	j.entries = append(j.entries, entry)
	if len(j.entries) > j.limit {
		j.entries = append([]Entry(nil), j.entries[len(j.entries)-j.limit:]...)
	}
	for _, ch := range j.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	return entry
}

// Since returns entries with Seq > seq. ok is false when seq predates the retained window.
func (j *Journal) Since(seq uint64) (entries []Entry, ok bool) {
	entries, _, ok = j.SinceSeq(seq)
	return entries, ok
}

// SinceSeq atomically returns entries with Seq > seq together with the journal
// sequence snapshot they were read from. ok is false when seq predates the retained window.
func (j *Journal) SinceSeq(seq uint64) (entries []Entry, snapshotSeq uint64, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq > j.seq {
		return nil, j.seq, false
	}
	if len(j.entries) > 0 && seq+1 < j.entries[0].Seq {
		return nil, j.seq, false
	}
	for _, e := range j.entries {
		if e.Seq > seq {
			entries = append(entries, e)
		}
	}
	return entries, j.seq, true
}

// CurrentSeq returns the last assigned sequence number (0 before any append).
func (j *Journal) CurrentSeq() uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.seq
}

// Subscribe registers a bounded notification channel and returns its cancel func.
func (j *Journal) Subscribe(buffer int) (<-chan Entry, func()) {
	if buffer < 1 {
		buffer = 1
	}
	j.mu.Lock()
	j.nextSub++
	id := j.nextSub
	ch := make(chan Entry, buffer)
	j.subs[id] = ch
	j.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			j.mu.Lock()
			delete(j.subs, id)
			close(ch)
			j.mu.Unlock()
		})
	}
	return ch, cancel
}

// SetLimit changes the retained window and immediately trims older entries.
func (j *Journal) SetLimit(limit int) {
	if limit < 1 {
		limit = 1
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.limit = limit
	if len(j.entries) > limit {
		j.entries = append([]Entry(nil), j.entries[len(j.entries)-limit:]...)
	}
}
