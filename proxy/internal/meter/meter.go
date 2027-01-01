// Package meter reads token usage from responses, prices it, and enforces a spending limit.
package meter

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

// Price is in dollars per million tokens.
type Price struct {
	Input        float64 `json:"input"`
	Output       float64 `json:"output"`
	CacheRead    float64 `json:"cacheRead"`
	CacheWrite5m float64 `json:"cacheWrite5m"`
	CacheWrite1h float64 `json:"cacheWrite1h"`
	// Prompts longer than LongAbove tokens cost LongTimes as much.
	LongAbove int64   `json:"longAbove"`
	LongTimes float64 `json:"longTimes"`
}

//go:embed prices.json
var builtin []byte

type Prices map[string]Price

// LoadPrices reads the built-in list, then lets the user's own file add to or replace it.
func LoadPrices(file string) (Prices, error) {
	p := Prices{}
	if err := json.Unmarshal(builtin, &p); err != nil {
		return nil, err
	}
	if file == "" {
		return p, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var own map[string]json.RawMessage
	if err := json.Unmarshal(data, &own); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for model, raw := range own {
		// A mistyped field would be skipped and leave that price at zero, so the model's calls
		// would pass the spending limit for nothing.
		var price Price
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&price); err != nil {
			return nil, fmt.Errorf("%s: the prices of %q could not be read: %s. Use input, output, cacheRead, cacheWrite5m, cacheWrite1h, longAbove and longTimes", file, model, strings.TrimPrefix(err.Error(), "json: "))
		}
		// A price that is missing, or null, would be read as nothing in the same way.
		var given struct{ Input, Output *float64 }
		if _ = json.Unmarshal(raw, &given); given.Input == nil || given.Output == nil {
			return nil, fmt.Errorf("%s: the prices of %q need both input and output. Write 0 for one that is free", file, model)
		}
		// Cached tokens that were given no price would be free and get past the limit. They count as
		// ordinary input, which is the most that reading a cache costs.
		var cache struct{ CacheRead, CacheWrite5m, CacheWrite1h *float64 }
		_ = json.Unmarshal(raw, &cache)
		if cache.CacheRead == nil {
			price.CacheRead = price.Input
		}
		if cache.CacheWrite5m == nil {
			price.CacheWrite5m = price.Input
		}
		if cache.CacheWrite1h == nil {
			price.CacheWrite1h = price.CacheWrite5m
		}
		p[model] = price
	}
	// A negative price would lower the amount spent and let calls past the limit.
	for model, price := range p {
		for _, v := range []float64{price.Input, price.Output, price.CacheRead, price.CacheWrite5m, price.CacheWrite1h, price.LongTimes, float64(price.LongAbove)} {
			if v < 0 {
				return nil, fmt.Errorf("%s: the prices of %q cannot be negative", file, model)
			}
		}
		// Without it, every prompt above the mark would be multiplied by zero and cost nothing.
		if price.LongAbove > 0 && price.LongTimes == 0 {
			return nil, fmt.Errorf("%s: %q sets longAbove, so it needs longTimes too", file, model)
		}
		if price.LongTimes > 0 && price.LongAbove == 0 {
			return nil, fmt.Errorf("%s: %q sets longTimes, so it needs longAbove too: the number of tokens from which it counts", file, model)
		}
	}
	return p, nil
}

func (p Price) times(prompt int64) float64 {
	if p.LongAbove > 0 && prompt > p.LongAbove {
		return p.LongTimes
	}
	return 1
}

// A pinned version of a model, such as claude-haiku-5-5-20261001 or gpt-5-2026-08-07.
var pinned = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)

// of finds the price of a model. A pinned version costs what the model does, unless the list
// gives it a price of its own.
func (p Prices) of(model string) (Price, bool) {
	price, ok := p[model]
	if !ok {
		price, ok = p[pinned.ReplaceAllString(model, "")]
	}
	return price, ok
}

func (p Prices) Cost(model string, u *tape.Usage) (float64, bool) {
	price, ok := p.of(model)
	if !ok || u == nil {
		return 0, false
	}
	prompt := u.Input + u.CacheRead + u.CacheWrite5m + u.CacheWrite1h
	total := float64(u.Input)*price.Input + float64(u.Output)*price.Output + float64(u.CacheRead)*price.CacheRead +
		float64(u.CacheWrite5m)*price.CacheWrite5m + float64(u.CacheWrite1h)*price.CacheWrite1h
	return total * price.times(prompt) / 1e6, true
}

// WorstCase is the most a request can cost: a token is at least one byte, every input token
// could be a cache write, and the output can be as long as the request allows.
func (p Prices) WorstCase(model string, body []byte) (float64, error) {
	price, ok := p.of(model)
	if !ok && model == "" {
		return 0, fmt.Errorf("a spending limit is set, but the request names no model, so its price is not known. Such calls can only pass a Tapedeck that has no spending limit")
	}
	if !ok {
		return 0, fmt.Errorf("a spending limit is set, but the price of %q is not known. Add it with --prices", model)
	}
	var r struct {
		MaxTokens           int64 `json:"max_tokens"`
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
		MaxOutputTokens     int64 `json:"max_output_tokens"`
		N                   int64 `json:"n"`
	}
	_ = json.Unmarshal(body, &r)
	output := max(r.MaxTokens, r.MaxCompletionTokens, r.MaxOutputTokens)
	// A model that makes no text, such as one for embeddings, has no output to limit or to pay for.
	if output <= 0 && price.Output > 0 {
		return 0, fmt.Errorf("a spending limit is set, but the request does not limit its output. Set max_tokens")
	}
	input := int64(len(body))
	dearest := max(price.Input, price.CacheWrite5m, price.CacheWrite1h)
	// Multiplied as fractions: as whole numbers a huge max_tokens times n wraps round to a negative
	// amount, and a negative reservation would hand back part of the limit.
	return (float64(input)*dearest + float64(output)*float64(max(r.N, 1))*price.Output) * price.times(input) / 1e6, nil
}

// Budget never lets calls that run at the same time spend more than the limit together:
// each one sets aside its worst case first, and gives back what it did not use.
type Budget struct {
	mu       sync.Mutex
	limit    float64 // zero means no limit
	spent    float64
	reserved float64
}

func NewBudget(limit float64) *Budget { return &Budget{limit: limit} }

func (b *Budget) Limited() bool { return b.limit > 0 }

type Totals struct {
	LimitUSD    float64 `json:"limitUsd"`
	SpentUSD    float64 `json:"spentUsd"`
	ReservedUSD float64 `json:"reservedUsd"`
}

func (b *Budget) Totals() Totals {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Totals{b.limit, b.spent, b.reserved}
}

// Which of the two weighs more differs: a picture is a long prompt, however short the answer.
const worstCase = "The worst case counts every byte sent as a token, and all of max_tokens"

func (b *Budget) Reserve(amount float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 && b.spent+b.reserved+amount > b.limit {
		msg := fmt.Sprintf("it could cost up to $%.4f, but only $%.4f of the $%g limit is free", amount, max(0, b.limit-b.spent-b.reserved), b.limit)
		// What to do depends on where the money is: held money comes back, spent money does not.
		switch {
		case amount > b.limit:
			msg += ". That is more than the whole limit. " + worstCase + ". Make either smaller, or raise the limit"
		case b.reserved > 0 && b.spent+amount <= b.limit:
			msg += fmt.Sprintf(". $%.4f is held for calls that are still running, so it may fit once they finish", b.reserved)
		default:
			msg += fmt.Sprintf(". $%.4f is spent. %s. Raise the limit, or make either smaller", b.spent, worstCase)
		}
		return errors.New(msg)
	}
	b.reserved += amount
	return nil
}

// Settle ends a reservation. Every successful Reserve needs exactly one.
func (b *Budget) Settle(reserved, actual float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved = max(0, b.reserved-reserved)
	b.spent += actual
}

type usageFields struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheWrite    *int64 `json:"cache_creation_input_tokens"`
	CacheCreation *struct {
		FiveMinutes int64 `json:"ephemeral_5m_input_tokens"`
		OneHour     int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Prompt        *int64  `json:"prompt_tokens"`
	Completion    *int64  `json:"completion_tokens"`
	PromptDetails *cached `json:"prompt_tokens_details"`
	InputDetails  *cached `json:"input_tokens_details"`
}
type cached struct {
	Tokens int64 `json:"cached_tokens"`
}
type envelope struct {
	Usage   *usageFields `json:"usage"`
	Message *struct {
		Usage *usageFields `json:"usage"`
	} `json:"message"`
	Response *struct {
		Usage *usageFields `json:"usage"`
	} `json:"response"`
}

// ReadUsage understands the Anthropic Messages format and both OpenAI formats, streamed or
// not. It returns nil if the response does not report usage.
func ReadUsage(body []byte, contentType string) *tape.Usage {
	var u *tape.Usage
	read := func(data []byte) {
		var e envelope
		if !bytes.Contains(data, []byte(`"usage"`)) || json.Unmarshal(data, &e) != nil {
			return
		}
		f := e.Usage
		if e.Message != nil && e.Message.Usage != nil {
			f = e.Message.Usage
		} else if e.Response != nil && e.Response.Usage != nil {
			f = e.Response.Usage
		}
		if f == nil {
			return
		}
		if u == nil {
			u = &tape.Usage{}
		}
		f.apply(u)
	}
	if !strings.HasPrefix(contentType, "text/event-stream") {
		read(body)
		return u
	}
	for line := range bytes.Lines(body) {
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			read(bytes.TrimSpace(data))
		}
	}
	return u
}

// Streams report running totals, so later values replace earlier ones.
func (f *usageFields) apply(u *tape.Usage) {
	set := func(to *int64, from *int64) {
		if from != nil {
			*to = *from
		}
	}
	set(&u.Input, f.Input)
	set(&u.Input, f.Prompt)
	set(&u.Output, f.Output)
	set(&u.Output, f.Completion)
	set(&u.CacheRead, f.CacheRead)
	if f.CacheCreation != nil {
		u.CacheWrite5m, u.CacheWrite1h = f.CacheCreation.FiveMinutes, f.CacheCreation.OneHour
	} else if f.CacheWrite != nil {
		// Later events repeat the total without saying how it divides, so keep what is known.
		u.CacheWrite1h = min(u.CacheWrite1h, *f.CacheWrite)
		u.CacheWrite5m = *f.CacheWrite - u.CacheWrite1h
	}
	for _, d := range []*cached{f.PromptDetails, f.InputDetails} {
		if d != nil { // OpenAI counts cached tokens inside the input total
			u.CacheRead = d.Tokens
			u.Input = max(0, u.Input-d.Tokens)
		}
	}
}
