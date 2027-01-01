// Package tape defines the recording format and decides which recording answers a request.
package tape

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const Version = 1

// Tape is one file: the calls made by one test or one app, in order.
type Tape struct {
	Version int     `json:"version"`
	Calls   []*Call `json:"calls"`
}

type Call struct {
	Key      string    `json:"key"`
	At       time.Time `json:"at"`
	Provider string    `json:"provider"`
	Model    string    `json:"model,omitempty"`
	Request  Request   `json:"request"`
	Response Response  `json:"response"`
	Usage    *Usage    `json:"usage,omitempty"`
	// CostUSD is nil when the price of the model is not known.
	CostUSD *float64 `json:"costUsd,omitempty"`
}

type Request struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Body is kept as JSON when it is JSON, so tapes can be read and compared in a code review.
	Body json.RawMessage `json:"body,omitempty"`
}

type Response struct {
	Status      int     `json:"status"`
	ContentType string  `json:"contentType,omitempty"`
	Chunks      []Chunk `json:"chunks"`
}

// Chunk is a piece of a response and when it arrived, counted from the start of the call.
type Chunk struct {
	AtMs   int64  `json:"atMs"`
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
}

func (c Chunk) Bytes() []byte {
	if c.Base64 != "" {
		b, _ := base64.StdEncoding.DecodeString(c.Base64)
		return b
	}
	return []byte(c.Text)
}

type Usage struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cacheRead,omitempty"`
	CacheWrite5m int64 `json:"cacheWrite5m,omitempty"`
	CacheWrite1h int64 `json:"cacheWrite1h,omitempty"`
}

// RawChunk is a piece of a response exactly as the network delivered it.
type RawChunk struct {
	AtMs int64
	Data []byte
}

// Tidy regroups raw pieces so that each holds whole server-sent events. Networks split data
// anywhere, even inside a character, which would make tapes unreadable and hide secrets.
func Tidy(raw []RawChunk, contentType string) []Chunk {
	stream := strings.HasPrefix(contentType, "text/event-stream")
	chunks := []Chunk{}
	var pending []byte
	var at int64
	flush := func(b []byte) {
		if len(b) == 0 {
			return
		}
		if utf8.Valid(b) {
			chunks = append(chunks, Chunk{AtMs: at, Text: string(Redact(b))})
		} else {
			chunks = append(chunks, Chunk{AtMs: at, Base64: base64.StdEncoding.EncodeToString(b)})
		}
	}
	for _, r := range raw {
		pending = append(pending, r.Data...)
		at = r.AtMs
		if !stream {
			continue
		}
		if end := lastEventEnd(pending); end > 0 {
			flush(pending[:end])
			pending = append([]byte(nil), pending[end:]...)
		}
	}
	flush(pending)
	return chunks
}

func lastEventEnd(b []byte) int {
	end := 0
	for _, sep := range [][]byte{[]byte("\n\n"), []byte("\r\n\r\n")} {
		if i := bytes.LastIndex(b, sep); i >= 0 {
			end = max(end, i+len(sep))
		}
	}
	return end
}

var nameRule = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)

// Library is a folder of tapes. One process owns a folder at a time.
type Library struct {
	dir string
	mu  sync.Mutex
	// recorded holds the tapes that were recorded afresh since the library was opened.
	recorded map[string]bool
	// written is each tape's file as this library last left it. While it is still that file, a
	// call can be added to the end without reading the rest.
	written map[string]os.FileInfo
	// listed is what List found in each file, so only the tapes that changed are read again.
	listed map[string]listing
}

type listing struct {
	file os.FileInfo
	info Info
}

func NewLibrary(dir string) *Library {
	return &Library{dir: dir, recorded: map[string]bool{}, written: map[string]os.FileInfo{}, listed: map[string]listing{}}
}

// unchanged reports whether a file is still the one that was seen before.
func unchanged(seen, now os.FileInfo) bool {
	return seen != nil && now != nil && os.SameFile(seen, now) && seen.Size() == now.Size() && seen.ModTime().Equal(now.ModTime())
}

// Longer names would not fit in a file name on most systems once a folder is added.
const maxName = 200

var ErrName = errors.New("a tape name may only use letters, digits, '.', '_', '-' and '/', and no part may start with '.'")

func (l *Library) file(name string) (string, error) {
	if len(name) > maxName {
		return "", fmt.Errorf("a tape name may have up to %d characters, and this one has %d", maxName, len(name))
	}
	if !nameRule.MatchString(name) {
		return "", ErrName
	}
	return filepath.Join(l.dir, filepath.FromSlash(name)+".tape.json"), nil
}

// Check reports whether a name can be used for a tape, without reading the tape.
func (l *Library) Check(name string) error {
	_, err := l.file(name)
	return err
}

// Has reports whether a tape has been recorded. Load does not tell, since a new tape starts empty.
func (l *Library) Has(name string) bool {
	file, err := l.file(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(file)
	return !errors.Is(err, fs.ErrNotExist)
}

// Load returns an empty tape if there is no file yet.
func (l *Library) Load(name string) (*Tape, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.load(name)
}

func (l *Library) load(name string) (*Tape, error) {
	file, err := l.file(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return &Tape{Version: Version, Calls: []*Call{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var t Tape
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("tape %s is damaged: %w", name, err)
	}
	if t.Version != Version {
		return nil, fmt.Errorf("tape %s has version %d, but this Tapedeck reads version %d", name, t.Version, Version)
	}
	// A tape edited by hand can be valid JSON and still unplayable, which is better said here
	// than found out in the middle of a replay.
	for i, c := range t.Calls {
		if c == nil || c.Response.Status < 100 || c.Response.Status > 999 {
			return nil, fmt.Errorf("tape %s is damaged: call %d has no response status", name, i+1)
		}
		for n, chunk := range c.Response.Chunks {
			if _, err := base64.StdEncoding.DecodeString(chunk.Base64); err != nil {
				return nil, fmt.Errorf("tape %s is damaged: the binary data of call %d, piece %d, cannot be read", name, i+1, n+1)
			}
		}
	}
	if t.Calls == nil {
		t.Calls = []*Call{}
	}
	return &t, nil
}

// Append adds one call to a tape.
func (l *Library) Append(name string, call *Call) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if done, err := l.extend(name, call); done || err != nil {
		return err
	}
	t, err := l.load(name)
	if err != nil {
		return err
	}
	t.Calls = append(t.Calls, call)
	return l.save(name, t)
}

// tail is how every saved tape with at least one call ends, after its last call.
const tail = "\n  ]\n}\n"

// extend adds a call to a tape this library wrote itself. Its text is copied as it is, because
// reading and writing all of it as JSON for each new call makes a long recording very slow.
// It reports false when the tape has to be read first.
func (l *Library) extend(name string, call *Call) (bool, error) {
	seen := l.written[name]
	if seen == nil {
		return false, nil
	}
	file, err := l.file(name)
	if err != nil {
		return false, err
	}
	old, err := os.Open(file)
	if err != nil {
		return false, nil
	}
	defer old.Close()
	if now, err := old.Stat(); err != nil || !unchanged(seen, now) {
		return false, nil
	}
	var buf bytes.Buffer
	if err := encodeTo(&buf, call, "    "); err != nil {
		return false, err
	}
	return true, l.replace(name, func(w io.Writer) error {
		if _, err := io.CopyN(w, old, seen.Size()-int64(len(tail))); err != nil {
			return err
		}
		_, err := fmt.Fprintf(w, ",\n    %s%s", bytes.TrimRight(buf.Bytes(), "\n"), tail)
		return err
	})
}

func encodeTo(buf *bytes.Buffer, v any, prefix string) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	return enc.Encode(v)
}

// Record puts a new recording on a tape. The first one since this library was opened replaces
// the whole tape, so recordings nobody asks for any more are dropped. Tests can share a tape,
// though, and each of them records in a session of its own: a later recording only replaces
// the calls it made again, and keeps those the other tests left there.
func (l *Library) Record(name string, calls []*Call) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recorded[name] {
		t, err := l.load(name)
		if err != nil {
			return err
		}
		again := map[string]bool{}
		for _, c := range calls {
			again[c.Key] = true
		}
		kept := slices.DeleteFunc(t.Calls, func(c *Call) bool { return again[c.Key] })
		calls = append(kept, calls...)
	}
	if err := l.save(name, &Tape{Version: Version, Calls: calls}); err != nil {
		return err
	}
	l.recorded[name] = true
	return nil
}

func (l *Library) save(name string, t *Tape) error {
	var buf bytes.Buffer
	if err := encodeTo(&buf, t, ""); err != nil {
		return err
	}
	err := l.replace(name, func(w io.Writer) error { _, err := w.Write(buf.Bytes()); return err })
	if len(t.Calls) == 0 {
		delete(l.written, name) // an empty list is written on one line, so it has no tail to add before
	}
	return err
}

// replace writes to a temporary file first, so a crash leaves either the old tape or the new one.
func (l *Library) replace(name string, write func(io.Writer) error) error {
	file, err := l.file(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".tape-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = write(tmp)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	info, statErr := tmp.Stat()
	if err == nil {
		err = statErr
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		return err
	}
	l.written[name] = info
	return nil
}

type Info struct {
	Name  string `json:"name"`
	Calls int    `json:"calls"`
	Error string `json:"error,omitempty"`
}

// List names every tape and counts its calls. The dashboard asks after each call that finishes,
// so a tape that has not changed since the last time is not read again.
func (l *Library) List() ([]Info, error) {
	infos := []Info{}
	listed := map[string]listing{}
	dir := l.dir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real // the walk does not enter a folder that is a link
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		name, ok := strings.CutSuffix(filepath.ToSlash(rel), ".tape.json")
		if d.IsDir() || !ok || !nameRule.MatchString(name) {
			return nil
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		file, statErr := os.Stat(path)
		found := l.listed[name]
		if statErr != nil || !unchanged(found.file, file) {
			found = listing{file, Info{Name: name}}
			if t, err := l.load(name); err != nil {
				found.info.Error = err.Error()
			} else {
				found.info.Calls = len(t.Calls)
			}
		}
		listed[name] = found
		infos = append(infos, found.info)
		return nil
	})
	l.mu.Lock()
	l.listed = listed // tapes that were deleted are forgotten
	l.mu.Unlock()
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	return infos, err
}
