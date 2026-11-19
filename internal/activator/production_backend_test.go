package activator

// The production composition (internal/host/agent.go builds the Service
// over a SplitBackend whose fields promote nothing), so every interface
// Plan 3 adds must be implemented on SplitBackend itself [Astra R1 4].

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// productionBackend is the composition agent.go builds: eb on the exec
// side, a UnitBackend on the unit side.
func productionBackend(t *testing.T, eb *ExecBackend) *SplitBackend {
	t.Helper()
	return &SplitBackend{Exec: eb, Unit: &UnitBackend{OptDir: eb.OptDir}}
}

// TestProductionBackendImplementsRootfsSeams: the production composition
// satisfies every interface Plan 3 adds, and a unit-backed row is refused
// by each. Task D (ProcessReader), R1 (ReleaseBackend) and W1
// (RootfsWorkerBackend) add their rows.
func TestProductionBackendImplementsRootfsSeams(t *testing.T) {
	t.Parallel()
	eb, _ := newRootfsBackend(t)
	var b Backend = productionBackend(t, eb)
	unit := rootfsRoute(eb)
	unit.Backing = registry.BackingUnit
	rows := map[string]func() error{
		"rootfsStartable": func() error {
			s, ok := b.(rootfsStartable)
			if !ok {
				t.Fatal("SplitBackend is not a rootfsStartable")
			}
			return s.rootfsStartable(context.Background(), unit)
		},
		"rootfsDBPlacer": func() error {
			p, ok := b.(rootfsDBPlacer)
			if !ok {
				t.Fatal("SplitBackend is not a rootfsDBPlacer")
			}
			return p.PlaceRootfsDB(context.Background(), unit)
		},
		"rootfsFirstBootMarker": func() error {
			m, ok := b.(rootfsFirstBootMarker)
			if !ok {
				t.Fatal("SplitBackend is not a rootfsFirstBootMarker")
			}
			if _, err := m.RootfsInitialized(context.Background(), unit); !errors.Is(err, errNoRootfsMarker) {
				t.Errorf("RootfsInitialized on a unit row = %v, want errNoRootfsMarker", err)
			}
			return m.WriteRootfsMarker(context.Background(), unit)
		},
		"ProcessReader": func() error {
			r, ok := b.(ProcessReader)
			if !ok {
				t.Fatal("SplitBackend is not a ProcessReader")
			}
			procs, err := r.Processes(unit, stagedRootfsIdentity(t, eb, "v2"))
			if procs != nil {
				t.Errorf("Processes on a unit row answered %v", procs)
			}
			return err
		},
		// R1a: both release methods refuse, and StartRelease hands back no
		// unit, so nothing ran.
		"ReleaseBackend": func() error {
			r, ok := b.(ReleaseBackend)
			if !ok {
				t.Fatal("SplitBackend is not a ReleaseBackend")
			}
			if env, err := r.ReleaseEnv(context.Background(), unit); env != nil || !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
				t.Errorf("ReleaseEnv on a unit row = %v, %v; want a marked errNoRootfsControl", env, err)
			}
			u, err := r.StartRelease(context.Background(), unit, stagedRootfsIdentity(t, eb, "v2"), nil, io.Discard)
			if u != nil {
				t.Errorf("StartRelease on a unit row returned a unit")
			}
			return err
		},
		// W1a: both worker methods refuse, LaunchRootfsWorker hands back no
		// handle, and RootfsWorkerGone's refusal is never the proof.
		"RootfsWorkerBackend": func() error {
			w, ok := b.(RootfsWorkerBackend)
			if !ok {
				t.Fatal("SplitBackend is not a RootfsWorkerBackend")
			}
			id := stagedRootfsIdentity(t, eb, "v2")
			g := Gen{N: 7, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest}
			if p, err := w.LaunchRootfsWorker(context.Background(), unit, "jobs", g, &fakeProc{}); p != nil || !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
				t.Errorf("LaunchRootfsWorker on a unit row = %v, %v; want a marked errNoRootfsControl", p, err)
			}
			return w.RootfsWorkerGone(context.Background(), unit, "jobs")
		},
	}
	for name, refusal := range rows {
		if err := refusal(); err == nil {
			t.Errorf("%s: a unit-backed rootfs row was not refused", name)
		}
	}
	if err := rows["rootfsStartable"](); !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("rootfsStartable on a unit row = %v, want a marked errNoRootfsControl", err)
	}
	if err := rows["rootfsDBPlacer"](); !errors.Is(err, errNoRootfsDB) {
		t.Errorf("PlaceRootfsDB on a unit row = %v, want errNoRootfsDB", err)
	}
	if err := rows["rootfsFirstBootMarker"](); !errors.Is(err, errNoRootfsMarker) {
		t.Errorf("WriteRootfsMarker on a unit row = %v, want errNoRootfsMarker", err)
	}
	if err := rows["ProcessReader"](); !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("Processes on a unit row = %v, want a marked errNoRootfsControl", err)
	}
	if err := rows["ReleaseBackend"](); !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("StartRelease on a unit row = %v, want a marked errNoRootfsControl", err)
	}
	if err := rows["RootfsWorkerBackend"](); !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("RootfsWorkerGone on a unit row = %v, want a marked errNoRootfsControl", err)
	}
	// An exec row is forwarded: the exec side's own answers.
	if err := b.(rootfsStartable).rootfsStartable(context.Background(), rootfsRoute(eb)); err != nil {
		t.Errorf("rootfsStartable on the exec side's passing row = %v", err)
	}
}

// countingSplit is the production composition with the lease and the
// restore counted (and refused: nothing here may reach S3).
type countingSplit struct {
	*SplitBackend
	mu                 sync.Mutex
	acquires, restores int
}

func (b *countingSplit) Acquire(context.Context, registry.Route) (Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.acquires++
	return nil, errors.New("no lease in this test")
}

func (b *countingSplit) Restore(context.Context, registry.Route) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restores++
	return false, errors.New("no restore in this test")
}

// Through the production composition: an ExecBackend whose rootfs probe
// fails refuses the wake before Acquire (the early gate reaches the exec
// side through SplitBackend), and a unit-backed rootfs row is refused by
// SplitBackend's own rootfsStartable.
func TestRootfsGatesThroughTheProductionBackend(t *testing.T) {
	eb, ctl := newRootfsBackend(t)
	eb.RootfsOK = func(context.Context) error { return errors.New("root-image fail") }
	cb := &countingSplit{SplitBackend: productionBackend(t, eb)}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, cb, nil)
	a.gens = true
	armRootfsForTest(a)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	rt := rootfsRoute(eb)
	for _, wake := range []func() error{
		func() error { _, err := a.beginRequest(context.Background(), rt); return err },
		func() error { return dueWake(a, rt) },
	} {
		err := wake()
		if err == nil || !errors.Is(err, errRootfsNotAdmitted) || !errors.Is(err, errRootfsRefused) {
			t.Fatalf("wake = %v, want the probe's refusal before the lease", err)
		}
	}
	if cb.acquires != 0 || cb.restores != 0 {
		t.Fatalf("acquires %d, restores %d: the refusal came after the lease", cb.acquires, cb.restores)
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v", calls)
	}
	unit := rt
	unit.Backing = registry.BackingUnit
	if err := cb.rootfsStartable(context.Background(), unit); !errors.Is(err, errNoRootfsControl) {
		t.Fatalf("a unit-backed rootfs row: %v, want errNoRootfsControl", err)
	}
}
