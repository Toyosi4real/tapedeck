package server

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

type Source string

const (
	Live   Source = "live"
	Replay Source = "replay"
)

type Status string

const (
	Running Status = "running"
	Done    Status = "done"
	Failed  Status = "failed"
	Blocked Status = "blocked"
)

// Entry is what the dashboard shows for one call since the proxy started.
type Entry struct {
	ID         int64       `json:"id"`
	At         time.Time   `json:"at"`
	Tape       string      `json:"tape"`
	Provider   string      `json:"provider"`
	Path       string      `json:"path"`
	Model      string      `json:"model"`
	Source     Source      `json:"source"`
	Status     Status      `json:"status"`
	HTTP       int         `json:"http"`
	FirstMs    int64       `json:"firstMs"`
	DurationMs int64       `json:"durationMs"`
	Usage      *tape.Usage `json:"usage"`
	CostUSD    *float64    `json:"costUsd"`
	Error      string      `json:"error,omitempty"`
	Fault      *FaultNote  `json:"fault,omitempty"`
}

type detail struct {
	Entry
	Request  tape.Request  `json:"request"`
	Response tape.Response `json:"response"`
}

// note changes the fault note. It is replaced, not edited, because copies of the entry are
// read outside the feed's lock.
func (d *detail) note(edit func(*FaultNote)) {
	if d.Fault == nil {
		return
	}
	n := *d.Fault
	edit(&n)
	d.Fault = &n
}

const keepEntries = 500

// feed keeps recent calls and tells every open dashboard about changes.
type feed struct {
	mu      sync.Mutex
	next    int64
	entries []*detail
	readers map[chan []byte]bool
	closed  bool
}

func newFeed() *feed { return &feed{readers: map[chan []byte]bool{}} }

func (f *feed) add(d *detail) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	d.ID = f.next
	f.entries = append(f.entries, d)
	if len(f.entries) > keepEntries {
		f.entries = append([]*detail(nil), f.entries[len(f.entries)-keepEntries:]...)
	}
	f.send(d.Entry)
}

func (f *feed) change(d *detail, edit func(*detail)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit(d)
	f.send(d.Entry)
}

func (f *feed) send(e Entry) {
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	for ch := range f.readers {
		select {
		case ch <- data:
		default: // too slow: drop it, and its browser reconnects and starts from fresh state
			delete(f.readers, ch)
			close(ch)
		}
	}
}

// subscribe returns everything so far and a channel of what follows, with nothing in between lost.
func (f *feed) subscribe() ([]Entry, chan []byte, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan []byte, 256)
	if f.closed {
		close(ch)
	} else {
		f.readers[ch] = true
	}
	past := make([]Entry, len(f.entries))
	for i, d := range f.entries {
		past[i] = d.Entry
	}
	return past, ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.readers[ch] {
			delete(f.readers, ch)
			close(ch)
		}
	}
}

// close ends every open stream of events, and any that is opened later.
func (f *feed) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for ch := range f.readers {
		delete(f.readers, ch)
		close(ch)
	}
}

func (f *feed) get(id int64) (detail, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.entries {
		if d.ID == id {
			return *d, true
		}
	}
	return detail{}, false
}
