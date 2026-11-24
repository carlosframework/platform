package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
)

var decideBase = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

// quietFacts are facts at a moment no alert is due: an hour after submit,
// Checkout still open, the authorisation days from lapsing.
func quietFacts(reg registrarOutcome, pay paymentOutcome, refund refundOutcome) transferFacts {
	f := transferFacts{Registrar: reg, Payment: pay, Refund: refund,
		Now: decideBase, CheckoutExpires: decideBase.Add(30 * time.Minute), CaptureBefore: decideBase.Add(5 * 24 * time.Hour)}
	if reg != rNotSent {
		f.SubmittedAt = decideBase.Add(-time.Hour)
	}
	if reg == rUnknown {
		f.UnknownSince = f.SubmittedAt
	}
	if reg == rCompleted {
		f.Completed = &registrar.Registered{Domain: "shop.com", RegistrarID: "r1", Expires: decideBase.AddDate(1, 0, 0)}
	}
	if pay == pCaptured || pay == pFailed {
		f.CaptureAttempted = true
	}
	if refund != fNone {
		f.RefundAttempt = 1
	}
	return f
}

type decideKey struct {
	reg    registrarOutcome
	pay    paymentOutcome
	refund refundOutcome
}

func TestDecideTransferTable(t *testing.T) {
	type row struct {
		name     string
		facts    transferFacts
		action   transferAction
		terminal PurchaseState
		attempt  int
		alerts   string // the due alerts, space-separated
		owed     string // what owedNotices adds, space-separated
	}
	expired := quietFacts(rNotSent, pAwaiting, fNone)
	expired.Now = expired.CheckoutExpires
	resolvedFailed := quietFacts(rUnknown, pAuthorised, fNone)
	resolvedFailed.Resolution = transferResolvedFailed
	resolvedCaptured := quietFacts(rUnknown, pCaptured, fNone)
	resolvedCaptured.Resolution = transferResolvedFailed
	resolvedDone := quietFacts(rUnknown, pCaptured, fNone)
	resolvedDone.Resolution = transferResolvedCompleted
	resolvedDone.Completed = &registrar.Registered{Domain: "shop.com", RegistrarID: "r1"}
	resolvedUnpaid := resolvedDone
	resolvedUnpaid.Payment = pCancelled
	acceptedUnknown := quietFacts(rUnknown, pAuthorised, fNone)
	acceptedUnknown.Accepted = true
	emptyReason := quietFacts(rFailed, pCaptured, fNone)
	emptyReason.RegistrarReason = ""
	resend := quietFacts(rFailed, pCaptured, fNone)
	resend.RefundAttempt = 2
	pendingRefused := quietFacts(rPending, pFailed, fNone)
	pendingRefusedAlerted := pendingRefused
	pendingRefusedAlerted.Alerts = map[string]time.Time{alertCaptureRefused: decideBase}
	outside := quietFacts(rFailed, pCaptured, fFailed)
	outside.RefundReason, outside.RefundRefusals, outside.RefundFailedAt = refundRefused, 3, decideBase
	outside.Alerts = map[string]time.Time{alertRefundRefused: decideBase}
	outside.RefundedOutside = true
	// Alerts beside a money action: an accepted transfer whose capture keeps
	// failing, its hold lapsing within the day.
	captureStuck := quietFacts(rPending, pAuthorised, fNone)
	captureStuck.CaptureFailures, captureStuck.CaptureBefore = 3, decideBase.Add(20*time.Hour)
	captureStuckAlerted := captureStuck
	captureStuckAlerted.Alerts = map[string]time.Time{alertLapse: decideBase.Add(-time.Hour), alertCaptureFailing: decideBase.Add(-23 * time.Hour)}
	captureStuckDaily := captureStuckAlerted
	captureStuckDaily.Alerts = map[string]time.Time{alertLapse: decideBase.Add(-time.Hour), alertCaptureFailing: decideBase.Add(-24 * time.Hour)}
	twoFailures := quietFacts(rPending, pAuthorised, fNone)
	twoFailures.CaptureFailures = 2
	notSentLapse := quietFacts(rNotSent, pAuthorised, fNone)
	notSentLapse.CaptureBefore = decideBase.Add(time.Hour)
	mismatch := quietFacts(rFailed, pCaptured, fPending)
	mismatch.RefundMismatch = true
	mismatchAlerted := mismatch
	mismatchAlerted.Alerts = map[string]time.Time{alertRefundMismatch: decideBase.Add(-23 * time.Hour)}
	wrongPayment := quietFacts(rNotSent, pUnknown, fNone)
	wrongPayment.PaymentMismatch = true
	wrongPaymentAlerted := wrongPayment
	wrongPaymentAlerted.Alerts = map[string]time.Time{alertPaymentWrong: decideBase}
	// Unknown measured from when it became unknown, not from submit.
	lateUnknown := quietFacts(rUnknown, pCaptured, fNone)
	lateUnknown.SubmittedAt, lateUnknown.UnknownSince = decideBase.Add(-5*24*time.Hour), decideBase.Add(-23*time.Hour)
	lateUnknownDue := lateUnknown
	lateUnknownDue.UnknownSince = decideBase.Add(-24 * time.Hour)
	// A second stretch of unknown: the first stretch's alerts do not count.
	againUnknown := lateUnknownDue
	againUnknown.Alerts = map[string]time.Time{alertUnknown24h: decideBase.Add(-3 * 24 * time.Hour)}

	// Bounded sends: each send waits out its next-send time; the reads and
	// the alerts go on meanwhile.
	inAnHour := decideBase.Add(time.Hour)
	expireWaiting := expired
	expireWaiting.Expire = transferSends{Asked: true, Failures: 1, NextAt: inAnHour}
	expiredAsked := quietFacts(rNotSent, pAuthorised, fNone)
	expiredAsked.Expire.Asked = true
	expiredAskedWaiting := expiredAsked
	expiredAskedWaiting.Cancel = transferSends{Asked: true, Failures: 2, NextAt: inAnHour}
	expiredAskedCancelled := quietFacts(rNotSent, pCancelled, fNone)
	expiredAskedCancelled.Expire.Asked = true
	captureWaiting := captureStuck
	captureWaiting.CaptureNextAt = inAnHour
	captureDue := quietFacts(rPending, pAuthorised, fNone)
	captureDue.CaptureFailures, captureDue.CaptureNextAt = 1, decideBase
	cancelFailing := quietFacts(rFailed, pAuthorised, fNone)
	cancelFailing.Cancel = transferSends{Asked: true, Failures: 3, NextAt: inAnHour}
	cancelFailingAlerted := cancelFailing
	cancelFailingAlerted.Alerts = map[string]time.Time{alertCancelFailing: decideBase.Add(-23 * time.Hour)}
	cancelTwice := quietFacts(rFailed, pAuthorised, fNone)
	cancelTwice.Cancel = transferSends{Asked: true, Failures: 2, NextAt: decideBase}
	refundFailing := quietFacts(rFailed, pCaptured, fNone)
	refundFailing.RefundAttempt = 1
	refundFailing.RefundSend = transferSends{Failures: 3, NextAt: inAnHour}
	refundFailingDue := refundFailing
	refundFailingDue.RefundSend.NextAt = decideBase
	refundFailingDue.Alerts = map[string]time.Time{alertRefundFailing: decideBase.Add(-24 * time.Hour)}

	refused := func(refusals int, since, alerted time.Duration) transferFacts {
		f := quietFacts(rFailed, pCaptured, fFailed)
		f.RefundAttempt, f.RefundReason, f.RefundRefusals, f.RefundFailedAt = refusals, refundRefused, refusals, decideBase.Add(-since)
		if alerted >= 0 {
			f.Alerts = map[string]time.Time{alertRefundRefused: decideBase.Add(-alerted)}
		}
		return f
	}
	rows := []row{
		{"refund refused once, 59 min ago: wait", refused(1, 59*time.Minute, 0), aWait, "", 0, "", ""},
		{"refund refused once, an hour ago: the next attempt, no failed alert owed", refused(1, time.Hour, 0), aCreateRefund, "", 2, "", ""},
		{"refund refused twice, 5 h ago: wait", refused(2, 5*time.Hour, 0), aWait, "", 0, "", ""},
		{"refund refused twice, 6 h ago: the next attempt", refused(2, 6*time.Hour, 0), aCreateRefund, "", 3, "", ""},
		{"refund refused three times, 23 h ago: wait", refused(3, 23*time.Hour, 23*time.Hour-time.Minute), aWait, "", 0, "", ""},
		{"refund refused three times, 24 h ago: the next attempt", refused(3, 24*time.Hour, 0), aCreateRefund, "", 4, "", ""},
		{"refund refused, not yet alerted: alert", refused(1, 0, -1), aWait, "", 0, alertRefundRefused, ""},
		{"refund refused, alerted 23 h ago: wait", refused(3, 2*time.Hour, 23*time.Hour), aWait, "", 0, "", ""},
		{"refund refused, alerted a day ago: alert again", refused(3, 2*time.Hour, 24*time.Hour), aWait, "", 0, alertRefundRefused, ""},
		{"first refusal of a new run, alerted before it: alert", refused(1, 0, time.Hour), aWait, "", 0, alertRefundRefused, ""},
		{"refunds refused, the operator refunded outside: failed, owner told", outside, aFinishFailed, PurchaseFailed, 0, "", noticeOwnerFailed},
		{"not sent, checkout open: wait (a declined card may be retried)", quietFacts(rNotSent, pAwaiting, fNone), aWait, "", 0, "", ""},
		{"not sent, checkout past its expiry on the console's clock: ask the provider to expire it", expired, aExpireCheckout, "", 0, "", ""},
		{"not sent, the expiry send waiting out its backoff: wait", expireWaiting, aWait, "", 0, "", ""},
		{"not sent, authorised after the expiry was asked: release the hold", expiredAsked, aCancelAuthorisation, "", 0, "", ""},
		{"not sent, authorised after the expiry was asked, release waiting: wait", expiredAskedWaiting, aWait, "", 0, "", ""},
		{"not sent, expiry asked, the session expired: expired, nobody told", expiredAskedCancelled, aFinishFailed, PurchaseExpired, 0, "", ""},
		{"not sent, authorised: submit", quietFacts(rNotSent, pAuthorised, fNone), aSubmit, "", 0, "", ""},
		{"not sent, authorised, hold lapsing: submit, and the lapse alert", notSentLapse, aSubmit, "", 0, alertLapse, ""},
		{"not sent, cancelled: finished, not charged", quietFacts(rNotSent, pCancelled, fNone), aFinishFailed, PurchaseExpired, 0, "", ""},
		{"not sent, a payment not this purchase's: alerted once", wrongPayment, aWait, "", 0, alertPaymentWrong, ""},
		{"not sent, a payment not this purchase's, alerted: wait", wrongPaymentAlerted, aWait, "", 0, "", ""},
		{"unknown, authorised: wait, never settled blind", quietFacts(rUnknown, pAuthorised, fNone), aWait, "", 0, "", ""},
		{"unknown for 23 h, submitted days ago: no alert yet", lateUnknown, aWait, "", 0, "", ""},
		{"unknown for 24 h: the day-after alert", lateUnknownDue, aWait, "", 0, alertUnknown24h, ""},
		{"unknown again, alerted in an earlier stretch: alerted again", againUnknown, aWait, "", 0, alertUnknown24h, ""},
		{"unknown after acceptance, authorised: capture", acceptedUnknown, aCapture, "", 0, "", ""},
		{"unknown resolved failed, authorised: cancel", resolvedFailed, aCancelAuthorisation, "", 0, "", ""},
		{"unknown resolved failed, captured: refund", resolvedCaptured, aCreateRefund, "", 1, "", ""},
		{"unknown resolved completed, captured: done", resolvedDone, aRecordDone, PurchaseDone, 0, "", noticeOwnerDone},
		{"unknown resolved completed, cancelled: unpaid", resolvedUnpaid, aRecordUnpaid, PurchaseUnpaid, 0, "", noticeOwnerUnpaid + " " + alertUnpaid},
		{"pending, authorised: capture", quietFacts(rPending, pAuthorised, fNone), aCapture, "", 0, "", ""},
		{"pending, capture failed twice: capture, no alert yet", twoFailures, aCapture, "", 0, "", ""},
		{"pending, capture failing, hold lapsing: capture, and both alerts", captureStuck, aCapture, "", 0, alertLapse + " " + alertCaptureFailing, ""},
		{"pending, capture failing, alerted 23 h ago: capture only", captureStuckAlerted, aCapture, "", 0, "", ""},
		{"pending, capture failing, alerted a day ago: capture, alerted again", captureStuckDaily, aCapture, "", 0, alertCaptureFailing, ""},
		{"pending, capture failing, waiting out its backoff: wait, the alerts still due", captureWaiting, aWait, "", 0, alertLapse + " " + alertCaptureFailing, ""},
		{"pending, capture failed once, its next-send time come: capture", captureDue, aCapture, "", 0, "", ""},
		{"pending, captured: wait", quietFacts(rPending, pCaptured, fNone), aWait, "", 0, "", ""},
		{"pending, capture failed: alerted once", pendingRefused, aWait, "", 0, alertCaptureRefused, ""},
		{"pending, capture failed, alerted: wait", pendingRefusedAlerted, aWait, "", 0, "", ""},
		{"completed, captured: done, owner told", quietFacts(rCompleted, pCaptured, fNone), aRecordDone, PurchaseDone, 0, "", noticeOwnerDone},
		{"completed, authorised: capture", quietFacts(rCompleted, pAuthorised, fNone), aCapture, "", 0, "", ""},
		{"completed, cancelled: unpaid, operator and owner told", quietFacts(rCompleted, pCancelled, fNone), aRecordUnpaid, PurchaseUnpaid, 0, "", noticeOwnerUnpaid + " " + alertUnpaid},
		{"completed, capture failed (pFailed): unpaid", quietFacts(rCompleted, pFailed, fNone), aRecordUnpaid, PurchaseUnpaid, 0, "", noticeOwnerUnpaid + " " + alertUnpaid},
		{"completed, payment unread: wait", quietFacts(rCompleted, pUnknown, fNone), aWait, "", 0, "", ""},
		{"failed, authorised: cancel the authorisation", quietFacts(rFailed, pAuthorised, fNone), aCancelAuthorisation, "", 0, "", ""},
		{"failed, releasing the hold failed twice, its time come: release, no alert yet", cancelTwice, aCancelAuthorisation, "", 0, "", ""},
		{"failed, releasing the hold failing, waiting: wait, the failing alert", cancelFailing, aWait, "", 0, alertCancelFailing, ""},
		{"failed, releasing the hold failing, alerted 23 h ago: wait", cancelFailingAlerted, aWait, "", 0, "", ""},
		{"failed, cancelled: failed, not charged, owner told", quietFacts(rFailed, pCancelled, fNone), aFinishFailed, PurchaseFailed, 0, "", noticeOwnerFailed},
		{"failed, capture failed: failed, not charged", quietFacts(rFailed, pFailed, fNone), aFinishFailed, PurchaseFailed, 0, "", noticeOwnerFailed},
		{"failed with an empty reason after capture: refund attempt 1", emptyReason, aCreateRefund, "", 1, "", ""},
		{"failed, captured, attempt 2 stored but unanswered: resend attempt 2", resend, aCreateRefund, "", 2, "", ""},
		{"failed, captured, refund attempt failed: a new attempt, its alert owed", quietFacts(rFailed, pCaptured, fFailed), aCreateRefund, "", 2, "", refundFailedAlert(1)},
		{"failed, captured, refund sends failing, waiting: wait, the failing alert", refundFailing, aWait, "", 0, alertRefundFailing, ""},
		{"failed, captured, refund sends failing, time come, alerted a day ago: resend attempt 1, alerted again", refundFailingDue, aCreateRefund, "", 1, alertRefundFailing, ""},
		{"failed, captured, refund pending: wait", quietFacts(rFailed, pCaptured, fPending), aWait, "", 0, "", ""},
		{"failed, captured, refund short of the capture: alerted", mismatch, aWait, "", 0, alertRefundMismatch, ""},
		{"failed, captured, refund short, alerted 23 h ago: wait", mismatchAlerted, aWait, "", 0, "", ""},
		{"failed, captured, refunded in full: failed (refunded), owner told", quietFacts(rFailed, pCaptured, fSucceeded), aFinishFailed, PurchaseFailed, 0, "", noticeOwnerFailed},
		{"failed, payment unread: wait", quietFacts(rFailed, pUnknown, fNone), aWait, "", 0, "", ""},
	}
	for _, r := range rows {
		d := decideTransfer(r.facts)
		f := cloneTransferFacts(r.facts)
		owedNotices(&f, d)
		var owed []string
		for kind := range f.Owed {
			owed = append(owed, kind)
		}
		slices.Sort(owed)
		if d.Action != r.action || d.Terminal != r.terminal || d.RefundAttempt != r.attempt || strings.Join(d.Alerts, " ") != r.alerts || strings.Join(owed, " ") != r.owed {
			t.Errorf("%s: got %v terminal=%q attempt=%d alerts=%q owed=%q, want %v terminal=%q attempt=%d alerts=%q owed=%q",
				r.name, d.Action, d.Terminal, d.RefundAttempt, d.Alerts, owed, r.action, r.terminal, r.attempt, r.alerts, r.owed)
		}
	}

	// Exhaustive over the enums, Accepted, every Resolution and a missing
	// Completed: the action of every combination the table does not list
	// is wait, and every terminal it chooses keeps I1-I4.
	listed := map[decideKey]transferAction{
		{rNotSent, pAuthorised, fNone}: aSubmit, {rNotSent, pCancelled, fNone}: aFinishFailed,
		{rPending, pAuthorised, fNone}: aCapture,
		{rCompleted, pCaptured, fNone}: aRecordDone, {rCompleted, pAuthorised, fNone}: aCapture,
		{rCompleted, pCancelled, fNone}: aRecordUnpaid, {rCompleted, pFailed, fNone}: aRecordUnpaid,
		{rFailed, pAuthorised, fNone}: aCancelAuthorisation, {rFailed, pCancelled, fNone}: aFinishFailed,
		{rFailed, pFailed, fNone}: aFinishFailed, {rFailed, pCaptured, fNone}: aCreateRefund,
		{rFailed, pCaptured, fFailed}: aCreateRefund, {rFailed, pCaptured, fSucceeded}: aFinishFailed,
	}
	for reg := rNotSent; reg <= rFailed; reg++ {
		for pay := pUnknown; pay <= pFailed; pay++ {
			for refund := fNone; refund <= fFailed; refund++ {
				for _, accepted := range []bool{false, true} {
					for _, resolution := range []string{"", transferResolvedFailed, transferResolvedCompleted, "outside"} {
						for _, variant := range []string{"", "completed-missing", "sends-waiting", "expire-asked"} {
							noCompleted := variant == "completed-missing"
							f := quietFacts(reg, pay, refund)
							switch variant {
							case "sends-waiting":
								// Every send's next-send time still to come.
								later := decideBase.Add(time.Minute)
								f.CaptureNextAt, f.Cancel.NextAt, f.Expire.NextAt, f.RefundSend.NextAt = later, later, later, later
							case "expire-asked":
								f.Expire.Asked = true
							}
							f.Accepted = accepted
							if resolution == "outside" {
								f.RefundedOutside = true
							} else {
								f.Resolution = resolution
							}
							if resolution == transferResolvedCompleted {
								f.Completed = &registrar.Registered{Domain: "shop.com", RegistrarID: "r1"}
							}
							if noCompleted {
								f.Completed = nil
							}
							name := fmt.Sprintf("%v/%v/%v accepted=%v resolution=%q completed=%v variant=%q", reg, pay, refund, accepted, resolution, f.Completed != nil, variant)
							d := decideTransfer(f)
							checkDecisionInvariants(t, name, f, d)
							if variant == "sends-waiting" {
								// A waiting send is never sent; nothing else changes.
								f2 := f
								f2.CaptureNextAt, f2.Cancel.NextAt, f2.Expire.NextAt, f2.RefundSend.NextAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
								due := decideTransfer(f2)
								gated := due.Action == aCapture || due.Action == aCancelAuthorisation || due.Action == aExpireCheckout || (due.Action == aCreateRefund && f.Refund == fNone)
								if (gated && d.Action != aWait) || (!gated && (d.Action != due.Action || d.Terminal != due.Terminal)) {
									t.Errorf("%s: got %v, want %v gated=%v", name, d.Action, due.Action, gated)
								}
								continue
							}
							if variant == "expire-asked" {
								// Asked to expire before submit: never submitted; an
								// authorisation is released.
								if d.Action == aSubmit || (reg == rNotSent && pay == pAuthorised && resolution == "" && d.Action != aCancelAuthorisation) {
									t.Errorf("%s: got %v after the expiry was asked", name, d.Action)
								}
								continue
							}
							if accepted || resolution != "" || noCompleted {
								continue // the table's rows above cover these variants
							}
							want, ok := listed[decideKey{reg, pay, refund}]
							if !ok {
								// The refund outcome only matters once captured and failed:
								// elsewhere the fNone row stands for every refund outcome.
								want, ok = listed[decideKey{reg, pay, fNone}]
								if reg == rFailed && pay == pCaptured {
									want, ok = aWait, true
								}
							}
							if !ok {
								want = aWait
							}
							if d.Action != want {
								t.Errorf("%s: got %v, want %v", name, d.Action, want)
							}
						}
					}
				}
			}
		}
	}
}

// checkDecisionInvariants asserts I1-I4 on a decision's terminal state:
// an end only on a definite registrar outcome (or an operator's
// resolution), or before submit with nothing taken; done only captured and
// completed; unpaid only completed with nothing captured; failed only with
// nothing captured or the capture refunded (by the provider, or outside it
// by the operator's record).
func checkDecisionInvariants(t *testing.T, name string, f transferFacts, d transferDecision) {
	t.Helper()
	eff := effectiveRegistrar(f)
	switch d.Terminal {
	case "":
		if d.Action == aRecordDone || d.Action == aRecordUnpaid || d.Action == aFinishFailed {
			t.Errorf("%s: %v with no terminal state", name, d.Action)
		}
	case PurchaseExpired:
		if f.Registrar != rNotSent || f.Payment == pCaptured {
			t.Errorf("%s: I1: expired with registrar %v, payment %v", name, f.Registrar, f.Payment)
		}
	case PurchaseDone:
		if eff != rCompleted || f.Payment != pCaptured || f.Completed == nil {
			t.Errorf("%s: I2: done with registrar %v, payment %v", name, eff, f.Payment)
		}
	case PurchaseUnpaid:
		if eff != rCompleted || f.Payment == pCaptured || f.Payment == pAuthorised || f.Completed == nil {
			t.Errorf("%s: I3: unpaid with registrar %v, payment %v", name, eff, f.Payment)
		}
	case PurchaseFailed:
		if eff != rFailed {
			t.Errorf("%s: I1: failed with registrar %v", name, eff)
		}
		if f.Payment == pCaptured && f.Refund != fSucceeded && !f.RefundedOutside {
			t.Errorf("%s: I4: failed with the capture kept", name)
		}
		if f.Payment == pAuthorised || f.Payment == pUnknown {
			t.Errorf("%s: I4: failed with payment %v", name, f.Payment)
		}
	default:
		t.Errorf("%s: terminal %q", name, d.Terminal)
	}
}

// TestDecideTransferAlertsOncePerSchedule walks an unknown transfer through
// its alert schedule: a day after it became unknown, a day before the
// authorisation lapses, then weekly after the first, each delivered exactly
// once; an undelivered alert stays due.
func TestDecideTransferAlertsOncePerSchedule(t *testing.T) {
	submitted := decideBase
	f := transferFacts{Registrar: rUnknown, Payment: pAuthorised, SubmittedAt: submitted, UnknownSince: submitted,
		CheckoutExpires: submitted.Add(-time.Hour), CaptureBefore: submitted.Add(6 * 24 * time.Hour), Alerts: map[string]time.Time{}}
	var got []string
	failedOnce := false
	for now := submitted; now.Before(submitted.Add(30 * 24 * time.Hour)); now = now.Add(time.Hour) {
		f.Now = now
		d := decideTransfer(f)
		if d.Action != aWait {
			t.Fatalf("%s: unknown outcome chose %v", now.Sub(submitted), d.Action)
		}
		for _, kind := range d.Alerts {
			if !failedOnce {
				// The first delivery fails: not recorded, so it stays due.
				failedOnce = true
				continue
			}
			got = append(got, fmt.Sprintf("%s@%s", kind, now.Sub(submitted)))
			f.Alerts[kind] = now
		}
	}
	want := []string{"24h-unknown@25h0m0s", "lapse@120h0m0s", "weekly-unknown@193h0m0s", "weekly-unknown@361h0m0s", "weekly-unknown@529h0m0s", "weekly-unknown@697h0m0s"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("alerts = %v\nwant     %v", got, want)
	}

	// The lapse alert is only for a hold still in place.
	f = transferFacts{Registrar: rUnknown, Payment: pCaptured, SubmittedAt: submitted, UnknownSince: submitted, CaptureBefore: submitted.Add(2 * 24 * time.Hour),
		Alerts: map[string]time.Time{alertUnknown24h: submitted.Add(24 * time.Hour)}, Now: submitted.Add(36 * time.Hour)}
	if d := decideTransfer(f); d.Action != aWait || len(d.Alerts) != 0 {
		t.Fatalf("captured unknown transfer: %v %q", d.Action, d.Alerts)
	}
	// A definite outcome has no unknown alerts, however late.
	f.Registrar, f.Now, f.Alerts = rPending, submitted.Add(40*24*time.Hour), nil
	if d := decideTransfer(f); d.Action != aWait || len(d.Alerts) != 0 {
		t.Fatalf("pending transfer alerted: %v %q", d.Action, d.Alerts)
	}
}

// TestOutstandingNoticesUntilDelivered: an owed notice stays outstanding
// until its delivery is recorded, oldest first.
func TestOutstandingNoticesUntilDelivered(t *testing.T) {
	f := transferFacts{Owed: map[string]time.Time{noticeOwnerUnpaid: decideBase, alertUnpaid: decideBase, refundFailedAlert(1): decideBase.Add(-time.Hour)}}
	if got := strings.Join(outstandingNotices(f), " "); got != "refund-failed:1 owner-unpaid unpaid" {
		t.Fatalf("outstanding = %q", got)
	}
	f.Alerts = map[string]time.Time{alertUnpaid: decideBase}
	if got := strings.Join(outstandingNotices(f), " "); got != "refund-failed:1 owner-unpaid" {
		t.Fatalf("after one delivery = %q", got)
	}
}

// TestDecideTransferSimulation replays random transfers through the real
// engine (advancePurchase over the registrar and billing fakes, a fresh
// Server on restart) and asserts invariants I1-I10 after every pass. Each
// run draws: whether and when the customer pays (a decline first,
// sometimes), the registrar's answer to the request (refused with a
// reason, accepted, lost on the way, lost after applying), lag before the
// transfer shows, a final outcome (completed or failed, with or without a
// reason) after a delay, an answer that later reads "none", authorisations
// that lapse, refunds that sit pending or fail; and, on every pass, lost
// and stale reads, lost and crashed sends, console crashes after any step,
// failed alert deliveries and restarts; capture, release, refund and
// Checkout expiry sends that keep failing (each must wait out its next-send
// time, a fact the decision reads); a provider clock behind the console's,
// with a customer who pays in the gap after the console's expiry (the hold
// must never be left in place). Then the faults stop, outcomes
// become definite, an operator resolves (most of) what the registrar never
// answered, and every purchase must end within 20 passes (I10).
//
// A failure names its seed: set TRANSFER_SIM_SEED to replay it. Each run
// goes through the store, so 10,000 runs take about 70 s; the default is
// 1,000 (200 with -short). TRANSFER_SIM_RUNS=10000 runs the full count.
func TestDecideTransferSimulation(t *testing.T) {
	runs := 1000
	if testing.Short() {
		runs = 200
	}
	if v := os.Getenv("TRANSFER_SIM_RUNS"); v != "" {
		runs, _ = strconv.Atoi(v)
	}
	seed := uint64(time.Now().UnixNano())
	if v := os.Getenv("TRANSFER_SIM_SEED"); v != "" {
		seed, _ = strconv.ParseUint(v, 10, 64)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("TestDecideTransferSimulation: replay with TRANSFER_SIM_SEED=%d", seed)
		}
	})
	sim := newTransferSim(t, seed)
	for i := 0; i < runs && !t.Failed(); i++ {
		sim.run(i)
	}
	t.Logf("seed %d: %d runs, %d passes, outcomes %v\npaths %v", seed, runs, sim.passes, sim.outcomes, sim.paths)
}

type transferSim struct {
	t       *testing.T
	tf      *transferFixture
	seed    uint64
	rng     *rand.Rand
	reg     *simRegistrar
	bill    *billingtest.Fake
	billing *simBilling
	// violation is a breach the provider wrapper saw at a send.
	violation string
	faults    bool
	// pageErr fails alert deliveries while faults are on.
	pageFail float64
	pages    map[string][]simPage // purchase -> delivered alerts
	leaks    *codeLeakWriter

	mail *simMail
	// dirty is set when this pass injected anything that may stop or fail
	// delivery (a crash, a lost page or email, a restart, a billing fault).
	dirty bool
	// crashedAfterDelivery counts, per notice kind, crashes injected between
	// a delivery and its record: each may send that notice once more.
	crashedAfterDelivery map[string]int

	// current is the run's purchase, for the send checks.
	current string
	// racePay, when set, is a customer paying just as the console's expiry
	// request reaches the provider.
	racePay func()
	// sendFailed is the send kinds that failed this pass (the next-send
	// time must then lie ahead).
	sendFailed map[string]bool

	passes   int
	outcomes map[PurchaseState]int
	paths    map[string]int // how often each risky path was reached
}

type simPage struct {
	reason string // the alert's kind (its "Alert:" line)
	at     time.Time
}

// codeLeakWriter discards log output, remembering any line that holds an
// auth code.
type codeLeakWriter struct {
	mu    sync.Mutex
	leaks []string
}

func (w *codeLeakWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(simAuthPrefix)) {
		w.mu.Lock()
		w.leaks = append(w.leaks, string(p))
		w.mu.Unlock()
	}
	return len(p), nil
}

const simAuthPrefix = "sim-auth-"

func newTransferSim(t *testing.T, seed uint64) *transferSim {
	tf := newTransferFixture(t)
	tf.srv.cfg.DomainCatalog.DailyCap = 1 << 30
	sim := &transferSim{t: t, tf: tf, seed: seed, mail: &simMail{}, pages: map[string][]simPage{}, outcomes: map[PurchaseState]int{}, paths: map[string]int{}, leaks: &codeLeakWriter{}}
	sim.mail.sim = sim
	tf.srv.consoleMail = sim.mail
	log.SetOutput(sim.leaks)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	pageDomainPurchase = func(_ context.Context, _, _, body string) error {
		if sim.faults && sim.rng.Float64() < sim.pageFail {
			sim.dirty = true
			return errors.New("sim: page lost")
		}
		id, kind := pageField(body, "Purchase: "), pageField(body, "Alert: ")
		sim.pages[id] = append(sim.pages[id], simPage{reason: kind, at: sim.tf.now})
		return nil
	}
	transferStepHook = func(step string) error {
		rate := 0.04
		if strings.HasPrefix(step, "refund:") || strings.HasPrefix(step, "notice:") || strings.HasSuffix(step, ":moved") {
			rate = 0.15
		}
		if sim.faults && sim.rng.Float64() < rate {
			sim.dirty = true
			if kind, ok := strings.CutPrefix(step, "notice:delivered:"); ok {
				sim.crashedAfterDelivery[kind]++
				step = "notice:delivered"
			}
			sim.paths["crash:"+step]++
			return errors.New("sim: crash after " + step)
		}
		return nil
	}
	t.Cleanup(func() { transferStepHook = nil })
	return sim
}

// simMail is the console's email sender as the simulation sees it: it
// records each owner email by subject and, while faults are on, fails some.
type simMail struct {
	sim      *transferSim
	subjects []string
}

func (m *simMail) Ready(context.Context) bool { return true }

func (m *simMail) Send(_ context.Context, to, subject, body string) error {
	if m.sim.faults && m.sim.chance(0.2) {
		m.sim.dirty = true
		return errors.New("sim: mail down")
	}
	if strings.Contains(subject+body, simAuthPrefix) {
		m.sim.leaks.Write([]byte("email: " + subject))
	}
	m.subjects = append(m.subjects, subject)
	return nil
}

func pageField(body, label string) string {
	_, rest, ok := strings.Cut(body, label)
	if !ok {
		return ""
	}
	line, _, _ := strings.Cut(rest, "\n")
	return line
}

// simRegistrar is the registrar fake with the simulation's faults: lag
// before an accepted transfer shows, a transfer that later reads "none",
// failed and stale status reads.
type simRegistrar struct {
	*registrartest.Fake
	sim        *transferSim
	lag        int                       // status reads that still say none after acceptance
	hidden     bool                      // after acceptance, reads say none for good
	dropped    bool                      // failed, then dropped to none before or after a read
	acceptedAt time.Time                 // when the registrar accepted it, zero if never
	finalAt    time.Time                 // when it moves to its final outcome
	final      registrar.TransferStatus  // that outcome
	prev       *registrar.TransferStatus // the previous state, for stale reads
	requests   int
	refused    bool   // the request itself was refused
	ownRef     string // the record this run's request made
	// skew shifts every creation time the registrar reports, as times in an
	// unstated zone read as UTC would be (CET read as UTC: +1 h or +2 h).
	skew time.Duration
}

func (r *simRegistrar) skewed(st registrar.TransferStatus) registrar.TransferStatus {
	if !st.Created.IsZero() {
		st.Created = st.Created.Add(r.skew)
	}
	return st
}

func (r *simRegistrar) RequestTransfer(ctx context.Context, req registrar.TransferRequest) (registrar.TransferStatus, error) {
	r.requests++
	st, err := r.Fake.RequestTransfer(ctx, req)
	if errors.Is(err, registrar.ErrRefused) {
		r.refused = true
	}
	if cur, ok := r.Fake.Transfers[req.Domain]; ok && cur.State == registrar.TransferPending && r.acceptedAt.IsZero() {
		r.acceptedAt, r.ownRef = r.sim.tf.now, cur.Ref
	}
	return st, err
}

func (r *simRegistrar) TransferStatus(ctx context.Context, domain, ref string) (registrar.TransferStatus, error) {
	if r.sim.faults && r.sim.rng.Float64() < 0.1 {
		return registrar.TransferStatus{}, fmt.Errorf("%w: sim: read lost", registrar.ErrIndeterminate)
	}
	st, err := r.Fake.TransferStatus(ctx, domain, ref)
	if err != nil || st.State == registrar.TransferNone || st.Ref != r.ownRef {
		return r.skewed(st), err
	}
	if v, ok := r.view(st); ok {
		return r.skewed(v), nil
	}
	return registrar.TransferStatus{State: registrar.TransferNone}, nil
}

// TransferRecords lists the domain's records, the run's own one seen
// through the same faults as a single read (lag, hidden, stale).
func (r *simRegistrar) TransferRecords(ctx context.Context, domain string) ([]registrar.TransferStatus, error) {
	if r.sim.faults && r.sim.rng.Float64() < 0.1 {
		return nil, fmt.Errorf("%w: sim: read lost", registrar.ErrIndeterminate)
	}
	records, err := r.Fake.TransferRecords(ctx, domain)
	if err != nil {
		return nil, err
	}
	var out []registrar.TransferStatus
	for _, rec := range records {
		if rec.Ref == r.ownRef && r.ownRef != "" {
			v, ok := r.view(rec)
			if !ok {
				continue
			}
			rec = v
		}
		out = append(out, r.skewed(rec))
	}
	return out, nil
}

// view is how the run's own record reads: not yet shown (lag), hidden for
// good after acceptance, or stale (its previous state).
func (r *simRegistrar) view(st registrar.TransferStatus) (registrar.TransferStatus, bool) {
	if r.lag > 0 && r.sim.faults {
		r.lag--
		return registrar.TransferStatus{}, false
	}
	if r.hidden && (st.State == registrar.TransferPending || r.sim.rng.Float64() < 0.5) && r.prev != nil {
		return registrar.TransferStatus{}, false
	}
	if r.sim.faults && r.prev != nil && r.sim.rng.Float64() < 0.1 {
		return *r.prev, true
	}
	return st, true
}

// ambiguous: with no ref, no read can settle it: a record of the domain
// made in the window before the submit means none can say which is this
// run's, and this run's own record, failed, is never believed unpinned.
func (r *simRegistrar) ambiguous(p *DomainPurchase) bool {
	if p.Facts.TransferRef != "" {
		return false
	}
	if cur, ok := r.Fake.Transfers[p.Domain]; ok && cur.Ref == r.ownRef && cur.State == registrar.TransferFailed {
		return true
	}
	for _, e := range r.Fake.Earlier[p.Domain] {
		if !r.skewed(e).Created.Before(p.Facts.SubmittedAt.Truncate(time.Second).Add(-transferRecordWindow)) {
			return true
		}
	}
	return false
}

// unanswered: the registrar never shows the console a definite outcome (it
// never got the request, hides it, or dropped a failure to "none"), so only
// an operator can settle it.
func (r *simRegistrar) unanswered() bool { return r.hidden || r.dropped || r.acceptedAt.IsZero() }

// simBilling is the billing fake as the simulation's console sees it:
// refunds listed in any order (the real provider lists newest first, the
// fake oldest first: the engine must not depend on either), and every
// refund create checked against what is outstanding.
type simBilling struct {
	*billingtest.Fake
	sim *transferSim
	// The last refund create: its attempt, whether it was refused, and how
	// many in a row were, for the backoff check.
	lastAttempt int
	lastRefused bool
	refusedAt   time.Time
	refusals    int
	runsStarted []time.Time // when each run of refused creates began
	// While faults are on, in some runs: capture sends fail (the hold stays
	// in place), refunds read 100 short of what was refunded, and the
	// Checkout reads an amount that is not the purchase's.
	captureFlaky, shortRefund, wrongAmount bool
	// cancelFlaky, refundFlaky and expireFlaky fail those sends with a 500
	// while faults are on.
	cancelFlaky, refundFlaky, expireFlaky bool
}

// sendNextAt is the stored next-send time for a send of kind.
func sendNextAt(f transferFacts, kind string) time.Time {
	switch kind {
	case billing.PreparedCapture:
		return f.CaptureNextAt
	case billing.PreparedCancelPayment:
		return f.Cancel.NextAt
	case billing.PreparedExpire:
		return f.Expire.NextAt
	case billing.PreparedRefund:
		return f.RefundSend.NextAt
	}
	return time.Time{}
}

// checkSendDue: a money send goes only once its stored next-send time has
// come (bounded sends). The record read is the one the send's own pass
// started from, with any moves it made before the send, which never move
// the next-send time forward.
func (b *simBilling) checkSendDue(p billing.Prepared) {
	if b.sim.current == "" {
		return
	}
	stored, err := b.sim.tf.st.DomainPurchase(b.sim.current)
	if err != nil || stored == nil {
		return
	}
	if at := sendNextAt(stored.Facts, p.Kind); b.sim.tf.now.Before(at) {
		b.sim.violation = fmt.Sprintf("%s sent %s before its next-send time", p.Kind, at.Sub(b.sim.tf.now))
	}
}

func (b *simBilling) PaymentCheckout(ctx context.Context, session string) (billing.PaymentInfo, error) {
	info, err := b.Fake.PaymentCheckout(ctx, session)
	if b.wrongAmount && b.sim.faults && err == nil {
		info.Amount++
	}
	return info, err
}

func (b *simBilling) Refund(ctx context.Context, id string) (billing.RefundInfo, error) {
	r, err := b.Fake.Refund(ctx, id)
	if b.shortRefund && b.sim.faults && err == nil {
		r.Amount -= 100
	}
	return r, err
}

func (b *simBilling) Refunds(ctx context.Context, pi string) ([]billing.RefundInfo, error) {
	list, err := b.Fake.Refunds(ctx, pi)
	if b.shortRefund && b.sim.faults {
		for k := range list {
			list[k].Amount -= 100
		}
	}
	b.sim.rng.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
	return list, err
}

// Send checks a refund create: attempt n is only ever made once every
// earlier attempt has failed (I6).
func (b *simBilling) Send(ctx context.Context, p billing.Prepared) (billing.Result, error) {
	b.checkSendDue(p)
	if p.Kind == billing.PreparedExpire && b.sim.racePay != nil {
		b.sim.racePay()
	}
	flaky := map[string]bool{billing.PreparedCapture: b.captureFlaky, billing.PreparedCancelPayment: b.cancelFlaky,
		billing.PreparedRefund: b.refundFlaky, billing.PreparedExpire: b.expireFlaky}
	if flaky[p.Kind] && b.sim.faults && (p.Kind == billing.PreparedCapture || p.Kind == billing.PreparedRefund || b.sim.chance(0.7)) {
		b.sim.paths[p.Kind+" send failed"]++
		b.sim.sendFailed[p.Kind] = true
		return billing.Result{}, fmt.Errorf("%w: sim: 500", billing.ErrIndeterminate)
	}
	if p.Kind == billing.PreparedRefund {
		var body struct {
			Intent  string
			Attempt int
		}
		if err := json.Unmarshal(p.Body, &body); err != nil {
			b.sim.violation = "refund body: " + err.Error()
		}
		held := b.Fake.HeaderlessTimeout
		b.Fake.HeaderlessTimeout = 0
		list, _ := b.Fake.Refunds(ctx, body.Intent)
		b.Fake.HeaderlessTimeout = held
		for _, r := range list {
			if r.Attempt < body.Attempt && !(r.Status == billing.RefundFailed || r.Status == billing.RefundCanceled) {
				b.sim.violation = fmt.Sprintf("I6: refund attempt %d sent while attempt %d is %s", body.Attempt, r.Attempt, r.Status)
			}
		}
		now := b.sim.tf.now
		if b.lastRefused && body.Attempt == b.lastAttempt+1 && now.Before(b.refusedAt.Add(refundRefusedBackoff(b.refusals))) {
			b.sim.violation = fmt.Sprintf("refund attempt %d sent %s after %d refusals, inside the backoff", body.Attempt, now.Sub(b.refusedAt), b.refusals)
		}
		var res billing.Result
		var err error
		if b.sim.faults && b.sim.chance(0.15) {
			// Refused outright: nothing made.
			err = fmt.Errorf("%w: sim: refund refused", billing.ErrRefused)
			b.sim.paths["refund refused"]++
		} else {
			res, err = b.Fake.Send(ctx, p)
		}
		sameAttempt := body.Attempt == b.lastAttempt
		b.lastAttempt = body.Attempt
		if errors.Is(err, billing.ErrRefused) {
			if !b.lastRefused {
				b.refusals = 0
				b.runsStarted = append(b.runsStarted, now)
			}
			if !(b.lastRefused && sameAttempt) {
				// One refusal per attempt: the same attempt refused again
				// (resent after a crash hid the first answer) is one.
				b.refusals++
			}
			b.lastRefused, b.refusedAt = true, now
		} else {
			b.lastRefused, b.refusals = false, 0
		}
		return res, err
	}
	return b.Fake.Send(ctx, p)
}

// advanceProvider moves the registrar to its final outcome when due.
func (r *simRegistrar) advanceProvider(domain string) {
	if r.acceptedAt.IsZero() || r.finalAt.IsZero() || r.sim.tf.now.Before(r.finalAt) {
		return
	}
	cur, ok := r.Fake.Transfers[domain]
	if !ok || cur.State != registrar.TransferPending {
		return
	}
	pending := cur
	r.prev = &pending
	r.Fake.Advance(domain, r.final)
	if r.final.State == registrar.TransferFailed {
		// The fake keeps a failed transfer listed; a real registrar may
		// drop it to "none" later, which must change nothing (I9).
		if r.sim.rng.Float64() < 0.5 {
			delete(r.Fake.Transfers, domain)
			r.dropped = true
		}
	}
}

func (sim *transferSim) chance(p float64) bool { return sim.rng.Float64() < p }

func (sim *transferSim) tick(d time.Duration) {
	sim.tf.now = sim.tf.now.Add(d)
	sim.bill.AdvanceProvider(d)
}

func (sim *transferSim) fail(i int, format string, args ...any) {
	sim.t.Helper()
	sim.t.Fatalf("seed %d run %d: %s", sim.seed, i, fmt.Sprintf(format, args...))
}

// run is one purchase from insert to its end (or its last live pass).
func (sim *transferSim) run(i int) {
	sim.rng = rand.New(rand.NewPCG(sim.seed, uint64(i)))
	tf := sim.tf
	ctx := context.Background()
	domain := fmt.Sprintf("sim%d.com", i)
	sim.faults = true
	sim.pageFail = []float64{0, 0.1, 0.5}[sim.rng.IntN(3)]
	sim.crashedAfterDelivery = map[string]int{}
	sim.mail.subjects = nil
	sim.current = ""

	// Fresh fakes per run keep the providers' lists short.
	bill := billingtest.New()
	// The provider's clock, sometimes behind the console's: a Checkout the
	// console thinks expired may still take a payment.
	providerLag := []time.Duration{0, 0, 3 * time.Minute, 20 * time.Minute}[sim.rng.IntN(4)]
	bill.SetProviderClock(tf.now.Add(-providerLag))
	bill.LapseAuthorisations = sim.chance(0.3)
	bill.CaptureWindow = []time.Duration{0, -1, 26 * time.Hour, 3 * 24 * time.Hour}[sim.rng.IntN(4)]
	sim.bill = bill
	sim.violation = ""
	sim.billing = &simBilling{Fake: bill, sim: sim, captureFlaky: sim.chance(0.15), shortRefund: sim.chance(0.1), wrongAmount: sim.chance(0.05),
		cancelFlaky: sim.chance(0.15), refundFlaky: sim.chance(0.15), expireFlaky: sim.chance(0.15)}
	tf.srv.cfg.Billing.Provider = sim.billing
	reg := &simRegistrar{Fake: registrartest.New(), sim: sim, lag: sim.rng.IntN(4), hidden: sim.chance(0.04),
		skew: []time.Duration{0, time.Hour, 2 * time.Hour}[sim.rng.IntN(3)]}
	reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 1 << 30}
	reg.Now = func() time.Time { return tf.now }
	if sim.chance(0.25) {
		// An earlier transfer of this domain failed (a wrong code, say) and
		// left its record: it must never settle this one.
		// Often made shortly before: a wrong code, then the right one.
		before := time.Duration(1+sim.rng.IntN(72)) * time.Hour
		if sim.chance(0.5) {
			before = time.Duration(1+sim.rng.IntN(180)) * time.Minute
		}
		reg.Earlier = map[string][]registrar.TransferStatus{domain: {{State: registrar.TransferFailed, Reason: "auth_code",
			Ref: fmt.Sprintf("old-%d", i), Created: tf.now.Add(-before)}}}
		sim.paths["earlier failed record"]++
	}
	reasons := []string{"auth_code", "rejected", "timeout", "", "something-new"}
	switch roll := sim.rng.Float64(); {
	case roll < 0.15:
		reg.Transfers[domain] = registrar.TransferStatus{State: registrar.TransferFailed, Reason: reasons[sim.rng.IntN(len(reasons))]}
	case roll < 0.30:
		reg.RequestErr, reg.RequestApplies = registrar.ErrIndeterminate, true
	case roll < 0.36:
		reg.RequestErr, reg.RequestApplies = registrar.ErrIndeterminate, false // never arrives
	}
	reg.finalAt = tf.now.Add(time.Duration(sim.rng.IntN(10*24*60)+30) * time.Minute)
	if sim.chance(0.6) {
		reg.final = registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: domain, RegistrarID: "reg-" + domain, Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}}
	} else {
		reg.final = registrar.TransferStatus{State: registrar.TransferFailed, Reason: reasons[sim.rng.IntN(len(reasons))]}
	}
	sim.reg = reg
	tf.srv.cfg.Registrar = reg

	code := fmt.Sprintf("%s%d", simAuthPrefix, i)
	now := tf.now
	p := DomainPurchase{ID: newDomainPurchaseID(), Kind: PurchaseKindTransfer, AccountID: tf.acct.ID, Domain: domain, Currency: "usd", Amount: 1200,
		State: PurchaseAwaitingPayment, CheckoutExpires: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now,
		purchaseDetails: purchaseDetails{Principal: "buyer@example.test", Contact: purchaseContact(), OwnerHandle: "contact-sim", AuthCode: code,
			Nameservers: []string{"ns1.example-dns.test", "ns2.example-dns.test"}}}
	if err := tf.st.CreateDomainPurchase(p); err != nil {
		sim.fail(i, "insert: %v", err)
	}
	sim.current = p.ID
	sim.racePay = nil

	// The customer: pays (perhaps after a decline) at some point in the
	// hour, or never.
	pays := sim.chance(0.85)
	payAt := now.Add(time.Duration(sim.rng.IntN(55)) * time.Minute)
	if sim.chance(0.15) {
		// Late, after the console's expiry: in the gap while the provider's
		// clock is behind, else refused; sometimes just as the console's
		// expiry request arrives.
		payAt = now.Add(time.Hour + time.Duration(sim.rng.IntN(int(providerLag/time.Minute)+2))*time.Minute)
		sim.paths["pays after the console's expiry"]++
		if sim.chance(0.5) {
			sim.racePay = func() {
				if session := sim.session(p.ID); session != "" && pays {
					if _, err := bill.CompletePaymentCheckout(session); err == nil {
						pays = false
						sim.paths["paid as the expiry arrived"]++
					}
				}
			}
		}
	}
	declineFirst := sim.chance(0.2)
	refundPending := sim.chance(0.6)
	var last *DomainPurchase
	stored := func() *DomainPurchase {
		got, err := tf.st.DomainPurchase(p.ID)
		if err != nil || got == nil {
			sim.fail(i, "read: %+v %v", got, err)
		}
		return got
	}
	customer := func() {
		if !pays || tf.now.Before(payAt) {
			return
		}
		session := sim.session(p.ID)
		if session == "" {
			return
		}
		if declineFirst {
			declineFirst = false
			_ = bill.DeclinePaymentCheckout(session)
			payAt = tf.now.Add(5 * time.Minute)
			return
		}
		if _, err := bill.CompletePaymentCheckout(session); err == nil {
			pays = false
		}
	}
	pass := func() {
		sim.passes++
		sim.dirty = false
		sim.sendFailed = map[string]bool{}
		customer()
		reg.advanceProvider(domain)
		if sim.faults {
			bill.HeaderlessTimeout = sim.pick(0.08, 1)
			bill.LoseNextResponse = sim.chance(0.05)
			bill.CrashAfterSend = sim.chance(0.05)
			bill.CrashBeforeSend = sim.chance(0.03)
			bill.FailBeforeDelivery = sim.pick(0.03, 1)
			if bill.HeaderlessTimeout > 0 || bill.LoseNextResponse || bill.CrashAfterSend || bill.CrashBeforeSend || bill.FailBeforeDelivery > 0 {
				sim.dirty = true
			}
		}
		if refundPending && sim.chance(0.7) {
			bill.NextRefundStatus = billing.RefundPending
		}
		if sim.faults && sim.chance(0.05) {
			sim.restart()
			sim.paths["restart"]++
			sim.dirty = true
		}
		_ = tf.srv.advancePurchase(ctx, p.ID)
		bill.HeaderlessTimeout, bill.LoseNextResponse, bill.CrashAfterSend, bill.CrashBeforeSend, bill.FailBeforeDelivery = 0, false, false, false, 0
		bill.NextRefundStatus = ""
		sim.settleRefunds(p.ID)
		cur := stored()
		if sim.violation != "" {
			sim.fail(i, "%s", sim.violation)
		}
		sim.check(i, last, cur, code)
		if !sim.dirty {
			sim.checkScheduledAlerts(i, cur)
			for kind := range sim.sendFailed {
				// A failed send is followed by its backoff.
				if at := sendNextAt(cur.Facts, kind); !at.After(tf.now) && purchaseLive(cur.State) {
					sim.fail(i, "%s failed but its next-send time %s is not ahead", kind, at)
				}
			}
		}
		last = cur
	}
	steps := []time.Duration{time.Minute, 10 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour, 24 * time.Hour, 3 * 24 * time.Hour}
	chaos := 12 + sim.rng.IntN(20)
	liveNow := func() bool { return last == nil || purchaseLive(last.State) }
	for n := 0; n < chaos && liveNow(); n++ {
		pass()
		if tf.now.Before(p.CheckoutExpires.Add(providerLag)) && (pays || sim.chance(0.5)) {
			// Inside the Checkout hour time moves in minutes, so the
			// customer gets to pay before it expires.
			sim.tick(time.Duration(1+sim.rng.IntN(12)) * time.Minute)
			continue
		}
		sim.tick(steps[sim.rng.IntN(len(steps))])
	}

	// Stable: no more faults; outcomes become definite.
	sim.faults = false
	if !reg.acceptedAt.IsZero() && tf.now.Before(reg.finalAt) {
		reg.finalAt = tf.now
	}
	refundPending = false
	resolved := false
	operatorLooks := sim.chance(0.7)
	for n := 0; n < 20 && liveNow(); n++ {
		cur := last
		if !resolved && cur.Facts.Registrar == rUnknown && cur.Facts.Resolution == "" && (reg.unanswered() || reg.ambiguous(cur)) && n >= 2 && operatorLooks {
			// The registrar never answered (or answers "none", or no read
			// can tell its record): the operator looks and records the
			// outcome. "completed" needs the active record to be visible; a
			// hidden one cannot be confirmed through the door.
			outcome := transferResolvedFailed
			if _, ok := reg.Fake.Domains[domain]; ok {
				outcome = transferResolvedCompleted
			}
			_, status, msg := tf.srv.resolveTransfer(ctx, p.ID, outcome, "sim-operator", "sim")
			switch {
			case status == http.StatusOK:
				resolved = true
				sim.paths["resolved:"+outcome]++
			case outcome == transferResolvedCompleted && status == http.StatusConflict && reg.hidden:
				sim.paths["completed but hidden: not resolvable"]++
			default:
				sim.fail(i, "resolve %s: %d %s", outcome, status, msg)
			}
			if reg.ambiguous(cur) {
				sim.paths["ambiguous no-ref read"]++
			}
		}
		pass()
		sim.tick(24 * time.Hour)
	}
	// Ended: whatever it still owes goes out from the purchase pass's
	// notice step (faults are off now), once each one's backoff (a day at
	// most) is over.
	for k := 0; k < 3; k++ {
		_ = tf.srv.transferNoticesPass(ctx)
		if !liveNow() {
			sim.tick(25 * time.Hour)
		}
	}
	sim.current = ""
	end := stored()
	sim.outcomes[end.State]++
	sim.checkNoticesDelivered(i, end)
	if end.Facts.Accepted && end.Facts.Registrar == rUnknown {
		sim.paths["unknown after acceptance"]++
	}
	if end.Facts.RefundAttempt > 1 {
		sim.paths["refund attempts > 1"]++
	}
	if end.Facts.RefundAttempt > 0 {
		sim.paths["refunded"]++
	}
	if end.Facts.CaptureAttempted && end.State == PurchaseUnpaid {
		sim.paths["unpaid after a capture attempt"]++
	}
	if end.Facts.Payment == pCancelled && end.Facts.Registrar != rNotSent {
		sim.paths["hold ended after submit"]++
	}
	if len(sim.pages[p.ID]) > 0 {
		sim.paths["alerted"]++
	}
	if end.Facts.Expire.Asked && end.Facts.Cancel.Asked {
		sim.paths["authorised after the expiry was asked: hold released"]++
	}
	if end.Facts.Expire.Asked && end.State == PurchaseExpired {
		sim.paths["expired on the provider's word"]++
	}
	if purchaseLive(end.State) {
		// Only an unknown the operator has not resolved may still be live.
		if end.Facts.Registrar != rUnknown || end.Facts.Resolution != "" || !(reg.unanswered() || reg.ambiguous(end)) {
			sim.fail(i, "I10: still live after 20 stable passes: %+v facts %+v", end, end.Facts)
		}
		sim.checkAlertSchedule(i, end)
	}
	sim.checkAlertsOnce(i, end)
	// Each run stands alone: its rows go, so the store stays small.
	for _, q := range []string{`DELETE FROM domain_purchases WHERE id=?`, `DELETE FROM domain_registrations WHERE domain=?`} {
		arg := p.ID
		if strings.Contains(q, "registrations") {
			arg = domain
		}
		if _, err := tf.st.db.Exec(q, arg); err != nil {
			sim.fail(i, "cleanup: %v", err)
		}
	}
	delete(sim.pages, p.ID)
}

func (sim *transferSim) pick(p float64, n int) int {
	if sim.chance(p) {
		return n
	}
	return 0
}

func (sim *transferSim) restart() {
	tf := sim.tf
	srv, err := NewServer(tf.srv.cfg, tf.st)
	if err != nil {
		sim.t.Fatal(err)
	}
	srv.billing.ready.Store(true)
	srv.consoleMail = sim.mail
	srv.sendFederated = nil
	srv.transferClock = func() time.Time { return tf.now }
	tf.srv = srv
}

// session is the purchase's Checkout at the provider, found as a customer
// would (by reference), whatever the console recorded.
func (sim *transferSim) session(id string) string {
	list, err := sim.bill.CustomerCheckouts(context.Background(), "cus_1", time.Unix(0, 0))
	if err != nil {
		return ""
	}
	for _, c := range list {
		if c.Reference == id {
			return c.ID
		}
	}
	return ""
}

// settleRefunds moves pending refunds on: mostly succeeded, sometimes
// failed; while faults are on, some stay pending.
func (sim *transferSim) settleRefunds(id string) {
	info, ok := sim.payment(id)
	if !ok || info.PaymentIntent == "" {
		return
	}
	list, _ := sim.bill.Refunds(context.Background(), info.PaymentIntent)
	for _, r := range list {
		if r.Status != billing.RefundPending {
			continue
		}
		switch {
		case sim.faults && sim.chance(0.4):
		case sim.chance(0.35) && sim.faults:
			_ = sim.bill.SettleRefund(r.ID, billing.RefundFailed)
		default:
			_ = sim.bill.SettleRefund(r.ID, billing.RefundSucceeded)
		}
	}
}

func (sim *transferSim) payment(id string) (billing.PaymentInfo, bool) {
	session := sim.session(id)
	if session == "" {
		return billing.PaymentInfo{}, false
	}
	info, err := sim.bill.PaymentCheckout(context.Background(), session)
	return info, err == nil
}

// check asserts I1-I9 on the record after a pass.
func (sim *transferSim) check(i int, before, p *DomainPurchase, code string) {
	ctx := context.Background()
	info, _ := sim.payment(p.ID)
	captured := info.IntentStatus == "succeeded"
	var refunds []billing.RefundInfo
	if info.PaymentIntent != "" {
		refunds, _ = sim.bill.Refunds(ctx, info.PaymentIntent)
	}
	fullRefund := false
	outstanding := 0
	perAttempt := map[int]int{}
	for _, r := range refunds {
		perAttempt[r.Attempt]++
		if r.Status == billing.RefundSucceeded && r.Amount == info.AmountTotal && r.Currency == info.Currency {
			fullRefund = true
		}
		if r.Status == billing.RefundPending || r.Status == billing.RefundRequiresAction || r.Status == billing.RefundSucceeded {
			outstanding++
		}
	}
	live := purchaseLive(p.State)
	reg := p.Facts.Registrar
	if !live {
		// I1: an end only on a definite registrar outcome, an operator's
		// resolution, or before submit with nothing taken.
		if !(reg == rCompleted || reg == rFailed || p.Facts.Resolution != "" || (reg == rNotSent && !captured)) {
			sim.fail(i, "I1: ended %s with registrar %v: %+v", p.State, p.Facts.Registrar, p.Facts)
		}
		if info.IntentStatus == "requires_capture" {
			sim.fail(i, "ended %s with the authorisation still held", p.State)
		}
	}
	// Never settled blind: an outcome never seen accepted, unresolved,
	// takes no money.
	if reg == rUnknown && !p.Facts.Accepted && p.Facts.Resolution == "" && captured {
		sim.fail(i, "captured while the outcome was unknown and never accepted")
	}
	switch p.State {
	case PurchaseDone: // I2
		if !captured {
			sim.fail(i, "I2: done but not captured (%s)", info.IntentStatus)
		}
		if r, _ := sim.tf.st.DomainRegistrationFor(ctx, p.AccountID, p.Domain); r == nil || r.ZoneID != "" || !r.AutoRenew {
			sim.fail(i, "done without its zoneless registration: %+v", r)
		}
	case PurchaseUnpaid: // I3
		if _, ok := sim.reg.Fake.Domains[p.Domain]; !ok || captured {
			sim.fail(i, "I3: unpaid but completed=%v captured=%v", ok, captured)
		}
		if r, _ := sim.tf.st.DomainRegistrationFor(ctx, p.AccountID, p.Domain); r == nil || r.AutoRenew {
			sim.fail(i, "unpaid without its registration, renewal off: %+v", r)
		}
	case PurchaseFailed, PurchaseExpired: // I4
		if captured && !fullRefund && !p.Facts.RefundedOutside {
			sim.fail(i, "I4: %s with money taken and no full refund: %+v", p.State, refunds)
		}
	}
	// I5: the request is sent at most once.
	if sim.reg.requests > 1 {
		sim.fail(i, "I5: %d transfer requests", sim.reg.requests)
	}
	// I6: at most one refund outstanding; each attempt made at most once,
	// so a failed attempt is never sent again; the attempt only moves on.
	if outstanding > 1 {
		sim.fail(i, "I6: %d refunds outstanding: %+v", outstanding, refunds)
	}
	for attempt, n := range perAttempt {
		if n > 1 || attempt < 1 {
			sim.fail(i, "I6: attempt %d made %d times: %+v", attempt, n, refunds)
		}
	}
	if before != nil && p.Facts.RefundAttempt < before.Facts.RefundAttempt {
		sim.fail(i, "I6: refund attempt went back %d -> %d", before.Facts.RefundAttempt, p.Facts.RefundAttempt)
	}
	if p.Facts.RefundID != "" {
		for _, r := range refunds {
			if r.ID == p.Facts.RefundID && r.Attempt != p.Facts.RefundAttempt {
				sim.fail(i, "I6: refund %s of attempt %d recorded for attempt %d", r.ID, r.Attempt, p.Facts.RefundAttempt)
			}
		}
	}
	changed := before == nil || before.Revision != p.Revision
	// I7: live means it holds the domain and blocks deletion.
	if live && changed {
		doms, err := sim.tf.st.DomainObligations(ctx, p.AccountID)
		if err != nil || !slices.Contains(doms, p.Domain) {
			sim.fail(i, "I7: live purchase not an obligation: %v %v", doms, err)
		}
	}
	// I8: no auth code once submitted or ended, anywhere in the record.
	if (p.Facts.Registrar != rNotSent || !live) && changed {
		var raw string
		if err := sim.tf.st.db.QueryRow(`SELECT details FROM domain_purchases WHERE id=?`, p.ID).Scan(&raw); err != nil || p.AuthCode != "" || strings.Contains(raw, code) {
			sim.fail(i, "I8: auth code kept in %s: %v", p.State, err)
		}
	}
	if len(sim.leaks.leaks) > 0 {
		sim.fail(i, "auth code logged: %q", sim.leaks.leaks[0])
	}
	// Only its own record settles it: failed means the request was refused
	// or its own transfer failed.
	if reg == rFailed && p.Facts.Resolution == "" && !sim.reg.refused && !(sim.reg.final.State == registrar.TransferFailed && !sim.reg.acceptedAt.IsZero()) {
		sim.fail(i, "settled failed on a record that is not its own: %+v", p.Facts)
	}
	// I9: definite outcomes are sticky.
	if before != nil && (before.Facts.Registrar == rCompleted || before.Facts.Registrar == rFailed) && p.Facts.Registrar != before.Facts.Registrar {
		sim.fail(i, "I9: %v replaced by %v", before.Facts.Registrar, p.Facts.Registrar)
	}
}

// checkAlertsOnce: no alert kind but the weekly and the refused ones is
// delivered twice for a purchase; weekly ones are a week apart; refused
// ones a day apart, unless a new run of refusals began between them.
func (sim *transferSim) checkAlertsOnce(i int, p *DomainPurchase) {
	seen := map[string]int{}
	var weekly, refused, dayAfter []time.Time
	for _, pg := range sim.pages[p.ID] {
		seen[pg.reason]++
		switch pg.reason {
		case alertUnknownWeekly:
			weekly = append(weekly, pg.at)
		case alertRefundRefused:
			refused = append(refused, pg.at)
		case alertUnknown24h:
			dayAfter = append(dayAfter, pg.at)
		}
	}
	for reason, n := range seen {
		repeats := reason == alertUnknownWeekly || reason == alertRefundRefused ||
			reason == alertUnknown24h ||
			reason == alertCaptureFailing || reason == alertRefundMismatch ||
			reason == alertCancelFailing || reason == alertRefundFailing
		if !repeats && n > 1+sim.crashedFor(reason) {
			sim.fail(i, "I10: alert %q delivered %d times", reason, n)
		}
	}
	// Each stretch of unknown has its day-after alert: a stretch must end
	// and begin again between two, so they are at least a day apart.
	resentDayAfter := sim.crashedAfterDelivery[alertUnknown24h]
	for k := 1; k < len(dayAfter); k++ {
		if dayAfter[k].Sub(dayAfter[k-1]) >= transferUnknownAlertAfter {
			continue
		}
		if resentDayAfter > 0 {
			resentDayAfter--
			continue
		}
		sim.fail(i, "I10: day-after alerts %s apart", dayAfter[k].Sub(dayAfter[k-1]))
	}
	resent := sim.crashedAfterDelivery[alertRefundRefused]
	for k := 1; k < len(refused); k++ {
		if refused[k].Sub(refused[k-1]) >= refundRefusedAlertEvery {
			continue
		}
		if resent > 0 {
			resent-- // sent again after a crash between delivery and record
			continue
		}
		newRun := false
		for _, at := range sim.billing.runsStarted {
			newRun = newRun || (at.After(refused[k-1]) && !at.After(refused[k]))
		}
		if !newRun {
			sim.fail(i, "refused alerts %s apart with no new run of refusals", refused[k].Sub(refused[k-1]))
		}
	}
	resentWeekly := sim.crashedAfterDelivery[alertUnknownWeekly]
	for k := 1; k < len(weekly); k++ {
		if weekly[k].Sub(weekly[k-1]) < transferUnknownRepeat && resentWeekly > 0 {
			resentWeekly-- // sent again after a crash between delivery and record
			continue
		}
		if weekly[k].Sub(weekly[k-1]) < transferUnknownRepeat {
			sim.fail(i, "I10: weekly alerts %s apart", weekly[k].Sub(weekly[k-1]))
		}
	}
}

// checkAlertSchedule: a transfer still unknown at the end has had each due
// alert: the day-after one, and the weekly one no more than a pass late.
func (sim *transferSim) checkAlertSchedule(i int, p *DomainPurchase) {
	now := sim.tf.now
	if p.Facts.SubmittedAt.IsZero() || now.Before(p.Facts.SubmittedAt.Add(transferUnknownAlertAfter+24*time.Hour)) {
		return
	}
	var first, latest time.Time
	for _, pg := range sim.pages[p.ID] {
		switch pg.reason {
		case alertUnknown24h:
			first = pg.at
			latest = maxTime(latest, pg.at)
		case alertUnknownWeekly:
			latest = maxTime(latest, pg.at)
		}
	}
	if first.IsZero() {
		sim.fail(i, "I10: no day-after alert for an unknown transfer submitted %s ago", now.Sub(p.Facts.SubmittedAt))
	}
	if now.Sub(latest) > transferUnknownRepeat+2*24*time.Hour {
		sim.fail(i, "I10: weekly alert overdue: last %s ago", now.Sub(latest))
	}
}

// checkScheduledAlerts is the simulation's own reading of the alert
// schedule, written apart from dueTransferAlerts and fed the provider's
// truth for the payment: after a pass that injected nothing to stop or fail
// delivery, every scheduled alert due by its rule has been delivered for
// its current period.
//   - lapse: the purchase's hold still in place (at the provider) within a
//     day of its deadline: delivered once;
//   - capture-failing: three failed capture sends while the hold is in
//     place: delivered within the last day;
//   - capture-refused: accepted, the hold gone without a capture: once;
//   - unknown: a day after it became unknown, then within every week;
//   - refund-refused: within the last day, and since this run of refusals
//     began;
//   - refund-mismatch: within the last day;
//   - payment-mismatch: once.
func (sim *transferSim) checkScheduledAlerts(i int, p *DomainPurchase) {
	if !purchaseLive(p.State) {
		return
	}
	now, f := sim.tf.now, p.Facts
	info, ok := sim.payment(p.ID)
	// The purchase's own hold: the authorisation it took as its own (a
	// mismatched one has its own alert and is never captured).
	held := ok && info.IntentStatus == "requires_capture" && p.PaymentIntent != "" && info.PaymentIntent == p.PaymentIntent
	captured := ok && info.IntentStatus == "succeeded"
	reg := f.Registrar
	if reg == rUnknown && f.Resolution == transferResolvedFailed {
		reg = rFailed
	} else if reg == rUnknown && f.Resolution == transferResolvedCompleted {
		reg = rCompleted
	}
	latest := func(since time.Time, kinds ...string) time.Time {
		var at time.Time
		for _, pg := range sim.pages[p.ID] {
			if slices.Contains(kinds, pg.reason) && !pg.at.Before(since) && pg.at.After(at) {
				at = pg.at
			}
		}
		return at
	}
	need := func(kind string, delivered bool, why string) {
		// The unknown alerts are one schedule: the weekly one stands for the
		// day-after one once that went out.
		backoff := f.Delivery[kind].NextAt
		if kind == alertUnknown24h {
			backoff = maxTime(backoff, f.Delivery[alertUnknownWeekly].NextAt)
		}
		if !delivered && now.Before(backoff) {
			// An earlier try failed: it waits out the operator alert
			// backoff, an hour at most.
			if backoff.Sub(now) > transferAlertRetryMax {
				sim.fail(i, "alert %s backing off for %s", kind, backoff.Sub(now))
			}
			sim.paths["scheduled alert backing off: "+kind]++
			return
		}
		if !delivered {
			sim.fail(i, "scheduled alert %s due (%s) but not delivered; facts %+v", kind, why, f)
		}
		sim.paths["scheduled alert checked: "+kind]++
	}
	within := func(at time.Time, d time.Duration) bool { return !at.IsZero() && now.Sub(at) < d }
	if held {
		deadline := info.CaptureBefore
		if deadline.IsZero() {
			deadline = p.CreatedAt.Add(transferCaptureFallback)
		}
		if !now.Before(deadline.Add(-24 * time.Hour)) {
			need(alertLapse, !latest(time.Time{}, alertLapse).IsZero(), "the hold lapses within a day")
		}
		if f.CaptureFailures >= transferCaptureFailingAfter {
			need(alertCaptureFailing, within(latest(time.Time{}, alertCaptureFailing), 24*time.Hour), "capture failing")
		}
		if f.Cancel.Failures >= transferSendFailingAfter && f.Payment == pAuthorised {
			need(alertCancelFailing, within(latest(time.Time{}, alertCancelFailing), 24*time.Hour), "release failing")
		}
	}
	accepted := reg == rPending || (reg == rUnknown && f.Accepted)
	if accepted && ok && (info.IntentStatus == "canceled" || (info.IntentStatus == "requires_payment_method" && f.CaptureAttempted)) {
		need(alertCaptureRefused, !latest(time.Time{}, alertCaptureRefused).IsZero(), "accepted, the hold gone")
	}
	if reg == rUnknown {
		since := f.UnknownSince
		if since.IsZero() {
			since = f.SubmittedAt
		}
		if !since.IsZero() && !now.Before(since.Add(24*time.Hour)) {
			need(alertUnknown24h, within(latest(since, alertUnknown24h, alertUnknownWeekly), 7*24*time.Hour), "unknown for a day or more")
		}
	}
	if reg == rFailed && captured {
		if f.Refund == fFailed && f.RefundReason == refundRefused {
			at := latest(time.Time{}, alertRefundRefused)
			need(alertRefundRefused, within(at, 24*time.Hour) && (f.RefundRefusals != 1 || !at.Before(f.RefundFailedAt)), "refund refused")
		}
		if f.RefundMismatch {
			need(alertRefundMismatch, within(latest(time.Time{}, alertRefundMismatch), 24*time.Hour), "refund short of the capture")
		}
		if f.RefundSend.Failures >= transferSendFailingAfter {
			need(alertRefundFailing, within(latest(time.Time{}, alertRefundFailing), 24*time.Hour), "refund sends failing")
		}
	}
	if f.PaymentMismatch && f.Registrar == rNotSent {
		need(alertPaymentWrong, !latest(time.Time{}, alertPaymentWrong).IsZero(), "a payment not this purchase's")
	}
}

// crashedFor is how many crashes were injected between a delivery of the
// alert with this reason and its record.
func (sim *transferSim) crashedFor(reason string) int {
	n := 0
	for kind, c := range sim.crashedAfterDelivery {
		if kind == reason {
			n += c
		}
	}
	return n
}

// checkNoticesDelivered derives, from how the run ended and from the
// provider's refunds (not from the engine's own record of what it owed),
// the notices the run made due, and asserts each was delivered exactly
// once: none missing, none twice (beyond one resend per crash injected
// between its delivery and its record). And nothing is left owed.
func (sim *transferSim) checkNoticesDelivered(i int, p *DomainPurchase) {
	type want struct {
		kind  string
		count func() int
	}
	pages := func(kind string) func() int {
		return func() int {
			n := 0
			for _, pg := range sim.pages[p.ID] {
				if pg.reason == kind {
					n++
				}
			}
			return n
		}
	}
	mails := func(subject string) func() int {
		return func() int {
			n := 0
			for _, s := range sim.mail.subjects {
				if s == subject {
					n++
				}
			}
			return n
		}
	}
	var wants []want
	failedAfterSubmit := p.Facts.Registrar == rFailed || p.Facts.Resolution == transferResolvedFailed
	switch p.State {
	case PurchaseDone:
		wants = append(wants, want{noticeOwnerDone, mails(fmt.Sprintf(transferOwnerCopy.DoneSubject, p.Domain))})
	case PurchaseUnpaid:
		wants = append(wants, want{alertUnpaid, pages(alertUnpaid)}, want{noticeOwnerUnpaid, mails(fmt.Sprintf(transferOwnerCopy.UnpaidSubject, p.Domain))})
	case PurchaseFailed:
		if failedAfterSubmit {
			wants = append(wants, want{noticeOwnerFailed, mails(fmt.Sprintf(transferOwnerCopy.FailedSubject, p.Domain))})
		}
	}
	if info, ok := sim.payment(p.ID); ok && info.PaymentIntent != "" {
		list, _ := sim.bill.Refunds(context.Background(), info.PaymentIntent)
		for _, r := range list {
			if r.Status == billing.RefundFailed || r.Status == billing.RefundCanceled {
				wants = append(wants, want{refundFailedAlert(r.Attempt), pages(refundFailedAlert(r.Attempt))})
			}
		}
	}
	for _, w := range wants {
		n, extra := w.count(), sim.crashedAfterDelivery[w.kind]
		if n == 0 || n > 1+extra {
			sim.fail(i, "notice %s delivered %d times (crashes after delivery %d), ended %s: %+v", w.kind, n, extra, p.State, p.Facts)
		}
	}
	// No owner email the run did not make due.
	for _, s := range sim.mail.subjects {
		if !strings.Contains(s, p.Domain) {
			continue
		}
		found := false
		for _, w := range wants {
			found = found || (strings.HasPrefix(w.kind, "owner-") && w.count() > 0 && s == ownerSubject(w.kind, p.Domain))
		}
		if !found {
			sim.fail(i, "owner email %q not due (ended %s)", s, p.State)
		}
	}
	if owed := outstandingNotices(p.Facts); len(owed) > 0 {
		sim.fail(i, "still owed after recovery: %v", owed)
	}
}

func ownerSubject(kind, domain string) string {
	switch kind {
	case noticeOwnerDone:
		return fmt.Sprintf(transferOwnerCopy.DoneSubject, domain)
	case noticeOwnerUnpaid:
		return fmt.Sprintf(transferOwnerCopy.UnpaidSubject, domain)
	}
	return fmt.Sprintf(transferOwnerCopy.FailedSubject, domain)
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
