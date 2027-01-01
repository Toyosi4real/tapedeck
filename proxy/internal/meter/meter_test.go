package meter

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

func TestReadUsage(t *testing.T) {
	const sse = "text/event-stream"
	cases := []struct {
		name, kind, body string
		want             *tape.Usage
	}{
		{"anthropic", "application/json", `{"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}}}`, &tape.Usage{Input: 10, Output: 5, CacheRead: 3, CacheWrite5m: 3, CacheWrite1h: 4}},
		{"anthropic stream", sse, "event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\ndata: {\"delta\":{\"text\":\"\\\"usage\\\"\"}}\n\ndata: {\"usage\":{\"output_tokens\":42}}\n\n", &tape.Usage{Input: 10, Output: 42}},
		{"anthropic stream that repeats the cache total", sse, "data: {\"message\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"cache_creation_input_tokens\":4247,\"cache_creation\":{\"ephemeral_1h_input_tokens\":4247}}}}\n\ndata: {\"usage\":{\"input_tokens\":2,\"output_tokens\":4,\"cache_creation_input_tokens\":4247}}\n\n", &tape.Usage{Input: 2, Output: 4, CacheWrite1h: 4247}},
		{"openai chat", "application/json", `{"usage":{"prompt_tokens":100,"completion_tokens":9,"prompt_tokens_details":{"cached_tokens":60}}}`, &tape.Usage{Input: 40, Output: 9, CacheRead: 60}},
		{"openai responses stream", sse, "data: {\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":9,\"input_tokens_details\":{\"cached_tokens\":60}}}}\n\ndata: [DONE]\n\n", &tape.Usage{Input: 40, Output: 9, CacheRead: 60}},
		{"none", sse, "data: {\"usage\":null}\n\n", nil},
	}
	for _, c := range cases {
		got := ReadUsage([]byte(c.body), c.kind)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestPrices(t *testing.T) {
	p, err := LoadPrices("")
	if err != nil {
		t.Fatal(err)
	}
	check := func(model string, u tape.Usage, want float64) {
		t.Helper()
		if got, ok := p.Cost(model, &u); !ok || math.Abs(got-want) > 1e-12 {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	check("claude-opus-5-6", tape.Usage{Input: 1e6, Output: 1e6, CacheRead: 1e6}, 24.2)
	check("claude-haiku-5-5", tape.Usage{Input: 2, Output: 4, CacheRead: 7057, CacheWrite1h: 163}, 0.00010537) // a real call and what it was billed
	check("claude-haiku-5-5", tape.Usage{Input: 2, Output: 4, CacheWrite1h: 4247}, 0.0008516)                  // another
	check("claude-haiku-5-5", tape.Usage{Input: 200_000}, 0.1)
	if _, ok := p.Cost("mystery", &tape.Usage{}); ok {
		t.Error("an unknown model was priced")
	}
	if _, err := p.WorstCase("mystery", []byte(`{"max_tokens":1}`)); err == nil {
		t.Error("an unknown model passed the limit check")
	}
	if _, err := p.WorstCase("", []byte(`{"purpose":"batch"}`)); err == nil || !strings.Contains(err.Error(), "the request names no model") {
		t.Errorf("a request without a model was not explained: %v", err)
	}
	if _, err := p.WorstCase("claude-opus-5-6", []byte(`{}`)); err == nil {
		t.Error("unlimited output passed the limit check")
	}
	// Multiplied as whole numbers these wrap round to a negative amount, which would free up the limit.
	for _, body := range []string{`{"max_tokens":4611686018427387904,"n":2}`, `{"max_tokens":3,"n":4611686018427387904}`} {
		if got, err := p.WorstCase("claude-opus-5-6", []byte(body)); err != nil || got < 1e12 {
			t.Errorf("%s: worst case %v, %v", body, got, err)
		}
	}
}

func TestPriceFilesAddModelsAndAreChecked(t *testing.T) {
	write := func(text string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "prices.json")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	p, err := LoadPrices(write(`{"my-model": {"input": 1, "output": 2}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := p.Cost("my-model", &tape.Usage{Input: 1e6, Output: 1e6}); !ok || got != 3 {
		t.Errorf("got %v, want 3", got)
	}
	if got, _ := p.Cost("my-model", &tape.Usage{CacheRead: 1e6, CacheWrite5m: 1e6, CacheWrite1h: 1e6}); got != 3 {
		t.Errorf("cached tokens without a price of their own cost %v, want 3", got)
	}
	own, err := LoadPrices(write(`{"my-model": {"input": 1, "output": 2, "cacheRead": 0, "cacheWrite5m": 1.25}}`))
	if got, _ := own.Cost("my-model", &tape.Usage{CacheRead: 1e6, CacheWrite1h: 1e6}); err != nil || got != 1.25 {
		t.Errorf("got %v, want 1.25: %v", got, err)
	}
	if _, ok := p["claude-opus-5-6"]; !ok {
		t.Error("the built-in prices were lost")
	}
	if _, err := LoadPrices(write(`{"my-model": {"input": 1, "output": -2}}`)); err == nil || !strings.Contains(err.Error(), `"my-model" cannot be negative`) {
		t.Errorf("a negative price was accepted: %v", err)
	}
	if _, err := LoadPrices(write(`{"my-model": {"input": 1, "output": 2, "longAbove": 1000}}`)); err == nil || !strings.Contains(err.Error(), "needs longTimes") {
		t.Errorf("long prompts were made free: %v", err)
	}
	if _, err := LoadPrices(write(`{"my-model": {"input": 1, "output": 2, "longTimes": 2}}`)); err == nil || !strings.Contains(err.Error(), "needs longAbove") {
		t.Errorf("a dearer price for long prompts was dropped without a word: %v", err)
	}
	for _, missing := range []string{`null`, `{}`, `{"input": 1}`, `{"output": 2}`, `{"input": 1, "output": null}`} {
		if _, err := LoadPrices(write(`{"my-model": ` + missing + `}`)); err == nil || !strings.Contains(err.Error(), `"my-model" need both input and output`) {
			t.Errorf("%s was read as free: %v", missing, err)
		}
	}
	if _, err := LoadPrices(write(`{"my-model": {"input": 0, "output": 0}}`)); err != nil {
		t.Errorf("a model that is free was refused: %v", err)
	}
	if _, err := LoadPrices(write(`{"my-model": {"input": 1, "ouput": 2}}`)); err == nil || !strings.Contains(err.Error(), `"my-model" could not be read: unknown field "ouput". Use input, output`) {
		t.Errorf("a mistyped price was read as free: %v", err)
	}
	if _, err := LoadPrices(write(`{"my-model": 3}`)); err == nil || !strings.Contains(err.Error(), `"my-model" could not be read`) {
		t.Errorf("a price that is not an object was accepted: %v", err)
	}
	if _, err := LoadPrices(write(`{`)); err == nil {
		t.Error("a broken file was accepted")
	}
	if _, err := LoadPrices(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestAModelWithoutOutputNeedsNoLimitOnIt(t *testing.T) {
	p := Prices{"embed": {Input: 2}, "write": {Input: 2, Output: 8}}
	body := []byte(`{"input":"some text"}`)
	if got, err := p.WorstCase("embed", body); err != nil || math.Abs(got-float64(len(body))*2/1e6) > 1e-12 {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := p.WorstCase("write", body); err == nil {
		t.Error("unlimited output passed the limit check")
	}
}

func TestARefusalSaysWhereTheMoneyIs(t *testing.T) {
	b := NewBudget(1)
	says := func(amount float64, want string) {
		t.Helper()
		if err := b.Reserve(amount); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("reserving %v: %v", amount, err)
		}
	}
	says(1.5, "could cost up to $1.5000, but only $1.0000 of the $1 limit is free. That is more than the whole limit. The worst case counts every byte sent as a token, and all of max_tokens. Make either smaller, or raise the limit")
	if err := b.Reserve(0.6); err != nil {
		t.Fatal(err)
	}
	says(0.5, "$0.6000 is held for calls that are still running, so it may fit once they finish")
	b.Settle(0.6, 0.6)
	says(0.5, "only $0.4000 of the $1 limit is free. $0.6000 is spent. The worst case counts every byte sent as a token, and all of max_tokens. Raise the limit, or make either smaller")
	// Held money that would not be enough even when it comes back is not offered as hope.
	if err := b.Reserve(0.3); err != nil {
		t.Fatal(err)
	}
	says(0.5, "$0.6000 is spent")
}

func TestBudgetHoldsUnderLoad(t *testing.T) {
	b := NewBudget(1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for range 200 {
		wg.Go(func() {
			if b.Reserve(0.1) == nil {
				mu.Lock()
				allowed++
				mu.Unlock()
				b.Settle(0.1, 0.1)
			}
		})
	}
	wg.Wait()
	if got := b.Totals(); got.SpentUSD > 1+1e-9 || got.ReservedUSD > 1e-9 || allowed < 9 {
		t.Fatalf("%+v after %d calls", got, allowed)
	}
}

func TestAPinnedVersionCostsWhatItsModelDoes(t *testing.T) {
	p := Prices{"small": {Input: 1, Output: 2}, "small-2026-01-02": {Input: 10, Output: 20}}
	used := &tape.Usage{Input: 1e6}
	for model, want := range map[string]float64{"small": 1, "small-20260101": 1, "small-2026-08-07": 1, "small-2026-01-02": 10} {
		if got, ok := p.Cost(model, used); !ok || got != want {
			t.Errorf("%s costs %v, want %v", model, got, want)
		}
		if _, err := p.WorstCase(model, []byte(`{"max_tokens":5}`)); err != nil {
			t.Error(err)
		}
	}
	for _, model := range []string{"small-2", "small-fast", "small-202601", "-20260101", "20260101"} {
		if _, ok := p.Cost(model, used); ok {
			t.Errorf("%s was given the price of another model", model)
		}
	}
}
