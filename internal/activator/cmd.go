package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
)

// Why an instance stop interrupted a run (run spec §5.3). The text is what
// the member reads after "the run was interrupted:" (RUN-C1 to RUN-C8);
// beginStopLocked records one on every stop.
const (
	StopIdle      = "the instance hibernated"
	StopRestart   = "the instance was restarted"
	StopRelease   = "the instance moved to a new release"
	StopExited    = "the instance's process exited"
	StopLeaseLost = "the instance lost its database lease"
	StopFenced    = "the instance was stopped for a move or a layout change"
	StopRetired   = "the instance was taken off this box"
	StopShutdown  = "the box's agent stopped"
)

// ErrCmdClaim: claim control is armed on this box. Runs need the isolated
// root protocol's reservations (#250), so they are refused (run spec §3.1).
var ErrCmdClaim = errors.New("activator: claim control is armed; runs wait for the reservation protocol (#250)")

// ErrCmdBusy: a run is already attached to the instance, or an earlier
// run's unit was never proven settled.
var ErrCmdBusy = errors.New("activator: a run is already attached to this instance")

// ErrTTYBusy: a session is already attached to the instance, or an
// earlier session's unit was never proven settled, or a lease stop of the
// tty unit has not returned (rootfs apps Plan 6 Task 9). A run beside it
// is never a reason: the session has its own unit.
var ErrTTYBusy = errors.New("activator: a session is already attached to this instance")

// ErrCmdIncarnation: a session's authorization names another lifetime of
// the instance than the awake entry's row (CmdSpec.Incarnation). Nothing
// starts.
var ErrCmdIncarnation = errors.New("activator: the session was authorized for another lifetime of the instance")

// sessionIncarnationLocked reports whether spec, a session, is refused
// against e for its lifetime: one that differs from the entry's row's. 0
// is a value, not "unknown": a record and a row with no lifetime fields
// (RouteFor keeps (0, 0)) match, and 0 against 1 does not (Task 12 fix
// round 2 ruling). A run is never refused here. The caller holds a.mu.
func sessionIncarnationLocked(e *actEntry, spec CmdSpec) bool {
	return spec.TTY != nil && e.route.Incarnation != spec.Incarnation
}

// ErrCmdNotInstance: runs are for instances; the route is a worker or
// another kind.
var ErrCmdNotInstance = errors.New("activator: runs are only for instances, and this route is not one")

// CmdWakeError: the wake failed or did not finish within cmdWakeBound.
// Reason is member-safe (memberSafeWakeReason).
type CmdWakeError struct {
	Reason string
	Err    error
}

func (e *CmdWakeError) Error() string { return e.Reason }
func (e *CmdWakeError) Unwrap() error { return e.Err }

// CmdStoppedError: the instance began stopping before the unit started. The
// run is interrupted with Reason, never queued for later (run spec §5.3).
type CmdStoppedError struct{ Reason string }

func (e *CmdStoppedError) Error() string {
	return "activator: the instance stopped before the run started: " + e.Reason
}

// cmdWakeBound is how long RunCmd waits for a wake (run spec §5.3).
var cmdWakeBound = 60 * time.Second

// cmdStopBound bounds finishStop's wait for a run: the start in flight
// (cmdStartBound), the stop (DeadlineControl), the cgroup (actStopTimeout)
// and both streams (cmdAcceptGrace + cmdDrainBound each), with room.
// Shutdown runs inside the agent unit's 120 s TimeoutStopSec. A settle
// (about 62 s) fits, but other shutdown phases share that budget. An agent
// killed mid-stop can leave the lease without a release marker.
const cmdStopBound = 2 * time.Minute

// cmdStartBound bounds RunCmd's StartCmd, well below cmdStopBound, so a
// stop waiting on the start still has the settle's budget after it.
const cmdStartBound = 45 * time.Second

// CmdHandle is a started run, as the box's run pass sees it, or a started
// session (CmdSpec.TTY), as the box's session pass sees it.
type CmdHandle interface {
	Invocation() string
	Poll(ctx context.Context) (instancectl.CmdStatus, error)
	// Interrupted is the instance stop's reason when one stopped the unit,
	// "" otherwise, and when that stop was asked for: a command whose done
	// status the caller had before then finished on its own.
	Interrupted() (reason string, at time.Time)
	// Stop stops the unit and waits for it to settle and its streams to
	// end, leaving the instance running: a cancel, a timeout, or the end
	// of a command that exited. Safe to call more than once.
	Stop(ctx context.Context) error
	// Release clears the run from the entry once its result is written.
	Release()
	// Terminal is the started unit's terminal (CmdUnit.Terminal): a
	// session's pty master, nil for a run.
	Terminal() Terminal
}

// cmdHold is one command of the entry: a run (the entry's cmd field), a
// session (its tty field), or a release command (releaseOp.hold).
type cmdHold struct {
	runID string
	// role is the unit the hold's command runs in: instancectl.RoleCmd for
	// a run or a release command, instancectl.RoleTTY for a session (rootfs
	// apps Plan 6 Task 9). It picks the entry's slot, the busy check that
	// counts the hold, and the unit a lease kill names. Set at construction
	// and never written again.
	role instancectl.Role
	// starting is set under a.mu by RunCmd's last awake check: from then
	// on a stop waits for the start. Before it, a stop does not wait: the
	// check will see the entry stopping and abandon the run.
	starting bool
	// cancelPrepare cancels spec.Prepare's context; beginStopLocked calls
	// it, under a.mu, so a stop interrupts a download.
	cancelPrepare context.CancelFunc
	started       chan struct{} // closed once StartCmd returned, either way
	// settles is its Service's background count (Service.background): each
	// settle attempt counts until its proof's callbacks have run.
	settles *atomic.Int64
	unit    CmdUnit // written before started is closed; nil when no unit can be running
	now     func() time.Time
	mu      sync.Mutex
	asked   bool // a stop has been asked for; under mu
	reason  string
	askedAt time.Time // when the first stop was asked for; under mu
	// settling is the settle attempt in flight, nil when none is. A stop
	// joins it rather than starting a second one. Under mu.
	settling *cmdSettle
	// proven: a settle attempt succeeded, so nothing of the unit runs. It
	// is never unset. A failed attempt leaves it false, and the next stop
	// tries again (merge ruling M1): a failed settle is never cached as
	// the run's last word while the instance's ownership is given up.
	// Under mu.
	proven bool
	// lastTry is when the last settle attempt ended, by h.now; the sweep's
	// retry keeps actStopTimeout after it (retrySettle). Under mu.
	lastTry time.Time
	// gen is the generation the run was admitted against (merge ruling
	// M2): its number and its exe pin. RunCmd sets it under a.mu with
	// starting, and it is never written again. The command execs gen's
	// build and keeps it when an overlap swap or a scheduled restart
	// retires gen (#2090; supersedeCmdsLocked), and the generations file
	// names gen's build until the run is proven settled
	// (entryGenerationsLocked).
	gen Gen
	// onSuperseded is the run's CmdSpec.OnSuperseded, called at most once
	// (supersededOnce) when gen retires while the hold may be running. Set
	// before the hold is attached and never written again.
	onSuperseded   func(kept, live string)
	supersededOnce sync.Once
	// keptTier is the retiring generation's tier, written under a.mu at
	// the switch that leaves this command on gen's build (#2090): the
	// parent is not restored below it while the hold may run
	// (restoreTierLocked). Zero until then.
	keptTier cgroup.Limit
	// onProven, when set, runs once a settle has proven the unit gone,
	// with no lock held: RunCmd's republication of the generations file,
	// whose pin for gen may have been this run's alone. Set before the
	// unit starts and never written again.
	onProven func()
	// afterSettled is the run's CmdSpec.AfterSettled, called once
	// (settledOnce), off a.mu, when no unit of the run can be running: by
	// RunCmd on a path that starts none, else by the settle that first
	// proves the unit gone (after onProven). Set before the hold is
	// attached and never written again.
	afterSettled func()
	settledOnce  sync.Once
}

// settled calls afterSettled, at most once whoever calls it. Never call
// it with a.mu held, nor while a unit of the run may still be running.
func (h *cmdHold) settled() {
	if h.afterSettled != nil {
		h.settledOnce.Do(h.afterSettled)
	}
}

// settleStarted counts a settle attempt about to start (see settles).
func (h *cmdHold) settleStarted() {
	if h.settles != nil {
		h.settles.Add(1)
	}
}

// cmdSettle is one settle attempt: done closes when it has ended, and err
// is its result, written before done closes.
type cmdSettle struct {
	done chan struct{}
	err  error
}

func newCmdHold(runID string, role instancectl.Role, cancelPrepare context.CancelFunc, now func() time.Time) *cmdHold {
	return &cmdHold{runID: runID, role: role, cancelPrepare: cancelPrepare, now: now, started: make(chan struct{})}
}

// holdSlot is e's attached hold of role: its tty field for a session, its
// cmd field otherwise. The caller holds a.mu.
func holdSlot(e *actEntry, role instancectl.Role) **cmdHold {
	if role == instancectl.RoleTTY {
		return &e.tty
	}
	return &e.cmd
}

// holdsAttachedLocked reports whether a run or a session is attached to e:
// while one is, the idle sweep, the plans ceiling and the plans turned-off
// stop leave e alone (PF-18). The caller holds a.mu.
func holdsAttachedLocked(e *actEntry) bool { return e.cmd != nil || e.tty != nil }

// stop waits for the start to return, records reason and the time if it is
// the first stop asked for (the run's own Stop passes "", so an instance
// stop after it is not what ended the run), and stops and settles the unit.
// A unit already proven settled returns nil at once. Otherwise stop joins
// the attempt in flight, or starts one, and returns that attempt's result:
// an attempt that failed is tried again by the next stop.
func (h *cmdHold) stop(ctx context.Context, reason string) error {
	select {
	case <-h.started:
	case <-ctx.Done():
		return ctx.Err()
	}
	h.mu.Lock()
	if !h.asked {
		h.asked = true
		h.reason, h.askedAt = reason, h.now()
	}
	if h.unit == nil || h.proven {
		h.mu.Unlock()
		return nil
	}
	at := h.settling
	if at == nil {
		at = &cmdSettle{done: make(chan struct{})}
		h.settling = at
		h.settleStarted()
		go h.settle(at)
	}
	h.mu.Unlock()
	select {
	case <-at.done:
		return at.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// settle is one attempt: the unit's StopAndSettle, unbounded by any
// caller's context (StopAndSettle bounds itself), so a caller that gives
// up waiting never cuts a settle short. The attempt ends (at.done) once
// the proof is in; onProven and AfterSettled run after that, in this
// goroutine, and no stop waits for them (fix round 2: proof and the
// callback's completion are different states, CmdSpec.AfterSettled).
func (h *cmdHold) settle(at *cmdSettle) {
	if h.settles != nil {
		defer h.settles.Add(-1)
	}
	err := h.unit.StopAndSettle(context.Background())
	h.mu.Lock()
	at.err = err
	if err == nil {
		h.proven = true
	}
	h.settling, h.lastTry = nil, h.now()
	h.mu.Unlock()
	close(at.done)
	if err == nil {
		if h.onProven != nil {
			h.onProven()
		}
		h.settled()
	}
}

// retrySettle starts one settle attempt in the background, for the sweep
// (re-review 6), when the unit has started and is not proven settled, no
// attempt is in flight, and the last one ended at least every ago. A hold
// still attached to its run is retried only once a stop has been asked
// for it (an interruption, or the run's own Stop that failed): a running
// command nobody asked to stop is left alone. A released hold is retried
// whatever: its run is over, and only its proof is missing. The reason a
// stop recorded is kept. It never blocks.
func (h *cmdHold) retrySettle(released bool, every time.Duration) {
	select {
	case <-h.started:
	default:
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unit == nil || h.proven || h.settling != nil || (!released && !h.asked) || h.now().Sub(h.lastTry) < every {
		return
	}
	if !h.asked {
		h.asked, h.askedAt = true, h.now()
	}
	at := &cmdSettle{done: make(chan struct{})}
	h.settling = at
	h.settleStarted()
	go h.settle(at)
}

// provenSettled reports whether the hold leaves nothing running: the start
// returned no unit, or a settle of the unit succeeded. A failed start that
// reached the control service returns a unit, since the unit may be
// running.
func (h *cmdHold) provenSettled() bool {
	select {
	case <-h.started:
	default:
		return false
	}
	if h.unit == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.proven
}

type cmdRun struct {
	a    *Service
	e    *actEntry
	h    *cmdHold
	once sync.Once
}

func (r *cmdRun) Invocation() string { return r.h.unit.Invocation() }
func (r *cmdRun) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	return r.h.unit.Poll(ctx)
}
func (r *cmdRun) Interrupted() (string, time.Time) {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	return r.h.reason, r.h.askedAt
}
func (r *cmdRun) Stop(ctx context.Context) error { return r.h.stop(ctx, "") }
func (r *cmdRun) Terminal() Terminal {
	if r.h.unit == nil {
		return nil
	}
	return r.h.unit.Terminal()
}

// Release clears the hold from its own slot (a run's or a session's) and
// stamps activity, so the instance idles a full window after a run rather
// than hibernating at the next sweep. A unit not proven settled (its Stop
// failed or never came) stays the instance's: the next stop settles it
// before replication closes, and keeps replication and the lease until it
// has (run spec §5.3, codex 1; merge ruling M1). The other slot's hold is
// never touched.
func (r *cmdRun) Release() {
	r.once.Do(func() {
		r.a.mu.Lock()
		if slot := holdSlot(r.e, r.h.role); *slot == r.h {
			*slot = nil
			r.e.lastActive = r.a.now()
			if !r.h.provenSettled() {
				r.e.cmdLeft = append(r.e.cmdLeft, r.h)
			}
		}
		r.a.mu.Unlock()
	})
}

// holdBusyLocked reports whether e's role unit cannot take a new command:
// for instancectl.RoleCmd a run (or, for Group R, a release command), for
// instancectl.RoleTTY a session. It is busy when that role's hold is
// attached, an earlier hold of that role was never proven settled, or a
// lease stop of that role's unit captured for e has not returned. Only
// role's holds and stops count: a session never makes the cmd unit busy,
// nor a run the tty unit (rootfs apps Plan 6 Task 9, PF-17). It drops the
// released holds, of either role, that have since settled. The caller
// holds a.mu.
func holdBusyLocked(e *actEntry, role instancectl.Role) bool {
	left := e.cmdLeft[:0]
	busy := false
	for _, h := range e.cmdLeft {
		if !h.provenSettled() {
			left = append(left, h)
			busy = busy || h.role == role
		}
	}
	clear(e.cmdLeft[len(left):])
	e.cmdLeft = left
	// A lease stop captured for e that has not returned may still kill
	// role's unit by its name: nothing new uses that unit until it has
	// (Plan 6 Task 7a fix round 1).
	return *holdSlot(e, role) != nil || busy || e.leaseStops[role] > 0
}

// addLeaseStop counts d more lease stops of role's unit on e
// (stopOneShotsAtLeaseLocked). The caller holds a.mu.
func (e *actEntry) addLeaseStop(role instancectl.Role, d int) {
	if e.leaseStops == nil {
		e.leaseStops = map[instancectl.Role]int{}
	}
	e.leaseStops[role] += d
}

// pendingLeaseStopsLocked is every lease stop of e, of either role, that
// has not returned: finishStop keeps e's stop pending while there is one.
// The caller holds a.mu.
func pendingLeaseStopsLocked(e *actEntry) int {
	n := 0
	for _, c := range e.leaseStops {
		n += c
	}
	return n
}

// holdsLocked is every run and session of e whose unit may still be
// running: the released ones not proven settled, of either role, and the
// attached run and session once each is starting. An attached hold not
// yet starting is not one: RunCmd's last awake check sees a stop and
// abandons it before any unit starts. The caller holds a.mu.
func holdsLocked(e *actEntry) []*cmdHold {
	var holds []*cmdHold
	for _, h := range e.cmdLeft {
		if !h.provenSettled() {
			holds = append(holds, h)
		}
	}
	for _, h := range []*cmdHold{e.cmd, e.tty} {
		if h != nil && h.starting && !h.provenSettled() {
			holds = append(holds, h)
		}
	}
	return holds
}

// cmdStartInFlightLocked reports whether e's run or session has passed
// RunCmd's last check and its StartCmd has not returned: a unit may be
// starting against e's current generation right now. An overlap swap is
// not admitted, and does not switch, while one is (merge ruling M2); a
// session execs its generation's build as a run does. The caller holds
// a.mu.
func cmdStartInFlightLocked(e *actEntry) bool {
	return holdStartInFlightLocked(e, instancectl.RoleCmd) || holdStartInFlightLocked(e, instancectl.RoleTTY)
}

// holdStartInFlightLocked is cmdStartInFlightLocked for role's slot
// alone. The caller holds a.mu.
func holdStartInFlightLocked(e *actEntry, role instancectl.Role) bool {
	h := *holdSlot(e, role)
	if h == nil || !h.starting {
		return false
	}
	select {
	case <-h.started:
		return false
	default:
		return true
	}
}

// switchPendingLocked is a live overlap successor of e: a member spawning
// or health-checking whose owner has not given up on it (an unproven
// member's attempt is over). While there is one, e's current generation
// may retire at any moment, so RunCmd starts no unit against it, and waits
// for the switch or the successor's end (merge ruling M2). nil when there
// is none. The caller holds a.mu.
func switchPendingLocked(e *actEntry) *genMember {
	for _, m := range e.ops.members {
		if (m.role == roleSpawning || m.role == roleSuccessor) && !m.unproven {
			return m
		}
	}
	return nil
}

// cmdOwnershipLocked is why e must not start a run now, or "": the entry
// is the host's and awake with its lease (ownedLocked), and its current
// generation's process is running. Each refusal is the stop reason it
// will become (re-review 5). The caller holds a.mu.
func cmdOwnershipLocked(a *Service, e *actEntry) string {
	switch err := a.ownedLocked(e, false); {
	case errors.Is(err, errSwapLeaseLost):
		return StopLeaseLost
	case errors.Is(err, errSwapFenced):
		return StopFenced
	case errors.Is(err, errSwapShutdown):
		return StopShutdown
	case err != nil:
		return StopIdle
	}
	if e.proc == nil || e.proc.Exited() {
		return StopExited
	}
	return ""
}

// cmdSwitchPoll is how often RunCmd re-checks a pending switch it waits on,
// besides the successor's own done.
var cmdSwitchPoll = 100 * time.Millisecond

// supersedeCmdsLocked is a switch from generation retiring to live
// reaching the runs and sessions of e admitted against retiring (#2090).
// None is stopped: a command keeps the build it started on until it ends
// on its own, at its own limits, or at a stop of the instance itself, as
// a one-off process survives a release. The generations file keeps naming
// retiring's build until each is proven settled (entryGenerationsLocked),
// so the bytes it runs stay on disk. Each hold whose command has not been
// asked to stop is told once, through its OnSuperseded, on its own
// goroutine. kept and live are the same build after a restart or a config
// change, which swaps processes without a new build. Until #2090 this
// stopped them (merge ruling M2's "a command never outlives the build it
// was started from"). The caller holds a.mu.
func (a *Service) supersedeCmdsLocked(e *actEntry, retiring, live Gen) {
	for _, h := range holdsLocked(e) {
		if h.gen.N != retiring.N {
			continue
		}
		h.keptTier = cgroup.MaxLimit(h.keptTier, retiring.Tier)
		if h.onSuperseded == nil {
			continue
		}
		h.mu.Lock()
		asked := h.asked
		h.mu.Unlock()
		// A command already asked to stop is ending; and with no build
		// name on either side there is nothing true to tell.
		if asked || retiring.Build == "" || live.Build == "" {
			continue
		}
		// Counted like a settle's callbacks (Service.background): a test
		// waits for it before its files go.
		a.background.Add(1)
		go func() {
			defer a.background.Add(-1)
			h.supersededOnce.Do(func() { h.onSuperseded(retiring.Build, live.Build) })
		}()
	}
}

// oneShotHoldsLocked reports whether a one-shot unit of e may be running:
// a run's or a session's (holdsLocked). The caller holds a.mu.
func oneShotHoldsLocked(e *actEntry) bool {
	return len(holdsLocked(e)) > 0
}

// stopOneShotsAtLeaseLocked is a rootfs instance's lease reaching its
// one-shot units (rootfs apps Plan 6 Task 7a, Call A1; C7): one func per
// hold of e that may be running, of either role (a run's cmd unit, a
// session's tty unit: Task 9, PF-3), each naming its own hold's role and
// no other, for the caller to run off a.mu. With kill
// false (residentLeaseShort, while a drain still fits) each stops its run
// (StopLeaseLost), bounded by cmdStopBound. With kill true (the loss
// itself: residentLeaseLostLocked, and the tick's fallback) root kills the
// role's unit at once (KillOneShot), again once a start that was in flight
// returns a unit, and then the run's stop settles its streams and records
// the reason. A kill or settle that fails is logged: the entry's stop path
// still keeps the lease until the hold is proven (settleCmds). Nothing for
// a binary row, which holds no resident lease.
//
// Each func is counted on e, under its hold's role (e.leaseStops), from
// the moment it is captured until it returns, so its kill, which names the
// unit by host and role only, can never reach another command (fix round
// 1): while it is outstanding e is not released (finishStop keeps the stop
// pending, the lease held) and takes no new command of that role: no run
// or release command for the cmd unit, no session for the tty unit
// (holdBusyLocked).
// finishStop is the only release of an entry that held a run, so no other
// entry, and no other command of the unit, can exist on this box until the
// kill has returned.
//
// How long the count can stay up is the backend's to bound: a func returns
// once its KillOneShot calls have returned (at most two) and its waits on
// the start and the hold's stop, which end on cmdStopBound. KillOneShot is
// called synchronously, and ExecBackend.KillOneShot bounds itself whatever
// its caller's context says: oneShotKillControlBound (DeadlineControl,
// 30 s) for root's kill, then roleEmptyBound (20 s) for the cgroup proof
// (fix round 2). A backend that never returned would keep e pending; the
// count is never dropped on a timer, which would let a late kill reach the
// next command. The caller holds a.mu.
func (a *Service) stopOneShotsAtLeaseLocked(e *actEntry, rt registry.Route, kill bool) []func() {
	if !rt.Rootfs() {
		return nil
	}
	var out []func()
	for _, h := range holdsLocked(e) {
		e.addLeaseStop(h.role, 1)
		out = append(out, func() {
			defer func() {
				a.mu.Lock()
				e.addLeaseStop(h.role, -1)
				a.mu.Unlock()
			}()
			a.stopOneShotAtLease(rt, h, h.role, kill)
		})
	}
	return out
}

// stopOneShotAtLease is one of stopOneShotsAtLeaseLocked's funcs. Never
// call it with a.mu held.
func (a *Service) stopOneShotAtLease(rt registry.Route, h *cmdHold, role instancectl.Role, kill bool) {
	ctx, cancel := context.WithTimeout(context.Background(), cmdStopBound)
	defer cancel()
	if kill {
		inFlight := true
		select {
		case <-h.started:
			inFlight = false
		default:
		}
		a.killOneShot(ctx, rt, role, h.runID)
		if inFlight {
			// The start may reach systemd after the kill: once it returns a
			// unit, that unit is killed too.
			select {
			case <-h.started:
				if h.unit != nil {
					a.killOneShot(ctx, rt, role, h.runID)
				}
			case <-ctx.Done():
				log.Printf("activator: %s: run %s's start did not return within %s of its lease's loss; the stop keeps the lease until it is proven", rt.Host, h.runID, cmdStopBound)
				return
			}
		}
	}
	if err := h.stop(ctx, StopLeaseLost); err != nil {
		log.Printf("activator: %s: run %s is not proven stopped after its lease ran short or was lost: %v; the stop keeps the lease until it is", rt.Host, h.runID, err)
	}
}

// killOneShot is the backend's KillOneShot of rt's role unit, for run id,
// logged either way. Never call it with a.mu held.
func (a *Service) killOneShot(ctx context.Context, rt registry.Route, role instancectl.Role, id string) {
	k, ok := a.backend.(oneShotKiller)
	if !ok {
		log.Printf("activator: %s: this backend has no one-shot kill; run %s's stop decides", rt.Host, id)
		return
	}
	kctx, cancel := context.WithTimeout(ctx, instancectl.DeadlineControl+roleEmptyBound)
	defer cancel()
	if err := k.KillOneShot(kctx, rt, role); err != nil {
		log.Printf("activator: %s: kill run %s's %s unit after its lease was lost: %v; its stop keeps the lease until it is proven", rt.Host, id, role, err)
		return
	}
	log.Printf("activator: %s: run %s's %s unit killed and proven gone after its lease was lost", rt.Host, id, role)
}

// oneShotStartLead is the safe time a rootfs one-shot start needs left on
// the lease when RunCmd asks (C7, the worker rule, workerStartLead): its
// start on DeadlineControl, then its kill and proof inside the lease's
// safety deadline.
func oneShotStartLead() time.Duration { return instancectl.DeadlineControl + workerProofBound }

// errOneShotNoHeadroom refuses a rootfs one-shot start that could not be
// started, killed and proven before the lease's safety deadline.
var errOneShotNoHeadroom = errors.New("activator: the instance's lease is too close to its safety deadline to start a command")

// oneShotHeadroom is workerHeadroom with oneShotStartLead: nil when rep's
// safety deadline is more than oneShotStartLead away, or when rep has no
// lease signal (the tick's rep.Err check is then its line). Never call it
// with a.mu held.
func (a *Service) oneShotHeadroom(rep Rep) error {
	held := watchOf(rep)
	if held == nil {
		return nil
	}
	until, err := held.SafeUntil()
	now := time.Now
	if a.leaseNow != nil {
		now = a.leaseNow
	}
	if err != nil || until.Sub(now()) <= oneShotStartLead() {
		return fmt.Errorf("%w: %w", errSwapLeaseLost, errOneShotNoHeadroom)
	}
	return nil
}

// retryCmdSettlesLocked is the sweep's retry of every run and session of
// e whose stop was asked for and is not proven (re-review 6): one
// interrupted by a stop of the instance, one whose own Stop
// failed, and a released one left unsettled. It runs whatever state e is
// in, pending stop or awake, so an instance that stays awake still gets
// its commands proven, their pins dropped and later ones admitted. Each
// attempt runs off a.mu, one at a time per hold, actStopTimeout apart. The
// caller holds a.mu.
func (a *Service) retryCmdSettlesLocked(e *actEntry) {
	for _, h := range e.cmdLeft {
		h.retrySettle(true, actStopTimeout)
	}
	for _, h := range []*cmdHold{e.cmd, e.tty} {
		if h != nil && h.starting {
			h.retrySettle(false, actStopTimeout)
		}
	}
}

// settleCmds is a run's and a session's part of an instance's termination
// proof (run spec §5.3; merge ruling M1): every run and session of e whose
// unit may still be running is
// stopped and settled, bounded by cmdStopBound, and it reports whether none
// may be running now. Proven means the unit stopped and its cgroup is empty
// (cmdUnit.StopAndSettle). A settle that fails is not given up on: the stop
// stays pending with replication and the lease held, and the sweep's next
// pass calls this again (finishPendingStops). Never call it with a.mu held.
func (a *Service) settleCmds(e *actEntry) bool {
	a.mu.Lock()
	holds, why := holdsLocked(e), e.stopWhy
	a.mu.Unlock()
	if len(holds) == 0 {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdStopBound)
	defer cancel()
	proven := true
	for _, h := range holds {
		if err := h.stop(ctx, why); err != nil {
			log.Printf("activator: %s: run %s is not proven stopped: %v", e.host, h.runID, err)
			proven = false
		}
	}
	return proven
}

// RunCmd runs one command against rt's instance (run spec §5.2 and §5.3),
// or opens one session (spec.TTY set, rootfs apps Plan 6 Task 9):
// refused with claim control armed, for anything but an instance, or on a
// layout other than nested; the instance woken through the ordinary wake
// path, waiting up to 60 s; the run attached to the awake entry;
// spec.Prepare run under the hold, its context cancelled by a stop; and
// the unit started only while the entry is still awake. A stop that begins
// before the last awake check does not wait for the run, which then ends
// here (CmdStoppedError, no unit). One that begins after it waits in
// finishStop for the start to return and then stops the unit before
// replication closes.
//
// A run takes the entry's cmd slot and a session its tty slot: each is
// refused only for its own slot (ErrCmdBusy, ErrTTYBusy; holdBusyLocked),
// so a run and a session of one instance coexist. A release command holds
// the cmd unit, so it refuses a run and never a session (PF-17).
//
// ctx is the run's own: its deadline and cancellation span the whole
// admission, the wake, Prepare, any wait for a swap's switch and the last
// checks (re-review 5). A run whose ctx ends before the start returns
// ctx's error and starts nothing.
func (a *Service) RunCmd(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdHandle, error) {
	// refuse ends a run that never had a hold: nothing of it started, so
	// its files are the caller's again (AfterSettled) before it returns.
	refuse := func(err error) (CmdHandle, error) {
		if spec.AfterSettled != nil {
			spec.AfterSettled()
		}
		return nil, err
	}
	if err := a.tenantStartRefusal(rt); err != nil {
		return refuse(err)
	}
	if a.cfg.HostWrites.Enabled {
		return refuse(ErrCmdClaim)
	}
	if rt.Kind != "instance" {
		return refuse(ErrCmdNotInstance)
	}
	cb, ok := a.backend.(CmdBackend)
	if !ok {
		return refuse(ErrCmdNotNested)
	}
	if c, ok := a.backend.(Classifier); !ok {
		return refuse(ErrCmdNotNested)
	} else if l, _ := c.Layout(rt); l != LayoutNested {
		return refuse(ErrCmdNotNested)
	}
	wctx, cancel := context.WithTimeout(ctx, cmdWakeBound)
	defer cancel()
	var release func()
	for {
		a.mu.Lock()
		e := a.entries[rt.Host]
		wrongLifetime := e != nil && sessionIncarnationLocked(e, spec)
		a.mu.Unlock()
		if wrongLifetime {
			return refuse(ErrCmdIncarnation)
		}
		r, err := a.begin(wctx, rt, true, nil)
		if err == nil {
			release = r
			break
		}
		if errors.Is(err, errWakeTimeout) && wctx.Err() == nil {
			continue // begin's own bound is 30 s; a run waits 60
		}
		if wctx.Err() != nil && ctx.Err() == nil {
			err = errWakeTimeout
		}
		return refuse(&CmdWakeError{Reason: memberSafeWakeReason(err), Err: err})
	}
	role, busyErr := instancectl.RoleCmd, ErrCmdBusy
	if spec.TTY != nil {
		role, busyErr = instancectl.RoleTTY, ErrTTYBusy
	}
	pctx, pcancel := context.WithCancel(ctx)
	defer pcancel()
	h := newCmdHold(spec.RunID, role, pcancel, a.now)
	h.settles = &a.background
	h.afterSettled = spec.AfterSettled
	h.onSuperseded = spec.OnSuperseded
	a.mu.Lock()
	e := a.entries[rt.Host]
	switch {
	case e == nil || e.state != actAwake:
		why := StopIdle
		if e != nil && e.stopWhy != "" {
			why = e.stopWhy
		}
		a.mu.Unlock()
		release()
		return refuse(&CmdStoppedError{Reason: why})
	case e.worker:
		a.mu.Unlock()
		release()
		return refuse(ErrCmdNotInstance)
	case sessionIncarnationLocked(e, spec):
		// The awake entry is another lifetime of the host than the one the
		// session was authorized for (Task 12 fix round 1, P1).
		a.mu.Unlock()
		release()
		return refuse(ErrCmdIncarnation)
	case holdBusyLocked(e, role), role == instancectl.RoleCmd && a.releaseOps[rt.Host] != nil:
		// A release command of the host, running or not proven stopped,
		// holds its cmd unit as a run does (Group R, INV-R1): the record is
		// asked, never an entry field. A session's tty unit is its own.
		a.mu.Unlock()
		release()
		return refuse(busyErr)
	}
	*holdSlot(e, role) = h
	a.mu.Unlock()
	release() // the hold, not the in-flight count, keeps the idle timer off now
	run := &cmdRun{a: a, e: e, h: h}
	abandon := func(err error) (CmdHandle, error) {
		close(h.started)
		run.Release()
		h.settled() // no unit started
		return nil, err
	}
	var prepErr error
	if spec.Prepare != nil {
		prepErr = spec.Prepare(pctx)
	}
	a.mu.Lock()
	// waited: the run has waited for a switch since launch eligibility was
	// last checked, by Prepare or by spec.Recheck. A wait can be long, so
	// eligibility is checked again before anything starts (re-review 5).
	waited := false
	for {
		if e.state != actAwake {
			why := e.stopWhy
			a.mu.Unlock()
			return abandon(&CmdStoppedError{Reason: why})
		}
		if prepErr != nil {
			a.mu.Unlock()
			return abandon(prepErr)
		}
		// ctx carries the run's deadline and cancellation (the box's run
		// pass derives it from the record): a run cancelled or expired at
		// any point of its admission never starts (re-review 5).
		if err := ctx.Err(); err != nil {
			a.mu.Unlock()
			return abandon(err)
		}
		// Ownership, and a generation that is serving: the lease is held,
		// no fence or shutdown holds the host, and the current
		// generation's process is running.
		if why := cmdOwnershipLocked(a, e); why != "" {
			a.mu.Unlock()
			return abandon(&CmdStoppedError{Reason: why})
		}
		// The entry's row may have moved meanwhile: a session still names
		// its lifetime, or starts nothing.
		if sessionIncarnationLocked(e, spec) {
			a.mu.Unlock()
			return abandon(ErrCmdIncarnation)
		}
		// An overlap successor is on its way: the current generation may
		// retire before the unit is even up, so nothing starts against it.
		// The run waits for the switch (and then runs the successor's
		// build) or for the successor's end (merge ruling M2). A stop
		// cancels pctx, as do the run's own cancel and deadline, and the
		// checks above then abandon the run.
		if m := switchPendingLocked(e); m != nil {
			a.mu.Unlock()
			select {
			case <-m.done:
			case <-time.After(cmdSwitchPoll):
			case <-pctx.Done():
			}
			waited = true
			a.mu.Lock()
			continue
		}
		if !waited || spec.Recheck == nil {
			break
		}
		// The run's own eligibility, which Prepare checked before the
		// wait, read again off a.mu (the record), then every check above
		// once more, since the entry may have moved meanwhile.
		a.mu.Unlock()
		prepErr = spec.Recheck(pctx)
		waited = false
		a.mu.Lock()
	}
	// Admitted against the current generation, under the lock a swap's
	// admission and switch take (merge ruling M2): no successor is live,
	// and a swap admitted from here on is refused until StartCmd returns
	// (cmdStartInFlightLocked).
	h.starting = true
	h.gen = e.gen
	rt.Stateless, rt.NoDatabase = h.gen.Stateless, h.gen.NoDatabase
	h.onProven = func() {
		// The pin for h.gen is this run's alone once that generation is
		// no longer the entry's current one.
		a.mu.Lock()
		stale := a.entries[e.host] != e || e.gen.N != h.gen.N
		a.mu.Unlock()
		if stale {
			_ = a.persistGenerations()
		}
	}
	// What the command runs is what the instance serves now: the current
	// generation's recorded file, by path, never the live link, which a
	// repoint, a fallback or a held update can move off it (zero-downtime
	// spec §7.5). That holds whatever CARLOS_SWAP says, as it does for the
	// legacy sidecar (settings ruling R-EXEC-SIDECAR): since settings Task
	// 5c a flag-off wake runs its recorded file by path too, so a flag-off
	// command on the live link could run a different build than its
	// instance. Only a generation that names no file (a backend that cannot
	// pin one) leaves the run the live link.
	spec.serving = nil
	if h.gen.StagedPath != "" {
		spec.serving = &instancectl.StagedExe{Path: h.gen.StagedPath, Version: h.gen.Build, Digest: h.gen.Digest}
	}
	// And with the environment that generation launched with, from its
	// handle: never the delivered files, which may hold a config revision
	// it has not activated, a config swap queued or failed (merge ruling
	// M3). A handle that kept none gets none, and StartCmd refuses.
	spec.genEnv, spec.genKeyLayer = nil, instancekey.LayerNone
	if lp, ok := e.proc.(launchEnvProc); ok {
		spec.genEnv = lp.LaunchEnv()
	}
	if lp, ok := e.proc.(launchKeyLayerProc); ok {
		spec.genKeyLayer = lp.LaunchKeyLayer()
	}
	a.mu.Unlock()
	// One bound covers the build-state write and the start, so a stop
	// waiting on the start still has the settle's budget after it
	// (cmdStartBound).
	sctx, scancel := context.WithTimeout(ctx, cmdStartBound)
	defer scancel()
	// The build about to touch the instance's database is recorded first
	// (settings spec §4.2), as the sidecar's is (startSidecar): a command
	// runs its serving generation's build against the data, and the build
	// state must name that build before it does. A failed successor may
	// have left the record naming its own build; without this write a
	// command on the incumbent would run under a record that names
	// another, and a held recovery could pick the wrong one. A write that
	// fails refuses the launch (errBuildStateUnwritten): nothing starts.
	//
	// The starting hold is kept throughout. A stop that begins meanwhile
	// waits for this start to return, and no overlap swap is admitted
	// (cmdStartInFlightLocked), so the generation recorded is still the
	// one serving when the unit starts. The write takes time, so
	// ownership and the run's own cancel and deadline are checked again
	// after it, before anything starts.
	if err := a.recordBuild(sctx, rt.Host, h.gen.Build); err != nil {
		return abandon(err)
	}
	a.mu.Lock()
	var refused error
	switch {
	case e.state != actAwake:
		refused = &CmdStoppedError{Reason: e.stopWhy}
	case ctx.Err() != nil:
		refused = ctx.Err()
	case e.gen.N != h.gen.N:
		// Not reached while the starting hold keeps swaps out; a
		// generation that changed anyway is never started against.
		refused = errSwapBusy
	case e.route.Rootfs() && !residentWatchedLocked(e):
		// A rootfs command starts only where a lease path reaches it (the
		// worker rule, installRootfsWorkerLocked): the lease watch, or the
		// tick's rep.Err check for a replica with no lease signal (rootfs
		// apps Plan 6 Task 7a, C7).
		refused = &CmdStoppedError{Reason: StopLeaseLost}
	default:
		if why := cmdOwnershipLocked(a, e); why != "" {
			refused = &CmdStoppedError{Reason: why}
		}
	}
	rootfs, rep := e.route.Rootfs(), e.rep
	a.mu.Unlock()
	if refused == nil && rootfs {
		// A rootfs command is killed at the lease's loss (Call A1), so it
		// starts only with time left for its start, kill and proof before
		// the safety deadline (C7, the worker rule). Off a.mu.
		if err := a.oneShotHeadroom(rep); err != nil {
			log.Printf("activator: %s: run %s not started: %v", rt.Host, spec.RunID, err)
			refused = &CmdStoppedError{Reason: StopLeaseLost}
		}
	}
	if refused != nil {
		return abandon(refused)
	}
	if rt.FleetBoxes != "" {
		prior := sctx
		sctx = withExecGate(sctx, func() error {
			if err := askExecGate(prior); err != nil {
				return err
			}
			return a.CheckReplicaAssignment(prior, rt)
		})
	}
	u, err := cb.StartCmd(sctx, rt, spec)
	h.unit = u
	close(h.started)
	if err != nil {
		if u != nil {
			// The start reached the control service, so the unit may be
			// running: settle it now. Release keeps it for the next stop
			// if it does not settle, and the settle that proves it gone
			// calls AfterSettled.
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), cmdStopBound)
			_ = h.stop(sctx, "")
			scancel()
		}
		run.Release()
		if u == nil {
			h.settled() // nothing of the start can be running
		}
		return nil, err
	}
	a.mu.Lock()
	stopping, why := e.state != actAwake, e.stopWhy
	a.mu.Unlock()
	if stopping {
		// A stop began during the start. finishStop is waiting to stop the
		// unit, unless its wait already timed out: stop it here too (once
		// either way), so a late start never outlives the entry.
		go h.stop(context.Background(), why) //nolint:errcheck
	}
	return run, nil
}
