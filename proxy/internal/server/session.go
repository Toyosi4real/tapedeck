package server

import (
	"crypto/rand"
	"fmt"
	"slices"
	"sync"

	"github.com/Toyosi4real/tapedeck/proxy/internal/fault"
	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

type Mode string

const (
	// Auto replays what is on the tape and records what is not.
	Auto Mode = "auto"
	// ReplayOnly never contacts a provider. This is the mode for CI.
	ReplayOnly Mode = "replay"
	// Record calls the provider every time, then replaces the tape.
	Record Mode = "record"
	// Pass forwards calls without reading or writing tapes.
	Pass Mode = "pass"
)

func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case Auto, ReplayOnly, Record, Pass:
		return m, nil
	}
	return "", fmt.Errorf("unknown mode %q: use auto, replay, record or pass", s)
}

// session is one use of a tape, usually one test. It remembers its place on the tape, so a
// request that was recorded three times gets its three answers in order.
type session struct {
	id   string
	tape string
	mode Mode
	// faults is nil unless the session rehearses failures.
	faults *rehearsal

	mu    sync.Mutex
	calls []*tape.Call   // what is on the tape, or in record mode what is new
	keys  []string       // the key of each call, worked out once and not on every request
	place map[string]int // how often each key has been asked for
	used  map[*tape.Call]bool
}

func newSession(name string, mode Mode, lib *tape.Library, plan *fault.Plan) (*session, error) {
	s := &session{id: rand.Text(), tape: name, mode: mode, place: map[string]int{}, used: map[*tape.Call]bool{}}
	if mode == Record || mode == Pass {
		// The old tape is not read, so recording again is also the way to repair a damaged one.
		if err := lib.Check(name); err != nil {
			return nil, err
		}
	} else {
		t, err := lib.Load(name)
		if err != nil {
			return nil, err
		}
		s.calls = t.Calls
	}
	s.faults = newRehearsal(plan, s.id, name)
	return s, nil
}

// find returns the next recording for a request. After the last one it keeps returning the last.
// With take false it only looks, and the same recording is returned again next time.
func (s *session) find(key string, m tape.Matcher, take bool) *tape.Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Worked out again and not read from the tape, so a new --ignore applies to old tapes. Once
	// is enough: a key means reading the whole prompt, and long tapes have many long prompts.
	for len(s.keys) < len(s.calls) {
		s.keys = append(s.keys, m.Key(s.calls[len(s.keys)].Request))
	}
	var last *tape.Call
	n := 0
	for i, c := range s.calls {
		if s.keys[i] != key {
			continue
		}
		last = c
		if n == s.place[key] {
			break
		}
		n++
	}
	if last != nil && take {
		s.place[key]++
		s.used[last] = true
	}
	return last
}

func (s *session) closest(r tape.Request, m tape.Matcher) []tape.Difference {
	s.mu.Lock()
	defer s.mu.Unlock()
	return m.Closest(r, s.calls)
}

// recorded lists what else is on the tape when nothing there has the method and path asked
// for. It is nil for an empty tape, and empty when the tape does have that method and path.
func (s *session) recorded(asked string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return nil
	}
	others := []string{}
	for _, c := range s.calls {
		have := c.Request.Method + " " + c.Request.Path
		if have == asked {
			return []string{}
		}
		if !slices.Contains(others, have) {
			others = append(others, have)
		}
	}
	return others
}

func (s *session) keep(c *tape.Call, lib *tape.Library) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	s.place[c.Key]++
	s.used[c] = true
	if s.mode == Record {
		return nil // saved when the session ends well
	}
	return lib.Append(s.tape, c)
}

type summary struct {
	Calls  int `json:"calls"`
	Unused int `json:"unused"`
	// Faults is how the app coped, when the session had faults.
	Faults *Resilience `json:"faults,omitempty"`
}

// finish saves a new recording, unless the test it belongs to failed.
func (s *session) finish(ok bool, lib *tape.Library) (summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mode == Record && ok && len(s.calls) > 0 {
		if err := lib.Record(s.tape, s.calls); err != nil {
			return summary{}, err
		}
	}
	return summary{Calls: len(s.calls), Unused: len(s.calls) - len(s.used)}, nil
}
