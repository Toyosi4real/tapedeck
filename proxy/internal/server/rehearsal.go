package server

import (
	"fmt"
	"sync"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/fault"
)

// FaultNote is what the dashboard shows on a call that had a fault, or that was the retry of one.
type FaultNote struct {
	// Call counts the calls of the run from 1. Every attempt at the same call has the same number.
	Call    int `json:"call"`
	Attempt int `json:"attempt"`
	// Kind is empty on the attempt that was let through.
	Kind fault.Kind `json:"kind,omitempty"`
	Note string     `json:"note,omitempty"`
	// WaitedMs is how long the app waited after the attempt before this one.
	WaitedMs *int64 `json:"waitedMs,omitempty"`
	// LeftMs is how long the app stayed before it hung up on a slow or silent response.
	LeftMs *int64 `json:"leftMs,omitempty"`
	// Next is what the app did after a fault: "retried", "waited" until the answer came, or "gave_up".
	Next string `json:"next,omitempty"`
	// NextAfterMs is how long the app waited before it retried.
	NextAfterMs *int64 `json:"nextAfterMs,omitempty"`
}

const (
	nextRetried = "retried"
	nextWaited  = "waited"
	nextGaveUp  = "gave_up"
)

// Resilience is how an app coped with the faults of one run.
type Resilience struct {
	Run      string `json:"run"`
	Tape     string `json:"tape"`
	Scenario string `json:"scenario,omitempty"`
	Seed     int64  `json:"seed"`
	Finished bool   `json:"finished"`
	// Calls counts every call of the run that was answered from tape, retries not counted.
	Calls int `json:"calls"`
	// Injected counts the attempts that got a fault.
	Injected int `json:"injected"`
	// Recovered counts calls that failed and then got an answer on a later attempt.
	Recovered int `json:"recovered"`
	// Waited counts calls where the app sat through a slow start or a silence.
	Waited int `json:"waited"`
	// GaveUp counts calls that never got an answer.
	GaveUp   int           `json:"gaveUp"`
	Pending  int           `json:"pending"`
	Retries  int           `json:"retries"`
	WaitedMs int64         `json:"waitedMs"`
	Faulted  []FaultedCall `json:"faulted"`
}

type FaultedCall struct {
	Call     int        `json:"call"`
	Fault    fault.Kind `json:"fault"`
	Outcome  string     `json:"outcome"`
	WaitedMs int64      `json:"waitedMs"`
	Attempts []Attempt  `json:"attempts"`
}

type Attempt struct {
	// ID is the call in the dashboard's list.
	ID    int64      `json:"id"`
	Fault fault.Kind `json:"fault,omitempty"`
	Note  string     `json:"note,omitempty"`
	HTTP  int        `json:"http"`
	// AtMs is when the attempt started, counted from the start of the first one.
	AtMs       int64  `json:"atMs"`
	DurationMs int64  `json:"durationMs"`
	WaitedMs   *int64 `json:"waitedMs,omitempty"`
	LeftMs     *int64 `json:"leftMs,omitempty"`
}

// rehearsal follows the faults of one session: which calls got one, and what the app did next.
type rehearsal struct {
	plan *fault.Plan
	run  string
	tape string

	mu       sync.Mutex
	made     int                 // calls so far, retries not counted
	open     map[string]*faulted // by request key: calls the app has no answer to yet
	calls    []*faulted
	finished bool
}

type faulted struct {
	n        int
	key      string
	fault    *fault.Injection
	started  time.Time
	lastEnd  time.Time
	last     *detail
	outcome  string
	attempts []Attempt
}

// step is one attempt at a call that has a fault.
type step struct {
	call    *faulted
	attempt int
	// fault is nil when this attempt is let through.
	fault  *fault.Injection
	waited *int64
	// before is the attempt this one retries, if any.
	before *detail
}

func newRehearsal(plan *fault.Plan, run, tape string) *rehearsal {
	if plan == nil {
		return nil
	}
	return &rehearsal{plan: plan, run: run, tape: tape, open: map[string]*faulted{}}
}

// begin is told about every call that can be answered from tape. It returns nil for a call
// that has no fault. A request whose earlier attempt failed counts as a retry of that call.
func (r *rehearsal) begin(key string, now time.Time) *step {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.open[key]
	if c == nil {
		r.made++
		inj := r.plan.For(r.made)
		if inj == nil {
			return nil
		}
		c = &faulted{n: r.made, key: key, fault: inj, started: now}
		r.calls = append(r.calls, c)
		r.open[key] = c
	}
	st := &step{call: c, attempt: len(c.attempts) + 1, before: c.last}
	if c.fault.Hits(st.attempt) {
		st.fault = c.fault
	} else {
		delete(r.open, key)
		c.outcome = "recovered"
	}
	a := Attempt{AtMs: now.Sub(c.started).Milliseconds()}
	if st.attempt > 1 {
		waited := max(now.Sub(c.lastEnd).Milliseconds(), 0)
		st.waited, a.WaitedMs = &waited, &waited
	}
	if st.fault != nil {
		a.Fault = st.fault.Kind
	}
	c.attempts = append(c.attempts, a)
	return st
}

// listed is called once the attempt is in the dashboard's list.
func (r *rehearsal) listed(st *step, d *detail, note string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := &st.call.attempts[st.attempt-1]
	a.ID, a.Note = d.ID, note
	st.call.last = d
}

// end records how an attempt went. delivered means the app got the whole answer.
func (r *rehearsal) end(st *step, status int, delivered bool, left *int64, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := st.call
	a := &c.attempts[st.attempt-1]
	a.HTTP, a.LeftMs = status, left
	a.DurationMs = now.Sub(c.started).Milliseconds() - a.AtMs
	c.lastEnd = now
	if st.fault != nil && delivered {
		c.outcome = "waited"
		delete(r.open, c.key)
	}
}

// finish closes the run. It returns the last attempt of every call the app gave up on.
func (r *rehearsal) finish() []*detail {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = true
	var last []*detail
	for key, c := range r.open {
		c.outcome = "gave_up"
		if c.last != nil {
			last = append(last, c.last)
		}
		delete(r.open, key)
	}
	return last
}

func (r *rehearsal) report() *Resilience {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := &Resilience{Run: r.run, Tape: r.tape, Scenario: r.plan.Scenario, Seed: r.plan.Seed, Finished: r.finished, Calls: r.made, Faulted: []FaultedCall{}}
	for _, c := range r.calls {
		f := FaultedCall{Call: c.n, Fault: c.fault.Kind, Outcome: c.outcome, Attempts: append([]Attempt(nil), c.attempts...)}
		for _, a := range c.attempts {
			if a.Fault != "" {
				out.Injected++
			}
			if a.WaitedMs != nil {
				f.WaitedMs += *a.WaitedMs
			}
		}
		switch c.outcome {
		case "recovered":
			out.Recovered++
		case "waited":
			out.Waited++
		case "gave_up":
			out.GaveUp++
		default:
			f.Outcome = "pending"
			out.Pending++
		}
		out.Retries += len(c.attempts) - 1
		out.WaitedMs += f.WaitedMs
		out.Faulted = append(out.Faulted, f)
	}
	return out
}

func seconds(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

func pieces(n, of int) string {
	if of == 1 {
		return "half of the response"
	}
	return fmt.Sprintf("%d of %d pieces", n, of)
}
