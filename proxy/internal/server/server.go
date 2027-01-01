// Package server is the HTTP side of Tapedeck: the proxy itself, its control API and the dashboard.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/fault"
	"github.com/Toyosi4real/tapedeck/proxy/internal/meter"
	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

const defaultMaxBody = 64 << 20

type Config struct {
	Library *tape.Library
	Matcher tape.Matcher
	Prices  meter.Prices
	Budget  *meter.Budget
	// Upstreams maps a provider's name to its address.
	Upstreams map[string]*url.URL
	// Mode and Tape are used by apps that do not open a session.
	Mode Mode
	Tape string
	// Speed is how fast streams are replayed: 1 is as recorded, 0 is without waiting.
	Speed float64
	// Faults makes replayed calls misbehave for apps that do not open a session.
	Faults *fault.Plan
	UI     fs.FS
}

type Server struct {
	Config
	maxBody  int64
	client   *http.Client
	feed     *feed
	fallback *session
	mu       sync.Mutex
	sessions map[string]*session
	// rehearsals are the runs that had faults, oldest first, kept after their sessions end.
	rehearsals []*rehearsal
	mux        *http.ServeMux
}

const keepRehearsals = 100

func New(c Config) (*Server, error) {
	fallback, err := newSession(c.Tape, c.Mode, c.Library, c.Faults)
	if err != nil {
		return nil, err
	}
	s := &Server{Config: c, maxBody: defaultMaxBody, feed: newFeed(), fallback: fallback, sessions: map[string]*session{}, mux: http.NewServeMux()}
	s.follow(fallback)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 64
	s.client = &http.Client{
		Transport: transport,
		// Following a redirect could hand the caller's API key to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s.mux.HandleFunc("GET /_tapedeck/state", s.state)
	s.mux.HandleFunc("GET /_tapedeck/events", s.events)
	s.mux.HandleFunc("GET /_tapedeck/calls/{id}", s.call)
	s.mux.HandleFunc("GET /_tapedeck/tapes", s.tapes)
	s.mux.HandleFunc("GET /_tapedeck/tapes/{name...}", s.tape)
	s.mux.HandleFunc("POST /_tapedeck/sessions", s.open)
	s.mux.HandleFunc("POST /_tapedeck/sessions/{id}/finish", s.finish)
	s.mux.HandleFunc("GET /_tapedeck/sessions/{id}/faults", s.faults)
	s.mux.HandleFunc("GET /_tapedeck/rehearsals", s.listRehearsals)
	s.mux.HandleFunc("/s/{session}/{provider}/{path...}", s.proxySession)
	files := http.FileServerFS(c.UI)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Only the dashboard is read from here. Anything else is an app whose base address names a
		// provider this proxy was not given, and "404 page not found" would not tell it so. An app
		// can also read, as when it lists models, so a path that is no file of the dashboard counts too.
		file := strings.TrimPrefix(r.URL.Path, "/")
		_, missing := fs.Stat(c.UI, file)
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || (file != "" && missing != nil) {
			name, _, _ := strings.Cut(file, "/")
			s.unknownProvider(w, name)
			return
		}
		files.ServeHTTP(w, r)
	})
	for name := range c.Upstreams {
		s.mux.HandleFunc("/"+name+"/{path...}", func(w http.ResponseWriter, r *http.Request) {
			s.proxy(w, r, s.fallback, name)
		})
	}
	return s, nil
}

// EndEvents lets go of the open dashboards, which would otherwise hold up a server that waits for
// its connections to end.
func (s *Server) EndEvents() { s.feed.close() }

// Close saves a recording made without a session.
func (s *Server) Close() error {
	_, err := s.fallback.finish(true, s.Library)
	return err
}

var doubleSlash = regexp.MustCompile(`//+`)

// ServeHTTP turns away other websites. Checking Host stops DNS rebinding, and checking Origin
// stops a page from reading tapes or sending calls through a visitor's proxy.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	origin := r.Header.Get("Origin")
	// Both say why, because an app in a container or a browser meets them too and cannot guess.
	if host != "localhost" && host != "127.0.0.1" {
		refuse(w, http.StatusForbidden, "forbidden_host", fmt.Sprintf("Tapedeck only answers to localhost and 127.0.0.1, not to %q. Use one of those in the base address", host))
		return
	}
	if origin != "" && origin != "http://"+r.Host {
		refuse(w, http.StatusForbidden, "forbidden_origin", fmt.Sprintf("Tapedeck takes no calls from web pages, and this one came from %q. Make the call from your server", origin))
		return
	}
	// A base address that ends in a slash makes paths with two, which the router would answer with a
	// redirect. Not every app follows one with its request still whole.
	if path := r.URL.EscapedPath(); strings.Contains(path, "//") {
		address := *r.URL
		address.RawPath = doubleSlash.ReplaceAllString(path, "/")
		address.Path, _ = url.PathUnescape(address.RawPath)
		r = r.WithContext(r.Context())
		r.URL = &address
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !strings.HasPrefix(r.URL.Path, "/s/") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; font-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) unknownProvider(w http.ResponseWriter, name string) {
	refuse(w, http.StatusNotFound, "unknown_provider", fmt.Sprintf("Tapedeck has no provider called %q. It knows %s. Add others with --upstream", name, strings.Join(s.providers(), ", ")))
}

func (s *Server) proxySession(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ses := s.sessions[r.PathValue("session")]
	s.mu.Unlock()
	if ses == nil {
		refuse(w, http.StatusNotFound, "unknown_session", "This Tapedeck session does not exist or has finished")
		return
	}
	provider := r.PathValue("provider")
	if s.Upstreams[provider] == nil {
		s.unknownProvider(w, provider)
		return
	}
	s.proxy(w, r, ses, provider)
}

func (s *Server) proxy(w http.ResponseWriter, r *http.Request, ses *session, provider string) {
	started := time.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		refuse(w, http.StatusRequestEntityTooLarge, "request_too_large", fmt.Sprintf("Tapedeck takes requests of up to %d MB, and this one is larger", large.Limit>>20))
		return
	}
	if err != nil {
		refuse(w, http.StatusBadRequest, "bad_request", "Tapedeck could not read the request: "+err.Error())
		return
	}
	req, key := s.Matcher.Prepare(r.Method, readable(sentPath(r, provider)), r.URL.RawQuery, body)
	var hint struct{ Model string }
	_ = json.Unmarshal(body, &hint)
	d := &detail{Request: req, Entry: Entry{At: started, Tape: ses.tape, Provider: provider, Path: req.Path, Model: hint.Model, Source: Live, Status: Running}}

	if ses.mode == Auto || ses.mode == ReplayOnly {
		// Faults only ever go to calls that are on the tape, so a rehearsal cannot reach a provider.
		var st *step
		if ses.faults != nil && ses.find(key, s.Matcher, false) != nil {
			st = ses.faults.begin(key, started)
		}
		if st != nil && st.fault != nil && st.fault.Kind.Refuses() {
			d.Source = Replay
			s.inject(w, ses, d, st, started)
			return
		}
		// A cut-off answer is not used up: the retry gets the same one.
		if found := ses.find(key, s.Matcher, st == nil || st.fault == nil || st.fault.Kind != fault.Cut); found != nil {
			d.Source, d.Usage, d.CostUSD = Replay, found.Usage, found.CostUSD
			s.replay(w, r, ses, d, found, st, started)
			return
		}
	}
	block := func(status int, kind, message string) {
		d.Status, d.HTTP, d.Error = Blocked, status, message
		s.feed.add(d)
		refuse(w, status, kind, message)
	}
	if ses.mode == ReplayOnly {
		block(http.StatusUnprocessableEntity, "no_recording", s.explain(ses, req))
		return
	}
	var reserved float64
	if s.Budget.Limited() && !free(r) {
		if reserved, err = s.Prices.WorstCase(hint.Model, body); err == nil {
			err = s.Budget.Reserve(reserved)
		}
		if err != nil {
			block(http.StatusPaymentRequired, "spending_limit", "Tapedeck stopped this call: "+err.Error())
			return
		}
	}
	s.feed.add(d)
	s.forward(w, r, ses, d, key, body, reserved, started)
}

// free reports whether a call costs nothing whatever its size: reading, deleting a file that was
// uploaded, and counting tokens, which OpenAI does at /responses/input_tokens. Counting tokens is asked about by the
// path alone: the beta version of it ends in ?beta=true.
func free(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodDelete:
		return true
	}
	return strings.HasSuffix(r.URL.Path, "/count_tokens") || strings.HasSuffix(r.URL.Path, "/responses/input_tokens")
}

// sentPath is the part of the address that belongs to the provider, with its escapes as the app sent them.
func sentPath(r *http.Request, provider string) string {
	path := r.URL.EscapedPath()
	if ses := r.PathValue("session"); ses != "" {
		path = strings.TrimPrefix(path, "/s/"+ses)
	}
	return strings.TrimPrefix(path, "/"+provider)
}

// readable decodes a path for the tape, except for slashes inside a name: without them two
// different addresses would share a recording.
func readable(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if plain, err := url.PathUnescape(part); err == nil {
			parts[i] = strings.ReplaceAll(plain, "/", "%2F")
		}
	}
	return strings.Join(parts, "/")
}

func (s *Server) explain(ses *session, req tape.Request) string {
	const record = " Record it by running once in auto or record mode."
	asked := req.Method + " " + req.Path
	others := ses.recorded(asked)
	if others == nil {
		// Most often the name is mistyped, or the tape was never committed.
		return fmt.Sprintf("Tape %q is empty: nothing has been recorded on it yet. Check the name, or record it by running once in auto or record mode.", ses.tape)
	}
	msg := fmt.Sprintf("Tape %q has no recording of this request.", ses.tape) + record
	if len(others) > 0 {
		if len(others) > 4 {
			others = append(others[:4], fmt.Sprintf("%d more", len(others)-4))
		}
		return fmt.Sprintf("Tape %q has no recording of %s. It only has %s.", ses.tape, asked, strings.Join(others, ", ")) + record
	}
	diffs := ses.closest(req, s.Matcher)
	if len(diffs) == 0 {
		return msg
	}
	msg += " The closest recording differs in:"
	for i, d := range diffs {
		if i == 6 {
			msg += fmt.Sprintf("\n  and %d more", len(diffs)-i)
			break
		}
		msg += fmt.Sprintf("\n  %s: recorded %s, received %s", d.Path, d.Recorded, d.Received)
	}
	return msg
}

// list puts an attempt of a rehearsed call in the dashboard, and tells the attempt before it
// that the app came back.
func (s *Server) list(ses *session, d *detail, st *step, note string) {
	if st == nil {
		s.feed.add(d)
		return
	}
	d.Fault = &FaultNote{Call: st.call.n, Attempt: st.attempt, Note: note, WaitedMs: st.waited}
	if st.fault != nil {
		d.Fault.Kind = st.fault.Kind
	}
	s.feed.add(d)
	ses.faults.listed(st, d, note)
	if st.before != nil {
		s.feed.change(st.before, func(d *detail) { d.note(func(n *FaultNote) { n.Next, n.NextAfterMs = nextRetried, st.waited }) })
	}
}

// inject answers with the error the provider would send. Nothing is sent to the provider.
func (s *Server) inject(w http.ResponseWriter, ses *session, d *detail, st *step, started time.Time) {
	reply := st.fault.Refusal(fault.FlavourOf(d.Provider, d.Path), d.Model, st.attempt, started)
	note := map[fault.Kind]string{fault.RateLimit: fmt.Sprintf("rate limited, Retry-After %d s", st.fault.RetryAfter), fault.Overloaded: "overloaded", fault.ServerError: "server error"}[st.fault.Kind]
	s.list(ses, d, st, note)
	for name, value := range reply.Header {
		w.Header().Set(name, value)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Tapedeck", "fault")
	w.WriteHeader(reply.Status)
	_, _ = w.Write(reply.Body)
	ses.faults.end(st, reply.Status, false, nil, time.Now())
	s.feed.change(d, func(d *detail) {
		d.Status, d.HTTP, d.DurationMs = Done, reply.Status, time.Since(started).Milliseconds()
		d.Response = tape.Response{Status: reply.Status, ContentType: "application/json", Chunks: []tape.Chunk{{Text: string(reply.Body)}}}
	})
}

// wait sleeps unless the app hangs up first.
func wait(r *http.Request, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-r.Context().Done():
		return false
	}
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request, ses *session, d *detail, c *tape.Call, st *step, started time.Time) {
	chunks := c.Response.Chunks
	var inj *fault.Injection
	place, note := -1, ""
	if st != nil && st.fault != nil {
		inj = st.fault
		switch inj.Kind {
		case fault.SlowStart:
			note = "first byte held for " + seconds(inj.Delay)
		case fault.Stall:
			place = inj.Place(len(chunks))
			note = fmt.Sprintf("went silent for %s after %s", seconds(inj.Delay), pieces(place, len(chunks)))
			if place == 0 {
				note = fmt.Sprintf("went silent for %s before the response", seconds(inj.Delay))
			}
		case fault.Cut:
			place = inj.Place(len(chunks))
			note = "connection cut after " + pieces(place, len(chunks))
			if len(chunks) == 0 {
				note = "connection cut before the response"
			}
		}
	}
	s.list(ses, d, st, note)
	sent := tape.Response{Status: c.Response.Status, ContentType: c.Response.ContentType, Chunks: []tape.Chunk{}}
	// finish records how the call ended, for the dashboard and for the report of the run.
	finish := func(status Status, message string, first int64) {
		delivered := status == Done && (inj == nil || inj.Kind != fault.Cut)
		took := time.Since(started).Milliseconds()
		if st != nil {
			var left *int64
			if status == Failed {
				left = &took
			}
			ses.faults.end(st, c.Response.Status, delivered, left, time.Now())
		}
		s.feed.change(d, func(d *detail) {
			d.Status, d.Error, d.HTTP, d.Response = status, message, c.Response.Status, sent
			d.FirstMs, d.DurationMs = max(first, 0), took
			if st != nil {
				d.note(func(n *FaultNote) {
					if status == Failed {
						n.LeftMs = &took
					} else if inj != nil && delivered {
						n.Next = nextWaited
					}
				})
			}
		})
	}
	var held time.Duration // faults push the rest of the stream back
	if inj != nil && inj.Kind == fault.SlowStart {
		if !wait(r, inj.Delay) {
			finish(Failed, "The app disconnected", -1)
			return
		}
		held = inj.Delay
	}
	if c.Response.ContentType != "" {
		w.Header().Set("Content-Type", c.Response.ContentType)
	}
	w.Header().Set("X-Tapedeck", "replay")
	if inj != nil {
		w.Header().Set("X-Tapedeck", "fault")
	}
	w.WriteHeader(c.Response.Status)
	out := http.NewResponseController(w)
	first := int64(-1)
	for i, chunk := range chunks {
		data := chunk.Bytes()
		if i == place && inj.Kind == fault.Cut {
			if len(chunks) > 1 {
				break
			}
			data = data[:len(data)/2] // a response in one piece is cut in the middle
		}
		if i == place && inj.Kind == fault.Stall {
			_ = out.Flush()
			if !wait(r, inj.Delay) {
				finish(Failed, "The app disconnected", first)
				return
			}
			held += inj.Delay
		}
		if s.Speed > 0 {
			due := started.Add(held + time.Duration(float64(chunk.AtMs)/s.Speed*float64(time.Millisecond)))
			if !wait(r, time.Until(due)) {
				finish(Failed, "The app disconnected", first)
				return
			}
		}
		if _, err := w.Write(data); err != nil {
			finish(Failed, "The app disconnected", first)
			return
		}
		_ = out.Flush()
		// Shown on the recorded clock, moved back by what the fault held up, so the dashboard can
		// play the silence and the place of the cut.
		piece := tape.Chunk{AtMs: chunk.AtMs + held.Milliseconds(), Text: chunk.Text, Base64: chunk.Base64}
		if len(data) < len(chunk.Bytes()) {
			piece = tape.Chunk{AtMs: piece.AtMs, Text: strings.ToValidUTF8(string(data), "")}
		}
		sent.Chunks = append(sent.Chunks, piece)
		if first < 0 {
			first = time.Since(started).Milliseconds()
		}
	}
	if inj != nil && inj.Kind == fault.Cut {
		_ = out.Flush()
		finish(Done, "", first)
		panic(http.ErrAbortHandler) // the app must see a broken connection, not a short answer
	}
	finish(Done, "", first)
}

// Headers that belong to one connection, or that would reveal the browser or this proxy.
var dropHeaders = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length", "Accept-Encoding", "Origin", "Referer", "Cookie"}

func (s *Server) forward(w http.ResponseWriter, r *http.Request, ses *session, d *detail, key string, body []byte, reserved float64, started time.Time) {
	spent := 0.0
	defer func() { s.Budget.Settle(reserved, spent) }()
	fail := func(message string) {
		s.feed.change(d, func(d *detail) {
			d.Status, d.Error, d.DurationMs = Failed, message, time.Since(started).Milliseconds()
		})
	}

	// Joined as it was sent: a name with a slash in it, such as org%2Fmodel, is one part of the path.
	target := s.Upstreams[d.Provider].JoinPath(sentPath(r, d.Provider))
	target.RawQuery = r.URL.RawQuery
	up, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		fail(err.Error())
		refuse(w, http.StatusBadGateway, "bad_request", err.Error())
		return
	}
	up.Header = r.Header.Clone()
	for _, name := range strings.Split(r.Header.Get("Connection"), ",") {
		up.Header.Del(strings.TrimSpace(name))
	}
	for _, name := range dropHeaders {
		up.Header.Del(name)
	}

	resp, err := s.client.Do(up)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			spent = reserved // it may have reached the provider, so assume the worst
			fail("The app disconnected")
			return
		}
		var address *url.Error // its message quotes the whole address, and some providers take the key there
		if errors.As(err, &address) {
			err = address.Err
		}
		fail("Could not reach " + d.Provider)
		refuse(w, http.StatusBadGateway, "upstream_unreachable", fmt.Sprintf("Tapedeck could not reach %s: %v", d.Provider, err))
		return
	}
	defer resp.Body.Close()

	for name, values := range resp.Header {
		w.Header()[name] = values
	}
	// Without a length, the app sees the end only when this function returns: after the call has
	// been recorded and paid for. Otherwise its next request could arrive before that.
	for _, name := range []string{"Connection", "Keep-Alive", "Transfer-Encoding", "Upgrade", "Trailer", "Content-Length"} {
		w.Header().Del(name)
	}
	w.Header().Set("X-Tapedeck", "live")
	w.WriteHeader(resp.StatusCode)

	out := http.NewResponseController(w)
	_ = out.Flush()
	var raw []tape.RawChunk
	var all []byte
	var broken error
	gone := false
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			piece := append([]byte(nil), buf[:n]...)
			raw = append(raw, tape.RawChunk{AtMs: time.Since(started).Milliseconds(), Data: piece})
			all = append(all, piece...)
			if _, werr := w.Write(piece); werr != nil {
				gone = true
				break
			}
			_ = out.Flush()
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			broken = err
			break
		}
	}

	contentType := resp.Header.Get("Content-Type")
	usage := meter.ReadUsage(all, contentType)
	complete := broken == nil && !gone && r.Context().Err() == nil
	var cost *float64
	if amount, ok := s.Prices.Cost(d.Model, usage); ok {
		cost, spent = &amount, amount
	}
	if resp.StatusCode < 300 && (cost == nil || !complete) {
		spent = max(spent, reserved) // the real cost is unknown, so count the most it can be
	}
	response := tape.Response{Status: resp.StatusCode, ContentType: contentType, Chunks: tape.Tidy(raw, contentType)}
	problem := ""
	switch {
	case !complete && r.Context().Err() == nil && !gone:
		problem = "The provider's response broke off"
	case !complete:
		problem = "The app disconnected"
	case ses.mode != Pass && worthKeeping(resp.StatusCode):
		call := &tape.Call{Key: key, At: started.UTC().Truncate(time.Second), Provider: d.Provider, Model: d.Model, Request: d.Request, Response: response, Usage: usage, CostUSD: cost}
		if err := ses.keep(call, s.Library); err != nil {
			problem = "Not recorded: " + err.Error()
		}
	}
	s.feed.change(d, func(d *detail) {
		d.Status, d.Error = Done, problem
		if problem != "" {
			d.Status = Failed
		}
		d.HTTP, d.Usage, d.CostUSD, d.Response = resp.StatusCode, usage, cost, response
		d.DurationMs = time.Since(started).Milliseconds()
		if len(raw) > 0 {
			d.FirstMs = raw[0].AtMs
		}
	})
	if broken != nil {
		panic(http.ErrAbortHandler) // break the app's connection too, or it would take a cut-off answer for a whole one
	}
}

// Overloads, rate limits and bad keys say nothing about the app, so they are never recorded. Nor is a
// redirect: where it leads is in a header, and a tape holds none.
func worthKeeping(status int) bool {
	return status < 500 && (status < 300 || status >= 400) && status != 401 && status != 403 && status != 408 && status != 429
}

// refuse answers in a shape that both providers' libraries can read, and asks them not to retry.
func refuse(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("X-Tapedeck", "refused")
	w.Header().Set("X-Should-Retry", "false")
	reply(w, status, map[string]any{"type": "error", "error": map[string]string{"type": "tapedeck_" + kind, "message": message}})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// providers lists the names in a fixed order, so messages and the dashboard do not change between calls.
func (s *Server) providers() []string {
	return slices.Sorted(maps.Keys(s.Upstreams))
}

func (s *Server) state(w http.ResponseWriter, _ *http.Request) {
	reply(w, 200, map[string]any{"mode": s.Mode, "tape": s.Tape, "budget": s.Budget.Totals(), "providers": s.providers()})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	past, ch, stop := s.feed.subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	out := http.NewResponseController(w)
	data, _ := json.Marshal(past)
	fmt.Fprintf(w, "event: past\ndata: %s\n\n", data)
	_ = out.Flush()
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		var err error
		select {
		case <-r.Context().Done():
			return
		case data, open := <-ch:
			if !open {
				return
			}
			_, err = fmt.Fprintf(w, "data: %s\n\n", data)
		case <-beat.C:
			_, err = io.WriteString(w, ": still here\n\n")
		}
		if err != nil {
			return
		}
		_ = out.Flush()
	}
}

func (s *Server) call(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	d, ok := s.feed.get(id)
	if !ok {
		refuse(w, 404, "not_found", "That call is no longer kept")
		return
	}
	if d.Response.Chunks == nil {
		d.Response.Chunks = []tape.Chunk{}
	}
	reply(w, 200, d)
}

func (s *Server) tapes(w http.ResponseWriter, _ *http.Request) {
	list, err := s.Library.List()
	if err != nil {
		refuse(w, 500, "tapes", err.Error())
		return
	}
	reply(w, 200, list)
}

func (s *Server) tape(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	t, err := s.Library.Load(name)
	if err != nil {
		refuse(w, 400, "tape", err.Error())
		return
	}
	if !s.Library.Has(name) {
		refuse(w, 404, "not_found", fmt.Sprintf("There is no tape called %q", name))
		return
	}
	reply(w, 200, t)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v) != nil {
		refuse(w, 400, "bad_request", "Send a JSON body")
		return false
	}
	return true
}

func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tape, Mode string
		Faults     json.RawMessage
	}
	if !readJSON(w, r, &in) {
		return
	}
	mode, err := ParseMode(in.Mode)
	var plan *fault.Plan
	if err == nil {
		plan, err = fault.Parse(in.Faults)
	}
	var ses *session
	if err == nil {
		ses, err = newSession(in.Tape, mode, s.Library, plan)
	}
	if err != nil {
		refuse(w, 400, "bad_session", err.Error())
		return
	}
	s.mu.Lock()
	s.sessions[ses.id] = ses
	s.mu.Unlock()
	s.follow(ses)
	urls := map[string]string{}
	for name := range s.Upstreams {
		urls[name] = "http://" + r.Host + "/s/" + ses.id + "/" + name
	}
	answer := map[string]any{"id": ses.id, "urls": urls}
	if plan != nil {
		answer["faults"] = plan
	}
	reply(w, 201, answer)
}

func (s *Server) finish(w http.ResponseWriter, r *http.Request) {
	var in struct{ OK bool }
	if !readJSON(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	s.mu.Lock()
	ses := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if ses == nil {
		refuse(w, 404, "unknown_session", "This session does not exist or has finished")
		return
	}
	sum, err := ses.finish(in.OK, s.Library)
	if err != nil {
		refuse(w, 500, "not_saved", err.Error())
		return
	}
	if ses.faults != nil {
		for _, last := range ses.faults.finish() {
			s.feed.change(last, func(d *detail) { d.note(func(n *FaultNote) { n.Next = nextGaveUp }) })
		}
		sum.Faults = ses.faults.report()
	}
	reply(w, 200, sum)
}

// follow keeps the faults of a session where the dashboard can find them after it ends.
func (s *Server) follow(ses *session) {
	if ses.faults == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rehearsals = append(s.rehearsals, ses.faults)
	if len(s.rehearsals) > keepRehearsals {
		s.rehearsals = slices.Clone(s.rehearsals[len(s.rehearsals)-keepRehearsals:])
	}
}

// faults reports how the app has coped so far, for a test that wants to check it.
func (s *Server) faults(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ses := s.sessions[r.PathValue("id")]
	s.mu.Unlock()
	if ses == nil {
		refuse(w, 404, "unknown_session", "This session does not exist or has finished")
		return
	}
	if ses.faults == nil {
		refuse(w, 400, "no_faults", "This session was opened without faults")
		return
	}
	reply(w, 200, ses.faults.report())
}

func (s *Server) listRehearsals(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	runs := slices.Clone(s.rehearsals)
	s.mu.Unlock()
	reports := []*Resilience{}
	for _, run := range slices.Backward(runs) {
		if report := run.report(); report.Calls > 0 || !report.Finished {
			reports = append(reports, report)
		}
	}
	reply(w, 200, reports)
}
