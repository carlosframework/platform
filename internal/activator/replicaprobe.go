package activator

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// ProbeCopy reads the already-serving copy. It cannot join a wake, start a
// process, acquire authority, read a bucket, or record activity.
func (a *Service) ProbeCopy(ctx context.Context, host string) (replicas.Copy, error) {
	if err := ctx.Err(); err != nil {
		return replicas.Copy{}, err
	}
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
