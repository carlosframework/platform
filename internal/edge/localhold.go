package edge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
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
	for {
		actx, cancel := context.WithDeadline(ctx, deadline)
		conn, err := attempt(actx)
		cut := actx.Err() != nil // read before cancel, which would also set it
		cancel()
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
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
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(localDialStep, left)):
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
	}
}
