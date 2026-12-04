package console

// Every user-facing string of the interactive passkey gate's settings door
// and approve page (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md),
// grouped by the spec section that asks for it.
//
// The copy was reviewed (Task 2, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md).
// Tests compare against the constants, never against literal text, so a
// change needs no test edit. Keep each string's format verbs (their order
// and kind) when changing it, or change its one caller with it.

// §6.2, §6.3: the settings door (PUT /api/cli/apps/{account}/{app}/interactive),
// JSON error messages, in the CLI's lower-case sentence style.
const (
	// The body set interactive and an approval setting together; they live
	// in two stores, so one approval could not apply both.
	copyPolicyMixed = "change interactive on or off in one request, and the approval settings in another"
	// A member asked for a loosening.
	copyPolicyLoosenOwnerOnly = "only an owner of the account can turn approvals off, turn owner approval off, or raise or remove the session limit"
	// Owner approval with passkey approval off.
	copyPolicyOwnerNeedsPasskey = "owner approval needs passkey approval on: the person who asks approves first, then another owner"
	// Owner approval in an account with one owner.
	copyPolicyOwnerNeedsTwoOwners = "owner approval needs at least two owners in the account, so someone other than the person who asks can approve"
	// A limit outside 5 minutes to 6 hours, or not whole minutes.
	copyPolicyLimitRange = "the session limit must be whole minutes from 5 minutes to 6 hours, or none"
	// A loosening while interactive sessions are off. The app, the app.
	copyPolicyLoosenWhileOff = "interactive sessions are off for %s. turn them on first with carlos apps set %s --interactive on, then ask again"
	// A second loosening while one waits. The app, who asked, the expiry.
	copyPolicySettingLive = "a change to %s's interactive settings is already waiting for approval: asked by %s, it expires at %s"
	// The passkey reset is confirmed; the bucket write failed or went
	// unanswered, so it may or may not have landed. The app, what the
	// bucket write's refusal said, the app.
	copyPolicyResetBucketFailed = "passkey approval for %s is back on. the change to interactive sessions could not be confirmed (%s): check with carlos apps interactive %s"
	// The app was removed and its name reused while the request waited. The
	// app.
	copyPolicyAppChanged = "%s changed while this request waited. run the command again"
	// A database failure.
	copyPolicyFailed = "could not change the interactive settings. try again"
	// A database failure on the read (GET, carlos apps interactive).
	copyPolicyReadFailed = "could not read the interactive settings. try again"
)

// §6.3: the words a policy is described in, for audit rows, the approve
// page and the CLI's poll answer.
const (
	copyPolicyPasskeyOn    = "passkey approval on"
	copyPolicyPasskeyOff   = "passkey approval off"
	copyPolicyOwnerOn      = "owner approval on"
	copyPolicyOwnerOff     = "owner approval off"
	copyPolicyLimitNone    = "no session limit"
	copyPolicyLimit        = "a %s session limit" // the limit, e.g. 30m0s
	copyPolicyWordsJoin    = ", "
	copyPolicyChangeNoWord = "no change"
)

// §8: audit sentences the settings door and the approve page write.
const (
	// interactive-policy-requested: the change, the app, the code.
	auditPolicyRequested = "asked for %s on %s, waiting for a passkey approval (code %s)"
	// interactive (a tightening, applied at once): the change, the app.
	auditPolicyTightened = "set %s for %s (cli)"
	// interactive (a loosening, applied at its approval): the change, the
	// app, the approver.
	auditPolicyApproved = "set %s for %s, approved by %s with a passkey"
	// interactive (the passkey reset of §6.2, written before the bucket
	// write, so it claims nothing about interactive itself): the app, then
	// the on or off asked for.
	auditPolicyReset = "turned passkey approval back on for %s, on a request to turn interactive sessions %s"
	// interactive-approval-cancelled, by the CLI: the change, the app.
	auditPolicyCancelled = "cancelled the request for %s on %s"
	// interactive-approval-cancelled, by a request to turn interactive off
	// (written before the bucket write, so it names the request, never the
	// outcome): the change, the app, the request's code.
	auditPolicyCancelledOff = "the request for %s on %s (code %s) was cancelled by a request to turn interactive sessions off"
	// interactive-approval-cancelled, at apply: the change, the app, why.
	auditPolicyRefusedAtApply = "the request for %s on %s was cancelled: %s"
	// interactive-approval-expired, a settings request (written by the run
	// sweep): the change, the app.
	auditPolicyExpired = "nobody approved the request for %s on %s in time"
	// interactive-approved: the requester's session, the instance, the
	// gesture time.
	auditSessionApproved = "approved their session on %s with a passkey (gesture at %s)"
	// interactive-owner-approved: whose session, the instance, the gesture
	// time.
	auditSessionOwnerApproved = "approved %s's session on %s as an owner, with a passkey (gesture at %s)"
	// interactive-approval-denied: whose request, what it was for.
	auditApprovalDenied = "denied %s's request for %s"
	// What a denied request was for: a session on an instance, or a change.
	auditApprovalForSession = "a session on %s"
	auditApprovalForChange  = "%s on %s"
)

// §7.4: the approve page.
const (
	copyApproveTitleSession = "Approve a terminal session"
	copyApproveTitleSetting = "Approve a settings change"
	// Signed out: the sign-in page's banner.
	copyApproveSignIn = "Sign in to approve a terminal session."
	// The bare page.
	copyApproveTypeCode = "Type the code your terminal printed."
	copyApproveCodeHint = "Codes look like WXYZ-4823 and last ten minutes."
	copyApproveContinue = "Continue"
	// A code no request the viewer may see is waiting on. The same answer
	// for a wrong code and someone else's (no oracle).
	copyApproveUnknown = "No request is waiting on that code. Check what your terminal printed. Codes last ten minutes."
	// The budgets.
	copyApproveTooManyTitle = "Too many attempts"
	copyApproveTooMany      = "Too many wrong codes. Wait a minute, then try again."
	// The state chip.
	copyApproveChipYours  = "Waiting for you"
	copyApproveChipOwner  = "Waiting for an owner"
	copyApproveChipOthers = "Waiting for another owner"
	// The check question beside the code.
	copyApproveCheck = "Same code on your terminal?"
	// Label and value pairs.
	copyApproveLabelApp        = "App"
	copyApproveLabelInstance   = "Instance"
	copyApproveLabelCommand    = "Command"
	copyApproveLabelChange     = "Change"
	copyApproveLabelBy         = "Asked by"
	copyApproveLabelWhen       = "Asked"
	copyApproveLabelFrom       = "From"
	copyApproveLabelCredential = "Credential"
	copyApproveLabelExpires    = "Expires"
	// The console process: what the app's channel declares, not a promise
	// (§7.2, §9.15).
	copyApproveConsoleProcess = "The app's console process (the channel declares %s)."
	// What approving does.
	copyApproveWhatSession = "Approving opens one terminal session on this instance. It takes your passkey."
	copyApproveWhatOwner   = "Approving as an owner lets this session open. It takes your passkey."
	copyApproveWhatSetting = "Approving makes this change at once. It takes your passkey."
	// The requester's view of their own request waiting for another owner.
	copyApproveWaitingOwner = "Waiting for another owner. Send them this page's link."
	copyApproveButton       = "Approve with your passkey"
	copyApproveDeny         = "That wasn't me"
	copyApproveDenyNote     = "Not yours? Deny the request."
	// An email-method session: nothing is parked, nothing is sent.
	copyApproveEmailTitle = "Sign in with your passkey"
	copyApproveEmail      = "Approving needs your passkey. Sign out, sign in with your passkey, then open this link again."
	// Ruling A (fail-closed): the GET, for an email-method session that
	// would otherwise approve, says up front that it can't. The state chip,
	// then the one sentence; there is no Approve button.
	copyApproveChipEmail = "Passkey sign-in required."
	copyApproveEmailOnly = "You signed in with an email link, so you cannot approve this request. Each person must approve their own session with a passkey. An owner must sign in with a passkey to turn passkey approval off for the app."
	// A replay that is not this row's own bound attempt.
	copyApproveNotBoundTitle = "Not confirmed"
	copyApproveNotBound      = "That confirmation was for something else. Nothing was approved. Try again from the link."
	// A gesture already spent (§7.4 item 3).
	copyApproveSpent = "That passkey confirmation was already used. Nothing was approved. Try again from the link."
)

// §7.1, §7.2: the session door's refusals after the upgrade, each an End's
// Detail (the CLI prints it, old CLIs included), in the CLI's lower-case
// sentence style.
const (
	// interactive.RefusedApprovalNeeded, to a CLI whose Open has no
	// approve. The app, the app.
	copyIxApprovalNeeded = "interactive sessions on %s need a passkey approval for each session. update the carlos CLI (carlos update), or ask an owner to turn approvals off with carlos apps set %s --interactive-passkey off"
	// interactive.RefusedApprovalDenied. The instance.
	copyIxApprovalDenied = "the session on %s was denied in the console. nothing was opened"
	// interactive.RefusedApprovalExpired. The instance.
	copyIxApprovalExpired = "nobody approved the session on %s within 10 minutes. run the command again for a fresh code"
	// interactive.RefusedApprovalUnavailable: the console cannot step up.
	copyIxApprovalNoKeymail = "this console cannot ask for a passkey approval right now, so the session cannot open. try again later"
	// interactive.RefusedApprovalUnavailable: owner approval is on and the
	// account has one owner. The app.
	copyIxApprovalOneOwner = "sessions on %s need a second owner's approval, and the account has one owner. add an owner, or ask an owner to turn owner approval off"
	// interactive.RefusedApprovalLimit.
	copyIxApprovalLimit = "too many of your sessions are waiting for approval. approve or cancel one, or wait for it to expire, then try again"
	// interactive.RefusedApprovalRevoked: the credential, or the person's
	// membership, is gone. The app.
	copyIxRevokedAccess = "your access to %s changed while the session waited for approval. nothing was opened"
	// interactive.RefusedApprovalRevoked: the instance was recreated, or
	// the app removed, renamed or moved. The instance.
	copyIxRevokedInstance = "%s changed while the session waited for approval. nothing was opened. run the command again"
	// interactive.RefusedApprovalRevoked: the console process the channel
	// declares changed. The app.
	copyIxRevokedConsole = "%s's console process changed while the session waited for approval. nothing was opened. run the command again"
	// interactive.RefusedApprovalRevoked: the app's interactive settings
	// changed. The app.
	copyIxRevokedSettings = "%s's interactive settings changed while the session waited. nothing was opened. run the command again"
	// interactive.RefusedApprovalRevoked: the app was trashed, renamed,
	// moved to another account or removed while the session waited (the
	// approval's cancel reason). The app.
	copyIxRevokedTrashed = "%s was trashed while the session waited for approval. no terminal was opened"
	copyIxRevokedRenamed = "%s was renamed while the session waited for approval. no terminal was opened"
	copyIxRevokedMoved   = "%s was moved to another account while the session waited for approval. no terminal was opened"
	copyIxRevokedRemoved = "%s was removed while the session waited for approval. no terminal was opened"
	// interactive.RefusedApprovalRevoked: a newer console process started
	// and cancelled the approvals the old one held.
	copyIxRevokedRestart = "the console restarted while the session waited for approval. no terminal was opened. run the command again"
)

// §7.6: the Detail of the End a session ended at its app's limit sends the
// CLI, which a new CLI builds its sentence from. The app, then the limit in
// words ("30-minute", "2-hour"): "shop's 30-minute session limit".
const copyIxAppLimit = "%s's %s session limit"

// §8: the door's audit sentences.
const (
	// interactive-approval-requested: the instance, the command, the code.
	auditSessionRequested = "asked for a session on %s running %s, waiting for a passkey approval (code %s)"
	// interactive-approval-cancelled, by the door: the instance, why.
	auditSessionRequestCancelled = "the session request on %s was cancelled: %s"
	// interactive-approval-expired (written by the run sweep, whoever
	// expired the request): the instance.
	auditSessionExpired = "nobody approved the session request on %s in time"
	// Why the door cancelled a request.
	auditSessionCancelGone    = "the terminal closed"
	auditSessionCancelRevoked = "access or the instance changed while it waited"
	auditSessionCancelMoot    = "passkey approval was turned off, so it was not needed"
	// The request was approved and spent, but the terminal went before its
	// session opened; the request stays used.
	auditSessionCancelGoneApproved = "the terminal went away after approval"
)

// §8: why the app's own lifecycle cancelled an approval
// (interactive-approval-cancelled, written by the run sweep). The address on
// those rows is the console itself.
const (
	auditCancelAppTrashed       = "the app was trashed"
	auditCancelAppRenamed       = "the app was renamed"
	auditCancelAppMoved         = "the app was moved to another account"
	auditCancelAppRemoved       = "the app was removed"
	auditCancelConsoleRestarted = "the console restarted before it was approved"
	auditAddressConsole         = "console"
)

// §7.4: the decided pages (session_decided.html).
const (
	copyDecidedApprovedTitle = "Approved"
	copyDecidedApproved      = "Your terminal opens the session now."
	copyDecidedOwnerApproved = "%s's terminal opens the session now." // the requester
	copyDecidedAppliedTitle  = "Settings changed"
	copyDecidedApplied       = "%s now has %s." // the app, the policy words
	copyDecidedDeniedTitle   = "Denied"
	copyDecidedDenied        = "Nothing was opened or changed. If you did not ask for this, revoke the credential in your settings."
	copyDecidedExpiredTitle  = "Expired"
	copyDecidedExpired       = "This request waited too long. Run the command again for a fresh code."
	copyDecidedGoneTitle     = "Terminal closed"
	copyDecidedGone          = "The terminal that asked has closed or stopped waiting. Nothing was approved."
	copyDecidedCancelTitle   = "Cancelled"
	copyDecidedCancelled     = "This request was cancelled. Nothing was approved."
	copyDecidedUsedTitle     = "Already used"
	copyDecidedUsed          = "This approval opened its session. Nothing more to do."
	copyDecidedRefusedTitle  = "Not changed"
	copyDecidedRefused       = "This change can't be made now: %s. Nothing was changed." // why
	copyDecidedRefusedOff    = "interactive sessions are off"
	copyDecidedRefusedRules  = "the app's settings changed while it waited"
	copyDecidedWaitingTitle  = "Waiting"
	copyDecidedWaiting       = "This request is waiting for someone else. Nothing more to do here."
	copyDecidedSettingsLink  = "Your settings"
	copyDecidedHomeLink      = "Go to your apps"
)
