package activator

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/provision"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type configWakeBackend struct{ *wakeRelBackend }

func (b *configWakeBackend) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	if err := b.AdmitConfig(ctx, rt); err != nil {
		return nil, err
	}
	return b.wakeRelBackend.Acquire(ctx, rt)
}

func TestStatelessConfigAdmissionKeepsOwnershipClassification(t *testing.T) {
	for _, stateless := range []bool{false, true} {
		for _, rootfs := range []bool{false, true} {
			t.Run(fmt.Sprintf("stateless=%v/rootfs=%v", stateless, rootfs), func(t *testing.T) {
				r := newWakeRelRig(t)
				wireStatelessRig(r)
				r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
					return stateless, "manifest", nil
				}
				if !rootfs {
					r.rt.Runtime = ""
					r.routes.set(r.rt)
				}
				r.a.backend = &configWakeBackend{r.b}
				r.b.admitErr = errors.New("configuration unavailable")
				err := waitErr(t, r.wake(r.a))
				if !errors.As(err, new(*errConfigRefused)) {
					t.Fatalf("lost config refusal: %v", err)
				}
				want := gateProceed
				if rootfs {
					want = gateNoOwnership
				}
				if verdictOf(err) != want || residentFailure(err) == rootfs {
					t.Fatalf("classification: %v / %v / %v", err, verdictOf(err), residentFailure(err))
				}
				if r.b.admits != 1 {
					t.Fatalf("config reads = %d, want 1", r.b.admits)
				}
				if n, restore, start := r.b.counts(); n != 0 || restore != 0 || start != 0 || len(r.b.started()) != 0 {
					t.Fatal("refusal acquired or executed")
				}
			})
		}
	}
}

func TestStatelessStatefulConfigAdmittedOnce(t *testing.T) {
	r := newWakeRelRig(t)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.backend = &configWakeBackend{r.b}
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return false, "manifest", nil
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	if r.b.admits != 1 {
		t.Fatalf("config reads = %d, want 1", r.b.admits)
	}
}

func TestStatelessStatefulReplanStaysAfterRestore(t *testing.T) {
	r := newWakeRelRig(t)
	r.b.setIdentity("v1")
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return false, "manifest", nil
	}
	plans := 0
	r.a.Planner = func(context.Context, registry.Route) WakePlan {
		plans++
		if plans > 1 {
			return WakePlan{Boot: r.good, Mode: ModeOverlap}
		}
		return WakePlan{Boot: r.next, Mode: ModeOverlap, Check: func(string) error {
			acquire, restore, _ := r.b.counts()
			r.a.mu.Lock()
			pending := len(r.a.genPending)
			r.a.mu.Unlock()
			if acquire != 1 || restore != 1 || pending != 0 {
				t.Errorf("selection before restore: acquire=%d restore=%d pending=%d", acquire, restore, pending)
			}
			return errors.New("replan")
		}}
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	if got := r.b.started(); len(got) != 1 || got[0].Build != r.good.Version {
		t.Fatalf("started %+v", got)
	}
	r.a.mu.Lock()
	pending := len(r.a.genPending)
	r.a.mu.Unlock()
	if pending != 0 {
		t.Fatalf("leaked %d pending generations", pending)
	}
}

type orderedIdentityBackend struct {
	*wakeRelBackend
	t        *testing.T
	a        *Service
	id       release.StagedIdentity
	captures int
}

func (b *orderedIdentityBackend) identityFor(registry.Route) identityBackend { return b }
func (b *orderedIdentityBackend) LiveIdentity(context.Context, registry.Route) (release.StagedIdentity, error) {
	b.captures++
	acquire, restore, _ := b.counts()
	b.a.mu.Lock()
	pending := len(b.a.genPending)
	b.a.mu.Unlock()
	if acquire != 1 || restore != 1 || pending != 0 {
		b.t.Errorf("identity before restore: acquire=%d restore=%d pending=%d", acquire, restore, pending)
	}
	return b.id, nil
}
func TestStatelessStatefulPendingPublishedAfterRestore(t *testing.T) {
	r := newWakeRelRig(t)
	r.a.Planner = nil
	r.b.setIdentity("")
	b := &orderedIdentityBackend{wakeRelBackend: r.b, t: t, a: r.a, id: r.good}
	r.a.backend = b
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return false, "manifest", nil
	}
	writes := 0
	r.a.BeforeExec = func(context.Context, string, string) error {
		writes++
		r.a.mu.Lock()
		pending := len(r.a.genPending)
		r.a.mu.Unlock()
		if pending != 1 {
			t.Errorf("pending at exec = %d, want 1", pending)
		}
		return nil
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	r.a.mu.Lock()
	pending := len(r.a.genPending)
	r.a.mu.Unlock()
	if pending != 0 || writes != 1 || b.captures != 1 {
		t.Fatalf("pending=%d writes=%d captures=%d", pending, writes, b.captures)
	}
}

func TestStatelessStatefulMissingDeclarationKeepsWake(t *testing.T) {
	for _, projected := range []bool{false, true} {
		for _, cause := range []error{os.ErrNotExist, errors.New("store unavailable")} {
			t.Run(fmt.Sprintf("projected=%v/%v", projected, cause), func(t *testing.T) {
				r := newWakeRelRig(t)
				r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
				r.rt.Stateless = projected
				r.routes.set(r.rt)
				r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
					return false, "", cause
				}
				err := waitErr(t, r.wake(r.a))
				if projected {
					if !errors.Is(err, errStorageDeclaration) || len(r.b.started()) != 0 {
						t.Fatalf("projected route: %v", err)
					}
				} else if err != nil || len(r.b.started()) != 1 {
					t.Fatalf("stateful wake: %v", err)
				}
			})
		}
	}
}

func TestStatelessFallbackWrapsOnlyModeChange(t *testing.T) {
	primary := errors.New("target failed")
	for _, fallback := range []error{ErrFenced, errShuttingDown, errSwapLeaseLost, context.Canceled, errGenUnproven, markLegacyStartUncertain(ErrFenced), &ReleaseError{Build: "v1", Exit: 1}} {
		err := fallbackWakeError(primary, fallback, "the good build was not started")
		if !errors.Is(err, primary) || errors.Is(err, fallback) || classifyStep(context.Background(), err) != classifyStep(context.Background(), primary) || residentFailure(err) != residentFailure(primary) {
			t.Fatalf("fallback changed classification: %v", err)
		}
	}
	change := &wakeModeChange{id: release.StagedIdentity{Version: "v1"}}
	err := fallbackWakeError(primary, fmt.Errorf("wrapped: %w", change), "the good build was not started")
	var got *wakeModeChange
	if !errors.As(err, &got) || got != change || !errors.Is(err, primary) {
		t.Fatalf("mode change lost: %v", err)
	}
}

func TestStatelessLabelledWakeReadsTheRecordOnce(t *testing.T) {
	for _, labelled := range []bool{false, true} {
		t.Run(fmt.Sprint(labelled), func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.rt.CreatedAt = 1
			if labelled {
				r.rt.Assigned = "assignment"
			}
			r.routes.set(r.rt)
			reads := 0
			read := func() *provision.Record {
				reads++
				return &provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(1, 0), Runtime: r.rt.Runtime, Channel: r.rt.Channel, Environment: r.rt.Environment, Region: r.rt.Region, FleetBox: "box-a", FleetBoxAt: r.rt.Assigned, ReplicaDeploy: store.snapshot()}
			}
			r.a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) { return RecordFactsOf(*read()) }
			if labelled {
				r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Label: "box-a", Record: func(context.Context, registry.Route) (*provision.Record, error) { return read(), nil }}
			}
			done := r.wake(r.a)
			unit := r.nextUnit(t)
			if reads != 0 {
				t.Fatalf("read before final exec: %d", reads)
			}
			unit.done("exited", "0", "success")
			if err := waitErr(t, done); err != nil {
				t.Fatal(err)
			}
			if reads != 1 {
				t.Fatalf("record reads=%d, want 1 across release and web gates", reads)
			}
			if len(r.b.started()) != 1 {
				t.Fatal("web did not start")
			}
		})
	}
}

func TestStatelessFinalRecordRefusesMoveDuringPreparation(t *testing.T) {
	for _, change := range []string{"assignment", "lifetime", "channel", "environment", "runtime", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.rt.Assigned = "assignment"
			r.routes.set(r.rt)
			current := provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(1, 0), Runtime: r.rt.Runtime, Channel: r.rt.Channel, Environment: r.rt.Environment, Region: r.rt.Region, FleetBox: "box-a", FleetBoxAt: r.rt.Assigned}
			reads := 0
			var readErr error
			r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Label: "box-a", Record: func(context.Context, registry.Route) (*provision.Record, error) { reads++; return &current, readErr }}
			r.a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
				t.Error("second record source used")
				return RecordFacts{}, ErrFenced
			}
			done := r.wake(r.a)
			unit := r.nextUnit(t)
			if reads != 0 {
				t.Fatalf("record read before release finished: %d", reads)
			}
			switch change {
			case "assignment":
				current.FleetBox = "box-b"
			case "lifetime":
				current.CreatedAt = current.CreatedAt.Add(time.Second)
			case "channel":
				current.Channel = "other"
			case "environment":
				current.Environment = "other"
			case "runtime":
				current.Runtime = ""
			case "unreadable":
				readErr = errors.New("store unavailable")
			}
			unit.done("exited", "0", "success")
			if err := waitErr(t, done); err == nil {
				t.Fatal("changed record served")
			}
			if reads != 1 || len(r.b.started()) != 0 {
				t.Fatalf("reads=%d starts=%v", reads, r.b.started())
			}
		})
	}
}

func TestStatelessFinalRecordRunsAfterPendingWrite(t *testing.T) {
	for _, seam := range []string{"runExecGate", "launchGate"} {
		t.Run(seam, func(t *testing.T) {
			rt := testRoute("shop.example.com")
			rt.Account, rt.App = "bab", "shop"
			facts, err := RecordFactsOf(provision.Record{Account: rt.Account, App: rt.App, Host: rt.Host, CreatedAt: time.Unix(1, 0)})
			if err != nil {
				t.Fatal(err)
			}
			a := &Service{Routes: startupRoutes{rt.Host: rt}}
			a.cfg.ReplicaRecord = func(context.Context, registry.Route) (RecordFacts, error) { return facts, nil }
			wrote, reads := false, 0
			a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
				reads++
				if !wrote {
					t.Error("record read before pending write")
				}
				return facts, nil
			}
			ctx, err := a.statelessObservation(context.Background(), rt, release.StagedIdentity{Version: "v1"}, "manifest")
			if err != nil {
				t.Fatal(err)
			}
			ctx = withPendingRecord(ctx, "v1", func() error { wrote = true; return nil }, nil)
			ctx = a.withStatelessFinalCheck(ctx, rt)
			launch := func() error { return runExecGate(ctx) }
			if seam == "launchGate" {
				launch = (&ExecBackend{ServedPools: eligibleSharedPools}).launchGate(ctx, rt.Host)
			}
			for i := 0; i < 3; i++ {
				if err := launch(); err != nil {
					t.Fatal(err)
				}
			}
			if reads != 1 {
				t.Fatalf("record reads=%d", reads)
			}
		})
	}
}

func TestStatelessFinalRecordRefusesSupersededRelease(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.BeforeExec = func(context.Context, string, string) error {
		store.mu.Lock()
		store.d.Phase = "unknown"
		store.mu.Unlock()
		return nil
	}
	if err := waitErr(t, r.wake(r.a)); err == nil {
		t.Fatal("stale released observation served")
	}
	if len(r.b.started()) != 0 {
		t.Fatal("superseded release started web")
	}
}

func TestStatelessKnownGenerationRefusesMissingManifest(t *testing.T) {
	r := newWakeRelRig(t)
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return false, "", os.ErrNotExist
	}
	pin := genOf(r.next)
	pin.Stateless = true
	_, _, _, err := r.a.startPinnedAt(context.Background(), r.rt, pin, nil, time.Time{})
	if !errors.Is(err, errStorageDeclaration) {
		t.Fatalf("known generation: %v", err)
	}
	if len(r.b.started()) != 0 {
		t.Fatal("unverified generation started")
	}
}

func TestStatelessSwapReadsTheRecordOnce(t *testing.T) {
	for _, mode := range []SwapMode{ModeHold, ModeOverlap} {
		t.Run(string(mode), func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			read := r.a.cfg.Record
			reads := 0
			r.a.cfg.Record = func(ctx context.Context, rt registry.Route) (RecordFacts, error) { reads++; return read(ctx, rt) }
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			reads = 0
			result := r.a.Swap(context.Background(), Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: mode, SchedRev: 1}, func(string) uint64 { return 1 })
			if result.Outcome != SwapDone || reads != 1 {
				t.Fatalf("swap=%+v reads=%d", result, reads)
			}
		})
	}
}
