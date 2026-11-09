package console

// Door errors for the billing problem doors (apibilling.go). Approved by
// delegation (Luna), 2026-10-25: docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-6A.md.
// Apply later edits through a copy pass, not by hand.
const (
	billingCopyOff          = "billing is off on this deployment. set CARLOS_BILLING on the console to turn it on"
	billingCopyStillLive    = "the subscription is still live at the provider. cancel it there, then close the problem"
	billingCopyNoteRequired = "say what you did in stripe with -note"
	billingCopyClosed       = "this problem is already closed"
	billingCopyProviderDown = "the billing provider did not answer. try again in a minute"
	billingCopyFailed       = "could not read or save billing problems. try again"
	// Plans 6b drafts (Call 17), for the operation_unresolved close; the Luna
	// pass replaces them.
	billingCopyOpEvidence       = "start -note with executed or not-executed, based on the request log in the stripe dashboard"
	billingCopyOpExecutedUnseen = "the request log says it executed, but the subscription does not show it. fix the subscription in stripe first, then close"
	// Plans 6b draft (Task 11), for the seats_unpaid close.
	billingCopySeatsStillOver = "the account still has more members than paid seats. remove members first"
	// Plans 6b draft (Task 14), for the house door.
	billingCopyHouseNote = "say why with -note"
)

// Door errors for the payments door (apibilling.go). Approved by Paul,
// 2026-11-09: docs/superpowers/plans/2026-11-09-billing-dashboard-1-copy.md
// (BDC-30, BDC-31). Apply later edits through a copy pass, not by hand.
const (
	billingCopyMonth = "month must be YYYY-MM, for example 2026-11"
	billingCopyKind  = "kind must be subscription, once_off, refund, fee or unmatched"
)
