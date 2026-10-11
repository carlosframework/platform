package host

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/registry"
)

type fakeKeyBackfiller struct {
	got   map[string]activator.InstanceKeyOutcome
	err   map[string]error
	asked []string
}

func (f *fakeKeyBackfiller) BackfillInstanceKey(_ context.Context, rt registry.Route) (activator.InstanceKeyOutcome, error) {
	f.asked = append(f.asked, rt.Host)
	return f.got[rt.Host], f.err[rt.Host]
}

func TestBackfillInstanceKeysWritesOnlyReadyActivatorInstances(t *testing.T) {
	ready := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", App: "shop", Status: "ready", Socket: "/run/carlos/" + host + ".sock"}
	}
	held := ready("moving.example.com")
	held.Status = "moving"
	landing := ready("landing.example.com")
	landing.Status = "landing"
	provisioning := ready("new.example.com")
	provisioning.Status = "provisioning"
	unit := ready("unit.example.com")
	unit.Backing = registry.BackingUnit
	alias := ready("alias.example.com")
	alias.Platform = true
	sidecar := ready("worker.example.com")
	sidecar.Kind = "sidecar"
	addr := ready("addr.example.com")
	addr.Socket, addr.Addr = "", "127.0.0.1:8444"
	replica := ready("shop-au.example.com")
	replica.Replica = true
	f := &fakeKeyBackfiller{
		got: map[string]activator.InstanceKeyOutcome{"shop.example.com": activator.InstanceKeyMinted, "old.example.com": activator.InstanceKeyPresent, "cfg.example.com": activator.InstanceKeyFromConfig},
		err: map[string]error{"bad.example.com": errors.New("read: permission denied")},
	}
	st := backfillInstanceKeys(t.Context(), []registry.Route{ready("shop.example.com"), ready("old.example.com"), ready("cfg.example.com"), ready("bad.example.com"), held, landing, provisioning, unit, alias, sidecar, addr, replica}, f)
	if len(f.asked) != 4 {
		t.Fatalf("asked %v, want only the four ready activator instances", f.asked)
	}
	if st != (instanceKeyBackfill{Minted: 1, Present: 1, FromConfig: 1, Failed: 1, Skipped: 8}) {
		t.Fatalf("stats = %+v", st)
	}
}

// A refusal (a fenced or conflicting row) answers InstanceKeyPresent
// together with its error (activator.BackfillInstanceKey). The error
// decides: the row is a failure, never "present", or the rollout check
// would read a host whose key was never written as ready.
func TestBackfillInstanceKeysCountsARefusalAsFailedNotPresent(t *testing.T) {
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.example.com.sock"}
	f := &fakeKeyBackfiller{
		got: map[string]activator.InstanceKeyOutcome{rt.Host: activator.InstanceKeyPresent},
		err: map[string]error{rt.Host: errors.New("not backfilled: layout migration in flight")},
	}
	st := backfillInstanceKeys(t.Context(), []registry.Route{rt}, f)
	if st != (instanceKeyBackfill{Failed: 1}) {
		t.Fatalf("stats = %+v, want the refusal counted as failed only", st)
	}
}

// A host with no own env file has never been started on this box: nothing
// is created, and the pass counts it on its own line.
func TestBackfillInstanceKeysCountsAHostNeverStartedHere(t *testing.T) {
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.example.com.sock"}
	f := &fakeKeyBackfiller{got: map[string]activator.InstanceKeyOutcome{rt.Host: activator.InstanceKeyNoEnvFile}}
	st := backfillInstanceKeys(t.Context(), []registry.Route{rt}, f)
	if st != (instanceKeyBackfill{NoEnvFile: 1}) {
		t.Fatalf("stats = %+v", st)
	}
}

// A row whose configuration is on its way (activator.ErrInstanceKeyDeferred)
// is counted apart from a failure: not minted by design, and found at its
// next start. The whole pass runs under one budget, so a bucket that is
// down costs the pass at most instanceKeyBackfillBudget, not one read's
// timeout per row.
func TestBackfillInstanceKeysCountsADeferredRowApartWithinOneBudget(t *testing.T) {
	ready := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Status: "ready", Socket: "/run/carlos/" + host + ".sock"}
	}
	var deadlines []time.Time
	f := keyBackfillFunc(func(ctx context.Context, rt registry.Route) (activator.InstanceKeyOutcome, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("%s: the backfill's context has no deadline", rt.Host)
		}
		deadlines = append(deadlines, d)
		if rt.Host == "waiting.example.com" {
			return activator.InstanceKeyFailed, fmt.Errorf("%w: its configuration sets CARLOS_INSTANCE_KEY", activator.ErrInstanceKeyDeferred)
		}
		return activator.InstanceKeyMinted, nil
	})
	st := backfillInstanceKeys(context.Background(), []registry.Route{ready("waiting.example.com"), ready("shop.example.com")}, f)
	if st != (instanceKeyBackfill{Minted: 1, Deferred: 1}) {
		t.Fatalf("stats = %+v, want one minted and one waiting", st)
	}
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || time.Until(deadlines[0]) > instanceKeyBackfillBudget {
		t.Fatalf("deadlines %v, want one budget shared by both rows", deadlines)
	}
}

// keyBackfillFunc is a backfiller made of one function.
type keyBackfillFunc func(context.Context, registry.Route) (activator.InstanceKeyOutcome, error)

func (f keyBackfillFunc) BackfillInstanceKey(ctx context.Context, rt registry.Route) (activator.InstanceKeyOutcome, error) {
	return f(ctx, rt)
}

// Task 6 ruling (K1): the start sequence is activatorStart's, so the two
// guards runAgent cannot be tested for are pinned here. A claim box starts
// and nothing else: no sweep, no recovery, no backfill (ruling 7). A legacy
// box sweeps, recovers, backfills, publishes the pass and then starts, in
// that order: the backfill after every journal is settled and before the
// pass is published or anything wakes. A route list that fails skips the
// backfill only; the pass is still published and the service still starts.
func TestActivatorStartBackfillsOnlyALegacyBoxBetweenRecoveryAndPublish(t *testing.T) {
	ready := registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.example.com.sock"}
	for _, tc := range []struct {
		name    string
		claims  bool
		listErr error
		want    []string
	}{
		{"legacy box", false, nil, []string{"sweep", "recover", "backfill", "publish", "start"}},
		{"legacy box, routes unreadable", false, errors.New("db locked"), []string{"sweep", "recover", "publish", "start"}},
		{"claim box", true, nil, []string{"start"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			note := func(e string) { events = append(events, e) }
			activatorStart{
				Claims:  tc.claims,
				Sweep:   func(context.Context) error { note("sweep"); return nil },
				Recover: func(context.Context, bool) *layout.Pass { note("recover"); return nil },
				Routes:  func() ([]registry.Route, error) { return []registry.Route{ready}, tc.listErr },
				Keys: keyBackfillFunc(func(context.Context, registry.Route) (activator.InstanceKeyOutcome, error) {
					note("backfill")
					return activator.InstanceKeyMinted, nil
				}),
				Publish: func(*layout.Pass) { note("publish") },
				Start:   func() { note("start") },
			}.Run(context.Background())
			if !reflect.DeepEqual(events, tc.want) {
				t.Fatalf("events = %v, want %v", events, tc.want)
			}
		})
	}
}
