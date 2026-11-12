package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestReplicaCopyKeepsServingWhenCopiesRaised (#511 drill 1, F4): a copy
// that woke at copies 1 keeps serving when copies are raised. The
// reconcile pass converts its row in place into a set row
// (registry.SeedReplicaAssignment); the awake entry still held the row it
// woke on, with no assignment, so the hub's probe and the permitted step
// refused the running copy ("activator: maintenance fence active") and the
// host answered 503 while the process ran on. Now the entry takes the
// row's assignment: the probe reports the same generation, a permit on
// it (a record from before the copies-1 release recorded its box) is
// proved on the running generation without starting anything, and
// nothing stopped.
func TestReplicaCopyKeepsServingWhenCopiesRaised(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.rt.Region, r.rt.Hibernate, r.rt.Stateless = "fleet/pi", false, true
	r.routes.set(r.rt)
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 1})
	// An always-on copy, as every copy of a set is: the resident tick wakes it.
	r.a.residentLister, r.a.residentJitter = residentRows{rows: r.routes}, func() float64 { return 0 }
	r.a.rootfsTick()
	r.nextUnit(t).done("exited", "0", "success")
	waitFor(t, "the copies-1 copy awake", func() bool { _, ok := r.a.Current(r.rt.Host); return ok })
	served, ok := r.a.Current(r.rt.Host)
	if !ok || served.Build != "v2" || store.snapshot().Phase != "released" {
		t.Fatalf("copies 1 not serving its passed release: %+v %+v events %v gens %v", served, store.snapshot(), r.b.events(), r.evs)
	}
	starts := len(r.b.started())

	// copies 2: placement assigns a and b; this box's reconcile pass
	// converts the row it serves.
	inc, err := provision.Incarnation(r.rt.Account, r.rt.App, r.rt.Host, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	set := r.rt
	set.FleetBoxes, set.Copies, set.ReplicaRevision, set.ReplicaIncarnation, set.Stateless = `["a","b"]`, 2, 1, inc, true
	r.routes.set(set)
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		return nil, errors.New("the probe and the proof read no record")
	}}
	r.a.Coordinator = NewCoordinatorClient("a", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{}, errors.New("the probe and the proof acquire nothing")
	}, nil)

	c, err := r.a.ProbeCopy(t.Context(), r.rt.Host)
	if err != nil {
		t.Fatalf("the running copy was refused by the hub's probe once copies were raised: %v", err)
	}
	if c.Generation != served.N || c.Version != "v2" || c.Incarnation != inc || c.AssignmentRevision != 1 || c.Box != "a" {
		t.Fatalf("probe evidence: %+v", c)
	}

	d := *store.snapshot()
	d.Swap = replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: d.Revision}
	at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}
	res := r.a.ReplicaSwap(t.Context(), at, d, "a", newestOne)
	if res.Outcome != SwapDone || !res.Proven || res.Gen.N != served.N {
		t.Fatalf("the permit on the running copy was not proved on it: %+v", res)
	}
	if now, ok := r.a.Current(r.rt.Host); !ok || now.N != served.N || len(r.b.started()) != starts || len(r.b.releaseStarts()) != 1 {
		t.Fatalf("raising copies stopped, restarted or re-released the running copy: %+v starts %d->%d releases %d", now, starts, len(r.b.started()), len(r.b.releaseStarts()))
	}
}

// secretsRefusingBackend is the joining box's backend as the drill met it:
// the instance's shared secrets (escrow) cannot be had, so every start of
// the target is refused before anything of it runs, as
// ExecBackend.prepareStatelessEscrow refuses it while the coordinator
// holds the term and the escrow is not complete.
type secretsRefusingBackend struct{ *wakeRelBackend }

func (b *secretsRefusingBackend) prepareStatelessEscrow(context.Context, registry.Route, replicas.Identity) error {
	return fmt.Errorf("%w: %w", errStatelessSecretsWaiting, &replicas.CoordinatorHeldError{RetryAt: time.Now().Add(time.Minute)})
}

// TestReplicaJoinWithoutSecretsHalts (#511 drill 1, R21): box b holds the
// join's permit and nothing runs there; every wake of the target is
// refused because the instance's shared secrets cannot be had. Within its
// bound the step answers nothing. Past it, once nothing of the target is
// proven to run, the step answers kept, not switched, with the reason
// named: the ACK resolves the permit and halts the join, and b is not
// left allowed a target it cannot start (it waited for ever, switched
// and failed, in the drill).
func TestReplicaJoinWithoutSecretsHalts(t *testing.T) {
	join := func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "released", Term: "term", Revision: 5,
			Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}}
	}
	r := newReplicaSetRig(t, "b", join)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	r.a.backend = &secretsRefusingBackend{r.b}
	coldWake := func() {
		t.Helper()
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
		if err := waitErr(t, r.wake(r.a)); !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("the joining copy's wake: %v", err)
		}
		if r.a.hasEntry(r.rt.Host) || r.started("v2") {
			t.Fatal("the refused wake started the target")
		}
	}
	at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Mode: ModeOverlap, SchedRev: 1, ProofOnly: true}
	step := func() SwapResult {
		return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
	}
	coldWake()
	if res := step(); res.Proven {
		t.Fatalf("answered with no bound passed: %+v", res)
	}
	r.clk.advance(replicaRestartBound + time.Second)
	coldWake()
	res := step()
	if !res.Proven || res.WebFailed || res.Outcome == SwapDone || res.Reason != replicaSecretsRefusal {
		t.Fatalf("not answered kept for want of the shared secrets: %+v", res)
	}
	cur := *r.store.snapshot()
	ack := replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit}
	next, err := replicas.NextDeploy(cur, ack, replicas.Coordinator{}, time.Now())
	if err != nil || next.PermitOutstanding() || !next.Swap.Halted || slices.Contains(next.Swap.Completed, "b") || next.Allows("b", r.inc, replicaTarget.Digest) {
		t.Fatalf("the join did not halt with b off the target: %v %+v", err, next.Swap)
	}
}

// TestReleaseWaitsForConfigFile (#511 drill 1, R20): on the production
// backend, a stateless release whose configuration renders an
// environment waits while this box has not written the instance's config
// file; the wait makes the instance directory, so config sync's next tick
// can write it (it skipped the row: "instance directory not made yet").
// Once the file is there the release goes on with no read, and the
// environment it launches with carries the configuration. A
// configuration that renders nothing waits for nothing; one that cannot
// be read waits.
func TestReleaseWaitsForConfigFile(t *testing.T) {
	eb, _ := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	rt := rootfsRoute(eb)
	p := eb.pathsFor(rt)
	reads, renders, readErr := 0, true, error(nil)
	eb.ConfiguredEnv = func(context.Context, registry.Route) (bool, error) { reads++; return renders, readErr }
	var wait *releaseConfigWait
	if err := eb.releaseConfigWait(t.Context(), rt); !errors.As(err, &wait) || !errors.Is(err, ErrFenced) || reads != 1 {
		t.Fatalf("a release before its config file: %v (reads %d)", err, reads)
	}
	if fi, err := os.Stat(p.dataDir); err != nil || !fi.IsDir() {
		t.Fatalf("the wait did not make the instance directory: %v", err)
	}
	readErr = errors.New("bucket unreachable")
	if err := eb.releaseConfigWait(t.Context(), rt); !errors.As(err, &wait) {
		t.Fatalf("an unreadable configuration did not wait: %v", err)
	}
	readErr, renders = nil, false
	if err := eb.releaseConfigWait(t.Context(), rt); err != nil {
		t.Fatalf("a configuration that renders nothing waited: %v", err)
	}
	renders = true
	if err := os.WriteFile(p.configEnv, []byte("DRILL_KEY=from-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := reads
	if err := eb.releaseConfigWait(t.Context(), rt); err != nil || reads != before {
		t.Fatalf("the written config file did not end the wait with no read: %v (reads %d)", err, reads-before)
	}
	env, err := eb.ReleaseEnv(t.Context(), rt)
	if err != nil || env["DRILL_KEY"] != "from-config" {
		t.Fatalf("the release environment lacks the configuration: %v %q", err, env["DRILL_KEY"])
	}
}

// configWaitBackend is the rig's backend with R20's wait: the config file
// is written once written is set.
type configWaitBackend struct {
	*wakeRelBackend
	written atomic.Bool
	// readErr: the bucket cannot say whether a configuration is expected.
	readErr error
}

func (b *configWaitBackend) releaseConfigWait(context.Context, registry.Route) error {
	if b.written.Load() {
		return nil
	}
	return &releaseConfigWait{err: b.readErr}
}

// TestFirstWakeReleaseWaitsForConfig (#511 drill 1, F1/R20): a first wake
// of an always-on stateless instance whose configuration was set before
// it existed. Its release waits, a deferral: no attempt begins, nothing
// runs, no failure is counted, and the tick asks again after
// releaseConfigPace, not every poll. Once the config is written the
// release runs once and passes, and the copy serves. In the drill it ran
// at once without the config and failed.
func TestFirstWakeReleaseWaitsForConfig(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	cw := &configWaitBackend{wakeRelBackend: r.b}
	r.a.backend = cw
	r.rt.Hibernate, r.rt.Stateless = false, true
	r.routes.set(r.rt)
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 1})
	r.a.residentLister, r.a.residentJitter = residentRows{rows: r.routes}, func() float64 { return 0 }
	tickSettled(t, r.a)
	if r.a.hasEntry(r.rt.Host) || store.snapshot() != nil || len(r.b.releaseStarts()) != 0 {
		t.Fatalf("the release did not wait for the config: entry %t, record %+v, releases %d", r.a.hasEntry(r.rt.Host), store.snapshot(), len(r.b.releaseStarts()))
	}
	r.a.mu.Lock()
	st := *r.a.residents[r.rt.Host]
	r.a.mu.Unlock()
	if st.failures != 0 || st.waitUntil.Sub(r.clk.now()) != releaseConfigPace {
		t.Fatalf("the wait was not a paced deferral: %+v", st)
	}
	cw.written.Store(true)
	r.clk.advance(releaseConfigPace)
	r.a.rootfsTick()
	r.nextUnit(t).done("exited", "0", "success")
	waitFor(t, "the copy serving after its release", func() bool { _, ok := r.a.Current(r.rt.Host); return ok })
	if d := store.snapshot(); d == nil || d.Phase != "released" || len(r.b.releaseStarts()) != 1 {
		t.Fatalf("the release did not run once and pass: %+v, releases %d", d, len(r.b.releaseStarts()))
	}
}

// getFailingStore fails the read of one object key, and nothing else.
type getFailingStore struct {
	release.Store
	key string
}

func (s *getFailingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("the object could not be read")
	}
	return s.Store.Get(ctx, key)
}

// TestStatelessEscrowRecordsAbsence (#511 drill 1, R21b): a stateless
// host's coordinator records which trio files are absent (escrowAbsentItem),
// so a joining copy gets exactly what exists.
//   - never written: the app never writes instance.key or report.token. The
//     escrow records both absent; the joining copy's launch preparation,
//     which refused in the drill, now has its complete secrets, and writes
//     nothing and publishes nothing.
//   - written: the app writes both, one of them after the first publish.
//     The coordinator's next sweep publishes it and drops its marker; the
//     joining copy gets both files.
//   - unreadable: an item the manifest lists cannot be read; the joining
//     copy refuses with the shared-secrets refusal, which halts its join
//     (TestReplicaJoinWithoutSecretsHalts).
//   - upgraded: an escrow an older build wrote, with no absence recorded,
//     is incomplete as before; the coordinator's next sweep records the
//     absence, and the joining copy then starts.
func TestStatelessEscrowRecordsAbsence(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (b *ExecBackend, rt registry.Route, f *ExecBackend, frt registry.Route) {
		t.Helper()
		b, rt = escrowBackend(t, escrowHost)
		f, frt = otherBox(t, b, rt)
		frt.Stateless = true
		if err := os.MkdirAll(f.pathsFor(frt).dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeEnv(t, b, rt, envA)
		return b, rt, f, frt
	}
	coordinate := func(t *testing.T, b *ExecBackend, rt *registry.Route) {
		t.Helper()
		rt.Stateless = true
		statelessEscrowCoordinator(t, b, *rt)
	}
	manifest := func(t *testing.T, b *ExecBackend, rt registry.Route) hostfiles.Manifest {
		t.Helper()
		m, _, err := hostfiles.Load(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	join := func(t *testing.T, f *ExecBackend, frt registry.Route) (map[string]string, error) {
		t.Helper()
		count := &escrowCountingStore{Store: f.FilesStore}
		f.FilesStore = count
		defer func() { f.FilesStore = count.Store }()
		env, err := statelessEscrowLaunch(f, frt)
		if count.puts.Load() != 0 {
			t.Fatal("the joining copy published")
		}
		return env, err
	}
	trio := func(t *testing.T, f *ExecBackend, frt registry.Route, name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(f.pathsFor(frt).dataDir, frt.Host, name))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	t.Run("never written", func(t *testing.T) {
		b, rt, f, frt := setup(t)
		coordinate(t, b, &rt)
		mustPublish(t, b, rt)
		m := manifest(t, b, rt)
		for _, item := range []string{"instance.key.sealed.absent", "report.token.sealed.absent"} {
			if _, ok := m.Platform[item]; !ok {
				t.Fatalf("the escrow does not record %s: %v", item, m.Platform)
			}
		}
		env, err := join(t, f, frt)
		if err != nil || env["CARLOS_ADMIN_TOKEN"] != "tok-a" || env["CARLOS_INSTANCE_KEY"] != "key-a" {
			t.Fatalf("the joining copy did not get the shared secrets: %v %v", env, err)
		}
		if trio(t, f, frt, "instance.key") != "" || trio(t, f, frt, "report.token") != "" {
			t.Fatal("the joining copy was handed files the app never wrote")
		}
	})
	t.Run("written", func(t *testing.T) {
		b, rt, f, frt := setup(t)
		coordinate(t, b, &rt)
		writeFiles(t, b, rt, map[string]string{"report.token": "rt-secret"})
		mustPublish(t, b, rt)
		writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret"})
		rep := b.EscrowSweep(ctx, []registry.Route{rt})
		if rep.Published != 1 {
			t.Fatalf("the sweep did not publish the new file: %+v", rep)
		}
		m := manifest(t, b, rt)
		if _, marked := m.Platform["instance.key.sealed.absent"]; marked {
			t.Fatal("the published file kept its absence marker")
		}
		if _, err := join(t, f, frt); err != nil {
			t.Fatal(err)
		}
		if trio(t, f, frt, "instance.key") != "ik-secret" || trio(t, f, frt, "report.token") != "rt-secret" {
			t.Fatal("the joining copy did not get the files the app wrote")
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		b, rt, f, frt := setup(t)
		coordinate(t, b, &rt)
		writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret"})
		mustPublish(t, b, rt)
		f.FilesStore = &getFailingStore{Store: f.FilesStore, key: manifest(t, b, rt).Platform["instance.key.sealed"].Object}
		if _, err := join(t, f, frt); !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("a listed item that cannot be read did not refuse: %v", err)
		}
	})
	t.Run("upgraded", func(t *testing.T) {
		b, rt, f, frt := setup(t)
		mustPublish(t, b, rt) // an older build: no absence recorded
		if _, err := join(t, f, frt); !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("an escrow with no absence recorded was taken as complete: %v", err)
		}
		coordinate(t, b, &rt)
		if rep := b.EscrowSweep(ctx, []registry.Route{rt}); len(rep.Failing) != 0 {
			t.Fatalf("sweep: %+v", rep)
		}
		if _, err := join(t, f, frt); err != nil {
			t.Fatalf("the coordinator's sweep did not upgrade the escrow: %v", err)
		}
		if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 {
			t.Fatalf("an upgraded escrow was published again: %+v", rep)
		}
	})
}

// TestReleaseConfigWaitHeldAsFailed (#511 drill 1, R20 bound; round 1
// minors): a release whose configuration is never written waits
// releaseConfigBound and no longer. Within it, nothing begins. Past it,
// the attempt begins and is held as failed with nothing run, its reason
// named (SR-4-C90); the copy then meets the failed attempt, as any failed
// release, until a retry. A configuration the bucket cannot be read for
// keeps waiting past the bound, and a wait seen again only after
// releaseConfigStale starts its clock again (Fable M1).
func TestReleaseConfigWaitHeldAsFailed(t *testing.T) {
	rig := func(t *testing.T) (*wakeRelRig, *replicaReleaseStore, *configWaitBackend) {
		r := newWakeRelRig(t)
		store := wireStatelessRig(r)
		cw := &configWaitBackend{wakeRelBackend: r.b}
		r.a.backend = cw
		r.rt.Hibernate, r.rt.Stateless = false, true
		r.routes.set(r.rt)
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 1})
		return r, store, cw
	}
	// waitFor wakes every step until elapsed has passed, each refused as
	// a wait with nothing begun.
	waitThrough := func(t *testing.T, r *wakeRelRig, store *replicaReleaseStore, elapsed, step time.Duration) {
		t.Helper()
		for gone := time.Duration(0); gone < elapsed; gone += step {
			var wait *releaseConfigWait
			if err := waitErr(t, r.wake(r.a)); !errors.As(err, &wait) || store.snapshot() != nil {
				t.Fatalf("after %s: %v, record %+v", gone, err, store.snapshot())
			}
			r.clk.advance(step)
		}
	}
	t.Run("held", func(t *testing.T) {
		r, store, _ := rig(t)
		waitThrough(t, r, store, releaseConfigBound, 50*time.Second)
		err := waitErr(t, r.wake(r.a))
		if !errors.Is(err, errReleaseConfigHeld) || !errors.Is(err, errReplicaReleaseFailed) {
			t.Fatalf("past the bound: %v", err)
		}
		if d := store.snapshot(); d == nil || d.Phase != "failed" || len(r.b.releaseStarts()) != 0 || r.a.hasEntry(r.rt.Host) {
			t.Fatalf("not held as failed with nothing run: %+v, releases %d", d, len(r.b.releaseStarts()))
		}
		if err := waitErr(t, r.wake(r.a)); !errors.Is(err, errReplicaReleaseFailed) || len(r.b.releaseStarts()) != 0 {
			t.Fatalf("the held attempt did not stay failed: %v", err)
		}
	})
	t.Run("unreadable keeps waiting", func(t *testing.T) {
		r, store, cw := rig(t)
		cw.readErr = errors.New("bucket unreachable")
		waitThrough(t, r, store, 2*releaseConfigBound, 50*time.Second)
	})
	t.Run("stale clock", func(t *testing.T) {
		r, store, _ := rig(t)
		waitThrough(t, r, store, releaseConfigBound-time.Minute, 50*time.Second)
		r.clk.advance(releaseConfigStale + time.Second)
		waitThrough(t, r, store, releaseConfigBound-time.Minute, 50*time.Second)
	})
}

// TestDoneCopyRefusesWithoutSecrets (#511 drill 1, R21b bound): after a
// deploy is done, a box added to the assignment starts the target with no
// permit. While the instance's shared secrets cannot be had, it waits
// replicaRestartBound; past it, its wakes refuse with the R21 refusal
// (SR-4-C83), still the same refusal to every classifier, and nothing of
// the target starts.
func TestDoneCopyRefusesWithoutSecrets(t *testing.T) {
	done := func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "done", Term: "term", Revision: 7,
			Swap: replicas.Swap{Order: []string{"a"}, Completed: []string{"a"}}}
	}
	r := newReplicaSetRig(t, "b", done)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	r.a.backend = &secretsRefusingBackend{r.b}
	wake := func() error {
		t.Helper()
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
		err := waitErr(t, r.wake(r.a))
		if r.a.hasEntry(r.rt.Host) || r.started("v2") {
			t.Fatal("a wake without the shared secrets started the target")
		}
		return err
	}
	if err := wake(); !errors.Is(err, errStatelessSecretsWaiting) || err.Error() == replicaSecretsRefusal {
		t.Fatalf("within the bound: %v", err)
	}
	r.clk.advance(replicaRestartBound + time.Second)
	err := wake()
	var refused *secretsRefused
	if !errors.As(err, &refused) || err.Error() != replicaSecretsRefusal || !errors.Is(err, errStatelessSecretsWaiting) {
		t.Fatalf("past the bound: %v", err)
	}
	if d := residentOwnerWait(err); d != configRefusedRetryAfter*time.Second {
		t.Fatalf("the refusal is asked again after %s", d)
	}
}

// TestJoinFirstWakeWaitsForConfig (#511 drill 1 round 1, Fable I1): on the
// real Service, box b holds a join's permit and has never run the
// instance. Its first wake adopts the passed attempt and then waits for
// the instance's config file: nothing launches. Once config sync has
// written it, the next wake launches the target.
func TestJoinFirstWakeWaitsForConfig(t *testing.T) {
	join := func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "released", Term: "term", Revision: 5,
			Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}}
	}
	r := newReplicaSetRig(t, "b", join)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	cw := &configWaitBackend{wakeRelBackend: r.b}
	r.a.backend = cw
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
	var wait *releaseConfigWait
	if err := waitErr(t, r.wake(r.a)); !errors.As(err, &wait) || r.started("v2") || r.a.hasEntry(r.rt.Host) {
		t.Fatalf("the joining copy launched before its config: %v", err)
	}
	cw.written.Store(true)
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatalf("the joining copy did not launch with its config: %v", err)
	}
	if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v2" || len(r.b.releaseStarts()) != 0 {
		t.Fatalf("serving %+v, releases %d", g, len(r.b.releaseStarts()))
	}
}

// TestReplicaKeptFenceHeldUntilAck (#511 drill 1 round 1, Astra A1): the
// fence of a kept answer is owned by its permit and held until the ACK
// commits. Between the answer and the ACK the escrow is repaired and a
// cold wake tries the target: it is refused and nothing starts. Once the
// ACK commits (the record no longer holds the permit open for b) the
// fence is lifted, and b, not switched, is not allowed the target.
func TestReplicaKeptFenceHeldUntilAck(t *testing.T) {
	join := func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "released", Term: "term", Revision: 5,
			Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}}
	}
	r := newReplicaSetRig(t, "b", join)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	r.a.backend = &secretsRefusingBackend{r.b}
	wake := func() error {
		t.Helper()
		// The resident backoff of the earlier refusals is not under test.
		r.a.mu.Lock()
		if st := r.a.residents[r.rt.Host]; st != nil {
			st.retryAt, st.waitUntil = time.Time{}, time.Time{}
		}
		r.a.mu.Unlock()
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
		err := waitErr(t, r.wake(r.a))
		if r.started("v2") || r.a.hasEntry(r.rt.Host) {
			t.Fatal("the target started")
		}
		return err
	}
	at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Mode: ModeOverlap, SchedRev: 1, ProofOnly: true}
	step := func() SwapResult {
		return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
	}
	_ = wake()
	_ = step()
	r.clk.advance(replicaRestartBound + time.Second)
	_ = wake()
	if res := step(); !res.Proven || res.WebFailed || res.Reason != replicaSecretsRefusal {
		t.Fatalf("not answered kept: %+v", res)
	}
	// An older revision of the attempt observed late (before the permit)
	// is ignored before it can lift the fence (round 2).
	older := *r.store.snapshot()
	older.Revision, older.Swap = older.Revision-1, replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}}
	r.a.SetReplicaDeploy(r.rt.Host, older, "b")
	r.a.mu.Lock()
	held := r.a.fences[r.rt.Host]
	r.a.mu.Unlock()
	if held == 0 {
		t.Fatal("an older revision lifted the kept fence")
	}
	// The ACK is delayed. The escrow is repaired meanwhile.
	r.a.backend = r.b
	if err := wake(); !errors.Is(err, ErrFenced) {
		t.Fatalf("a cold wake before the ACK was not refused by the kept fence: %v", err)
	}
	if res := step(); !res.Proven || res.Reason != replicaSecretsRefusal {
		t.Fatalf("the repeated step did not keep its answer: %+v", res)
	}
	cur := *r.store.snapshot()
	next, err := replicas.NextDeploy(cur, replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit}, replicas.Coordinator{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.store.mu.Lock()
	r.store.d = &next
	r.store.mu.Unlock()
	r.a.SetReplicaDeploy(r.rt.Host, next, "b")
	r.a.mu.Lock()
	fence := r.a.fences[r.rt.Host]
	r.a.mu.Unlock()
	if fence != 0 {
		t.Fatalf("the kept fence outlived its ACK: %d", fence)
	}
	if err := wake(); !errors.Is(err, errReplicaTurn) {
		t.Fatalf("after the ACK b is not refused the target by the record: %v", err)
	}
}

// TestJoinConfigWaitKeepsStepOpen (#511 drill 1 round 2; Fable (a), Astra
// M8): a joining permit holder whose wakes wait for its configuration
// keeps its step open past replicaRestartBound, up to releaseConfigBound,
// and is never answered switched-failed.
//   - config at 60 s: the step stays open through the wait, the copy
//     launches once the config is written, and the step proves the switch.
//   - config never: past releaseConfigBound the step answers kept with
//     the configuration's reason (SR-4-C92); the ACK halts the join and
//     the box is not in Completed.
func TestJoinConfigWaitKeepsStepOpen(t *testing.T) {
	prev := swapSettle
	swapSettle = 20 * time.Millisecond
	t.Cleanup(func() { swapSettle = prev })
	join := func(inc string) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy-v2", Incarnation: inc, Target: replicaTarget, BaselineSet: true, LastGood: replicaTarget, Phase: "released", Term: "term", Revision: 5,
			Swap: replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 5}}
	}
	setup := func(t *testing.T) (*replicaSetRig, *configWaitBackend, func() error, func(bool) SwapResult) {
		r := newReplicaSetRig(t, "b", join)
		r.rt.Hibernate = false
		r.routes.set(r.rt)
		cw := &configWaitBackend{wakeRelBackend: r.b}
		r.a.backend = cw
		wake := func() error {
			r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 2})
			return waitErr(t, r.wake(r.a))
		}
		step := func(awake bool) SwapResult {
			at := Attempt{Host: r.rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: r.next.StagedPath, Mode: ModeOverlap, SchedRev: 1, ProofOnly: true}
			if awake {
				at = r.attempt(CauseRelease, ModeOverlap)
			}
			return r.a.ReplicaSwap(context.Background(), at, *r.store.snapshot(), "b", newestOne)
		}
		return r, cw, wake, step
	}
	open := func(t *testing.T, res SwapResult, when string) {
		t.Helper()
		if res.Proven || res.WebFailed {
			t.Fatalf("%s: the waiting copy's step answered: %+v", when, res)
		}
	}
	t.Run("config at 60s", func(t *testing.T) {
		r, cw, wake, step := setup(t)
		var wait *releaseConfigWait
		if err := wake(); !errors.As(err, &wait) {
			t.Fatalf("first wake: %v", err)
		}
		open(t, step(false), "at once")
		r.clk.advance(60 * time.Second)
		if err := wake(); !errors.As(err, &wait) {
			t.Fatalf("wake at 60s: %v", err)
		}
		open(t, step(false), "past replicaRestartBound")
		cw.written.Store(true)
		if err := wake(); err != nil {
			t.Fatalf("wake with the config: %v", err)
		}
		res := step(true)
		if res.Outcome != SwapDone || !res.Proven || res.WebFailed {
			t.Fatalf("the joined copy's switch was not proven: %+v", res)
		}
	})
	t.Run("config never", func(t *testing.T) {
		r, _, wake, step := setup(t)
		_ = wake()
		open(t, step(false), "at once")
		for gone := time.Duration(0); gone <= releaseConfigBound; gone += 50 * time.Second {
			r.clk.advance(50 * time.Second)
			var wait *releaseConfigWait
			if err := wake(); !errors.As(err, &wait) {
				t.Fatalf("wake after %s: %v", gone, err)
			}
			if gone+50*time.Second < releaseConfigBound {
				open(t, step(false), "within the bound")
			}
		}
		res := step(false)
		if !res.Proven || res.WebFailed || res.Outcome == SwapDone || res.Reason != replicaConfigRefusal {
			t.Fatalf("past the bound, not answered kept for the configuration: %+v", res)
		}
		cur := *r.store.snapshot()
		next, err := replicas.NextDeploy(cur, replicas.DeployChange{Op: "ack", ID: cur.ID, Box: "b", Revision: cur.Revision, Target: cur.Target, Permit: cur.Swap.Permit}, replicas.Coordinator{}, time.Now())
		if err != nil || next.PermitOutstanding() || !next.Swap.Halted || slices.Contains(next.Swap.Completed, "b") {
			t.Fatalf("the join did not halt with b out of Completed: %v %+v", err, next.Swap)
		}
	})
}
