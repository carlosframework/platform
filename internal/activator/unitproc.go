package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
)

// ErrStillRunning is Stop's answer when ctx expired before termination was
// proven (design §6.3). The activator then keeps the lease and the entry
// in stopping, and the sweeper retries; the lease is never released over a
// writer that may still exist.
var ErrStillRunning = errors.New("activator: stop unproven; processes remain")

// unitProc is a nested host's Proc (design §6.3): the unit the control
// service started, the listeners the agent holds for it, and the observer
// that proves termination. Named apart from backend_unit.go's svcUnitProc,
// a whole-app tenant's own systemd unit — this one is a nested exec
// instance the activator spawns through the root instance-control channel.
type unitProc struct {
	b           *ExecBackend
	rt          registry.Route
	role        instancectl.Role
	unit, slice string
	invocation  string
	runDir      string
	ctl         *edge.ControlListener
	logs        *logListener
	exited      atomic.Bool
	done        chan struct{}
	closeOnce   atomic.Bool
}

func (b *ExecBackend) newUnitProc(rt registry.Route, role instancectl.Role, p instancePaths, inv string, ctl *edge.ControlListener, logs *logListener) *unitProc {
	up := &unitProc{b: b, rt: rt, role: role, unit: instancectl.UnitName(role, rt.Host), slice: instancectl.SliceName(rt.Host),
		invocation: inv, runDir: p.runDir, ctl: ctl, logs: logs, done: make(chan struct{})}
	go b.observe(up)
	return up
}

func (p *unitProc) Exited() bool { return p.exited.Load() }

// Stop asks the control service to stop the unit and waits for termination
// to be proven. The control listener and the log listener are closed only
// after that, preserving childProc's ordering (signal first, close the
// listener after the process is gone).
func (p *unitProc) Stop(ctx context.Context) error {
	if !p.Exited() {
		sctx, cancel := context.WithTimeout(ctx, instancectl.DeadlineControl)
		err := p.b.Control.Stop(sctx, p.rt.Host, p.role)
		cancel()
		if err != nil {
			log.Printf("activator: stop %s %s: %v", p.rt.Host, p.role, err)
		}
	}
	select {
	case <-p.done:
		p.closeListeners()
		return nil
	case <-ctx.Done():
		return ErrStillRunning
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
		if foreign && !foreignStopped {
			log.Printf("activator: %s: unit restarted outside the activator (invocation %s, ours %s); stopping it", p.rt.Host, inv, p.invocation)
			sctx, scancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
			if err := b.Control.Stop(sctx, p.rt.Host, p.role); err != nil {
				log.Printf("activator: %s: stop foreign invocation: %v", p.rt.Host, err)
			}
			scancel()
			foreignStopped = true
		}
		if terminal || (foreign && foreignStopped) {
			exists, populated, eerr := events(p.slice, p.unit)
			if eerr != nil {
				log.Printf("activator: %s: cgroup.events: %v", p.rt.Host, eerr)
			}
			if !exists || !populated {
				if terminal {
					emitEvent(b.Logs, p.rt, exitLevel(p), exitLine(p))
				} else {
					emitEvent(b.Logs, p.rt, "warn", "instance exited (status unknown: restarted outside the activator)")
				}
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

// exitLine reads the advisory record for this invocation and words the
// event line as childProc does: a non-zero status is a warn line, a clean
// exit is info, and no record is unknown. The record is tenant-writable
// text (design §6.5, final review of plan 2), so every field that reaches
// the line passes through recordToken first.
func exitLine(p *unitProc) string {
	rec, ok := p.readRecord()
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

func exitLevel(p *unitProc) string {
	if rec, ok := p.readRecord(); ok && (rec.Result == "success" || (rec.Code == "exited" && rec.Status == "0")) {
		return "info"
	}
	return "warn"
}

func (p *unitProc) readRecord() (instancectl.ExitRecord, bool) {
	raw, err := instancefs.ReadBeneathLimit(p.runDir, instancectl.ExitRecordName(p.role, p.invocation), 4096)
	if err != nil {
		return instancectl.ExitRecord{}, false
	}
	var rec instancectl.ExitRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return instancectl.ExitRecord{}, false
	}
	return rec, true
}

// cgroupRoot is CgroupRoot with the nil default applied.
func (b *ExecBackend) cgroupRoot() string {
	if b.CgroupRoot != "" {
		return b.CgroupRoot
	}
	return "/sys/fs/cgroup"
}
