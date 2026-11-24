package console

import (
	"fmt"
	"net/http"
	"strings"
)

// Copy for transfers in (spec §12.3), approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md. No
// registrar or DNS host is named; nothing says the domain renews.

// domainTransferCopy is the start door's refusals.
var domainTransferCopy = map[string]string{
	"authCode":    "Enter the transfer code from the domain’s current registrar.",
	"notOffered":  "Transfers for this ending aren’t available yet.",
	"dnssec":      "This domain uses DNSSEC, which can’t be moved here yet. Turn DNSSEC off at its DNS host and wait a day before moving it.",
	"dnsUnread":   "We couldn’t check this domain’s DNS just now. Try again in a minute.",
	"nameservers": "We couldn’t read this domain’s nameservers. Check that it’s registered and that its DNS works, then check again.",
	"unavailable": "moving domains here is unavailable right now",
}

// domainTransferNotNow is the refusal when the registrar's transfer check
// says the domain cannot move now, chosen by the check's reason (never by
// parsing an error). An empty or unknown reason gets the generic line.
var domainTransferNotNow = map[string]string{
	"locked":         "This domain is locked at its current registrar. Unlock it there, then check again.",
	"recent":         "This domain was registered or moved in the last 60 days, so it can’t move yet. Try again once 60 days have passed.",
	"expired":        "This domain expired too long ago to move. Renew it at its current registrar first.",
	"not_registered": "This domain isn’t registered, so there’s nothing to move. You can buy it instead.",
	"":               "This domain can’t be moved right now.",
}

func transferNotNowRefusal(reason string) *doorRefusal {
	msg, ok := domainTransferNotNow[reason]
	if !ok {
		msg = domainTransferNotNow[""]
	}
	return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: msg}
}

// transferFormCopy is the transfer form (Move to Carloku) and its refusal
// page. {domain} is filled by the page; And joins the last two
// nameservers. Every refusal's own line is domainTransferCopy's,
// domainTransferNotNow's or the buy door's.
var transferFormCopy = struct {
	Title, Lede, Summary                     string
	TilePrice, PriceDetail                   string
	TileTakes, TakesValue, TakesDetail       string
	Nameservers, And                         string
	BeforeTitle, BeforeNote, Unlock, GetCode string
	AuthCode, RegisteredNote                 string
	Back, CheckAgain, MoneyBack              string
}{
	Title:          "Move {domain} to Carloku",
	Lede:           "Your DNS and email don’t change. Only the registration moves.",
	Summary:        "The move",
	TilePrice:      "Price",
	PriceDetail:    "adds one year to its expiry",
	TileTakes:      "Time",
	TakesValue:     "Usually 5 days",
	TakesDetail:    "Approve it sooner at the current registrar. If the registrar does not answer, it stays open.",
	Nameservers:    "Its current nameservers are:",
	And:            " and ",
	BeforeTitle:    "Before you start",
	BeforeNote:     "At the registrar where {domain} is now:",
	Unlock:         "Unlock the domain.",
	GetCode:        "Get its transfer code. It may be called an auth code.",
	AuthCode:       "Transfer code",
	RegisteredNote: "The domain will be registered to you.",
	Back:           "Back",
	CheckAgain:     "Check again",
	MoneyBack:      "If the move doesn’t go through, a hold is released or your payment is refunded in full.",
}

// transferCardCopy is a transfer's purchase card: its step labels (the one
// source of a live transfer's status line on its domain, too), its words by
// stage and its chips. {domain}, {date} and {amount} are filled by the card.
var transferCardCopy = struct {
	Heading                                                      string
	StepPaid, StepSending, StepSent, StepWaiting, StepRegistered string
	SentToday, SentYesterday, SentDaysAgo                        string
	StatusAwaiting, StatusRefunding                              string
	AwaitingTitle, AwaitingLede                                  string
	MovingTitle, SendingLede, WaitingLede, WaitingNote           string
	SlowLede, SlowNote                                           string
	DoneTitle, DoneLede, DoneLedeNoDate, SeeDomain, Ownership    string
	FailedTitle, ChipFailed, ChipNotCharged, ChipRefunded        string
	ChipRefunding, NotChargedNote, RefundedNote, RefundingNote   string
	TryAgain, ExpiredTitle, ExpiredLede, UnpaidTitle, UnpaidLede string
	PollError                                                    string
	// A refusal while the card hold is still being released; arrived but
	// not yet paid for; refunded another way than to the card.
	StatusReleasing, ReleasingNote, ArrivedLede, RefundedOutsideNote string
	// The card stopped checking on the move, and its link to reload it.
	StaleNote, Reload string
}{
	// approved by delegation (Luna), 2026-11-22:
	// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md.
	StaleNote:           "This page has stopped updating. The move is not affected.",
	Reload:              "Reload the page",
	StatusReleasing:     "Releasing your card hold",
	ReleasingNote:       "Nothing was charged. We’re releasing the hold on your card. The domain stays where it was, and its DNS and email didn’t change.",
	ArrivedLede:         "The transfer for {domain} was accepted. We’re taking the payment now, and this page will update when it’s done. Its DNS and email didn’t change.",
	RefundedOutsideNote: "We refunded the {amount} in full. The domain stays where it was, and its DNS and email didn’t change.",
	Heading:             "Move to Carloku",
	StepPaid:            "Payment held",
	StepSending:         "Sending the transfer",
	StepSent:            "Sent",
	StepWaiting:         "Waiting for the current registrar",
	StepRegistered:      "Arrived here",
	SentToday:           "today",
	SentYesterday:       "yesterday",
	SentDaysAgo:         "{n} days ago",
	StatusAwaiting:      "Waiting for payment",
	// The status line while a refund is under way.
	StatusRefunding: "Refunding your payment",
	AwaitingTitle:   "Almost there",
	AwaitingLede:    "Finish paying to move {domain} here. Your checkout stays open for an hour.",
	MovingTitle:     "Moving {domain}",
	SendingLede:     "We’ve placed a hold on your card. We’re sending the transfer to {domain}’s current registrar. Your DNS and email keep working.",
	WaitingLede:     "We’re waiting for {domain}’s current registrar to let it go. It can take up to five days, or longer if the registrar does not answer. Approve it there to finish sooner.",
	WaitingNote:     "Look for an email from the current registrar, or its transfers section, to approve the move. You can leave this page. Your DNS and email keep working.",
	SlowLede:        "We’re still waiting for {domain}’s current registrar. This is taking longer than usual. We keep checking and will update this page when it answers.",
	SlowNote:        "You can still approve it at the current registrar. Your DNS and email keep working the whole time.",
	DoneTitle:       "{domain} is registered here",
	DoneLede:        "It now expires on {date}, one year later than before. Its DNS and email didn’t change.",
	DoneLedeNoDate:  "A year was added to its registration. Its DNS and email didn’t change.",
	SeeDomain:       "See {domain}",
	Ownership:       "It’s registered in your name, so it’s yours to keep or take elsewhere.",
	FailedTitle:     "{domain} didn’t move",
	ChipFailed:      "Didn’t move",
	ChipNotCharged:  "Not charged",
	ChipRefunded:    "Refunded",
	ChipRefunding:   "Refunding",
	NotChargedNote:  "The hold on your card has been released. The domain stays where it was, and its DNS and email didn’t change.",
	RefundedNote:    "We refunded the {amount} to your card. It can take a few days to show. The domain stays where it was, and its DNS and email didn’t change.",
	RefundingNote:   "We’re refunding the {amount} to your card. The domain stays where it was, and its DNS and email didn’t change.",
	TryAgain:        "Try again",
	ExpiredTitle:    "The move didn’t start",
	ExpiredLede:     "Nothing was charged and nothing was sent. If you still want to move {domain}, start again.",
	UnpaidTitle:     "{domain} has moved, but the payment didn’t go through",
	UnpaidLede:      "Its registration is here now, and its DNS and email didn’t change. We’ll be in touch about paying for it.",
	PollError:       "We can’t check on the move just now. It carries on, so try refreshing in a minute.",
}

// transferFailureReason is a failed transfer's reason in plain words, for
// the owner's email and the card. An empty or unknown reason gets the
// generic line.
var transferFailureReason = map[string]string{
	"auth_code":      "The current registrar didn’t accept the transfer code. Get a new code there and try again.",
	"rejected":       "The current registrar refused the transfer. Ask them why, then try again.",
	"timeout":        "The current registrar didn’t answer in time.",
	"locked":         "The domain was still locked at its current registrar.",
	"recent":         "The domain was registered or moved in the last 60 days.",
	"expired":        "The domain had expired too long ago to move.",
	"not_registered": "The domain isn’t registered.",
	"":               "The transfer didn’t go through.",
}

func transferFailureWords(reason string) string {
	if msg, ok := transferFailureReason[reason]; ok {
		return msg
	}
	return transferFailureReason[""]
}

// transferOwnerCopy is the owner's email when a transfer finishes after
// it was sent. Each subject takes the domain.
var transferOwnerCopy = struct {
	DoneSubject, DoneBody, UnpaidSubject, UnpaidBody  string
	FailedSubject, FailedRefunded, FailedNothingTaken string
}{
	DoneSubject:        "%s has moved",
	DoneBody:           "Your domain’s registration has moved here, and a year has been added. Its DNS and email haven’t changed.",
	UnpaidSubject:      "Payment for %s needs attention",
	UnpaidBody:         "Your domain’s registration has moved here, but the payment didn’t go through. We’ll contact you about paying for it.",
	FailedSubject:      "%s didn’t move",
	FailedRefunded:     "We’ve refunded your payment in full. The domain stays where it was, and its DNS and email haven’t changed.",
	FailedNothingTaken: "Nothing was charged, and the hold on your card has been released. The domain stays where it was, and its DNS and email haven’t changed.",
}

// transferAlertCopy is the operator's alert reason for each alert kind
// (operator-facing; the body is domainPurchaseCopy.OperatorBody).
var transferAlertCopy = map[string]string{
	alertUnknown24h:     "transfer outcome unknown for a day; check the registrar, then resolve it",
	alertLapse:          "transfer outcome unknown and the card authorisation lapses within a day",
	alertUnknownWeekly:  "transfer outcome still unknown; resolve it once the registrar answers",
	alertCaptureRefused: "transfer accepted but the capture was refused or the hold ended",
	alertCaptureFailing: "capture of an accepted transfer keeps failing while the hold is in place; check the payment provider",
	alertRefundRefused:  "the payment provider refuses the refund of a failed transfer; retried with backoff. Once refunded another way, resolve it as refunded_outside",
	alertRefundMismatch: "a refund of a failed transfer succeeded for less than the capture; refund the rest by hand",
	alertPaymentWrong:   "the transfer authorisation does not match its amount, currency or payment; check the payment provider",
	alertUnpaid:         "transfer completed but nothing was captured: recorded unpaid",
	// approved by delegation (Luna), 2026-11-22: operator-facing.
	// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md.
	alertCancelFailing: "releasing the card hold for a transfer keeps failing; retried with backoff. check the payment provider before the hold lapses",
	alertRefundFailing: "sending the refund for a failed transfer keeps failing; retried with backoff. check the payment provider",
}

// transferNoticeDroppedCopy is the operator's alert reason when an owner
// email was given up (alertNoticeDropped); %s is the email's kind (done,
// unpaid or failed),
// operator-facing. approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md.
const transferNoticeDroppedCopy = "the owner email %s for this transfer could not reach every owner (an address was refused or blocked, no email sender is configured, or the account was deleted) and was given up; contact the owners another way"

func transferAlertReason(kind string) string {
	if msg, ok := transferAlertCopy[kind]; ok {
		return msg
	}
	if notice, ok := strings.CutPrefix(kind, alertNoticeDropped); ok {
		// done, unpaid or failed: the email's kind without its prefix.
		return fmt.Sprintf(transferNoticeDroppedCopy, strings.TrimPrefix(notice, "owner-"))
	}
	if attempt, ok := strings.CutPrefix(kind, alertRefundFailed); ok {
		return "transfer failed and refund attempt " + attempt + " failed; a new attempt is under way"
	}
	return kind
}

// transferLapseCopy is the lapse alert by what the registrar has said.
var transferLapseCopy = map[registrarOutcome]string{
	rNotSent:   "transfer not sent yet and the card authorisation lapses within a day",
	rUnknown:   "transfer outcome unknown and the card authorisation lapses within a day",
	rPending:   "transfer accepted but not captured, and the card authorisation lapses within a day",
	rCompleted: "transfer completed but not captured, and the card authorisation lapses within a day",
	rFailed:    "transfer failed and the card authorisation, not yet released, lapses within a day",
}

// transferAlertReasonFor is transferAlertReason worded from the facts: the
// lapse alert says what the registrar has said, not that it is unknown.
func transferAlertReasonFor(kind string, f transferFacts) string {
	if kind == alertLapse {
		if msg, ok := transferLapseCopy[effectiveRegistrar(f)]; ok {
			return msg
		}
	}
	return transferAlertReason(kind)
}
