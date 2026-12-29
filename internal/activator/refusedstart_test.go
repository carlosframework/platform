package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// refusedStartBackend starts an unclaimed wake's settled build on
// launchBackend's REAL ExecBackend until served is set, and on the fake
// from then on.
type refusedStartBackend struct {
	*launchBackend
	id     release.StagedIdentity
	served bool
	ctx    context.Context // the last real start's
}

func (b *refusedStartBackend) identityFor(registry.Route) identityBackend { return b }

func (b *refusedStartBackend) LiveVersion(string) (string, error) { return b.id.Version, nil }

func (b *refusedStartBackend) LiveIdentity(context.Context, registry.Route) (release.StagedIdentity, error) {
	return b.id, nil
}

func (b *refusedStartBackend) StartGenExe(ctx context.Context, rt registry.Route, n uint64, perGen bool, id release.StagedIdentity) (Proc, Gen, error) {
	if b.served {
		return b.fakeSwapBackend.StartGenExe(ctx, rt, n, perGen, id)
	}
	b.ctx = ctx
	return b.eb.StartGenExe(ctx, b.rt, n, perGen, id)
}

func (b *refusedStartBackend) Layout(registry.Route) (Layout, string) { return b.eb.Layout(b.rt) }

func newRefusedStart(t *testing.T, layout string) (*Service, *refusedStartBackend, string) {
	t.Helper()
	lb := newLaunchBackend(t, layout, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	mark := filepath.Join(t.TempDir(), "ran")
	b := &refusedStartBackend{launchBackend: lb, id: markerScript(t, t.TempDir(), "v1", mark)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	return a, b, mark
}

type fenceAnswer struct {
	proof *StopEvidence
	err   error
}

// fenceDuring fences host from another goroutine and returns once the fence
// has cancelled ctx, the caller's launch.
func fenceDuring(t *testing.T, a *Service, ctx context.Context, host string) <-chan fenceAnswer {
	got := make(chan fenceAnswer, 1)
	go func() {
		proof, err := a.FenceAndStop(maintenanceContext(t, 5*time.Second), host, 1)
		got <- fenceAnswer{proof, err}
	}()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Error("the fence never cancelled the launch")
	}
	return got
}

// amadan #2198: a fence that lands while a wake's build record is being
// written cancels that write, and the launch is refused with nothing run.
// The host's stop is known then, in either layout, so that fence has its
// proof, and so has the next start's own clean stop. Before the fix a flat
// launch left the host's stop uncertain for as long as the agent ran.
func TestAStartRefusedAtItsBuildRecordLeavesNoUncertainStop(t *testing.T) {
	for _, layout := range []string{"flat", "nested"} {
		t.Run(layout, func(t *testing.T) {
			a, b, mark := newRefusedStart(t, layout)
			rt := testRoute("one.example.com")
			var fenced <-chan fenceAnswer
			a.BeforeExec = func(ctx context.Context, host, _ string) error {
				fenced = fenceDuring(t, a, ctx, host)
				return ctx.Err()
			}
			_, err := a.beginRequest(t.Context(), rt)
			if !errors.Is(err, errBuildStateUnwritten) || !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("wake = %v, want its build record's write cancelled", err)
			}
			if b.launched(t, b.id, mark) {
				t.Fatal("the refused build ran")
			}
			if got := <-fenced; got.err != nil || got.proof == nil {
				t.Errorf("the fence that refused the start = %v, %v, want proof", got.proof, got.err)
			}
			if a.StopUncertain(rt.Host) {
				t.Error("a start that ran nothing left the host's stop uncertain")
			}
			if n := b.releaseCount(); n != 1 {
				t.Errorf("the lease was released %d times, want once", n)
			}

			// The next start serves, and is stopped cleanly.
			if !a.LiftFence(rt.Host, 1) {
				t.Fatal("the fence did not lift")
			}
			a.BeforeExec, b.served = nil, true
			release, err := a.beginRequest(t.Context(), rt)
			if err != nil {
				t.Fatal(err)
			}
			release()
			if proof, err := a.FenceAndStop(maintenanceContext(t, 5*time.Second), rt.Host, 2); err != nil || proof == nil {
				t.Errorf("the next start's clean stop = %v, %v, want proof", proof, err)
			}
		})
	}
}

// A brand-new instance's seed ran in this wake before its start was
// refused. On the flat layout a helper the seed forked is still in the host
// cgroup, proven by nothing, so the refused start is no evidence of a stop.
// A nested seed's unit is stopped and proven by the seed itself.
func TestARefusedStartAfterAFlatSeedProvesNoStop(t *testing.T) {
	for layout, uncertain := range map[string]bool{"flat": true, "nested": false} {
		t.Run(layout, func(t *testing.T) {
			a, b, mark := newRefusedStart(t, layout)
			b.restoreFresh = true
			rt := testRoute("one.example.com")
			rt.Seed = "demo"
			// The seed's exec writes the wake's record; the start's gate then
			// asks only whether the wake may go on, and the fence is in.
			a.BeforeExec = func(context.Context, string, string) error { return nil }
			var fenced <-chan fenceAnswer
			b.eb.launchHook = onCall(1, func() { fenced = fenceDuring(t, a, b.ctx, rt.Host) })
			if _, err := a.beginRequest(t.Context(), rt); !launchNotStarted(err) {
				t.Fatalf("wake = %v, want it refused at its launch", err)
			}
			if b.seedCount() != 1 || b.launched(t, b.id, mark) {
				t.Fatalf("fixture: %d seeds, ran %v; want one seed and no start", b.seedCount(), b.launched(t, b.id, mark))
			}
			got := <-fenced
			if errors.Is(got.err, ErrStopUnproven) != uncertain || got.proof.Matches(rt.Host, 1) == uncertain || a.StopUncertain(rt.Host) != uncertain {
				t.Fatalf("the fence's answer = %v, %v, stop uncertain %v; want uncertain %v", got.proof, got.err, a.StopUncertain(rt.Host), uncertain)
			}
			if n := b.releaseCount(); n != 1 {
				t.Errorf("the lease was released %d times, want once", n)
			}
		})
	}
}

// refusedRetryBackend refuses every start at its gate, and notes which mode
// each was asked for.
type refusedRetryBackend struct {
	*wakeRelBackend
	stateless []bool
}

func (b *refusedRetryBackend) StartStaged(_ context.Context, _ registry.Route, g Gen) (Gen, Proc, error) {
	b.stateless = append(b.stateless, g.Stateless)
	return g, nil, launchRefused{ErrFenced}
}

// A wake whose first attempt ran the seed may be tried once more in the
// other storage mode. The second attempt runs no seed, and its refused start
// must not vouch for what the first one's may have left.
func TestARefusedRetryKeepsTheFirstAttemptsSeed(t *testing.T) {
	for _, c := range []struct {
		name, seed string
		layout     Layout
		uncertain  bool
	}{
		{"flat after a seed", "demo", LayoutFlat, true},
		{"flat with no seed", "", LayoutFlat, false},
		{"nested after a seed", "demo", LayoutNested, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			shrinkVerdictFloor(t, time.Hour) // v2 is never tried, and v1 boots in its place
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
				return id.Version == "v1", "canonical-" + id.Version, nil
			}
			b := &refusedRetryBackend{wakeRelBackend: r.b}
			r.a.backend, r.b.restoreFresh = b, true
			r.b.layoutFn = func(registry.Route) (Layout, string) { return c.layout, "" }
			r.rt.Runtime, r.rt.Seed, r.rt.GoodVersion, r.rt.GoodDigest = "", c.seed, "", ""
			r.routes.set(r.rt)
			a, rt := r.a, r.rt
			if err := waitErr(t, r.wake(a)); !errors.Is(err, ErrFenced) {
				t.Fatalf("wake = %v, want its second start refused", err)
			}
			if !slices.Equal(b.stateless, []bool{true}) || b.seedCount() != len(c.seed)/4 {
				t.Fatalf("fixture: starts %v after %d seeds, want one stateless start", b.stateless, b.seedCount())
			}
			if got := a.StopUncertain(rt.Host); got != c.uncertain {
				t.Fatalf("stop uncertain %v, want %v", got, c.uncertain)
			}
		})
	}
}

// The other direction, which must never be marked: a flat launch whose
// process did start, or may have, is not "not started", however its gate
// answered before it. Only a refusal at the gate is.
func TestOnlyARefusalAtTheGateReadsAsNotStarted(t *testing.T) {
	requireUnixSockets(t)
	setKnob(t, &spawnHealthTimeout, 300*time.Millisecond)
	start := func(t *testing.T, b *ExecBackend, rt registry.Route, id release.StagedIdentity) (Proc, error) {
		ctx := withExecGate(t.Context(), func() error { return nil })
		p, _, err := b.StartGenExe(ctx, rt, 1, false, id)
		if p != nil {
			t.Cleanup(func() { _ = p.Stop(context.Background()) })
		}
		return p, err
	}
	t.Run("the process ran and exited", func(t *testing.T) {
		lb := newLaunchBackend(t, "flat", &fakeSwapBackend{fakeBackend: &fakeBackend{}})
		mark := filepath.Join(t.TempDir(), "ran")
		id := stagedScript(t, t.TempDir(), "v1", "#!/bin/sh\necho ran > '"+mark+"'\nexit 3\n")
		_, err := start(t, lb.eb, lb.rt, id)
		if err == nil || !lb.launched(t, id, mark) {
			t.Fatalf("fixture: start = %v, ran %v; want a failed start that ran", err, lb.launched(t, id, mark))
		}
		if launchNotStarted(err) {
			t.Fatalf("%v reads as not started, and it ran", err)
		}
	})
	t.Run("the exec itself failed", func(t *testing.T) {
		lb := newLaunchBackend(t, "flat", &fakeSwapBackend{fakeBackend: &fakeBackend{}})
		id := stagedScript(t, t.TempDir(), "v1", "#!/nonexistent/interpreter\n")
		if _, err := start(t, lb.eb, lb.rt, id); !errors.Is(err, os.ErrNotExist) || launchNotStarted(err) {
			t.Fatalf("start = %v: want the exec's own failure, never read as not started", err)
		}
	})
}

// A wake whose process ran leaves the host's stop uncertain or proven by
// its own cleanup, never "nothing started"; and a refused launch does not
// clear what an earlier wake left.
func TestARefusedStartKeepsAnEarlierUncertainStop(t *testing.T) {
	a := &Service{}
	const host = "one.example.com"
	earlier := &stopObservation{uncertain: true}
	a.rememberStopLocked(host, earlier)
	refused := &stopObservation{uncertain: true}
	refused.notStarted()
	refused.leaseReleased = true
	a.rememberStopLocked(host, refused)
	if a.stopHistory[host] != earlier || !a.StopUncertain(host) {
		t.Fatal("a refused start cleared an earlier uncertain stop")
	}
}
