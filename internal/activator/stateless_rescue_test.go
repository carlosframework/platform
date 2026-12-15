package activator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// rescueRig is a wake rig whose backend answers the live build.
type rescueRig struct {
	*wakeRelRig
	b     *capturedWakeBackend
	store *replicaReleaseStore
}

// tie ties the instance to this box under a record that pins pin, which the
// route row does not carry.
func (r *rescueRig) tie(pin string) { r.tiePinning(func() string { return pin }) }

// refused reports whether the first attempt has been refused its restore.
func (r *rescueRig) refused() bool {
	_, restores, _ := r.b.counts()
	return restores > 0
}

func (r *rescueRig) tiePinning(pin func() string) {
	r.rt.Assigned, r.rt.Moved = "2026-12-14T09:00:00Z", true
	r.routes.set(r.rt)
	rec := provision.Record{Schema: 1, Host: r.rt.Host, Account: r.rt.Account, App: r.rt.App, Region: r.rt.Region, Channel: r.rt.Channel,
		Environment: r.rt.Environment, Runtime: r.rt.Runtime, CreatedAt: time.Unix(1, 0), FleetBox: "box-a", FleetBoxAt: r.rt.Assigned, FleetBoxMoved: true}
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "box-a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		now := rec
		now.ReplicaDeploy, now.Pin = r.store.snapshot(), pin()
		return &now, nil
	}}
}

// A refused start with swaps off (#1969): the row served v1, a build with a
// database, was tied to this box, and Restore refuses it for want of a saved
// copy. The live link now names v2. Only a verified stateless v2 the box may
// run starts; every other answer keeps the refusal.
func TestRefusedStartIsRescuedByAStatelessBuild(t *testing.T) {
	refused := emptyStartRefusal{host: "shop.example.com", setAside: "none"}
	gateErr := errors.New("v2 is held down")
	for _, tc := range []struct {
		name  string
		set   func(*testing.T, *rescueRig)
		ok    bool
		cause error
	}{
		{name: "stateless", ok: true},
		{name: "a copy is set aside", ok: true, set: func(_ *testing.T, r *rescueRig) {
			r.b.restoreErr = emptyStartRefusal{host: "shop.example.com", setAside: "/data/.superseded/shop.example.com/1"}
		}},
		{name: "held on the live build", ok: true, set: func(_ *testing.T, r *rescueRig) {
			r.a.HeldTarget = func(string) HeldWake { return HeldWake{Held: true, Target: "v2"} }
			r.b.setIdentity("v2")
		}},
		{name: "no manifest beside the build", cause: ErrNothingToRestore, set: func(t *testing.T, r *rescueRig) {
			if err := os.Remove(r.next.StagedPath + ".manifest.json"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the verified manifest has a database", cause: ErrNothingToRestore, set: func(_ *testing.T, r *rescueRig) {
			r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return false, "canonical", nil
			}
		}},
		{name: "the manifest cannot be verified", cause: ErrNothingToRestore, set: func(_ *testing.T, r *rescueRig) {
			r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return false, "", errors.New("store unavailable")
			}
		}},
		{name: "the record is told it is a rescue", ok: true, set: func(t *testing.T, r *rescueRig) {
			r.a.BeforeExec = func(ctx context.Context, _, build string) error {
				if build != "v2" || !Rescued(ctx) {
					t.Errorf("record of %q, rescued %v; want v2's, marked as a rescue", build, Rescued(ctx))
				}
				return nil
			}
		}},
		{name: "the record refuses the rescue", cause: errBuildStateUnwritten, set: func(_ *testing.T, r *rescueRig) {
			r.a.BeforeExec = func(context.Context, string, string) error { return errors.New("held on v1") }
		}},
		{name: "the box may not run the live build", cause: gateErr, set: func(_ *testing.T, r *rescueRig) {
			r.a.liveExecGate = func(_ registry.Route, build string) error {
				if build == "v2" {
					return gateErr
				}
				return nil
			}
		}},
		{name: "the live build cannot be read", cause: ErrNothingToRestore, set: func(_ *testing.T, r *rescueRig) {
			r.b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) {
				return release.StagedIdentity{}, errors.New("no link")
			}
		}},
		{name: "the record pins another build, the row does not say so yet", cause: ErrNothingToRestore, set: func(_ *testing.T, r *rescueRig) {
			r.tie("v1")
		}},
		{name: "the record pins the live build", ok: true, set: func(_ *testing.T, r *rescueRig) { r.tie("v2") }},
		{name: "the live build is the row's good one", ok: true, set: func(_ *testing.T, r *rescueRig) {
			r.rt.GoodVersion, r.rt.GoodDigest = r.next.Version, r.next.Digest
			r.routes.set(r.rt)
		}},
		{name: "held on another build between the attempts", set: func(_ *testing.T, r *rescueRig) {
			// v2 is the row's good build too, which a planner could choose as
			// a recovery in place of the held one. No planner chose it here.
			r.rt.GoodVersion, r.rt.GoodDigest = r.next.Version, r.next.Digest
			r.routes.set(r.rt)
			r.a.HeldTarget = func(string) HeldWake {
				if r.refused() {
					return HeldWake{Held: true, Target: "v1"}
				}
				return HeldWake{}
			}
			r.a.liveVer = func(string) (string, error) { return "v1", nil } // and root has installed it
		}},
		{name: "held on another build that failed, between the attempts", set: func(_ *testing.T, r *rescueRig) {
			// A box with swaps declined keeps its failure records through a
			// planner that plans nothing for this build.
			r.a.Planner = func(context.Context, registry.Route) WakePlan { return WakePlan{} }
			r.a.HeldTarget = func(string) HeldWake {
				return HeldWake{Held: r.refused(), Target: "v1", Failed: true}
			}
		}},
		{name: "held on another build that failed", cause: ErrNothingToRestore, set: func(_ *testing.T, r *rescueRig) {
			r.a.Planner = func(context.Context, registry.Route) WakePlan { return WakePlan{} }
			r.a.HeldTarget = func(string) HeldWake { return HeldWake{Held: true, Target: "v1", Failed: true} }
		}},
		{name: "pinned to another build between the attempts", set: func(_ *testing.T, r *rescueRig) {
			r.tiePinning(func() string {
				if r.refused() {
					return "v1"
				}
				return ""
			})
		}},
		{name: "another restore failure", set: func(_ *testing.T, r *rescueRig) {
			r.b.restoreErr = errors.New("bucket unreachable")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &rescueRig{wakeRelRig: newWakeRelRig(t)}
			r.store = wireStatelessRig(r.wakeRelRig)
			r.rt.Runtime = ""
			r.routes.set(r.rt)
			r.a.Planner = nil
			r.wakeRelRig.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			r.b = &capturedWakeBackend{wakeRelBackend: r.wakeRelRig.b}
			r.b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) { return r.next, nil }
			r.a.backend = r.b
			r.b.restoreErr = refused
			raw, err := json.Marshal(release.Manifest{Schema: 1, App: r.rt.App, Version: "v2", Kind: "binary", Stateless: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.next.StagedPath+".manifest.json", raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.set != nil {
				tc.set(t, r)
			}
			err = waitErr(t, r.wake(r.a))
			if n := r.b.leaseReleases(); n != 1 {
				t.Fatalf("lease given back %d times, want once", n)
			}
			if _, serr := os.Stat(r.rt.DBPath); !os.IsNotExist(serr) {
				t.Fatalf("a database appeared: %v", serr)
			}
			if !tc.ok {
				if err == nil || len(r.b.started()) != 0 {
					t.Fatalf("err %v, starts %v; want a refusal and no start", err, r.b.started())
				}
				if tc.cause != nil && !errors.Is(err, tc.cause) {
					t.Fatalf("err %v, want %v", err, tc.cause)
				}
				return
			}
			if err != nil {
				t.Fatalf("the stateless build did not rescue the instance: %v", err)
			}
			e := r.a.awakeEntry(r.rt.Host)
			if e == nil || !e.gen.Stateless || e.gen.Build != "v2" || e.rep != nil {
				t.Fatalf("entry %+v, want a stateless v2 with no replica", e)
			}
		})
	}
}
