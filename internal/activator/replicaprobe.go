package activator

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// adoptReplicaRow moves a running copy onto its row's copy assignment
// (#511 drill 1, F4). An entry keeps the row its wake read. A copy that
// woke at copies 1 holds a row with no assignment, and raising copies
// converts that same row in place (registry.SeedReplicaAssignment): only
// its assignment columns change. Until the entry carries them, the copy
// looked like no copy of the set, so its probe and its permitted step
// refused it while it went on serving. The process is the same, so the
// entry takes the row's assignment columns, and nothing else, when the
// row is the one it woke on: the same row lifetime, shape, paths and
// placement, now a valid assignment. It starts, stops and reads nothing
// but the local registry row; any other change is left to the next wake.
func (a *Service) adoptReplicaRow(host string) {
	if a.Routes == nil {
		return
	}
	a.mu.Lock()
	e := a.entries[host]
	legacy := e != nil && !e.worker && e.gen.Stateless && e.route.FleetBoxes == "" && e.route.ReplicaIncarnation == ""
	a.mu.Unlock()
	if !legacy {
		return
	}
	now, err := a.Routes.Get(host)
	if err != nil || now == nil || now.FleetBoxes == "" || !now.ValidReplicaProjection() || !now.Stateless {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := a.entries[host]
	if cur != e || e.worker || !e.gen.Stateless || e.route.FleetBoxes != "" || e.route.ReplicaIncarnation != "" {
		return
	}
	rt := e.route
	if wakeRouteChanged(rt, *now, false) != nil || rt.Incarnation != now.Incarnation || rt.Kind != now.Kind || rt.Region != now.Region || rt.Socket != now.Socket || rt.DBPath != now.DBPath || rt.Hibernate != now.Hibernate || rt.HA != now.HA {
		return
	}
	rt.FleetBoxes, rt.Copies, rt.ReplicaRevision, rt.ReplicaIncarnation = now.FleetBoxes, now.Copies, now.ReplicaRevision, now.ReplicaIncarnation
	rt.FleetBox, rt.FleetLabel, rt.Stateless = now.FleetBox, now.FleetLabel, true
	e.route = rt
}

// ProbeCopy reads the already-serving copy. It cannot join a wake, start a
// process, acquire authority, read a bucket, or record activity.
func (a *Service) ProbeCopy(ctx context.Context, host string) (replicas.Copy, error) {
	if err := ctx.Err(); err != nil {
		return replicas.Copy{}, err
	}
	a.adoptReplicaRow(host)
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if !a.heldAdmissibleLocked(e) {
		return replicas.Copy{}, ErrHeldAsleep
	}
	rt := e.route
	if rt.FleetBoxes == "" || !rt.ValidReplicaProjection() || rt.Kind != "instance" || rt.Hibernate || rt.HA || !e.gen.Stateless || a.Routes == nil {
		return replicas.Copy{}, ErrFenced
	}
	// The registry is the reconciler's local assignment projection. Never
	// call currentWakeRoute here: its fresh record check reads the bucket.
	now, err := a.Routes.Get(host)
	if err != nil || now == nil || wakeRouteChanged(rt, *now, false) != nil || now.ReplicaIncarnation != rt.ReplicaIncarnation || now.Region != rt.Region || now.Incarnation != rt.Incarnation || !now.Stateless || now.Hibernate || now.HA {
		return replicas.Copy{}, ErrFenced
	}
	// Membership may change while this generation stays assigned. Report
	// the current revision, but never relabel a process across lifetimes.
	rt = *now
	fleet, placed := registry.FleetPlacement(rt.Region)
	coord, ok := a.Coordinator.(*CoordinationClient)
	if !placed || a.Fleet.Mode != FleetWakeCheck || a.Fleet.Fleet != fleet || !rt.ReplicaContains(a.Fleet.Label) || !ok || coord.box != a.Fleet.Label || coord.boot == "" {
		return replicas.Copy{}, ErrFenced
	}
	g := e.gen
	if g.Socket == "" || g.N == 0 || g.Build == "" || g.Digest == "" {
		return replicas.Copy{}, ErrFenced
	}
	c := replicas.Copy{Host: host, Account: rt.Account, App: rt.App, Fleet: fleet,
		Box: a.Fleet.Label, BootID: coord.boot, Incarnation: rt.ReplicaIncarnation,
		AssignmentRevision: rt.ReplicaRevision, Generation: g.N,
		Version: g.Build, Digest: g.Digest, Socket: g.Socket, State: "running", ObservedAt: time.Now()}
	for _, wk := range e.rootfsWorkers {
		if wk.gen == g.N {
			c.WorkersDeclared++
			if !wk.starting && wk.proc != nil && !wk.startFailed && !workerEnded(wk.proc) {
				c.WorkersRunning++
			}
		}
	}
	if e.sidecarWanted {
		c.WorkersDeclared++
		if e.sidecarGen == g.N && e.sidecar != nil && !e.sidecar.Exited() {
			c.WorkersRunning++
		}
	}
	return c, nil
}
