package host

import (
	"context"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The nightly restore drill's two inputs from the agent (member backups
// slice 2a, P-9, P2-9). The drill (carlos ops hibernate-verify) publishes
// under the box's lease reference, which only the agent knows, and on a
// group box tests, of its HA hosts, only those this box is assigned (its
// non-HA hosts are its own to test). The agent writes
// both under <data>/monitor/ (boxself), as user carlos, the user the
// drill's unit runs as.

// verifyAssignEvery is how often a group box recomputes its assignment.
const verifyAssignEvery = 5 * time.Minute

// dutyViewFunc is a host's serving evidence as the HA duties read it.
type dutyViewFunc = func(registry.Route) boxchoice.WakeSnapshot

// dutyView is the one view of a host's serving boxes this agent judges
// HA duties and drill assignments by: a sidecar's projection by its
// placement (a sidecar the lifetime index doesn't know is denied here),
// DutySnapshot for any other route.
func dutyView(e *edge.Edge, lifetimes *provision.LifetimeIndex) dutyViewFunc {
	return func(rt registry.Route) boxchoice.WakeSnapshot {
		if rt.IsSidecar() {
			entry, ok := lifetimes.Lookup(rt.Host)
			if !ok {
				return boxchoice.WakeSnapshot{LocalDenied: true}
			}
			return e.SidecarDutySnapshot(rt, entry.SidecarPlacement)
		}
		return e.DutySnapshot(rt)
	}
}

// armDutyView hands view to the HA duties (set, nil when the activator
// runs no duties) and, on a group box, to the drill assignment (assign):
// one value, so the two never judge a host's serving boxes differently.
func armDutyView(view dutyViewFunc, set func(dutyViewFunc), group bool, assign func(dutyViewFunc)) {
	if set != nil {
		set(view)
	}
	if group {
		assign(view)
	}
}

// computeAssignment is the box that drills each HA route's host: the HRW
// winner over the references of the host's serving boxes, the same
// evidence and hash the HA duties use when a host has no lock. A route
// whose view is not usable or names no serving box is Unknown.
func computeAssignment(routes []registry.Route, view dutyViewFunc, now time.Time) boxself.Assignment {
	a := boxself.Assignment{At: now.UTC(), Hosts: map[string]string{}}
	for _, rt := range routes {
		if !rt.HA {
			continue
		}
		s := view(rt)
		refs := make([]string, 0, len(s.Serving))
		for _, c := range s.Serving {
			refs = append(refs, c.BoxID)
		}
		winner, ok := boxchoice.HRW(rt.Host, refs)
		if !s.Usable || !ok {
			a.Unknown = append(a.Unknown, rt.Host)
			continue
		}
		a.Hosts[rt.Host] = winner
	}
	slices.Sort(a.Unknown)
	a.Unknown = slices.Compact(a.Unknown)
	return a
}

// verifyAssignLoop writes the assignment now and every verifyAssignEvery
// until ctx ends; a root-run agent returns at once, writing nothing.
func verifyAssignLoop(ctx context.Context, list func() ([]registry.Route, error), view dutyViewFunc, dataDir string, logf func(string, ...any)) {
	// A root-run agent writes nothing under <data>/monitor (ls284).
	if !drillRecordsArmed(agentEuid()) {
		logf("agent: drill assignment: runs as root, so no assignment is written")
		return
	}
	t := time.NewTicker(verifyAssignEvery)
	defer t.Stop()
	runVerifyAssign(ctx, list, view, dataDir, t.C, time.Now, logf)
}

// runVerifyAssign is verifyAssignLoop on a given tick. A failed listing
// or write is logged and leaves the last assignment in place.
func runVerifyAssign(ctx context.Context, list func() ([]registry.Route, error), view dutyViewFunc, dataDir string, tick <-chan time.Time, now func() time.Time, logf func(string, ...any)) {
	for {
		if routes, err := list(); err != nil {
			logf("agent: drill assignment: list routes: %v", err)
		} else if err := boxself.WriteAssignment(dataDir, computeAssignment(routes, view, now())); err != nil {
			logf("agent: drill assignment: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}
