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
