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
)
