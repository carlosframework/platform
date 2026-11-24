package console

import (
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
)

// The outcomes a transfer has recorded, and the facts decideTransfer reads.
// Each outcome is stored in purchase details as a stable string, never its
// number, so reordering the constants never changes a stored record. A
// stored string this build does not know fails the read rather than decoding
// as the zero outcome: a zero registrar outcome is "not sent", and reading an
// unknown one as that would invite a second send.

// registrarOutcome is what the registrar has said about the transfer request.
type registrarOutcome int

const (
	rNotSent   registrarOutcome = iota // never sent
	rUnknown                           // sent, no definite answer
	rPending                           // accepted
	rCompleted                         // the domain arrived
	rFailed                            // refused or failed; the reason is kept beside it
)

var registrarOutcomeNames = []string{
	rNotSent:   "not_sent",
	rUnknown:   "unknown",
	rPending:   "pending",
	rCompleted: "completed",
	rFailed:    "failed",
}

// paymentOutcome is the transfer's payment as last read from the provider.
type paymentOutcome int

const (
	pUnknown    paymentOutcome = iota // not read yet
	pAwaiting                         // Checkout open, no authorisation yet: includes a declined card the customer may retry
	pAuthorised                       // requires_capture
	pCaptured                         // succeeded
	pCancelled                        // Checkout expired, authorisation cancelled or lapsed: nothing taken
	pFailed                           // requires_payment_method or another definite failure AFTER a capture attempt, nothing taken
)

var paymentOutcomeNames = []string{
	pUnknown:    "unknown",
	pAwaiting:   "awaiting",
	pAuthorised: "authorised",
	pCaptured:   "captured",
	pCancelled:  "cancelled",
	pFailed:     "failed",
}

// refundOutcome is the current refund attempt's outcome.
type refundOutcome int

const (
	fNone      refundOutcome = iota // no refund attempt
	fPending                        // current attempt pending or requires_action
	fSucceeded                      // current attempt succeeded AND amount and currency equal the capture
	fFailed                         // current attempt failed or canceled
)

var refundOutcomeNames = []string{
	fNone:      "none",
	fPending:   "pending",
	fSucceeded: "succeeded",
	fFailed:    "failed",
}

// transferFacts is everything decideTransfer reads. All but Now is stored
// in the purchase's details.
type transferFacts struct {
	Registrar       registrarOutcome      `json:",omitempty"`
	RegistrarReason string                `json:",omitempty"`
	Completed       *registrar.Registered `json:",omitempty"`
	// Accepted is set once a status read has shown the transfer pending or
	// completed. It survives a later "none" or unreadable answer (which
	// reads as rUnknown), so a transfer the registrar accepted is still
	// captured while its outcome is unknown.
	Accepted bool `json:",omitempty"`
	// TransferRef is the registrar's identity for this purchase's transfer
	// record (from the request's answer, or the first read accepted as
	// ours). Reads name it, so an earlier record of the same domain, such
	// as a failed transfer before this one, never settles this purchase.
	TransferRef string         `json:",omitempty"`
	Payment     paymentOutcome `json:",omitempty"`
	Refund      refundOutcome  `json:",omitempty"`
	// RefundAttempt numbers refund attempts from 1; 0 is untagged.
	RefundAttempt int    `json:",omitempty"`
	RefundID      string `json:",omitempty"`
	// RefundReason is refundRefused when the provider refused the current
	// attempt's create outright (nothing made); RefundFailedAt is when, and
	// RefundRefusals how many creates in a row were refused (the backoff).
	RefundReason     string               `json:",omitempty"`
	RefundFailedAt   time.Time            `json:",omitzero"`
	RefundRefusals   int                  `json:",omitempty"`
	Resolution       string               `json:",omitempty"` // operator: "", "failed", "completed", "refunded_outside"
	CaptureAttempted bool                 `json:",omitempty"`
	CheckoutExpires  time.Time            `json:",omitzero"`
	Alerts           map[string]time.Time `json:",omitempty"` // alert or notice kind -> last delivered
	// Owed is the notices (operator alerts and owner emails) a transition
	// made due, kind -> when, recorded in the same move as the transition
	// and never cleared: one is outstanding until Alerts holds its delivery.
	Owed map[string]time.Time `json:",omitempty"`
	// CaptureFailures counts capture sends that failed in a row (capped at
	// the length of transferSendSchedule); CaptureError is the last one's
	// kind. They never decide the payment: its read does. CaptureNextAt is
	// when the next capture may be sent (the backoff after a failure), and
	// CaptureKey numbers its idempotency key (captureKey).
	CaptureFailures int       `json:",omitempty"`
	CaptureError    string    `json:",omitempty"`
	CaptureNextAt   time.Time `json:",omitzero"`
	CaptureKey      int       `json:",omitempty"`
	// Cancel is the release of the hold's sends, Expire the Checkout
	// expiry's, RefundSend the current refund attempt's create (whose key
	// never changes within the attempt): each bounded like the capture.
	Cancel     transferSends `json:",omitzero"`
	Expire     transferSends `json:",omitzero"`
	RefundSend transferSends `json:",omitzero"`
	// CapturedTotal is what was captured, tax included (the Checkout's
	// total), recorded when a read first shows the capture. A refund
	// returns it; 0 on a record from before it was kept.
	CapturedTotal int64 `json:",omitempty"`
	// Delivery is each notice's delivery while it is retried; Dropped is the
	// notices given up (no one left who can be reached), kind -> when. A
	// dropped notice is no longer outstanding.
	Delivery map[string]noticeDelivery `json:",omitempty"`
	Dropped  map[string]time.Time      `json:",omitempty"`
	// UnknownSince is when the registrar outcome last became rUnknown (zero
	// while it is not); ReadFailures counts status reads failing in a row.
	UnknownSince time.Time `json:",omitzero"`
	ReadFailures int       `json:",omitempty"`
	// RefundMismatch: the current refund succeeded but is not the full
	// capture. PaymentMismatch: before submit, an authorisation whose amount,
	// currency or PaymentIntent is not this purchase's.
	RefundMismatch  bool `json:",omitempty"`
	PaymentMismatch bool `json:",omitempty"`
	// RefundedOutside: an operator confirmed the capture was refunded
	// another way (the provider kept refusing the refund). Kept apart from
	// Registrar and Resolution, which say what happened to the transfer.
	RefundedOutside bool      `json:",omitempty"`
	Now             time.Time `json:"-"`
	SubmittedAt     time.Time `json:",omitzero"`
	CaptureBefore   time.Time `json:",omitzero"`
}

// transferSends is one kind of money send's record: how many in a row
// failed (capped at the length of transferSendSchedule), the last one's
// kind, when the next may go (the backoff, a fact decideTransfer reads) and
// the number its idempotency key carries. Asked is set once the first send
// is recorded (the Checkout expiry: the console has asked the provider to
// end the session).
type transferSends struct {
	Asked    bool      `json:",omitempty"`
	Failures int       `json:",omitempty"`
	Error    string    `json:",omitempty"`
	NextAt   time.Time `json:",omitzero"`
	Key      int       `json:",omitempty"`
}

// noticeDelivery is one notice's delivery so far: the owners already
// emailed (never emailed it again), the owners given up on (blocked, or no
// way to reach them), how many tries in a row failed and when the next may
// go.
type noticeDelivery struct {
	To       []string  `json:",omitempty"`
	Refused  []string  `json:",omitempty"`
	Failures int       `json:",omitempty"`
	NextAt   time.Time `json:",omitzero"`
}

func (o registrarOutcome) String() string { return outcomeName(registrarOutcomeNames, int(o)) }
func (o paymentOutcome) String() string   { return outcomeName(paymentOutcomeNames, int(o)) }
func (o refundOutcome) String() string    { return outcomeName(refundOutcomeNames, int(o)) }

func (o registrarOutcome) MarshalText() ([]byte, error) {
	return marshalOutcome("registrar", registrarOutcomeNames, int(o))
}
func (o paymentOutcome) MarshalText() ([]byte, error) {
	return marshalOutcome("payment", paymentOutcomeNames, int(o))
}
func (o refundOutcome) MarshalText() ([]byte, error) {
	return marshalOutcome("refund", refundOutcomeNames, int(o))
}

func (o *registrarOutcome) UnmarshalText(b []byte) error {
	n, err := unmarshalOutcome("registrar", registrarOutcomeNames, b)
	*o = registrarOutcome(n)
	return err
}

func (o *paymentOutcome) UnmarshalText(b []byte) error {
	n, err := unmarshalOutcome("payment", paymentOutcomeNames, b)
	*o = paymentOutcome(n)
	return err
}

func (o *refundOutcome) UnmarshalText(b []byte) error {
	n, err := unmarshalOutcome("refund", refundOutcomeNames, b)
	*o = refundOutcome(n)
	return err
}

func outcomeName(names []string, n int) string {
	if n < 0 || n >= len(names) {
		return fmt.Sprintf("outcome(%d)", n)
	}
	return names[n]
}

func marshalOutcome(kind string, names []string, n int) ([]byte, error) {
	if n < 0 || n >= len(names) {
		return nil, fmt.Errorf("console: %s outcome %d has no name", kind, n)
	}
	return []byte(names[n]), nil
}

func unmarshalOutcome(kind string, names []string, b []byte) (int, error) {
	for n, name := range names {
		if string(b) == name {
			return n, nil
		}
	}
	return 0, fmt.Errorf("console: unknown %s outcome %q", kind, b)
}
