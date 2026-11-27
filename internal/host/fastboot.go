package host

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fastBoot is the start of fastConvergeLoop, in the order the first full
// pass needs (fleet first reconcile, Task 4). The loop's first tick runs the
// boot full pass (requestBootFullPass), and on a fleet box that pass mints
// the routes a stopped box missed, so it runs as soon as what it reads is
// built:
//
//  1. The request baselines (restart, then sidecar wake) start first, on a
//     goroutine of their own, over the routes the box serves at arming. They
//     read neither view, so they start before the view walks, where they
//     always ran.
//  2. The views, on the loop's goroutine: the moves hold view, then the
//     offline keep view. An unbuilt hold view freezes every host (moves spec
//     §9.4), and keep answers false only once the offline view has read a
//     listing (movesoffline.go), so no pass starts before both have returned.
//     The rest of the seeds (the runs boot pass, the schedule converge, the
//     system pointer) follow on the seeds' goroutine once the views are
//     built: the converger reads the hold view (Converger.Frozen).
//  3. The first tick, at once rather than after a tick's sleep, on the loop's
//     goroutine like every tick. It reads the serial only if the request
//     baselines have finished (fastDeps.serialAfter); otherwise it leaves
//     the serial unseeded and still runs the boot full pass, which needs no
//     serial.
//  4. ready, which the loop calls before its second tick, on the loop's
//     goroutine: it waits for the seeds, runs one runs pass for what the
//     first tick noted, and only then hands the loop the legs that read the
//     seeds' memories.
//
// Why each seed's promise still holds:
//
//   - The serial is never seeded before the request baselines have read.
//     A request that lands before a baseline reads it is history, and so is
//     its serial bump, which the seed then absorbs: the old order's rule,
//     where both baselines finished before the first tick. Were the serial
//     seeded first, that bump would come back as a move the legs answer
//     from a baseline that already holds the request, and the request would
//     be lost (whole-branch review, Astra P1).
//   - The restart, sidecar wake and schedule legs act only on a serial MOVE,
//     and no tick before ready can see one: the first good serial read only
//     seeds lastSerial (fastTick). ready runs before the second tick, so
//     every baseline exists before the first move is acted on. The two legs
//     that run on every tick and read seeded memory, restartGain and the
//     system leg's tick, are left off the first tick for the same reason.
//   - The sidecar baseline is taken over the route list read before the
//     first pass, never over what that pass leaves. A sidecar the pass mints
//     with a wake already standing at it is the create-then-wake flow, and is
//     woken on the next move (sidecarWakeChanges), not recorded as history.
//     The restart seed lists the routes itself; an app the first pass mints
//     is a baseline whichever of the seed or the second tick's restartGain
//     (restartGainSeed) reads it first, never a request.
//   - A boot full pass that ran while the serial was unseeded is requested
//     once more when the serial is seeded (fastTick), so a change whose bump
//     the seed absorbed while that pass was running is still converged.
//   - The schedule converger and the runs worker already take calls from
//     more than one goroutine and order them themselves: Converger.Pass holds
//     its mutex for the whole pass, and a runs pass that starts before the
//     runs boot pass has finished acts on nothing and keeps reconcile's notes
//     (runsWorker.booted), which ready then takes.
type fastBoot struct {
	reg        *registry.Registry
	viewStore  release.Store // the views' reads
	seedStore  release.Store // the seeds' reads
	dd         string
	sd         *scheduleDeps
	restartMem *restartMemory
	wakeMem    *sidecarWakeMemory
	system     *systemLeg // nil: not armed

	// The legs ready hands the loop once the seeds have returned.
	restartGain func(ctx context.Context, now time.Time)
	restartLeg  func(ctx context.Context)
	wakeLeg     func(ctx context.Context)

	arming  *startupSteps // the loop goroutine's arming lines; nil in tests
	log     *startupLog   // nil in tests
	seedOps *storeCounter // seedStore's counter, or nil
}

// The boot steps, production by default. Tests replace them to hold one
// step on a barrier or to record the order the steps ran in. The request
// baselines are called directly (restartSeed is a census authority unit
// whose production caller must stay visible); bootBeforeBaseline is the
// tests' hold in front of each, nil in production.
var (
	bootBeforeBaseline func(step string)
	bootMovesHolds     = refreshMovesHolds
	bootOfflineView    = func(ctx context.Context, s release.Store) {
		refreshOfflineView(ctx, s, armedOfflineView(), bootWalkShare(ctx))
	}
	bootRunsPass  = runRunsBootPass
	bootRunsNotes = runRunsPass
	bootSchedule  = func(ctx context.Context, sd *scheduleDeps) error { return sd.converge(ctx) }
	bootSystem    = func(ctx context.Context, l *systemLeg) { l.observe(ctx) }
)

// start runs fastBoot's order: the request baselines started, the views
// built, then first (the loop's first tick), and returns ready. The loop
// calls ready before its second tick, and before any other tick: it is what
// hands the loop the seeded legs.
//
// The offline keep view's record listing is the boot walk (walkshare.go): the
// runs boot pass and the first tick's reconcile reuse it rather than listing
// the records again, and each still reads every record itself. first gets
// the context that carries it; it ends with first and the runs boot pass.
func (b *fastBoot) start(ctx context.Context, d *fastDeps, first func(context.Context)) (ready func()) {
	// The routes the box serves now, before the first pass mints anything:
	// the sidecar baseline is taken over this list (fastBoot's comment).
	routes, listErr := b.reg.List()
	boot := withBootWalk(ctx, b.viewStore) // the serial, read before the walk
	baselined, viewsBuilt, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		b.seed(ctx, boot, routes, listErr, baselined, viewsBuilt)
	}()
	// The hold view lists for itself: a moves view (fresh-read rules).
	bootMovesHolds(ctx, b.viewStore)
	b.arming.done("moves holds")
	bootOfflineView(boot, b.viewStore)
	b.arming.done("offline view")
	close(viewsBuilt)
	d.serialAfter = baselined
	first(boot)
	var once sync.Once
	return func() {
		once.Do(func() {
			wait := b.log.steps("seeds: ", nil)
			waitSeeds(done)
			wait.done("second tick wait")
			// The first tick's runs pass may have run before the runs boot
			// pass had finished, and then acted on nothing: a run queued after
			// the boot pass read the records waits in the notes. This pass
			// acts on them now, rather than at the next full pass.
			bootRunsNotes(ctx)
			wait.done("runs notes")
			d.serialAfter = nil
			d.restartGain, d.restartLeg, d.wakeLeg, d.systemLeg = b.restartGain, b.restartLeg, b.wakeLeg, b.system
		})
	}
}

// waitSeeds waits for done, saying once in the journal when that has taken
// longer than slowLegAfter: the loop stands still meanwhile, after "armed".
func waitSeeds(done <-chan struct{}) {
	slow := time.NewTimer(slowLegAfter)
	defer slow.Stop()
	select {
	case <-done:
		return
	case <-slow.C:
		log.Printf("agent: fast converge: the second tick is still waiting for the startup seeds after %s", slowLegAfter)
	}
	<-done
}

// seed runs the seeds, in order: the request baselines, then (closing
// baselined) the rest once viewsBuilt is closed. routes is the list read at
// arming, nil with listErr when it could not be read. Its own goroutine: it
// touches nothing the loop reads until the loop has seen baselined (the
// serial) or ready has waited for it (everything else).
// boot is ctx with the boot walk, for the runs boot pass alone.
func (b *fastBoot) seed(ctx, boot context.Context, routes []registry.Route, listErr error, baselined chan<- struct{}, viewsBuilt <-chan struct{}) {
	steps := b.log.steps("seeds: ", b.seedOps)
	if bootBeforeBaseline != nil {
		bootBeforeBaseline("restart seed")
	}
	restartSeed(ctx, b.reg, b.seedStore, b.dd, b.restartMem)
	steps.done("restart seed")
	if bootBeforeBaseline != nil {
		bootBeforeBaseline("sidecar wake seed")
	}
	// An unread list leaves the wake memory unseeded on purpose
	// (sidecarWakeSeed): the first leg pass is then the baseline.
	if listErr != nil {
		logSidecarWakeListError(listErr)
	} else {
		sidecarWakeBaseline(ctx, routes, b.seedStore, b.wakeMem)
	}
	steps.done("sidecar wake seed")
	close(baselined)
	<-viewsBuilt
	steps.done("views wait")
	// carlos run's boot pass (run spec §5.2, index item 2): it must not wait
	// for a reconcile pass on a box whose first one is a minute away, since
	// the CLI expires a run at 60 s. A runs pass that starts before it has
	// finished does nothing and keeps reconcile's notes (runsWorker.booted);
	// ready runs one more pass for the notes the first tick left.
	bootRunsPass(boot)
	steps.done("runs boot pass")
	// The schedule converge's own seed, on restartSeed's precedent: the leg
	// runs only on a serial MOVE, so without one pass here a box that booted
	// after the bump would carry no timer rows (and report no status) until
	// the hourly floor in adoptLoop. It also seeds the converger's etag
	// memory, which is what makes a run signal older than this process read
	// as history rather than as a fresh request to run.
	if err := bootSchedule(ctx, b.sd); err != nil {
		log.Printf("agent: schedule converge (start): %v", err)
	}
	steps.done("schedule converge")
	if b.system != nil {
		// Read through the seeds' counting store for this one observe only.
		plain := b.system.store
		b.system.store = b.seedStore
		bootSystem(ctx, b.system)
		b.system.store = plain
	}
	steps.done("system pointer")
	steps.total("total")
}
