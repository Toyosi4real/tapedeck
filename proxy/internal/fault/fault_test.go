package fault

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func plan(t *testing.T, raw string) *Plan {
	t.Helper()
	p, err := Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func describe(p *Plan, calls int) string {
	var b strings.Builder
	for n := 1; n <= calls; n++ {
		if i := p.For(n); i != nil {
			fmt.Fprintf(&b, "%d:%s x%d wait %d delay %s place %d\n", n, i.Kind, i.Times, i.RetryAfter, i.Delay, i.Place(20))
		}
	}
	return b.String()
}

func TestTheSameSeedGivesTheSameFaults(t *testing.T) {
	a, b := describe(plan(t, `{"scenario":"bad-day","seed":7}`), 300), describe(plan(t, `{"scenario":"bad-day","seed":7}`), 300)
	if a != b {
		t.Fatal("one seed gave two different runs")
	}
	if a == describe(plan(t, `{"scenario":"bad-day","seed":8}`), 300) {
		t.Fatal("another seed gave the same run")
	}
	faulted := strings.Count(a, "\n")
	if faulted < 110 || faulted > 190 {
		t.Fatalf("%d of 300 calls got a fault, which is not about half", faulted)
	}
	for _, k := range kinds {
		if !strings.Contains(a, ":"+string(k)+" ") {
			t.Errorf("a bad day never had a %s", k)
		}
	}
	// What a seed means must not change between versions, or old failures could not be repeated.
	want := "1:slow_start x1 wait 1 delay 1.038s place 19\n3:rate_limit x1 wait 1 delay 609ms place 11\n"
	if got := describe(plan(t, `{"scenario":"bad-day","seed":1}`), 3); got != want {
		t.Fatalf("seed 1 now means:\n%s", got)
	}
}

func TestAChosenSeedIsReportedSoTheRunCanBeRepeated(t *testing.T) {
	first := plan(t, `"bad-day"`)
	if first.Seed < 1 {
		t.Fatalf("seed %d", first.Seed)
	}
	again, err := Named("bad-day", &first.Seed)
	if err != nil || describe(first, 50) != describe(again, 50) {
		t.Fatal("the reported seed did not repeat the run", err)
	}
	told, _ := json.Marshal(first)
	if string(told) != fmt.Sprintf(`{"scenario":"bad-day","seed":%d}`, first.Seed) {
		t.Fatalf("%s", told)
	}
}

func TestScenariosAndRules(t *testing.T) {
	for raw, want := range map[string]string{
		`"rate-limit"`:     "1:rate_limit x2 wait 1 delay 2s place",
		`"overloaded"`:     "1:overloaded x2",
		`"slow-start"`:     "1:slow_start x1 wait 1 delay 2s",
		`"stalled-stream"`: "1:stall x1",
		`"cut-stream"`:     "1:cut x1",
		`{"scenario":"rate-limit","retryAfter":0,"delayMs":5}`:                  "1:rate_limit x2 wait 0 delay 5ms",
		`{"rules":[{"call":2,"fault":"cut","after":3}]}`:                        "2:cut x1 wait 1 delay 2s place 3\n",
		`{"rules":[{"call":2,"fault":"stall","delayMs":0,"after":99}]}`:         "2:stall x1 wait 1 delay 0s place 19\n",
		`{"rules":[{"fault":"rate_limit","times":3,"retryAfter":0}]}`:           "1:rate_limit x3 wait 0",
		`{"scenario":"rate-limit","rules":[{"call":1,"fault":"server_error"}]}`: "1:server_error x1",
	} {
		if got := describe(plan(t, raw), 2); !strings.Contains(got, want) {
			t.Errorf("%s gave %q, want %q", raw, got, want)
		}
	}
	outage := plan(t, `"outage"`).For(9)
	if outage == nil || outage.Kind != ServerError || !outage.Hits(1000) {
		t.Fatalf("an outage let a call through: %+v", outage)
	}
	if limited := plan(t, `"rate-limit"`); limited.For(2) != nil || !limited.For(1).Hits(2) || limited.For(1).Hits(3) {
		t.Fatal("rate-limit should fail the first call twice and no other")
	}
	if all := plan(t, `{"rules":[{"call":"all","fault":"overloaded","times":"always"}]}`); all.For(1) == nil || !all.For(50).Hits(9) {
		t.Fatal(`"all" and "always" were not understood`)
	}
	for _, raw := range []string{``, `null`, `""`} {
		if p, err := Parse(json.RawMessage(raw)); p != nil || err != nil {
			t.Errorf("%q should mean no faults: %v %v", raw, p, err)
		}
	}
}

func TestMistakesAreExplained(t *testing.T) {
	for raw, want := range map[string]string{
		`"rate-limits"`:                        `unknown fault scenario "rate-limits": use rate-limit, overloaded, outage`,
		`{}`:                                   "faults need a scenario or rules",
		`7`:                                    "faults could not be read",
		`{"scenario":"bad-day","sed":1}`:       `unknown field "sed"`,
		`{"scenario":"bad-day","seed":-1}`:     "the fault seed must be a whole number",
		`{"rules":[{"fault":"timeout"}]}`:      `fault rule 1: unknown fault "timeout": use rate_limit, overloaded, server_error, slow_start, stall, cut`,
		`{"rules":[{"fault":"cut","call":0}]}`: `call must be the number of a call, counted from 1, or "all", not 0`,
		`{"rules":[{"fault":"cut"},{"fault":"cut","times":0}]}`: `fault rule 2: times must be 1 or more, or "always", not 0`,
		`{"rules":[{"fault":"rate_limit","retryAfter":61}]}`:    "retryAfter must be from 0 to 60 seconds",
		`{"scenario":"slow-start","delayMs":60001}`:             "delayMs must be from 0 to 60000",
		`{"rules":[{"fault":"cut","after":-1}]}`:                "after cannot be negative",
		`{"rules":[{"fault":"overloaded","retryAfter":5}]}`:     "fault rule 1: retryAfter does nothing for overloaded. It goes with rate_limit",
		`{"rules":[{"fault":"cut","delayMs":5}]}`:               "delayMs does nothing for cut. It goes with slow_start or stall",
		`{"rules":[{"fault":"slow_start","after":2}]}`:          "after does nothing for slow_start. It goes with stall or cut",
	} {
		if _, err := Parse(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", raw, err, want)
		}
	}
}

func TestACutLeavesSomethingOnBothSides(t *testing.T) {
	for seed := range int64(200) {
		i := (&Plan{Seed: seed, rules: scenarios["cut-stream"]}).For(1)
		for _, n := range []int{2, 3, 40} {
			if place := i.Place(n); place < 1 || place > n-1 {
				t.Fatalf("seed %d cut %d pieces at %d", seed, n, place)
			}
		}
		if i.Place(1) != 0 || i.Place(0) != 0 {
			t.Fatal("a response in one piece is cut inside that piece")
		}
	}
}

func TestErrorsLookLikeTheProviders(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	read := func(r Reply) (body struct {
		Type      string
		RequestID string `json:"request_id"`
		Error     struct {
			Type, Message string
			Param, Code   any
		}
	}, fields map[string]json.RawMessage) {
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(r.Body, &fields)
		return
	}
	limit := &Injection{Kind: RateLimit, RetryAfter: 3, Roll: 42}

	r := limit.Refusal(Anthropic, "claude-sonnet-5-6", 1, now)
	body, _ := read(r)
	if r.Status != 429 || body.Type != "error" || body.Error.Type != "rate_limit_error" || body.Error.Message == "" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r.Header["Retry-After"] != "3" || r.Header["Request-Id"] != body.RequestID || !strings.HasPrefix(body.RequestID, "req_") {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	if r.Header["Anthropic-Ratelimit-Requests-Remaining"] != "0" || r.Header["Anthropic-Ratelimit-Requests-Reset"] != "2026-01-02T03:04:08Z" {
		t.Fatalf("%v", r.Header)
	}
	if string(limit.Refusal(Anthropic, "m", 1, now).Body) != string(r.Body) || string(limit.Refusal(Anthropic, "m", 2, now).Body) == string(r.Body) {
		t.Fatal("the same attempt must get the same bytes, and the next attempt its own request ID")
	}
	for kind, want := range map[Kind]string{Overloaded: "529 overloaded_error Overloaded", ServerError: "500 api_error Internal server error"} {
		r := (&Injection{Kind: kind}).Refusal(Anthropic, "", 1, now)
		body, _ := read(r)
		if got := fmt.Sprintf("%d %s %s", r.Status, body.Error.Type, body.Error.Message); got != want || r.Header["Retry-After"] != "" {
			t.Errorf("got %s, want %s", got, want)
		}
	}

	r = limit.Refusal(OpenAI, "gpt-x", 1, now)
	body, fields := read(r)
	if r.Status != 429 || body.Error.Type != "requests" || body.Error.Code != "rate_limit_exceeded" || !strings.Contains(body.Error.Message, "Rate limit reached for gpt-x") || fields["type"] != nil {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r.Header["Retry-After"] != "3" || r.Header["Retry-After-Ms"] != "3000" || r.Header["X-Ratelimit-Remaining-Requests"] != "0" || r.Header["X-Request-Id"] == "" {
		t.Fatalf("%v", r.Header)
	}
	for kind, status := range map[Kind]int{Overloaded: 503, ServerError: 500} {
		r := (&Injection{Kind: kind}).Refusal(OpenAI, "", 1, now)
		body, _ := read(r)
		if r.Status != status || body.Error.Type != "server_error" || body.Error.Code != nil || !strings.Contains(string(r.Body), `"param":null`) {
			t.Errorf("%d %s", r.Status, r.Body)
		}
	}
}

func TestWhoseShapesACallExpects(t *testing.T) {
	for _, c := range []struct {
		provider, path string
		want           Flavour
	}{
		{"anthropic", "/v1/messages", Anthropic}, {"openai", "/v1/chat/completions", OpenAI}, {"openai", "/v1/responses", OpenAI},
		{"gateway", "/v1/messages?beta=true", Anthropic}, {"gateway", "/v1/messages/count_tokens", Anthropic}, {"gateway", "/v1/chat/completions", OpenAI},
	} {
		if got := FlavourOf(c.provider, c.path); got != c.want {
			t.Errorf("%s %s: got %s", c.provider, c.path, got)
		}
	}
}
