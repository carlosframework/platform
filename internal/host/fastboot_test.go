package host

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// bootFailAfter bounds a wait that only a regression would make long. It
// never paces a passing run.
const bootFailAfter = 10 * time.Second

// swapBootSteps replaces every boot step that has a seam with a no-op for
// the test's life, so a test arms only the steps it names. The request
// baselines always run (production calls them directly); bootBeforeBaseline
// is how a test holds one.
func swapBootSteps(t *testing.T) {
	t.Helper()
	holds, offline, before, runs, notes, sched, system := bootMovesHolds, bootOfflineView, bootBeforeBaseline, bootRunsPass, bootRunsNotes, bootSchedule, bootSystem
	t.Cleanup(func() {
		bootMovesHolds, bootOfflineView, bootBeforeBaseline, bootRunsPass, bootRunsNotes, bootSchedule, bootSystem = holds, offline, before, runs, notes, sched, system
	})
	bootMovesHolds = func(context.Context, release.Store) {}
	bootOfflineView = func(context.Context, release.Store) {}
	bootRunsPass = func(context.Context) {}
	bootRunsNotes = func(context.Context) {}
	bootSchedule = func(context.Context, *scheduleDeps) error { return nil }
	bootSystem = func(context.Context, *systemLeg) {}
}

// bootFixture is a fastBoot over the fast fixture, with the boot full pass
// requested as requestBootFullPass requests it on a fleet box.
func bootFixture(t *testing.T, f *fastFixture, fullPass func()) (*fastDeps, *fastBoot) {
	t.Helper()
	d := f.deps(fullPass)
	due := &atomic.Bool{}
	requestBootFullPass(nil, due)
	d.fullDue = due
	mem := newRestartMemory()
	gain, leg := armRestartLegs(f.reg, f.store, f.dataDir, mem, nil, nil)
	b := &fastBoot{
		reg: f.reg, viewStore: f.store, seedStore: f.store, dd: f.dataDir,
		restartMem: mem, wakeMem: newSidecarWakeMemory(false),
		restartGain: gain, restartLeg: leg, wakeLeg: func(context.Context) {},
	}
	return d, b
}

// TestFastBootFirstPassDoesNotWaitForTheSeeds is witness (a): with any one
// seed held on a barrier, the first tick still runs the boot full pass, and
// the legs that read the seeds' memories reach the loop only once the seeds
// have returned.
func TestFastBootFirstPassDoesNotWaitForTheSeeds(t *testing.T) {
	for _, seed := range []string{"restart seed", "sidecar wake seed", "runs boot pass", "schedule converge", "system pointer"} {
		t.Run(seed, func(t *testing.T) {
			swapBootSteps(t)
			barrier := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(barrier) }) }
			hold := func() { <-barrier }
			switch seed {
			case "restart seed", "sidecar wake seed":
				bootBeforeBaseline = func(step string) {
					if step == seed {
						hold()
					}
				}
			case "runs boot pass":
				bootRunsPass = func(context.Context) { hold() }
			case "schedule converge":
				bootSchedule = func(context.Context, *scheduleDeps) error { hold(); return nil }
			case "system pointer":
				bootSystem = func(context.Context, *systemLeg) { hold() }
			}

			ctx := context.Background()
			f := newFastFixture(t)
			reconciled := make(chan struct{}, 4)
			d, b := bootFixture(t, f, func() { reconciled <- struct{}{} })
			b.system = &systemLeg{} // armed; its observe is the swapped step
			readyc := make(chan func(), 1)
			go func() {
				readyc <- b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, time.Unix(1762382167, 0)) })
			}()
			var ready func()
			// Before the fixture's own cleanups: a failing run leaves start
			// or the seeds blocked; free them and wait them out first.
			t.Cleanup(func() {
				unblock()
				if ready == nil {
					ready = <-readyc
				}
				ready()
			})

			select {
			case <-reconciled:
			case <-time.After(bootFailAfter):
				t.Fatalf("the first full pass waited for the %s", seed)
			}
			ready = <-readyc
			if d.restartGain != nil || d.restartLeg != nil || d.wakeLeg != nil || d.systemLeg != nil {
				t.Fatalf("a leg reading a seed's memory reached the loop while the %s was still running", seed)
			}

			unblock()
			ready()
			if d.restartGain == nil || d.restartLeg == nil || d.wakeLeg == nil || d.systemLeg == nil {
				t.Fatal("ready returned without handing the loop the seeded legs")
			}
		})
	}
}

// TestFastBootFirstPassWaitsForTheViews is witness (b): the first full pass
// starts only after the moves hold view and then the offline keep view have
// returned, and the schedule converge, which reads the hold view, also
// starts after them.
func TestFastBootFirstPassWaitsForTheViews(t *testing.T) {
	swapBootSteps(t)
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	bootMovesHolds = func(context.Context, release.Store) { note("holds") }
	bootOfflineView = func(context.Context, release.Store) { note("offline") }
	bootSchedule = func(context.Context, *scheduleDeps) error { note("schedule"); return nil }

	ctx := context.Background()
	f := newFastFixture(t)
	passes := 0
	d, b := bootFixture(t, f, func() { passes++; note("reconcile") })
	ready := b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, time.Unix(1762382167, 0)) })
	ready()

	at := func(s string) int { return slices.Index(order, s) }
	if at("holds") < 0 || at("offline") < 0 || at("reconcile") < 0 || at("schedule") < 0 {
		t.Fatalf("order %v: a step did not run", order)
	}
	if !(at("holds") < at("offline") && at("offline") < at("reconcile")) {
		t.Fatalf("order %v: the first pass started before the views had returned", order)
	}
	if at("offline") > at("schedule") {
		t.Fatalf("order %v: the schedule converge started before the views", order)
	}
	if passes != 1 {
		t.Fatalf("the boot full pass ran %d times at arming, want once", passes)
	}
}

// TestFastBootRestartBaselineNeitherReplaysNorSwallows is witness (c),
// through the production restart seed and legs: a restart request already
// in the store at boot is not replayed, an app the first pass mints is a
// baseline rather than a request, and a request written after the seed is
// acted on at the next serial move. The boot pass runs once, at arming.
func TestFastBootRestartBaselineNeitherReplaysNorSwallows(t *testing.T) {
	swapBootSteps(t)

	ctx := context.Background()
	f := newFastFixture(t)
	served := execRoute("one.example.com", "bab", "shop")
	minted := execRoute("two.example.com", "bab", "cafe")
	if err := f.reg.Upsert(served); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	now := time.Unix(1762382167, 0)
	// History: a request for the app the box serves, one for the app its
	// first pass will mint, and the serial bumps behind them.
	for _, app := range []string{"shop", "cafe"} {
		if err := release.TouchRestartGen(ctx, f.store, "bab", app); err != nil {
			t.Fatalf("touch restart gen: %v", err)
		}
	}
	if err := release.BumpSerial(ctx, f.store, now.Add(-time.Minute)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}

	passes := 0
	d, b := bootFixture(t, f, func() {
		passes++
		if err := f.reg.Upsert(minted); err != nil {
			t.Errorf("mint: %v", err)
		}
	})
	var bounced []string
	b.restartGain, b.restartLeg = armRestartLegs(f.reg, f.store, f.dataDir, b.restartMem,
		func(h string) bool { bounced = append(bounced, h); return true }, nil)

	ready := b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, now) })
	ready()
	fastTick(ctx, d, now.Add(2*time.Second)) // inside the clamp; gains the minted app
	if passes != 1 {
		t.Fatalf("the boot full pass ran %d times by the second tick, want once", passes)
	}

	move := func(at time.Time) {
		t.Helper()
		if err := release.BumpSerial(ctx, f.store, at); err != nil {
			t.Fatalf("bump serial: %v", err)
		}
		fastTick(ctx, d, at)
	}
	move(now.Add(time.Hour)) // an unrelated move
	if len(bounced) != 0 {
		t.Fatalf("bounced %v on the first move: history replayed, or a minted route taken as a request", bounced)
	}

	if err := release.TouchRestartGen(ctx, f.store, "bab", "shop"); err != nil {
		t.Fatalf("touch restart gen: %v", err)
	}
	move(now.Add(2 * time.Hour))
	if !slices.Equal(bounced, []string{served.Host}) {
		t.Fatalf("bounced %v after a request written after the seed, want [%s]", bounced, served.Host)
	}

	if err := release.TouchRestartGen(ctx, f.store, "bab", "cafe"); err != nil {
		t.Fatalf("touch restart gen: %v", err)
	}
	move(now.Add(3 * time.Hour))
	if !slices.Equal(bounced, []string{served.Host, minted.Host}) {
		t.Fatalf("bounced %v after a request for the minted app, want it added", bounced)
	}
}

// TestFastBootRequestDuringTheSeedsIsNeverHalfTaken is the overlap the
// whole-branch review found (Astra P1). The request baselines are held
// before they read anything; the first tick finishes; a restart request
// and a sidecar wake land, with their serial bump; then the baselines read.
// Those reads take both requests as history, so their serial bump must be
// history too: the first tick may not seed the serial while the baselines
// are unread. Otherwise the second tick processes the bump as a move and the
// legs, comparing against a baseline that already holds the request, drop
// it. A request written once the baselines have read is acted on at the next
// move. A boot full pass that ran before the serial was seeded is run once
// more after it is, for whatever the bump behind the seed carried.
func TestFastBootRequestDuringTheSeedsIsNeverHalfTaken(t *testing.T) {
	swapBootSteps(t)
	barrier := make(chan struct{})
	bootBeforeBaseline = func(step string) {
		if step == "restart seed" { // before either baseline reads
			<-barrier
		}
	}

	ctx := context.Background()
	f := newFastFixture(t)
	served := execRoute("one.example.com", "bab", "shop")
	sidecar := wakeSidecarRoute("old.shop.sidecar.internal", "bab", "shop", "old")
	for _, rt := range []registry.Route{served, sidecar} {
		if err := f.reg.Upsert(rt); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	now := time.Unix(1762382167, 0)
	if err := release.BumpSerial(ctx, f.store, now.Add(-time.Minute)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}

	passes := 0
	d, b := bootFixture(t, f, func() { passes++ })
	var bounced []string
	restartLegs := 0
	gain, leg := armRestartLegs(f.reg, f.store, f.dataDir, b.restartMem,
		func(h string) bool { bounced = append(bounced, h); return true }, nil)
	b.restartGain = gain
	b.restartLeg = func(ctx context.Context) { restartLegs++; leg(ctx) }
	var woken []registry.Route
	wakeLegs := 0
	b.wakeLeg = func(ctx context.Context) {
		wakeLegs++
		routes, err := f.reg.List()
		if err != nil {
			t.Errorf("list: %v", err)
			return
		}
		m, _ := sidecarWakeLeg(ctx, routes, f.store, b.wakeMem, nil)
		woken = append(woken, m...)
	}

	ready := b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, now) })
	if passes != 1 {
		t.Fatalf("the first tick ran %d full passes, want the boot pass", passes)
	}
	if d.seeded {
		t.Fatal("the first tick seeded the serial while the request baselines were unread")
	}
	// Both requests land with their bump, then the baselines read.
	if err := release.TouchRestartGen(ctx, f.store, "bab", "shop"); err != nil {
		t.Fatalf("touch restart gen: %v", err)
	}
	touchSidecarWake(t, ctx, f.store, "bab", "shop", "old")
	if err := release.BumpSerial(ctx, f.store, now.Add(time.Second)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}
	close(barrier)
	ready()
	fastTick(ctx, d, now.Add(2*time.Second)) // the second tick
	fastTick(ctx, d, now.Add(6*time.Second)) // past the clamp
	if restartLegs > 0 && len(bounced) == 0 {
		t.Fatal("the restart request's serial move was processed, but its baseline had already taken it as history: lost")
	}
	if wakeLegs > 0 && len(woken) == 0 {
		t.Fatal("the wake's serial move was processed, but its baseline had already taken it as history: lost")
	}
	if passes != 2 {
		t.Fatalf("%d full passes by the clamp, want 2: the boot pass ran before the serial was seeded and is not run again", passes)
	}

	// After the baselines: acted on at the next move.
	bounced, woken = nil, nil
	if err := release.TouchRestartGen(ctx, f.store, "bab", "shop"); err != nil {
		t.Fatalf("touch restart gen: %v", err)
	}
	touchSidecarWake(t, ctx, f.store, "bab", "shop", "old")
	if err := release.BumpSerial(ctx, f.store, now.Add(time.Hour)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}
	fastTick(ctx, d, now.Add(time.Hour))
	if !slices.Equal(bounced, []string{served.Host}) {
		t.Fatalf("bounced %v at the next move, want [%s]", bounced, served.Host)
	}
	if len(woken) != 1 || woken[0].Host != sidecar.Host {
		t.Fatalf("woke %v at the next move, want [%s]", woken, sidecar.Host)
	}
}

// TestFastBootWakesASidecarTheFirstPassMints: the sidecar wake baseline is
// taken over the routes the box served when it armed. A sidecar the first
// pass mints with a wake already standing at it is the create-then-wake flow
// and is woken on the next move; a sidecar served at arming keeps its wake
// as history.
func TestFastBootWakesASidecarTheFirstPassMints(t *testing.T) {
	swapBootSteps(t)

	ctx := context.Background()
	f := newFastFixture(t)
	old := wakeSidecarRoute("old.shop.sidecar.internal", "bdm", "shop", "old")
	bot := wakeSidecarRoute("bot.shop.sidecar.internal", "bdm", "shop", "bot")
	if err := f.reg.Upsert(old); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	touchSidecarWake(t, ctx, f.store, "bdm", "shop", "old") // history
	touchSidecarWake(t, ctx, f.store, "bdm", "shop", "bot") // create-then-wake, before the mint
	now := time.Unix(1762382167, 0)
	if err := release.BumpSerial(ctx, f.store, now.Add(-time.Minute)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}

	d, b := bootFixture(t, f, func() {
		if err := f.reg.Upsert(bot); err != nil {
			t.Errorf("mint: %v", err)
		}
	})
	var moved []registry.Route
	b.wakeLeg = func(ctx context.Context) {
		routes, err := f.reg.List()
		if err != nil {
			t.Errorf("list: %v", err)
			return
		}
		m, _ := sidecarWakeLeg(ctx, routes, f.store, b.wakeMem, nil)
		moved = append(moved, m...)
	}

	ready := b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, now) })
	ready()
	fastTick(ctx, d, now.Add(2*time.Second)) // the second tick: the serial is seeded by now
	if err := release.BumpSerial(ctx, f.store, now.Add(time.Hour)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}
	fastTick(ctx, d, now.Add(time.Hour))

	if len(moved) != 1 || moved[0].Host != bot.Host {
		t.Fatalf("woke %v on the first move, want only the sidecar the first pass minted", moved)
	}
}

// TestFastBootActsOnTheRunsTheFirstTickNoted: a run queued after the runs
// boot pass has read the records, and noted by the first tick's reconcile
// while that boot pass is still running, is picked neither by the first
// tick's runs pass (runsWorker.booted) nor by the boot pass (its listing is
// older). ready's runs pass picks it, rather than the next full pass.
func TestFastBootActsOnTheRunsTheFirstTickNoted(t *testing.T) {
	swapBootSteps(t)
	ctx := context.Background()
	f := newFastFixture(t)
	// A run already queued at boot, on a row this box does not serve. The
	// boot pass reads it with every other record, then asks whether it owns
	// the row: the test holds it there, after its listing, before it is done.
	const other = "other.example.com"
	earlier := runRecord()
	earlier.Host = other
	if err := provision.CreateRecord(ctx, f.store, earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordRun(ctx, f.store, earlier.Account, earlier.App, other,
		provision.RunAdmit(provision.RunAdmission{ID: "run_zyxwvutsrqponmlkjihgfedcba", By: "op@example.com", Deadline: time.Now().Add(time.Minute)})); err != nil {
		t.Fatal(err)
	}
	listed, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	owned := runOwnedRoute(runHost)
	routes := func(h string) (*registry.Route, error) {
		if h == other {
			once.Do(func() { close(listed); <-release })
			return nil, nil
		}
		return owned(h)
	}
	var launched execLog
	w := testWorker(f.store, routes, "box-1", "boot-1", &launched)
	w.dataDir = t.TempDir()
	w.booted.Store(false) // a fresh agent: the boot pass has not run
	prev := armedRuns.Load()
	armedRuns.Store(w)
	t.Cleanup(func() { armedRuns.Store(prev) })
	bootRunsPass = runRunsBootPass
	bootRunsNotes = runRunsPass

	var id string
	d, b := bootFixture(t, f, func() {
		select { // the boot pass has read the records, and is held
		case <-listed:
		case <-time.After(bootFailAfter):
			t.Error("the runs boot pass never reached its owned-route check beside the first tick")
			return
		}
		var rec provision.Record
		rec, id = queueRun(t, f.store, time.Now().Add(time.Minute))
		w.note(rec)      // reconcile's note
		runRunsPass(ctx) // the full pass's runs leg
	})
	ready := b.start(ctx, d, func(ctx context.Context) { fastTick(ctx, d, time.Unix(1762382167, 0)) })
	if n := launched.count(); n != 0 {
		t.Fatalf("%d runs launched by the first tick, want 0: a runs pass acted before the boot pass finished", n)
	}
	close(release)
	ready()
	if n := launched.count(); n != 1 {
		t.Fatalf("%d runs launched after ready, want 1: the queued run the first tick noted waits for the next full pass", n)
	}
	got, err := provision.GetRecord(ctx, f.store, "bab", "shop", runHost)
	if err != nil || got.ActiveRun == nil || got.ActiveRun.ID != id || got.ActiveRun.State != provision.RunPicked || got.ActiveRun.Box != "box-1" {
		t.Fatalf("record after ready: %+v, %v; want run %s picked by box-1", got.ActiveRun, err, id)
	}
}

// TestFastConvergeLoopArmsThroughFastBoot pins the wiring the witnesses
// above rely on: fastConvergeLoop reaches the views and the seeds only
// through fastBoot, so their order is the one fastBoot.start keeps.
func TestFastConvergeLoopArmsThroughFastBoot(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	banned := map[string]bool{
		"refreshMovesHolds": true, "refreshOfflineView": true, "restartSeed": true, "restartBaseline": true,
		"sidecarWakeSeed": true, "sidecarWakeBaseline": true, "runRunsBootPass": true,
	}
	found, starts, loops := false, 0, 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "fastConvergeLoop" {
			continue
		}
		found = true
		for _, stmt := range fn.Body.List {
			loop, ok := stmt.(*ast.ForStmt)
			if !ok {
				continue
			}
			readyAt, tickAt := token.NoPos, token.NoPos
			ast.Inspect(loop.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok {
						switch {
						case id.Name == "ready" && readyAt == token.NoPos:
							readyAt = call.Pos()
						case id.Name == "fastTick" && tickAt == token.NoPos:
							tickAt = call.Pos()
						}
					}
				}
				return true
			})
			if readyAt == token.NoPos || tickAt == token.NoPos || readyAt > tickAt {
				t.Error("fastConvergeLoop's tick loop does not call ready() before fastTick: the seeded legs never reach the loop, or reach it after a tick that can act on a move")
			}
			loops++
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if banned[fun.Name] {
					t.Errorf("fastConvergeLoop calls %s itself; it belongs to fastBoot", fun.Name)
				}
			case *ast.SelectorExpr:
				switch fun.Sel.Name {
				case "start":
					starts++
				case "converge", "observe":
					t.Errorf("fastConvergeLoop calls .%s itself; the arming one belongs to fastBoot", fun.Sel.Name)
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("no fastConvergeLoop in agent.go")
	}
	if loops != 1 {
		t.Fatalf("fastConvergeLoop has %d for loops at its top level, want the tick loop alone", loops)
	}
	if starts != 1 {
		t.Fatalf("fastConvergeLoop calls .start %d times, want once (fastBoot.start)", starts)
	}
}
