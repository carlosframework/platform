package activator

// Rootfs apps Plan 3, Group W, Task W1b: the Service half of a rootfs
// instance's workers (spec §5.4). The workers a build declares are
// registered by doWake's last step and started by the resident tick once
// the entry is awake under its lease watch (Paul's ruling, W1 round 2: no
// worker starts inside doWake), run beside web under its lease,
// are restarted with the co-spawn backoff whenever they exit (a clean exit
// included), never take web down, stop first and are proven gone before
// the lease goes, stop at once when the lease is lost, and are reported
// per host. The backend half is W1a's RootfsWorkerBackend.
//
// Every write below is under a.mu; every control request, file write,
// manifest read and proof runs off it. A worker's handle is written only
// by installRootfsWorkerLocked (TestResidentProcessInstallsGoThroughOnePlace).
//
// One worker unit exists per host and name, whatever the generation, so a
// proof is by name (RootfsWorkerGone): it proves the live worker of that
// name and every stray of it. Work on one name is serialised two ways: a
// start (a first start or a restart, both from the tick) holds starting
// and startDone, and a stop or a stray's re-proof holds the name's claim
// (workerProofs). A stop proves a starting name once its start has ended;
// the lease-loss stop and the stray re-proof skip a name that is starting,
// whose own cleanup proves what it started.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// rootfsWorker is one declared worker of a rootfs entry, or a stray of one
// (a worker whose stop is not proven). Every field is written under a.mu.
type rootfsWorker struct {
	name string
	// proc is the worker's handle. Set only in installRootfsWorkerLocked
	// [pf W1.11]; it stays the last installed handle until the next
	// install, so an exited one is what the supervisor reads.
	proc Proc
	// gen is the generation whose environment and image the worker runs.
	gen uint64
	// build is stagedIdentityOf that generation. It is the worker's own
	// pin in the generations file, kept through a stray until proven gone,
	// so it survives dropMember of its generation.
	build   release.StagedIdentity
	started time.Time
	// retryAt is when the next restart may run. Zero means an exit not yet
	// noted (superviseRootfsLocked notes it, and sets it); set means the
	// exit is noted and the restart waits for it.
	retryAt time.Time
	backoff time.Duration
	// fenceBackoff paces starts the unlabelled-row fence (R1) refused,
	// sidecarRestartBase doubling to sidecarRestartMax. It is apart from
	// backoff, the crash history, which a refusal never touches, and is
	// cleared when a start installs (M1 review Astra P2-3).
	fenceBackoff time.Duration
	restarts     int
	// crashLoop: the backoff reached sidecarRestartMax.
	crashLoop bool
	// starting marks a start in flight off a.mu; startDone is closed when
	// it has finished, however it finished.
	starting  bool
	startDone chan struct{}
	// lastExitEvent is when RFS-3-C09 was last emitted, at most once a
	// minute in a crash loop.
	lastExitEvent time.Time
	// startFailed: the last start installed nothing (no handle, or one
	// proven gone or left a stray), so the exit the supervisor notes has
	// no exit record of its own.
	startFailed bool
	// strayAt is when a stray's stop was last tried: the sweep re-tries it
	// at most every actStopTimeout.
	strayAt time.Time
	// registered is when this generation's worker was registered (the
	// Service clock): a replicated deploy judges a worker that never
	// started only once residentPoll + workerStartBound have passed since
	// (replicaSwitchProof).
	registered time.Time
	// pending: declared by the wake and never started on this entry. The
	// tick's first pass starts it, with no backoff and no crash counted
	// (Paul's ruling, W1 round 2).
	pending bool
	// unproven is a stray's handle whose stop was not proven (nil when
	// none was returned). Each re-proof stops it again, to close its
	// listeners once its observer has returned, and no worker of its name
	// starts until it has ended [pf W1.17].
	unproven Proc
}

// WorkerReport is one worker's line for a host (W1.25).
type WorkerReport struct {
	Name     string
	State    string // WorkerRunning, WorkerRestarting, WorkerCrashLoop or WorkerStopped
	Restarts int
}

// The states RootfsWorkers reports.
const (
	WorkerRunning    = "running"
	WorkerRestarting = "restarting"
	WorkerCrashLoop  = "crash-loop"
	WorkerStopped    = "stopped"
)

// workerListenerWait bounds a worker handle's own Stop, asked only to close
// its listeners once the unit is proven gone or has exited [pf W1.8, W1.17].
// The termination proof is RootfsWorkerGone's, on its own bounds.
const workerListenerWait = 2 * time.Second

// workerStartBound bounds one worker start (a first start or a restart),
// from its preparation to root's answer: one control request. A var so
// tests shrink it.
var workerStartBound = instancectl.DeadlineControl

// workerProofBound is how long a worker's stop takes to be proven at most:
// RootfsWorkerGone's own bounds (root's stop on DeadlineControl, then the
// cgroup wait on roleEmptyBound) and the handle's listener close. A var so
// tests shrink it.
var workerProofBound = instancectl.DeadlineControl + roleEmptyBound + workerListenerWait

// workerStartLead is the safe time a worker start needs left on the lease
// when its gate is asked (C7, the rule R0.2 sets for a release): the start
// may not be interruptible once root has it, so it must be able to end on
// its own bound and then be stopped and proven inside the lease's safety
// deadline. A gate with less left refuses the start.
func workerStartLead() time.Duration { return workerStartBound + workerProofBound }

// errWorkerNoHeadroom refuses a worker start that could not be started,
// stopped and proven before the lease's safety deadline.
var errWorkerNoHeadroom = errors.New("activator: the instance's lease is too close to its safety deadline to start a worker")

// workerHeadroom is the gate's lease deadline check, read as runRelease
// reads it (watchOf, SafeUntil, on the real clock as the lease runs, or
// a.leaseNow when a test sets it): nil when rep's safety deadline is more
// than workerStartLead away, or when rep has no lease signal (the tick's
// rep.Err check is then its only line, as for its web). Never call it with
// a.mu held.
func (a *Service) workerHeadroom(rep Rep) error {
	held := watchOf(rep)
	if held == nil {
		return nil
	}
	until, err := held.SafeUntil()
	now := time.Now
	if a.leaseNow != nil {
		now = a.leaseNow
	}
	if err != nil || until.Sub(now()) <= workerStartLead() {
		return fmt.Errorf("%w: %w", errSwapLeaseLost, errWorkerNoHeadroom)
	}
	return nil
}

// errWorkerStray refuses a worker's start beside a stray it must not run
// beside (W1.14): a worker of another generation, or of the same name,
// whose stop is not proven.
var errWorkerStray = errors.New("activator: a worker of this instance is not proven stopped")

// errWorkerGeneration refuses a worker's restart once its generation is no
// longer the entry's current one (a swap's handover stops it instead).
var errWorkerGeneration = errors.New("activator: the worker's generation is no longer the instance's current one")

// rootfsWorkerFiles is the backend's removal of a worker's files, called
// only over RootfsWorkerGone's nil (INV-2). ExecBackend has it; SplitBackend
// forwards it for an exec row.
type rootfsWorkerFiles interface {
	removeRootfsWorkerFiles(rt registry.Route, name string)
}

var (
	_ rootfsWorkerFiles = (*ExecBackend)(nil)
	_ rootfsWorkerFiles = (*SplitBackend)(nil)
)

// removeRootfsWorkerFiles forwards to the exec side for an exec row; a
// unit-backed row has no worker files.
func (b *SplitBackend) removeRootfsWorkerFiles(rt registry.Route, name string) {
	if rt.Backing != registry.BackingUnit {
		if f, ok := b.Exec.(rootfsWorkerFiles); ok {
			f.removeRootfsWorkerFiles(rt, name)
		}
	}
}

// workerExitReader is a worker handle that kept its exit record
// (unitProc.WorkerExit).
type workerExitReader interface {
	WorkerExit() (instancectl.ExitRecord, bool)
}

// workerNames is the workers procs declares, sorted, refused unless the
// declaration passes the ship door's own rule [pf W1.15].
func workerNames(procs map[string]release.Process) ([]string, error) {
	if err := release.ValidateProcesses(procs); err != nil {
		return nil, err
	}
	var names []string
	for name := range procs {
		if release.ValidWorkerName(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// declareRootfsWorkers is doWake's last step (spec §5.4; Paul's ruling, W1
// round 2): it starts nothing. It registers the workers the wake's
// generation declares (the generation wake installs as e.gen, never the
// live link) as pending, while the entry is still waking, so the resident
// tick's first pass after the entry is awake, under its lease watch,
// starts them through workerGate. The caller does not hold a.mu.
func (a *Service) declareRootfsWorkers(e *actEntry, rt registry.Route, w *wokenInstance) {
	a.registerRootfsWorkers(e, rt, w.gen, func() bool { return e.state == actWaking })
}

// registerRootfsWorkers is the one place a generation's declared workers
// are registered (doWake's last step, and an overlap swap's handover): it
// reads the workers g declares and, under a.mu, registers each as pending
// on e while e is still the host's and still() holds. It starts nothing:
// the tick's first pass starts each through workerGate. A declaration that
// cannot be read or is not valid registers none and logs once; web serves.
// A worker of the same name still holding a handle or a start (none
// should be left by then) becomes a stray, due at once, so its handle is
// never lost and the stray rule keeps the new set from starting beside it.
// The caller does not hold a.mu: the read is file I/O.
func (a *Service) registerRootfsWorkers(e *actEntry, rt registry.Route, g Gen, still func() bool) {
	if !rt.Rootfs() || e.worker {
		return
	}
	// failed marks g's registration as failed, not empty (#511 final wave,
	// item 4): a replicated step answers it as workers failed, never as a
	// clean proof.
	failed := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.entries[e.host] == e && still() {
			e.workersUnregistered = g.N
		}
	}
	procs, err := a.declaredProcesses(rt, g)
	if err != nil {
		log.Printf("activator: %s: build %s: its declared processes cannot be read, so this box runs web alone: %v", rt.Host, g.Build, err)
		failed()
		return
	}
	names, err := workerNames(procs)
	if err != nil {
		log.Printf("activator: %s: build %s: its declared processes are not valid, so this box runs no worker of it: %v", rt.Host, g.Build, err)
		failed()
		return
	}
	if len(names) == 0 {
		// A declaration read successfully that names no worker.
		return
	}
	if _, ok := a.backend.(RootfsWorkerBackend); !ok {
		log.Printf("activator: %s: build %s declares workers (%s); this backend cannot run them, so web runs alone", rt.Host, g.Build, strings.Join(names, ", "))
		failed()
		return
	}
	build, err := stagedIdentityOf(g)
	if err != nil {
		log.Printf("activator: %s: build %s: no worker registered: %v", rt.Host, g.Build, err)
		failed()
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[e.host] != e || !still() {
		return
	}
	if e.rootfsWorkers == nil {
		e.rootfsWorkers = map[string]*rootfsWorker{}
	}
	for _, name := range names {
		if old := e.rootfsWorkers[name]; old != nil && (old.starting || old.proc != nil) {
			old.strayAt, old.unproven = time.Time{}, old.proc
			if !slices.Contains(e.strayRootfsWorkers, old) {
				e.strayRootfsWorkers = append(e.strayRootfsWorkers, old)
			}
		}
		e.rootfsWorkers[name] = &rootfsWorker{name: name, gen: g.N, build: build, pending: true, registered: a.now()}
	}
}

// handOverRootfsWorkers is an overlap swap's step 8 for a rootfs row (spec
// §5.2, §5.4; W2, under Paul's ruling that only the tick starts a worker):
// with the new web serving and the retiring generation dropped, every
// worker of the entry not of the switched generation (and every stray of
// one) is stopped and proven gone through stopRootfsWorkers's parallel
// stop and proof, a starting one once its start has ended. Only then is
// the switched generation's set read and registered as pending
// (registerRootfsWorkers, as doWake registers a woken one). It launches
// nothing: the tick starts the new set through workerGate, whose stray
// rule refuses each of its starts while an old worker is a stray, so two
// generations' workers never run at once. A config or restart attempt
// onto the same build hands over the same way, so the new set runs the
// new generation's environment. An entry no longer awake is the stop
// path's: it stops every worker itself. Never call it with a.mu held.
func (a *Service) handOverRootfsWorkers(e *actEntry) {
	a.mu.Lock()
	if a.entries[e.host] != e || !e.route.Rootfs() || e.worker || e.state != actAwake {
		a.mu.Unlock()
		return
	}
	g, rt := e.gen, e.route
	retiring := func(gen uint64) bool { return gen != g.N }
	old := len(workerNamesWhereLocked(e, retiring)) > 0
	a.mu.Unlock()
	if old {
		if !a.stopRootfsWorkersWhere(e, retiring) {
			log.Printf("activator: %s: a worker of an earlier generation is not yet proven stopped and released; generation %d's workers start once it is", rt.Host, g.N)
		}
		// The proven old workers' pins go; a stray's stay until it is
		// proven.
		_ = a.persistGenerations()
	}
	a.registerRootfsWorkers(e, rt, g, func() bool { return e.state == actAwake && e.gen.N == g.N })
}

// workerGate is every worker start's gate (a first start, including a
// handed-over set's, or a restart; all from the tick), asked
// under a.mu right before root is: the startup sweep proved the box clean;
// the entry is the host's, awake, unfenced, its replica holding the lease
// (ownedLocked); its current generation is the worker's; the worker is
// still the entry's; no release record is open; the stray rule; and the
// lease's safety deadline far enough away (workerHeadroom, C7).
func (a *Service) workerGate(e *actEntry, wk *rootfsWorker) func() error {
	return func() error {
		a.mu.Lock()
		rep := e.rep
		err := a.workerGateLocked(e, wk)
		a.mu.Unlock()
		if err != nil {
			return err
		}
		return a.workerHeadroom(rep)
	}
}

// workerGateLocked is workerGate's checks under a.mu. The caller holds it.
func (a *Service) workerGateLocked(e *actEntry, wk *rootfsWorker) error {
	if !a.rootfsSwept.Load() {
		return errRootfsUnswept
	}
	if err := a.startOwnedLocked(e, false); err != nil {
		return err
	}
	if e.gen.N != wk.gen {
		return errWorkerGeneration
	}
	if e.rootfsWorkers[wk.name] != wk {
		return errSwapSuperseded
	}
	if a.releaseOps[e.host] != nil {
		return errReleaseOpen
	}
	return workerStrayRuleLocked(e, wk.gen, wk.name)
}

// workerStrayRuleLocked refuses a start of worker name of generation gen
// while any stray of the entry is of another generation or has that name
// [pf W1.14]. The caller holds a.mu.
func workerStrayRuleLocked(e *actEntry, gen uint64, name string) error {
	for _, s := range e.strayRootfsWorkers {
		if s.gen != gen || s.name == name {
			return fmt.Errorf("%w: worker %s of generation %d", errWorkerStray, s.name, s.gen)
		}
	}
	return nil
}

// installRootfsWorkerLocked is the one writer of rootfsWorker.proc [pf
// W1.11]. It installs only on the host's own entry, for a worker that is
// still the entry's, while the entry is awake and owned; a resident only
// with its lease watch present (or a replica with no lease signal, which
// the tick watches). A waking entry installs none: no worker starts inside
// doWake (Paul's ruling, W1 round 2). It reports
// whether it installed; refused, the caller stops what it started and
// proves it gone. The caller holds a.mu.
func (a *Service) installRootfsWorkerLocked(e *actEntry, wk *rootfsWorker, proc Proc) bool {
	if a.entries[e.host] != e || e.rootfsWorkers[wk.name] != wk {
		return false
	}
	if e.state != actAwake || a.startOwnedLocked(e, false) != nil {
		return false
	}
	if e.route.Resident() && !residentWatchedLocked(e) {
		return false
	}
	wk.proc = proc
	return true
}

// residentWatchedLocked reports whether an awake resident is under its
// lease watch: the watch is running, or its replica has no lease signal
// for one, so the tick's rep.Err check is its watch (as
// watchResidentLeaseLocked decides). The caller holds a.mu.
func residentWatchedLocked(e *actEntry) bool {
	if e.gen.Stateless {
		return e.lifecycleDone != nil
	}
	if e.ownerDone != nil {
		return true
	}
	_, signal := e.rep.(residentOwnership)
	return !signal
}

// runWorkerStart is one start of wk, off a.mu, from the tick (a first
// start or a restart): publish the pins, launch with gate on ctx, install. It always
// ends with wk.starting false and wk.startDone closed, and by then
// whatever it started is installed, proven gone, or a stray.
func (a *Service) runWorkerStart(ctx context.Context, wb RootfsWorkerBackend, e *actEntry, rt registry.Route, wk *rootfsWorker, g Gen, web Proc, gate func() error) {
	var (
		installed, refused bool
		stray              bool
		started            Proc // a handle root returned and that was not installed
		// fenced: the gate's refusal was the unlabelled-row fence (R1).
		// It is set by the gate, which may run off this goroutine.
		fenced atomic.Bool
	)
	defer func() {
		a.mu.Lock()
		now := a.now()
		switch {
		case installed:
			wk.started, wk.retryAt, wk.startFailed, wk.pending = now, time.Time{}, false, false
			wk.fenceBackoff = 0
		case refused && fenced.Load():
			// The unlabelled-row fence (R1) refused: the record names a
			// box, has copies, or cannot be read, and each start reads it
			// again. Not a crash (no exit noted, no event, no crash loop),
			// but paced like one, so a refused worker does not read the
			// record on every tick: its own pacing (fenceBackoff, not the
			// crash backoff) doubles from sidecarRestartBase to
			// sidecarRestartMax.
			wk.startFailed = true
			if wk.fenceBackoff == 0 {
				wk.fenceBackoff = sidecarRestartBase
			} else {
				wk.fenceBackoff = min(wk.fenceBackoff*2, sidecarRestartMax)
			}
			wk.retryAt = now.Add(wk.fenceBackoff)
		case refused:
			// Not a crash: the exit is treated as noted, and the start is
			// asked again after the current backoff.
			wk.startFailed = true
			wk.retryAt = now.Add(max(wk.backoff, sidecarRestartBase))
		default:
			// A launch that failed, or ran and was stopped: one crash,
			// noted here, exactly once, so its backoff, count and events
			// (C10) advance before any stray's replacement takes its pacing
			// (Review Focus 3). started is cleared first: a failed start
			// is no healthy run.
			wk.started, wk.retryAt, wk.startFailed, wk.pending = time.Time{}, time.Time{}, true, false
			a.noteWorkerExitLocked(e, wk, now)
		}
		switch {
		case stray:
			a.strayWorkerLocked(e, wk, now, started)
		case started != nil && !workerReleased(started):
			// Proven gone, but the handle's observer or its listener
			// cleanup has not finished: kept as a stray, due again at
			// once, so no worker of its name is prepared beside it, on
			// this entry or (the stop held) a later one [pf W1.17].
			a.strayWorkerLocked(e, wk, now, started)
			wk.strayAt = time.Time{}
		}
		// It reads running now, after reading restarting: ask for a
		// report (#1865), unless it is in its crash loop, where only
		// entering and leaving the loop asks (noteWorkerExitLocked).
		// Under a.mu, which the hook's contract allows, and before
		// startDone closes, so a start that is done has asked.
		if installed && !wk.crashLoop && a.OnWorkerChange != nil {
			a.OnWorkerChange(e.host)
		}
		wk.starting = false
		close(wk.startDone)
		a.mu.Unlock()
		if installed {
			emitEvent(a.Logs, rt, "info", fmt.Sprintf(rolloutwords.EventWorkerStarted, wk.name))
		}
	}()
	// The worker's build is in the generations file before root is asked
	// (W1.19): its entry already lists it.
	if err := a.publishBeforeExec(); err != nil {
		log.Printf("activator: %s: worker %s not started: %v; the next tick retries", rt.Host, wk.name, err)
		refused = true
		return
	}
	// A stateless copy's worker, and one on an unlabelled fleet row (the
	// R1 fence), rechecks its record through the one wake gate.
	if g.Stateless && (rt.FleetBoxes != "" || unlabelledFleetRow(rt)) {
		localGate := gate
		gate = func() error {
			if err := localGate(); err != nil {
				return err
			}
			if err := a.routeCurrentUnderLease(ctx, rt, false); err != nil {
				if unlabelledFleetRow(rt) && unlabelledFenceRefusal(err) {
					fenced.Store(true)
				}
				return err
			}
			return localGate()
		}
	}
	p, err := wb.LaunchRootfsWorker(withExecGate(ctx, gate), rt, wk.name, g, web)
	if err != nil {
		if p == nil && !startMayHaveRun(nil, err) {
			// Nothing ran. A gate's refusal is no crash.
			refused = launchNotStarted(err)
			log.Printf("activator: %s: worker %s of build %s not started: %v", rt.Host, wk.name, g.Build, err)
			return
		}
		// The start may have run: proven gone, or a stray.
		log.Printf("activator: %s: worker %s of build %s may have started: %v; proving it gone", rt.Host, wk.name, g.Build, err)
		started = p
		stray = a.proveWorkerGone(wb, rt, wk.name, p) != nil
		return
	}
	a.mu.Lock()
	installed = a.installRootfsWorkerLocked(e, wk, p)
	a.mu.Unlock()
	if !installed {
		// The entry stopped or lost its lease while root
		// started it: stopped and proven before startDone closes.
		log.Printf("activator: %s: worker %s started as its instance stopped or lost its lease; stopping it", rt.Host, wk.name)
		started = p
		stray = a.proveWorkerGone(wb, rt, wk.name, p) != nil
	}
}

// proveWorkerGone stops worker name and proves it gone, off a.mu [pf W1.8]:
// each handle's stopRequested first, so its observer never stops a later
// invocation as foreign; then RootfsWorkerGone on its own bounds; then each
// handle's Stop on a short context, only to close its listeners. Proven,
// the worker's files go (INV-2). nil is the proof. ps are the name's
// handles: the live one and any stray's (nil entries are skipped).
func (a *Service) proveWorkerGone(wb RootfsWorkerBackend, rt registry.Route, name string, ps ...Proc) error {
	for _, p := range ps {
		if up, ok := p.(*unitProc); ok {
			up.stopRequested.Store(true)
		}
	}
	err := wb.RootfsWorkerGone(context.Background(), rt, name)
	for _, p := range ps {
		if p != nil {
			ctx, cancel := context.WithTimeout(context.Background(), workerListenerWait)
			_ = p.Stop(ctx)
			cancel()
		}
	}
	if err != nil {
		log.Printf("activator: %s: worker %s is not proven stopped: %v; the lease is kept until it is", rt.Host, name, err)
		return err
	}
	if f, ok := a.backend.(rootfsWorkerFiles); ok {
		f.removeRootfsWorkerFiles(rt, name)
	}
	return nil
}

// strayWorkerLocked records wk, whose stop is not proven, as a stray: it
// leaves rootfsWorkers, and a fresh worker of the same name takes its
// place there (proc unset, its pacing kept) on an entry still awake, so
// the supervisor restarts it once the stray is proven. p is the handle
// whose stop was not proven (nil: wk's own). The caller holds a.mu.
func (a *Service) strayWorkerLocked(e *actEntry, wk *rootfsWorker, now time.Time, p Proc) {
	wk.strayAt = now
	if p == nil {
		p = wk.proc
	}
	wk.unproven = p
	if !slices.Contains(e.strayRootfsWorkers, wk) {
		e.strayRootfsWorkers = append(e.strayRootfsWorkers, wk)
	}
	if e.rootfsWorkers[wk.name] != wk {
		return
	}
	delete(e.rootfsWorkers, wk.name)
	if e.state == actAwake {
		e.rootfsWorkers[wk.name] = &rootfsWorker{name: wk.name, gen: wk.gen, build: wk.build, registered: wk.registered,
			retryAt: now.Add(max(wk.backoff, sidecarRestartBase)), backoff: wk.backoff, restarts: wk.restarts,
			crashLoop: wk.crashLoop, lastExitEvent: wk.lastExitEvent, startFailed: true}
	}
}

// superviseRootfsLocked supervises an awake rootfs entry's workers on the
// resident tick (W1.22), under a.mu, with no I/O. Every worker start is
// begun here: a pending worker's first start on the first pass, with no
// backoff and no crash. A worker whose handle has
// ended, or that has none, is a crash whatever its exit status (Review
// Focus 3): the exit is noted once (the backoff, RFS-3-C09 or C10) and the
// restart runs once the backoff has passed, as a goroutine. A stray due
// for another try is re-proven, off a.mu. Nothing here stops web.
func (a *Service) superviseRootfsLocked(e *actEntry) {
	if len(e.rootfsWorkers) == 0 && len(e.strayRootfsWorkers) == 0 {
		return
	}
	now := a.now()
	a.reproveStraysLocked(e, now)
	for _, name := range sortedWorkerNames(e.rootfsWorkers) {
		wk := e.rootfsWorkers[name]
		if wk.starting || e.workerProofs[name] != nil {
			continue
		}
		if wk.gen != e.gen.N {
			// Retiring: a swap switched past its generation, and the
			// swap's handover stops and proves it. Its exit is not noted
			// and it is not restarted.
			continue
		}
		if wk.proc != nil && !wk.startFailed && !workerEnded(wk.proc) {
			continue // running
		}
		if wk.pending {
			// Its first start: no exit to note, no backoff (a refused
			// first start waits its retryAt).
			if wk.retryAt.IsZero() || !now.Before(wk.retryAt) {
				a.restartRootfsWorkerLocked(e, wk)
			}
			continue
		}
		if wk.retryAt.IsZero() {
			a.noteWorkerExitLocked(e, wk, now)
			continue
		}
		if now.Before(wk.retryAt) {
			continue
		}
		a.restartRootfsWorkerLocked(e, wk)
	}
}

// workerEnded reports whether a worker's handle has ended: a unit handle
// once its observer has finished (its exit record is kept by then), any
// other once Exited.
func workerEnded(p Proc) bool {
	if up, ok := p.(*unitProc); ok {
		select {
		case <-up.done:
			return true
		default:
			return false
		}
	}
	return p.Exited()
}

// workerReleased reports whether a worker's handle has let go of
// everything a later invocation of its name reuses [pf W1.17]: a unit
// handle once its observer has finished and its listeners are closed (the
// log listener unlinks its socket path as it closes, which would remove a
// successor's socket bound at the same path), any other once Exited. A
// unit whose stop timed out closes its listeners only after its observer
// returns, so a proven unit's handle may still hold them. Supervision
// reads workerEnded; every reuse of a name reads this.
func workerReleased(p Proc) bool {
	if r, ok := p.(workerReleaser); ok {
		return r.Released()
	}
	return workerEnded(p)
}

// workerReleaser is a worker handle that tells when it has let go of what
// a later invocation of its name reuses (unitProc.Released).
type workerReleaser interface {
	Released() bool
}

// noteWorkerExitLocked notes one exit of wk (or one failed start): the
// backoff (sidecarRestartBase doubling to sidecarRestartMax, reset by a
// run of sidecarHealthyRun), the restart count, and the member's event:
// RFS-3-C10 once on entering the crash loop, RFS-3-C09 with the delay
// otherwise (at most once a minute in the loop). An exit with no status to
// tell [pf W1.16] gives an operator line, and for a worker that ended
// RFS-3-C35 in C09's place, paced the same way (Task 11 end-to-end, #366);
// a failed start never ran, so it gets the operator line alone
// (platform-39). It asks for a report (OnWorkerChange, #1865) when what
// RootfsWorkers says moves: the worker enters or leaves its crash loop, or
// one that ran outside the loop exits. A failed start outside the loop
// read restarting and still does, and the exits of a worker that stays in
// its loop ask nothing, so a crash loop does not raise the report rate.
// The caller holds a.mu.
func (a *Service) noteWorkerExitLocked(e *actEntry, wk *rootfsWorker, now time.Time) {
	if a.OnWorkerChange != nil {
		wasLoop, ran := wk.crashLoop, !wk.startFailed
		defer func() {
			// Under a.mu, which the hook's contract allows: it never
			// blocks.
			if wk.crashLoop != wasLoop || (ran && !wasLoop) {
				a.OnWorkerChange(e.host)
			}
		}()
	}
	if !wk.started.IsZero() && now.Sub(wk.started) >= sidecarHealthyRun {
		wk.backoff, wk.crashLoop = 0, false
	}
	if wk.backoff == 0 {
		wk.backoff = sidecarRestartBase
	} else {
		wk.backoff = min(wk.backoff*2, sidecarRestartMax)
	}
	wk.restarts++
	wk.retryAt = now.Add(wk.backoff)
	entered := !wk.crashLoop && wk.backoff >= sidecarRestartMax
	if wk.backoff >= sidecarRestartMax {
		wk.crashLoop = true
	}
	status, ok := -1, false
	if !wk.startFailed {
		status, ok = workerExitStatus(wk.proc)
	}
	wait := time.Duration(retryAfterSeconds(wk.backoff)) * time.Second
	if !ok && !entered {
		log.Printf("activator: %s: worker %s ended with no exit status to tell (a failed start, no exit record, or an unknown signal); starting it again in %s", e.host, wk.name, wait)
	}
	switch {
	case entered:
		emitEvent(a.Logs, e.route, "error", fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, wk.name))
	case wk.startFailed:
		// A launch that never ran did not exit (platform-39): the
		// operator line alone, as before RFS-3-C35.
	case wk.crashLoop && !wk.lastExitEvent.IsZero() && now.Sub(wk.lastExitEvent) < time.Minute:
	case !ok:
		wk.lastExitEvent = now
		emitEvent(a.Logs, e.route, "warn", fmt.Sprintf(rolloutwords.EventWorkerExitedUnknown, wk.name, wait.String()))
	default:
		wk.lastExitEvent = now
		emitEvent(a.Logs, e.route, "warn", fmt.Sprintf(rolloutwords.EventWorkerExited, wk.name, status, wait.String()))
	}
}

// workerSignals numbers the signals a worker's exit record may name
// [pf W1.16]: a signal death's status is 128 plus its number.
var workerSignals = map[string]int{
	"HUP": 1, "INT": 2, "QUIT": 3, "ILL": 4, "ABRT": 6, "BUS": 7, "FPE": 8,
	"KILL": 9, "SEGV": 11, "PIPE": 13, "ALRM": 14, "TERM": 15,
}

// workerExitStatus is the status RFS-3-C09 names for p's end: the exit
// code of an "exited" record with a numeric status, 128 plus the number of
// a known signal for "killed" or "dumped"; ok is false for no record or an
// unknown signal.
func workerExitStatus(p Proc) (int, bool) {
	r, ok := p.(workerExitReader)
	if !ok {
		return 0, false
	}
	rec, ok := r.WorkerExit()
	if !ok {
		return 0, false
	}
	switch rec.Code {
	case "exited":
		n, err := strconv.Atoi(rec.Status)
		return n, err == nil && n >= 0
	case "killed", "dumped":
		n, known := workerSignals[strings.TrimPrefix(strings.ToUpper(rec.Status), "SIG")]
		return 128 + n, known
	}
	return 0, false
}

// restartRootfsWorkerLocked starts wk (its first start, or a restart) as a
// goroutine, in the sidecar
// restart's shape: (i) the old handle's Stop on a short context, only to
// close its listeners; (ii) RootfsWorkerGone, so the old invocation is
// proven gone before a new one starts [pf W1.17] (unproven, it becomes a
// stray and nothing starts beside it); (iii) to (v) runWorkerStart, on a
// context bounded by workerStartBound and the Service's lifetime, through
// workerGate, installing only on the same entry still awake. The caller
// holds a.mu.
func (a *Service) restartRootfsWorkerLocked(e *actEntry, wk *rootfsWorker) {
	wb, ok := a.backend.(RootfsWorkerBackend)
	if !ok {
		return
	}
	if e.gen.N != wk.gen {
		// The entry's generation moved on (a swap; its handover stops
		// this worker): not a crash, asked again after the backoff.
		wk.retryAt = a.now().Add(max(wk.backoff, sidecarRestartBase))
		return
	}
	wk.starting = true
	wk.startDone = make(chan struct{})
	// The route as this start reads it: the entry's, with the process
	// sizes the size pass last read (workerRouteLocked), so an awake copy
	// takes a changed size at this start. Nothing else of it differs.
	rt, g, web := a.workerRouteLocked(e), e.gen, e.proc
	handles := workerHandlesLocked(e, wk.name)
	needProof := len(handles) > 0 || slices.ContainsFunc(e.strayRootfsWorkers, func(s *rootfsWorker) bool { return s.name == wk.name })
	go func() {
		if needProof {
			if err := a.proveWorkerGone(wb, rt, wk.name, handles...); err != nil {
				// Not proven, and no restart beside it. A proof retry is
				// no crash. wk's own last handle, if it has one, is a
				// distinct launch that may run: it becomes a stray, once.
				// Otherwise wk is a stray's placeholder: the strays are
				// kept as they are (their next try paced from now) and wk
				// is asked again after its backoff, so failed proofs never
				// add strays.
				a.mu.Lock()
				now := a.now()
				if wk.proc != nil {
					a.strayWorkerLocked(e, wk, now, nil)
				} else {
					for _, s := range e.strayRootfsWorkers {
						if s.name == wk.name {
							s.strayAt = now
						}
					}
					wk.retryAt = now.Add(max(wk.backoff, sidecarRestartBase))
				}
				wk.starting = false
				close(wk.startDone)
				a.mu.Unlock()
				return
			}
			a.mu.Lock()
			a.dropProvenStraysLocked(e, wk.name)
			// [pf W1.17] The unit is proven gone; every earlier handle of
			// the name must also have ended (its observer returned, its
			// listeners closed) before prepare binds the log socket again.
			// One that has not is no crash: asked again after the base
			// backoff, its stray kept until then.
			if slices.ContainsFunc(handles, func(p Proc) bool { return !workerReleased(p) }) {
				wk.retryAt = a.now().Add(sidecarRestartBase)
				wk.starting = false
				close(wk.startDone)
				a.mu.Unlock()
				log.Printf("activator: %s: worker %s is proven stopped but its last handle has not ended; starting it again shortly", rt.Host, wk.name)
				return
			}
			a.mu.Unlock()
		}
		ctx, cancel := context.WithTimeout(a.life(), workerStartBound)
		defer cancel()
		a.runWorkerStart(ctx, wb, e, rt, wk, g, web, a.workerGate(e, wk))
	}()
}

// dropProvenStraysLocked forgets the strays named name once a proof by
// name has proven their unit gone (one unit per host and name proves them
// all). It is the one place a proven worker's handle is let go [pf
// W1.17]: a stray whose handle has not been released (workerReleased) is
// kept, due again at once, so no worker of its name is prepared beside
// its observer or its listener's close. That holds on every entry: on an
// awake one a restart or a handed-over set may follow; on a stopping one
// the kept stray holds the stop, and with it the lease, so a later wake's
// worker of the name cannot follow either. The caller holds a.mu.
func (a *Service) dropProvenStraysLocked(e *actEntry, name string) {
	e.strayRootfsWorkers = slices.DeleteFunc(e.strayRootfsWorkers, func(s *rootfsWorker) bool {
		if s.name != name {
			return false
		}
		if s.unproven != nil && !workerReleased(s.unproven) {
			s.strayAt = time.Time{}
			return false
		}
		return true
	})
}

// workerHandlesLocked is every handle of worker name the entry still
// holds: the live worker's, and each stray's unproven one. The caller
// holds a.mu.
func workerHandlesLocked(e *actEntry, name string) []Proc {
	var ps []Proc
	if wk := e.rootfsWorkers[name]; wk != nil && wk.proc != nil {
		ps = append(ps, wk.proc)
	}
	for _, s := range e.strayRootfsWorkers {
		if s.name == name && s.unproven != nil && !slices.Contains(ps, s.unproven) {
			ps = append(ps, s.unproven)
		}
	}
	return ps
}

// sortedWorkerNames is m's names in order.
func sortedWorkerNames(m map[string]*rootfsWorker) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// claimWorkerNamesLocked takes the proof claim of each of names not
// already claimed and returns those it took; busy are the claims of others
// in flight, to wait on. The caller holds a.mu.
func claimWorkerNamesLocked(e *actEntry, names []string) (mine []string, busy []chan struct{}) {
	for _, n := range names {
		if ch := e.workerProofs[n]; ch != nil {
			busy = append(busy, ch)
			continue
		}
		if e.workerProofs == nil {
			e.workerProofs = map[string]chan struct{}{}
		}
		e.workerProofs[n] = make(chan struct{})
		mine = append(mine, n)
	}
	return mine, busy
}

// proveWorkerNames proves each of names gone, in parallel, off a.mu, then
// records the answers and gives the claims back: a proven name's worker
// and strays are forgotten; an unproven one's worker becomes a stray, and
// its strays wait actStopTimeout before the next try. The caller holds
// each name's claim and not a.mu.
func (a *Service) proveWorkerNames(e *actEntry, names []string) {
	if len(names) == 0 {
		return
	}
	a.mu.Lock()
	rt := e.route
	procs := make([][]Proc, len(names))
	for i, n := range names {
		procs[i] = workerHandlesLocked(e, n)
	}
	a.mu.Unlock()
	errs := make([]error, len(names))
	wb, ok := a.backend.(RootfsWorkerBackend)
	var wg sync.WaitGroup
	for i, n := range names {
		if !ok {
			errs[i] = fmt.Errorf("%s: %w", rt.Host, errNoRootfsControl)
			continue
		}
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			errs[i] = a.proveWorkerGone(wb, rt, n, procs[i]...)
		}(i, n)
	}
	wg.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	for i, n := range names {
		if errs[i] == nil {
			// An awake entry's worker of its current generation is the
			// not-yet-restarted replacement of a stray (proc unset): the
			// supervisor starts it. A retiring one leaves; its handle, if
			// it has one, goes through dropProvenStraysLocked as a stray,
			// which lets it go only once it is released [pf W1.17].
			if wk := e.rootfsWorkers[n]; wk != nil && !wk.starting && workerRetiringLocked(e, wk) {
				delete(e.rootfsWorkers, n)
				if wk.proc != nil {
					wk.strayAt, wk.unproven = time.Time{}, wk.proc
					e.strayRootfsWorkers = append(e.strayRootfsWorkers, wk)
				}
			}
			a.dropProvenStraysLocked(e, n)
		} else {
			if wk := e.rootfsWorkers[n]; wk != nil && !wk.starting && workerRetiringLocked(e, wk) {
				delete(e.rootfsWorkers, n)
				// On an awake entry (a handover), a retiring worker with no
				// handle ran nothing of its own: the strays of its name
				// carry the proof, and no stray is added for it.
				if e.state != actAwake || wk.proc != nil {
					wk.strayAt, wk.unproven = now, wk.proc
					e.strayRootfsWorkers = append(e.strayRootfsWorkers, wk)
				}
			}
			for _, s := range e.strayRootfsWorkers {
				if s.name == n {
					s.strayAt = now
				}
			}
		}
		if ch := e.workerProofs[n]; ch != nil {
			delete(e.workerProofs, n)
			close(ch)
		}
	}
}

// workerNamesLocked is every name the entry knows, a worker's or a
// stray's, sorted. The caller holds a.mu.
func workerNamesLocked(e *actEntry) []string {
	names := sortedWorkerNames(e.rootfsWorkers)
	for _, s := range e.strayRootfsWorkers {
		if !slices.Contains(names, s.name) {
			names = append(names, s.name)
		}
	}
	slices.Sort(names)
	return names
}

// workerNamesWhereLocked is every name whose worker, or a stray of it,
// runs a generation pick chooses, sorted. The caller holds a.mu.
func workerNamesWhereLocked(e *actEntry, pick func(gen uint64) bool) []string {
	var names []string
	for _, n := range workerNamesLocked(e) {
		if wk := e.rootfsWorkers[n]; (wk != nil && pick(wk.gen)) ||
			slices.ContainsFunc(e.strayRootfsWorkers, func(s *rootfsWorker) bool { return s.name == n && pick(s.gen) }) {
			names = append(names, n)
		}
	}
	return names
}

// stopRootfsWorkers is a stop's first step [pf W1.8, W1.9]: every worker
// of the entry (and every stray) is stopped and proven gone, in parallel,
// a starting one once its start has ended; an unproven one is a
// stray, which keeps the lease (releasable). The state is stopping by now,
// so no new start passes its gate or installs. It reports whether none is
// left. Never call it with a.mu held.
func (a *Service) stopRootfsWorkers(e *actEntry) bool {
	return a.stopRootfsWorkersWhere(e, func(uint64) bool { return true })
}

// stopRootfsWorkersWhere is stopRootfsWorkers over the names whose worker,
// or a stray of it, runs a generation pick chooses: every name for a stop;
// every generation but the switched one for a swap's handover. It reports
// whether no worker or stray of a chosen generation is left. Never call it
// with a.mu held.
func (a *Service) stopRootfsWorkersWhere(e *actEntry, pick func(gen uint64) bool) bool {
	// Every worker not starting is stopped and proven at once, in
	// parallel; a worker whose start is in flight is proven once that
	// start has ended (by then what it started is installed, proven or a
	// stray), never holding the others behind it (C7). The gates admitted
	// each start with workerStartLead left on the lease, so the start ends
	// on its bound and its proof fits before the safety deadline. A
	// worker that cannot be running (a pending declaration never started,
	// or a start that ran nothing or was proven gone) is forgotten with no
	// request to root (dropUnlaunchedLocked).
	a.mu.Lock()
	a.dropUnlaunchedLocked(e)
	var waits []chan struct{}
	var starting, now []string
	for _, n := range workerNamesWhereLocked(e, pick) {
		if wk := e.rootfsWorkers[n]; wk != nil && wk.starting {
			waits = append(waits, wk.startDone)
			starting = append(starting, n)
			continue
		}
		now = append(now, n)
	}
	mine, busy := claimWorkerNamesLocked(e, now)
	a.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.proveWorkerNames(e, mine)
	}()
	for _, w := range waits {
		<-w
	}
	a.mu.Lock()
	// A start that ended having run nothing leaves nothing to prove.
	a.dropUnlaunchedLocked(e)
	known := workerNamesWhereLocked(e, pick)
	starting = slices.DeleteFunc(starting, func(n string) bool { return !slices.Contains(known, n) })
	later, busyLater := claimWorkerNamesLocked(e, starting)
	a.mu.Unlock()
	a.proveWorkerNames(e, later)
	wg.Wait()
	for _, ch := range append(busy, busyLater...) {
		<-ch
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(workerNamesWhereLocked(e, pick)) == 0
}

// dropUnlaunchedLocked forgets every retiring worker (workerRetiringLocked)
// that cannot be running: no start in flight, no handle and no stray of
// its name. That is a pending declaration never started (Astra W1 r3), a
// start refused before root or one that ran nothing, or a start already
// proven gone. Every launch that may have run is a handle or a stray, so
// it keeps its proof. It asks root nothing. The caller holds a.mu.
func (a *Service) dropUnlaunchedLocked(e *actEntry) {
	for n, wk := range e.rootfsWorkers {
		if !workerRetiringLocked(e, wk) || wk.starting || wk.proc != nil || slices.ContainsFunc(e.strayRootfsWorkers, func(s *rootfsWorker) bool { return s.name == n }) {
			continue
		}
		delete(e.rootfsWorkers, n)
	}
}

// workerRetiringLocked reports whether wk is on its way out: its entry is
// no longer awake (a stop), or it runs a generation other than the
// entry's current one (a swap switched past it, and the handover stops
// it). The caller holds a.mu.
func workerRetiringLocked(e *actEntry, wk *rootfsWorker) bool {
	return e.state != actAwake || wk.gen != e.gen.N
}

// stopRootfsWorkersAtLoss stops a resident's workers the moment its lease
// is lost [pf W1.10], beside the generation kills and without waiting for
// the entry's stop: each worker not mid-start is stopped and proven gone
// in parallel, off a.mu; an unproven one is a stray, and the stop path
// still proves it before the lease goes. A start in flight proves what it
// started itself (its install is refused): its gate admitted it with
// workerStartLead left, so it ends on workerStartBound and its proof fits
// before the safety deadline (C7). No kill: root refuses one for a worker.
func (a *Service) stopRootfsWorkersAtLoss(e *actEntry) {
	a.mu.Lock()
	a.dropUnlaunchedLocked(e)
	var names []string
	for _, n := range workerNamesLocked(e) {
		if wk := e.rootfsWorkers[n]; wk == nil || !wk.starting {
			names = append(names, n)
		}
	}
	mine, _ := claimWorkerNamesLocked(e, names)
	a.mu.Unlock()
	a.proveWorkerNames(e, mine)
}

// rootfsWorkersGone is releasable's worker half (W1.20): true only when no
// worker of the entry runs, is starting or is a stray. Off a.mu it re-stops
// and re-proves each stray due for another try (actStopTimeout after the
// last, or at once during Shutdown) and any worker left on a stopping
// entry. Never call it with a.mu held.
func (a *Service) rootfsWorkersGone(e *actEntry) bool {
	a.mu.Lock()
	a.dropUnlaunchedLocked(e)
	if len(e.rootfsWorkers) == 0 && len(e.strayRootfsWorkers) == 0 {
		a.mu.Unlock()
		return true
	}
	now := a.now()
	var due []string
	for _, n := range workerNamesLocked(e) {
		if wk := e.rootfsWorkers[n]; wk != nil {
			if wk.starting {
				continue
			}
			if e.state != actAwake {
				due = append(due, n)
				continue
			}
		}
		for _, s := range e.strayRootfsWorkers {
			if s.name == n && (a.shuttingDown || now.Sub(s.strayAt) >= actStopTimeout) {
				due = append(due, n)
				break
			}
		}
	}
	mine, _ := claimWorkerNamesLocked(e, due)
	a.mu.Unlock()
	a.proveWorkerNames(e, mine)
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(e.rootfsWorkers) == 0 && len(e.strayRootfsWorkers) == 0
}

// reproveStraysLocked re-proves, as a goroutine, the strays of an awake
// entry due for another try (actStopTimeout after the last) whose name is
// not starting or claimed, so a worker's restart waits only as long as
// its own stray does. The caller holds a.mu.
func (a *Service) reproveStraysLocked(e *actEntry, now time.Time) {
	var due []string
	for _, s := range e.strayRootfsWorkers {
		if wk := e.rootfsWorkers[s.name]; wk != nil && wk.starting {
			continue
		}
		if now.Sub(s.strayAt) >= actStopTimeout && !slices.Contains(due, s.name) {
			due = append(due, s.name)
		}
	}
	mine, _ := claimWorkerNamesLocked(e, due)
	if len(mine) > 0 {
		go a.proveWorkerNames(e, mine)
	}
}

// rootfsWorkersLiveLocked reports whether a worker of the entry may still
// run: one installed or starting, or a stray. finishStop's own check, so
// no stop path releases the lease beside one. The caller holds a.mu.
func rootfsWorkersLiveLocked(e *actEntry) bool {
	if len(e.strayRootfsWorkers) > 0 {
		return true
	}
	for _, wk := range e.rootfsWorkers {
		if wk.starting || (wk.proc != nil && !wk.startFailed) {
			return true
		}
	}
	return false
}

// RootfsWorkers reports host's workers [pf W1.25], sorted by name: nil for
// no entry or a binary host; every known name stopped while the entry is
// waking or stopping; awake, running while its handle is alive, crash-loop
// in the loop, restarting otherwise (a pending worker not yet started by
// the tick reads restarting: it is about to start).
func (a *Service) RootfsWorkers(host string) []WorkerReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if e == nil || !e.route.Rootfs() {
		return nil
	}
	var out []WorkerReport
	for _, n := range workerNamesLocked(e) {
		r := WorkerReport{Name: n, State: WorkerStopped}
		wk := e.rootfsWorkers[n]
		if wk != nil {
			r.Restarts = wk.restarts
		}
		if e.state == actAwake && wk != nil {
			switch {
			case !wk.starting && wk.proc != nil && !wk.startFailed && !workerEnded(wk.proc):
				r.State = WorkerRunning
			case wk.crashLoop:
				r.State = WorkerCrashLoop
			default:
				r.State = WorkerRestarting
			}
		}
		out = append(out, r)
	}
	return out
}

// workerStraysAtExitLocked names, for logUnresolvedAtExit, every worker
// whose stop is not proven, as "host (worker name)". The caller holds a.mu.
func (a *Service) workerStraysAtExitLocked() []string {
	var out []string
	for host, e := range a.entries {
		for _, s := range e.strayRootfsWorkers {
			out = append(out, fmt.Sprintf("%s (worker %s)", host, s.name))
		}
		for _, wk := range e.rootfsWorkers {
			if wk.starting || (wk.proc != nil && !wk.startFailed) {
				out = append(out, fmt.Sprintf("%s (worker %s)", host, wk.name))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
