package edge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// localDialHold is how long a request waits for a local upstream that is
// restarting: the unix-socket redial window (it exceeds a deploy's
// socket-absent gap), now shared by loopback TCP routes.
const localDialHold = 13 * time.Second

// localHoldCap bounds the whole hold of a probed route with a local
// upstream (dial plus readmission). It equals the ordinary wake wait.
const localHoldCap = 30 * time.Second

// localHold is one Edge's hold settings. They live on the Edge, not in
// package globals, so tests that shorten them cannot see each other.
type localHold struct {
	dial, cap, probe time.Duration
	// dialer is a test seam; nil means a plain net.Dialer.
	dialer func(ctx context.Context, network, addr string) (net.Conn, error)
}

// defaultLocalHold is what New gives every Edge.
func defaultLocalHold() localHold {
	return localHold{dial: localDialHold, cap: localHoldCap, probe: probeTimeout}
}

// isLocalUpstream reports whether addr (host:port) names this box's own
// loopback: a loopback IP literal or "localhost". A refused dial there is
// a restart in progress; a refused remote box is an outage.
func isLocalUpstream(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// errHoldExpired is what retryLocalDial returns when the deadline cut an
// attempt that had not failed on its own. It wraps DeadlineExceeded so
// proxyCause files it as a timeout.
var errHoldExpired = fmt.Errorf("edge: local upstream hold expired: %w", context.DeadlineExceeded)

// cutByDeadline reports whether err is the attempt's own deadline talking:
// the attempt context had ended (cut) and err is what a dial returns when
// that ends it (a context error, or a timeout from the net or os layer).
// An unrelated error that merely lands at the deadline (a peer mismatch,
// a refused control endpoint) is not, and keeps its identity.
func cutByDeadline(cut bool, err error) bool {
	if !cut {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// errShutdownHold ends a local hold once the edge's shutdown has begun
// (#1388): nothing in this process will bring a gone socket back, so the
// request is answered now (defaultProxyError) instead of at the hold's
// deadline, which outlasted the drain's 10 s bound. It wraps the last dial
// error, so a caller that classifies that error still can.
var errShutdownHold = errors.New("edge: the edge is shutting down; the local upstream will not come back in this process")

type shutdownHoldError struct{ last error }

func (e *shutdownHoldError) Error() string   { return errShutdownHold.Error() + ": " + e.last.Error() }
func (e *shutdownHoldError) Unwrap() []error { return []error{errShutdownHold, e.last} }

// requestStopKey carries the local holds' shutdown signal (holdsDone) on a
// request's context, set by ServeHTTP. Unlike untilStop's it never cancels
// the request: an accepted request is still served if it can be.
type requestStopKey struct{}

type requestStopValue struct {
	stop <-chan struct{}
	// waiting, when set (tests), is called once when a hold first waits.
	waiting func()
	// retrying, when set (tests), is called after each wait, before the
	// stop is checked and the next attempt made.
	retrying func()
}

func withRequestStop(ctx context.Context, stop <-chan struct{}, waiting func()) context.Context {
	return context.WithValue(ctx, requestStopKey{}, requestStopValue{stop: stop, waiting: waiting})
}

// retryHook is ctx's retrying hook, or a no-op.
func retryHook(ctx context.Context) func() {
	v, _ := ctx.Value(requestStopKey{}).(requestStopValue)
	if v.retrying == nil {
		return func() {}
	}
	return v.retrying
}

// requestStop is ctx's shutdown signal; nil (never ready) without one.
func requestStop(ctx context.Context) <-chan struct{} {
	v, _ := ctx.Value(requestStopKey{}).(requestStopValue)
	return v.stop
}

// holdWaits returns the function a hold calls before each wait: it calls
// the test hook the first time only.
func holdWaits(ctx context.Context) func() {
	v, _ := ctx.Value(requestStopKey{}).(requestStopValue)
	if v.waiting == nil {
		return func() {}
	}
	var once sync.Once
	return func() { once.Do(v.waiting) }
}

// attemptUntilStop makes one dial attempt's context end when stop closes,
// if stop was still open when the attempt began: a connect that blocks
// rather than failing does not hold the shutdown to its deadline. A
// request that arrives after the shutdown began gets its attempt whole
// (a live socket still serves it). It reports whether stop ended it.
func attemptUntilStop(actx context.Context, cancel context.CancelFunc, stop <-chan struct{}) func() bool {
	var byStop atomic.Bool
	if stop != nil && !stopped(stop) {
		go func() {
			select {
			case <-stop:
				byStop.Store(true)
				cancel()
			case <-actx.Done():
			}
		}()
	}
	return byStop.Load
}

// endedByStop is whether a failed attempt is the shutdown's to answer: the
// stop cut it, and it failed the way a cut or a gone socket fails, not for
// some other reason.
func endedByStop(byStop func() bool, err error) bool {
	return byStop() && (isRetryableDialErr(err) || errors.Is(err, context.Canceled))
}

// localDialStep is the pause between attempts.
const localDialStep = 100 * time.Millisecond

// retryLocalDial calls attempt until it connects, fails in a way that
// cannot heal (not isRetryableDialErr), or deadline passes. The caller
// fixes deadline once, before the first attempt. Each attempt runs on a
// context that ends at deadline and each wait is min(100ms, time left), so
// nothing outlives the hold. It always makes the first attempt. At the
// deadline it returns the last retryable error; an attempt the deadline cut
// short (and failed with its deadline error) gives errHoldExpired; any
// other non-retryable error is returned as it is. A cancelled ctx returns ctx's error.
func retryLocalDial(ctx context.Context, deadline time.Time, attempt func(context.Context) (net.Conn, error)) (net.Conn, error) {
	stop, waiting, retrying := requestStop(ctx), holdWaits(ctx), retryHook(ctx)
	for {
		actx, cancel := context.WithDeadline(ctx, deadline)
		byStop := attemptUntilStop(actx, cancel, stop)
		conn, err := attempt(actx)
		cut := actx.Err() != nil // read before cancel, which would also set it
		cancel()
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if endedByStop(byStop, err) {
			return nil, &shutdownHoldError{err}
		}
		retryable := isRetryableDialErr(err)
		if !retryable && cutByDeadline(cut, err) {
			return nil, errHoldExpired
		}
		if !retryable {
			return nil, err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, err
		}
		if stopped(stop) {
			return nil, &shutdownHoldError{err}
		}
		waiting()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop:
			return nil, &shutdownHoldError{err}
		case <-time.After(min(localDialStep, left)):
		}
		// A retry never starts after the shutdown began: attemptUntilStop
		// arms no cut on a closed stop, so this attempt could block to the
		// deadline (Astra R2-1).
		retrying()
		if stopped(stop) {
			return nil, &shutdownHoldError{err}
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
	}
}
