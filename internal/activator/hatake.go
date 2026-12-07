package activator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// The take request's receiver, the activator's half (region HA spec §25.7;
// the edge's half is internal/edge/hatake.go). A draining box has released
// a host as a release marker and asks this box to acquire and wake it.
//
// The take is a forwarded wake without a visitor. It runs this box's own
// checks, then the ordinary wake (begin), whose acquire is the HA acquire
// and so hafresh.DecideAcquire (I1). Nothing here reads or writes the lock
// itself, and nothing the request carries is an input to the acquire: the
// marker generation it names is reported, never trusted. A lock in any
// state other than that marker gets the normal acquire decision. The wake
// never forwards, and its wait is bounded by wakeWaitBound (takeWake).

var _ edge.HATaker = (*Service)(nil)

// takeBackend is the backend's half of a take: the host's lifetime, from
// the one HA classification (isHA), and the generation its last HA acquire
// wrote. The exec backend has it; a backend without it takes nothing.
type takeBackend interface {
	haTakeLifetime(ctx context.Context, rt registry.Route) (lifetime string, ha bool, err error)
	haAcquiredGeneration(host string) (int64, bool)
}

func takeBackendFor(b Backend, rt registry.Route) takeBackend {
	switch b := b.(type) {
	case *SplitBackend:
		return takeBackendFor(b.pick(rt), rt)
	case takeBackend:
		return b
	}
	return nil
}

func (b *ExecBackend) haTakeLifetime(ctx context.Context, rt registry.Route) (string, bool, error) {
	e, ha, err := b.isHA(ctx, rt)
	return e.ID, ha, err
}

// haAcquiredGeneration is the generation host's last HA acquire wrote: one
// past the lock it classified, or 1 over an absent lock (the lease
// package's classifyAndTake). Renewals keep it.
func (b *ExecBackend) haAcquiredGeneration(host string) (int64, bool) {
	w, ok := b.haAcquired(host)
	if !ok {
		return 0, false
	}
	if w.view.Absent {
		return 1, true
	}
	return w.view.Lock.Generation + 1, true
}

// haGenerationsHeld is whether host's last HA acquire holds a
// storage-generations lock (#1767: the drain asks only boxes that take
// them).
func (b *ExecBackend) haGenerationsHeld(host string) bool {
	w, ok := b.haAcquired(host)
	return ok && w.held != nil && w.held.GenName() != ""
}

// TakeHost is the receiver's take of rt (edge.HATaker). It refuses, before
// any lock request, unless this box serves rt's pool, is admitted (an
// admission exemption does not count), is not draining, and classifies rt
// as HA (isHA, the one classification) with the lifetime the take names:
// a host only marked HA, with no lifetime, has no valid record. Then it
// wakes rt (takeWake: as a request wakes an instance, or as the sweep
// wakes a worker), without counting activity, and answers the owner the
// acquire read or wrote: this box at the generation it wrote, another box
// that holds the lease at the generation the acquire read, or none with
// the reason.
func (a *Service) TakeHost(ctx context.Context, rt registry.Route, lifetime string, markerGen int64) edge.TakeAnswer {
	tb := takeBackendFor(a.backend, rt)
	self, _ := boxSelfRef(a.backend)
	switch {
	case tb == nil || self == "":
		return edge.TakeAnswer{Refused: edge.TakeRefusedNoRoute}
	case !a.LocalEligible(rt):
		return edge.TakeAnswer{Refused: edge.TakeRefusedPool}
	case !a.TenantAdmitted():
		return edge.TakeAnswer{Refused: edge.TakeRefusedAdmission}
	case a.IsDraining():
		return edge.TakeAnswer{Refused: edge.TakeRefusedDraining}
	}
	got, ha, err := tb.haTakeLifetime(ctx, rt)
	if err != nil || !ha || got == "" || got != lifetime {
		return edge.TakeAnswer{Refused: edge.TakeRefusedRecord}
	}
	err = a.takeWake(ctx, rt)
	if err == nil {
		gen, ok := tb.haAcquiredGeneration(rt.Host)
		if !ok {
			return edge.TakeAnswer{Reason: "the host is awake here without an HA lease"}
		}
		return edge.TakeAnswer{Holder: self, Gen: gen}
	}
	var held *errLeaseHeld
	if errors.As(err, &held) {
		if o, ok := hafresh.ParseOwner(held.holder); ok && o.HA && o.Ref != "" && o.Ref != self {
			return edge.TakeAnswer{Holder: o.Ref, Gen: held.gen}
		}
	}
	// #1767: the acquire refused a generations lock on a box that takes
	// none, before writing anything: the draining box asks the next one.
	var refusedLock *errLeaseRefused
	if errors.As(err, &refusedLock) && strings.HasPrefix(refusedLock.reason, hafresh.ReasonGenerationsIneligible) {
		return edge.TakeAnswer{Refused: edge.TakeRefusedGenerations}
	}
	// A wait that reached its bound is said so on the wire: the wake runs
	// on, detached, and the drain re-reads the lock once (Astra B1.1).
	timedOut := errors.Is(err, errWakeTimeout) || errors.Is(err, context.DeadlineExceeded)
	return edge.TakeAnswer{Reason: fmt.Sprintf("the wake failed (marker generation %d): %v", markerGen, err), WakeTimeout: timedOut}
}

// takeWake is the take's wake of rt: the ordinary request wake (begin,
// with no activity stamp and no request) for an instance, or the worker
// wake for an always-on worker (a sidecar row), as the sweep starts one.
// Its wait has its own wakeWaitBound, which a first wake's extension
// (awaitWake) cannot lengthen: the bound is a context, and the extension
// only resets begin's timer. The wake itself runs detached and is not
// cancelled. A wait that reaches the bound is errWakeTimeout.
func (a *Service) takeWake(ctx context.Context, rt registry.Route) error {
	wctx, cancel := context.WithTimeout(ctx, wakeWaitBound)
	defer cancel()
	var err error
	if rt.IsSidecar() {
		err = a.wakeWorker(wctx, rt)
	} else {
		var release func()
		if release, err = a.begin(wctx, rt, false, nil); err == nil {
			release()
		}
	}
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		err = errWakeTimeout
	}
	return err
}
