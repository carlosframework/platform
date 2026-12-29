package activator

// The release process of a rootfs build (rootfs apps Plan 3, Group R): a
// build may declare `release` (a Rails db:migrate), which this box runs
// from the new image in the rootfs cmd unit, under the instance's lease,
// before an overlap swap is admitted (R2) and inside a wake (R3). This
// file holds what decides that a release is due and how long it may run,
// the lease signal it runs under, and the operation itself (R1b):
// runRelease, the one record that owns a release from admission until its
// unit is proven gone (a.releaseOps), the lease supervision, the
// classification of every result, and the sweep's retry of an unproven
// record. The backend half (StartRelease, ReleaseEnv) is in
// backend_rootfs.go.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/runs"
)

// leaseWatch is the held lease a release runs under [pf R1.1]: a wake's
// Lease (*execLease, R3) or an awake incumbent's replica (*lease.Replicator,
// R2). Err is its liveness, SafeUntil the deadline before which the
// release's unit must be proven gone, and Lost closes once ownership ends.
type leaseWatch interface {
	residentOwnership
	Err() error
}

var (
	_ leaseWatch = (*execLease)(nil)
	_ leaseWatch = (*lease.Replicator)(nil)
)

// watchOf is x as a leaseWatch, or nil when x cannot report the lease's
// signal (a lease or replica with no deadline to stop ahead of).
func watchOf(x any) leaseWatch {
	if w, ok := x.(leaseWatch); ok {
		return w
	}
	return nil
}

// releaseDue reports whether a start of build id on rt runs id's release
// process first: rt is a rootfs row, the build declares release, and id is
// not rt's good build (the build whose release has already run here, by
// version and digest). A build that is already good is not migrated again.
func releaseDue(rt registry.Route, id release.StagedIdentity, procs map[string]release.Process) bool {
	if !rt.Rootfs() {
		return false
	}
	if _, ok := procs[release.ProcessRelease]; !ok {
		return false
	}
	return !releaseRan(rt, id)
}

// releaseRan reports whether id is rt's good build, by version and digest:
// the build whose release has already run here (D3).
func releaseRan(rt registry.Route, id release.StagedIdentity) bool {
	return id.Version == rt.GoodVersion && strings.EqualFold(id.Digest, rt.GoodDigest)
}

// releaseTimeout is how long p, a release process, may run [pf R1.6]: its
// timeout_sec, or release.DefaultReleaseTimeoutSec when it sets none. The
// manifest check already refuses a timeout_sec above
// release.MaxReleaseTimeoutSec; runs.MaxTimeout caps it again here.
func releaseTimeout(p release.Process) time.Duration {
	d := time.Duration(release.DefaultReleaseTimeoutSec) * time.Second
	if p.TimeoutSec > 0 {
		d = time.Duration(p.TimeoutSec) * time.Second
	}
	return min(d, runs.MaxTimeout)
}

// releaseState is who drives a record's settle: runRelease while it runs
// (releaseRunning), the sweep's pass once runRelease returned with the
// unit not proven gone (releaseNotProven).
type releaseState int

// The second is named releaseNotProven, not releaseUnproven, which is the
// outcome of the same name (classifyRelease).
const (
	releaseRunning releaseState = iota
	releaseNotProven
)

// releaseOp is the one owner of a release (INV-R1), from admission until
// its unit is proven gone: a.releaseOps[host]. Whatever happens to the
// entry, wake or swap that started it, the record stays until the proof,
// and every consumer asks it.
type releaseOp struct {
	host string
	// build is the full identity of the build the release runs from; the
	// generations file names it while the record lives.
	build release.StagedIdentity
	// hold drives the unit's stop and proof [pf R1.9]: its settles are
	// serialised, retried by the sweep (retrySettle) and end in onProven.
	hold *cmdHold
	// cancel is the release's own context. A stop of the owner calls it
	// (R1c), so runRelease settles at once.
	cancel context.CancelCauseFunc
	// owner is the entry the release runs for: R2's incumbent, R3's waking
	// entry; nil once that entry is gone (R3 sets it). Under a.mu.
	owner *actEntry
	// owed is a failed wake's lease (R3), kept while the unit is unproven
	// and given back after the proof. Under a.mu.
	owed Lease
	// state: releaseRunning or releaseNotProven. Under a.mu.
	state releaseState

	mu sync.Mutex
	// deadline is, after a lease trip, the last safety deadline the
	// supervisor read; zero otherwise. tripped: the supervisor stopped
	// the release for the lease. Under mu.
	deadline time.Time
	tripped  bool
	// lastUntil is the last safety deadline the supervisor read. Under mu.
	lastUntil time.Time

	// done closes once the record is proven or removed, which ends the
	// supervisor. ended runs that once.
	done  chan struct{}
	ended sync.Once
}

// trippedAt reports whether the supervisor stopped the release for the
// lease, and the deadline its proof has to beat.
func (op *releaseOp) trippedAt() (bool, time.Time) {
	op.mu.Lock()
	defer op.mu.Unlock()
	return op.tripped, op.deadline
}

// releaseStopLead is how long before the lease's safety deadline a running
// release is stopped [pf R0.2]: one stop and proof takes at most about 60
// s (cmdStopBound bounds it), so the unit is gone before another box can
// take the lease. A var so tests shrink it.
var releaseStopLead = cmdStopBound

// releaseLeaseRecheck is how often the supervisor re-reads the lease's
// safety deadline while a release runs (it wakes at once on a loss). A var
// so tests shrink it.
var releaseLeaseRecheck = 5 * time.Second

// releasePollRetry is the pause before a poll of the release's unit is
// asked again after a transport error [pf R1.14]; releaseSettleRetry the
// pause between settles after a lease trip. Vars so tests shrink them.
var (
	releasePollRetry   = time.Second
	releaseSettleRetry = time.Second
)

// ReleaseError is a release command that ran and failed, its unit proven
// gone: the build's failure, the only one a release produces (INV-R3).
// Exit is its status when it exited, Signal the signal's number when one
// ended it, TimedOut when it ran past its timeout and was stopped. Took is
// how long it ran; for a timeout, the timeout it ran into. Its text is the
// approved event's (RFS-3-C05 to C07), the reason a failed wake or swap
// carries.
type ReleaseError struct {
	Build, Signal string
	Exit          int
	TimedOut      bool
	Took          time.Duration
}

func (e *ReleaseError) Error() string {
	switch {
	case e.TimedOut:
		return fmt.Sprintf(rolloutwords.EventReleaseTimedOut, e.Build, e.Took.Round(time.Second).String())
	case e.Signal != "":
		return fmt.Sprintf(rolloutwords.EventReleaseSignal, e.Build, e.Signal)
	}
	return fmt.Sprintf(rolloutwords.EventReleaseFailed, e.Build, e.Exit)
}

var (
	// errReleaseOpen: a record for the host exists, in any state (INV-R4).
	// It is errSwapBusy, so an admission reads it as another operation in
	// flight.
	errReleaseOpen = fmt.Errorf("%w: a release command of this instance is still running or not proven stopped", errSwapBusy)
	// errReleaseUnproven: the release's unit was not proven gone; its
	// record stays and the sweep's pass retries the proof.
	errReleaseUnproven = errors.New("activator: a release command's unit is not proven stopped")
	// errReleaseNoLease: the caller has no lease whose safety deadline the
	// release can be stopped ahead of. Marked refuseRootfs where returned.
	errReleaseNoLease = errors.New("activator: the lease a release would run under cannot report its safety deadline")
	// errReleaseLeaseLost: the lease ended, or came within releaseStopLead
	// of its safety deadline, while the release ran. Returned as
	// fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost): an
	// ownership end, never the build's failure.
	errReleaseLeaseLost = errors.New("activator: the instance's lease ended while its release command ran")
	// errReleaseVanished: root answered that the unit runs another
	// invocation (CmdGone), so this release's result is unknown. Never a
	// pass [pf R1.14].
	errReleaseVanished = errors.New("activator: the release command's unit no longer runs this release")
	// errReleaseNoExit: the unit ended with neither an exit nor a signal
	// systemd recorded, so the result is unknown. Never a pass.
	errReleaseNoExit = errors.New("activator: the release command's unit ended with no exit recorded")
)

// releaseOutcome is a release result's one class (INV-R3).
type releaseOutcome int

const (
	// releasePassed: the release exited 0 and its unit is proven gone.
	releasePassed releaseOutcome = iota
	// releaseFailed: a *ReleaseError, the build's failure.
	releaseFailed
	// releaseUnproven: the unit is not proven gone; the record holds the
	// host.
	releaseUnproven
	// releaseRefused: nothing of the release ran, or what ran was proven
	// gone with no result to judge the build by (a start error).
	releaseRefused
	// releaseCancelled: an ownership end (the lease, a fence, a stop, the
	// caller's context) or a result that cannot be known (a vanished
	// unit); its unit is proven gone.
	releaseCancelled
)

func (o releaseOutcome) String() string {
	switch o {
	case releasePassed:
		return "passed"
	case releaseFailed:
		return "failed"
	case releaseUnproven:
		return "unproven"
	case releaseRefused:
		return "refused"
	case releaseCancelled:
		return "cancelled"
	}
	return "outcome(" + strconv.Itoa(int(o)) + ")"
}

// classifyRelease maps every result of runRelease to exactly one outcome
// (INV-R3) [pf R1.8]; nothing is a failure of the build by default.
// recordOpen is whether a record exists for the host now. The typed error
// decides first: a busy refusal (another record included) is refused; an
// unproven unit is unproven; nil is passed; a *ReleaseError is failed; an
// ownership end or an unknown result is cancelled; a refusal before
// anything ran is refused. Anything else is unproven while a record
// exists for the host, refused otherwise.
func classifyRelease(err error, recordOpen bool) releaseOutcome {
	var rerr *ReleaseError
	var refused launchRefused
	switch {
	case errors.Is(err, errReleaseOpen), errors.Is(err, errSwapBusy), errors.Is(err, errSwapKind), errors.Is(err, errSwapLayout):
		return releaseRefused
	case errors.Is(err, errReleaseUnproven):
		return releaseUnproven
	case err == nil:
		return releasePassed
	case errors.As(err, &rerr):
		return releaseFailed
	case errors.Is(err, errSwapLeaseLost), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		fenceRefusal(err), errors.Is(err, errReleaseVanished), errors.Is(err, errReleaseNoExit):
		return releaseCancelled
	case errors.Is(err, errRootfsRefused), errors.Is(err, errStagedBuildNotPublished), errors.As(err, &refused):
		return releaseRefused
	}
	switch verdictOf(err) {
	case gateNoOwnership, gateSuperseded:
		return releaseRefused
	}
	if recordOpen {
		return releaseUnproven
	}
	return releaseRefused
}

// isReleaseResult reports whether err carries a release command's own
// result: a *ReleaseError or one of the release's sentinels. A consumer
// handed one inside a wake's or a swap's error reads it through
// classifyRelease (residentFailure). An error runRelease passes through
// from elsewhere (a context, a refusal, a store error) is not one, and is
// read as its own kind.
func isReleaseResult(err error) bool {
	var rerr *ReleaseError
	if errors.As(err, &rerr) {
		return true
	}
	for _, s := range []error{errReleaseOpen, errReleaseUnproven, errReleaseNoLease, errReleaseLeaseLost, errReleaseVanished, errReleaseNoExit} {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}

// releaseOpen reports whether a release command's record exists for host,
// running or not proven stopped (INV-R1): the one question every consumer
// asks. Never call it with a.mu held.
func (a *Service) releaseOpen(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.releaseOps[host] != nil
}

// releaseExit reads a done unit's status as `carlos run` does
// (host/runexec.go exitOf) [pf R1.15]: ExecMainCode 2, 3, killed or
// dumped is a signal, numbered by ExecMainStatus; ExecMainCode 1 or exited
// is an exit with ExecMainStatus as its status, and a pass only at status
// 0 with Result success. Any other code recorded no exit: noExit.
func releaseExit(st instancectl.CmdStatus) (passed bool, exit int, signal string, noExit bool) {
	n, perr := strconv.Atoi(st.Status)
	switch st.Code {
	case "2", "3", "killed", "dumped":
		return false, 0, strconv.Itoa(n), false
	case "1", "exited":
		if perr != nil {
			return false, 0, "", true
		}
		return n == 0 && (st.Result == "" || st.Result == "success"), n, "", false
	}
	return false, 0, "", true
}

// releaseLeaseGone reports whether held has ended: its loss closed, its
// liveness errs, or it can no longer read its safety deadline.
func releaseLeaseGone(held leaseWatch) bool {
	select {
	case <-held.Lost():
		return true
	default:
	}
	if held.Err() != nil {
		return true
	}
	_, err := held.SafeUntil()
	return err != nil
}

// releaseAppLog is the writer a release's output goes through to the app
// log, a line a Write (StartRelease's line writer feeds it whole lines),
// each naming the release process; nil Logs discards.
func (a *Service) releaseAppLog(rt registry.Route) io.Writer {
	return lineEmitter(appLineEmitter(a.Logs, rt, release.ProcessRelease))
}

// runRelease runs id's release process for rt, if one is due, under held
// and the calling site's ownership gate, owned by one record
// (a.releaseOps[rt.Host]) from admission until its unit is proven gone
// (INV-R1). executed is whether a unit was started (StartRelease returned
// one) [pf R1.7]. gate takes a.mu itself and answers whether e is still
// the host's with no fence or shutdown, the attempt current and the
// site's lease held; runRelease adds the lease's safety deadline. Every
// result is classified by classifyRelease (INV-R3); only a *ReleaseError
// is the build's failure, and it is returned only once the unit is proven
// gone. Never call it with a.mu held.
func (a *Service) runRelease(ctx context.Context, e *actEntry, rt registry.Route, id release.StagedIdentity,
	held leaseWatch, gate func() error) (executed bool, err error) {
	return a.runReleaseAdmitted(ctx, e, rt, id, held, gate, nil)
}

func (a *Service) runReleaseAdmitted(ctx context.Context, e *actEntry, rt registry.Route, id release.StagedIdentity, held leaseWatch, gate func() error, beforeExec func() error) (executed bool, err error) {
	host := rt.Host
	// INV-R4: one release per host, whatever state the last one is in.
	a.mu.Lock()
	open := a.releaseOps[host] != nil
	a.mu.Unlock()
	if open {
		return false, errReleaseOpen
	}
	// The row's good build is never migrated again (D3), and its processes
	// are not read: a restart or a config attempt re-runs the serving
	// build under the lease at no cost [pf R3.11].
	if rt.Rootfs() && releaseRan(rt, id) {
		return false, nil
	}
	// The declared processes, from the staged manifest root wrote. A read
	// that fails is a refusal to start anything, never "no release
	// process" [pf 1.9].
	procs, err := a.declaredProcesses(rt, genOf(id))
	if err != nil {
		return false, refuseRootfs(err)
	}
	if !releaseDue(rt, id, procs) {
		return false, nil
	}
	if held == nil {
		return false, refuseRootfs(errReleaseNoLease)
	}
	rb, ok := a.backend.(ReleaseBackend)
	if !ok {
		return false, refuseRootfs(fmt.Errorf("%s: %w", host, errNoRootfsControl))
	}
	// The bounds are read once, so the supervisor never reads them after
	// this call returns.
	lead, recheck := releaseStopLead, releaseLeaseRecheck
	own := func() error {
		if err := gate(); err != nil {
			return err
		}
		if err := held.Err(); err != nil {
			return fmt.Errorf("%w: %v", errSwapLeaseLost, err)
		}
		until, err := held.SafeUntil()
		if err != nil || time.Until(until) <= lead {
			return fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost)
		}
		return nil
	}
	if err := own(); err != nil {
		return false, err
	}

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	op := &releaseOp{host: host, build: id, cancel: cancel, owner: e, state: releaseRunning, done: make(chan struct{})}
	op.hold = newCmdHold("release", instancectl.RoleCmd, func() { cancel(context.Canceled) }, a.now)
	op.hold.settles = &a.background
	op.hold.starting = true
	op.hold.onProven = func() { a.releaseProven(op) }
	startedClosed := false
	closeStarted := func(u CmdUnit) {
		if !startedClosed {
			op.hold.unit = u
			close(op.hold.started)
			startedClosed = true
		}
	}
	// A refusal before a unit exists: the record goes, nothing runs.
	refuse := func(err error, published bool) (bool, error) {
		closeStarted(nil)
		a.dropReleaseOp(op, published)
		return false, err
	}

	a.mu.Lock()
	if err := a.releaseAdmitLocked(e); err != nil {
		a.mu.Unlock()
		return false, err
	}
	if a.releaseOps[host] != nil {
		a.mu.Unlock()
		return false, errReleaseOpen
	}
	if a.releaseOps == nil {
		a.releaseOps = make(map[string]*releaseOp)
	}
	a.releaseOps[host] = op
	a.mu.Unlock()

	// The build is in the generations file before anything of it runs.
	if err := a.publishBeforeExec(); err != nil {
		return refuse(err, false)
	}
	if err := a.recordBuild(ctx, host, id.Version); err != nil {
		return refuse(err, true)
	}
	if beforeExec != nil {
		if err := beforeExec(); err != nil {
			return refuse(err, true)
		}
	}
	emitEvent(a.Logs, rt, "info", fmt.Sprintf(rolloutwords.EventReleaseStarted, id.Version))
	limit := releaseTimeout(procs[release.ProcessRelease])
	tctx, tcancel := context.WithTimeout(rctx, limit)
	defer tcancel()

	env, err := rb.ReleaseEnv(rctx, rt)
	if err != nil {
		return refuse(err, true)
	}
	// The lease is watched from the moment the unit may run until it is
	// proven gone. The deadline it starts from is read here, so a loss
	// before the supervisor's first read still leaves the proof a
	// deadline to beat.
	if until, err := held.SafeUntil(); err == nil {
		op.lastUntil = until
	}
	go a.superviseRelease(op, held, cancel, lead, recheck)
	began := time.Now()
	unit, startErr := rb.StartRelease(withExecGate(tctx, own), rt, id, env, a.releaseAppLog(rt))
	closeStarted(unit)
	if unit == nil {
		if startErr == nil {
			startErr = fmt.Errorf("%s: the release command's start returned no unit", host)
		}
		return refuse(startErr, true)
	}
	executed = true
	log.Printf("activator: %s: release command of build %s started", host, id.Version)

	// Poll until the unit is done or the release's context ends. A
	// transport error is asked again; it is never an exit [pf R1.14].
	var st instancectl.CmdStatus
	polled := false
	for startErr == nil && tctx.Err() == nil {
		s, perr := unit.Poll(tctx)
		if perr == nil && (s.State == instancectl.CmdDone || s.State == instancectl.CmdGone) {
			st, polled = s, true
			break
		}
		if perr != nil && tctx.Err() == nil {
			log.Printf("activator: %s: polling the release command of build %s: %v; asking again", host, id.Version, perr)
			select {
			case <-tctx.Done():
			case <-time.After(releasePollRetry):
			}
		}
	}
	took := time.Since(began)
	timedOut := !polled && startErr == nil && errors.Is(tctx.Err(), context.DeadlineExceeded) && rctx.Err() == nil

	// Stop and settle whatever happened. After a lease trip the settle is
	// retried until it is proven or the last safety deadline read passes;
	// otherwise it is one attempt.
	settleErr := a.settleRelease(op)
	tripped, _ := op.trippedAt()
	tripped = tripped || releaseLeaseGone(held)
	if settleErr != nil {
		a.mu.Lock()
		if a.releaseOps[host] == op {
			op.state = releaseNotProven
		}
		a.mu.Unlock()
		log.Printf("activator: %s: the release command of build %s is not proven stopped: %v; the sweep retries", host, id.Version, settleErr)
		if tripped {
			return executed, fmt.Errorf("%w: %w: %w (%v)", errSwapLeaseLost, errReleaseLeaseLost, errReleaseUnproven, settleErr)
		}
		return executed, fmt.Errorf("%w: %v", errReleaseUnproven, settleErr)
	}
	a.releaseProven(op)

	// The result, in this order: a lease trip whatever the exit; the
	// caller's context; a stop of the owner; a start that failed; a
	// vanished unit; the exit; the timeout.
	switch {
	case tripped:
		emitEvent(a.Logs, rt, "warn", fmt.Sprintf(rolloutwords.EventReleaseLeaseLost, id.Version))
		return executed, fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost)
	case ctx.Err() != nil:
		return executed, ctx.Err()
	case rctx.Err() != nil:
		return executed, fmt.Errorf("%w: %v", context.Canceled, context.Cause(rctx))
	case startErr != nil:
		return executed, startErr
	case timedOut:
		rerr := &ReleaseError{Build: id.Version, TimedOut: true, Took: limit}
		emitEvent(a.Logs, rt, "error", rerr.Error())
		return executed, rerr
	case !polled:
		return executed, errReleaseVanished
	case st.State == instancectl.CmdGone:
		return executed, errReleaseVanished
	}
	passed, exit, signal, noExit := releaseExit(st)
	switch {
	case passed:
		emitEvent(a.Logs, rt, "info", fmt.Sprintf(rolloutwords.EventReleaseDone, id.Version, took.Round(time.Second).String()))
		return executed, nil
	case noExit:
		log.Printf("activator: %s: the release command of build %s ended with code %q status %q result %q", host, id.Version, st.Code, st.Status, st.Result)
		return executed, errReleaseNoExit
	}
	rerr := &ReleaseError{Build: id.Version, Exit: exit, Signal: signal, Took: took}
	emitEvent(a.Logs, rt, "error", rerr.Error())
	return executed, rerr
}

// releaseAdmitLocked is the owner's half of a release's admission, in the
// critical section that creates the record: no run holds the instance's
// cmd unit, and for an awake owner (R2's incumbent) the swap admission's
// own exclusions, mirrored from Swap's (swap.go) [pf R1.10], so a release
// never runs for a swap the admission then refuses. The caller holds a.mu.
func (a *Service) releaseAdmitLocked(e *actEntry) error {
	// The cmd unit only: a session runs in its own tty unit and never
	// holds a release (rootfs apps Plan 6 Task 9, PF-17).
	if holdBusyLocked(e, instancectl.RoleCmd) {
		return errSwapBusy
	}
	if e.state != actAwake {
		return nil
	}
	if e.worker || e.route.Kind != "instance" {
		return errSwapKind
	}
	if l, ok := a.swapLayout(e.route); ok && l != LayoutFlat && l != LayoutNested {
		return errSwapLayout
	}
	if len(e.ops.members) > 0 || e.ops.raised || e.ops.resizing {
		return errSwapBusy
	}
	// The start window of either role's command (cmdStartInFlightLocked),
	// as swap admission counts it: a run's or a session's unit may be
	// starting against the incumbent right now, and the swap this release
	// precedes would then be refused. That window is short and bounded
	// (cmdStartBound), and a refusal here is not executed, so the attempt
	// takes the ordinary retry; a release that ran and was then followed
	// by a refused swap would count as executed and could strand a halted
	// cohort's rollout (Task 9 fix round 2 ruling). The busy check above
	// counts established holds, cmd only: once started, a session never
	// holds a release (PF-17).
	if cmdStartInFlightLocked(e) {
		return errSwapBusy
	}
	return nil
}

// superviseRelease watches held for op from the moment its unit may run
// until the record is proven or removed: it re-reads the safety deadline
// every recheck (releaseLeaseRecheck, and at the moment it comes within
// lead, releaseStopLead), wakes at once on a loss, and trips the release's
// context (errReleaseLeaseLost) when the lease is lost, its deadline
// cannot be read, or the deadline is lead away. It keeps the
// last deadline it read as the one the stop's proof has to beat. It runs
// on the real clock, as the lease does.
func (a *Service) superviseRelease(op *releaseOp, held leaseWatch, trip context.CancelCauseFunc, lead, recheck time.Duration) {
	stop := func() {
		op.mu.Lock()
		op.tripped, op.deadline = true, op.lastUntil
		op.mu.Unlock()
		log.Printf("activator: %s: stopping the release command of build %s: the instance's lease is ending", op.host, op.build.Version)
		trip(errReleaseLeaseLost)
	}
	for {
		until, err := held.SafeUntil()
		if err == nil {
			op.mu.Lock()
			op.lastUntil = until
			op.mu.Unlock()
		}
		if err != nil || held.Err() != nil || time.Until(until) <= lead {
			stop()
			return
		}
		wait := min(recheck, time.Until(until)-lead)
		t := time.NewTimer(wait)
		select {
		case <-held.Lost():
			t.Stop()
			stop()
			return
		case <-op.done:
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// settleRelease stops and settles op's unit through its hold: one attempt
// bounded by cmdStopBound, or after a lease trip attempts until one proves
// the unit gone or the last safety deadline read passes.
func (a *Service) settleRelease(op *releaseOp) error {
	attempt := func(reason string) error {
		sctx, cancel := context.WithTimeout(context.Background(), cmdStopBound)
		defer cancel()
		return op.hold.stop(sctx, reason)
	}
	tripped, _ := op.trippedAt()
	reason := ""
	if tripped {
		reason = StopLeaseLost
	}
	err := attempt(reason)
	for err != nil {
		tripped, deadline := op.trippedAt()
		if !tripped || deadline.IsZero() || !time.Now().Add(releaseSettleRetry).Before(deadline) {
			return err
		}
		time.Sleep(releaseSettleRetry)
		err = attempt(StopLeaseLost)
	}
	return nil
}

// releaseProven is the proof's work, once, from runRelease or the hold's
// onProven (the sweep's retry) [pf R1.9, R1.13]: the supervisor ends, a
// failed wake's lease the record kept is given back (oweRelease on
// failure), an ownerless record leaves the stop history uncertain as a
// retained failed wake's proof does (reapUnprovenWake), and only then
// does the record go, in the same critical section as the history, and
// the generations file drop the build's pin. The record stays the host's
// obligation until its cleanup is done (Astra R1 P1): Shutdown's drain
// and FenceAndStop see the record, or the owed release giveBack recorded
// before it went (owedReleases) together with the uncertain history,
// never a gap. The lease's return is network I/O, off a.mu.
func (a *Service) releaseProven(op *releaseOp) {
	op.ended.Do(func() {
		close(op.done)
		log.Printf("activator: %s: the release command of build %s is proven stopped", op.host, op.build.Version)
		a.mu.Lock()
		ours := a.releaseOps[op.host] == op
		var owed Lease
		if ours {
			owed = op.owed
		}
		a.mu.Unlock()
		released := true
		if owed != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			released = a.giveBack(ctx, op.host, owed)
			cancel()
		}
		a.mu.Lock()
		if a.releaseOps[op.host] == op {
			if op.owner == nil || a.entries[op.host] != op.owner {
				a.rememberStopLocked(op.host, &stopObservation{mainStop: true, mainExited: true, uncertain: true, leaseReleased: released})
			}
			op.owed = nil
			delete(a.releaseOps, op.host)
		}
		a.mu.Unlock()
		_ = a.persistGenerations()
	})
}

// dropReleaseOp removes a record whose release started no unit: nothing
// ran, so there is nothing to prove. published: the generations file was
// written with the build, and is written again without it.
func (a *Service) dropReleaseOp(op *releaseOp, published bool) {
	op.ended.Do(func() {
		a.mu.Lock()
		if a.releaseOps[op.host] == op {
			delete(a.releaseOps, op.host)
		}
		a.mu.Unlock()
		close(op.done)
		if published {
			_ = a.persistGenerations()
		}
	})
}

// reapReleaseOpsLocked is the one retry path of an unproven release
// (INV-R2), in finishPendingStops (the pass the sweep and Shutdown run):
// every record in releaseNotProven, whatever its owner's state, gets one
// settle attempt off a.mu, at most every actStopTimeout (retrySettle). The
// proof's work is the hold's onProven (releaseProven). A record still
// running is runRelease's, and is left alone. It never blocks. The caller
// holds a.mu.
func (a *Service) reapReleaseOpsLocked() {
	for _, op := range a.releaseOps {
		if op.state != releaseNotProven {
			continue
		}
		op.hold.retrySettle(true, actStopTimeout)
	}
}

// ---- R3: the release inside a wake ------------------------------------

// releaseInWake runs id's release, when one is due, inside an ordinary
// wake of rt with a pinned identity (doWake's staged-identity start),
// under the wake's own lease, before web starts. Its gate is the wake's
// lease (leaseLost; the entry has no replica yet) and the waking entry's
// ownership (wakeOwned). A binary row runs nothing here. Any error fails
// the wake; an unproven release leaves its record holding the host, and
// doWake hands it the lease (oweWakeLeaseToRelease). Never call it with
// a.mu held.
func (a *Service) releaseInWake(ctx context.Context, e *actEntry, rt registry.Route, id release.StagedIdentity, lease Lease) error {
	if !rt.Rootfs() {
		return nil
	}
	gate := func() error {
		if err := leaseLost(lease); err != nil {
			return err
		}
		return a.wakeOwned(ctx, e)
	}
	_, err := a.runRelease(ctx, e, rt, id, watchOf(lease), gate)
	return err
}

// oweWakeLeaseToRelease hands a failed wake's lease to the release record
// e's wake left behind [pf R3.1]: when e's release ended with its unit not
// proven stopped, the record (a.releaseOps[host], owned by e) keeps the
// lease as owed, becomes ownerless, and gives the lease back only after
// the reaper proves the unit gone (releaseProven). The wake's stop is
// uncertain. It reports whether it took the lease: the caller then gives
// nothing back, and the entry may go (wake()), the record outliving it.
// A record already being proven (done closed) is not handed the lease:
// its unit is gone, and the caller gives the lease back itself. It takes
// a.mu.
func (a *Service) oweWakeLeaseToRelease(e *actEntry, w *wokenInstance, lease Lease) bool {
	if e == nil || lease == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	op := a.releaseOps[e.host]
	if op == nil || op.owner != e {
		return false
	}
	select {
	case <-op.done:
		return false
	default:
	}
	op.owed, op.owner = lease, nil
	if w != nil {
		if w.stopOutcome == nil {
			w.stopOutcome = &stopObservation{}
		}
		w.stopOutcome.uncertain = true
	}
	log.Printf("activator: %s: the wake failed with the release command of build %s not proven stopped; its record keeps the lease until the sweep proves it", op.host, op.build.Version)
	return true
}

// releaseKept marks a release result that is not the build's failure
// (classifyRelease other than failed) as it leaves a hold's pinned spawn
// (startPinnedChecked), so holdResult abandons the attempt for it rather
// than reading it through classifyStep: a vanished unit, a result systemd
// did not record, or a start error that came with a unit would otherwise
// be the hold's SwapDown (INV-R3). The text and errors.Is are the
// result's own.
type releaseKept struct{ err error }

func (e releaseKept) Error() string { return e.err.Error() }
func (e releaseKept) Unwrap() error { return e.err }

// holdReleaseResult is a release's error as a hold's pinned spawn returns
// it: a failure (a *ReleaseError, its unit proven gone) as it is, which
// holdResult answers SwapDown; anything else marked releaseKept.
// recordOpen is whether a record exists for the host now.
func holdReleaseResult(err error, recordOpen bool) error {
	if err == nil || classifyRelease(err, recordOpen) == releaseFailed {
		return err
	}
	return releaseKept{err: err}
}

// ---- R2: the release before an overlap swap ---------------------------

// releasePass is an attempt-scoped, in-memory result: the attempt's
// build's release succeeded and its unit is proven stopped. It lives only
// on one Swap call's stack, so an agent restart forgets it and the next
// attempt runs the release again (D3). It names the attempt (host,
// SchedRev) and the build's full identity, and swapOverlap admits the
// build only on a pass that matches both (INV-R5). (The plan calls it
// releasePassed; that name is classifyRelease's outcome here.)
type releasePass struct {
	host     string
	schedRev uint64                 // the attempt's SchedRev
	build    release.StagedIdentity // the attempt's full identity
}

// matches reports whether p is the pass of attempt at for generation g's
// build: the same host and SchedRev, and g's whole staged identity
// (version, path, digest, demand). A nil pass matches nothing.
func (p *releasePass) matches(at Attempt, g Gen) bool {
	if p == nil {
		return false
	}
	id, err := stagedIdentityOf(g)
	if err != nil {
		return false
	}
	return p.host == at.Host && p.schedRev == at.SchedRev && id == p.build
}

var (
	// errReleaseNotPassed: an overlap of a build that needs a release,
	// without this attempt's proven pass for it (INV-R5). NoOwnership in
	// verdictOf: a refusal before anything of the build ran.
	errReleaseNotPassed = errors.New("activator: the attempt's build needs a release that has not passed for this attempt")
	// errReleaseTurnedOff: the route's plan turned it off, so no release
	// starts for it (the sweep stops it instead). NoOwnership in verdictOf.
	errReleaseTurnedOff = errors.New("activator: the instance is turned off by its plan, so no release command starts")
)

// releaseAdmitsSwapLocked is the release's half of an overlap's admission
// and of its exec gate: no release record of the host is open (INV-R4),
// and when a release was due, pass is this attempt's for g's build
// (INV-R5). The caller holds a.mu.
func (a *Service) releaseAdmitsSwapLocked(at Attempt, g Gen, pass *releasePass, due bool) error {
	if a.releaseOps[at.Host] != nil {
		return errReleaseOpen
	}
	if due && !pass.matches(at, g) {
		return errReleaseNotPassed
	}
	return nil
}

// releaseBeforeSwap runs the attempt's build's release, when one is due,
// from the new image under the incumbent's lease, before the overlap swap
// is admitted (Group R, R2; C8). ok && !due: no release is due (a binary
// row, a build that declares none, the row's good build) and the swap
// proceeds without a pass. ok && due: the release passed and its unit is
// proven gone; the swap proceeds with pass. !ok: res is the release's
// outcome as the swap's result, and the swap is never admitted. Only a
// release that ran and failed, its unit proven gone, is SwapFailed; every
// other outcome is an abandonment (INV-R3). Never call it with a.mu held.
func (a *Service) releaseBeforeSwap(ctx context.Context, at Attempt, newest func(string) uint64) (pass *releasePass, due bool, res SwapResult, ok bool) {
	a.mu.Lock()
	e := a.entries[at.Host]
	if e == nil || !e.route.Rootfs() {
		// A binary row (or none: the swap's admission refuses it) reads
		// nothing here, so a binary swap is exactly as it was (INV-6).
		a.mu.Unlock()
		return nil, false, SwapResult{}, true
	}
	rt, rep := e.route, e.rep
	a.mu.Unlock()
	// The gate, asked here, again by runRelease before the start, and at
	// the exec [pf R2.3]: the swap's own checks (the entry, awake, its
	// lease, no fence, no shutdown, the attempt newest), and a route its
	// plan has not turned off.
	gate := func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := a.swapChecksLocked(e, at, newest); err != nil {
			return err
		}
		if !overlapsLocked(e) {
			return errSwapBusy // as swapOverlap's admission: no release for it either
		}
		if a.disabled(e.route) {
			return errReleaseTurnedOff
		}
		return nil
	}
	if err := gate(); err != nil {
		return nil, false, abandon(err), false
	}
	// Whether the release already ran is the row's committed good build,
	// not the entry's copy of the row: an overlap install leaves e.route as
	// it woke, and the scheduler records the new good build in the
	// registry alone (Astra R2 round 1, P1 1, D3).
	good, err := a.committedGood(rt)
	if err != nil {
		return nil, false, abandon(err), false
	}
	rt.GoodVersion, rt.GoodDigest, rt.GoodDemand = good.Version, good.Digest, good.Demand
	if mode, ok := ctx.Value(storageModeKey{}).(storageModeObservation); ok {
		rt.Stateless, rt.NoDatabase = mode.stateless, mode.noDatabase
	}
	id := release.StagedIdentity{Version: at.Build, StagedPath: at.StagedPath, Digest: at.Digest, Demand: at.Demand}
	// The bytes first, as swapOverlap checks them again [pf R2.5].
	if err := release.VerifyStaged(id); err != nil {
		return nil, false, abandon(fmt.Errorf("staging: %w", err)), false
	}
	// The attempt's own lifetime, so Shutdown's lifeStop cancels the
	// release [pf R2.6]. Only releaseTimeout bounds it otherwise.
	mctx, cancel := a.attemptCtx(ctx)
	defer cancel()
	executed, err := a.runRelease(mctx, e, rt, id, watchOf(rep), gate)
	if err == nil {
		if !executed {
			// runRelease answers (false, nil) only when no release is due;
			// a passed release always started its unit.
			return nil, false, SwapResult{}, true
		}
		return &releasePass{host: at.Host, schedRev: at.SchedRev, build: id}, true, SwapResult{}, true
	}
	return nil, true, releaseSwapResult(err, executed, a.releaseOpen(at.Host)), false
}

// releaseSwapResult is the overlap column of the release's classification
// table: a release's result before an overlap swap as the swap's result.
// failed (a *ReleaseError, its unit proven gone) is the build's failure,
// SwapFailed with the release's reason, and the incumbent keeps serving
// (C8). unproven is abandoned, executed, its record left blocking the host
// (INV-R4). cancelled and refused are abandoned with executed as runRelease
// gave it: false when no unit started, true when one did (it ran, or may
// have). Never through classifyStep.
// releaseFailureReason is the reason every result boundary gives a proven
// release failure (a *ReleaseError in err's chain): "release timed out: "
// or "release: " before the failure's own approved text (RFS-3-C05 to
// C07), whatever wrapped it on the way. The rollout's reasonWord reads
// these prefixes (status.ReasonRelease, ReasonReleaseTimeout) for an
// overlap's SwapFailed, a hold's SwapDown and a planned wake's failure
// alike (whole-branch review round 1, P2). ok is false when err carries
// no ReleaseError.
func releaseFailureReason(err error) (reason string, ok bool) {
	var rerr *ReleaseError
	if !errors.As(err, &rerr) {
		return "", false
	}
	if rerr.TimedOut {
		return "release timed out: " + rerr.Error(), true
	}
	return "release: " + rerr.Error(), true
}

func releaseSwapResult(err error, executed, recordOpen bool) SwapResult {
	switch classifyRelease(err, recordOpen) {
	case releaseFailed:
		reason, _ := releaseFailureReason(err)
		return SwapResult{Outcome: SwapFailed, Reason: reason, Executed: true}
	case releaseUnproven:
		res := abandon(err)
		res.Executed = true
		return res
	}
	res := abandon(err)
	res.Executed = executed
	return res
}

// committedGood is rt's good build as the registry holds it now, the build
// whose release has already run on this instance (D3). The entry's own
// copy of the row (rt) is what the instance woke with: an overlap install
// does not change it, so after A to B it still names A. The fresh row must
// be the same instance in the same lifetime as rt (the fields a wake's
// refresh checks, wakeRouteChanged, and the row's Incarnation); a row that
// is gone, cannot be read or is another instance refuses the release,
// marked, before anything runs. With no registry (a.Routes nil) the
// entry's row is the only one there is.
func (a *Service) committedGood(rt registry.Route) (registry.GoodBuild, error) {
	if a.Routes == nil {
		return rt.Good(), nil
	}
	fresh, err := a.Routes.Get(rt.Host)
	if err != nil {
		return registry.GoodBuild{}, refuseRootfs(fmt.Errorf("%s: read the committed good build: %w", rt.Host, err))
	}
	if fresh == nil {
		return registry.GoodBuild{}, refuseRootfs(fmt.Errorf("%s: read the committed good build: %w", rt.Host, errReleaseRowChanged))
	}
	if err := wakeRouteChanged(rt, *fresh, false); err != nil {
		return registry.GoodBuild{}, refuseRootfs(fmt.Errorf("%w: %v", errReleaseRowChanged, err))
	}
	if fresh.Incarnation != rt.Incarnation {
		return registry.GoodBuild{}, refuseRootfs(fmt.Errorf("%s: %w: its lifetime is %d now, not %d", rt.Host, errReleaseRowChanged, fresh.Incarnation, rt.Incarnation))
	}
	return fresh.Good(), nil
}

// errReleaseRowChanged: the registry's row is not the instance the entry
// woke for (gone, or another lifetime), so its good build says nothing
// about this instance's database. Marked refuseRootfs where returned.
var errReleaseRowChanged = errors.New("the instance's row is not the one it woke with")
