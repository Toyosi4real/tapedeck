package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPortOrFolderThatCannotWorkIsExplained(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		port int
		dir  string
		want string
	}{
		{4141, dir, ""},
		{0, filepath.Join(dir, "not-made-yet"), ""},
		{65535, dir, ""},
		{65536, dir, "--port needs a number from 1 to 65535, or 0 for any free one, not 65536"},
		{-1, dir, "not -1"},
		{4141, file, "--tapes needs a folder, and " + file + " is a file"},
	} {
		err := checkPlace(c.port, c.dir)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("port %d, folder %s: %v", c.port, c.dir, err)
		}
	}
}

func TestProvidersAreAddedOrTheirMistakesExplained(t *testing.T) {
	got, err := readUpstreams([]string{"local=http://localhost:8000/v1", "openai=https://proxy.example.com"})
	if err != nil || len(got) != 3 || got["local"].Path != "/v1" || got["openai"].Host != "proxy.example.com" || got["anthropic"] == nil {
		t.Fatalf("%v %v", got, err)
	}
	for given, want := range map[string]string{
		"local":                "needs name=url, such as local=http://localhost:8000, not",
		"local=localhost:8000": "needs name=url, such as",
		"Local=http://a":       `"Local" cannot be a name. Use small letters`,
		"my_server=http://a":   `"my_server" cannot be a name`,
		"s=http://a":           `cannot use the name "s", which Tapedeck needs itself`,
		"assets=http://a":      `cannot use the name "assets"`,
	} {
		if _, err := readUpstreams([]string{given}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", given, err)
		}
	}
}
