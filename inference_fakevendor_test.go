package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
)

// TestInferenceFakeVendorRefuses: bare or with a stray word the command
// prints its usage and exits 2; an address that is not loopback is
// refused before anything binds, with the fake vendor's own refusal.
func TestInferenceFakeVendorRefuses(t *testing.T) {
	for _, args := range [][]string{nil, {"-listen", ""}, {"-listen", "127.0.0.1:0", "extra"}, {"-listen", "127.0.0.1:0", "-script", ""}} {
		err := runInferenceFakeVendor(args)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("%q: %v, want exit 2", args, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:9911", ":9911", "localhost:9911", "100.64.0.1:9911"} {
		err := runInferenceFakeVendor([]string{"-listen", addr})
		if err == nil || err.Error() != fmt.Sprintf(fakevendor.MsgNotLoopback, addr) {
			t.Errorf("-listen %s: %v, want the loopback refusal", addr, err)
		}
	}

	// A script file that is missing or bad stops the command before it
	// listens, naming the file.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"scripts": [{"name": "a", "replies": [{"txt": "x"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{bad, bad + ".missing"} {
		if err := runInferenceFakeVendor([]string{"-listen", "127.0.0.1:0", "-script", path}); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("-script %s: %v, want a refusal naming the file", path, err)
		}
	}
}

// The script file docs/site/cli.md shows is one the command accepts.
func TestInferenceFakeVendorDocsScript(t *testing.T) {
	b, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "```json\n{\"scripts\"")
	doc, _, ok2 := strings.Cut(rest, "```")
	if !ok || !ok2 {
		t.Fatal("cli.md shows no script file")
	}
	if _, err := fakevendor.ParseScripts([]byte(`{"scripts"` + doc)); err != nil {
		t.Errorf("the script file in cli.md: %v", err)
	}
}
