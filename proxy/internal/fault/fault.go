// Package fault decides which replayed calls misbehave, and how. A plan is worked out from a
// scenario or from rules, and the same plan and seed always give the same faults.
package fault

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Kind is one way a provider lets an app down.
type Kind string

const (
	// RateLimit answers 429 with a Retry-After header.
	RateLimit Kind = "rate_limit"
	// Overloaded answers 529 as Anthropic does, or 503 as OpenAI does.
	Overloaded Kind = "overloaded"
	// ServerError answers 500.
	ServerError Kind = "server_error"
	// SlowStart holds back the first byte.
	SlowStart Kind = "slow_start"
	// Stall goes silent in the middle of the response, then carries on.
	Stall Kind = "stall"
	// Cut breaks the connection in the middle of the response.
	Cut Kind = "cut"
)

var kinds = []Kind{RateLimit, Overloaded, ServerError, SlowStart, Stall, Cut}

// Refuses reports whether the app gets an error response and nothing of the recording.
func (k Kind) Refuses() bool { return k == RateLimit || k == Overloaded || k == ServerError }

const (
	maxDelay      = time.Minute
	maxRetryAfter = 60
	// Always is the number of times for a fault that never lets the call through.
	Always = -1
)

// Injection is the fault one call gets.
type Injection struct {
	Kind Kind
	// Times is how many attempts fail before the call is let through, or Always.
	Times int
	// RetryAfter is the number of seconds a rate limit tells the app to wait.
	RetryAfter int
	// Delay is how long a slow start or a stall lasts.
	Delay time.Duration
	// After is how many pieces are sent before a stall or a cut, or -1 to let the seed choose.
	After int
	// Roll is a number that belongs to this call, for choices made later, such as where to cut.
	Roll uint64
}

// Hits reports whether an attempt, counted from 1, gets the fault.
func (i *Injection) Hits(attempt int) bool { return i.Times == Always || attempt <= i.Times }

// Place chooses how many of n pieces are sent before a stall or a cut. At least one piece is
// sent and at least one is held back whenever there are two or more.
func (i *Injection) Place(n int) int {
	if n < 2 {
		return 0
	}
	if i.After >= 0 {
		return min(i.After, n-1)
	}
	return 1 + int(i.Roll%uint64(n-1))
}

type rule struct {
	call  int // 0 means every call
	fault Injection
}

// Plan is the set of faults for one session.
type Plan struct {
	Scenario string `json:"scenario,omitempty"`
	Seed     int64  `json:"seed"`
	rules    []rule
	random   bool
	defaults spec
}

// Scenarios lists the names a plan can be asked for, in the order they are explained.
var Scenarios = []string{"rate-limit", "overloaded", "outage", "slow-start", "stalled-stream", "cut-stream", "bad-day"}

var scenarios = map[string][]rule{
	"rate-limit":     {on(1, RateLimit, 2)},
	"overloaded":     {on(1, Overloaded, 2)},
	"outage":         {on(0, ServerError, Always)},
	"slow-start":     {on(1, SlowStart, 1)},
	"stalled-stream": {on(1, Stall, 1)},
	"cut-stream":     {on(1, Cut, 1)},
	"bad-day":        nil, // chosen by the seed
}

func on(call int, kind Kind, times int) rule {
	return rule{call, Injection{Kind: kind, Times: times, After: -1}}
}

type spec struct {
	Scenario   string     `json:"scenario"`
	Seed       *int64     `json:"seed"`
	Rules      []specRule `json:"rules"`
	RetryAfter *int       `json:"retryAfter"`
	DelayMs    *int64     `json:"delayMs"`
}

type specRule struct {
	Call       json.RawMessage `json:"call"`
	Fault      Kind            `json:"fault"`
	Times      json.RawMessage `json:"times"`
	RetryAfter *int            `json:"retryAfter"`
	DelayMs    *int64          `json:"delayMs"`
	After      *int            `json:"after"`
}

// Parse reads what a test asked for: the name of a scenario, or an object with a scenario, rules
// or both. Nothing, null and "" mean no faults, and give a nil plan.
func Parse(raw json.RawMessage) (*Plan, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		return nil, nil
	}
	var s spec
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &s.Scenario); err != nil {
			return nil, errors.New("faults must be the name of a scenario or an object")
		}
	} else {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&s); err != nil {
			return nil, fmt.Errorf("faults could not be read: %s. Use scenario, seed, rules, retryAfter and delayMs, and in a rule call, fault, times, retryAfter, delayMs and after", strings.TrimPrefix(err.Error(), "json: "))
		}
	}
	return s.plan()
}

// Named builds the plan of a scenario, for apps that do not open a session.
func Named(scenario string, seed *int64) (*Plan, error) {
	if scenario == "" {
		return nil, nil
	}
	return spec{Scenario: scenario, Seed: seed}.plan()
}

func (s spec) plan() (*Plan, error) {
	if s.Scenario == "" && len(s.Rules) == 0 {
		return nil, errors.New("faults need a scenario or rules")
	}
	p := &Plan{Scenario: s.Scenario, random: s.Scenario == "bad-day", defaults: s}
	if s.Scenario != "" {
		named, ok := scenarios[s.Scenario]
		if !ok {
			return nil, fmt.Errorf("unknown fault scenario %q: use %s", s.Scenario, strings.Join(Scenarios, ", "))
		}
		p.rules = slices.Clone(named)
	}
	if err := checkRetryAfter(s.RetryAfter); err != nil {
		return nil, err
	}
	if err := checkDelay(s.DelayMs); err != nil {
		return nil, err
	}
	own := make([]rule, 0, len(s.Rules))
	for i, r := range s.Rules {
		made, err := r.rule()
		if err != nil {
			return nil, fmt.Errorf("fault rule %d: %w", i+1, err)
		}
		own = append(own, made)
	}
	p.rules = append(own, p.rules...) // a test's own rules come before those of the scenario
	switch {
	case s.Seed == nil:
		// Chosen here and reported back, so a run that fails can be repeated exactly.
		var b [8]byte
		_, _ = rand.Read(b[:])
		p.Seed = int64(binary.LittleEndian.Uint64(b[:])%999_999) + 1
	case *s.Seed < 0 || *s.Seed > 1<<53:
		return nil, errors.New("the fault seed must be a whole number from 0 to 2^53")
	default:
		p.Seed = *s.Seed
	}
	return p, nil
}

func (r specRule) rule() (rule, error) {
	out := rule{fault: Injection{Kind: r.Fault, Times: 1, After: -1}}
	if !slices.Contains(kinds, r.Fault) {
		return out, fmt.Errorf("unknown fault %q: use %s", r.Fault, join(kinds, ", "))
	}
	if call := strings.TrimSpace(string(r.Call)); call != "" && call != `"all"` {
		if json.Unmarshal(r.Call, &out.call) != nil || out.call < 1 {
			return out, fmt.Errorf("call must be the number of a call, counted from 1, or \"all\", not %s", call)
		}
	}
	if times := strings.TrimSpace(string(r.Times)); times == `"always"` {
		out.fault.Times = Always
	} else if times != "" && (json.Unmarshal(r.Times, &out.fault.Times) != nil || out.fault.Times < 1) {
		return out, fmt.Errorf("times must be 1 or more, or \"always\", not %s", times)
	}
	if err := checkRetryAfter(r.RetryAfter); err != nil {
		return out, err
	}
	if err := checkDelay(r.DelayMs); err != nil {
		return out, err
	}
	// A setting that the fault does not have would be dropped without a word, and the test would prove
	// something else than it says.
	for _, s := range []struct {
		name  string
		given bool
		kinds []Kind
	}{
		{"retryAfter", r.RetryAfter != nil, []Kind{RateLimit}},
		{"delayMs", r.DelayMs != nil, []Kind{SlowStart, Stall}},
		{"after", r.After != nil, []Kind{Stall, Cut}},
	} {
		if s.given && !slices.Contains(s.kinds, r.Fault) {
			return out, fmt.Errorf("%s does nothing for %s. It goes with %s", s.name, r.Fault, join(s.kinds, " or "))
		}
	}
	if r.RetryAfter != nil {
		out.fault.RetryAfter = *r.RetryAfter + 1 // kept one higher, so that 0 can mean "not set"
	}
	if r.DelayMs != nil {
		out.fault.Delay = time.Duration(*r.DelayMs)*time.Millisecond + 1
	}
	if r.After != nil {
		if *r.After < 0 {
			return out, errors.New("after cannot be negative")
		}
		out.fault.After = *r.After
	}
	return out, nil
}

func join(kinds []Kind, between string) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	return strings.Join(names, between)
}

func checkRetryAfter(v *int) error {
	if v != nil && (*v < 0 || *v > maxRetryAfter) {
		return fmt.Errorf("retryAfter must be from 0 to %d seconds", maxRetryAfter)
	}
	return nil
}

func checkDelay(v *int64) error {
	if v != nil && (*v < 0 || *v > maxDelay.Milliseconds()) {
		return fmt.Errorf("delayMs must be from 0 to %d", maxDelay.Milliseconds())
	}
	return nil
}

// For returns the fault of a call, counted from 1 in the order the session made them, or nil
// when the call is left alone.
func (p *Plan) For(call int) *Injection {
	roll := mix(uint64(p.Seed), uint64(call))
	var found *Injection
	for _, r := range p.rules {
		if r.call == 0 || r.call == call {
			copied := r.fault
			found = &copied
			break
		}
	}
	if found == nil && p.random {
		found = badDay(roll)
	}
	if found == nil {
		return nil
	}
	found.Roll = mix(roll, 0x5eed)
	// A rule's own value comes first, then the plan's, then what suits the fault.
	switch {
	case found.RetryAfter > 0:
		found.RetryAfter--
	case p.defaults.RetryAfter != nil:
		found.RetryAfter = *p.defaults.RetryAfter
	default:
		found.RetryAfter = 1
	}
	switch {
	case found.Delay > 0:
		found.Delay--
	case p.defaults.DelayMs != nil:
		found.Delay = time.Duration(*p.defaults.DelayMs) * time.Millisecond
	case p.random:
		found.Delay = time.Duration(300+found.Roll%900) * time.Millisecond
	default:
		found.Delay = 2 * time.Second
	}
	return found
}

// badDay gives about half the calls a fault, in the mix a busy provider produces.
func badDay(roll uint64) *Injection {
	if roll%100 >= 50 {
		return nil
	}
	pick := (roll / 100) % 100
	twice := 1 + int((roll/10_000)%2)
	switch {
	case pick < 30:
		return &Injection{Kind: RateLimit, Times: twice, After: -1}
	case pick < 55:
		return &Injection{Kind: Overloaded, Times: twice, After: -1}
	case pick < 70:
		return &Injection{Kind: ServerError, Times: 1, After: -1}
	case pick < 85:
		return &Injection{Kind: Cut, Times: 1, After: -1}
	case pick < 95:
		return &Injection{Kind: SlowStart, Times: 1, After: -1}
	}
	return &Injection{Kind: Stall, Times: 1, After: -1}
}

// mix is SplitMix64. It is written out here so that a seed means the same faults in every
// version of Go.
func mix(seed, n uint64) uint64 {
	z := seed + (n+1)*0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}
