package host

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type demoClaimActivator interface {
	FenceAndStopAs(context.Context, string, uint64, string) (*activator.StopEvidence, error)
	Quiesced(string) bool
	StopUncertain(string) bool
	LiftFenceAs(string, uint64, string) bool
}

// Root supplies a streamed snapshot from its isolated worker. Closing
// Body must reap the worker and remove its private scratch, including on error.
type demoClaimSnapshot struct {
	Body   io.ReadCloser
	Bytes  int64
	SHA256 string
}

// Flip only when the root snapshot door, isolation and slot budget are wired.
const demoClaimSnapshotWired = true

func (w *demoWorker) demoClaimCapability() string {
	if demoClaimSnapshotWired && w.claimActivator != nil && w.claimFreeze != nil && w.claimSnapshot != nil && w.buildReady().ClaimCapability == democlaim.Capability {
		return democlaim.Capability
	}
	return ""
}

func claimTrafficID(work democlaim.Work) demo.TrafficIdentity {
	return demo.TrafficIdentity{ID: work.Demo.ID, Lifetime: work.Demo.Lifetime, Host: work.Demo.Host}
}

func (w *demoWorker) claimRoute(work democlaim.Work) (*registry.Route, error) {
	rt, err := w.reg.Get(work.Demo.Host)
	if err != nil {
		return nil, err
	}
	if rt == nil || !rt.Provisioned || rt.DemoID != work.Demo.ID || rt.DemoHost != work.Demo.Host || rt.DemoLifetime != work.Demo.Lifetime || rt.DemoExpiresAt != work.Demo.ExpiresAt || rt.Account != work.Account || rt.App != work.App || rt.FleetBox != work.Box || rt.Region != "fleet/"+work.Fleet {
		return nil, democlaim.ErrWork
	}
	return rt, nil
}

func (w *demoWorker) claimRecord(ctx context.Context, work democlaim.Work) error {
	rec, err := provision.GetRecord(ctx, w.store, work.Account, work.App, work.Demo.Host)
	if err != nil {
		return err
	}
	if rec.Demo == nil || *rec.Demo != work.Demo || rec.FleetBox != work.Box || rec.Region != "fleet/"+work.Fleet {
		return democlaim.ErrWork
	}
	if work.Action == "abort" {
		// Task 5 clears the record only after proving destination rollback.
		// Reconcile must not reinstall this hold after the local release.
		if rec.DemoClaim != nil {
			return democlaim.ErrWork
		}
	} else if rec.DemoClaim == nil || rec.DemoClaim.ID != work.ID || rec.DemoClaim.Generation != work.Generation {
		return democlaim.ErrWork
	}
	return nil
}

// Set the in-memory gate while holding the edge's dispatch/write gate, then
// cancel active responses. This never retires an assignment or resets counters.
func (w *demoWorker) setDemoClaimServing(id demo.TrafficIdentity, op string) {
	w.serving.mu.Lock()
	if w.serving.claimHeld == nil {
		w.serving.claimHeld = map[demo.TrafficIdentity]string{}
	}
	w.serving.claimHeld[id] = op
	w.serving.mu.Unlock()
	if w.serving.cancel != nil {
		w.serving.cancel(id)
	}
}

func (w *demoWorker) holdDemoClaim(ctx context.Context, work democlaim.Work) error {
	var result error
	provision.WithHostHoldLock(work.Demo.Host, func() {
		if result = w.claimRecord(ctx, work); result != nil {
			return
		}
		w.demoServingGate().Lock()
		defer w.demoServingGate().Unlock()
		rt, err := w.claimRoute(work)
		if err != nil {
			result = err
			return
		}
		op := "demo-claim/" + work.ID
		if rt.HoldOp != op {
			if rt.HoldOp != "" || registry.IsHold(rt.Status) {
				result = democlaim.ErrWork
				return
			}
			held, err := w.reg.SetHoldIf(rt.Host, "moving", op, "")
			if err != nil {
				result = err
				return
			}
			if !held {
				result = democlaim.ErrWork
				return
			}
		} else if rt.Status != "moving" {
			result = democlaim.ErrWork
			return
		}
		w.setDemoClaimServing(claimTrafficID(work), op)
	})
	return result
}

// The persistent registry hold precedes every fence/stop and has no timeout.
// Current authenticated pickup and the source record are required on every
// replay. No operation journal can substitute for that console decision.
func (w *demoWorker) claimDemo(ctx context.Context, wire []byte) error {
	w.claimMu.Lock()
	defer w.claimMu.Unlock()
	work, err := democlaim.VerifyWork(w.pub, wire, time.Now())
	if err != nil {
		return err
	}
	if w.reg == nil || w.store == nil || w.claimActivator == nil || w.claimFreeze == nil || work.Box != w.box || w.cfg.ValidateBinding(work.Demo, work.Account, work.App, work.Demo.Host, work.Demo.Lifetime, work.Fleet) != nil {
		return democlaim.ErrWork
	}
	ctx, cancel := context.WithDeadline(ctx, work.Deadline)
	defer cancel()
	if _, err = w.pickupDemoClaimHTTP(ctx, work); err != nil {
		return err
	}
	if work.Action == "abort" {
		return w.abortDemoClaim(ctx, work)
	}
	if err = w.holdDemoClaim(ctx, work); err != nil {
		return err
	}
	stopCtx, stop := context.WithTimeout(ctx, 30*time.Second)
	_, err = w.claimActivator.FenceAndStopAs(stopCtx, work.Demo.Host, work.Generation, "demo-claim/"+work.ID)
	// After agent restart no stop history exists. Root still has to prove
	// every cgroup empty; uncertainty from a known failed stop never passes.
	if err != nil && !(errors.Is(err, activator.ErrStopUnproven) && !w.claimActivator.StopUncertain(work.Demo.Host)) {
		stop()
		return err
	}
	err = w.claimFreeze(stopCtx, work.Demo, work.ID)
	stop()
	if err != nil {
		return err
	}
	if !w.claimActivator.Quiesced(work.Demo.Host) || w.claimActivator.StopUncertain(work.Demo.Host) {
		return democlaim.ErrWork
	}
	if err = w.checkDemoClaimHeld(ctx, work); err != nil {
		return err
	}
	if work.Action == "export" {
		if w.claimSnapshot == nil {
			return democlaim.ErrWork
		}
		exportCtx, done := context.WithTimeout(ctx, democlaim.SnapshotWindow)
		defer done()
		rt, err := w.claimRoute(work)
		if err != nil {
			return err
		}
		snapshot, err := w.claimSnapshot(exportCtx, work, *rt)
		if err != nil {
			if snapshot.Body != nil {
				_ = snapshot.Body.Close()
			}
			return err
		}
		if snapshot.Body == nil {
			return democlaim.ErrWork
		}
		if err = w.checkDemoClaimHeld(exportCtx, work); err == nil {
			err = w.uploadDemoClaimHTTP(exportCtx, work, snapshot.Body, snapshot.Bytes, snapshot.SHA256)
		}
		closeErr := snapshot.Body.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if err = w.checkDemoClaimHeld(ctx, work); err != nil {
		return err
	}
	return w.ackDemoClaimHTTP(ctx, work)
}

func (w *demoWorker) checkDemoClaimHeld(ctx context.Context, work democlaim.Work) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := w.pickupDemoClaimHTTP(ctx, work); err != nil {
		return err
	}
	if err := w.claimRecord(ctx, work); err != nil {
		return err
	}
	rt, err := w.claimRoute(work)
	if err != nil {
		return err
	}
	if rt.HoldOp != "demo-claim/"+work.ID || rt.Status != "moving" {
		return democlaim.ErrWork
	}
	w.serving.mu.Lock()
	retired := w.serving.retired[claimTrafficID(work)]
	w.serving.mu.Unlock()
	if retired || time.Now().Unix() >= work.Demo.ExpiresAt {
		return democlaim.ErrWork
	}
	return nil
}

func (w *demoWorker) abortDemoClaim(ctx context.Context, work democlaim.Work) error {
	op := "demo-claim/" + work.ID
	var result error
	provision.WithHostHoldLock(work.Demo.Host, func() {
		if result = w.claimRecord(ctx, work); result != nil {
			return
		}
		w.demoServingGate().Lock()
		defer w.demoServingGate().Unlock()
		rt, err := w.claimRoute(work)
		if err != nil {
			result = err
			return
		}
		w.serving.mu.Lock()
		retired := w.serving.retired[claimTrafficID(work)]
		w.serving.mu.Unlock()
		if retired || time.Now().Unix() >= work.Demo.ExpiresAt || (rt.HoldOp != "" && rt.HoldOp != op) {
			result = democlaim.ErrWork
			return
		}
		// A retry after the durable release can acknowledge without taking a
		// new fence. A hold still present must be this operation's own.
		if rt.HoldOp == op {
			if rt.Status != "moving" {
				result = democlaim.ErrWork
				return
			}
			_, err = w.claimActivator.FenceAndStopAs(ctx, rt.Host, work.Generation, op)
			if err != nil && !(errors.Is(err, activator.ErrStopUnproven) && !w.claimActivator.StopUncertain(rt.Host)) {
				result = err
				return
			}
			if !w.claimActivator.Quiesced(rt.Host) || w.claimActivator.StopUncertain(rt.Host) {
				result = democlaim.ErrWork
				return
			}
			if ctx.Err() != nil || time.Now().Unix() >= work.Demo.ExpiresAt {
				result = democlaim.ErrWork
				return
			}
			if !w.claimActivator.LiftFenceAs(rt.Host, work.Generation, op) {
				result = democlaim.ErrWork
				return
			}
			released, err := w.reg.ReleaseHold(rt.Host, op)
			if err != nil {
				result = err
				return
			}
			if !released {
				result = democlaim.ErrWork
				return
			}
		} else if registry.IsHold(rt.Status) {
			result = democlaim.ErrWork
			return
		}
		w.serving.mu.Lock()
		if w.serving.claimHeld[claimTrafficID(work)] == op {
			delete(w.serving.claimHeld, claimTrafficID(work))
		}
		w.serving.mu.Unlock()
	})
	if result != nil {
		return result
	}
	return w.ackDemoClaimHTTP(ctx, work)
}

// Restore only persisted local holds before stream serving starts. Console
// record holds arrive through the existing reconcile scan, including held
// mints. Idle claim support performs no additional object-store reads.
func (w *demoWorker) restoreDemoClaimHolds(ctx context.Context) error {
	if w.reg == nil {
		return democlaim.ErrWork
	}
	routes, err := w.reg.List()
	if err != nil {
		return err
	}
	for _, rt := range routes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !rt.IsDemo() || !strings.HasPrefix(rt.HoldOp, "demo-claim/") {
			continue
		}
		d := demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}
		if rt.Status != "moving" || !demobuild.ValidJobID(strings.TrimPrefix(rt.HoldOp, "demo-claim/")) || rt.FleetBox != w.box || rt.Region != "fleet/"+w.cfg.Fleet || w.cfg.ValidateBinding(d, rt.Account, rt.App, rt.Host, rt.DemoLifetime, w.cfg.Fleet) != nil {
			return democlaim.ErrWork
		}
		id := demo.TrafficIdentity{ID: rt.DemoID, Lifetime: rt.DemoLifetime, Host: rt.Host}
		w.demoServingGate().Lock()
		w.setDemoClaimServing(id, rt.HoldOp)
		w.demoServingGate().Unlock()
	}
	return nil
}
