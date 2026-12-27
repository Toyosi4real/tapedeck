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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/meter"
	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

const maxBody = 64 << 20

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
	UI    fs.FS
}

type Server struct {
	Config
	client   *http.Client
	feed     *feed
	fallback *session
	mu       sync.Mutex
	sessions map[string]*session
	mux      *http.ServeMux
}

func New(c Config) (*Server, error) {
	fallback, err := newSession(c.Tape, c.Mode, c.Library)
	if err != nil {
		return nil, err
	}
	s := &Server{Config: c, feed: newFeed(), fallback: fallback, sessions: map[string]*session{}, mux: http.NewServeMux()}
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
	s.mux.HandleFunc("/s/{session}/{provider}/{path...}", s.proxySession)
	files := http.FileServerFS(c.UI)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Only the dashboard is read from here. Anything else is an app whose base address names a
		// provider this proxy was not given, and "404 page not found" would not tell it so.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			refuse(w, http.StatusNotFound, "unknown_provider", fmt.Sprintf("Tapedeck has no provider called %q. It knows %s. Add others with --upstream", name, strings.Join(s.providers(), ", ")))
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

// Close saves a recording made without a session.
func (s *Server) Close() error {
	_, err := s.fallback.finish(true, s.Library)
	return err
}

// ServeHTTP turns away other websites. Checking Host stops DNS rebinding, and checking Origin
// stops a page from reading tapes or sending calls through a visitor's proxy.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	origin := r.Header.Get("Origin")
	if (host != "localhost" && host != "127.0.0.1") || (origin != "" && origin != "http://"+r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !strings.HasPrefix(r.URL.Path, "/s/") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; font-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	}
	s.mux.ServeHTTP(w, r)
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
		refuse(w, http.StatusNotFound, "unknown_provider", fmt.Sprintf("Tapedeck has no provider called %q", provider))
		return
	}
	s.proxy(w, r, ses, provider)
}

func (s *Server) proxy(w http.ResponseWriter, r *http.Request, ses *session, provider string) {
	started := time.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		refuse(w, http.StatusRequestEntityTooLarge, "request_too_large", "Tapedeck could not read the request: "+err.Error())
		return
	}
	req, key := s.Matcher.Prepare(r.Method, "/"+r.PathValue("path"), r.URL.RawQuery, body)
	var hint struct{ Model string }
	_ = json.Unmarshal(body, &hint)
	d := &detail{Request: req, Entry: Entry{At: started, Tape: ses.tape, Provider: provider, Path: req.Path, Model: hint.Model, Source: Live, Status: Running}}

	if ses.mode == Auto || ses.mode == ReplayOnly {
		if found := ses.find(key, s.Matcher); found != nil {
			d.Source, d.Usage, d.CostUSD = Replay, found.Usage, found.CostUSD
			s.feed.add(d)
			s.replay(w, r, d, found, started)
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
	if s.Budget.Limited() && r.Method != http.MethodGet && !strings.HasSuffix(req.Path, "/count_tokens") { // both are free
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

func (s *Server) explain(ses *session, req tape.Request) string {
	msg := fmt.Sprintf("Tape %q has no recording of this request. Record it by running once in auto or record mode.", ses.tape)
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

func (s *Server) replay(w http.ResponseWriter, r *http.Request, d *detail, c *tape.Call, started time.Time) {
	if c.Response.ContentType != "" {
		w.Header().Set("Content-Type", c.Response.ContentType)
	}
	w.Header().Set("X-Tapedeck", "replay")
	w.WriteHeader(c.Response.Status)
	out := http.NewResponseController(w)
	first := int64(-1)
	for _, chunk := range c.Response.Chunks {
		if s.Speed > 0 {
			due := started.Add(time.Duration(float64(chunk.AtMs) / s.Speed * float64(time.Millisecond)))
			select {
			case <-time.After(time.Until(due)):
			case <-r.Context().Done():
				s.feed.change(d, func(d *detail) { d.Status, d.Error = Failed, "The app disconnected" })
				return
			}
		}
		if _, err := w.Write(chunk.Bytes()); err != nil {
			s.feed.change(d, func(d *detail) { d.Status, d.Error = Failed, "The app disconnected" })
			return
		}
		_ = out.Flush()
		if first < 0 {
			first = time.Since(started).Milliseconds()
		}
	}
	s.feed.change(d, func(d *detail) {
		d.Status, d.HTTP, d.Response = Done, c.Response.Status, c.Response
		d.FirstMs, d.DurationMs = max(first, 0), time.Since(started).Milliseconds()
	})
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

	target := *s.Upstreams[d.Provider]
	target.Path = strings.TrimSuffix(target.Path, "/") + "/" + r.PathValue("path")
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

// Overloads, rate limits and bad keys say nothing about the app, so they are never recorded.
func worthKeeping(status int) bool {
	return status < 500 && status != 401 && status != 403 && status != 408 && status != 429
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
	t, err := s.Library.Load(r.PathValue("name"))
	if err != nil {
		refuse(w, 400, "tape", err.Error())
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
	var in struct{ Tape, Mode string }
	if !readJSON(w, r, &in) {
		return
	}
	mode, err := ParseMode(in.Mode)
	var ses *session
	if err == nil {
		ses, err = newSession(in.Tape, mode, s.Library)
	}
	if err != nil {
		refuse(w, 400, "bad_session", err.Error())
		return
	}
	s.mu.Lock()
	s.sessions[ses.id] = ses
	s.mu.Unlock()
	urls := map[string]string{}
	for name := range s.Upstreams {
		urls[name] = "http://" + r.Host + "/s/" + ses.id + "/" + name
	}
	reply(w, 201, map[string]any{"id": ses.id, "urls": urls})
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
	reply(w, 200, sum)
}
