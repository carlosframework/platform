package console

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// decideTransfer is the only place that chooses a transfer's next action or
// terminal state, and which operator alerts are due. It is pure: the engine
// (domaintransfer.go) gathers the facts, calls it, performs the one action
// it names, records the result, then delivers the alerts. The next pass's
// facts, never an action's reply, say what happened.
//
// The money action and the alerts are independent: alerts are due whatever
// the action (a capture waiting out its backoff does not hold them back),
// and delivering them never changes settlement. Every send's backoff is a
// fact (its next-send time): a send is chosen only once that time has come,
// and until then the pass waits, reading and alerting as usual.
func decideTransfer(f transferFacts) transferDecision {
	d := decideTransferMoney(f)
	d.Alerts = dueTransferAlerts(f)
	return d
}

// transferAction is the one money or settlement step a pass takes.
type transferAction int

const (
	aWait transferAction = iota
	aSubmit
	aCapture
	aCancelAuthorisation
	aCreateRefund
	aRecordDone
	aRecordUnpaid
	aFinishFailed
	aExpireCheckout
)

var transferActionNames = []string{
	aWait: "wait", aSubmit: "submit", aCapture: "capture", aCancelAuthorisation: "cancel-authorisation",
	aCreateRefund: "create-refund", aRecordDone: "record-done", aRecordUnpaid: "record-unpaid",
	aFinishFailed: "finish-failed", aExpireCheckout: "expire-checkout",
}

func (a transferAction) String() string {
	if a < 0 || int(a) >= len(transferActionNames) {
		return fmt.Sprintf("action(%d)", int(a))
	}
	return transferActionNames[a]
}

type transferDecision struct {
	Action transferAction
	// Terminal is the state the action ends the purchase in; "" unless it
	// does.
	Terminal PurchaseState
	// RefundAttempt is, for aCreateRefund, the attempt to send: the current
	// one again while no answer for it exists (its stored request is
	// resent), or the next after a failed one. A failed attempt is never
	// sent again.
	RefundAttempt int
	// Alerts is every scheduled operator alert due now and not yet
	// delivered, in schedule order.
	Alerts []string
}

// The operator alert kinds, the keys of transferFacts.Alerts. The scheduled
// ones are due from the facts (dueTransferAlerts); the owed ones are made
// due by a transition (owedNotices).
const (
	alertUnknown24h     = "24h-unknown"      // the outcome is still unknown a day after it became unknown
	alertLapse          = "lapse"            // an authorised hold lapses within a day
	alertUnknownWeekly  = "weekly-unknown"   // weekly while the outcome stays unknown
	alertCaptureRefused = "capture-refused"  // accepted, but the capture was refused or the hold ended
	alertCaptureFailing = "capture-failing"  // capture sends keep failing while the hold is in place: then daily
	alertCancelFailing  = "cancel-failing"   // sends releasing the hold keep failing while it is in place: then daily
	alertRefundFailing  = "refund-failing"   // refund create sends keep failing (not refused): then daily
	alertNoticeDropped  = "notice-dropped:"  // + the notice kind: it could not reach someone and was given up (owed)
	alertRefundFailed   = "refund-failed:"   // + the attempt number: a refund attempt failed (owed)
	alertRefundRefused  = "refund-refused"   // the provider refuses the refund create: at once, then daily
	alertRefundMismatch = "refund-mismatch"  // a refund succeeded that is not the full capture: then daily
	alertPaymentWrong   = "payment-mismatch" // before submit, an authorisation that is not this purchase's
	alertUnpaid         = "unpaid"           // completed with nothing captured (owed)

	// The owner's emails (owed).
	noticeOwnerDone   = "owner-done"
	noticeOwnerUnpaid = "owner-unpaid"
	noticeOwnerFailed = "owner-failed"
)

// refundRefused is RefundReason for a create the provider refused outright.
const refundRefused = "refused"

const (
	transferUnknownAlertAfter   = 24 * time.Hour
	transferLapseAlertBefore    = 24 * time.Hour
	transferUnknownRepeat       = 7 * 24 * time.Hour
	transferDailyRepeat         = 24 * time.Hour
	transferCaptureFailingAfter = 3
	// transferSendFailingAfter is how many cancel or refund sends fail in a
	// row before their failing alert, as for the capture.
	transferSendFailingAfter = transferCaptureFailingAfter
	// transferCaptureLastDayWait caps the capture's backoff in the hold's
	// last day, so it is tried often until the hold lapses.
	transferCaptureLastDayWait = 30 * time.Minute
	refundRefusedAlertEvery    = transferDailyRepeat
	// refundRefusedOutsideAfter is how many refused refund creates the
	// operator waits for before recording a refund made another way.
	refundRefusedOutsideAfter = 3
)

// effectiveRegistrar is the registrar outcome decideTransfer acts on: an
// operator's resolution of an unknown transfer stands in for the answer the
// registrar never gave.
func effectiveRegistrar(f transferFacts) registrarOutcome {
	if f.Registrar == rUnknown {
		switch f.Resolution {
		case transferResolvedFailed:
			return rFailed
		case transferResolvedCompleted:
			return rCompleted
		}
	}
	return f.Registrar
}

// The operator resolutions (transferFacts.Resolution).
const (
	transferResolvedFailed    = "failed"
	transferResolvedCompleted = "completed"
	// transferResolvedRefundedOutside is the resolve door's outcome for a
	// failed, captured transfer whose refund the provider keeps refusing:
	// the operator has refunded the customer another way. It is recorded as
	// Facts.RefundedOutside, never as a Resolution: the transfer's outcome
	// stays what the registrar (or the operator) said.
	transferResolvedRefundedOutside = "refunded_outside"
)

func decideTransferMoney(f transferFacts) transferDecision {
	wait := transferDecision{Action: aWait}
	switch effectiveRegistrar(f) {
	case rNotSent:
		switch f.Payment {
		case pAwaiting:
			// Checkout is open; a declined card may still be retried in it.
			// Past its expiry on the console's clock, the provider is asked
			// to end it: only its word (an expired session) ends the
			// purchase, so a customer who paid in the gap is never stranded
			// with a hold.
			if !f.CheckoutExpires.IsZero() && !f.Now.Before(f.CheckoutExpires) {
				return sendWhenDue(f, f.Expire.NextAt, transferDecision{Action: aExpireCheckout})
			}
		case pAuthorised:
			if f.Expire.Asked {
				// Authorised in the gap after the console asked the provider
				// to end the Checkout: the purchase was already ending, so the
				// hold is released and it ends expired.
				return sendWhenDue(f, f.Cancel.NextAt, transferDecision{Action: aCancelAuthorisation})
			}
			return transferDecision{Action: aSubmit}
		case pCancelled:
			// Nothing was sent and nothing taken.
			return transferDecision{Action: aFinishFailed, Terminal: PurchaseExpired}
		}
	case rUnknown:
		// Never settled blind. A transfer the registrar was seen to accept
		// is captured as an accepted one is; nothing else moves money.
		if f.Accepted && f.Payment == pAuthorised {
			return sendWhenDue(f, f.CaptureNextAt, transferDecision{Action: aCapture})
		}
	case rPending:
		if f.Payment == pAuthorised {
			return sendWhenDue(f, f.CaptureNextAt, transferDecision{Action: aCapture})
		}
	case rCompleted:
		switch f.Payment {
		case pCaptured:
			if f.Completed != nil {
				return transferDecision{Action: aRecordDone, Terminal: PurchaseDone}
			}
		case pAuthorised:
			return sendWhenDue(f, f.CaptureNextAt, transferDecision{Action: aCapture})
		case pCancelled, pFailed:
			if f.Completed != nil {
				return transferDecision{Action: aRecordUnpaid, Terminal: PurchaseUnpaid}
			}
		}
	case rFailed:
		switch f.Payment {
		case pAuthorised:
			return sendWhenDue(f, f.Cancel.NextAt, transferDecision{Action: aCancelAuthorisation})
		case pCancelled, pFailed:
			return transferDecision{Action: aFinishFailed, Terminal: PurchaseFailed}
		case pCaptured:
			if f.RefundedOutside {
				// The operator refunded the customer another way.
				return transferDecision{Action: aFinishFailed, Terminal: PurchaseFailed}
			}
			switch f.Refund {
			case fNone:
				// The current attempt again (its stored request, same key)
				// once its send's backoff is over.
				return sendWhenDue(f, f.RefundSend.NextAt, transferDecision{Action: aCreateRefund, RefundAttempt: max(f.RefundAttempt, 1)})
			case fFailed:
				if f.RefundReason == refundRefused {
					// Refused outright: the next attempt waits out the backoff;
					// the refused alerts tell the operator meanwhile.
					if f.Now.Before(f.RefundFailedAt.Add(refundRefusedBackoff(f.RefundRefusals))) {
						return wait
					}
				}
				// A new attempt; the failed one is owed its alert.
				return transferDecision{Action: aCreateRefund, RefundAttempt: f.RefundAttempt + 1}
			case fSucceeded:
				return transferDecision{Action: aFinishFailed, Terminal: PurchaseFailed}
			}
		}
	}
	return wait
}

// sendWhenDue is d once the send's next-send time has come, else a wait.
func sendWhenDue(f transferFacts, nextAt time.Time, d transferDecision) transferDecision {
	if f.Now.Before(nextAt) {
		return transferDecision{Action: aWait}
	}
	return d
}

// transferSendSchedule is the wait after the nth money send in a row fails
// (capture, release of the hold, refund create, Checkout expiry): 1 min,
// 5 min, 30 min, 1 h, then 6 h for good.
var transferSendSchedule = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, time.Hour, 6 * time.Hour}

// transferSendBackoff is the wait after failures sends failed in a row.
func transferSendBackoff(failures int) time.Duration {
	if failures < 1 {
		return 0
	}
	return transferSendSchedule[min(failures, len(transferSendSchedule))-1]
}

// nextCaptureAt is when a capture that just failed for the nth time in a
// row may be sent again: the backoff, but no more than
// transferCaptureLastDayWait in the hold's last day, so the capture stays
// well inside the hold window.
func nextCaptureAt(now time.Time, failures int, captureBefore time.Time) time.Time {
	wait := transferSendBackoff(failures)
	if !captureBefore.IsZero() && !now.Before(captureBefore.Add(-transferLapseAlertBefore)) {
		wait = min(wait, transferCaptureLastDayWait)
	}
	return now.Add(wait)
}

// noticeBackoff is the wait after the nth failed try of a notice of kind.
// An owner email waits 1 h, 6 h, then daily. An operator alert (scheduled
// or owed) waits at most transferAlertRetryMax, so a lapse alert, say,
// never lands after the hold it warns of has lapsed.
func noticeBackoff(kind string, failures int) time.Duration {
	if !strings.HasPrefix(kind, "owner-") {
		return transferAlertRetryMax
	}
	switch {
	case failures <= 1:
		return time.Hour
	case failures == 2:
		return 6 * time.Hour
	}
	return 24 * time.Hour
}

// transferAlertRetryMax is the longest an operator alert that failed to go
// out waits before it is tried again.
const transferAlertRetryMax = time.Hour

// dueTransferAlerts is every scheduled alert that is due and not yet
// delivered:
//   - an unknown outcome: a day after it became unknown, then weekly after
//     that first alert;
//   - any authorised hold, whatever the registrar outcome: a day before it
//     lapses, once;
//   - capture sends failing three times in a row while the hold is in
//     place: then daily; the same for the sends releasing it;
//   - refund create sends failing three times in a row (not refused):
//     then daily;
//   - an accepted transfer whose capture was refused or whose hold ended:
//     once;
//   - refund creates refused outright: at the first refusal of a run, then
//     daily;
//   - a refund that succeeded for less than the capture: then daily;
//   - before submit, an authorisation that is not this purchase's: once.
func dueTransferAlerts(f transferFacts) []string {
	var due []string
	sent := func(kind string) bool { return !f.Alerts[kind].IsZero() }
	daily := func(kind string) bool {
		last := f.Alerts[kind]
		return last.IsZero() || !f.Now.Before(last.Add(transferDailyRepeat))
	}
	reg := effectiveRegistrar(f)
	if reg == rUnknown {
		since := f.UnknownSince
		if since.IsZero() {
			since = f.SubmittedAt // recorded before UnknownSince was
		}
		// Alerts from an earlier stretch of unknown do not count.
		first := f.Alerts[alertUnknown24h]
		if first.Before(since) {
			first = time.Time{}
		}
		if !since.IsZero() && first.IsZero() && !f.Now.Before(since.Add(transferUnknownAlertAfter)) {
			due = append(due, alertUnknown24h)
		}
		if !first.IsZero() {
			last := first
			if weekly := f.Alerts[alertUnknownWeekly]; weekly.After(last) {
				last = weekly
			}
			if !f.Now.Before(last.Add(transferUnknownRepeat)) {
				due = append(due, alertUnknownWeekly)
			}
		}
	}
	if f.Payment == pAuthorised && !f.CaptureBefore.IsZero() && !f.Now.Before(f.CaptureBefore.Add(-transferLapseAlertBefore)) && !sent(alertLapse) {
		due = append(due, alertLapse)
	}
	if f.Payment == pAuthorised && f.CaptureFailures >= transferCaptureFailingAfter && daily(alertCaptureFailing) {
		due = append(due, alertCaptureFailing)
	}
	if f.Payment == pAuthorised && f.Cancel.Failures >= transferSendFailingAfter && daily(alertCancelFailing) {
		due = append(due, alertCancelFailing)
	}
	accepted := reg == rPending || (reg == rUnknown && f.Accepted)
	if accepted && (f.Payment == pFailed || f.Payment == pCancelled) && !sent(alertCaptureRefused) {
		due = append(due, alertCaptureRefused)
	}
	if reg == rFailed && f.Payment == pCaptured {
		if f.Refund == fFailed && f.RefundReason == refundRefused {
			// At the first refusal of a run of them, then daily while it lasts.
			last := f.Alerts[alertRefundRefused]
			if last.IsZero() || (f.RefundRefusals == 1 && last.Before(f.RefundFailedAt)) || !f.Now.Before(last.Add(refundRefusedAlertEvery)) {
				due = append(due, alertRefundRefused)
			}
		}
		if f.RefundMismatch && daily(alertRefundMismatch) {
			due = append(due, alertRefundMismatch)
		}
		if f.RefundSend.Failures >= transferSendFailingAfter && daily(alertRefundFailing) {
			due = append(due, alertRefundFailing)
		}
	}
	if f.PaymentMismatch && f.Registrar == rNotSent && !sent(alertPaymentWrong) {
		due = append(due, alertPaymentWrong)
	}
	return due
}

// owedNotices adds to f.Owed the notices the decision's transition makes
// due, so they are recorded in the same move as the transition:
//   - a refund attempt seen failed (not refused): its alert;
//   - done: the owner's email;
//   - unpaid: the operator's page and the owner's email;
//   - failed after submit: the owner's email.
//
// A notice already owed keeps its first time.
func owedNotices(f *transferFacts, d transferDecision) {
	owe := func(kind string) {
		if f.Owed == nil {
			f.Owed = map[string]time.Time{}
		}
		if f.Owed[kind].IsZero() {
			f.Owed[kind] = f.Now
		}
	}
	if f.Refund == fFailed && f.RefundReason != refundRefused && f.RefundAttempt >= 1 {
		owe(refundFailedAlert(f.RefundAttempt))
	}
	switch d.Terminal {
	case PurchaseDone:
		owe(noticeOwnerDone)
	case PurchaseUnpaid:
		owe(alertUnpaid)
		owe(noticeOwnerUnpaid)
	case PurchaseFailed:
		if effectiveRegistrar(*f) == rFailed {
			owe(noticeOwnerFailed)
		}
	}
}

// outstandingNotices is f's owed notices not yet delivered (nor given up),
// oldest first.
func outstandingNotices(f transferFacts) []string {
	var out []string
	for kind := range f.Owed {
		if f.Alerts[kind].IsZero() && f.Dropped[kind].IsZero() {
			out = append(out, kind)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := f.Owed[a].Compare(f.Owed[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return out
}

// refundRefusedBackoff is the wait after the nth refund create refused in a
// row: 1 h, then 6 h, then 24 h.
func refundRefusedBackoff(refusals int) time.Duration {
	switch {
	case refusals <= 1:
		return time.Hour
	case refusals == 2:
		return 6 * time.Hour
	}
	return 24 * time.Hour
}

func refundFailedAlert(attempt int) string { return fmt.Sprintf("%s%d", alertRefundFailed, attempt) }
