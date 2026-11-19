//go:build linux

package activator

// The startup proof [Astra R3 3], through the real control handler
// (rootfsCtlHarness): rootfs admission opens only on a startup sweep that
// proved every leftover unit gone, and after a failed one it stays closed
// for the Service's life.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// harnessBackend is the production composition over the harness's
// ExecBackend, with the lease and the restore counted and kept off S3:
// Acquire hands out a lease whose replica is a no-op, and Restore finds
// the warm database a first boot would have.
type harnessBackend struct {
	*SplitBackend
	mu                 sync.Mutex
	acquires, restores int
}

func (b *harnessBackend) Acquire(context.Context, registry.Route) (Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.acquires++
	return noopLease{}, nil
}

// noopLease hands out a replica that does nothing: the harness's database
// replication is not this test's question.
type noopLease struct{}

func (noopLease) Replicate(context.Context, string, time.Duration) (Rep, error) {
	return noopRep{}, nil
}
func (noopLease) Release(context.Context) error { return nil }

type noopRep struct{}

func (noopRep) Err() error                  { return nil }
func (noopRep) Close(context.Context) error { return nil }

func (b *harnessBackend) Restore(context.Context, registry.Route) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restores++
	return false, nil
}

func (b *harnessBackend) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.acquires, b.restores
}

// harnessService is a Service over the harness with the overlap scheduler
// armed, a fake clock, and an idle window whose sweep runs every 100 ms
// once Start is called.
func harnessService(t *testing.T, h *rootfsCtlHarness) (*Service, *harnessBackend, *fakeClock, *registry.Registry) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	hb := &harnessBackend{SplitBackend: productionBackend(t, h.eb)}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: 400 * time.Millisecond}, hb, reg)
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	a.now = clk.now
	a.gens = true
	a.ArmRootfs() // the scheduler armed on this boot; the sweep is the question
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	return a, hb, clk, reg
}

// startupSweep is what internal/host's startup sweep wrapper does with the
// answer (TestStartupSweepMarksOnlyWhenClean holds the wrapper itself):
// MarkRootfsSwept on a clean sweep and never otherwise.
func startupSweepFor(a *Service, h *rootfsCtlHarness) error {
	_, err := h.client.Sweep(context.Background())
	if err == nil {
		a.MarkRootfsSwept()
	}
	return err
}

// TestRootfsAdmissionWaitsForTheStartupProof: a replaced Service over the
// real control handler whose startup sweep answers Failed for a leftover
// rootfs cmd unit (its cgroup populated, its stop refused). The readiness
// probes pass, yet a request, a wake that did not come through begin and
// a RunCmd cause no Acquire, no Restore and no launch (errRootfsUnswept).
// Admission stays closed for the Service's life, through Start's own
// sweeper: the row is due, so every sweep tries to wake it and is refused
// before the lease; after the leftover ends, an hour of fake time and many
// sweeps later, still no Acquire and no second unit sweep. A new Service whose startup sweep is clean wakes the
// instance on the next request, through the rootfs generation unit. Task 8
// adds the resident tick's row.
func TestRootfsAdmissionWaitsForTheStartupProof(t *testing.T) {
	h := newRootfsCtlHarness(t)
	leftover := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	h.leave(leftover, true)
	h.runProbes()

	a, hb, clk, reg := harnessService(t, h)
	if err := reg.Upsert(h.rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(h.rt.Host, clk.now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	// startActivator's order: the sweep, then Start.
	if err := startupSweepFor(a, h); err == nil {
		t.Fatal("the sweep proved a unit whose stop failed gone")
	}
	startupStops := len(h.callsLike("stop "))
	a.Start()
	sweeps := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			clk.advance(time.Minute)
			last := a.LastSweep()
			waitFor(t, "the sweeper to run", func() bool { return a.LastSweep().After(last) })
		}
	}
	sweeps(3)
	a.rootfsGateMu.Lock()
	seen := a.rootfsRefusedSeen[h.rt.Host]
	a.rootfsGateMu.Unlock()
	if !strings.Contains(seen, "startup sweep did not prove") {
		t.Fatalf("the sweeper's due wake was not refused by the latch (last refusal %q)", seen)
	}
	refused := func(when string) {
		t.Helper()
		if _, err := a.beginRequest(context.Background(), h.rt); !errors.Is(err, errRootfsUnswept) {
			t.Fatalf("%s: request = %v, want errRootfsUnswept", when, err)
		}
		// The wake that did not come through begin is the sweeper's own
		// due wake (above); a request or a run may coalesce on it.
		_, err := a.RunCmd(context.Background(), h.rt, CmdSpec{RunID: "r1", Args: []string{"true"}})
		var we *CmdWakeError
		if !errors.As(err, &we) || !errors.Is(err, errRootfsUnswept) {
			t.Fatalf("%s: RunCmd = %v, want a wake error carrying errRootfsUnswept", when, err)
		}
		if acq, res := hb.counts(); acq != 0 || res != 0 {
			t.Fatalf("%s: acquires %d, restores %d", when, acq, res)
		}
		if starts := h.rootfsStarts(); len(starts) != 0 {
			t.Fatalf("%s: root started %v", when, starts)
		}
		if files := h.launchFiles(); len(files) != 0 {
			t.Fatalf("%s: launch files written: %v", when, files)
		}
	}
	refused("after the failed sweep")

	h.release(leftover)
	sweeps(60)
	refused("an hour after the leftover ended")
	if sweeps := h.requested("POST /sweep"); sweeps != 1 {
		t.Fatalf("the box swept %d times; a sweep after Start would stop this agent's own units", sweeps)
	}
	if stops := len(h.callsLike("stop ")); stops != startupStops {
		t.Fatalf("stop calls grew from %d to %d after Start", startupStops, stops)
	}

	// The agent restarts and its startup sweep is clean.
	b, hb2, _, _ := harnessService(t, h)
	if err := startupSweepFor(b, h); err != nil {
		t.Fatalf("the second startup sweep: %v", err)
	}
	h.serveGenerations()
	done, err := b.beginRequest(context.Background(), h.rt)
	if release.BoxPlatform() != "linux-arm64" {
		// Root stages rootfs images for linux-arm64 alone (a rootfs
		// manifest carries only release.RootfsArtifactKey), so on this
		// box the staged manifest names no image for it: after the
		// admission, the lease and the restore, the wake's release
		// decision reads the declared processes (Group R, R3) and refuses
		// there, before root's /start. On a linux-arm64 box the wake
		// serves (below).
		if !errors.Is(err, errRootfsRefused) || !strings.Contains(err.Error(), "a rootfs release carries one artifact") {
			t.Fatalf("after a clean sweep on %s: %v, want the staged manifest's refusal", release.BoxPlatform(), err)
		}
		if acq, res := hb2.counts(); acq != 1 || res != 1 || h.requested("POST /start") != 0 {
			t.Fatalf("acquires %d, restores %d, /start asked %d times: the admission did not open, or the start ran", acq, res, h.requested("POST /start"))
		}
		return
	}
	if err != nil {
		t.Fatalf("after a clean sweep: %v", err)
	}
	done()
	starts := h.rootfsStarts()
	if acq, _ := hb2.counts(); acq != 1 || len(starts) != 1 {
		t.Fatalf("acquires %d, root starts %v: want one wake through one unit", acq, starts)
	}
	if g, _ := b.genStateForTest(h.rt.Host); instancectl.RootfsGenUnitName(h.rt.Host, g.N) != starts[0] {
		t.Fatalf("serving generation %d, but root started %s", g.N, starts[0])
	}
}
