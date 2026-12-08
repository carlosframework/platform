package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ErrStillRunning is Stop's answer when ctx expired before termination was
// proven (design §6.3). The activator then keeps the lease and the entry
// in stopping, and the sweeper retries; the lease is never released over a
// writer that may still exist.
var ErrStillRunning = errors.New("activator: stop unproven; processes remain")

// unitProc is a nested host's Proc (design §6.3): the unit the control
// service started, the listeners the agent holds for it, and the observer
// that proves termination. Named apart from backend_unit.go's svcUnitProc,
// a whole-app tenant's own systemd unit: this one is a nested exec
// instance the activator spawns through the root instance-control channel.
type unitProc struct {
	sandbox      execsandbox.Effective
	stopUnproven atomic.Bool

	b           *ExecBackend
	rt          registry.Route
	role        instancectl.Role
	unit, slice string
	invocation  string
	runDir      string
	// gen is the generation of a carlos-instance-gen@ unit, 0 for the
	// original templates; dataDir holds its launch file.
	gen            uint64
	dataDir        string
	ctl            *edge.ControlListener
	logs           *logListener
	extraListeners []io.Closer
	exited         atomic.Bool
	done           chan struct{}
	closeOnce      atomic.Bool
	// listenersArmed guards the done-watcher goroutine Stop's ctx.Done
	// branch starts: several callers bound their wait on Stop shorter than
	// the unit may actually take to die (a sidecar co-stop, a discarded
	// sidecar, a failed health wait) and never call Stop again once it
	// returns ErrStillRunning, which otherwise leaves ctl and logs open
	// for as long as the agent runs. Armed at most once per unitProc.
	listenersArmed atomic.Bool
	// listenersClosed is set once closeListeners has closed both
	// listeners (the log listener unlinks its socket as it closes), so a
	// rootfs worker's next invocation of the same name may bind them
	// again (workerReleased, W1.17).
	listenersClosed atomic.Bool
	// stopRequested is set before the FIRST Control.Stop this proc's owner
	// ever issues for it: once true, the observer stops treating a
	// differently-invoked or not-yet-invoked unit as a FOREIGN restart to
	// stop on its own. It is instead the proof that our own invocation is
	// already over (see observe).
	stopRequested atomic.Bool
	// genFilesGone is set once a stop of this generation succeeded: the
	// control service removed the unit's drop-in and exe layout with it,
	// so finaliseGen need not ask again.
	genFilesGone atomic.Bool
	// launchEnv is the file environment (the config bundle with the
	// instance's own file on top) a run role's unit launched with, before
	// the agent-owned variables. It is written once, before the handle
	// leaves spawnUnitFrom, and never again. A run against this generation
	// composes its environment from it (LaunchEnv; merge ruling M3). nil
	// for every other role.
	launchEnv map[string]string
	// launchKeyLayer is the layer launchEnv's CARLOS_INSTANCE_KEY came
	// from, decided by the read that composed launchEnv (instance-key
	// ruling 29). Written with launchEnv, never again.
	launchKeyLayer instancekey.Layer
	// inputs is the page cache's launch inputs (launchInputs) of a run
	// role's unit: its build and launchEnv, set with launchEnv and never
	// again. "" for every other role, and for a spawn that did not know
	// its build.
	inputs string
	// worker is the rootfs worker this handle watches (rootfs apps Plan 3,
	// W1), "" for every other handle. A worker's unit is its own
	// (rootfsUnitFor), its stop names it, and observe tells the member
	// nothing of its end: the supervisor does (W1b).
	worker string
	// workerExit and workerExitOK are the exit record observe read for a
	// worker's own invocation, written once before done closes and read
	// through WorkerExit.
	workerExit   instancectl.ExitRecord
	workerExitOK bool
}

// WorkerExit is the exit record observe read when this worker's own
// invocation ended: ok is false while the handle has not ended, for a
// worker that left no record or whose end was not its own invocation's
// (a foreign restart, a replacement after stop), and for every handle
// that is not a worker's.
func (p *unitProc) WorkerExit() (instancectl.ExitRecord, bool) {
	select {
	case <-p.done:
		return p.workerExit, p.workerExitOK
	default:
		return instancectl.ExitRecord{}, false
	}
}

// launchEnvProc is a generation handle that kept the file environment its
// generation launched with (merge ruling M3).
type launchEnvProc interface {
	LaunchEnv() map[string]string
}

// LaunchEnv is the file environment this generation launched with, or nil
// when it kept none. The map is the handle's own: callers must not write
// it.
func (p *unitProc) LaunchEnv() map[string]string { return p.launchEnv }

func (p *unitProc) launchedFrom() string { return p.inputs }

// launchKeyLayerProc is a generation handle that also kept where its
// launch environment's instance key came from.
type launchKeyLayerProc interface {
	LaunchKeyLayer() instancekey.Layer
}

// LaunchKeyLayer is the layer LaunchEnv's CARLOS_INSTANCE_KEY came from.
func (p *unitProc) LaunchKeyLayer() instancekey.Layer { return p.launchKeyLayer }

func (b *ExecBackend) newUnitProc(rt registry.Route, role instancectl.Role, p instancePaths, started instancectl.StartResponse, ctl *edge.ControlListener, logs *logListener) (*unitProc, error) {
	return b.newUnitProcFor(rt, role, 0, p, started, ctl, logs)
}

// newUnitProcFor validates root's response before observing the returned unit.
// A missing identity or one that does not match the request cannot become a
// handle: the caller must complete uncertain-start cleanup instead.
func (b *ExecBackend) newUnitProcFor(rt registry.Route, role instancectl.Role, gen uint64, p instancePaths, started instancectl.StartResponse, ctl *edge.ControlListener, logs *logListener, extra ...io.Closer) (*unitProc, error) {
	if err := instancectl.ValidateStartIdentity(started, b.SandboxEffective, rt.Host, role, gen, rt.Rootfs(), ""); err != nil {
		return nil, err
	}
	unit := started.Unit
	up := &unitProc{b: b, rt: rt, role: role, gen: gen, unit: unit, slice: instancectl.SliceName(rt.Host),
		invocation: started.InvocationID, sandbox: started.Sandbox, runDir: p.runDir, dataDir: p.dataDir, ctl: ctl, logs: logs, extraListeners: extra, done: make(chan struct{})}
	if role == instancectl.RoleRun {
		b.stoppedOutside.Delete(rt.Host)
	}
	go b.observe(up)
	return up, nil
}

// StoppedOutside reports whether host's app last ended without the
// activator asking it to (#511 R27): its run unit was stopped by systemd
// (a shutdown), by hand, or crashed, and no run unit of host has started
// since.
func (b *ExecBackend) StoppedOutside(host string) bool {
	_, ok := b.stoppedOutside.Load(host)
	return ok
}

// unitName is the unit a role of host runs as: the original template's, or
// generation gen's (zero-downtime spec §7.6). A role with no binary unit
// (RoleWorker) is an error, never "".
func unitName(role instancectl.Role, host string, gen uint64) (string, error) {
	if gen != 0 {
		// The role first (task 11 fix F4): only the run role has
		// generations.
		if role != instancectl.RoleRun {
			return "", fmt.Errorf("%s: role %s has no generations", host, role)
		}
		return instancectl.GenUnitName(host, gen), nil
	}
	if unit := instancectl.UnitName(role, host); unit != "" {
		return unit, nil
	}
	return "", fmt.Errorf("%s: role %s has no binary unit", host, role)
}

// runUnitName is unitName for the run role, which always has a unit.
func runUnitName(host string, gen uint64) string {
	unit, _ := unitName(instancectl.RoleRun, host, gen)
	return unit
}

// unitNameFor is unitName with the runtime: a rootfs row's units are the
// rootfs templates' (carlos-instance-rootfs@, -rootfs-gen@, -rootfs-cmd@).
// "" for a role with no unit of the row's kind: a worker (its unit is
// named by the worker), a rootfs row's seed or sidecar, and a generation
// of any role but run, on either kind of row (the role is checked first).
func unitNameFor(rt registry.Route, role instancectl.Role, gen uint64) string {
	if rt.Runtime != registry.RuntimeRootfsV1 {
		unit, _ := unitName(role, rt.Host, gen)
		return unit
	}
	if gen != 0 {
		// Only the run role has generations.
		if role != instancectl.RoleRun {
			return ""
		}
		return instancectl.RootfsGenUnitName(rt.Host, gen)
	}
	return instancectl.RootfsUnitName(role, rt.Host)
}

// rootfsUnitFor is unitNameFor with a worker's name: the named worker's
// unit (WorkerUnitName) for RoleWorker on a rootfs row, and unitNameFor's
// answer otherwise, so a worker with no name still has no unit. A worker
// is never a generation, never on a binary row and always a valid worker
// name; any of those answers "".
func rootfsUnitFor(rt registry.Route, role instancectl.Role, gen uint64, worker string) string {
	if role != instancectl.RoleWorker || worker == "" {
		return unitNameFor(rt, role, gen)
	}
	if rt.Runtime != registry.RuntimeRootfsV1 || gen != 0 || !release.ValidWorkerName(worker) {
		return ""
	}
	return instancectl.WorkerUnitName(rt.Host, worker)
}

// newRootfsWorkerProc starts observing the named rootfs worker's unit, as
// newUnitProcFor does a role's. The worker holds no control listener;
// logs is its own log listener. A binary row or a name that is no
// worker's is refused before anything watches.
func (b *ExecBackend) newRootfsWorkerProc(rt registry.Route, name string, p instancePaths, started instancectl.StartResponse, logs *logListener) (*unitProc, error) {
	if !rt.Rootfs() {
		return nil, fmt.Errorf("%s: a worker unit is a rootfs instance's alone", rt.Host)
	}
	if err := instancectl.ValidateStartIdentity(started, b.SandboxEffective, rt.Host, instancectl.RoleWorker, 0, true, name); err != nil {
		return nil, err
	}
	unit := started.Unit
	if unit == "" {
		return nil, fmt.Errorf("%s: %q is not a worker name", rt.Host, name)
	}
	// The slice root reported for a capped start, validated; the copy's
	// otherwise (spec §6.5). It is the handle's record only: a rootfs
	// unit's proof is unitEvents, which reads both paths itself.
	slice, err := workerProcSlice(rt.Host, name, started.Slice)
	if err != nil {
		return nil, err
	}
	up := &unitProc{b: b, rt: rt, role: instancectl.RoleWorker, worker: name, unit: unit, slice: slice,
		invocation: started.InvocationID, sandbox: started.Sandbox, runDir: p.runDir, dataDir: p.dataDir, logs: logs, done: make(chan struct{})}
	go b.observe(up)
	return up, nil
}

// stopRole stops one role's unit: a rootfs row's through RootfsControl, a
// binary row's original template through Control and its generation
// through GenControl. A generation stop never touches a sibling
// generation.
func (b *ExecBackend) stopRole(ctx context.Context, rt registry.Route, role instancectl.Role, gen uint64) error {
	if rt.Runtime == registry.RuntimeRootfsV1 {
		rc, err := b.rootfsControl()
		if err != nil {
			return fmt.Errorf("%s: %w", rt.Host, err)
		}
		return rc.StopRootfs(ctx, rt.Host, role, gen, "", false)
	}
	if gen == 0 {
		return b.Control.Stop(ctx, rt.Host, role)
	}
	gc, err := b.genControl()
	if err != nil {
		return err
	}
	return gc.StopGen(ctx, rt.Host, gen, false)
}

func (p *unitProc) Exited() bool { return p.exited.Load() && !p.stopUnproven.Load() }

// Stop asks the control service to stop the unit and waits for termination
// to be proven. The control listener and the log listener are closed only
// after that, preserving childProc's ordering (signal first, close the
// listener after the process is gone).
func (p *unitProc) Stop(ctx context.Context) error {
	// Only gVisor handles need root's both-family proof after the observer
	// has seen exit. Native handles keep main's wait-after-stop-error path.
	gvisorRun := p.role == instancectl.RoleRun && p.gen == 0 &&
		(p.sandbox == execsandbox.EffectiveGVisor || p.b != nil && p.b.SandboxEffective == execsandbox.EffectiveGVisor)
	if !p.Exited() || gvisorRun {
		// Set before the Control.Stop call, not after: observe polls
		// concurrently, and a stop it cannot yet see as "requested" would
		// still fire its own foreign-invocation stop for the same unit.
		if gvisorRun {
			p.stopUnproven.Store(true)
		}
		p.stopRequested.Store(true)
		sctx, cancel := context.WithTimeout(ctx, instancectl.DeadlineControl)
		err := p.stopUnit(sctx)
		cancel()
		if err == nil && gvisorRun {
			p.stopUnproven.Store(false)
		}
		if err != nil {
			log.Printf("activator: stop %s %s: %v", p.rt.Host, p.role, err)
			if gvisorRun {
				return fmt.Errorf("%w: %v", ErrStillRunning, err)
			}
		}
	}
	select {
	case <-p.done:
		p.closeListeners()
		return nil
	case <-ctx.Done():
		// The caller is giving up on waiting, not on the stop itself: the
		// unit may still be mid-drain, so the listeners must stay open while
		// a writer could still exist. But several callers never call Stop
		// again, and closing them still has to happen once done eventually
		// closes, or they leak for the life of the agent.
		// One goroutine per unitProc, armed once, does that regardless of
		// whether anyone ever retries.
		if !p.listenersArmed.Swap(true) {
			go func() {
				<-p.done
				p.closeListeners()
			}()
		}
		return ErrStillRunning
	}
}

// stopUnit asks the control service to stop this proc's unit. For a
// generation, a stop that succeeded also removed the unit's files there.
// A worker's stop names the worker and never kills: root refuses kill for
// anything but a generation.
func (p *unitProc) stopUnit(ctx context.Context) error {
	if p.worker != "" {
		rc, err := p.b.rootfsControl()
		if err != nil {
			return fmt.Errorf("%s: %w", p.rt.Host, err)
		}
		return rc.StopRootfs(ctx, p.rt.Host, instancectl.RoleWorker, 0, p.worker, false)
	}
	rt := p.rt
	rt.Runtime = ""
	if strings.HasPrefix(p.unit, "carlos-instance-rootfs") {
		rt.Runtime = registry.RuntimeRootfsV1
	}
	err := p.b.stopRole(ctx, rt, p.role, p.gen)
	if err == nil && p.gen != 0 {
		p.genFilesGone.Store(true)
	}
	return err
}

// finaliseGen removes a generation's files once observe has proven it
// gone (generation numbers are never reused, so nothing else would): its
// launch file here, and the control service's drop-in and exe layout
// through a stop of the inactive unit, unless a stop of ours already
// removed them. Never called while termination is unproven.
func (p *unitProc) finaliseGen() {
	if p.gen == 0 {
		return
	}
	p.removeLaunch()
	if p.genFilesGone.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
	defer cancel()
	if err := p.stopUnit(ctx); err != nil {
		log.Printf("activator: %s: remove the files of %s: %v", p.rt.Host, p.unit, err)
	}
}

// Released reports whether the handle has let go of everything a later
// invocation of its unit reuses: its observer has finished and both
// listeners are closed (workerReleased, W1.17).
func (p *unitProc) Released() bool {
	select {
	case <-p.done:
		return p.listenersClosed.Load()
	default:
		return false
	}
}

func (p *unitProc) closeListeners() {
	if p.closeOnce.Swap(true) {
		return
	}
	if p.ctl != nil {
		p.ctl.Close()
	}
	if p.logs != nil {
		p.logs.Close()
	}
	for _, l := range p.extraListeners {
		_ = l.Close()
	}
	p.listenersClosed.Store(true)
}

// observe is the goroutine of design §6.5. It proves termination from two
// facts the tenant cannot forge: systemd's unit state and cgroup emptiness.
// The exit record decides the wording of the event line and nothing else.
func (b *ExecBackend) observe(p *unitProc) {
	poll := b.ObservePoll
	if poll <= 0 {
		poll = time.Second
	}
	state := b.UnitState
	if state == nil {
		state = systemctlUnitState
	}
	events := b.CgroupEvents
	if events == nil {
		events = cgroupEventsUnder(b.cgroupRoot())
	}
	foreignStopped := false
	lastRemain := time.Time{}
	lastEventsErr := time.Time{}
	lastStopErr := time.Time{}
	// evidence is the cgroup proof for this handle: the host slice's
	// cgroup.events for a binary unit, as ever; for a rootfs unit also the
	// group systemd reports when that is elsewhere (unitEvents, final
	// review I3), so a foreign invocation root placed outside the slice
	// and could not stop is never read as gone from the absent expected
	// path.
	evidence := func() (exists, populated bool, err error) {
		if strings.HasPrefix(p.unit, "carlos-instance-rootfs") {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return b.unitEvents(ctx, p.rt, p.unit)
		}
		return events(p.slice, p.unit)
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		active, inv, err := state(ctx, p.unit)
		cancel()
		if err != nil {
			log.Printf("activator: %s: unit state: %v", p.rt.Host, err)
		}
		terminal := false
		foreign := false
		switch {
		case err != nil:
		case inv != "" && inv != p.invocation:
			foreign = true
		case active == "inactive" || active == "failed":
			terminal = true
		}

		// A stop of OUR OWN invocation is outstanding (Stop was already
		// called): systemd starts a fresh invocation of the same unit only
		// once the previous one's stop job has fully completed, so seeing
		// anything that is not provably that same old invocation, a
		// different id, or none reported yet while the unit sits in a
		// non-terminal ActiveState (mid-cycle to a fresh one), is itself
		// proof our invocation is over. No cgroup check is needed here:
		// there is no "our process might still be running" left to
		// disprove, because systemd's own state machine already disproved
		// it by allowing a new invocation to begin.
		if p.stopRequested.Load() && err == nil && !terminal && (foreign || inv == "") {
			if p.worker == "" {
				emitEvent(b.Logs, p.rt, "warn", "instance exited (status unknown: replaced after stop)")
			}
			p.exited.Store(true)
			close(p.done)
			return
		}

		if foreign && !foreignStopped && !p.stopRequested.Load() && strings.HasPrefix(p.unit, "carlos-instance-rootfs") {
			// A rootfs handle (final review I3, merge prep N1): a foreign
			// invocation root may have placed outside the slice. Not
			// stopped means it may still run, so completion stays pending
			// and the stop is asked again next poll; rate-limited like the
			// lines below.
			sctx, scancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
			err := p.stopUnit(sctx)
			scancel()
			if err != nil {
				if time.Since(lastStopErr) > 2*time.Second {
					log.Printf("activator: %s: unit restarted outside the activator (invocation %s, ours %s); stop failed, trying again: %v", p.rt.Host, inv, p.invocation, err)
					lastStopErr = time.Now()
				}
			} else {
				log.Printf("activator: %s: unit restarted outside the activator (invocation %s, ours %s); stop accepted, waiting for termination proof", p.rt.Host, inv, p.invocation)
				foreignStopped = true
			}
		} else if foreign && !foreignStopped && !p.stopRequested.Load() {
			// A binary handle, exactly as main: one stop attempt, then the
			// host slice's cgroup evidence decides.
			log.Printf("activator: %s: unit restarted outside the activator (invocation %s, ours %s); stopping it", p.rt.Host, inv, p.invocation)
			sctx, scancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
			if err := p.stopUnit(sctx); err != nil {
				log.Printf("activator: %s: stop foreign invocation: %v", p.rt.Host, err)
			}
			scancel()
			foreignStopped = true
		}
		if terminal || (foreign && foreignStopped) {
			exists, populated, eerr := evidence()
			if eerr != nil {
				// A read error is not evidence of anything. Not exited,
				// not still running, just unknown. Treating it as "cgroup
				// empty" would let a still-running process's exit be
				// reported anyway, exactly what this proof scheme exists
				// to prevent (design §6.5); rate-limited the same way the
				// "processes remain" line below is, since a persistent
				// read failure would otherwise flood the log every poll.
				if time.Since(lastEventsErr) > 2*time.Second {
					log.Printf("activator: %s: cgroup.events: %v", p.rt.Host, eerr)
					lastEventsErr = time.Now()
				}
				time.Sleep(poll)
				continue
			}
			if !exists || !populated {
				if terminal {
					rec, ok := p.readRecord()
					if ok && rec.Code == "" {
						rec = b.unitMainExitOf(p, rec)
					}
					if p.rt.IsSidecar() {
						p.workerExit, p.workerExitOK = rec, ok
					}
					if p.worker != "" {
						// A worker's end is the supervisor's to tell (W1b):
						// the record is kept for it, never worded here.
						p.workerExit, p.workerExitOK = rec, ok
					} else {
						line := p.exitLine(rec, ok)
						emitEvent(b.Logs, p.rt, exitLevel(rec, ok), line)
					}
					// The record is single-use (design §6.5): consumed
					// exactly once into the member-facing line above, then
					// cleared so it can never be misread as evidence for a
					// LATER invocation of this same role (prepare only
					// clears records left over from EARLIER invocations;
					// this one is this invocation's own to remove).
					p.removeRecord()
				} else if p.worker == "" {
					emitEvent(b.Logs, p.rt, "warn", "instance exited (status unknown: restarted outside the activator)")
				}
				if p.role == instancectl.RoleRun && p.worker == "" && !p.stopRequested.Load() {
					b.stoppedOutside.Store(p.rt.Host, true)
				}
				p.finaliseGen()
				p.exited.Store(true)
				// Stop closes the listeners when it observes done; a crash
				// nobody is stopping yet leaves them for the sweeper's
				// stand-down, which calls Stop.
				close(p.done)
				return
			}
			if time.Since(lastRemain) > 2*time.Second {
				log.Printf("activator: %s: processes remain after %s; not releasing", p.rt.Host, active)
				lastRemain = time.Now()
			}
		}
		time.Sleep(poll)
	}
}

// exitLine attributes advisory gVisor exits without guessing whether the
// application or runtime produced the status.
func (p *unitProc) exitLine(rec instancectl.ExitRecord, ok bool) string {
	line := exitLine(rec, ok)
	if _, family := p.UnitIdentity(); family == execsandbox.FamilyGVisor {
		line += " (exit status via gVisor)"
	}
	return line
}

// unitMainExitOf fills rec, an exit record with no code, from how systemd
// recorded the end of p's main process, when that is p's own invocation.
// On systemd 257 with PrivatePIDs a SIGKILLed unit's main process is killed
// before systemd records its exit, so ExecStopPost runs with no EXIT_CODE
// or EXIT_STATUS and SERVICE_RESULT "success" (Task 11, #366), while
// ExecMainCode and ExecMainStatus still hold it. A read that fails, names
// another invocation or recorded no exit leaves rec as it is.
func (b *ExecBackend) unitMainExitOf(p *unitProc, rec instancectl.ExitRecord) instancectl.ExitRecord {
	read := b.UnitMainExit
	if read == nil {
		read = systemctlUnitMainExit
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := read(ctx, p.unit)
	if err != nil {
		log.Printf("activator: %s: main exit of %s: %v", p.rt.Host, p.unit, err)
		return rec
	}
	if m.Invocation == "" || m.Invocation != p.invocation {
		return rec
	}
	return withMainExit(rec, m)
}

// withMainExit is rec with systemd's ExecMainCode and ExecMainStatus as its
// code and status, the words systemd gives ExecStopPost: 1 (CLD_EXITED) is
// exited with the exit code; 2 (CLD_KILLED) and 3 (CLD_DUMPED) are killed
// and dumped with the signal's name where workerSignals knows it, its
// number otherwise. A result of "success" (or none) stays "success" for an
// end systemd counts clean (cleanMainExit) and becomes systemd's own word
// for any other: exit-code, signal or core-dump, so SIGKILL's 137 is a
// failure. Any other code recorded no exit, and rec is returned as it is.
func withMainExit(rec instancectl.ExitRecord, m MainExit) instancectl.ExitRecord {
	code, status := m.Code, m.Status
	n, err := strconv.Atoi(status)
	if err != nil || n < 0 {
		return rec
	}
	var result string
	switch code {
	case "1", "exited":
		rec.Code, rec.Status, result = "exited", status, "exit-code"
	case "2", "3", "killed", "dumped":
		rec.Code, rec.Status, result = "killed", status, "signal"
		if code == "3" || code == "dumped" {
			rec.Code, result = "dumped", "core-dump"
		}
		for name, num := range workerSignals {
			if num == n {
				rec.Status = name
			}
		}
	default:
		return rec
	}
	if cleanMainExit(rec.Code, n, m.SuccessExitStatus) {
		result = "success"
	}
	if rec.Result == "" || rec.Result == "success" {
		rec.Result = result
	}
	return rec
}

// cleanMainExit is systemd's is_clean_exit for a service's main process
// (EXIT_CLEAN_DAEMON) under the unit's own SuccessExitStatus=, as
// `systemctl show` prints it (exit codes, then signal names): an exit is
// clean at 0 or at a code the policy lists; a death by signal is clean for
// HUP, INT, PIPE and TERM, systemd's own clean signals, or for a signal the
// policy names; a core dump never is. The policy is the unit's as systemd
// loaded it from the template the platform ships (internal/host/units), so
// the trampoline's 129, 130, 141 and 143 stay clean without a second list
// here.
func cleanMainExit(code string, n int, policy string) bool {
	for _, f := range strings.Fields(policy) {
		switch code {
		case "exited":
			if v, err := strconv.Atoi(f); err == nil && v == n {
				return true
			}
		case "killed":
			if num, ok := workerSignals[strings.TrimPrefix(strings.ToUpper(f), "SIG")]; ok && num == n {
				return true
			}
		}
	}
	switch code {
	case "exited":
		return n == 0
	case "killed":
		return n == workerSignals["HUP"] || n == workerSignals["INT"] || n == workerSignals["PIPE"] || n == workerSignals["TERM"]
	}
	return false
}

// exitLine words the event line from the advisory record observe already
// read once and passes to both exitLine and exitLevel, so the two can
// never disagree from reading the file twice with something changing in
// between, the same way childProc does: a non-zero status is a warn line,
// a clean exit is info, and no record is unknown. The record is
// tenant-writable text (design §6.5), so every field that reaches the line
// passes through recordToken first.
func exitLine(rec instancectl.ExitRecord, ok bool) string {
	switch {
	case !ok:
		return "instance exited (status unknown: no exit record)"
	case rec.Result == "success" || (rec.Code == "exited" && rec.Status == "0"):
		return "instance exited (exit 0)"
	case rec.Code == "killed" || rec.Code == "dumped":
		return "instance exited: signal " + recordToken(rec.Status)
	default:
		return fmt.Sprintf("instance exited: exit %s (%s)", recordToken(rec.Status), recordToken(rec.Result))
	}
}

// recordToken bounds a field of the exit record to what systemd itself
// would write: at most 32 bytes of [A-Za-z0-9_-]. Anything else becomes
// "?" so a tenant cannot put arbitrary text or control characters into
// the platform's event stream.
func recordToken(s string) string {
	if len(s) == 0 || len(s) > 32 {
		return "?"
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "?"
		}
	}
	return s
}

// exitLevel is exitLine's companion, from the same read (see exitLine).
func exitLevel(rec instancectl.ExitRecord, ok bool) string {
	if ok && (rec.Result == "success" || (rec.Code == "exited" && rec.Status == "0")) {
		return "info"
	}
	return "warn"
}

func (p *unitProc) recordName() string {
	if p.worker != "" {
		return instancectl.WorkerExitRecordName(p.worker, p.invocation)
	}
	if p.gen == 0 {
		return instancectl.ExitRecordName(p.role, p.invocation)
	}
	return instancectl.GenExitRecordName(p.gen, p.invocation)
}

func (p *unitProc) readRecord() (instancectl.ExitRecord, bool) {
	raw, err := instancefs.ReadBeneathLimit(p.runDir, p.recordName(), 4096)
	if err != nil {
		return instancectl.ExitRecord{}, false
	}
	var rec instancectl.ExitRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return instancectl.ExitRecord{}, false
	}
	return rec, true
}

// removeRecord deletes this invocation's own advisory exit record (design
// §6.5) after observe has consumed it into the member-facing event line.
// Best-effort: a record that is already gone, or a filesystem that refuses
// the remove, leaves nothing worse than what prepare's own stale-record
// sweep would have cleared on the NEXT invocation anyway.
func (p *unitProc) removeRecord() {
	_ = os.Remove(filepath.Join(p.runDir, p.recordName()))
}

// removeLaunch deletes a generation's launch file once the generation is
// proven gone. Generation numbers are never reused, so nothing else would.
// The original templates' launch file is rewritten by every start and is
// left alone, and so is a worker's: the Service removes a worker's files
// only once RootfsWorkerGone proved it gone (removeRootfsWorkerFiles).
// os.Remove never follows the final component.
func (p *unitProc) removeLaunch() {
	if p.gen != 0 && p.dataDir != "" {
		_ = os.Remove(filepath.Join(p.dataDir, instancectl.GenLaunchFileName(p.gen)))
	}
}

// cgroupRoot is CgroupRoot with the nil default applied.
func (b *ExecBackend) cgroupRoot() string {
	if b.CgroupRoot != "" {
		return b.CgroupRoot
	}
	return "/sys/fs/cgroup"
}

// Crashed preserves native worker supervision after a proven unit exit.
func (p *unitProc) Crashed() bool {
	if !p.rt.IsSidecar() || p.stopRequested.Load() || !p.Exited() {
		return false
	}
	<-p.done
	code, known := workerExitStatus(p)
	return known && code != 0
}

func (p *unitProc) UnitIdentity() (string, execsandbox.Family) {
	family, _ := instancectl.UnitFamily(p.unit)
	return p.unit, family
}
