package tape

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Matcher turns requests into keys. Requests with the same key get the same recording.
type Matcher struct {
	// Ignore lists body fields that change on every run, such as "metadata.user_id".
	Ignore []string
}

// Prepare builds the stored form of a request and its key. Secrets are removed first, so the
// key is the same whether it is worked out from a live request or from a tape.
func (m Matcher) Prepare(method, path, rawQuery string, body []byte) (Request, string) {
	if q, err := url.ParseQuery(rawQuery); err == nil && len(q) > 0 {
		for _, secret := range []string{"key", "api_key", "api-key", "access_token"} {
			q.Del(secret)
		}
		if e := q.Encode(); e != "" {
			path += "?" + e
		}
	}
	r := Request{Method: method, Path: string(Redact([]byte(path)))}
	if len(body) > 0 {
		if v, err := decode(Redact(body)); err == nil {
			r.Body = encode(v)
		} else {
			r.Body = encode(plainText(Redact(steadyBoundary(body))))
		}
	}
	return r, m.Key(r)
}

// plainText makes a body that is not JSON fit for a tape. Bytes that are not text cannot be kept
// there and all turn into the same sign, so a checksum tells two recordings or pictures apart.
func plainText(body []byte) string {
	if utf8.Valid(body) {
		return string(body)
	}
	return fmt.Sprintf("%s\n(not all of this is text, sha256 %x)", bytes.ToValidUTF8(body, []byte("\uFFFD")), sha256.Sum256(body))
}

// steadyBoundary gives a form upload the same boundary every time. Libraries make one up for
// each request, so without this a file or audio upload would never match its recording.
func steadyBoundary(body []byte) []byte {
	end := bytes.IndexAny(body, "\r\n")
	if !bytes.HasPrefix(body, []byte("--")) || end < 3 || end > 72 { // a boundary has up to 70 characters
		return body
	}
	boundary := body[2:end]
	if !bytes.HasSuffix(bytes.TrimRight(body, "\r\n"), slices.Concat([]byte("--"), boundary, []byte("--"))) {
		return body
	}
	return bytes.ReplaceAll(body, boundary, []byte("tapedeck-form-boundary"))
}

func (m Matcher) Key(r Request) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", r.Method, r.Path)
	h.Write(encode(m.view(r)))
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func (m Matcher) view(r Request) any {
	v, err := decode(r.Body)
	if err != nil {
		return nil
	}
	for _, path := range m.Ignore {
		remove(v, strings.Split(path, "."))
	}
	return v
}

// decode keeps numbers as written, so large integers survive.
func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return v, nil
}

// encode sorts object keys, so field order never matters.
func encode(v any) []byte {
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err) // only values that came from JSON get here
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func remove(v any, path []string) {
	switch x := v.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(x, path[0])
		} else if next, ok := x[path[0]]; ok {
			remove(next, path[1:])
		}
	case []any: // a list applies the rest of the path to every item
		for _, item := range x {
			remove(item, path)
		}
	}
}

// A key starts a word. Without that rule "a task-management-system" would lose everything after "ta".
// Inside JSON a key on a line of its own comes right after \n, whose n is a letter and not part of the word.
var secrets = regexp.MustCompile(strings.Join([]string{
	`(\\[bfnrt]|\\u[0-9a-fA-F]{4}|\b)sk-[A-Za-z0-9_-]{16,}`, `gh[pousr]_[A-Za-z0-9]{30,}`, `github_pat_[A-Za-z0-9_]{30,}`, `AKIA[0-9A-Z]{16}`,
	`AIza[A-Za-z0-9_-]{30,}`, `hf_[A-Za-z0-9]{30,}`, `gsk_[A-Za-z0-9]{40,}`, `xai-[A-Za-z0-9]{40,}`, `glpat-[A-Za-z0-9_-]{20,}`, `xox[abprs]-[A-Za-z0-9-]{10,}`, `Bearer [A-Za-z0-9._~+/-]{20,}=*`,
}, "|"))

// Redact hides common kinds of API key. It is a safety net, not a guarantee.
func Redact(b []byte) []byte { return secrets.ReplaceAll(b, []byte("${1}[redacted]")) }

type Difference struct {
	Path     string `json:"path"`
	Recorded string `json:"recorded"`
	Received string `json:"received"`
}

// Closest finds the recording most like a request that had no match, and says what differs.
// This is what turns "no recording found" into something a person can fix.
func (m Matcher) Closest(r Request, calls []*Call) []Difference {
	var best []Difference
	for _, c := range calls {
		if c.Request.Path != r.Path || c.Request.Method != r.Method {
			continue
		}
		diffs := []Difference{}
		compare("", m.view(c.Request), m.view(r), &diffs)
		for i := range diffs {
			if diffs[i].Path == "" { // the whole body, as with an upload
				diffs[i].Path = "body"
			}
		}
		if len(diffs) > 0 && (best == nil || len(diffs) < len(best)) {
			best = diffs
		}
	}
	return best
}

func compare(path string, a, b any, out *[]Difference) {
	switch x := a.(type) {
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			keys := map[string]bool{}
			for k := range x {
				keys[k] = true
			}
			for k := range y {
				keys[k] = true
			}
			sorted := make([]string, 0, len(keys))
			for k := range keys {
				sorted = append(sorted, k)
			}
			sort.Strings(sorted)
			for _, k := range sorted {
				va, inA := x[k]
				vb, inB := y[k]
				if inA && inB {
					compare(strings.TrimPrefix(path+"."+k, "."), va, vb, out)
				} else {
					*out = append(*out, Difference{strings.TrimPrefix(path+"."+k, "."), show(va, inA), show(vb, inB)})
				}
			}
			return
		}
	case []any:
		if y, ok := b.([]any); ok {
			for i := range max(len(x), len(y)) {
				p := fmt.Sprintf("%s[%d]", path, i)
				if i < len(x) && i < len(y) {
					compare(p, x[i], y[i], out)
				} else if i < len(x) {
					*out = append(*out, Difference{p, show(x[i], true), show(nil, false)})
				} else {
					*out = append(*out, Difference{p, show(nil, false), show(y[i], true)})
				}
			}
			return
		}
	}
	if !bytes.Equal(encode(a), encode(b)) {
		if x, ok := a.(string); ok {
			if y, ok := b.(string); ok {
				x, y = aroundChange(x, y)
				*out = append(*out, Difference{path, x, y})
				return
			}
		}
		*out = append(*out, Difference{path, show(a, true), show(b, true)})
	}
}

// aroundChange shows two texts from just before the place where they part. Long prompts mostly
// differ far from their start, and cut off at the same length they would look the same.
func aroundChange(a, b string) (string, string) {
	x, y := []rune(a), []rune(b)
	if len(x) <= shown && len(y) <= shown {
		return show(a, true), show(b, true)
	}
	same := 0
	for same < len(x) && same < len(y) && x[same] == y[same] {
		same++
	}
	from := max(0, same-lead)
	cut := func(r []rune) string {
		text, end := "", min(len(r), from+shown-lead)
		if from > 0 {
			text = "..."
		}
		text += string(r[from:end])
		if end < len(r) {
			text += "..."
		}
		return string(encode(text))
	}
	return cut(x), cut(y)
}

const (
	// shown is the most characters of a value that a difference quotes, and lead is how many of
	// them come before the change in a long text.
	shown = 120
	lead  = 40
)

func show(v any, present bool) string {
	if !present {
		return "(missing)"
	}
	s := []rune(string(encode(v)))
	if len(s) > shown {
		return string(s[:shown-3]) + "..."
	}
	return string(s)
}
