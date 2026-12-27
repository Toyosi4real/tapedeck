package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/meter"
	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

type rig struct {
	t    *testing.T
	url  string
	dir  string
	srv  *Server
	hits *atomic.Int64
}

func setup(t *testing.T, provider http.HandlerFunc, edit func(*Config)) *rig {
	t.Helper()
	hits := &atomic.Int64{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); provider(w, r) }))
	t.Cleanup(up.Close)
	target, _ := url.Parse(up.URL)
	prices, _ := meter.LoadPrices("")
	dir := t.TempDir()
	c := Config{Library: tape.NewLibrary(dir), Prices: prices, Budget: meter.NewBudget(0), Upstreams: map[string]*url.URL{"anthropic": target}, Mode: Auto, Tape: "default", UI: fstest.MapFS{"index.html": {Data: []byte("UI")}}}
	if edit != nil {
		edit(&c)
	}
	srv, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(srv)
	t.Cleanup(front.Close)
	return &rig{t, front.URL, dir, srv, hits}
}

func (r *rig) post(path, body string) (int, string) {
	r.t.Helper()
	req, _ := http.NewRequest("POST", r.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "my-private-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *rig) session(name string, mode Mode) (string, func(ok bool) summary) {
	r.t.Helper()
	status, body := r.post("/_tapedeck/sessions", fmt.Sprintf(`{"tape":%q,"mode":%q}`, name, mode))
	var s struct {
		ID   string
		URLs map[string]string
	}
	if json.Unmarshal([]byte(body), &s) != nil || status != 201 {
		r.t.Fatalf("%d %s", status, body)
	}
	return strings.TrimPrefix(s.URLs["anthropic"], r.url) + "/v1/messages", func(ok bool) summary {
		r.t.Helper()
		status, body := r.post("/_tapedeck/sessions/"+s.ID+"/finish", fmt.Sprintf(`{"ok":%v}`, ok))
		var sum summary
		if json.Unmarshal([]byte(body), &sum) != nil || status != 200 {
			r.t.Fatalf("%d %s", status, body)
		}
		return sum
	}
}

func counter() http.HandlerFunc {
	var n atomic.Int64
	return func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "answer %d", n.Add(1)) }
}

func TestStreamsArriveLiveAndReplayTheSame(t *testing.T) {
	next := make(chan bool)
	r := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "my-private-key" || r.Header.Get("Cookie") != "" {
			t.Error("headers were not forwarded correctly")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-next // the second part is only sent once the app has the first
		fmt.Fprint(w, "data: {\"usage\":{\"input_tokens\":1000,\"output_tokens\":10}}\n\n")
	}, nil)
	req, _ := http.NewRequest("POST", r.url+"/anthropic/v1/messages", strings.NewReader(`{"model":"claude-opus-5-6"}`))
	req.Header.Set("X-Api-Key", "my-private-key")
	req.Header.Set("Cookie", "a=b")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	first, _ := br.ReadString('\n')
	if first != "data: one\n" {
		t.Fatalf("%q", first)
	}
	next <- true
	rest, _ := io.ReadAll(br)
	_, again := r.post("/anthropic/v1/messages", `{"model": "claude-opus-5-6"}`)
	if again != first+string(rest) {
		t.Fatalf("replay differs:\n%q\n%q", again, first+string(rest))
	}
	if r.hits.Load() != 1 {
		t.Fatal("the replay contacted the provider")
	}
	saved, _ := os.ReadFile(filepath.Join(r.dir, "default.tape.json"))
	if bytes.Contains(saved, []byte("my-private-key")) || !bytes.Contains(saved, []byte(`"costUsd": 0.0042`)) {
		t.Fatalf("unexpected tape: %s", saved)
	}
}

func TestReplayModeNeverCallsOut(t *testing.T) {
	r := setup(t, counter(), nil)
	path, done := r.session("a", Auto)
	r.post(path, `{"model":"m","messages":[{"content":"hello"}]}`)
	done(true)
	path, done = r.session("a", ReplayOnly)
	status, body := r.post(path, `{"model":"m","messages":[{"content":"goodbye"}]}`)
	if status != 422 || !strings.Contains(body, `messages[0].content: recorded \"hello\", received \"goodbye\"`) || r.hits.Load() != 1 {
		t.Fatalf("%d %s", status, body)
	}
	if sum := done(true); sum != (summary{Calls: 1, Unused: 1}) {
		t.Fatalf("%+v", sum)
	}
}

func TestRepeatedRequestsReplayInOrder(t *testing.T) {
	r := setup(t, counter(), nil)
	path, done := r.session("a", Record)
	r.post(path, `{}`)
	r.post(path, `{}`)
	done(true)
	path, _ = r.session("a", ReplayOnly)
	for _, want := range []string{"answer 1", "answer 2", "answer 2"} {
		if _, got := r.post(path, `{}`); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}

func TestFailedTestKeepsTheOldTape(t *testing.T) {
	r := setup(t, counter(), nil)
	path, done := r.session("a", Record)
	r.post(path, `{}`)
	done(true)
	path, done = r.session("a", Record)
	if _, got := r.post(path, `{}`); got != "answer 2" {
		t.Fatal("record mode replayed")
	}
	done(false)
	path, _ = r.session("a", ReplayOnly)
	if _, got := r.post(path, `{}`); got != "answer 1" {
		t.Fatalf("got %s", got)
	}
}

func TestErrorsThatAreNotTheAppsFaultAreNotRecorded(t *testing.T) {
	status := 529
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }, nil)
	for _, status = range []int{529, 429, 401} {
		if got, _ := r.post("/anthropic/v1/messages", `{}`); got != status {
			t.Fatalf("got %d", got)
		}
	}
	status = 400
	r.post("/anthropic/v1/messages", `{}`)
	r.post("/anthropic/v1/messages", `{}`)
	if r.hits.Load() != 4 {
		t.Fatalf("%d calls", r.hits.Load())
	}
}

func TestCutOffResponsesAreNotRecordedOrHidden(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "half")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}, nil)
	resp, err := http.Post(r.url+"/anthropic/v1/messages", "application/json", strings.NewReader(`{}`))
	if err == nil {
		_, err = io.ReadAll(resp.Body)
	}
	if err == nil {
		t.Fatal("the app was not told that the response is incomplete")
	}
	if list, _ := r.srv.Library.List(); len(list) != 0 {
		t.Fatal("a partial response was recorded")
	}
}

func TestSpendingLimitHoldsForCallsAtTheSameTime(t *testing.T) {
	// Each call may cost up to $0.02 or so, and does cost $0.02.
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(20 * time.Millisecond)
		fmt.Fprint(w, `{"usage":{"input_tokens":0,"output_tokens":1000}}`)
	}, func(c *Config) { c.Budget = meter.NewBudget(0.1); c.Mode = Pass })
	var wg sync.WaitGroup
	var refused atomic.Int64
	for range 30 {
		wg.Go(func() {
			if status, body := r.post("/anthropic/v1/messages", `{"model":"claude-opus-5-6","max_tokens":1000}`); status == 402 && strings.Contains(body, "spending_limit") {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	totals := r.srv.Budget.Totals()
	if totals.SpentUSD > 0.1 || totals.ReservedUSD > 1e-9 || r.hits.Load() != 4 || refused.Load() != 26 {
		t.Fatalf("%+v, %d calls, %d refused", totals, r.hits.Load(), refused.Load())
	}
}

func TestUnknownCostCountsAsTheWorstCase(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }, func(c *Config) { c.Budget = meter.NewBudget(1) })
	r.post("/anthropic/v1/messages", `{"model":"claude-opus-5-6","max_tokens":1000}`)
	if got := r.srv.Budget.Totals().SpentUSD; got < 0.02 {
		t.Fatalf("only $%f was counted", got)
	}
}

func TestPassModeNeverUsesTapes(t *testing.T) {
	r := setup(t, counter(), func(c *Config) { c.Mode = Pass })
	for _, want := range []string{"answer 1", "answer 2"} {
		if _, got := r.post("/anthropic/v1/messages", `{}`); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	if list, err := r.srv.Library.List(); err != nil || len(list) != 0 {
		t.Fatalf("pass mode wrote a tape: %+v %v", list, err)
	}
}

func TestCallsThatCostNothingPassTheLimit(t *testing.T) {
	r := setup(t, counter(), func(c *Config) { c.Budget = meter.NewBudget(0.000001) })
	if status, body := r.post("/anthropic/v1/messages/count_tokens", `{"model":"mystery"}`); status != 200 {
		t.Fatalf("counting tokens was refused: %d %s", status, body)
	}
	resp, err := http.Get(r.url + "/anthropic/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("a GET was refused: %d", resp.StatusCode)
	}
	if status, body := r.post("/anthropic/v1/messages", `{"model":"mystery","max_tokens":1}`); status != 402 || !strings.Contains(body, `the price of \"mystery\" is not known`) {
		t.Fatalf("%d %s", status, body)
	}
	if totals := r.srv.Budget.Totals(); totals.SpentUSD != 0 || totals.ReservedUSD != 0 || r.hits.Load() != 2 {
		t.Fatalf("%+v, %d calls", totals, r.hits.Load())
	}
}

func TestUnknownProvidersAreNamed(t *testing.T) {
	r := setup(t, counter(), nil)
	status, body := r.post("/gemini/v1/models/x:generate", `{}`)
	if status != 404 || !strings.Contains(body, `no provider called \"gemini\". It knows anthropic.`) || r.hits.Load() != 0 {
		t.Fatalf("%d %s", status, body)
	}
	path, _ := r.session("a", Auto)
	status, body = r.post(strings.Replace(path, "/anthropic/", "/gemini/", 1), `{}`)
	if status != 404 || !strings.Contains(body, "tapedeck_unknown_provider") {
		t.Fatalf("%d %s", status, body)
	}
	resp, err := http.Get(r.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if page, _ := io.ReadAll(resp.Body); string(page) != "UI" {
		t.Fatalf("the dashboard is gone: %s", page)
	}
}

func TestOtherWebsitesAreTurnedAway(t *testing.T) {
	r := setup(t, counter(), nil)
	try := func(host, origin string) int {
		req, _ := http.NewRequest("GET", r.url+"/_tapedeck/tapes", nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	host := strings.TrimPrefix(r.url, "http://")
	for _, c := range []struct {
		host, origin string
		want         int
	}{{host, "", 200}, {host, "http://" + host, 200}, {"evil.com", "", 403}, {"localhost.evil.com", "", 403}, {host, "https://evil.com", 403}, {host, "null", 403}} {
		if got := try(c.host, c.origin); got != c.want {
			t.Errorf("%+v: got %d", c, got)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/steal", 307) }, nil)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Post(r.url+"/anthropic/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestReplayCanKeepTheOriginalTiming(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 3 {
			fmt.Fprint(w, "data: x\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(60 * time.Millisecond)
		}
	}, func(c *Config) { c.Speed = 1 })
	r.post("/anthropic/v1/messages", `{}`)
	started := time.Now()
	r.post("/anthropic/v1/messages", `{}`)
	if took := time.Since(started); took < 100*time.Millisecond || took > 2*time.Second {
		t.Fatalf("replay took %s", took)
	}
}

func TestDashboardSeesPastAndNewCalls(t *testing.T) {
	r := setup(t, counter(), nil)
	r.post("/anthropic/v1/messages", `{"model":"first"}`)
	resp, err := http.Get(r.url + "/_tapedeck/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	read := func() string {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return data
			}
		}
		t.Fatal("stream ended")
		return ""
	}
	if past := read(); !strings.Contains(past, `"first"`) || !strings.Contains(past, `"done"`) {
		t.Fatal(past)
	}
	r.post("/anthropic/v1/messages", `{"model":"second"}`)
	if a, b := read(), read(); !strings.Contains(a, `"running"`) || !strings.Contains(b, `"done"`) {
		t.Fatal(a, b)
	}
}
