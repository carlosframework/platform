package lease

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
)

var (
	ErrLost  = errors.New("lease safety deadline elapsed")
	ErrSpent = errors.New("lease handle is spent")
	ErrBusy  = errors.New("lease operation already running")
	// ErrPaused is ErrLost (errors.Is) reached early: the process went
	// longer than the pause limit without running, so it renews no more.
	ErrPaused = fmt.Errorf("lease given up, this process was paused for longer than the pause limit: %w", ErrLost)
)

// pauseLimit is how long a holder may go without running before it gives
// its lease up instead of renewing it. G2 drill 2 (2026-11-05) is why: the
// holder's edge was SIGSTOPped, missed its renewal, and the load balancer
// and the group replaced the box. systemd's stop sends SIGTERM and then
// SIGCONT, and the moment the process ran again its overdue renewal fired,
// before the shutdown reached the lease. The lock's expiry moved a whole
// TTL past the bound the takeover is planned around, and the replacement
// waited it out. The conditional write kept a single writer; it was the
// outage that grew.
//
// A renewal is a claim that the holder is alive. After a pause that claim
// is stale: the box has been out of the load balancer for most of it (its
// health checks fail within about 30 s) and is presumed to be being
// replaced. So the renewer samples its own liveness (watch, below) and
// latches ErrPaused when the gap since the last sample exceeds this limit.
// The lock keeps the expiry its last live renewal wrote, so a takeover
// (proof AND expiry, unchanged) waits no longer than it would for a hard
// crash at the moment the pause began.
//
// 30 s is the load balancer's exclusion bound. A healthy process never
// goes that long without a timer running; a holder that does is not
// serving anyway, and standing down costs it a re-wake on its next
// request.
const pauseLimit = 30 * time.Second

// pauseLimitForTTL is the pause limit for a lease of term ttl: pauseLimit
// at production terms, off (0) below six of them, where only tests run
// (their short TTLs would make a scheduling hiccup on a loaded CI worker
// look like a pause). Tests that want pause detection set their own.
func pauseLimitForTTL(ttl time.Duration) time.Duration {
	if ttl < 6*pauseLimit {
		return 0
	}
	return pauseLimit
}

// pauseLimitFor is pauseLimitForTTL; a test seam for the child process
// TestPausedHolderDoesNotRenewOnResume runs, which has a short TTL.
var pauseLimitFor = pauseLimitForTTL

const terminationMargin = 5 * time.Second

// RenewMargin is the margin Held.SafeUntil subtracts from the lease's
// expiry at production TTLs: SafeUntil is at most TTL-RenewMargin ahead of
// a fresh acquire. The moves staging guard reasons from it.
const RenewMargin = terminationMargin

// Production uses the fixed margin. Short TTLs exist only through AcquireTTL
// (tests; production callers pass LeaseTTL or the moves staging term).
func marginForTTL(ttl time.Duration) time.Duration {
	if ttl < 3*terminationMargin {
		return ttl / 10
	}
	return terminationMargin
}

func renewAttemptDeadline(started, safeUntil time.Time, ttl time.Duration) time.Time {
	budget := ttl / 3
	if budget > 30*time.Second {
		budget = 30 * time.Second
	}
	if budget <= 0 {
		budget = time.Nanosecond
	}
	deadline := started.Add(budget)
	if safeUntil.Before(deadline) {
		return safeUntil
	}
	return deadline
}

type renewer struct {
	ctx    context.Context
	client lss3.S3API // the leaser's own client: renewals write through renewLease
	leaser *lss3.Leaser
	// genName is the held lock's carlos_generation, "" for none: what the
	// take wrote, which every renewal writes again and every release
	// turns into the marker's format (releaseWithMarker). Set at start,
	// never changed.
	genName string
	// minTXID is the held lock's carlos_min_txid, the take's bound, which
	// every renewal writes again until the take switches (clearMinTXID):
	// from then on the generation starts at or above it, and the next
	// renewal leaves it out.
	minTXID atomic.Uint64
	// clock is the holder's store clock: the Date of its latest lock write
	// (the acquire's, adopted, then each renewal's). Storage generations
	// take every retirement time from it, never the box's clock.
	clock  storeClock
	mu     sync.Mutex
	lease  *litestream.Lease
	sent   []byte // the body of a failed last renewal, nil otherwise
	err    error
	until  time.Time
	margin time.Duration
	// pause is the pause limit (0 = off) and seen the last time this
	// process was observed running (checkLocked); watch samples at least
	// every pause/pauseSamples while pause is on.
	pause   time.Duration
	seen    time.Time
	stopped bool
	// beforeWrite, when set, runs between a renewal's check and its write
	// (a test seam for a pause landing there; nil in production).
	beforeWrite func()
	cancel      context.CancelFunc
	done        chan struct{}
	watchDone   chan struct{}
	changed     chan struct{}
	lost        chan struct{}
}

// pauseSamples is how many liveness samples watch takes per pause limit.
const pauseSamples = 6

// startRenewer renews lease through client, the S3 client leaser was given.
func startRenewer(client lss3.S3API, leaser *lss3.Leaser, lease *litestream.Lease, started time.Time, margin time.Duration) *renewer {
	return startRenewerGen(client, leaser, lease, "", 0, started, margin)
}

// startRenewerGen is startRenewer for a lock the take wrote with
// carlos_generation genName ("" for none) and carlos_min_txid minTXID (0
// for none): its renewals keep both, minTXID until clearMinTXID.
func startRenewerGen(client lss3.S3API, leaser *lss3.Leaser, lease *litestream.Lease, genName string, minTXID uint64, started time.Time, margin time.Duration) *renewer {
	return newRenewer(client, leaser, lease, genName, minTXID, started, margin, pauseLimitFor(leaser.TTL), nil)
}

// clearMinTXID drops carlos_min_txid from the renewals after this one: the
// take switched, so its generation starts at or above the bound.
func (rn *renewer) clearMinTXID() { rn.minTXID.Store(0) }

// startRenewerPause is startRenewer with the pause limit given (0 = off).
func startRenewerPause(client lss3.S3API, leaser *lss3.Leaser, lease *litestream.Lease, started time.Time, margin, pause time.Duration, beforeWrite func()) *renewer {
	return newRenewer(client, leaser, lease, "", 0, started, margin, pause, beforeWrite)
}

// renewerStarted, when set, runs in newRenewer once both workers have
// started and before it returns (a test seam for a renewal landing then;
// nil in production).
var renewerStarted func(*renewer)

// newRenewer starts rn's workers. Everything a renewal writes (genName,
// minTXID) is set before either starts: the first renewal can come before
// this returns.
func newRenewer(client lss3.S3API, leaser *lss3.Leaser, lease *litestream.Lease, genName string, minTXID uint64, started time.Time, margin, pause time.Duration, beforeWrite func()) *renewer {
	ctx, cancel := context.WithCancel(context.Background())
	rn := &renewer{ctx: ctx, client: client, leaser: leaser, genName: genName, beforeWrite: beforeWrite, lease: lease, until: started.Add(leaser.TTL - margin), margin: margin, pause: pause, seen: time.Now(), cancel: cancel, done: make(chan struct{}), watchDone: make(chan struct{}), changed: make(chan struct{}, 1), lost: make(chan struct{})}
	rn.minTXID.Store(minTXID)
	go rn.watch(ctx)
	go rn.renew(ctx)
	if renewerStarted != nil {
		renewerStarted(rn)
	}
	return rn
}

func (rn *renewer) loseLocked(err error) {
	if rn.err == nil {
		rn.err = err
		close(rn.lost)
	}
}

// checkLocked latches loss permanently; an acknowledgement arriving after a
// blocked renewal cannot resurrect ownership, even before the timer runs.
func (rn *renewer) checkLocked() error {
	if rn.err != nil {
		return rn.err
	}
	if rn.stopped {
		return ErrSpent
	}
	now := time.Now()
	// The pause check comes first and every caller makes it, the renewal
	// included: after a resume, whichever goroutine runs first finds the
	// gap, so an overdue tick cannot renew ahead of the sampler. Only a
	// check that finds no gap counts as a new sample.
	if rn.pause > 0 && now.Sub(rn.seen) > rn.pause {
		log.Printf("lease: %s: this process did not run for %s (pause limit %s): giving the lease up unrenewed; it expires %s", rn.leaser.Path,
			now.Sub(rn.seen).Round(time.Millisecond), rn.pause, rn.expiresLocked())
		rn.loseLocked(ErrPaused)
		return rn.err
	}
	if !now.Before(rn.until) {
		rn.loseLocked(ErrLost)
	}
	if rn.err == nil {
		rn.seen = now
	}
	return rn.err
}

// expiresLocked names the expiry the lock keeps, for the journal.
func (rn *renewer) expiresLocked() string {
	if rn.lease == nil || rn.lease.ExpiresAt.IsZero() {
		return "at its last renewal's expiry"
	}
	return "at " + rn.lease.ExpiresAt.UTC().Format(time.RFC3339)
}
func (rn *renewer) Err() error {
	rn.mu.Lock()
	defer rn.mu.Unlock()
	return rn.checkLocked()
}
func (rn *renewer) SafeUntil() (time.Time, error) {
	rn.mu.Lock()
	defer rn.mu.Unlock()
	if err := rn.checkLocked(); err != nil {
		return time.Time{}, err
	}
	return rn.until, nil
}
func (rn *renewer) watch(ctx context.Context) {
	defer close(rn.watchDone)
	for {
		until, err := rn.SafeUntil()
		if err != nil {
			rn.cancel()
			return
		}
		wait := time.Until(until)
		if sample := rn.pause / pauseSamples; rn.pause > 0 && wait > sample {
			wait = sample
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-rn.changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}
func (rn *renewer) renew(ctx context.Context) {
	defer close(rn.done)
	every := rn.leaser.TTL / 3
	if every <= 0 {
		every = time.Nanosecond
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rn.mu.Lock()
			err := rn.checkLocked()
			cur := rn.lease
			// The check just sampled liveness (seen); the renewal's
			// expiry and deadline both start there, never later. A pause
			// after the check, before or during the write, so cannot give
			// the lock a post-resume expiry, and the check after the write
			// latches the loss.
			started := rn.seen
			until := rn.until
			rn.mu.Unlock()
			if err != nil {
				rn.cancel()
				return
			}
			deadline := renewAttemptDeadline(started, until, rn.leaser.TTL)
			attemptCtx, cancel := context.WithDeadline(ctx, deadline)
			if rn.beforeWrite != nil {
				rn.beforeWrite()
			}
			rn.mu.Lock()
			health := rn.checkLocked()
			err = attemptCtx.Err()
			if err == nil && !time.Now().Before(deadline) {
				err = context.DeadlineExceeded
			}
			if health == nil && err != nil {
				rn.loseLocked(err)
			}
			rn.mu.Unlock()
			if health != nil || err != nil {
				cancel()
				rn.cancel()
				return
			}
			renewed, sent, err := renewLease(attemptCtx, rn.client, rn.leaser, cur, rn.genName, rn.minTXID.Load(), started.Add(rn.leaser.TTL), &rn.clock)
			attemptErr := attemptCtx.Err()
			cancel()
			rn.mu.Lock()
			health = rn.checkLocked()
			// Retain the newest ETag solely for conditional cleanup, including a late
			// success. It never repairs a latched loss or extends a stopped handle.
			// A renewal that failed may have landed all the same, or may yet:
			// what it sent lets the release know the lock as its own.
			if err == nil {
				rn.lease, rn.sent = renewed, nil
			} else {
				rn.sent = sent
			}
			if health == nil {
				if attemptErr == nil && !time.Now().Before(deadline) {
					attemptErr = context.DeadlineExceeded
				}
				if attemptErr != nil {
					rn.loseLocked(attemptErr)
				} else if err != nil {
					rn.loseLocked(err)
				} else {
					rn.until = started.Add(rn.leaser.TTL - rn.margin)
					rn.checkLocked()
				}
			}
			failed := rn.err != nil || rn.stopped
			rn.mu.Unlock()
			if failed {
				rn.cancel()
				return
			}
			select {
			case rn.changed <- struct{}{}:
			default:
			}
		}
	}
}

func (rn *renewer) stop() *litestream.Lease {
	rn.mu.Lock()
	rn.checkLocked()
	rn.stopped = true
	rn.mu.Unlock()
	rn.cancel()
	<-rn.done
	<-rn.watchDone
	rn.mu.Lock()
	defer rn.mu.Unlock()
	return rn.lease
}
