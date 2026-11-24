package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/registrar"
)

// The transfer engine: one pass per live transfer purchase, from the
// purchase pass (advancePurchaseStep dispatches by kind). Each pass gathers
// the facts (registrar status, payment, refund), asks decideTransfer what
// to do, does that one thing and records the facts and the result in CAS
// moves. Whatever a send answers, the next pass's facts decide what
// happened: a send's reply never settles anything, except a definite
// refusal of the transfer request itself.

// The status cadence after submit: every 30 minutes for a week, then daily.
const (
	transferStatusEvery     = 30 * time.Minute
	transferStatusFastFor   = 7 * 24 * time.Hour
	transferStatusSlowEvery = 24 * time.Hour
	// transferCaptureFallback is CaptureBefore when the provider does not
	// say: from the purchase's creation, a day short of the usual card
	// authorisation (seven days).
	transferCaptureFallback = 6 * 24 * time.Hour
	// transferCheckoutGrace is how long after its expiry a Checkout whose
	// create answer was lost is waited for before the customer's sessions
	// are listed for it, as the buy engine does.
	transferCheckoutGrace = time.Hour
)

func nextTransferStatusAt(now, submitted time.Time) time.Time {
	if now.Before(submitted.Add(transferStatusFastFor)) {
		return now.Add(transferStatusEvery)
	}
	return now.Add(transferStatusSlowEvery)
}

func (s *Server) transferNow() time.Time {
	if s.transferClock != nil {
		return s.transferClock().UTC()
	}
	return time.Now().UTC()
}

// transferStepHook, when set, runs after each step of a transfer pass that
// wrote to the store or sent to a provider; an error stops the pass there,
// as a crash would. A TEST SEAM.
var transferStepHook func(step string) error

func transferStep(step string) error {
	if transferStepHook != nil {
		if err := transferStepHook(step); err != nil {
			return fmt.Errorf("%w: %w", errTransferStopped, err)
		}
	}
	return nil
}

// errTransferStopped ends a pass where it stands, as a crash would.
var errTransferStopped = errors.New("console: transfer pass stopped")

// transferPassStopped says whether an action's error must end the pass
// before its alerts and notices go out: a crash (the step hook, or a
// provider error outside every outcome class, which the billing contract
// says to treat as one) or a purchase another worker moved. Every other
// error is an answer the next pass reads past; delivery still runs.
func transferPassStopped(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errTransferStopped) || errors.Is(err, ErrPurchaseStateMoved) {
		return true
	}
	for _, class := range []error{billing.ErrPaymentFailed, billing.ErrRefused, billing.ErrNotExecuted, billing.ErrInFlight,
		billing.ErrNoResponse, billing.ErrIndeterminate, billing.ErrNotFound, registrar.ErrIndeterminate, registrar.ErrRefused,
		registrar.ErrSetup, registrar.ErrUnavailable} {
		if errors.Is(err, class) {
			return false
		}
	}
	return true
}

// transferObservation is what one pass gathered, ready to record.
type transferObservation struct {
	facts         transferFacts
	paymentIntent string
	session       string
	nextStatusAt  time.Time
	// payment is the last good read of the Checkout, to compare a refund
	// with what was captured.
	payment   billing.PaymentInfo
	paymentOK bool
	// statusRead is whether this pass read the registrar's status.
	statusRead bool
}

// advanceTransferStep is one pass over a live transfer.
func (s *Server) advanceTransferStep(ctx context.Context, acct *Account, p *DomainPurchase) error {
	if p.Facts.Registrar == rNotSent && p.CheckoutSession == "" {
		// The start's Checkout, made here when the start stopped short of it
		// (a lost answer, a crash), or found after its answer was lost, or
		// ended once it has expired: purchaseCheckout's moves, on the
		// transfer clock. Nothing is authorised without it.
		if _, err := s.purchaseCheckout(ctx, p); err != nil {
			return err
		}
		if !purchaseLive(p.State) || p.CheckoutSession == "" {
			return nil
		}
	}
	now := s.transferNow()
	o := s.gatherTransfer(ctx, p, now)
	d := decideTransfer(o.facts)
	return s.purchaseMutation(ctx, p, func(ctx context.Context) error {
		// What the transition owes goes into the facts first, so the move
		// that makes it due records it.
		owedNotices(&o.facts, d)
		err := s.actTransfer(ctx, acct, p, &o, d)
		if transferPassStopped(err) {
			return err
		}
		// The alerts due on the facts as the action left them (a capture's
		// failure just counted, say), whatever the action was. Settlement
		// never waits on delivery, and delivery never changes it.
		return errors.Join(err, s.deliverTransferNotices(ctx, acct, p, decideTransfer(o.facts).Alerts))
	})
}

func purchaseLive(state PurchaseState) bool {
	switch state {
	case PurchaseDone, PurchaseFailed, PurchaseExpired, PurchaseUnpaid:
		return false
	}
	return true
}

func cloneTransferFacts(f transferFacts) transferFacts {
	f.Alerts, f.Owed, f.Dropped = maps.Clone(f.Alerts), maps.Clone(f.Owed), maps.Clone(f.Dropped)
	f.Delivery = cloneDeliveries(f.Delivery)
	if f.Completed != nil {
		c := *f.Completed
		c.Nameservers = slices.Clone(c.Nameservers)
		f.Completed = &c
	}
	return f
}

// gatherTransfer reads what the providers say now. A read that fails is
// logged and counts as not knowing: rUnknown, pUnknown or a pending refund,
// never a failure.
func (s *Server) gatherTransfer(ctx context.Context, p *DomainPurchase, now time.Time) transferObservation {
	o := transferObservation{facts: cloneTransferFacts(p.Facts), paymentIntent: p.PaymentIntent, session: p.CheckoutSession, nextStatusAt: p.NextStatusAt}
	o.facts.Now = now
	// The checkout_expires column is the authority.
	o.facts.CheckoutExpires = p.CheckoutExpires
	s.gatherTransferRegistrar(ctx, p, &o, now)
	s.gatherTransferPayment(ctx, p, &o, now)
	s.gatherTransferRefund(ctx, p, &o)
	return o
}

// gatherTransferRegistrar reads the transfer's status at NextStatusAt.
// Before submit it is rNotSent and nothing is read. A definite outcome
// once recorded (or an operator's resolution) is never read again, so no
// later answer can replace it (I9).
func (s *Server) gatherTransferRegistrar(ctx context.Context, p *DomainPurchase, o *transferObservation, now time.Time) {
	f := &o.facts
	before := f.Registrar
	s.readTransferStatus(ctx, p, o, now)
	switch {
	case f.Registrar == rUnknown && before != rUnknown:
		f.UnknownSince = now
	case f.Registrar != rUnknown:
		f.UnknownSince = time.Time{}
	}
}

// readTransferStatus is the status read itself (gatherTransferRegistrar).
func (s *Server) readTransferStatus(ctx context.Context, p *DomainPurchase, o *transferObservation, now time.Time) {
	f := &o.facts
	switch f.Registrar {
	case rNotSent, rCompleted, rFailed:
		return
	}
	if f.Resolution != "" || now.Before(p.NextStatusAt) {
		return
	}
	var st registrar.TransferStatus
	var err error
	ours := true
	if f.TransferRef != "" {
		st, err = s.cfg.Registrar.TransferStatus(ctx, p.Domain, f.TransferRef)
		ours = st.State == registrar.TransferNone || st.Ref == f.TransferRef
	} else {
		var records []registrar.TransferStatus
		records, err = s.cfg.Registrar.TransferRecords(ctx, p.Domain)
		st, ours = unpinnedTransferRecord(records, f.SubmittedAt)
	}
	o.nextStatusAt = nextTransferStatusAt(now, f.SubmittedAt)
	o.statusRead = true
	if err != nil {
		log.Printf("console: transfer %s: status: %v", p.ID, err)
		jobFailed(ctx, err)
		if f.Registrar == rPending && f.ReadFailures == 0 {
			// One failed read after a pending one is a blip: pending stays
			// until a second read in a row fails.
			f.ReadFailures = 1
			return
		}
		f.ReadFailures = 2 // two or more: capped, so a long outage writes nothing new
		f.Registrar = rUnknown
		return
	}
	f.ReadFailures = 0
	if !ours {
		// Another transfer's record of this domain (an earlier one that
		// failed, say): it says nothing about this purchase.
		log.Printf("console: transfer %s: status read another transfer's record", p.ID)
		f.Registrar = rUnknown
		return
	}
	if f.TransferRef == "" && st.State != registrar.TransferNone && st.Ref != "" {
		// Ours by its creation time: from now on read it by name.
		f.TransferRef = st.Ref
	}
	switch st.State {
	case registrar.TransferPending:
		f.Registrar, f.Accepted = rPending, true
	case registrar.TransferCompleted:
		r := st.Registered
		if r.Domain == "" {
			r.Domain = p.Domain
		}
		if r.Domain != p.Domain || r.RegistrarID == "" {
			// A completion the adapter could not read in full: not yet an
			// outcome to record.
			f.Registrar = rUnknown
			return
		}
		r.Nameservers = slices.Clone(r.Nameservers)
		f.Registrar, f.Accepted, f.Completed = rCompleted, true, &r
	case registrar.TransferFailed:
		f.Registrar, f.RegistrarReason = rFailed, st.Reason
	default:
		// None (or a state this build does not know): sent, outcome
		// unknown. After a pending read this is unknown-after-acceptance:
		// Accepted stays, and it is never read as failed.
		f.Registrar = rUnknown
	}
}

// transferRecordWindow is how far before the submit a record still counts
// as a candidate when there is no ref: the registrar's creation times come
// in a zone it does not state, so a record made shortly before the submit
// cannot be told from one made just after.
const transferRecordWindow = 3 * time.Hour

// unpinnedTransferRecord picks this purchase's record from the domain's
// records when there is no ref (the request's answer was lost). The
// candidates are the records created since transferRecordWindow before the
// submit (a record with no creation time counts as one: it cannot be
// placed). No candidate: none yet. Exactly one, created at or after the
// submit, and not failed: ours. Anything else (one made before the submit, or two or more,
// as when an earlier failed transfer was made shortly before this one) is
// not ours to read, and leaves the outcome unknown for the operator.
func unpinnedTransferRecord(records []registrar.TransferStatus, submitted time.Time) (registrar.TransferStatus, bool) {
	// The registrar's times are to the second; the submit's is finer.
	submitted = submitted.Truncate(time.Second)
	from := submitted.Add(-transferRecordWindow)
	var candidates []registrar.TransferStatus
	for _, r := range records {
		if r.Created.IsZero() || !r.Created.Before(from) {
			candidates = append(candidates, r)
		}
	}
	switch {
	case len(candidates) == 0:
		return registrar.TransferStatus{State: registrar.TransferNone}, true
	case len(candidates) == 1 && !candidates[0].Created.IsZero() && !candidates[0].Created.Before(submitted) &&
		candidates[0].State != registrar.TransferFailed:
		// A new record starts requested (or, realtime, active). A failed
		// one is only believed through a ref: unpinned, it may be an
		// earlier transfer's, reported late, while this one's record has
		// not shown yet.
		return candidates[0], true
	}
	return registrar.TransferStatus{}, false
}

// transferPaymentReadDue says whether this pass reads the payment, given
// the facts after the registrar's read. Every pass while the Checkout is
// waiting for its authorisation (the webhook nudges a pass when it
// completes), while a money action is due or was just sent, and once the
// registrar's outcome is definite. While the payment only waits on the
// registrar (captured, or held for a transfer not yet seen accepted), it is
// read with the registrar's status, on that schedule.
func transferPaymentReadDue(f transferFacts, paymentIntent string, statusRead bool) bool {
	if paymentIntent == "" || statusRead {
		return true
	}
	switch reg := effectiveRegistrar(f); reg {
	case rPending, rUnknown:
		switch f.Payment {
		case pCaptured:
			return false
		case pAuthorised:
			// A capture is due once the transfer was seen accepted.
			return reg == rPending || f.Accepted
		}
	}
	return true
}

// gatherTransferPayment reads the Checkout. Before any authorisation an
// open session is pAwaiting whatever its PaymentIntent says (a declined
// card may be retried in it) and an expired one pCancelled. After: the
// recorded PaymentIntent's status, requires_payment_method reading as
// pFailed only once a capture was sent. A read not due
// (transferPaymentReadDue) keeps the payment as last read.
func (s *Server) gatherTransferPayment(ctx context.Context, p *DomainPurchase, o *transferObservation, now time.Time) {
	f := &o.facts
	if o.session != "" && !transferPaymentReadDue(*f, o.paymentIntent, o.statusRead) {
		return
	}
	if o.session == "" {
		switch {
		case p.CheckoutPrepared == nil:
			// No Checkout was ever asked for, so nothing can be authorised.
			f.Payment = pAwaiting
			if !now.Before(p.CheckoutExpires) {
				f.Payment = pCancelled
			}
			return
		case now.Before(p.CheckoutExpires):
			f.Payment = pAwaiting
			return
		case now.Before(p.CheckoutExpires.Add(transferCheckoutGrace)):
			f.Payment = pUnknown
			return
		}
		session, found, err := s.adoptTransferCheckout(ctx, p)
		if err != nil {
			log.Printf("console: transfer %s: checkout sessions: %v", p.ID, err)
			jobFailed(ctx, err)
			f.Payment = pUnknown
			return
		}
		if !found {
			f.Payment = pCancelled
			return
		}
		o.session = session
	}
	info, err := s.billing.cfg.Provider.PaymentCheckout(ctx, o.session)
	if err != nil {
		log.Printf("console: transfer %s: payment: %v", p.ID, err)
		jobFailed(ctx, err)
		f.Payment = pUnknown
		return
	}
	f.PaymentMismatch = false
	if o.paymentIntent == "" {
		switch {
		case info.Authorised && info.IntentStatus == "requires_capture" && info.PaymentIntent != "" && info.Currency == p.Currency && info.Amount == p.Amount:
			f.Payment, o.paymentIntent = pAuthorised, info.PaymentIntent
		case info.Authorised:
			// Authorised, but not for this purchase's amount and currency.
			f.Payment, f.PaymentMismatch = pUnknown, true
		case info.Status == "open":
			f.Payment = pAwaiting
		case info.Status == "expired", info.Status == "complete" && info.IntentStatus == "canceled":
			f.Payment = pCancelled
		default:
			f.Payment = pUnknown
		}
	} else if info.PaymentIntent != o.paymentIntent {
		f.Payment, f.PaymentMismatch = pUnknown, true
	} else {
		o.payment, o.paymentOK = info, true
		switch info.IntentStatus {
		case "requires_capture":
			f.Payment = pAuthorised
		case "succeeded":
			f.Payment = pCaptured
			if f.CapturedTotal == 0 {
				// What a refund gives back: the total, tax included.
				f.CapturedTotal = info.AmountTotal
			}
		case "canceled":
			f.Payment = pCancelled
		case "requires_payment_method":
			f.Payment = pUnknown
			if f.CaptureAttempted {
				f.Payment = pFailed
			}
		default:
			f.Payment = pUnknown
		}
	}
	if o.paymentIntent != "" {
		if !info.CaptureBefore.IsZero() {
			f.CaptureBefore = info.CaptureBefore.UTC()
		} else if f.CaptureBefore.IsZero() {
			f.CaptureBefore = p.CreatedAt.Add(transferCaptureFallback).UTC()
		}
	}
}

// adoptTransferCheckout finds the purchase's session among the customer's,
// for a Checkout whose create answer was lost and has since expired.
func (s *Server) adoptTransferCheckout(ctx context.Context, p *DomainPurchase) (string, bool, error) {
	b, err := s.store.BillingAccount(p.AccountID)
	if err != nil {
		return "", false, err
	}
	if b == nil {
		return "", false, errors.New("console: transfer: no billing account")
	}
	sessions, err := s.billing.cfg.Provider.CustomerCheckouts(ctx, b.Customer, time.Unix(0, 0))
	if err != nil {
		return "", false, err
	}
	for _, c := range sessions {
		if c.Customer == b.Customer && c.Reference == p.ID && c.ID != "" {
			return c.ID, true, nil
		}
	}
	return "", false, nil
}

// gatherTransferRefund reads the current refund attempt: by its ID, or,
// when the create answer was lost, from the PaymentIntent's refunds tagged
// with this purchase and this attempt (other attempts, failed ones among
// them, are ignored). Succeeded counts only for the full captured amount
// and currency.
func (s *Server) gatherTransferRefund(ctx context.Context, p *DomainPurchase, o *transferObservation) {
	f := &o.facts
	if f.RefundAttempt < 1 {
		return
	}
	provider := s.billing.cfg.Provider
	var r billing.RefundInfo
	if f.RefundID != "" {
		got, err := provider.Refund(ctx, f.RefundID)
		if err != nil {
			log.Printf("console: transfer %s: refund: %v", p.ID, err)
			jobFailed(ctx, err)
			f.Refund = fPending
			return
		}
		r = got
	} else {
		list, err := provider.Refunds(ctx, o.paymentIntent)
		if err != nil {
			log.Printf("console: transfer %s: refunds: %v", p.ID, err)
			jobFailed(ctx, err)
			f.Refund = fPending
			return
		}
		found := false
		for _, c := range list {
			if c.Purchase == p.ID && c.Attempt == f.RefundAttempt && c.ID != "" {
				r, found = c, true
			}
		}
		if !found {
			// None made for this attempt: refused outright (recorded when
			// its create was refused), else not sent or not answered yet.
			f.Refund = fNone
			if f.RefundReason == refundRefused {
				f.Refund = fFailed
			}
			return
		}
		f.RefundID, f.RefundReason = r.ID, ""
	}
	// A refund made for the attempt ends a run of refused creates, and of
	// failed sends.
	f.RefundRefusals, f.RefundMismatch, f.RefundSend = 0, false, transferSends{}
	switch r.Status {
	case billing.RefundSucceeded:
		f.Refund = fPending
		if o.paymentOK && r.PaymentIntent == o.paymentIntent && r.Amount == o.payment.AmountTotal && r.Currency == o.payment.Currency {
			f.Refund = fSucceeded
		} else if o.paymentOK {
			// Never read as refunded; the operator is alerted, then daily.
			f.RefundMismatch = true
			err := fmt.Errorf("console: transfer %s: refund %s is not the full capture", p.ID, r.ID)
			log.Print(err)
			jobFailed(ctx, err)
		}
	case billing.RefundFailed, billing.RefundCanceled:
		f.Refund = fFailed
	default:
		f.Refund = fPending
	}
}

// transferLiveState is the live state that names where the facts stand.
func transferLiveState(f transferFacts, current PurchaseState) PurchaseState {
	switch effectiveRegistrar(f) {
	case rNotSent:
		if f.Payment == pAuthorised {
			return PurchaseAuthorised
		}
	case rUnknown:
		return PurchaseTransferSubmitting
	case rPending, rCompleted:
		return PurchaseTransferPending
	case rFailed:
		if f.Payment == pCaptured {
			return PurchaseTransferRefunding
		}
	}
	return current
}

// recordTransfer writes the observation, and whatever extra sets, in one CAS
// move to to. A definite registrar outcome already recorded stands (I9).
func (s *Server) recordTransfer(ctx context.Context, p *DomainPurchase, o *transferObservation, to PurchaseState, extra func(*DomainPurchase)) error {
	facts := cloneTransferFacts(o.facts)
	facts.Now = time.Time{}
	if stored := p.Facts.Registrar; stored == rCompleted || stored == rFailed {
		facts.Registrar, facts.RegistrarReason, facts.Completed = stored, p.Facts.RegistrarReason, p.Facts.Completed
	}
	return s.movePurchase(ctx, p, to, func(q *DomainPurchase) {
		q.Facts = cloneTransferFacts(facts)
		q.NextStatusAt, q.PaymentIntent, q.CheckoutSession = o.nextStatusAt, o.paymentIntent, o.session
		if extra != nil {
			extra(q)
		}
	})
}

// recordTransferIfChanged records the observation only when it differs
// from what is stored, so a quiet pass writes nothing.
func (s *Server) recordTransferIfChanged(ctx context.Context, p *DomainPurchase, o *transferObservation) error {
	to := transferLiveState(o.facts, p.State)
	if to == p.State && sameTransferRecord(p, o) {
		return nil
	}
	return s.recordTransfer(ctx, p, o, to, nil)
}

func sameTransferRecord(p *DomainPurchase, o *transferObservation) bool {
	type rec struct {
		Facts                  transferFacts
		NextStatusAt           time.Time
		PaymentIntent, Session string
	}
	stored, _ := json.Marshal(rec{p.Facts, p.NextStatusAt, p.PaymentIntent, p.CheckoutSession})
	seen, _ := json.Marshal(rec{o.facts, o.nextStatusAt, o.paymentIntent, o.session})
	return string(stored) == string(seen)
}

// actTransfer does d's one action under the purchase's CAS, then records.
func (s *Server) actTransfer(ctx context.Context, acct *Account, p *DomainPurchase, o *transferObservation, d transferDecision) error {
	provider := s.billing.cfg.Provider
	switch d.Action {
	case aWait:
		return s.recordTransferIfChanged(ctx, p, o)
	case aSubmit:
		return s.submitTransfer(ctx, p, o)
	case aCapture:
		return s.captureTransfer(ctx, p, o)
	case aCancelAuthorisation:
		return s.boundedSend(ctx, p, o, "cancel", &o.facts.Cancel, func(key string) (billing.Prepared, error) {
			return provider.PrepareCancelPayment(o.paymentIntent, key)
		})
	case aExpireCheckout:
		if o.session == "" {
			return fmt.Errorf("console: transfer %s: no Checkout to expire", p.ID)
		}
		return s.boundedSend(ctx, p, o, "expire", &o.facts.Expire, func(key string) (billing.Prepared, error) {
			return provider.PrepareExpire(o.session, key)
		})
	case aCreateRefund:
		return s.refundTransfer(ctx, p, o, d)
	case aRecordDone, aRecordUnpaid:
		return s.completeTransfer(ctx, p, o, d)
	case aFinishFailed:
		reason := ""
		if d.Terminal == PurchaseFailed {
			reason = o.facts.RegistrarReason
		}
		// The owner's email, when one is owed, is in the facts this move
		// records, and goes out with the delivery that follows.
		if err := s.recordTransfer(ctx, p, o, d.Terminal, func(q *DomainPurchase) { q.Reason = reason }); err != nil {
			return err
		}
		return transferStep("finish:moved")
	}
	return fmt.Errorf("console: transfer %s: no such action %v", p.ID, d.Action)
}

// captureTransfer sends the capture. CaptureAttempted is recorded before
// the send (only then can requires_payment_method read as a failed
// capture). A failed send is counted, with its kind, apart from the payment
// outcome, which only the next read decides, and sets the next-send time
// (nextCaptureAt); an answer the provider keeps under the key moves the key
// on (transferSendKey). A send that succeeded waits the schedule's first
// step too, so a read that has not caught up yet does not resend each pass.
func (s *Server) captureTransfer(ctx context.Context, p *DomainPurchase, o *transferObservation) error {
	provider := s.billing.cfg.Provider
	f := &o.facts
	f.CaptureAttempted = true
	if err := s.recordTransferIfChanged(ctx, p, o); err != nil {
		return err
	}
	if err := transferStep("capture:recorded"); err != nil {
		return err
	}
	prepared, err := provider.PrepareCapture(o.paymentIntent, transferSendKey(p.ID, "capture", f.CaptureKey))
	if err == nil {
		_, err = provider.Send(ctx, prepared)
	}
	if transferPassStopped(err) {
		return err
	}
	if err != nil {
		f.CaptureFailures = min(f.CaptureFailures+1, len(transferSendSchedule))
		f.CaptureError = captureErrorKind(err)
		f.CaptureNextAt = nextCaptureAt(f.Now, f.CaptureFailures, f.CaptureBefore)
		if sendAnswerKept(err) {
			f.CaptureKey++
		}
		return errors.Join(err, s.recordTransferIfChanged(ctx, p, o))
	}
	f.CaptureFailures, f.CaptureError, f.CaptureNextAt = 0, "", f.Now.Add(transferSendSchedule[0])
	return s.recordTransferIfChanged(ctx, p, o)
}

// boundedSend is the release of the hold or the Checkout's expiry: Asked is
// recorded, then the send, counted as the capture's is (noteSend). The next
// read, never the answer, says what happened.
func (s *Server) boundedSend(ctx context.Context, p *DomainPurchase, o *transferObservation, verb string, sends *transferSends, prepare func(key string) (billing.Prepared, error)) error {
	sends.Asked = true
	if err := s.recordTransferIfChanged(ctx, p, o); err != nil {
		return err
	}
	if err := transferStep(verb + ":recorded"); err != nil {
		return err
	}
	provider := s.billing.cfg.Provider
	prepared, err := prepare(transferSendKey(p.ID, verb, sends.Key))
	if err == nil {
		_, err = provider.Send(ctx, prepared)
	}
	if transferPassStopped(err) {
		return err
	}
	noteSend(sends, o.facts.Now, err)
	return errors.Join(err, s.recordTransferIfChanged(ctx, p, o))
}

// noteSend records a send's answer: a failure counts (capped at the
// schedule's length), names its kind and waits out the backoff, and an
// answer kept under the key moves the key on; a success clears the count
// and waits the first step, for the read to catch up.
func noteSend(sends *transferSends, now time.Time, err error) {
	if err == nil {
		sends.Failures, sends.Error, sends.NextAt = 0, "", now.Add(transferSendSchedule[0])
		return
	}
	sends.Failures = min(sends.Failures+1, len(transferSendSchedule))
	sends.Error = captureErrorKind(err)
	sends.NextAt = now.Add(transferSendBackoff(sends.Failures))
	if sendAnswerKept(err) {
		sends.Key++
	}
}

// transferSendKey is a capture, release or expiry's idempotency key: the
// purchase and the verb, then the key's number after the first. The
// provider keeps a request's answer under its key for at least 24 hours,
// a 500 included, so after such an answer a resend under the same key would
// only replay it: the number moves on instead. A new key cannot do the
// thing twice: the provider refuses to capture or release a PaymentIntent
// already captured or released, and to expire a session that is not open.
func transferSendKey(id, verb string, n int) string {
	if n == 0 {
		return id + ":" + verb
	}
	return fmt.Sprintf("%s:%s:%d", id, verb, n)
}

// sendAnswerKept says whether the provider stores err's answer under the
// key (fact 5 and the executed refusals): a 5xx, a refusal or a decline. A
// lost answer, a 409 in flight or a 429 is resent under the same key.
func sendAnswerKept(err error) bool {
	return errors.Is(err, billing.ErrIndeterminate) || errors.Is(err, billing.ErrRefused) || errors.Is(err, billing.ErrPaymentFailed)
}

// captureErrorKind names a capture send's failure for the record.
func captureErrorKind(err error) string {
	for _, c := range []struct {
		err  error
		kind string
	}{
		{billing.ErrRefused, "refused"}, {billing.ErrPaymentFailed, "payment_failed"}, {billing.ErrNotExecuted, "not_executed"},
		{billing.ErrInFlight, "in_flight"}, {billing.ErrNoResponse, "no_response"}, {billing.ErrIndeterminate, "indeterminate"},
	} {
		if errors.Is(err, c.err) {
			return c.kind
		}
	}
	return "other"
}

// submitTransfer sends the transfer request at most once. The move to
// transfer_submitting records the submit (rUnknown) and clears the auth
// code first; the request is then sent from memory. After that move,
// nothing ever sends it again: a crash or an ambiguous answer is settled
// only by a status read or an operator. A definite refusal is recorded as
// rFailed with its reason, and stays.
func (s *Server) submitTransfer(ctx context.Context, p *DomainPurchase, o *transferObservation) error {
	req := registrar.TransferRequest{Domain: p.Domain, AuthCode: p.AuthCode, OwnerHandle: p.OwnerHandle, Key: p.ID, Nameservers: slices.Clone(p.Nameservers)}
	if req.AuthCode == "" || req.OwnerHandle == "" || len(req.Nameservers) == 0 || o.paymentIntent == "" {
		return fmt.Errorf("console: transfer %s: not ready to submit", p.ID)
	}
	o.facts.Registrar, o.facts.SubmittedAt = rUnknown, o.facts.Now
	o.nextStatusAt = time.Time{} // the next pass reads the status
	if err := s.recordTransfer(ctx, p, o, PurchaseTransferSubmitting, nil); err != nil {
		return err
	}
	if err := transferStep("submit:recorded"); err != nil {
		return err
	}
	st, err := s.cfg.Registrar.RequestTransfer(ctx, req)
	req.AuthCode = ""
	if stepErr := transferStep("submit:sent"); stepErr != nil {
		return stepErr
	}
	if err == nil {
		if st.Ref == "" {
			return nil
		}
		// The record's identity, not its outcome: reads name it from now on.
		o.facts.TransferRef = st.Ref
		return s.recordTransfer(ctx, p, o, PurchaseTransferSubmitting, nil)
	}
	if !errors.Is(err, registrar.ErrRefused) {
		return err
	}
	log.Printf("console: transfer %s: refused at submit (%s)", p.ID, st.Reason)
	o.facts.Registrar, o.facts.RegistrarReason = rFailed, st.Reason
	return s.recordTransfer(ctx, p, o, PurchaseTransferSubmitting, nil)
}

// refundTransfer sends refund attempt n. A new attempt is persisted first:
// one move sets the attempt, clears the refund ID and stores the prepared
// request, and only then is it sent (the persist-before-send contract). The
// current attempt again, when no refund for it is listed, resends its
// stored request verbatim.
func (s *Server) refundTransfer(ctx context.Context, p *DomainPurchase, o *transferObservation, d transferDecision) error {
	provider := s.billing.cfg.Provider
	n := d.RefundAttempt
	if n != o.facts.RefundAttempt || p.RefundPrepared == nil {
		prepared, err := provider.PrepareRefund(o.paymentIntent, p.ID, n, fmt.Sprintf("%s:refund:%d", p.ID, n))
		if err != nil {
			return err
		}
		o.facts.RefundAttempt, o.facts.RefundID, o.facts.Refund, o.facts.RefundReason = n, "", fNone, ""
		o.facts.RefundSend = transferSends{}
		if err := s.recordTransfer(ctx, p, o, transferLiveState(o.facts, p.State), func(q *DomainPurchase) { q.RefundPrepared = &prepared }); err != nil {
			return err
		}
	} else if err := s.recordTransferIfChanged(ctx, p, o); err != nil {
		return err
	}
	if err := transferStep("refund:recorded"); err != nil {
		return err
	}
	res, err := provider.Send(ctx, *p.RefundPrepared)
	if stepErr := transferStep("refund:sent"); stepErr != nil {
		return stepErr
	}
	if errors.Is(err, billing.ErrRefused) {
		// Refused outright: nothing was made, and resending the same request
		// gets the same answer. Recorded on this attempt; the next one waits
		// out the backoff (decideTransfer) and the operator is alerted
		// through the refused alerts (no failed-refund alert is owed for it).
		o.facts.Refund, o.facts.RefundReason, o.facts.RefundFailedAt = fFailed, refundRefused, o.facts.Now
		o.facts.RefundRefusals++
		o.facts.RefundSend = transferSends{}
		return errors.Join(err, s.recordTransfer(ctx, p, o, transferLiveState(o.facts, p.State), nil))
	}
	if transferPassStopped(err) {
		return err
	}
	// Any other answer is counted and waits out the backoff, as the
	// capture's does, but the key stays: the attempt's stored request is
	// resent verbatim, never under a new key. Only a new attempt (after this
	// one's refund is read failed) is a new request, and before every send
	// the list read has found no refund made for this attempt, so a create
	// whose answer was lost is read, not made twice. After a 500 kept under
	// the key, the resends replay it until the provider drops the key (after
	// 24 hours), while the refund-failing alert tells the operator.
	refundSends := o.facts.RefundSend
	noteSend(&refundSends, o.facts.Now, err)
	refundSends.Key = 0
	o.facts.RefundSend = refundSends
	if err != nil {
		return errors.Join(err, s.recordTransferIfChanged(ctx, p, o))
	}
	if res.Refund == nil || res.Refund.ID == "" {
		return s.recordTransferIfChanged(ctx, p, o)
	}
	o.facts.RefundID, o.facts.RefundRefusals = res.Refund.ID, 0
	return s.recordTransfer(ctx, p, o, transferLiveState(o.facts, p.State), nil)
}

// completeTransfer records the registration (no zone: the domain's DNS
// stays where it is) and ends the purchase done or, with nothing captured,
// unpaid with Carloku's renewal off. The owner's email (and, unpaid, the
// operator's page) are owed in the facts the terminal move records, and go
// out with the delivery that follows, or a later one. A crash between the
// registration and the move is replayed by the next pass, which finds the
// same registration.
func (s *Server) completeTransfer(ctx context.Context, p *DomainPurchase, o *transferObservation, d transferDecision) error {
	r := *o.facts.Completed
	paid := d.Action == aRecordDone
	if err := s.recordPurchaseRegistration(ctx, p, r, "", paid); err != nil {
		return err
	}
	if !paid {
		if _, err := s.store.db.ExecContext(ctx, `UPDATE domain_registrations SET auto_renew=0 WHERE domain=? AND account_id=? AND registrar_id=?`, p.Domain, p.AccountID, r.RegistrarID); err != nil {
			return err
		}
	}
	if err := transferStep("complete:recorded"); err != nil {
		return err
	}
	if err := s.recordTransfer(ctx, p, o, d.Terminal, func(q *DomainPurchase) { q.RegistrarID = r.RegistrarID; q.Reason = "" }); err != nil {
		return err
	}
	return transferStep("complete:moved")
}
