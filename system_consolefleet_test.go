package main

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// TestConsoleFleetLines: the UX pass's lines (docs/superpowers/notes/copy/
// hub-console-socket.md): the result first, then source and age; a second
// line only when the socket is not ready; nothing for a box without the
// block.
func TestConsoleFleetLines(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 2, 0, 0, time.UTC)
	at := now.Add(-2 * time.Minute)
	for name, tc := range map[string]struct {
		f    *status.ConsoleFleet
		want []string
	}{
		"none":      {nil, nil},
		"socket ok": {&status.ConsoleFleet{SocketReady: true, Source: "socket", Result: "ok", At: at}, []string{"  console  ok · socket · 2m00s ago"}},
		"env, not ready": {&status.ConsoleFleet{SocketReason: "root's console fleet record is not exclusive: x", Source: "env", Result: "ok", At: at},
			[]string{"  console  ok · env · 2m00s ago", "  socket not ready: root's console fleet record is not exclusive: x"}},
		"route scan 503": {&status.ConsoleFleet{SocketReason: "lstat /run/carlos-console: no such file or directory", Source: "route-scan", Result: "503", At: at},
			[]string{"  console  503 · route scan · 2m00s ago", "  socket not ready: lstat /run/carlos-console: no such file or directory"}},
		"no call yet": {&status.ConsoleFleet{SocketReady: true}, []string{"  console  no call yet"}},
	} {
		got := consoleFleetLines(colors{}, tc.f, now)
		if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

// TestPrintSystemStatusConsoleFleet: the block prints under its own box,
// and a box without it prints nothing more.
func TestPrintSystemStatusConsoleFleet(t *testing.T) {
	resp := systemStatusResponse{Boxes: []systemBoxRow{
		{Label: "hub", Platform: "linux-arm64", Channel: "stable", Release: "v1", Target: "v1",
			ConsoleFleet: &status.ConsoleFleet{SocketReady: true, Source: "socket", Result: "ok", At: time.Now().Add(-time.Minute)}},
		{Label: "plain", Platform: "linux-arm64", Channel: "stable", Release: "v1", Target: "v1"},
	}}
	var b strings.Builder
	printSystemStatus(&b, resp, "")
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	var hub, plain int = -1, -1
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "hub "):
			hub = i
		case strings.HasPrefix(l, "plain "):
			plain = i
		}
	}
	if hub < 0 || plain != hub+2 || !strings.HasPrefix(lines[hub+1], "  console  ok · socket · ") {
		t.Fatalf("output:\n%s", b.String())
	}
}
