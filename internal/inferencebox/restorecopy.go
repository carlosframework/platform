package inferencebox

// Task 2's approved text (docs/superpowers/notes/inference-box-copy.md),
// verbatim; approved_inference_box_copy_test.go pins every one. A string
// changes only with a new copy review: the note first, then the pin, then
// this file.

// The restore confirm leaf's usage and its one flag (the root package's
// leaf prints them).
const (
	UsageRestore = "usage: carlos inference restore confirm [-accept <fingerprint>]"
	FlagAccept   = "the fingerprint printed by restore confirm; the gateway then serves that database"
)

// The restore reasons: Evidence.Reason, serve.pending and print.header.
// Ensure returns ReasonNew or ReasonRestored; serve uses ReasonChanged when
// the file was already present, which also covers a gateway restarted while
// pending (preflight F14).
const (
	ReasonNew      = "new database"
	ReasonRestored = "restored from the replica"
	ReasonChanged  = "the file changed, or the gateway restarted before a confirm"
)

// The confirm outcomes (the control protocol, control.go), printed after
// the leaf's "carlos inference restore confirm: " prefix when they are
// errors.
const (
	msgConfirmNotRoot        = "run this as root: only root can confirm a restore"
	msgConfirmGatewayDown    = "the gateway is not running on this box; start carlos-inference.service, then run this again"
	msgConfirmForbidden      = "the gateway refused this user; only root can confirm a restore"
	msgConfirmNotPending     = "nothing to confirm: the database on this box is already confirmed"
	msgConfirmMismatch       = "that fingerprint does not match this database; run carlos inference restore confirm and check the facts again"
	msgConfirmOK             = "confirmed: the gateway starts serving this database, and the replicator ships it within 10 s"
	msgConfirmRecoveryFailed = "confirmed, but recovery failed: %s; the gateway retries every 30 s and the replicator ships the database meanwhile; see journalctl -u carlos-inference.service"
	msgConfirmNotConfirmed   = "not confirmed: %s; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state"
	msgConfirmUnknown        = "confirm sent, but the result is unknown: %s; run carlos inference restore confirm to check the state"
)

// msgConfirmStateUnreadable is restore confirm's answer when the gateway
// cannot say whether the database is confirmed (GET /restore's 503, or an
// answer it could not read). It is the approved flush.confirm_error text,
// pinned here ahead of Task 3 (approved_inference_box_copy_test.go's
// pinnedAhead); Task 3's Flush uses this constant.
const msgConfirmStateUnreadable = "cannot read whether the database is confirmed: %s"

// The printout (printout.go), in its approved order.
const (
	msgPrintHeader            = "restore pending: %s"
	msgPrintServesNothing     = "the gateway on this box serves nothing until this database is confirmed"
	msgPrintThisBox           = "this box       %s"
	msgPrintGatewayBoxSame    = "gateway_box    %s (the signed object names this box)"
	msgPrintGatewayBoxOther   = "gateway_box    %s (the signed object names another box)"
	msgPrintGatewayBoxUnknown = "gateway_box    unknown"
	msgPrintMoveHint          = "moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to %s"
	msgPrintNotMove           = "otherwise, do not confirm on this box"
	msgPrintSrcRestored       = "restored database"
	msgPrintSrcHB             = "heartbeat %s"
	msgPrintFactRestored      = "last settlement %s, revision %d"
	msgPrintFactHB            = "written %s, revision %d"
	msgPrintNewest            = "(newest; compared below)"
	msgPrintHBMissing         = "none in the bucket"
	msgPrintHBUnreadable      = "could not be read: %s"
	msgPrintHBPending         = "written %s by this gateway while pending; it shows the restored database, not the state before the restore"
	msgPrintNoComparison      = "no heartbeat from before the restore to compare with"
	msgPrintNone              = "none"
	msgPrintBalancesTitle     = "available balance, by account"
	msgPrintColAccount        = "account"
	msgPrintColRestored       = "restored"
	msgPrintColHB             = "heartbeat"
	msgPrintCreditsTitle      = "credit ids applied, by account"
	// The four credits headings are two lines each, split at " / ".
	msgPrintColCrRestored   = "restored / all time"
	msgPrintColCrHB         = "heartbeat / 90 days"
	msgPrintColCrObject     = "signed / object"
	msgPrintColCrMissing    = "signed, not / restored"
	msgPrintSignedWillApply = "the gateway applies signed credits it has not restored once it serves"
	msgPrintRefused         = "refused credit ids, not counted above: %s"
	msgPrintObjectExpired   = "signed object revision %d expired at %s; its credits are shown for comparison only"
	msgPrintObjectBad       = "signed object not shown: %s"
	msgPrintCaptured        = "facts captured at %s, when the gateway started"
	msgPrintRun             = "to serve this database, run:"
	msgPrintAcceptLine      = "carlos inference restore confirm -accept %s"
	msgPrintDont            = "if anything looks wrong, do not confirm; stop carlos-inference.service and restore again"
)
