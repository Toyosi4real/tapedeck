package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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

	"github.com/Toyosi4real/tapedeck/proxy/internal/fault"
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

func TestAMissingRecordingSaysWhatTheTapeHolds(t *testing.T) {
	r := setup(t, counter(), nil)
	path, _ := r.session("mistyped", ReplayOnly)
	if status, body := r.post(path, `{"model":"m"}`); status != 422 || !strings.Contains(body, `Tape \"mistyped\" is empty: nothing has been recorded on it yet. Check the name`) {
		t.Fatalf("%d %s", status, body)
	}
	path, done := r.session("a", Auto)
	r.post(path, `{"model":"m"}`)
	r.post(path+"/count_tokens", `{"model":"m"}`)
	done(true)
	path, _ = r.session("a", ReplayOnly)
	other := strings.TrimSuffix(path, "/messages") + "/complete"
	if status, body := r.post(other, `{"model":"m"}`); status != 422 || !strings.Contains(body, `has no recording of POST /v1/complete. It only has POST /v1/messages, POST /v1/messages/count_tokens. Record it`) {
		t.Fatalf("%d %s", status, body)
	}
	if r.hits.Load() != 2 {
		t.Fatal("replay mode contacted the provider")
	}
}

func TestRecordModeReplacesADamagedTape(t *testing.T) {
	r := setup(t, counter(), nil)
	file := filepath.Join(r.dir, "a.tape.json")
	if err := os.WriteFile(file, []byte(`{"version":1,"calls":[`), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, body := r.post("/_tapedeck/sessions", `{"tape":"a","mode":"auto"}`); status != 400 || !strings.Contains(body, "damaged") {
		t.Fatalf("a damaged tape was opened for replay: %d %s", status, body)
	}
	if status, body := r.post("/_tapedeck/sessions", `{"tape":"../a","mode":"record"}`); status != 400 {
		t.Fatalf("record mode took a bad name: %d %s", status, body)
	}
	path, done := r.session("a", Record)
	r.post(path, `{"model":"m"}`)
	done(true)
	if fixed, err := tape.NewLibrary(r.dir).Load("a"); err != nil || len(fixed.Calls) != 1 {
		t.Fatalf("the tape was not replaced: %v", err)
	}
}

func TestEveryResponseSaysWhereItCameFrom(t *testing.T) {
	r := setup(t, counter(), nil)
	from := func(path string) string {
		t.Helper()
		resp, err := http.Post(r.url+path, "application/json", strings.NewReader(`{"model":"m"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Header.Get("X-Tapedeck")
	}
	path, done := r.session("a", Auto)
	if got := []string{from(path), from(path)}; got[0] != "live" || got[1] != "replay" {
		t.Fatalf("%v", got)
	}
	done(true)
	path, _ = r.session("a", ReplayOnly)
	if got := from(path + "/other"); got != "refused" {
		t.Fatalf("a call with no recording said %q", got)
	}
	path, _, _ = r.rehearse("a", `"outage"`)
	if got := from(path); got != "fault" || r.hits.Load() != 1 {
		t.Fatalf("an injected fault said %q", got)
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

func TestTestsThatShareATapeCanRecordItTogether(t *testing.T) {
	r := setup(t, counter(), nil)
	// Left over from an earlier run, and no longer asked for by any test.
	path, done := r.session("shared", Auto)
	r.post(path, `{"q":"stale"}`)
	done(true)
	for _, q := range []string{"one", "two", "one"} {
		path, done = r.session("shared", Record)
		r.post(path, fmt.Sprintf(`{"q":%q}`, q))
		done(true)
	}
	path, done = r.session("shared", ReplayOnly)
	// The second test's recording must not wipe the first's, and recording "one" again replaces its answer.
	for q, want := range map[string]string{"two": "answer 3", "one": "answer 4"} {
		if status, got := r.post(path, fmt.Sprintf(`{"q":%q}`, q)); status != 200 || got != want {
			t.Fatalf("%s: got %d %s, want %s", q, status, got, want)
		}
	}
	if status, _ := r.post(path, `{"q":"stale"}`); status != 422 {
		t.Fatal("recording did not replace what was on the tape before")
	}
	if sum := done(true); sum != (summary{Calls: 2}) {
		t.Fatalf("%+v", sum)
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
	for _, path := range []string{"/anthropic/v1/messages/count_tokens", "/anthropic/v1/messages/count_tokens?beta=true"} {
		if status, body := r.post(path, `{"model":"mystery"}`); status != 200 {
			t.Fatalf("counting tokens was refused at %s: %d %s", path, status, body)
		}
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
	if totals := r.srv.Budget.Totals(); totals.SpentUSD != 0 || totals.ReservedUSD != 0 || r.hits.Load() != 3 {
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
	if status != 404 || !strings.Contains(body, "tapedeck_unknown_provider") || !strings.Contains(body, `It knows anthropic. Add others with --upstream`) {
		t.Fatalf("%d %s", status, body)
	}
	read := func(path string) (int, string) {
		resp, err := http.Get(r.url + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		page, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(page)
	}
	// An app that only reads, such as one that lists models, is told the same.
	if status, body := read("/gemini/v1/models"); status != 404 || !strings.Contains(body, `no provider called \"gemini\". It knows anthropic.`) {
		t.Fatalf("%d %s", status, body)
	}
	for _, path := range []string{"/", "/index.html"} {
		if _, page := read(path); page != "UI" {
			t.Fatalf("the dashboard is gone from %s: %s", path, page)
		}
	}
}

func TestASlashInsideANameReachesTheProviderAsItWasSent(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.EscapedPath()) }, func(c *Config) {
		c.Upstreams["based"] = c.Upstreams["anthropic"].JoinPath("api/")
	})
	session, _ := r.session("a", Auto)
	session = strings.TrimSuffix(session, "/v1/messages")
	for path, want := range map[string]string{
		"/anthropic/v1/models/org%2Fmodel": "/v1/models/org%2Fmodel",
		"/anthropic/v1/models/org/model":   "/v1/models/org/model",
		session + "/v1/models/org%2Fmodel": "/v1/models/org%2Fmodel",
		"/based/v1/models/a%2Fb%20c:gen":   "/api/v1/models/a%2Fb%20c:gen",
		"/based/v1/files/":                 "/api/v1/files/",
		"/based//v1///list":                "/api/v1/list",
		"/based//v1/get/https:%2F%2Fa":     "/api/v1/get/https:%2F%2Fa",
	} {
		for range 2 { // live, then from the tape
			if _, got := r.post(path, `{}`); got != want {
				t.Errorf("%s reached the provider as %s, want %s", path, got, want)
			}
		}
	}
	if r.hits.Load() != 7 {
		t.Fatalf("%d calls reached the provider, want 5", r.hits.Load())
	}
}

func TestAProviderThatIsDownDoesNotPutTheKeyInTheMessage(t *testing.T) {
	r := setup(t, counter(), func(c *Config) { c.Upstreams["down"] = &url.URL{Scheme: "http", Host: "127.0.0.1:1"} })
	status, body := r.post("/down/v1/models/x:generate?key=AIzaSyA-my-private-key", `{}`)
	if status != 502 || !strings.Contains(body, "Tapedeck could not reach down: ") || !strings.Contains(body, "127.0.0.1:1") || strings.Contains(body, "my-private-key") {
		t.Fatalf("%d %s", status, body)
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

func TestATapeThatDoesNotExistIsNotShownAsAnEmptyOne(t *testing.T) {
	r := setup(t, counter(), nil)
	r.post("/anthropic/v1/messages", `{}`)
	for path, want := range map[string]struct {
		status int
		body   string
	}{
		"default":    {200, `"calls":[{`},
		"mistyped":   {404, `There is no tape called \"mistyped\"`},
		"a%2F..%2Fb": {400, "a tape name may only use"},
	} {
		resp, err := http.Get(r.url + "/_tapedeck/tapes/" + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want.status || !strings.Contains(string(body), want.body) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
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

// rehearse opens a replay session with faults. It returns the path to call, a function that
// reports how the app has coped so far, and one that ends the session.
func (r *rig) rehearse(name, faults string) (string, func() Resilience, func() summary) {
	r.t.Helper()
	status, body := r.post("/_tapedeck/sessions", fmt.Sprintf(`{"tape":%q,"mode":"replay","faults":%s}`, name, faults))
	var s struct {
		ID   string
		URLs map[string]string
	}
	if json.Unmarshal([]byte(body), &s) != nil || status != 201 {
		r.t.Fatalf("%d %s", status, body)
	}
	report := func() Resilience {
		r.t.Helper()
		resp, err := http.Get(r.url + "/_tapedeck/sessions/" + s.ID + "/faults")
		if err != nil {
			r.t.Fatal(err)
		}
		defer resp.Body.Close()
		var out Resilience
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
			r.t.Fatal(resp.StatusCode, err)
		}
		return out
	}
	return strings.TrimPrefix(s.URLs["anthropic"], r.url) + "/v1/messages", report, func() summary {
		r.t.Helper()
		status, body := r.post("/_tapedeck/sessions/"+s.ID+"/finish", `{"ok":true}`)
		var sum summary
		if json.Unmarshal([]byte(body), &sum) != nil || status != 200 {
			r.t.Fatalf("%d %s", status, body)
		}
		return sum
	}
}

// recorded makes a tape with one answer for each body, and returns the rig that holds it.
func recorded(t *testing.T, provider http.HandlerFunc, bodies ...string) *rig {
	t.Helper()
	r := setup(t, provider, nil)
	path, done := r.session("a", Record)
	for _, body := range bodies {
		r.post(path, body)
	}
	done(true)
	return r
}

func sse(pieces int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range pieces {
			fmt.Fprintf(w, "data: piece %d\n\n", i+1)
			w.(http.Flusher).Flush()
			time.Sleep(3 * time.Millisecond)
		}
	}
}

func (r *rig) entries() []Entry {
	past, _, stop := r.srv.feed.subscribe()
	stop()
	return past
}

func TestARateLimitIsInjectedThenTheCallGetsThrough(t *testing.T) {
	r := recorded(t, counter(), `{"model":"claude-sonnet-5-6"}`, `{"model":"other"}`)
	path, report, done := r.rehearse("a", `"rate-limit"`)
	for attempt, want := range []int{429, 429, 200} {
		req, _ := http.NewRequest("POST", r.url+path, strings.NewReader(`{"model":"claude-sonnet-5-6"}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("attempt %d: got %d %s", attempt+1, resp.StatusCode, body)
		}
		if want == 429 && (resp.Header.Get("Retry-After") != "1" || resp.Header.Get("X-Tapedeck") != "fault" || resp.Header.Get("X-Should-Retry") != "" || !strings.Contains(string(body), `"type":"rate_limit_error"`) || !strings.Contains(string(body), `"request_id":"`+resp.Header.Get("Request-Id")+`"`)) {
			t.Fatalf("not what Anthropic sends: %v %s", resp.Header, body)
		}
		if want == 200 && string(body) != "answer 1" {
			t.Fatalf("got %s", body)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if status, body := r.post(path, `{"model":"other"}`); status != 200 || body != "answer 2" {
		t.Fatalf("the second call should be left alone: %d %s", status, body)
	}
	got := report()
	if got.Scenario != "rate-limit" || got.Calls != 2 || got.Injected != 2 || got.Recovered != 1 || got.Retries != 2 || got.GaveUp != 0 || got.WaitedMs < 25 || got.Finished {
		t.Fatalf("%+v", got)
	}
	call := got.Faulted[0]
	if call.Call != 1 || call.Outcome != "recovered" || len(call.Attempts) != 3 || call.Attempts[0].HTTP != 429 || call.Attempts[2].HTTP != 200 || call.Attempts[2].Fault != "" || *call.Attempts[1].WaitedMs < 10 {
		t.Fatalf("%+v", call)
	}
	sum := done()
	if sum.Unused != 0 || sum.Faults == nil || sum.Faults.Recovered != 1 || !sum.Faults.Finished {
		t.Fatalf("%+v", sum)
	}
	entries := r.entries()
	first, last := entries[len(entries)-4], entries[len(entries)-2]
	if first.Fault == nil || first.Fault.Kind != "rate_limit" || first.Fault.Next != "retried" || first.Fault.Note != "rate limited, Retry-After 1 s" || first.HTTP != 429 || first.Source != Replay || first.CostUSD != nil {
		t.Fatalf("%+v %+v", first, first.Fault)
	}
	if last.Fault == nil || last.Fault.Kind != "" || last.Fault.Attempt != 3 || last.Fault.WaitedMs == nil || entries[len(entries)-1].Fault != nil {
		t.Fatalf("%+v %+v", last, last.Fault)
	}
	if call.Attempts[0].ID != first.ID || r.hits.Load() != 2 {
		t.Fatalf("attempt %d is not entry %d, or the provider was called: %d", call.Attempts[0].ID, first.ID, r.hits.Load())
	}
}

func TestAnAppThatStopsTryingIsReportedAsGivingUp(t *testing.T) {
	r := recorded(t, counter(), `{}`)
	path, report, done := r.rehearse("a", `{"scenario":"outage","seed":3}`)
	for range 3 {
		if status, body := r.post(path, `{}`); status != 500 || !strings.Contains(body, `"api_error"`) {
			t.Fatalf("%d %s", status, body)
		}
	}
	if got := report(); got.Pending != 1 || got.GaveUp != 0 || got.Seed != 3 {
		t.Fatalf("%+v", got)
	}
	sum := done()
	if sum.Faults.GaveUp != 1 || sum.Faults.Injected != 3 || sum.Faults.Retries != 2 || sum.Faults.Faulted[0].Outcome != "gave_up" || sum.Unused != 1 {
		t.Fatalf("%+v %+v", sum, sum.Faults)
	}
	entries := r.entries()
	if last := entries[len(entries)-1]; last.Fault.Next != "gave_up" || entries[len(entries)-2].Fault.Next != "retried" {
		t.Fatalf("%+v", last.Fault)
	}
	if r.hits.Load() != 1 {
		t.Fatal("an injected fault reached the provider")
	}
}

func TestOpenAIGetsOpenAIErrors(t *testing.T) {
	r := setup(t, counter(), func(c *Config) { c.Upstreams["openai"] = c.Upstreams["anthropic"] })
	const chat = "/openai/v1/chat/completions"
	r.post(chat, `{"model":"gpt-x"}`)
	r.post(chat, `{"model":"gpt-y"}`)
	r.srv.fallback.faults = newRehearsal(mustPlan(t, `{"rules":[{"call":1,"fault":"rate_limit","retryAfter":2},{"call":2,"fault":"overloaded"}]}`), "run", "default")
	req, _ := http.NewRequest("POST", r.url+chat, strings.NewReader(`{"model":"gpt-x"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "2" || resp.Header.Get("Retry-After-Ms") != "2000" || resp.Header.Get("X-Request-Id") == "" || resp.Header.Get("Request-Id") != "" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if !strings.Contains(string(body), `"code":"rate_limit_exceeded"`) || !strings.Contains(string(body), "Rate limit reached for gpt-x") || strings.Contains(string(body), `"request_id"`) {
		t.Fatalf("%s", body)
	}
	if status, _ := r.post(chat, `{"model":"gpt-x"}`); status != 200 {
		t.Fatalf("the retry got %d", status)
	}
	if status, body := r.post(chat, `{"model":"gpt-y"}`); status != 503 || !strings.Contains(body, `"type":"server_error"`) {
		t.Fatalf("%d %s", status, body)
	}
}

func mustPlan(t *testing.T, raw string) *fault.Plan {
	t.Helper()
	plan, err := fault.Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestAStreamIsCutInTheMiddleAndTheRetryGetsAllOfIt(t *testing.T) {
	r := recorded(t, sse(8), `{"stream":true}`)
	read := func(path string) (string, error) {
		resp, err := http.Post(r.url+path, "application/json", strings.NewReader(`{"stream":true}`))
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("got %d", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		return string(body), err
	}
	whole := ""
	for i := range 8 {
		whole += fmt.Sprintf("data: piece %d\n\n", i+1)
	}
	for _, c := range []struct {
		faults string
		want   int
	}{{`{"scenario":"cut-stream","seed":5}`, -1}, {`{"scenario":"cut-stream","seed":5}`, -1}, {`{"rules":[{"fault":"cut","after":3}]}`, 3}} {
		path, report, _ := r.rehearse("a", c.faults)
		half, err := read(path)
		if err == nil {
			t.Fatal("the app was not told that the stream broke off")
		}
		got := strings.Count(half, "data: ")
		if got < 1 || got > 7 || !strings.HasPrefix(whole, half) || (c.want >= 0 && got != c.want) {
			t.Fatalf("cut after %d pieces: %q", got, half)
		}
		if again, err := read(path); err != nil || again != whole {
			t.Fatalf("the retry got %q, %v", again, err)
		}
		call := report().Faulted[0]
		if call.Outcome != "recovered" || call.Attempts[0].Note != fmt.Sprintf("connection cut after %d of 8 pieces", got) {
			t.Fatalf("%+v", call)
		}
		if c.want < 0 && got != 4 {
			t.Fatalf("seed 5 used to cut after 4 pieces and now cuts after %d", got)
		}
	}
	if r.hits.Load() != 1 {
		t.Fatal("a rehearsal reached the provider")
	}
}

func TestAResponseInOnePieceIsCutInside(t *testing.T) {
	r := recorded(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"content":"a whole answer"}`) }, `{}`)
	path, _, _ := r.rehearse("a", `"cut-stream"`)
	resp, err := http.Post(r.url+path, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err == nil || string(body) != `{"content":"a ` {
		t.Fatalf("%q %v", body, err)
	}
}

func TestSlowAndSilentResponses(t *testing.T) {
	r := recorded(t, sse(6), `{}`)
	for _, faults := range []string{`{"scenario":"slow-start","delayMs":120}`, `{"scenario":"stalled-stream","delayMs":120}`} {
		path, _, done := r.rehearse("a", faults)
		started := time.Now()
		resp, err := http.Post(r.url+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		first := time.Since(started)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if took := time.Since(started); err != nil || strings.Count(string(body), "data: ") != 6 || took < 120*time.Millisecond {
			t.Fatalf("%s: %q after %s, %v", faults, body, took, err)
		}
		if slow := strings.Contains(faults, "slow"); slow != (first >= 120*time.Millisecond) {
			t.Fatalf("%s: the first byte came after %s", faults, first)
		}
		got := done().Faults
		if got.Waited != 1 || got.Injected != 1 || got.Retries != 0 || got.Faulted[0].Outcome != "waited" {
			t.Fatalf("%s: %+v", faults, got)
		}
	}

	// An app with its own time limit hangs up, tries again and gets the answer.
	path, _, done := r.rehearse("a", `{"scenario":"stalled-stream","delayMs":5000}`)
	impatient := http.Client{Timeout: 80 * time.Millisecond}
	resp, err := impatient.Post(r.url+path, "application/json", strings.NewReader(`{}`))
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("the stream did not go silent")
	}
	for range 100 { // the proxy notices a little after the app has gone
		if e := r.entries(); e[len(e)-1].Status == Failed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, body := r.post(path, `{}`); status != 200 || strings.Count(body, "data: ") != 6 {
		t.Fatalf("%d %s", status, body)
	}
	got := done().Faults
	if got.Recovered != 1 || got.Faulted[0].Attempts[0].LeftMs == nil || *got.Faulted[0].Attempts[0].LeftMs < 70 {
		t.Fatalf("%+v", got)
	}
	entries := r.entries()
	if hung := entries[len(entries)-2]; hung.Status != Failed || hung.Fault.LeftMs == nil || hung.Fault.Next != "retried" {
		t.Fatalf("%+v %+v", hung, hung.Fault)
	}
}

func TestTheSameSeedReplaysTheSameBadDay(t *testing.T) {
	bodies := make([]string, 12)
	for i := range bodies {
		bodies[i] = fmt.Sprintf(`{"n":%d}`, i)
	}
	r := recorded(t, sse(4), bodies...)
	day := func(faults string) (string, summary) {
		path, _, done := r.rehearse("a", faults)
		var log strings.Builder
		for _, body := range bodies {
			for attempt := 0; attempt < 4; attempt++ {
				resp, err := http.Post(r.url+path, "application/json", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				text, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				fmt.Fprintf(&log, "%s %d %d %v\n", body, resp.StatusCode, len(text), err != nil)
				if resp.StatusCode == 200 && err == nil {
					break
				}
			}
		}
		return log.String(), done()
	}
	first, sum := day(`{"scenario":"bad-day","seed":11,"delayMs":1}`)
	again, _ := day(`{"scenario":"bad-day","seed":11,"delayMs":1}`)
	other, _ := day(`{"scenario":"bad-day","seed":12,"delayMs":1}`)
	if first != again {
		t.Fatalf("one seed, two days:\n%s\n%s", first, again)
	}
	if first == other {
		t.Fatal("two seeds gave the same day")
	}
	if f := sum.Faults; f.Calls != 12 || f.Injected == 0 || f.GaveUp != 0 || f.Recovered+f.Waited != len(f.Faulted) || sum.Unused != 0 {
		t.Fatalf("%+v", f)
	}
	if r.hits.Load() != 12 {
		t.Fatal("a rehearsal reached the provider")
	}
}

func TestFaultsNeverTouchCallsThatAreNotOnTheTape(t *testing.T) {
	r := setup(t, counter(), nil)
	status, body := r.post("/_tapedeck/sessions", `{"tape":"new","mode":"auto","faults":"outage"}`)
	var s struct {
		ID     string
		URLs   map[string]string
		Faults struct {
			Scenario string
			Seed     int64
		}
	}
	if json.Unmarshal([]byte(body), &s) != nil || status != 201 || s.Faults.Scenario != "outage" || s.Faults.Seed < 1 {
		t.Fatalf("%d %s", status, body)
	}
	path := strings.TrimPrefix(s.URLs["anthropic"], r.url) + "/v1/messages"
	if status, body := r.post(path, `{}`); status != 200 || body != "answer 1" {
		t.Fatalf("a call that had to be recorded got a fault: %d %s", status, body)
	}
	if status, _ := r.post(path, `{}`); status != 500 || r.hits.Load() != 1 {
		t.Fatalf("now that it is on the tape it should fail without a call: %d, %d calls", status, r.hits.Load())
	}
}

func TestFaultsForAppsWithoutASession(t *testing.T) {
	plan := mustPlan(t, `{"scenario":"overloaded","seed":4}`)
	r := setup(t, counter(), func(c *Config) { c.Faults = plan })
	r.post("/anthropic/v1/messages", `{}`)
	for _, want := range []int{529, 529, 200} {
		if status, _ := r.post("/anthropic/v1/messages", `{}`); status != want {
			t.Fatalf("got %d, want %d", status, want)
		}
	}
	resp, err := http.Get(r.url + "/_tapedeck/rehearsals")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var runs []Resilience
	if json.NewDecoder(resp.Body).Decode(&runs) != nil || len(runs) != 1 || runs[0].Tape != "default" || runs[0].Recovered != 1 || runs[0].Seed != 4 {
		t.Fatalf("%+v", runs)
	}
}

func TestFaultMistakesAreRefusedWhenTheSessionOpens(t *testing.T) {
	r := setup(t, counter(), nil)
	for faults, want := range map[string]string{`"rate-limits"`: "unknown fault scenario", `{"rules":[{"fault":"cut","times":"twice"}]}`: "fault rule 1: times must be 1 or more"} {
		if status, body := r.post("/_tapedeck/sessions", `{"tape":"a","mode":"replay","faults":`+faults+`}`); status != 400 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", faults, status, body)
		}
	}
	path, done := r.session("a", Auto)
	_ = path
	if sum := done(true); sum.Faults != nil {
		t.Fatal("a session without faults reported some")
	}
}

func TestPassModeDoesNotReadTheTape(t *testing.T) {
	r := setup(t, counter(), nil)
	path, done := r.session("a", Auto)
	r.post(path, `{"model":"m"}`)
	done(true)
	path, done = r.session("a", Pass)
	r.post(path, `{"model":"m"}`)
	// Nothing was replayed, so nothing on the tape was left unused either.
	if sum := done(true); sum != (summary{}) {
		t.Fatalf("%+v", sum)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "broken.tape.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	path, _ = r.session("broken", Pass)
	if status, got := r.post(path, `{"model":"m"}`); status != 200 || got != "answer 3" {
		t.Fatalf("%d %s", status, got)
	}
}

func TestTidyingUpPassesTheSpendingLimit(t *testing.T) {
	r := setup(t, counter(), func(c *Config) { c.Budget = meter.NewBudget(0.000001) })
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"DELETE", "/anthropic/v1/files/file_1", 200},
		{"HEAD", "/anthropic/v1/models", 200},
		{"POST", "/anthropic/v1/responses/input_tokens", 200},
		{"POST", "/anthropic/v1/responses", 402},
	} {
		req, _ := http.NewRequest(c.method, r.url+c.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s got %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}
}

func TestABaseAddressMayEndInASlash(t *testing.T) {
	r := setup(t, counter(), nil)
	app := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := app.Post(r.url+"/anthropic//v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestARequestThatCannotBeReadIsExplained(t *testing.T) {
	r := setup(t, counter(), nil)
	r.srv.maxBody = 2 << 20
	if status, body := r.post("/anthropic/v1/messages", strings.Repeat("x", 2<<20+1)); status != 413 || !strings.Contains(body, "takes requests of up to 2 MB, and this one is larger") {
		t.Fatalf("%d %s", status, body)
	}
	// One that breaks off is not too large.
	conn, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "POST /anthropic/v1/messages HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked\r\n\r\nnot a size\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != 400 || r.hits.Load() != 0 {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()
}

func TestARefusedHostOrWebsiteIsToldWhy(t *testing.T) {
	r := setup(t, counter(), nil)
	for _, c := range []struct{ host, origin, want string }{
		{"host.docker.internal:4141", "", `only answers to localhost and 127.0.0.1, not to \"host.docker.internal\"`},
		{"localhost:4141", "http://localhost:3000", `takes no calls from web pages, and this one came from \"http://localhost:3000\"`},
	} {
		req, _ := http.NewRequest("POST", r.url+"/anthropic/v1/messages", strings.NewReader(`{}`))
		req.Host = c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 403 || !strings.Contains(string(body), c.want) || resp.Header.Get("X-Tapedeck") != "refused" {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
	}
}

func TestRedirectsReachTheAppButNotTheTape(t *testing.T) {
	r := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://files.example.com/1")
		w.WriteHeader(302)
	}, nil)
	app := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for range 2 { // from a tape, the second would lead nowhere
		resp, err := app.Get(r.url + "/anthropic/v1/files/1/content")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 302 || resp.Header.Get("Location") != "https://files.example.com/1" {
			t.Fatalf("%d %v", resp.StatusCode, resp.Header)
		}
	}
}

func TestAnOpenDashboardDoesNotHoldUpTheEnd(t *testing.T) {
	r := setup(t, counter(), nil)
	front := &http.Server{Handler: r.srv}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = front.Serve(listener) }()
	resp, err := http.Get("http://" + listener.Addr().String() + "/_tapedeck/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r.srv.EndEvents()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := front.Shutdown(ctx); err != nil {
		t.Fatalf("the dashboard kept the server waiting: %v", err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("the events broke off: %v", err)
	}
}
