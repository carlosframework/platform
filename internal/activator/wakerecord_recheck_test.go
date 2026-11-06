//go:build linux

package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// Astra's review of zdd-owed-items. P1: the pending record is a bucket
// write, and the lease, a fence or the attempt can change while it runs, so
// the exec is decided again after it. P2: a nested seed writes its
// obligation before its record, so an obligation that fails records
// nothing.

// P1, the exec gate: a gate that passes before the write and refuses after
// it (the attempt superseded during the PUT) starts nothing, at both seams
// that carry a gate.
func TestAnExecGateRefusingDuringTheRecordStartsNothing(t *testing.T) {
	for _, seam := range []string{"runExecGate", "launchGate"} {
		t.Run(seam, func(t *testing.T) {
			var superseded atomic.Bool
			superseding := errors.New("attempt superseded")
			gate := func() error {
				if superseded.Load() {
					return superseding
				}
				return nil
			}
			writes := 0
			write := func() error { writes++; superseded.Store(true); return nil }
			ctx := withPendingRecord(withExecGate(context.Background(), gate), "v1", write, nil)
			var err error
			if seam == "runExecGate" {
				err = runExecGate(ctx)
			} else {
				err = (&ExecBackend{ServedPools: eligibleSharedPools}).launchGate(ctx, "one.example.com")()
			}
			if !errors.Is(err, superseding) {
				t.Fatalf("%s = %v, want the gate's refusal after the record", seam, err)
			}
			if writes != 1 {
				t.Fatalf("%d writes, want 1", writes)
			}
		})
	}
}

// P1, the fence: a maintenance fence raised while a cold wake's record is
// being written starts nothing, at the seed and at the spawn.
func TestAFenceRaisedDuringTheRecordStartsNothing(t *testing.T) {
	t.Parallel()
	for _, seeded := range []bool{false, true} {
		name := "spawn"
		if seeded {
			name = "seed"
		}
		t.Run(name, func(t *testing.T) {
			a, b := identityActivator(t, "v1")
			b.restoreFresh = seeded
			rt := identityRoute(t, "one.example.com")
			if seeded {
				rt.Seed = `["seed"]`
			}
			l := &execLog{}
			a.BeforeExec = func(ctx context.Context, host, build string) error {
				a.mu.Lock()
				if a.fences == nil {
					a.fences = map[string]uint64{}
				}
				a.fences[host] = 7 // a maintenance fence lands mid-write
				a.mu.Unlock()
				return l.hook(ctx, host, build)
			}
			_, err := a.beginRequest(context.Background(), rt)
			if !errors.Is(err, ErrFenced) {
				t.Fatalf("wake = %v, want ErrFenced", err)
			}
			if b.startCount() != 0 || b.seedCount() != 0 {
				t.Fatalf("started %d, seeded %d after a fence raised during the record", b.startCount(), b.seedCount())
			}
			if calls, _, _ := l.seen(); !slices.Equal(calls, []string{"one.example.com@v1"}) {
				t.Fatalf("records %v, want the one write that ran", calls)
			}
		})
	}
}

// P2: a nested seed whose obligation cannot be written records nothing and
// asks root for nothing; a nested seed whose record fails discharges the
// obligation it wrote, keeps the database, and asks root for nothing.
func TestANestedSeedWritesItsObligationBeforeItsRecord(t *testing.T) {
	seedOnce := func(t *testing.T, plant func(rt registry.Route), fail bool) (*fakeControl, registry.Route, []string, error) {
		t.Helper()
		ctl := &fakeControl{seed: instancectl.SeedResponse{InvocationID: "s1", Result: "success", Status: "0", Code: "exited"}}
		b, rt := nestedBackend(t, ctl, &fakeUnit{})
		b.Control = identityControl{ctl}
		rt.Seed = `["seed"]`
		stageVersion(t, b, rt.Host, "vA", "exit 0\n")
		id, err := b.LiveIdentity(context.Background(), rt)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0o755); err != nil {
			t.Fatal(err)
		}
		plant(rt)
		var records []string
		write := func() error {
			records = append(records, id.Version)
			if fail {
				return errBuildStateUnwritten
			}
			return nil
		}
		ctx := withPendingRecord(context.Background(), id.Version, write, nil)
		err = b.SeedExe(ctx, rt, id)
		return ctl, rt, records, err
	}

	t.Run("the obligation fails", func(t *testing.T) {
		ctl, _, recs, err := seedOnce(t, func(rt registry.Route) {
			// An earlier seed's unanswered obligation refuses this one.
			if err := os.WriteFile(rt.DBPath+seedUnprovenSuffix, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false)
		if !errors.Is(err, ErrSeedUnproven) {
			t.Fatalf("SeedExe = %v, want the obligation's refusal", err)
		}
		if len(recs) != 0 {
			t.Fatalf("records %v, want none: no seed ran", recs)
		}
		if ctl.joined() != "" {
			t.Fatalf("root was asked:\n%s", ctl.joined())
		}
	})

	t.Run("the record fails", func(t *testing.T) {
		ctl, rt, recs, err := seedOnce(t, func(rt registry.Route) {
			if err := os.WriteFile(rt.DBPath, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true)
		if !errors.Is(err, errBuildStateUnwritten) {
			t.Fatalf("SeedExe = %v, want the record's refusal", err)
		}
		if len(recs) != 1 {
			t.Fatalf("records %v, want one attempt", recs)
		}
		if _, err := os.Stat(rt.DBPath + seedUnprovenSuffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the obligation stayed after a refused record: %v", err)
		}
		if raw, err := os.ReadFile(rt.DBPath); err != nil || string(raw) != "data" {
			t.Fatalf("the database was touched: %q, %v", raw, err)
		}
		if ctl.joined() != "" {
			t.Fatalf("root was asked:\n%s", ctl.joined())
		}
	})
}
