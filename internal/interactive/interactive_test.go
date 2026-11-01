package interactive

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

func TestIDShape(t *testing.T) {
	id, err := NewID(bytes.NewReader(make([]byte, 16)))
	if err != nil {
		t.Fatal(err)
	}
	if id != "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("NewID(zeros) = %q", id)
	}
	if !ValidID(id) {
		t.Fatalf("ValidID(%q) = false", id)
	}
	minted, err := MintID()
	if err != nil || !ValidID(minted) {
		t.Fatalf("MintID() = %q, %v", minted, err)
	}
	if _, err := NewID(bytes.NewReader(make([]byte, 15))); err == nil {
		t.Fatal("NewID with 15 bytes succeeded")
	}
	for _, bad := range []string{
		"run_aaaaaaaaaaaaaaaaaaaaaaaaaa",
		"tty_",
		"tty_../x",
		"tty_" + strings.Repeat("a", 25),
		"tty_" + strings.Repeat("a", 27),
		"tty_AAAAAAAAAAAAAAAAAAAAAAAAAA",
		"tty_aaaaaaaaaaaaaaaaaaaaaaaaa1",
		"tty_aaaaaaaaaaaaaaaaaaaaaaaaaa\n",
		"",
	} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true", bad)
		}
	}
}

func TestKeysAndURLs(t *testing.T) {
	id := "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	if got, want := Prefix("bah", "shop"), release.AppPrefix("bah", "shop")+"interactive/"; got != want {
		t.Errorf("Prefix = %q, want %q", got, want)
	}
	if got, want := GrantKey("bah", "shop", id), release.AppPrefix("bah", "shop")+"interactive/"+id+".json"; got != want {
		t.Errorf("GrantKey = %q, want %q", got, want)
	}
	if got := AttachURL("https://console.example.com", id); got != "https://console.example.com/api/box/interactive/"+id {
		t.Errorf("AttachURL = %q", got)
	}
	for in, want := range map[string]string{
		"https://console.example.com/api/cli/x": "wss://console.example.com/api/cli/x",
		"http://127.0.0.1:8080/a?b=c":           "ws://127.0.0.1:8080/a?b=c",
	} {
		if got, err := WebSocketURL(in); err != nil || got != want {
			t.Errorf("WebSocketURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"ftp://example.com/", "ws://example.com/", "example.com/x", "https:///x", "://"} {
		if got, err := WebSocketURL(bad); err == nil {
			t.Errorf("WebSocketURL(%q) = %q, want an error", bad, got)
		}
	}
}

func TestLimits(t *testing.T) {
	if RunMaxFrame != 262157 || RunChunkHeader+runs.ChunkBytes != 262156 {
		t.Fatalf("RunMaxFrame = %d", RunMaxFrame)
	}
	if MaxFrame != 65536 || PickupWindow != runs.PickupWindow || MaxDuration != runs.MaxTimeout {
		t.Fatal("limits drifted from the run design")
	}
}

func TestOpenCheck(t *testing.T) {
	ok := func(o Open) Open {
		if o.Schema == 0 {
			o.Schema = 1
		}
		if o.Term == "" {
			o.Term = "xterm-256color"
		}
		if o.Cols == 0 {
			o.Cols = 120
		}
		if o.Rows == 0 {
			o.Rows = 40
		}
		return o
	}
	cases := []struct {
		name string
		o    Open
		want error
	}{
		{"no command", ok(Open{}), ErrNoCommand},
		{"process with argv", ok(Open{Argv: []string{"sh"}, Process: release.ProcessConsole}), ErrProcessWithArgv},
		{"web process", ok(Open{Process: "web"}), ErrBadProcess},
		{"console process", ok(Open{Process: release.ProcessConsole}), nil},
		{"argv", Open{Schema: 1, Argv: []string{"bin/rails", "console"}, Term: "xterm-256color", Cols: 120, Rows: 40}, nil},
		{"schema 0", Open{Argv: []string{"sh"}, Term: "xterm", Cols: 80, Rows: 24}, ErrBadSchema},
		{"schema 2", ok(Open{Schema: 2, Argv: []string{"sh"}}), ErrBadSchema},
		{"term injection", ok(Open{Argv: []string{"sh"}, Term: "x;rm"}), ErrBadTerm},
		{"term 65 bytes", ok(Open{Argv: []string{"sh"}, Term: strings.Repeat("x", 65)}), ErrBadTerm},
		{"term 64 bytes", ok(Open{Argv: []string{"sh"}, Term: strings.Repeat("x", 64)}), nil},
		{"term leading dash", ok(Open{Argv: []string{"sh"}, Term: "-x"}), ErrBadTerm},
		{"cols 1001", ok(Open{Argv: []string{"sh"}, Cols: 1001}), ErrBadSize},
		{"rows 1001", ok(Open{Argv: []string{"sh"}, Rows: 1001}), ErrBadSize},
		{"cols negative", ok(Open{Argv: []string{"sh"}, Cols: -1}), ErrBadSize},
		{"cols 1000 rows 1", ok(Open{Argv: []string{"sh"}, Cols: 1000, Rows: 1}), nil},
		{"argv NUL", ok(Open{Argv: []string{"a\x00b"}}), runs.ErrArgNUL},
		{"too many args", ok(Open{Argv: make([]string, runs.MaxArgs+1)}), runs.ErrTooManyArgs},
	}
	for _, c := range cases {
		if err := c.o.Check(); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: Check() = %v, want %v", c.name, err, c.want)
		}
	}

	// Check refuses what Normalized would default; Normalized fills it.
	raw := Open{Schema: 1, Argv: []string{"sh"}}
	if err := raw.Check(); !errors.Is(err, ErrBadTerm) {
		t.Errorf("unnormalized Check() = %v, want ErrBadTerm", err)
	}
	raw.Term = "xterm"
	if err := raw.Check(); !errors.Is(err, ErrBadSize) {
		t.Errorf("Cols 0 Check() = %v, want ErrBadSize", err)
	}
	n := Open{Schema: 1, Argv: []string{"sh"}, Cols: 0, Rows: 50}.Normalized()
	if n.Term != DefaultTerm || n.Cols != 80 || n.Rows != 24 {
		t.Errorf("Normalized() = %+v", n)
	}
	if err := n.Check(); err != nil {
		t.Errorf("normalized Check() = %v", err)
	}
	kept := Open{Schema: 1, Argv: []string{"sh"}, Term: "vt100", Cols: 132, Rows: 50}.Normalized()
	if kept.Term != "vt100" || kept.Cols != 132 || kept.Rows != 50 {
		t.Errorf("Normalized() changed a full Open: %+v", kept)
	}
}
