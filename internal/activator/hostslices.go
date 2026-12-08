package activator

import (
	"fmt"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// hostSlices is every slice of host's copy physically present: its own
// and each capped worker's (instancectl.HostSlices), whatever the
// process-size setting says now. A cleared setting does not stop a
// running worker until its next start.
func (b *ExecBackend) hostSlices(host string) ([]string, error) {
	if b.HostSlices != nil {
		return b.HostSlices(host)
	}
	return instancectl.HostSlices(b.cgroupRoot(), host)
}

// hostSlicesEvents is the host-empty proofs' one read (spec §6.5): the
// cgroup.events of every slice of rt's copy. exists if any slice exists,
// populated if any is. The first error wins and reads as populated, the
// listing's included: a tree that cannot be listed or read is never an
// empty one. An absent parent slice is no slices at all, so empty.
//
// HA release, replica retirement and pool withdrawal grant on this, so a
// copy whose web has stopped is not empty while a capped worker still
// runs in its own slice (spec §4, anti-goal 2).
//
// The fence. The slices are listed once, so the answer holds only if no
// slice of the copy can appear after the listing. Only root makes one,
// and only for a start this agent asked for, so the callers read the
// tree after the agent can ask for none and has joined any it asked for:
//
//   - A worker start is admitted under a.mu right before root is asked,
//     and only for an awake, owned, unfenced entry (workerGateLocked). A
//     stop, a fence or a retired route makes the entry stopping in that
//     same lock (beginStopLocked), so no start is admitted after it.
//   - A start admitted before it holds starting and startDone until root
//     has answered. The entry's stop waits for startDone and then proves
//     the worker gone by name (stopRootfsWorkersWhere); root's stop of a
//     unit whose start it still holds refuses, and the worker stays a
//     stray. finishStop and releasable keep the entry, the replica and
//     the lease while a worker runs, is starting or is a stray
//     (rootfsWorkersLiveLocked, rootfsWorkersGone).
//   - So HA release reads the tree in releaseHAClean, which finishStop
//     reaches only after that; replica retirement and the offline move
//     read it only once Service.Quiesced says the entry is gone; pool
//     withdrawal only once its proof finds no entry.
//   - With no entry at all (same-box recovery, a withdrawal after a
//     restart), the caller needs StartupSwept: the starts were a previous
//     agent process's, which this one cannot join. Root accounts for
//     them: its sweep does not succeed while it is serving a start, or
//     was when the sweep began, or while any unit lock is held
//     (instancectl's sweepUnsettled). The agent marks nothing swept on a
//     failed sweep and sweeps again, so StartupSwept is true only after a
//     sweep that met no start it could not account for.
//
// This is the fence the copy's own slice has always needed: a run unit
// started after the read would be missed in the same way. It is tested
// in hostslices_fence_test.go, one test per grant, with a worker start
// admitted and parked inside root. A new caller must be behind it too.
func (b *ExecBackend) hostSlicesEvents(rt registry.Route) (exists, populated bool, err error) {
	all, err := b.hostSlices(rt.Host)
	if err != nil {
		return true, true, fmt.Errorf("%s: could not list its slices: %w", rt.Host, err) // PZ-R23
	}
	events := b.CgroupEvents
	if events == nil {
		events = cgroupEventsUnder(b.cgroupRoot())
	}
	for _, slice := range all {
		e, p, err := events(slice, "")
		if err != nil {
			return true, true, fmt.Errorf("%s: %w", slice, err)
		}
		exists = exists || e
		populated = populated || p
	}
	return exists, populated, nil
}

// workerProcSlice is the slice a worker's handle records: the one root
// reported for a capped start (StartResponse.Slice), or the copy's when
// it reported none. Only the copy's slice and that worker's own are
// possible; anything else is not a start this agent can vouch for.
//
// The record is for the handle alone. No proof reads it: a rootfs unit's
// evidence is unitEvents, which builds both paths itself (C3).
func workerProcSlice(host, worker, reported string) (string, error) {
	copySlice, own := instancectl.SliceName(host), instancectl.WorkerSliceName(host, worker)
	switch reported {
	case "", copySlice:
		return copySlice, nil
	case own:
		return own, nil
	}
	return "", fmt.Errorf("%s: worker %s was started in %q, not the copy's slice or its own", host, worker, reported) // PZ-R31
}
