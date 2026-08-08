package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"
)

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
