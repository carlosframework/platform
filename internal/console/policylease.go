// The policy writer lease: one console signs app policies per deployment
// bucket (spec 2026-10-21-instance-sizes-and-egress-design.md, ruling 10).
// Two consoles signing the same app's policy would each build on what they
// last saw, and the later write would silently undo the earlier one, a revoke
// included. So nothing signs a policy, by door write or re-sign, without this
// lease, and a second console refuses and names the holder.
//
// The mechanism is internal/lease, the platform's one election (litestream's
// conditional-write lock.json), already reused by the housekeeper under the
// rule "no second election pattern may be introduced" (internal/host/
// housekeeper.go). There is no store-CAS record of our own and no bespoke
// TTL: the lock is control/app-policy-lease/lock.json in the deployment
// bucket, held for lease.LeaseTTL and renewed by internal/lease every TTL/3.
//
// It is lazy, then long-lived. Nothing is acquired at start, so a deployment
// that never writes a policy or creates an app sends no lease requests at all.
// The first need (a door PUT, a re-sign pass with something to sign, an app
// create) acquires it, and it is kept for as long as renewal wins. While held
// it costs one conditional PUT per renewal, 288 a day for the one writer
// console, outside release.Store and independent of apps and boxes. A refused
// console tries again only on its next need, never on a timer.
//
// A holding is numbered. Each successful acquisition is a new holding, one
// above the last, and a new holding means "another console may have written
// since I last did": the door (plan Task 9) uses the number to decide when to
// rebuild on the bucket's verified record instead of its own last write.
//
// Every write is bound to its holding (Astra plan R3-1). A writer keeps the
// holding policyWriter gave it and calls policyAttempt before each signing and
// each publication attempt, retries included. A write that outlived its
// holding could overwrite the next writer's content, a revoke among it, so the
// attempt is refused unless the same holding is still current, its lease is
// healthy and its safe deadline is at least policyAttemptWindow away, and the
// attempt then runs under a context that ends at that window, at the safe
// deadline, or the moment the lease reports Lost. The bound: SafeUntil is
// lease.RenewMargin (5 s) before the lock's expiry and no other console can
// acquire before that expiry, so an attempt either reaches the store while
// this console still holds the lock or is cancelled. A request the network
// holds back past its own cancellation is the residual; a later holder's
// conditional write then sees a changed ETag (Task 9). Ending a holding, for
// any reason, cancels every attempt context issued under it before its lease
// is released: an explicit release does not close the lease's Lost, so
// without that an attempt could outlive the lock.
//
// Release is reachable: cmd/console calls ReleasePolicyWriter on SIGTERM, so
// a rolled console's successor need not wait out the TTL. It stops the writer
// for good, cancels an acquisition in flight and waits, inside its 5 s budget,
// for that acquisition to give back a lease it won anyway. Where the console's
// role is denied s3:DeleteObject on the bucket (the flagship's store IAM Deny;
// plan 2026-10-21-instance-policy-1-foundation, "Boundary verification"), the
// release fails, is logged, and the successor waits up to lease.LeaseTTL, 15
// minutes.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// appPolicyLeasePrefix is where the lock lands in the deployment bucket:
// <prefix>/lock.json.
const appPolicyLeasePrefix = "control/app-policy-lease"

// policyAttemptWindow is the longest one signing or publication attempt may
// run, and the least time its holding must have left before its safe deadline.
const policyAttemptWindow = 10 * time.Second

// policyLeaseReleaseBudget bounds a release, as the housekeeper's does.
const policyLeaseReleaseBudget = 5 * time.Second

// Door copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan1.md).
const (
	policyLeaseHeldMsg        = "another console (%s) is the policy writer for this deployment until %s. use that console, or try again after that"
	policyLeaseHeldNoOwnerMsg = "another console is the policy writer for this deployment until %s. use the console that holds the lease, or try again after that"
	policyLeaseUnavailableMsg = "could not take the policy writer lease. try again"
	policyLeaseMissingMsg     = "this console is not set up to write app policies (no writer lease). deploy a console built from current main"
	policyLeaseLostMsg        = "this console stopped being the policy writer during the change, so it may not have been published. read the policy again before you retry"
)

// PolicyLease is the slice of *lease.Held the writer uses.
type PolicyLease interface {
	Err() error
	Release(ctx context.Context) error
	Lost() <-chan struct{}
	SafeUntil() (time.Time, error)
}

var _ PolicyLease = (*lease.Held)(nil)

// PolicyLeaser acquires the policy writer lease: Config.PolicyLease.
type PolicyLeaser func(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error)

// ProductionPolicyLeaser is lease.AcquireTTL with the region left to the AWS
// default chain, the same answer release.NewS3Store signs for against this
// bucket (acquireDeploymentLease's reasoning). A func, not a method value,
// because AcquireTTL returns a typed nil *lease.Held with its error, which
// would arrive as a non-nil PolicyLease.
func ProductionPolicyLeaser(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error) {
	h, err := lease.AcquireTTL(ctx, bucket, prefix, "", ttl)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// policyHolding is one acquisition of the writer lease. n counts holdings
// from 1; sole is a directory deployment's console, the only writer by
// construction, whose lease is nil.
type policyHolding struct {
	n     uint64
	sole  bool
	lease PolicyLease
}

// policyHold is the server's side of the current holding: the holding and
// the cancel of every attempt context issued under it, so ending the holding
// ends its attempts before its lease is released. Guarded by policyStateMu.
type policyHold struct {
	h        policyHolding
	attempts map[uint64]context.CancelFunc
	nextID   uint64
}

// policyAcquisition is an acquisition in flight: ReleasePolicyWriter cancels
// it and waits for done, which closes only after a lease it won anyway has
// been released.
type policyAcquisition struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// ctxMutex is a mutex whose Lock gives up when ctx ends, so a caller with a
// deadline (a door's post-commit publication, Astra inference Task 6 r1-1)
// never waits on another holder past it. The zero value is unlocked.
type ctxMutex struct {
	once sync.Once
	ch   chan struct{}
}

func (m *ctxMutex) slot() chan struct{} {
	m.once.Do(func() { m.ch = make(chan struct{}, 1) })
	return m.ch
}

// Lock takes the mutex, or returns ctx's error if ctx ends first. A ctx
// already ended never takes it.
func (m *ctxMutex) Lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.slot() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock releases the mutex; unlocking an unlocked one is a bug.
func (m *ctxMutex) Unlock() {
	select {
	case <-m.slot():
	default:
		panic("console: ctxMutex: unlock of an unlocked mutex")
	}
}

// policyWriter returns the current holding, acquiring the lease if there is
// none or the last one was lost. The caller keeps the holding for its whole
// write and checks it with policyAttempt before every signing and publication.
// After ReleasePolicyWriter it refuses for good: the console is stopping.
func (s *Server) policyWriter(ctx context.Context) (policyHolding, *doorRefusal) {
	if s.cfg.Bucket == "" {
		return policyHolding{n: 1, sole: true}, nil
	}
	if s.cfg.PolicyLease == nil {
		return policyHolding{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyLeaseMissingMsg}
	}
	unavailable := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyLeaseUnavailableMsg}
	// An acquisition in progress elsewhere is waited for only while ctx
	// lasts; a caller whose ctx ends first is told the lease is unavailable.
	if s.policyLeaseMu.Lock(ctx) != nil {
		return policyHolding{}, unavailable
	}
	defer s.policyLeaseMu.Unlock()

	s.policyStateMu.Lock()
	if s.policyStopping {
		s.policyStateMu.Unlock()
		return policyHolding{}, unavailable
	}
	var ended *policyHold
	var why error
	if cur := s.policyCur; cur != nil {
		if why = cur.h.lease.Err(); why == nil {
			h := cur.h
			s.policyStateMu.Unlock()
			return h, nil
		}
		ended = s.detachPolicyHoldLocked()
	}
	actx, cancel := context.WithCancel(ctx)
	acq := &policyAcquisition{cancel: cancel, done: make(chan struct{})}
	s.policyAcquiring = acq
	s.policyStateMu.Unlock()
	defer func() {
		cancel()
		close(acq.done)
	}()
	s.endPolicyHold(ended, why)

	ttl := s.cfg.PolicyLeaseTTL
	if ttl == 0 {
		ttl = lease.LeaseTTL
	}
	l, err := s.cfg.PolicyLease(actx, s.cfg.Bucket, appPolicyLeasePrefix, ttl)
	if err == nil && l == nil {
		err = errors.New("the leaser returned no lease")
	}

	s.policyStateMu.Lock()
	s.policyAcquiring = nil
	stopping := s.policyStopping
	if err == nil && !stopping {
		s.policyN++
		s.policyCur = &policyHold{h: policyHolding{n: s.policyN, lease: l}}
		h := s.policyCur.h
		s.policyStateMu.Unlock()
		return h, nil
	}
	s.policyStateMu.Unlock()

	if err == nil {
		// Won while the console was stopping: give it straight back, before
		// done closes, so the stand-down never leaves it behind.
		s.policyLogf("console: policy writer lease: acquired while stopping; releasing it")
		releasePolicyLease(context.Background(), l, s.policyLogf)
		return policyHolding{}, unavailable
	}
	var held *lease.HeldError
	if errors.As(err, &held) {
		until := held.ExpiresAt.UTC().Format(time.RFC3339)
		if strings.TrimSpace(held.Owner) == "" {
			// A lock with no owner: name the expiry alone, never "()".
			return policyHolding{}, &doorRefusal{Status: http.StatusServiceUnavailable,
				Msg: fmt.Sprintf(policyLeaseHeldNoOwnerMsg, until), cause: held}
		}
		return policyHolding{}, &doorRefusal{Status: http.StatusServiceUnavailable,
			Msg: fmt.Sprintf(policyLeaseHeldMsg, held.Owner, until), cause: held}
	}
	s.policyLogf("console: policy writer lease: %v", err)
	return policyHolding{}, unavailable
}

// policyAttempt is the check before each signing and each publication
// attempt (Astra plan R3-1). It refuses unless h is still the current holding
// and its lease is healthy with at least policyAttemptWindow left before its
// safe deadline; otherwise it returns the context the attempt must run under,
// which ends at the window, at the safe deadline, when the lease is lost, or
// when the holding ends (before its lease is released). An attempt cut off by
// that context is this same refusal, not a store failure. A sole holding is
// never refused and its context is ctx itself.
func (s *Server) policyAttempt(ctx context.Context, h policyHolding) (context.Context, context.CancelFunc, *doorRefusal) {
	if h.sole {
		return ctx, func() {}, nil
	}
	lost := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyLeaseLostMsg}
	s.policyStateMu.Lock()
	cur := s.policyCur
	if cur == nil || cur.h.n != h.n || h.lease == nil {
		s.policyStateMu.Unlock()
		return ctx, func() {}, lost
	}
	now := time.Now()
	safe, why := policyLeaseHealth(h.lease, now)
	if why != nil {
		ended := s.detachPolicyHoldLocked()
		s.policyStateMu.Unlock()
		s.endPolicyHold(ended, why)
		return ctx, func() {}, lost
	}
	deadline := now.Add(policyAttemptWindow)
	if safe.Before(deadline) {
		deadline = safe
	}
	actx, cancel := context.WithDeadline(ctx, deadline)
	id := cur.nextID
	cur.nextID++
	if cur.attempts == nil {
		cur.attempts = map[uint64]context.CancelFunc{}
	}
	cur.attempts[id] = cancel
	s.policyStateMu.Unlock()
	go func() {
		select {
		case <-h.lease.Lost():
			cancel()
		case <-actx.Done():
		}
	}()
	// Cancel first, then unregister: at no instant is an attempt neither
	// registered with its holding nor already cancelled, so a holding that
	// ends meanwhile can never release its lease under a live attempt.
	return actx, func() {
		cancel()
		if s.policyAttemptEnding != nil {
			s.policyAttemptEnding()
		}
		s.policyStateMu.Lock()
		delete(cur.attempts, id)
		s.policyStateMu.Unlock()
	}, nil
}

// policyLeaseHealth is policyAttempt's liveness check: renewal healthy, not
// reported lost, and the safe deadline at least policyAttemptWindow away.
func policyLeaseHealth(l PolicyLease, now time.Time) (time.Time, error) {
	if err := l.Err(); err != nil {
		return time.Time{}, err
	}
	select {
	case <-l.Lost():
		return time.Time{}, errors.New("the lease reported lost")
	default:
	}
	safe, err := l.SafeUntil()
	if err != nil {
		return time.Time{}, err
	}
	if safe.Sub(now) < policyAttemptWindow {
		return time.Time{}, fmt.Errorf("safe until %s, less than %s away", safe.UTC().Format(time.RFC3339), policyAttemptWindow)
	}
	return safe, nil
}

// policyHeld reports, without waiting on any I/O, whether this console holds
// the writer lease and its renewal is healthy. A sole console always does.
func (s *Server) policyHeld() bool {
	if s.cfg.Bucket == "" {
		return true
	}
	if s.cfg.PolicyLease == nil {
		return false
	}
	s.policyStateMu.Lock()
	cur := s.policyCur
	s.policyStateMu.Unlock()
	return cur != nil && cur.h.lease.Err() == nil
}

// ReleasePolicyWriter is the stand-down: within policyLeaseReleaseBudget it
// stops all further acquisition, ends the holding (cancelling its attempts
// first) and releases its lease, and cancels any acquisition in flight,
// waiting for it to give back a lease it won anyway. A successor console then
// need not wait out the TTL. It does not take policyLeaseMu, so it never
// queues behind an acquisition. Nothing held is a no-op apart from the stop.
func (s *Server) ReleasePolicyWriter(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, policyLeaseReleaseBudget)
	defer cancel()
	s.policyStateMu.Lock()
	s.policyStopping = true
	cur := s.detachPolicyHoldLocked()
	acq := s.policyAcquiring
	s.policyStateMu.Unlock()
	if acq != nil {
		acq.cancel()
	}
	if cur != nil {
		releasePolicyLease(ctx, cur.h.lease, s.policyLogf)
	}
	if acq != nil {
		select {
		case <-acq.done:
		case <-ctx.Done():
			s.policyLogf("console: policy writer lease: an acquisition in flight outlived the release budget")
		}
	}
}

// detachPolicyHoldLocked ends the current holding under policyStateMu:
// nothing can bind to it from here on, and every attempt context issued
// under it is cancelled now, before any release. The caller releases the
// returned hold's lease outside the lock (endPolicyHold or ReleasePolicyWriter).
func (s *Server) detachPolicyHoldLocked() *policyHold {
	cur := s.policyCur
	if cur == nil {
		return nil
	}
	s.policyCur = nil
	for _, cancel := range cur.attempts {
		cancel()
	}
	cur.attempts = nil
	return cur
}

// endPolicyHold logs why a detached holding ended and releases its lease
// best-effort. nil is a no-op.
func (s *Server) endPolicyHold(ended *policyHold, why error) {
	if ended == nil {
		return
	}
	s.policyLogf("console: policy writer lease lost: %v", why)
	releasePolicyLease(context.Background(), ended.h.lease, s.policyLogf)
}

func releasePolicyLease(ctx context.Context, l PolicyLease, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, policyLeaseReleaseBudget)
	defer cancel()
	if err := l.Release(ctx); err != nil {
		logf("console: policy writer lease release: %v", err)
	}
}

// policyLogf is log.Printf unless a test set policyLog.
func (s *Server) policyLogf(format string, args ...any) {
	if s.policyLog != nil {
		s.policyLog(format, args...)
		return
	}
	log.Printf(format, args...)
}
