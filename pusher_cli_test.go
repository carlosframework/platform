package main

import (
	"bytes"
	"errors"
	"go/ast"
	"os/exec"
	"strings"
	"testing"
)

// runPusherServeBinary runs `carlos pusher serve` from a scratch directory
// with env added to carlosTestEnv's, and returns its exit code and stderr.
func runPusherServeBinary(t *testing.T, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(buildCarlos(t), "pusher", "serve")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t, append([]string{"LISTEN_PID=", "LISTEN_FDS="}, env...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run: %v", err)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

// With no socket from systemd the pusher refuses to start, with one line,
// rather than binding the path itself (and before it reads any file).
func TestPusherServeRefusesWithoutSocket(t *testing.T) {
	code, stderr := runPusherServeBinary(t)
	if code == 0 {
		t.Fatal("pusher serve with no socket exited 0")
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "LISTEN_PID") {
		t.Fatalf("stderr = %q, want one line naming the missing socket", stderr)
	}
	// Another process's socket, or two of them, is refused the same way.
	code, stderr = runPusherServeBinary(t, "LISTEN_PID=1", "LISTEN_FDS=1")
	if code == 0 || !strings.Contains(stderr, "LISTEN_PID") {
		t.Fatalf("another process's LISTEN_PID: exit %d, stderr %q", code, stderr)
	}
}

// The pusher's peer rule (design decision 3) is decided in one place, as
// the mailer's: every pusher.Config built outside internal/pusher sets
// PeerOK to exactly instancectl.EdgeMainPIDPeer(), and there is exactly one
// such literal, in pusher_cli.go. An admit-all rule there would pass every
// test in internal/pusher.
func TestPusherServeIsGivenTheEdgePeerRule(t *testing.T) {
	files := moduleGoFiles(t)
	configs := 0
	for path, f := range files {
		if strings.HasPrefix(path, "internal/pusher/") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isSel(lit.Type, "pusher", "Config") {
				return true
			}
			configs++
			var peer ast.Expr
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "PeerOK" {
						peer = kv.Value
					}
				}
			}
			call, ok := peer.(*ast.CallExpr)
			if !ok || !isSel(call.Fun, "instancectl", "EdgeMainPIDPeer") || len(call.Args) != 0 {
				t.Errorf("%s: a pusher.Config whose PeerOK is not instancectl.EdgeMainPIDPeer()", path)
			}
			if path != "pusher_cli.go" {
				t.Errorf("%s: a pusher.Config outside pusher_cli.go", path)
			}
			return true
		})
	}
	if configs != 1 {
		t.Fatalf("found %d pusher.Config literals outside internal/pusher, want exactly the one in pusher_cli.go", configs)
	}
}
