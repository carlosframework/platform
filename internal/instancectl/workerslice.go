package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
)

// A worker with a process size runs in a slice of its own (#1743, spec
// §6.3): WorkerSliceName, a sibling of its copy's slice under
// carlos-instances.slice. It inherits nothing from the copy's slice, so
// everything root sets on or derives from the copy's slice is set on the
// worker's here, before the worker starts (spec §6.4):
//
//   - its size's memory caps and CPU and IO shares, from the writer the
//     copy's slice uses (sliceTierArgs): applyWorkerSliceProperties;
//   - the copy's egress allow, identical, written and read back:
//     EgressAsserter.AssertWorkerStart.
//
// The resolver allow, the box-address deny and the edge fence are on or
// match carlos-instances.slice and reach the worker slice as its child.
// Anything root adds to the copy's slice later is added here too.

// CappedWorkerDropIn is the per-start drop-in of a rootfs worker with a
// process size: WorkerDropIn's bytes, with its one Slice= line naming the
// worker's own slice in place of the copy's. No memory lines: the size is
// the worker slice's, as the copy's tier is the copy's slice's.
func CappedWorkerDropIn(host, name string) string {
	return "# Written by carlos instance-control for one rootfs worker; removed when it stops (rootfs apps plan 2).\n" +
		"[Service]\n" + sliceMountLines(WorkerSliceName(host, name), host) + rootfsExeLines(WorkerKey(host, name), RoleWorker) +
		"StandardOutput=file:" + WorkerLogSocket(host, name) + "\n"
}

// workerSlicePopulated reports whether anything runs in worker's own
// slice. Absent is no. Unreadable is yes, so a start is never made into a
// slice that may hold a stray on a guess.
func (s *Server) workerSlicePopulated(host, worker string) bool {
	b, err := os.ReadFile(filepath.Join(s.CgroupRoot, parentSlices, WorkerSliceName(host, worker), "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	return !strings.Contains(string(b), "populated 0")
}

// applyWorkerSliceProperties writes tier onto worker's own slice in one
// call: the memory caps and the CPU and IO shares of the worker's size,
// the rows the copy's slice takes from its tier (sliceTierArgs; spec §6.4).
// It is the fleet gate's again here, as setTier's write is: nothing reaches
// systemctl for a size this box cannot run. The copy's slice is never
// written.
func (s *Server) applyWorkerSliceProperties(ctx context.Context, host, worker string, tier cgroup.Limit) error {
	if err := s.tierAllowed(tier); err != nil {
		return err
	}
	_, err := s.Systemctl(ctx, sliceTierArgs(WorkerSliceName(host, worker), tier, execsandbox.FamilySystemd)...)
	return err
}

// prepareWorkerSlice makes a capped worker's slice ready before anything of
// the start is laid out (spec §6.3, steps 1 and 2). The caller holds the
// copy's lock (EgressAsserter.LockCopy). In order:
//
//   - the slice must be empty: the handover stops the old worker first, so
//     anything in it is a stray, and the start is refused (409);
//   - its properties are set (applyWorkerSliceProperties; 502);
//   - the copy's one egress allow is asserted on it and on every other
//     slice of the copy, the copy's own first, and each is read back
//     (AssertWorkerStart; 502): the worker never starts under an allow
//     its web does not hold. The read-back is mandatory, with no
//     exception: a service with no asserter refuses too.
//
// status 0 is ready; otherwise the HTTP status and the reason. A refusal
// leaves whatever it wrote on the slice, which is empty: the next start
// writes all of it again.
func (s *Server) prepareWorkerSlice(ctx context.Context, host, worker string, tier cgroup.Limit) (status int, msg string) {
	slice := WorkerSliceName(host, worker)
	if s.workerSlicePopulated(host, worker) {
		return http.StatusConflict, fmt.Sprintf("its worker slice %s is not empty: starting requires an empty slice of its own", slice) // PZ-R1
	}
	if err := s.applyWorkerSliceProperties(ctx, host, worker, tier); err != nil {
		return http.StatusBadGateway, "set-property: " + err.Error()
	}
	if err := s.Egress.AssertWorkerStart(ctx, host, worker); err != nil {
		return http.StatusBadGateway, "egress: " + err.Error()
	}
	return 0, ""
}

// Teardown of a worker's slice (spec §6.6). `set-property --runtime` keeps
// a slice's properties under the control directory until reboot, and a
// slice's cgroup outlives its units, so a worker slice nobody runs in
// would stay listed by HostSlices and have its allow written back by every
// sweep. Root removes one when it is proven empty and one of these finds
// residue (workerSliceResidue):
//
//   - a proven stop of the worker's unit: the stop verb and the two
//     leftover sweeps (revertStoppedWorkerSlice);
//   - an uncapped start of the worker, the setting having been cleared
//     (startRootfs), before anything of the start is laid out.
//
// A start's own failure paths (abandonUnit, and rootfsPlaced through
// endMisplaced and remove) never revert. A capped start holds the copy's
// lock, which is not reentrant, for its whole duration; and whatever a
// refused or failed capped start wrote is on a slice nothing runs in,
// where it governs nothing: the next start of the worker writes all of it
// again (capped) or reverts it (uncapped), and so does the next proven
// stop.
//
// The means is systemd's own: `systemctl revert <slice>` drops the runtime
// drop-ins, `systemctl stop <slice>` removes the empty slice's cgroup.
// Nothing here writes or removes under the control directory.

// errWorkerSliceNotEmpty is the revert's refusal of a slice that holds
// something, or whose cgroup.events cannot be read.
var errWorkerSliceNotEmpty = errors.New("is not proven empty") // PZ-R2

// workerSliceResidue reports whether worker has had a slice of its own
// that is still there: the slice's runtime drop-in directory under the
// control directory, or its cgroup directory. Two looks at the file
// system and no systemctl call, so a worker that never had a slice costs
// nothing more. A look that fails for any reason but absence is residue:
// the revert then decides, on its own proof.
//
// host may be the copy's instance ID, as for the two functions below: an
// instance ID is its own instance ID (provision.InstanceID).
func (s *Server) workerSliceResidue(host, worker string) bool {
	dir := s.ControlDir
	if dir == "" {
		dir = RuntimeControlDir
	}
	slice := WorkerSliceName(host, worker)
	for _, p := range []string{filepath.Join(dir, slice+".d"), filepath.Join(s.CgroupRoot, parentSlices, slice)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// revertWorkerSliceLocked removes worker's own slice when it has residue
// and is proven empty: revert, then stop, then the asserter forgets it
// (its due file among what goes). The caller holds the copy's lock
// (EgressAsserter.LockCopy) and passes its hold of the worker's unit, so
// no start of the worker, the one thing that puts anything in this slice,
// runs meanwhile. No residue is nil at once, with no systemctl call.
//
// The slice is empty when its cgroup.events is absent or reads populated
// 0 (workerSlicePopulated, the start's own stray check): populated, or
// unreadable, is errWorkerSliceNotEmpty and nothing is called. A failed
// revert stops nothing and a failed stop forgets nothing, so the residue
// is there for the next trigger. The calls run on a context the client's
// hang-up cannot cancel: a revert is not left without its stop.
func (s *Server) revertWorkerSliceLocked(ctx context.Context, hold *rootfsUnitHold, host, worker string) error {
	unit := WorkerUnitName(host, worker)
	if !s.holdsRootfsUnit(hold, unit) {
		return errRootfsUnitNotHeld(unit)
	}
	if !s.workerSliceResidue(host, worker) {
		return nil
	}
	slice := WorkerSliceName(host, worker)
	if s.workerSlicePopulated(host, worker) {
		return fmt.Errorf("slice %s %w", slice, errWorkerSliceNotEmpty)
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
	defer cancel()
	if out, err := s.Systemctl(dctx, "revert", slice); err != nil {
		return fmt.Errorf("revert %s: %s: %w", slice, strings.TrimSpace(out), err)
	}
	// A slice systemd never loaded has no cgroup to remove.
	if out, err := s.Systemctl(dctx, "stop", slice); err != nil && !strings.Contains(out+err.Error(), "not loaded") {
		return fmt.Errorf("stop %s: %s: %w", slice, strings.TrimSpace(out), err)
	}
	s.Egress.ForgetSlice(slice)
	s.logf("instance-control: %s: reverted and stopped the empty worker slice %s", host, slice) // PZ-R3
	return nil
}

// revertWorkerSlice is revertWorkerSliceLocked for a caller that does not
// hold the copy's lock: a stop, a sweep, an uncapped start. Never a capped
// start, which holds it already. With no residue it returns before the
// lock: residue appears only through a capped start of this worker, which
// the caller's hold of the unit keeps out, so the ordinary worker's stop
// and start never wait behind the copy's sweep.
func (s *Server) revertWorkerSlice(ctx context.Context, hold *rootfsUnitHold, host, worker string) error {
	if unit := WorkerUnitName(host, worker); !s.holdsRootfsUnit(hold, unit) {
		return errRootfsUnitNotHeld(unit)
	}
	if !s.workerSliceResidue(host, worker) {
		return nil
	}
	defer s.Egress.LockCopy(host)()
	return s.revertWorkerSliceLocked(ctx, hold, host, worker)
}

// revertStoppedWorkerSlice is the teardown after a proven stop of unit
// (the stop verb and both leftover sweeps), under the caller's hold of it.
// A unit that is no worker's has no slice of its own. The worker is named
// from the unit by its DECODED instance ID, as workerUnitGroups does, and
// that ID stands for the host: for a long host it is a hash that names
// none, and the slice, the unit and the copy's lock are all keyed by it.
//
// A slice left in place (not empty, or a systemctl call failed) is logged
// and no more: the unit is proven gone, which is what its stop answers,
// and the residue is found again by the worker's next start or stop.
func (s *Server) revertStoppedWorkerSlice(ctx context.Context, hold *rootfsUnitHold, unit string) {
	esc, worker, ok := ParseWorkerUnitName(unit)
	if !ok {
		return
	}
	iid, ok := Unescape(esc)
	if !ok {
		return
	}
	if err := s.revertWorkerSlice(ctx, hold, iid, worker); err != nil {
		s.logf("instance-control: %s: its worker slice was left in place: %v", unit, err) // PZ-R4
	}
}
