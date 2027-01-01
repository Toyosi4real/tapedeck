package tape

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const secret = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"

func TestKeyIgnoresOrderSpacingAndSecrets(t *testing.T) {
	m := Matcher{Ignore: []string{"metadata.user_id", "messages.id"}}
	_, a := m.Prepare("POST", "/v1/messages", "", []byte(`{"model":"m","n":12345678901234567890,"messages":[{"id":1,"content":"hi `+secret+`"}],"metadata":{"user_id":"a"}}`))
	r, b := m.Prepare("POST", "/v1/messages", "key=hidden", []byte(`{ "metadata": {"user_id":"b"}, "messages":[{"content":"hi sk-ant-api03-zyxwvutsrqponmlkjihgfedcba","id":2}], "n":12345678901234567890, "model":"m" }`))
	if a != b {
		t.Fatal("equal requests have different keys")
	}
	if strings.Contains(string(r.Body), "zyxw") || strings.Contains(r.Path, "hidden") {
		t.Fatalf("secret kept: %s %s", r.Path, r.Body)
	}
	if _, c := m.Prepare("POST", "/v1/messages", "", []byte(`{"model":"m","n":12345678901234567891,"messages":[{"content":"hi [redacted]"}],"metadata":{}}`)); c == a {
		t.Fatal("large numbers were rounded")
	}
	if m.Key(r) != b {
		t.Fatal("a stored request has a different key from the live one")
	}
}

func TestAKeyInTheAddressIsRemoved(t *testing.T) {
	m := Matcher{}
	r, a := m.Prepare("GET", "/v1/"+secret+"/models", "token="+secret+"&limit=5", nil)
	if r.Path != "/v1/[redacted]/models?limit=5&token=[redacted]" {
		t.Errorf("unexpected address: %s", r.Path)
	}
	if _, b := m.Prepare("GET", "/v1/sk-ant-api03-zyxwvutsrqponmlkjihgfedcba/models", "limit=5&token=sk-zyxwvutsrqponmlkjihgfedcba", nil); a != b {
		t.Error("the same call with another key got another recording")
	}
}

func TestUploadsMatchWhateverBoundaryTheLibraryChose(t *testing.T) {
	m := Matcher{}
	form := func(boundary, text string) []byte {
		return []byte("--" + boundary + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nwhisper-1\r\n--" + boundary +
			"\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\nContent-Type: audio/wav\r\n\r\n" + text + "\xff\xfe\r\n--" + boundary + "--\r\n")
	}
	// Libraries make up a new boundary for every request.
	first, k1 := m.Prepare("POST", "/v1/audio/transcriptions", "", form("----formdata-undici-012345678901", "RIFF one"))
	_, k2 := m.Prepare("POST", "/v1/audio/transcriptions", "", form("9f1c1bd2c2a94a0cb3a7e0f6", "RIFF one"))
	_, k3 := m.Prepare("POST", "/v1/audio/transcriptions", "", form("9f1c1bd2c2a94a0cb3a7e0f6", "RIFF two"))
	if k1 != k2 {
		t.Error("the same upload got another key when its boundary changed")
	}
	if k1 == k3 {
		t.Error("two different uploads got the same key")
	}
	// Bytes that are not text cannot be told apart by what the tape shows of them.
	quiet, k4 := m.Prepare("POST", "/v1/audio/transcriptions", "", form("9f1c1bd2c2a94a0cb3a7e0f6", "RIFF\xf1\xf2"))
	loud, k5 := m.Prepare("POST", "/v1/audio/transcriptions", "", form("9f1c1bd2c2a94a0cb3a7e0f6", "RIFF\xf8"))
	if k4 == k5 {
		t.Error("two sounds that differ only in bytes that are not text got the same key")
	}
	if m.Key(quiet) != k4 || m.Key(loud) != k5 {
		t.Error("a stored upload has a different key from the live one")
	}
	if !strings.Contains(string(first.Body), `name=\"model\"`) || strings.Contains(string(first.Body), "undici") {
		t.Errorf("unexpected stored form: %s", first.Body)
	}
	// Text that only looks like the start of a form is left as it is.
	plain, _ := m.Prepare("POST", "/v1", "", []byte("--verbose\nis an option"))
	if string(plain.Body) != `"--verbose\nis an option"` {
		t.Errorf("plain text was changed: %s", plain.Body)
	}
}

func TestRedactKnowsTheKeysOfOtherProviders(t *testing.T) {
	letters := strings.Repeat("aB3d", 20)
	for _, key := range []string{"hf_" + letters[:34], "gsk_" + letters[:52], "xai-" + letters, "glpat-" + letters[:20]} {
		if got := string(Redact([]byte("key=" + key + " end"))); got != "key=[redacted] end" {
			t.Errorf("%s became %s", key, got)
		}
	}
	for _, word := range []string{"hf_transfer", "gsk_build", "xai-sdk-python"} {
		if got := string(Redact([]byte(word))); got != word {
			t.Errorf("%s became %s", word, got)
		}
	}
}

func TestRedactLeavesOrdinaryWordsAlone(t *testing.T) {
	for _, text := range []string{"open the task-management-system-design doc", "see risk-assessment-framework-2026", "a short sk-key"} {
		if got := string(Redact([]byte(text))); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
	for text, want := range map[string]string{
		`{"api_key":"` + secret + `"}`: `{"api_key":"[redacted]"}`,
		"key=" + secret + " and more":  "key=[redacted] and more",
		secret:                         "[redacted]",
		// In JSON a key on its own line follows an escape that ends in a letter.
		`{"content":"my key:\n` + secret + `\nthanks"}`: `{"content":"my key:\n[redacted]\nthanks"}`,
		`{"content":"\uff1a` + secret + `"}`:            `{"content":"\uff1a[redacted]"}`,
	} {
		if got := string(Redact([]byte(text))); got != want {
			t.Errorf("%q became %q", text, got)
		}
	}
}

func TestClosestExplainsTheDifference(t *testing.T) {
	m := Matcher{}
	old, _ := m.Prepare("POST", "/v1", "", []byte(`{"model":"a","messages":[{"content":"one"}],"max_tokens":5}`))
	far, _ := m.Prepare("POST", "/v1", "", []byte(`{"x":1}`))
	now, _ := m.Prepare("POST", "/v1", "", []byte(`{"model":"a","messages":[{"content":"two"},{"content":"three"}],"max_tokens":5}`))
	d := m.Closest(now, []*Call{{Request: far}, {Request: old}})
	if len(d) != 2 || d[0] != (Difference{"messages[0].content", `"one"`, `"two"`}) || d[1].Path != "messages[1]" || d[1].Recorded != "(missing)" {
		t.Fatalf("%+v", d)
	}
}

func TestADifferenceInTheWholeBodyHasAName(t *testing.T) {
	m := Matcher{}
	upload, _ := m.Prepare("POST", "/v1", "", []byte("one"))
	other, _ := m.Prepare("POST", "/v1", "", []byte("two"))
	if got := m.Closest(other, []*Call{{Request: upload}}); len(got) != 1 || got[0] != (Difference{"body", `"one"`, `"two"`}) {
		t.Errorf("%+v", got)
	}
}

func TestLongTextsAreShownWhereTheyDiffer(t *testing.T) {
	m := Matcher{}
	prompt := strings.Repeat("You are a careful assistant. ", 20)
	old, _ := m.Prepare("POST", "/v1", "", []byte(`{"system":"`+prompt+`Answer in French."}`))
	now, _ := m.Prepare("POST", "/v1", "", []byte(`{"system":"`+prompt+`Answer in German and keep it short."}`))
	d := m.Closest(now, []*Call{{Request: old}})
	if len(d) != 1 || d[0].Recorded == d[0].Received {
		t.Fatalf("the two prompts look the same: %+v", d)
	}
	if !strings.HasPrefix(d[0].Recorded, `"...`) || !strings.HasSuffix(d[0].Recorded, `Answer in French."`) || !strings.HasSuffix(d[0].Received, `Answer in German and keep it short."`) {
		t.Fatalf("%+v", d[0])
	}
	if len(d[0].Received) > 140 {
		t.Fatalf("too long to read: %q", d[0].Received)
	}
	// Short texts are quoted whole, and a text that grew shows where the old one ended.
	short, _ := m.Prepare("POST", "/v1", "", []byte(`{"system":"Be brief."}`))
	if d := m.Closest(old, []*Call{{Request: short}}); len(d) != 1 || d[0].Recorded != `"Be brief."` || !strings.HasPrefix(d[0].Received, `"You are`) || !strings.HasSuffix(d[0].Received, `..."`) {
		t.Fatalf("%+v", d)
	}
}

func TestTidyKeepsEventsWhole(t *testing.T) {
	whole := "data: {\"t\":\"caf\u00e9 " + secret + "\"}\n\ndata: two\n\n"
	cut := strings.Index(whole, "\u00e9") + 1 // inside a character
	raw := []RawChunk{{1, []byte(whole[:cut])}, {2, []byte(whole[cut : cut+12])}, {3, []byte(whole[cut+12:])}}
	got := Tidy(raw, "text/event-stream; charset=utf-8")
	text := ""
	for _, c := range got {
		if c.Base64 != "" || !strings.HasSuffix(c.Text, "\n\n") {
			t.Fatalf("split event: %+v", c)
		}
		text += c.Text
	}
	if text != strings.ReplaceAll(whole, secret, "[redacted]") {
		t.Fatalf("%q", text)
	}
	bin := []byte{0xff, 0xfe, 0}
	if b := Tidy([]RawChunk{{1, bin}}, "image/png")[0].Bytes(); string(b) != string(bin) {
		t.Fatal("binary data changed")
	}
}

func TestLibrary(t *testing.T) {
	dir := t.TempDir()
	l := NewLibrary(filepath.Join(dir, "tapes"))
	for _, bad := range []string{"", "../x", "a/../b", "/etc/x", "a//b", ".hidden", "a/.git", "a b", `a\b`, "a/"} {
		if _, err := l.Load(bad); err == nil {
			t.Errorf("name %q was accepted", bad)
		}
	}
	if _, err := l.Load(strings.Repeat("a", 201)); err == nil || !strings.Contains(err.Error(), "up to 200 characters, and this one has 201") {
		t.Errorf("a name that is too long was not explained: %v", err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := l.Append("suite/one", &Call{Key: "k", Response: Response{Status: 200, Chunks: []Chunk{}}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list, err := l.List()
	if err != nil || len(list) != 1 || list[0] != (Info{Name: "suite/one", Calls: 20}) {
		t.Fatalf("%+v %v", list, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tapes", "bad.tape.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.Append("bad", &Call{}); err == nil {
		t.Fatal("a damaged tape was overwritten")
	}
	for _, text := range []string{`{"version":1,"calls":[null]}`, `{"version":1,"calls":[{"key":"k"}]}`} {
		if err := os.WriteFile(filepath.Join(dir, "tapes", "bad.tape.json"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Load("bad"); err == nil || !strings.Contains(err.Error(), "call 1 has no response status") {
			t.Errorf("%s was accepted: %v", text, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "tapes", "bad.tape.json"), []byte(`{"version":1,"calls":null}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if empty, err := l.Load("bad"); err != nil || empty.Calls == nil {
		t.Errorf("a tape without calls should read as empty: %v", err)
	}
}

func TestBinaryDataThatCannotBeReadIsDamage(t *testing.T) {
	dir := t.TempDir()
	write := func(data string) error {
		t.Helper()
		text := `{"version":1,"calls":[{"response":{"status":200,"chunks":[{"text":"a"},{"base64":"` + data + `"}]}}]}`
		if err := os.WriteFile(filepath.Join(dir, "a.tape.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewLibrary(dir).Load("a")
		return err
	}
	if err := write("/wD+"); err != nil {
		t.Errorf("a good tape was refused: %v", err)
	}
	// It used to replay as an answer with that piece missing.
	if err := write("/wD+!"); err == nil || !strings.Contains(err.Error(), "the binary data of call 1, piece 2, cannot be read") {
		t.Errorf("a damaged piece was accepted: %v", err)
	}
}
