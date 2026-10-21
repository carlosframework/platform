package host

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/release"
)

func TestPlan14HistoryUnavailableAfterCaptureCannotBlockRestart(t *testing.T) {
	t.Parallel()
	e, rt, u, c, pub := plan14AdoptionFixture(t)
	h := seedHostRootHistory(t, rt)
	deps := boundRootHistory(h, c.resolve, e.root.obs)
	c.history = func() (*release.RootHistoryPass, error) { return nil, os.ErrPermission }
	linkRootHistory(deps, c, u.opt, func(string) string { return "5s" })
	prepare := deps.Prepare
	prepared := false
	deps.Prepare = func(ctx context.Context, b release.HistoryBinding, a release.HistoryAttempt, id hostwrite.Identity) error {
		if err := prepare(ctx, b, a, id); err != nil {
			return err
		}
		prepared = true
		return nil
	}
	err := release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt,
		rootRestartRouteWith(e.root.reg, u, u.opt, func(string) string { return "5s" }, nil, c),
		release.WithRootHistory(deps), release.WithRestartFailurePropagation())
	if err != nil || !prepared || len(u.effects) != 1 || u.exe != release.VersionPath(u.opt, rt.Account, "v2", rt.App) {
		t.Fatalf("history blocked captured restart: prepared=%v effects=%v error=%v", prepared, u.effects, err)
	}
}

func TestPlan14HistoryUnavailableCannotBlockCapturedRollback(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"unavailable", "missing", "malformed", "write failure"} {
		t.Run(fault, func(t *testing.T) {
			e, rt, u, c, pub := plan14AdoptionFixture(t)
			h := seedHostRootHistory(t, rt)
			deps := boundRootHistory(h, c.resolve, e.root.obs)
			c.history = func() (*release.RootHistoryPass, error) { return deps, nil }
			linkRootHistory(deps, c, u.opt, func(string) string { return "5s" })
			crash := errors.New("crash after restart")
			u.crashNew = true
			u.afterEffect = func() { panic(crash) }
			func() {
				defer func() {
					if got := recover(); got != crash {
						t.Fatalf("restart crash: %v", got)
					}
				}()
				_ = release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt,
					rootRestartRouteWith(e.root.reg, u, u.opt, func(string) string { return "5s" }, nil, c), release.WithRootHistory(deps))
			}()
			u.afterEffect = nil
			mem := h.Store.(*rollbackMemory)
			switch fault {
			case "unavailable":
				c.history = func() (*release.RootHistoryPass, error) { return nil, os.ErrPermission }
			case "missing":
				mem.files = map[string][]byte{}
			case "malformed":
				for key := range mem.files {
					mem.files[key] = []byte("{")
				}
			case "write failure":
				mem.failWrite = true
			}
			before := len(u.effects)
			err := recoverRootRestarts(t.Context(), u, u.opt, func(string) string { return "5s" }, c, hostwrite.Config{})
			if len(u.effects) != before+2 || u.props.MainPID <= 0 || u.exe != release.VersionPath(u.opt, rt.Account, "v1", rt.App) {
				t.Fatalf("history prevented authorized rollback: effects=%v error=%v", u.effects, err)
			}
			if err == nil {
				t.Fatal("unavailable history was reported as settled")
			}
			before = len(u.effects)
			_ = recoverRootRestarts(t.Context(), u, u.opt, func(string) string { return "5s" }, c, hostwrite.Config{})
			if len(u.effects) != before {
				t.Fatal("history retry repeated recovery effects")
			}
		})
	}
}
