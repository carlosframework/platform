package activator

// Process sizes, the agent's half (#1743, spec §6.3): a worker whose row
// names a size for it is started in a slice of its own, at that size, when
// root says it can do that; otherwise it starts in the copy's slice as
// before, and the copy reports it shared (WorkerShared), never silently.

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// processSizeState is an actEntry's view of the process_sizes column
// (#1743, spec §6.2), embedded in it and, like the web size fields beside
// it, written under a.mu. processSizesSeen is the column this entry last
// acted on: the wake's row (set with sizeSeen), then each pass's.
// pendingProcessSizes, when pendingProcessSizesSet, is the column the
// size pass last read: what the next start of a worker of this entry
// reads its size from (workerRouteLocked), so an awake copy takes a
// changed, added or cleared size at that worker's next start (a
// handover, a crash restart) with no wake between. As for pendingSize
// it never changes e.route, and it makes no root call: a worker's size
// is set by its own start.
//
// A size is a grant of the signed policy, so it is read with that
// policy's expiry (Review C round 1): policyExpirySeen and
// pendingPolicyExpiresAt are the policy_expires_at column beside
// processSizesSeen and pendingProcessSizes, taken from the same row.
// A re-sign that leaves the column as it was still moves the expiry,
// and the pass records it; a worker start past it starts shared
// (workerSizingFor), whether or not reconcile has cleared the column.
type processSizeState struct {
	processSizesSeen       string
	policyExpirySeen       string
	pendingProcessSizes    string
	pendingPolicyExpiresAt string
	pendingProcessSizesSet bool
}

// workerSizing is what one worker launch decided about the worker's
// process size. The zero value is the shared shape: the copy's slice, at
// its generation's tier, with nothing new asked of root.
type workerSizing struct {
	// size is the worker's fleet size and wc the channel that carries it,
	// when capped: root is asked for the worker's own slice.
	size   cgroup.Size
	wc     WorkerSliceControl
	capped bool
}

// workerSizingFor decides one launch of worker name of rt, in this order:
//
//   - the row names no size for it (or the column is not a process_sizes
//     column): the shared shape, and root is asked nothing new, so a copy
//     with no process size starts its workers exactly as before;
//   - the signed policy the size was granted by is not in force now
//     (policyInForce; Review C round 1): shared, said in one line, as for
//     a row with no size. Reconcile clears the column when it sees the
//     expiry, but a worker can start before its next pass, so the grant
//     is checked where it is used;
//   - the size is not a fleet size this box knows (the column is the
//     agent's converge of a signed policy and the registry checks only its
//     shape, so it is checked here): shared, said in one line;
//   - root does not advertise worker slices (RootfsWorkerSlices; a channel
//     without the verb has none): shared, said in one line. This is the
//     newer agent beside an older root, which would refuse or ignore the
//     size (spec §6.8);
//   - otherwise capped.
//
// The name needs no check against the release: it is the launch's own, a
// worker the generation declares (registerRootfsWorkers), and the column
// is only looked up by it. A capability that cannot be read is an error,
// not a fallback: the launch is refused before anything is written and
// the supervisor asks again, so a worker never runs without its cap
// because one read failed.
func (b *ExecBackend) workerSizingFor(ctx context.Context, rt registry.Route, name string) (workerSizing, error) {
	sizeName, ok := rt.ProcessSize(name)
	if !ok {
		if rt.ProcessSizes != "" && registry.ParseProcessSizes(rt.ProcessSizes) == nil {
			log.Printf("activator: %s: worker %s: process sizes %q do not parse; starting it shared in the copy's slice", rt.Host, name, rt.ProcessSizes) // PZ-R34
		}
		return workerSizing{}, nil
	}
	now := time.Now
	if b.now != nil {
		now = b.now
	}
	if inForce, why := policyInForce(rt, now()); !inForce {
		log.Printf("activator: %s: worker %s: process size %s is not in force: %s; starting it uncapped in the copy's slice", rt.Host, name, sizeName, why) // PZ-R46
		return workerSizing{}, nil
	}
	size, known := cgroup.SizeByName(sizeName)
	if !known || !cgroup.FleetSize(sizeName) {
		log.Printf("activator: %s: worker %s: process size %q is not a fleet size known to this box; starting it shared in the copy's slice", rt.Host, name, sizeName) // PZ-R35
		return workerSizing{}, nil
	}
	wc, has := b.Control.(WorkerSliceControl)
	if has {
		var err error
		if has, err = wc.RootfsWorkerSlices(ctx); err != nil {
			return workerSizing{}, fmt.Errorf("%s: worker %s: whether instance control starts a worker in its own slice: %w", rt.Host, name, err) // PZ-R36
		}
	}
	if !has {
		log.Printf("activator: %s: worker %s: instance control does not yet start a worker in its own slice; starting it shared in the copy's slice, not at %s", rt.Host, name, sizeName) // PZ-R37
		return workerSizing{}, nil
	}
	return workerSizing{size: size, wc: wc, capped: true}, nil
}

// policyInForce reports whether the signed policy rt's process sizes were
// granted by is in force at now, by the rule root applies to the egress
// allow at its point of use (internal/host/egress_source.go,
// registrySource.policyFrom): policy_expires_at must be a positive Unix
// time strictly after now. None recorded, '0', anything that is not a
// time, or an expiry reached is no grant, and why says which. The agent's
// converge writes no process size without an expiry (policyColsFor), so a
// row with sizes and no expiry is not one it wrote.
func policyInForce(rt registry.Route, now time.Time) (bool, string) {
	secs, err := strconv.ParseInt(rt.PolicyExpiresAt, 10, 64)
	if err != nil || secs <= 0 {
		return false, "no expiry recorded"
	}
	until := time.Unix(secs, 0)
	if !until.After(now) {
		return false, "the policy expired at " + until.UTC().Format(time.RFC3339)
	}
	return true, ""
}

// workerStartSlice checks the slice root reported for a worker start
// against the start that was asked: a capped start's is the worker's own
// slice, any other's is the copy's (reported as "" by a root that names
// none). A start in the other of the two is one the agent did not ask
// for, a worker capped when it should not be or uncapped when it should
// be, and a slice that is neither is no start it can vouch for
// (workerProcSlice): the caller treats both as a start that may run, and
// proves it gone.
func workerStartSlice(host, worker, reported string, capped bool) error {
	slice, err := workerProcSlice(host, worker, reported)
	if err != nil {
		return err
	}
	if own := ownWorkerSlice(slice, worker); own != capped {
		if capped {
			return fmt.Errorf("%s: worker %s was requested in its own slice and root started it in %q", host, worker, slice) // PZ-R38
		}
		return fmt.Errorf("%s: worker %s was requested in the copy's slice and root started it in %q", host, worker, slice) // PZ-R39
	}
	return nil
}

// ownWorkerSlice reports whether slice is a worker slice of worker: the
// name instancectl builds for one, parsed, never built here.
func ownWorkerSlice(slice, worker string) bool {
	_, w, ok := instancectl.ParseWorkerSliceName(slice)
	return ok && w == worker
}

// workerSliceHeld reports whether something may be running in a slice of
// rt's copy that is worker name's own, after root refused that worker's
// start. nil is nothing there: no such slice exists, or it reads empty.
//
// Root refuses, before it starts anything, a capped start whose slice is
// not empty and an uncapped start whose old slice is not (both 409, spec
// §6.3, §6.6): something is running under that name that this launch did
// not start. A capped start asked again after its answer was lost is the
// same refusal, where an uncapped one would have been answered with the
// running unit. So a refusal is "nothing ran" only while the worker's own
// slice is empty. With something in it the launch is uncertain, and the
// caller stops the worker by name and proves it gone before the name
// starts again, exactly as for a start that may have run.
//
// The slices are the ones physically present (hostSlices), whatever the
// setting says. A listing or a read that fails is held, never empty. A
// copy with no worker slice, which is every copy without a process size,
// reads one directory here on a refused start and nothing else.
func (b *ExecBackend) workerSliceHeld(rt registry.Route, name string) error {
	all, err := b.hostSlices(rt.Host)
	if err != nil {
		return fmt.Errorf("could not list the copy's slices: %w", err) // PZ-R40
	}
	events := b.CgroupEvents
	if events == nil {
		events = cgroupEventsUnder(b.cgroupRoot())
	}
	for _, slice := range all {
		if !ownWorkerSlice(slice, name) {
			continue
		}
		if _, populated, err := events(slice, ""); err != nil {
			return fmt.Errorf("%s: %w", slice, err)
		} else if populated {
			return fmt.Errorf("its own slice %s is not empty", slice) // PZ-R41
		}
	}
	return nil
}

// workerSlicer is a worker handle that kept the slice its unit was
// started in (unitProc.WorkerSlice).
type workerSlicer interface {
	WorkerSlice() string
}

// WorkerSlice is the slice root started this worker's unit in: the copy's,
// or the worker's own for a capped start. The handle's record only.
func (p *unitProc) WorkerSlice() string { return p.slice }

// WorkerShared reports whether host's worker runs shared, in the copy's
// slice, while the copy's row names a process size for it (spec §6.7,
// "no silent fallback"): root on this box starts no worker slices yet,
// the size is not one this box knows, or the size was set after the
// worker started and waits for its next start. It reads the row as the
// worker's next start will (workerRouteLocked) and the slice the running
// worker's handle recorded. A worker that is not running, or a host with
// no size for it, is not shared.
func (a *Service) WorkerShared(host, worker string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if e == nil || !e.route.Rootfs() || e.state != actAwake {
		return false
	}
	if _, named := a.workerRouteLocked(e).ProcessSize(worker); !named {
		return false
	}
	wk := e.rootfsWorkers[worker]
	if wk == nil || wk.proc == nil || wk.startFailed || workerEnded(wk.proc) {
		return false
	}
	s, ok := wk.proc.(workerSlicer)
	return !ok || !ownWorkerSlice(s.WorkerSlice(), worker)
}
