package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// The billing hold and provider time (plans 6b).
//
// Every piece of billing work on an account runs under that account's
// billing lock, and the lock is taken in exactly one place: holdBilling. A
// function that needs the lock held takes a billingHold as its first
// parameter, which only holdBilling can mint, and never takes the lock
// itself (TestBillingLockedHelpersNeverLock). Lock order: member, then
// billing, then lapse, then the store.
//
// Every safety decision in billing (when a request may be resent, whether a
// restore is far enough from the renewal, when a verification has stalled)
// is made in provider time, never on the console's wall clock (Invariant 9).
// Provider time comes from a request-scoped billing.ClockRecorder, fed by
// the Date header of every provider response the adapter gets through the
// request's context; when no observation at most observationMaxAge old
// exists, providerNow makes one clock probe, and when that fails too there is
// no provider time and nothing is sent.

// billingHold is proof that its holder has the account's billing lock. Only
// holdBilling makes one.
type billingHold struct{ sqid string }

const (
	// restoreMargin: a restore (a free raise back to the period's paid
	// quantity) is first sent or resent only while the period end is more
	// than this far ahead in provider time (Invariant 4).
	restoreMargin = 25 * time.Hour
	// resendLifetime: a stored request is resent under its key only while
	// provider time is within this of its first send. The provider keeps a
	// key for at least 24 hours on its own clock; FirstSentAt is a provider
	// timestamp taken before the send, so the window can only be shorter
	// than the provider's, never longer (Invariant 9).
	resendLifetime = 22 * time.Hour
	// periodMargin: a subscription operation is not resent within this of
	// the period end, so a request prepared for one period never first
	// applies in the next by our hand.
	periodMargin = time.Hour
	// observationMaxAge is how long one provider Date observation stays
	// usable, on the monotonic clock.
	observationMaxAge = billing.ProviderTimeMaxAge
	// handlerRetries is how many times a handler retries a send whose
	// outcome is unknown (no response, 409 in flight, 429), each after a
	// read (Call 17): about 7 s of backoff in all.
	handlerRetries = 3
)

// handlerBackoff is the wait before retry n (1-based): 1, 2, 4 s.
func handlerBackoff(n int) time.Duration {
	return time.Second << (n - 1)
}

// billingRefusal is a request refused by a billing rule, carrying the
// billingCopy key the page shows. It is an error so refusals travel through
// ordinary returns.
type billingRefusal struct{ Key string }

func (r billingRefusal) Error() string { return "billing: refused: " + r.Key }

// holdBilling takes the account's billing lock and returns the hold and its
// release. It is the only place the billing lock is taken, and so the one
// place the exempt ops account (planExempt) is refused billing: for it the
// answer is errBillingExempt, no lock and a release that does nothing, so
// no billing work (a door, a pass, a webhook sync, an invite's seat) can
// act on it. A linked account (platform accounts spec §8) is refused the
// same way with errBillingPlatform, so none of them can give it a payment
// customer. Every function that acts on billing state takes the hold
// (TestBillingLockedHelpersNeverLock, TestBillingHoldMintedOnlyByHoldBilling).
//
//	h, release, err := s.holdBilling(acct)
//	if err != nil { ... }
//	defer release()
func (s *Server) holdBilling(acct *Account) (billingHold, func(), error) {
	if s.store.planExempt(acct.ID) {
		return billingHold{}, func() {}, errBillingExempt
	}
	// No context reaches here: holdBilling's callers pass the account alone.
	platform, _, err := s.store.AccountPlatform(context.Background(), acct.ID)
	if err != nil {
		return billingHold{}, func() {}, err
	}
	if platform != "" {
		return billingHold{}, func() {}, errBillingPlatform
	}
	// The lock-order events (lockEvent, lifetimes.go): the hold is last in
	// the order platform lifecycle, account/plan, billing (applocks.go).
	lockEvent("billing", acct.Sqid, lockWaiting)
	unlock := s.billing.locks.lock(acct.Sqid)
	lockEvent("billing", acct.Sqid, lockHeld)
	release := func() {
		lockEvent("billing", acct.Sqid, lockReleased)
		unlock()
	}
	return billingHold{sqid: acct.Sqid}, release, nil
}

// billingOwner is every billing door's entry (the routes under
// /a/{sqid}/billing/, TestBillingDoorsEnterThroughBillingOwner): billing
// off answers 404, then the owner gate, then the exempt ops account
// (planExempt) goes back to its billing page with notice.exempt, and a
// linked account to its billing page with notice.platform naming the
// platform that runs it (platform accounts spec §8), before any billing
// state is read or any form is looked at.
func (s *Server) billingOwner(w http.ResponseWriter, r *http.Request) (addr, raw string, acct *Account, ok bool) {
	if s.billing == nil {
		http.NotFound(w, r)
		return "", "", nil, false
	}
	addr, raw, acct, ok = s.owner(w, r)
	if !ok {
		return "", "", nil, false
	}
	if s.store.planExempt(acct.ID) {
		s.setFlash(w, "err", billingCopy[errBillingExempt.Key])
		http.Redirect(w, r, billingPagePath(acct.Sqid), http.StatusSeeOther)
		return "", "", nil, false
	}
	platform, err := s.linkedPlatform(r.Context(), acct)
	if err != nil {
		log.Printf("console: billing %s: platform link: %v", acct.Sqid, err)
		s.setFlash(w, "err", billingCopy["change.failed"])
		http.Redirect(w, r, billingPagePath(acct.Sqid), http.StatusSeeOther)
		return "", "", nil, false
	}
	if platform != nil {
		// A link to a platform with no live row here has no name to show.
		notice := billingCopy[errBillingPlatform.Key]
		if platform.Name != "" {
			notice = fmt.Sprintf(billingCopy["notice.platform"], platform.Name)
		}
		s.setFlash(w, "err", notice)
		http.Redirect(w, r, billingPagePath(acct.Sqid), http.StatusSeeOther)
		return "", "", nil, false
	}
	return addr, raw, acct, true
}

// holdRefused answers a door whose billing hold was refused: back to the
// billing page with the refusal's copy.
func (s *Server) holdRefused(w http.ResponseWriter, r *http.Request, acct *Account, err error) {
	s.setFlash(w, "err", changeText(acct.Sqid, err))
	http.Redirect(w, r, billingPagePath(acct.Sqid), http.StatusSeeOther)
}

// billingClock is ctx with a provider-time recorder for one request or one
// pass round. A context already carrying one is returned as it is, so a
// round's observations are shared by every decision in it.
func (s *Server) billingClock(ctx context.Context) context.Context {
	if billing.ClockFrom(ctx) != nil {
		return ctx
	}
	rec := &billing.ClockRecorder{}
	if s.billing != nil {
		rec.Monotonic = s.billing.monotonic
	}
	return billing.WithClock(ctx, rec)
}

// providerNow is provider time for a decision: the recorder's observation
// when it is at most observationMaxAge old, else one clock probe (a price
// GET) observed into the same recorder, else billing.ErrNoProviderTime. A
// context without a recorder has no provider time.
func (s *Server) providerNow(ctx context.Context) (time.Time, error) {
	rec := billing.ClockFrom(ctx)
	if rec == nil {
		return time.Time{}, fmt.Errorf("%w: no recorder on the context", billing.ErrNoProviderTime)
	}
	if t, err := rec.Now(); err == nil {
		return t, nil
	}
	if err := s.billing.cfg.Provider.ClockProbe(ctx); err != nil {
		return time.Time{}, fmt.Errorf("%w: probe: %w", billing.ErrNoProviderTime, err)
	}
	t, err := rec.Now()
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: the probe carried no date", billing.ErrNoProviderTime)
	}
	return t, nil
}

// waitBackoff sleeps the handler backoff on the console clock (a console-
// local timer, never compared with provider time), or returns early when ctx
// ends.
func (s *Server) waitBackoff(ctx context.Context, d time.Duration) {
	if s.billing.wait != nil {
		s.billing.wait(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// The refusals every billing request shares: no provider time for a
// decision that needs it, and a restore inside the renewal margin
// (Invariant 4). Handlers map them to their copy keys.
var (
	errNoProviderTimeRefusal = billingRefusal{Key: "change.clock"}
	errRestoreNearRenewal    = billingRefusal{Key: "change.near_renewal"}
)

// errBillingNotReady refuses a billing write while billing is not ready
// (notice.not_ready): the readiness check has not passed, so the provider's
// prices and account may not be what the configuration says.
var errBillingNotReady = billingRefusal{Key: "notice.not_ready"}

// requireBillingReady is the readiness rule for billing writes (6a's
// readiness, plans 6b branch review): nil only once billing is ready.
// sendPreparedLocked asks it before every send; a sender that stores a
// prepared request before its first send asks it before storing, so nothing
// is stored for a send that would be refused.
func (s *Server) requireBillingReady() error {
	if s.billing == nil || !s.billing.ready.Load() {
		return errBillingNotReady
	}
	return nil
}

// sendPreparedLocked is the one place a prepared request reaches the
// provider: every operation, recovery resend, customer create, Checkout
// create and expiry goes through it. While billing is not ready it sends
// nothing and answers errBillingNotReady, which is outside every outcome
// class, so the caller records nothing more
// (TestProviderWritesOnlyThroughTheReadyGate).
func (s *Server) sendPreparedLocked(h billingHold, ctx context.Context, p billing.Prepared) (billing.Result, error) {
	_ = h
	if err := s.requireBillingReady(); err != nil {
		return billing.Result{}, err
	}
	return s.billing.cfg.Provider.Send(ctx, p)
}
