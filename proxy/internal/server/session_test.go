package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
)

// longTape is a tape of many calls with large prompts, as an agent's test leaves behind.
func longTape(calls int) (*session, tape.Matcher, []string) {
	m := tape.Matcher{Ignore: []string{"metadata.user_id"}}
	s := &session{place: map[string]int{}, used: map[*tape.Call]bool{}}
	keys := make([]string, calls)
	for i := range calls {
		body := fmt.Sprintf(`{"model":"m","metadata":{"user_id":"u%d"},"messages":[{"role":"user","content":"%s %d"}]}`, i, strings.Repeat("context ", 2500), i)
		req, key := m.Prepare("POST", "/v1/messages", "", []byte(body))
		s.calls = append(s.calls, &tape.Call{Key: key, Request: req, Response: tape.Response{Status: 200}})
		keys[i] = key
	}
	return s, m, keys
}

func TestFindingARecordingFollowsTheIgnoredFields(t *testing.T) {
	s, m, keys := longTape(3)
	// The keys stored on a tape were made with the fields ignored at the time. They are worked
	// out again, so a tape recorded before --ignore was given still matches.
	for _, c := range s.calls {
		c.Key = "made with other settings"
	}
	for i, key := range keys {
		if found := s.find(key, m, true); found != s.calls[i] {
			t.Fatalf("call %d was not found by its key", i+1)
		}
	}
	added := &tape.Call{Request: tape.Request{Method: "POST", Path: "/v1/new"}}
	added.Key = m.Key(added.Request)
	s.mode = Record
	if err := s.keep(added, nil); err != nil {
		t.Fatal(err)
	}
	if s.find(added.Key, m, false) != added {
		t.Fatal("a call recorded in this session was not found")
	}
}

func BenchmarkFindOnALongTape(b *testing.B) {
	s, m, keys := longTape(200)
	b.ResetTimer()
	for i := range b.N {
		s.find(keys[i%len(keys)], m, false)
	}
}
