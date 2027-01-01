package tape

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// recorded is a call the size an agent's test leaves behind: a long prompt and a streamed answer.
func recorded(i int) *Call {
	body := fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":"%s %d <b>"}]}`, strings.Repeat("context ", 2500), i)
	req, key := Matcher{}.Prepare("POST", "/v1/messages", "", []byte(body))
	cost := 0.01
	return &Call{Key: key, At: time.Unix(int64(i), 0).UTC(), Provider: "anthropic", Model: "m", Request: req, Usage: &Usage{Input: 5000, Output: 20}, CostUSD: &cost,
		Response: Response{Status: 200, ContentType: "text/event-stream", Chunks: []Chunk{{AtMs: 1, Text: "data: one\n\n"}, {AtMs: 2, Text: "data: two\n\n"}}}}
}

func TestAppendingWritesTheSameTapeAsSavingItWhole(t *testing.T) {
	dir := t.TempDir()
	grown, whole := NewLibrary(filepath.Join(dir, "grown")), NewLibrary(filepath.Join(dir, "whole"))
	var calls []*Call
	for i := range 5 {
		calls = append(calls, recorded(i))
		if err := grown.Append("t", calls[i]); err != nil {
			t.Fatal(err)
		}
		if err := whole.Record("t", calls); err != nil {
			t.Fatal(err)
		}
		a, _ := os.ReadFile(filepath.Join(dir, "grown", "t.tape.json"))
		b, _ := os.ReadFile(filepath.Join(dir, "whole", "t.tape.json"))
		if !bytes.Equal(a, b) {
			t.Fatalf("after %d calls the appended tape differs from the tape saved whole:\n%s", i+1, a[max(0, len(a)-300):])
		}
	}
	// A tape that somebody changed in the meantime is read again, and a damaged one is not added to.
	file := filepath.Join(dir, "grown", "t.tape.json")
	if err := os.WriteFile(file, []byte(`{"version":1,"calls":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := grown.Append("t", recorded(9)); err != nil {
		t.Fatal(err)
	}
	if tape, err := grown.Load("t"); err != nil || len(tape.Calls) != 1 {
		t.Fatalf("a tape edited by hand was not read again: %v", err)
	}
	if err := os.WriteFile(file, []byte(`{"version":1,"calls":[`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := grown.Append("t", recorded(10)); err == nil {
		t.Fatal("a damaged tape was added to")
	}
}

func BenchmarkAppendToALongTape(b *testing.B) {
	for _, size := range []int{100, 400} {
		b.Run(fmt.Sprint(size, " calls"), func(b *testing.B) {
			for b.Loop() {
				l := NewLibrary(b.TempDir())
				for i := range size {
					if err := l.Append("long", recorded(i)); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestTheListFollowsTapesThatChange(t *testing.T) {
	dir := t.TempDir()
	l := NewLibrary(dir)
	expect := func(want ...Info) {
		t.Helper()
		for range 2 { // the second time comes from what was remembered
			if got, err := l.List(); err != nil || !slices.Equal(got, want) {
				t.Fatalf("got %+v, want %+v (%v)", got, want, err)
			}
		}
	}
	for _, name := range []string{"a", "b"} {
		if err := l.Append(name, recorded(1)); err != nil {
			t.Fatal(err)
		}
	}
	expect(Info{Name: "a", Calls: 1}, Info{Name: "b", Calls: 1})
	if err := l.Append("a", recorded(2)); err != nil {
		t.Fatal(err)
	}
	expect(Info{Name: "a", Calls: 2}, Info{Name: "b", Calls: 1})
	if err := os.WriteFile(filepath.Join(dir, "b.tape.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	expect(Info{Name: "a", Calls: 2}, Info{Name: "b", Error: "tape b is damaged: unexpected end of JSON input"})
	if err := os.Remove(filepath.Join(dir, "b.tape.json")); err != nil {
		t.Fatal(err)
	}
	expect(Info{Name: "a", Calls: 2})
}

func BenchmarkListAfterOneCall(b *testing.B) {
	l := NewLibrary(b.TempDir())
	calls := make([]*Call, 100)
	for i := range calls {
		calls[i] = recorded(i)
	}
	for i := range 50 {
		if err := l.Record(fmt.Sprint("tape-", i), calls); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		if err := l.Record("small", calls[:1+i%2]); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := l.List(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTheFolderOfTapesMayBeALink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "tapes")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip(err)
	}
	l := NewLibrary(link)
	if err := l.Record("chat/a", []*Call{{Response: Response{Status: 200}}}); err != nil {
		t.Fatal(err)
	}
	if list, err := l.List(); err != nil || len(list) != 1 || list[0] != (Info{Name: "chat/a", Calls: 1}) {
		t.Fatalf("%+v %v", list, err)
	}
}
