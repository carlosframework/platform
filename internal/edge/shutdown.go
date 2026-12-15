package edge

import (
	"context"
	"errors"
	"time"
)

func WithShutdownStarted(started func(time.Time)) RunOption {
	return func(e *Edge) { e.shutdownStarted = started }
}

func (e *Edge) beginShutdown() {
	// The copy table stops being complete: a stopping prober's empty table
	// must never read as every copy gone (ReplicaSampled). Published before
	// the shutdown signal below, so a sample taken by anyone who has seen
	// the signal is already incomplete. Lock order: e.replicaMu, then p.mu.
	e.replicaMu.Lock()
	e.replicaStopping = true
	if e.replicaProbes != nil {
		e.replicaProbes.markStopping()
	}
	e.replicaMu.Unlock()
	// Before the hooks below, so no handoff (ArmUnlessStopping) lands once
	// the shutdown has begun.
	e.handoffMu.Lock()
	if !e.stopping && e.stopped != nil {
		close(e.stopped)
	}
	e.stopping = true
	e.handoffMu.Unlock()
	if e.shutdownStarted != nil {
		e.shutdownStarted(time.Now())
	}
	e.closeTenantAdmission()
	// Last: the local holds end only once every refusal above is in
	// place (the tunnel drain among the shutdownStarted hooks), so a held
	// fleet request is refused for the hub to resend, not answered (#1388).
	e.handoffMu.Lock()
	if !e.holdsReleased {
		e.holdsReleased = true
		if p := e.holdsStop.Load(); p != nil {
			close(*p)
		}
	}
	e.handoffMu.Unlock()
}

// holdsDone is closed at the end of beginShutdown: the local dial holds
// (retryLocalDial, dialGenUntil, waitServingGen) end on it (#1388).
func (e *Edge) holdsDone() <-chan struct{} {
	if p := e.holdsStop.Load(); p != nil {
		return *p
	}
	e.handoffMu.Lock()
	defer e.handoffMu.Unlock()
	if p := e.holdsStop.Load(); p != nil {
		return *p
	}
	ch := make(chan struct{})
	if e.holdsReleased {
		close(ch)
	}
	e.holdsStop.Store(&ch)
	return ch
}

// shutdownBegun is closed once the graceful shutdown has begun
// (beginShutdown): what a wait started after serving watches so it does
// not outlive the edge's shutdown.
func (e *Edge) shutdownBegun() <-chan struct{} {
	e.handoffMu.Lock()
	defer e.handoffMu.Unlock()
	if e.stopped == nil {
		e.stopped = make(chan struct{})
		if e.stopping {
			close(e.stopped)
		}
	}
	return e.stopped
}

// errEdgeStopping is the cause a background pass's context is cancelled
// with when the edge's shutdown begins (untilStop).
var errEdgeStopping = errors.New("the edge is shutting down")

// stopKey carries a background pass's shutdown signal on its context.
type stopKey struct{}

// untilStop is parent, carrying stop (edgeStopping reads it directly) and
// also cancelled, with errEdgeStopping as its cause, once stop closes: a
// background pass started before the shutdown sees it, and a store call
// that ignored its context and returned late publishes nothing (#1734 R9,
// R16).
func untilStop(parent context.Context, stop <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.WithValue(parent, stopKey{}, stop))
	go func() {
		select {
		case <-stop:
			cancel(errEdgeStopping)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}

// edgeStopping reports whether the edge's shutdown has begun, for a pass
// whose context untilStop made: the signal itself, read now, so it is
// right even when the pass's deadline expired before the shutdown began
// and the cancellation cause therefore never changed.
func edgeStopping(ctx context.Context) bool {
	if stop, ok := ctx.Value(stopKey{}).(<-chan struct{}); ok && stopped(stop) {
		return true
	}
	return errors.Is(context.Cause(ctx), errEdgeStopping)
}

// stopped reports whether stop is closed.
func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}
