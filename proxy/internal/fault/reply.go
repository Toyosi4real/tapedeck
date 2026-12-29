package fault

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Reply is an error response in the shape the provider itself would send.
type Reply struct {
	Status int
	Header map[string]string
	Body   []byte
}

// Flavour is whose error shapes a call expects.
type Flavour string

const (
	Anthropic Flavour = "anthropic"
	OpenAI    Flavour = "openai"
)

// FlavourOf guesses from the provider's name and the path. Most other providers copy OpenAI.
func FlavourOf(provider, path string) Flavour {
	path, _, _ = strings.Cut(path, "?")
	if provider == "anthropic" || strings.HasSuffix(path, "/messages") || strings.Contains(path, "/messages/") {
		return Anthropic
	}
	return OpenAI
}

// Refusal builds the response for a rate limit, an overload or a server error. The request ID
// is made from the seed, so the same run produces the same bytes.
func (i *Injection) Refusal(flavour Flavour, model string, attempt int, now time.Time) Reply {
	id := fmt.Sprintf("req_tapedeck%012x", mix(i.Roll, uint64(attempt))&0xffffffffffff)
	wait := strconv.Itoa(i.RetryAfter)
	if flavour == Anthropic {
		r := Reply{Header: map[string]string{"Request-Id": id}}
		kind, message := "", ""
		switch i.Kind {
		case RateLimit:
			r.Status, kind = 429, "rate_limit_error"
			message = "This request would exceed your organization's rate limit of 50 requests per minute. For details, refer to: https://docs.claude.com/en/api/rate-limits. You can see the response headers for current usage. Please try again later."
			r.Header["Retry-After"] = wait
			r.Header["Anthropic-Ratelimit-Requests-Limit"] = "50"
			r.Header["Anthropic-Ratelimit-Requests-Remaining"] = "0"
			r.Header["Anthropic-Ratelimit-Requests-Reset"] = now.Add(time.Duration(i.RetryAfter) * time.Second).UTC().Format(time.RFC3339)
		case Overloaded:
			r.Status, kind, message = 529, "overloaded_error", "Overloaded"
		default:
			r.Status, kind, message = 500, "api_error", "Internal server error"
		}
		r.Body = encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}, "request_id": id})
		return r
	}
	r := Reply{Header: map[string]string{"X-Request-Id": id}}
	kind, message := "server_error", ""
	var code any
	switch i.Kind {
	case RateLimit:
		r.Status, kind, code = 429, "requests", "rate_limit_exceeded"
		if model == "" {
			model = "this model"
		}
		message = fmt.Sprintf("Rate limit reached for %s on requests per min (RPM): Limit 500, Used 500, Requested 1. Please try again in %ss. Visit https://platform.openai.com/account/rate-limits to learn more.", model, wait)
		r.Header["Retry-After"] = wait
		r.Header["Retry-After-Ms"] = strconv.Itoa(i.RetryAfter * 1000)
		r.Header["X-Ratelimit-Limit-Requests"] = "500"
		r.Header["X-Ratelimit-Remaining-Requests"] = "0"
		r.Header["X-Ratelimit-Reset-Requests"] = wait + "s"
	case Overloaded:
		r.Status = 503
		message = "The server is currently overloaded with other requests. Sorry about that! You can retry your request, or contact us through our help center at help.openai.com if the error persists."
	default:
		r.Status = 500
		message = "The server had an error while processing your request. Sorry about that!"
	}
	r.Body = encode(map[string]any{"error": map[string]any{"message": message, "type": kind, "param": nil, "code": code}})
	return r
}

func encode(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
