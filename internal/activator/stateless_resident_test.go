package activator

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestStatelessBinaryResidentRestarts(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	// Start from the record writer's fresh row, with no serving projection.
	hibernate := false
	rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Channel: "canary/test", Hibernate: &hibernate, CreatedAt: time.Unix(1, 0)}
	r.rt = provision.RouteFor(rec, t.TempDir(), "", true, nil)
	if r.rt.Stateless || r.rt.ActivatorOwned() {
		t.Fatal("fresh binary already activator-owned")
	}
	r.rt.Socket = filepath.Join(t.TempDir(), "app.sock")
	if err := reg.Upsert(r.rt); err != nil {
		t.Fatal(err)
	}
	sleeper := r.rt
	sleeper.Host, sleeper.Hibernate = "sleep.example.com", true
	if err := reg.Upsert(sleeper); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := release.Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{platform: {File: "shop"}}}
	ctx := context.Background()
	if err := release.Ship(ctx, store, "bab", manifest, map[string][]byte{platform: []byte("binary")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, "bab", "shop", "canary/test", "v1"); err != nil {
		t.Fatal(err)
	}
	opt := t.TempDir()
	if err := release.Pass(ctx, reg, store, pub, opt, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := reg.Get(r.rt.Host)
	if err != nil || fresh == nil {
		t.Fatalf("staged row: %v %v", fresh, err)
	}
	r.rt = *fresh
	if !r.rt.Stateless || !r.rt.Resident() || r.rt.ServingVersion != "" {
		t.Fatalf("staging did not seed residency alone: %+v", r.rt)
	}
	selection, err := release.CanonicalRuntimeSelection(ctx, store, "bab", "shop", "v1", release.VersionPath(opt, "bab", "v1", "shop"), true)
	if err != nil {
		t.Fatal(err)
	}
	r.setPlan(WakePlan{Boot: selection.Identity, Mode: ModeHold, Declarations: []release.RuntimeSelection{selection}})
	r.a.Routes, r.a.residentLister = reg, reg
	r.a.residentJitter = func() float64 { return 0 }
	startResident(t, r.a, r.rt.Host)
	if r.a.hasEntry(sleeper.Host) {
		t.Fatal("resident tick woke hibernating binary")
	}
	r.a.awakeEntry(r.rt.Host).proc.(*fakeProc).exit()
	r.a.rootfsTick()
	waitFor(t, "binary stopped", func() bool { return !r.a.hasEntry(r.rt.Host) })
	delay := retryIn(r.a, r.clk, r.rt.Host)
	if delay <= 0 {
		t.Fatal("crash had no backoff")
	}
	tickSettled(t, r.a)
	if r.a.hasEntry(r.rt.Host) {
		t.Fatal("restarted during backoff")
	}
	r.clk.advance(delay)
	startResident(t, r.a, r.rt.Host)
	starts, acquireCalls, requests := len(r.b.started()), r.b.acquireCount(), r.requests.Load()
	// TestStatelessBinaryResidentRestarts
	if starts != 2 || acquireCalls != 0 || requests != 0 {
		t.Fatal("binary residency required traffic or a lease")
	}
	if r.a.hasEntry(sleeper.Host) {
		t.Fatal("resident probe woke hibernating binary")
	}
	r.a.Shutdown(ctx)
}

type statelessCommandBackend struct {
	*wakeRelBackend
	commands *cmdFakeBackend
}

func (b *statelessCommandBackend) StartCmd(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error) {
	if !rt.Stateless {
		return nil, errors.New("command lost generation mode")
	}
	if err := runExecGate(ctx); err != nil {
		return nil, err
	}
	return b.commands.StartCmd(ctx, rt, spec)
}

func TestStatelessRunAndInteractive(t *testing.T) {
	for _, stop := range []string{"retire", "shutdown"} {
		t.Run(stop, func(t *testing.T) {
			r := newWakeRelRig(t)
			coordinator := wireStatelessRig(r)
			r.rt.Stateless = true
			r.routes.set(r.rt)
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			commands := &cmdFakeBackend{fakeBackend: r.b.fakeBackend, unit: &fakeCmdUnit{}, ttyUnit: &fakeCmdUnit{term: &fakeTerminal{}}}
			r.a.backend = &statelessCommandBackend{r.b, commands}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			if r.requests.Load() != 1 {
				t.Fatal("request counter did not observe the wake request")
			}
			denied := errors.New("authorization refused")
			if _, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "denied", Prepare: func(context.Context) error { return denied }}); !errors.Is(err, denied) {
				t.Fatalf("authorization: %v", err)
			}
			badSession := sessionSpec("bad-session")
			badSession.Incarnation = r.rt.Incarnation + 1
			if _, err := r.a.RunCmd(context.Background(), r.rt, badSession); !errors.Is(err, ErrCmdIncarnation) {
				t.Fatalf("session lifetime: %v", err)
			}
			run, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatal(err)
			}
			defer run.Release()
			spec := sessionSpec("session_a")
			spec.Incarnation = r.rt.Incarnation
			session, err := r.a.RunCmd(context.Background(), r.rt, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Release()
			coordinator.held.lose(errors.New("coordinator lost"))
			r.a.rootfsTick()
			r.a.sweepOnce()
			if n, _ := commands.unit.stopped(); n != 0 {
				t.Fatal("coordination loss stopped run")
			}
			if n, _ := commands.ttyUnit.stopped(); n != 0 {
				t.Fatal("coordination loss stopped session")
			}
			if !r.a.HoldsAwake(r.rt.Host) {
				t.Fatal("stateless local ownership was lost")
			}
			commands.cmdMu.Lock()
			starts, sessions := commands.cmdStarts, commands.ttyStarts
			commands.cmdMu.Unlock()
			if starts != 2 || sessions != 1 {
				t.Fatalf("starts=%d sessions=%d", starts, sessions)
			}
			if stop == "retire" {
				r.a.RetireExcept(map[string]bool{})
			} else {
				r.a.Shutdown(context.Background())
			}
			waitFor(t, "commands stopped", func() bool {
				n, _ := commands.unit.stopped()
				m, _ := commands.ttyUnit.stopped()
				return n > 0 && m > 0
			})
			if r.a.HoldsAwake(r.rt.Host) {
				t.Fatal("retired service still owns commands")
			}
		})
	}
}

func TestStatelessWorkersFollowSwap(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	r.rt.Stateless = true
	r.routes.set(r.rt)
	workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
	r.a.backend = &statelessWakeBackend{r.b, workers}
	for _, v := range []string{"v1", "v2"} {
		r.b.procs[v] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
	}
	r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
	ready, nextReady := make(chan struct{}), make(chan struct{})
	r.a.genHealth = func(ctx context.Context, g Gen) error {
		gate := ready
		if g.Build == r.next.Version {
			gate = nextReady
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	wake := r.wake(r.a)
	waitFor(t, "web started", func() bool { return len(r.b.started()) == 1 })
	r.a.rootfsTick()
	if workers.launchCount("jobs") != 0 {
		t.Fatal("worker started before web readiness")
	}
	close(ready)
	if err := waitErr(t, wake); err != nil {
		t.Fatal(err)
	}
	r.a.rootfsTick()
	waitFor(t, "first worker", func() bool { return workers.alive() == 1 })
	old := workers.lastWorker(t, "jobs")
	results := make(chan SwapResult, 1)
	go func() {
		results <- r.a.Swap(context.Background(), Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}, func(string) uint64 { return 1 })
	}()
	waitFor(t, "successor web", func() bool { return len(r.b.started()) == 2 })
	r.a.rootfsTick()
	if workers.launchCount("jobs") != 1 || old.Exited() {
		t.Fatal("workers moved before successor readiness")
	}
	close(nextReady)
	var result SwapResult
	select {
	case result = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("swap did not finish")
	}
	if result.Outcome != SwapDone {
		t.Fatalf("swap: %+v", result)
	}
	r.a.rootfsTick()
	waitFor(t, "replacement worker", func() bool { return workers.launchCount("jobs") == 2 && workers.alive() == 1 })
	if !old.Released() || workers.count("proven jobs") == 0 {
		t.Fatal("old worker not proven stopped")
	}
	for range 3 {
		r.a.rootfsTick()
	}
	if workers.launchCount("jobs") != 2 {
		t.Fatal("workers switched more than once")
	}
}

func TestStatefulLeasePathsUnchanged(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	done()
	acquire, restore, starts := b.counts()
	if acquire != 1 || restore != 1 || starts != 1 || b.lastRep() == nil {
		t.Fatalf("stateful machinery: %d %d %d", acquire, restore, starts)
	}
	b.lastRep().setErr(errors.New("lease renewal failed"))
	a.sweepOnce()
	waitFor(t, "lease loss stop", func() bool { return a.entryCount() == 0 })
	if !b.lastProc().isStopped() || !b.lastRep().isClosed() {
		t.Fatal("stateful lease loss did not stop and close replication")
	}
}
