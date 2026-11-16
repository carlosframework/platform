package host

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// The cut's staging lease is released with a bounded context on every
// path: when the staging writer or the mirror cannot be built right after
// the lease is taken, as on the normal release (releaseLease's 10 s).
func TestCutReleasesStagingLeaseBoundedOnError(t *testing.T) {
	for _, fail := range []string{"staging", "mirror"} {
		t.Run(fail, func(t *testing.T) {
			h := newCutHarness(t)
			h.ready(t)
			// Stopped, with execution given up: the next pass is the final
			// round, which takes the cut's own lease (cutRun.lease). The
			// requested phase's source round has a lease of its own.
			h.crashAt = "after-exec-none"
			h.cut(t)
			h.crashPass(t)
			if m := h.move(t); m.CutPhase != provision.CutStopped {
				t.Fatalf("the fixture did not stop: %+v", m)
			}
			var released []time.Duration
			h.cfg.StagingLease = func(context.Context, string, string) (moves.SafeUntilGuard, func(context.Context) error, error) {
				return h.lease, func(ctx context.Context) error {
					d, ok := ctx.Deadline()
					if !ok {
						released = append(released, -1)
						return nil
					}
					released = append(released, time.Until(d))
					return nil
				}, nil
			}
			broken := errors.New("injected " + fail + " failure")
			switch fail {
			case "staging":
				h.cfg.Staging = func(context.Context, string) (lease.StagingWriter, error) { return nil, broken }
			case "mirror":
				h.cfg.Mirror = func(context.Context, string) (lease.MirrorStore, error) { return nil, broken }
			}
			h.freshWorker() // the worker memoizes its staging writer and mirrors
			_ = movesPass(context.Background(), h.s, h.w())
			if m := h.move(t); m.CutPhase != provision.CutStopped {
				t.Fatalf("the failed final round moved the cut on: %+v", m)
			}
			if len(released) != 1 {
				t.Fatalf("the lease was released %d times, want once", len(released))
			}
			if d := released[0]; d <= 0 || d > 10*time.Second {
				t.Fatalf("released with deadline %v away, want a bound of at most 10s", d)
			}
		})
	}
}
