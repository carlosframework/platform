package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// An already-staged release still needs a privileged pass when the agent's
// sandbox refuses the live symlink swap. The old build must remain recorded
// and running until that pass can complete the adoption.
func TestPassRelaysBlockedLiveSwapForStagedRelease(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("requires Unix directory permissions enforced for a non-root user")
	}
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	t.Cleanup(func() { reg.Close() })
	const host = "blocked.example.com"
	for _, ver := range []string{"v1", "v2"} {
		shipRelease(t, s, "bab", "myapp", ver, adoptPlatform, []byte(ver))
	}
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, host, "myapp", "canary/x", false)
	if err := Pass(ctx, reg, s, pub, opt, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureStagedChecked(ctx, s, opt, "bab", "myapp", "v2", host, stageCheck{}); err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	live := filepath.Dir(LiveLink(opt, host))
	t.Cleanup(func() { os.Chmod(live, 0o755) })
	if err := os.Chmod(live, 0o555); err != nil {
		t.Fatal(err)
	}
	var requests, restarts int
	restart := func(string) error { restarts++; return nil }
	request := func(gotHost, ver string, err error) {
		requests++
		if gotHost != host || ver != "v2" || !errors.Is(err, os.ErrPermission) {
			t.Errorf("relay = (%q, %q, %v), want blocked v2 live swap", gotHost, ver, err)
		}
	}
	if err := Pass(ctx, reg, s, pub, opt, restart, OnStageBlocked(request)); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || restarts != 0 {
		t.Fatalf("requests=%d restarts=%d, want 1 and 0", requests, restarts)
	}
	if ver, err := LiveVersion(opt, host); err != nil || ver != "v1" {
		t.Fatalf("live version = %q, %v; want v1", ver, err)
	}
	if rt, err := reg.Get(host); err != nil || rt == nil || rt.Version != "v1" {
		t.Fatalf("registry route = %+v, %v; want v1", rt, err)
	}

	// Model the requested privileged pass: once the live directory is
	// writable, the same staged release adopts normally.
	if err := os.Chmod(live, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, restart, OnStageBlocked(request)); err != nil {
		t.Fatal(err)
	}
	if ver, err := LiveVersion(opt, host); err != nil || ver != "v2" || requests != 1 || restarts != 1 {
		t.Fatalf("after retry: version=%q err=%v requests=%d restarts=%d", ver, err, requests, restarts)
	}
}

// stageBlocked is deliberately narrow: it must match "this uid cannot write
// the version store" and nothing else. A callback that fired on any staging
// error would relay a bucket outage into a root pass on every tick — and none
// of those failures is fixed by re-running as root.
func TestStageBlockedMatchesOnlyWriteRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		// The production shape: mkdir under a ProtectSystem=strict sandbox.
		{"EROFS via PathError", &os.PathError{Op: "mkdir", Path: "/opt/carlos/versions/abc", Err: syscall.EROFS}, true},
		{"EACCES via PathError", &os.PathError{Op: "openat", Path: "/opt/carlos/versions/abc", Err: syscall.EACCES}, true},
		{"EPERM via PathError", &os.PathError{Op: "mkdir", Path: "/opt/carlos/versions/abc", Err: syscall.EPERM}, true},
		// Wrapped, because the pass wraps before it reports.
		{"wrapped EROFS", fmt.Errorf("stage abc: %w", &os.PathError{Op: "mkdir", Err: syscall.EROFS}), true},

		// Everything a root pass would fail at identically.
		{"not exist", fs.ErrNotExist, false},
		{"bad signature", errors.New("manifest signature does not verify"), false},
		{"sha mismatch", errors.New("artifact sha256 mismatch"), false},
		{"bucket 403", errors.New("operation error S3: GetObject, api error AccessDenied"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stageBlocked(tc.err); got != tc.want {
				t.Errorf("stageBlocked(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// The option must be opt-in: every existing caller and test passes no
// OnStageBlocked, and those calls must behave exactly as they always have.
func TestOnStageBlockedUnsetByDefault(t *testing.T) {
	var c passConfig
	if c.stageBlocked != nil {
		t.Fatal("passConfig.stageBlocked must default to nil")
	}
	called := false
	OnStageBlocked(func(string, string, error) { called = true })(&c)
	if c.stageBlocked == nil {
		t.Fatal("OnStageBlocked did not set the hook")
	}
	c.stageBlocked("h", "v", syscall.EROFS)
	if !called {
		t.Error("hook not invoked")
	}
}

// A pass that is about to relay a blocked live swap to the root pass must not
// also print "repoint failed": the relay is the handling, not a failure. The
// same refusal with no relay hook still prints it.
func TestRelayedRepointDoesNotPrintFailure(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("requires Unix directory permissions enforced for a non-root user")
	}
	ctx := context.Background()
	const host = "quiet.example.com"
	run := func(opts ...PassOption) (out string, live string) {
		s := NewDirStore(t.TempDir())
		priv, pub := testKeys(t)
		opt := t.TempDir()
		reg := testRegistry(t)
		t.Cleanup(func() { reg.Close() })
		for _, ver := range []string{"v1", "v2"} {
			shipRelease(t, s, "bab", "myapp", ver, adoptPlatform, []byte(ver))
		}
		if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
			t.Fatal(err)
		}
		addRoute(t, reg, host, "myapp", "canary/x", false)
		if err := Pass(ctx, reg, s, pub, opt, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := ensureStagedChecked(ctx, s, opt, "bab", "myapp", "v2", host, stageCheck{}); err != nil {
			t.Fatal(err)
		}
		if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
			t.Fatal(err)
		}
		live = filepath.Dir(LiveLink(opt, host))
		t.Cleanup(func() { os.Chmod(live, 0o755) })
		if err := os.Chmod(live, 0o555); err != nil {
			t.Fatal(err)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdout
		os.Stdout = w
		perr := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, opts...)
		os.Stdout = old
		w.Close()
		b, _ := io.ReadAll(r)
		r.Close()
		if perr != nil {
			t.Fatal(perr)
		}
		return string(b), live
	}

	var relayed int
	out, _ := run(OnStageBlocked(func(string, string, error) { relayed++ }))
	if relayed != 1 {
		t.Fatalf("relays = %d, want 1", relayed)
	}
	if strings.Contains(out, "repoint failed") {
		t.Errorf("relayed refusal still printed a repoint failure:\n%s", out)
	}

	out, _ = run()
	if !strings.Contains(out, "repoint failed") {
		t.Errorf("an unrelayed refusal must still print a repoint failure:\n%s", out)
	}
}
