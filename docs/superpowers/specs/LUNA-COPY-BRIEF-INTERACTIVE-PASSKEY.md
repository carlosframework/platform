# Copy pass brief: passkey approval for interactive sessions (#1678 part 1)

You are reviewing user-facing strings for a hosting platform's CLI, console
and docs. Paul, the owner, delegated this review to you. Apply his house
rules and return improved strings.

The feature: an app can let its members open a live terminal on a running
instance (`carlos console`, `carlos run -it`). From this release, each such
session needs a **passkey approval** by the person opening it: the CLI
prints a link and a code, the person opens the link in the console, checks
the code matches, and confirms with their passkey. This is **on by
default** for every app with interactive sessions on. An owner can turn it
off (`--interactive-passkey off`), which itself needs that owner's passkey
approval through the same link and code. An app can also require a
**second owner's** approval after the requester's
(`--interactive-owner-approval on`), and can set a **session limit**
(`--interactive-limit 30m`, 5 minutes to 6 hours). Turning interactive
sessions on or off always turns passkey approval back on. `carlos apps
interactive <app>` shows the settings. Every request, approval, denial and
session is in the app's activity log. The spec is
`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`; read
it for anything this brief leaves unclear.

## House rules

- Plain words, short sentences, no jargon, no marketing tone, no
  exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the
  sentence with a full stop and start a separate sentence that **continues
  in lower case**, the way Go error strings and this CLI write. Paul's own
  example: "could not provision the store — re-run `carlos store create` to
  resume" becomes "could not provision the store. re-run `carlos store
  create` to resume". If the second half is a bare command with no verb,
  give it a verb: "not approved for object storage. run `carlos store
  apply` to ask for it". Semicolons are fine; the rule is about em dashes.
- Casing by kind:
  - **CLI and door strings** (everything in sections 1 to 3 below except
    the rows marked *flash*, *alert*, *help paragraph* or *table*): lower
    case at the start and after every full stop, no full stop at the very
    end. Flag names, command names, variable names, `IP`, `CPU`, `IO`,
    `MiB`, `NAT64` and size names keep their own spelling.
  - **Browser flashes** (marked *flash*), the **alert** (marked *alert*),
    **help paragraphs** (marked *help paragraph*) and **docs** (section 4):
    ordinary sentence case with full stops, as the surrounding text has.
    They still use no em dashes.
  - **Table headings and cell words** (marked *table*): keep their form
    (upper-case headings, lower-case words).
- Keep every placeholder (`%s`, `%d`, `%q`, `%v`) and their order. Go cannot
  reorder them. If a placeholder must move, say so in Flags instead.
- Leave flag names (`--interactive`, `--interactive-passkey`, `--interactive-owner-approval`, `--interactive-limit`, `--account`, ...), command
  names (`carlos apps set`, `carlos apps show`, `carlos instances set`,
  `carlos status --layout`, `carlos auth login --console <url>`), JSON field
  names (`passkey`, `owner_approval`, `limit_seconds`,
  `interactive`), variable names exactly as they
  are.
- Do not name the product. Use neutral examples only (`shop`,
  `shop-a.example.com`, `10.0.5.20`, `shop-1`, `WXYZ-4823`); never a real customer.
- Human text only. Internal error fragments, log lines, diagnostics and
  JSON keys are out of scope and not listed.
- A `<br>` in a cell is a line break. Keep the breaks of a multi-line
  string where they are unless you have a reason.
## Facts that must stay true

- A code lasts ten minutes. A session approval needs a fresh passkey
  confirmation each time; signing in by email link is not enough.
- Turning approvals off, turning owner approval off, or raising or removing
  the limit needs an owner's passkey approval; turning things on or
  tightening applies at once and any member may do it.
- Turning interactive sessions on or off turns passkey approval back on.
- Owner approval needs passkey approval on and at least two owners.
- The approval covers "the app's console process" (what the instance
  serves), not an exact command; the page shows what the app's channel
  declares.
- Service credentials can never open a session.
- An older CLI cannot do the approval; it is told to update (`carlos
  update`).

## How the strings appear

Where this section and the casing rule above differ, this section wins.

- Section 1 strings are JSON error messages and page text from the console
  (`internal/console/interactivecopy.go`). Constants named `copy*` that are
  page text (`copyApprove*`, `copyDecided*`) are browser text: sentence
  case with full stops. All other `copy*` and every `auditSession*`/
  `auditPolicy*`/`auditApproval*` are CLI-style lower-case lines, except
  audit sentences, which the activity view shows as a sentence after a
  name: keep their existing case style.
- Section 2 strings are the CLI's (lower case, CLI style). Usage lines
  (`*Usage`) keep their column layout.
- Section 3 is the UX pass's suggestions on the approve page; adopt or
  improve them.
- Section 4 is docs prose (sentence case).

## Strings

### 1. Console (the whole file; every constant is in scope)

```go
package console

// Every user-facing string of the interactive passkey gate's settings door
// and approve page (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md),
// grouped by the spec section that asks for it.
//
// DRAFTS. The reviewed copy (Task 2, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md)
// replaces these verbatim, in this file only: tests compare against the
// constants, never against literal text, so the swap needs no test edit.
// Keep each string's format verbs (their order and kind) when replacing it,
// or change its one caller with it.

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
	copyApproveCheck = "Check that your terminal shows this code."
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
	copyApproveConsoleProcess = "the app's console process (the channel declares %s)"
	// What approving does.
	copyApproveWhatSession = "Approving opens one terminal session on this instance. It takes your passkey."
	copyApproveWhatOwner   = "Approving, as an owner, lets this session open. It takes your passkey."
	copyApproveWhatSetting = "Approving makes this change at once. It takes your passkey."
	// The requester's view of their own request waiting for another owner.
	copyApproveWaitingOwner = "You approved this. Another owner of the account must approve it too: send them this page's link."
	copyApproveButton       = "Approve with your passkey"
	copyApproveDeny         = "That wasn't me"
	copyApproveDenyNote     = "Not yours? Deny it, then revoke the credential in your settings."
	// An email-method session: nothing is parked, nothing is sent.
	copyApproveEmailTitle = "Sign in with your passkey"
	copyApproveEmail      = "Approving needs your passkey. You signed in with an email link: sign out, sign in with your passkey, then open this link again."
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
	// interactive-approval-expired: the instance.
	auditSessionExpired = "nobody approved the session request on %s in time"
	// Why the door cancelled a request.
	auditSessionCancelGone    = "the terminal closed"
	auditSessionCancelRevoked = "access or the instance changed while it waited"
	auditSessionCancelMoot    = "passkey approval was turned off, so it was not needed"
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
```

### 2. CLI (new or changed constants, from the diff against main)

```
+// `carlos apps interactive <app>`: whether interactive sessions are on for
+// the app, and who approves each one (interactive passkey gate spec
+// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
+// §6.4). Any member of the app may read it, through the console's read door
+// (GET /api/cli/apps/{account}/{app}/interactive, person only); there is no
+// direct-bucket form, since the policy lives in the console's database.
+// `carlos apps set` changes it and prints the same lines.
+	"context"
+	"encoding/json"
+	"errors"
+	"flag"
+	"fmt"
+	"net/http"
+	"strings"
+	"github.com/carlosframework/platform/internal/updatewords"
+// DRAFTS for the copy review, like the policy lines they sit beside
+// (apps_swap.go); tests compare against the constants.
+	appsInteractiveUsage = "usage: carlos apps interactive <app> [--account <sqid|name>] [--account-id <sqid>] [--console <origin>]\n\n" +
+		"whether interactive sessions are on for the app, who approves each session, and how long a session may last. any member of the app can read it; carlos apps set changes it."
+	appsInteractiveDirectMode = "apps interactive works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead: carlos auth login --console <url>"
+	// A 404 with no JSON error: the app.
+	appsInteractiveNotFound   = "not found: either %s is not an app in this account, or this console predates carlos apps interactive (update the console, then run this again)"
+	appsInteractiveError      = "apps interactive: %v"
+	appsInteractiveUnreadable = "apps interactive: unreadable response: %w"
+	// appsInteractiveUnreadable's reason: an answer with no interactive.
+	appsInteractiveNoSetting = "no interactive setting in the answer"
+// runAppsInteractive is `carlos apps interactive <app>`. It returns its
+// error (AGENTS.md "Writing Go here"), printed as it is, exit 1, as
+// runAppsSet's are.
+// getInteractivePolicy reads the app's interactive setting and policy. A
+// 404 with no JSON error is both "not your app" and "a console from before
+// this door", as for the PUT.
+// printInteractiveState prints the read: whether interactive sessions are
+// on, then the policy lines `carlos apps set` prints, and, while sessions
+// are off, that the policy waits for them. A console with no policy (a
+// host-claim console) answers interactive alone.
+	"io"
+	"net/url"
+	"os"
+	"os/signal"
+	"syscall"
+	"time"
+// The interactive session policy (interactive passkey gate spec
+// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
+// §6): its flags, the settings approval a loosening waits on (§6.3), and
+// the lines that state the resulting policy (§6.4). DRAFTS: the copy
+// review replaces these verbatim; tests compare against the constants.
+	// The usage lines, printed indented under appsSetInteractiveUsage.
+	appsSetPasskeyUsage = "--interactive-passkey on|off            whether each session needs a passkey approval in the console. on unless an owner turned it off; turning it off needs that owner's passkey approval"
+	appsSetOwnerUsage   = "--interactive-owner-approval on|off     whether each session also needs another owner's passkey approval, after the person who asks. needs passkey approval on and two owners"
+	appsSetLimitUsage   = "--interactive-limit <duration>|none     how long a session may last: whole minutes from 5m to 6h, like 30m or 2h. none leaves the 6 hour maximum"
+	// Each flag's help.
+	appsSetFlagPasskey       = "on or off: whether each terminal session needs a passkey approval in the console"
+	appsSetFlagOwnerApproval = "on or off: whether each terminal session also needs another owner's passkey approval"
+	appsSetFlagLimit         = "how long a terminal session may last: whole minutes from 5m to 6h, like 30m or 2h, or none"
+	// Refused before any request. The flag's name, then what was given.
+	appsSetBadOnOff = "apps set: --%s is on or off, not %q"
+	// What was given.
+	appsSetBadLimit = "apps set: --interactive-limit is whole minutes from 5m to 6h, like 30m or 2h, or none, not %q"
+	// Turning interactive off turns passkey approval back on (§6.2), so
+	// the pair would undo itself.
+	appsSetOffAndPasskeyOff = "apps set: --interactive off and --interactive-passkey off cannot go together, because turning interactive sessions off or on turns passkey approval back on. turn sessions on first, then turn approvals off"
+	// A 404 with no JSON error to a policy request: the app.
+	appsSetPolicyNotFound = "not found: either %s is not an app in this account, or this console predates --interactive-passkey (update the console, then run this again)"
+	// The resulting policy, one approval line and one limit line. The app.
+	appsSetPolicyPasskeyOn  = "%s: each session needs a passkey approval in the console"
+	appsSetPolicyOwnerOn    = "%s: each session needs a passkey approval in the console, then another owner's approval"
+	appsSetPolicyPasskeyOff = "%s: sessions open without a passkey approval"
+	// The app, then the limit in words (appsSetLimit*).
+	appsSetPolicyLimit   = "%s: sessions end after %s"
+	appsSetPolicyNoLimit = "%s: no session limit of its own. sessions end after 6 hours at most"
+	// Under the policy lines when interactive sessions are off.
+	appsSetPolicyWhileOff = "  these settings apply while interactive sessions are on"
+	// passkey_reset: setting interactive turned passkey approval back on.
+	// The app, the app.
+	appsSetPasskeyReset = "%s: passkey approval is back on, because turning interactive sessions on or off always turns it back on. an owner can turn it off again with carlos apps set %s --interactive-passkey off"
+	// After --interactive on with passkey approval on (the upgrade note of
+	// §6.4). The app.
+	appsSetPasskeyDefault = "  each session needs a passkey approval by default. an owner can turn that off with carlos apps set %s --interactive-passkey off"
+	// A limit in words: hours, then minutes, joined.
+	appsSetLimitHour    = "1 hour"
+	appsSetLimitHours   = "%d hours"
+	appsSetLimitMinute  = "1 minute"
+	appsSetLimitMinutes = "%d minutes"
+	appsSetLimitJoin    = " and "
+	// The settings approval (202), on stderr: the app, the link, the code.
+	appsSetApprovalPrompt = "changing %s's interactive settings needs your passkey approval.\nOpen %s\nand check it shows %s. Waiting up to 10 minutes. Ctrl-C cancels."
+	// Approved; the policy lines follow on stdout. The app.
+	appsSetApprovalApproved = "approved. %s's interactive settings have changed"
+	// The ways it ends without a change. The app.
+	appsSetApprovalDenied  = "apps set: the change to %s's interactive settings was denied in the console. nothing changed"
+	appsSetApprovalExpired = "apps set: nobody approved the change to %s's interactive settings in time. nothing changed"
+	// The app, then the console's reason code.
+	appsSetApprovalCancelled = "apps set: the change to %s's interactive settings was cancelled in the console (%s). nothing changed"
+	// Ctrl-C.
+	appsSetApprovalYouCancelled = "cancelled. nothing changed"
+	// The cancel request failed: the error.
+	appsSetApprovalCancelFailed = "could not cancel the request in the console (%v). nobody can approve it after 10 minutes"
+	// appsSetUnreadable's reasons: a 202 missing what the prompt needs, an
+	// approved state with no policy.
+	appsSetApprovalIncomplete = "an approval with no id, link or code"
+	appsSetApprovalNoPolicy   = "an approved change with no policy"
+	// A state this CLI does not know: the state.
+	appsSetApprovalUnknown = "apps set: the console answered with an approval state this version of carlos does not know (%s)"
+// apiInteractivePolicyReq is the interactive door's PUT body: an absent
+// field is left as it is. Interactive never travels with the others (the
+// door refuses the mix); --interactive alone sends exactly what this CLI
+// always sent, {"interactive":true|false}.
+	// LimitSeconds 0 removes the limit.
+// hasPolicy reports whether r sets any policy field.
+// apiInteractivePolicyResp is the door's 200 answer. Passkey is nil from a
+// console that predates the policy (its echo is {"interactive":...} alone);
+// Interactive is there when the request set it.
+// apiInteractiveApproval is the door's 202 answer to a loosening: the
+// settings approval the owner completes at URL, and ID, the secret the
+// poll door answers to.
+// apiInteractiveApprovalState is the poll door's answer.
+// The poll door's states.
+	approvalStatePending   = "pending"
+	approvalStateApproved  = "approved"
+	approvalStateDenied    = "denied"
+	approvalStateExpired   = "expired"
+	approvalStateCancelled = "cancelled"
+// runAppsSet is `carlos apps set`. It returns its error (AGENTS.md "Writing
+// Go here"): a failure prints as log.Fatal printed it, exit 1, and Ctrl-C
+// while a settings approval waits is exit 130.
+		"\n\n"+updatewords.Text("settings.cli.apps-set-usage")+"\n\n"+appsSetPolicyUsage)
+// appsSetFailed is err as runAppsSet returns it: printed as it is, exit 1,
+// as log.Fatal did; an exitError (Ctrl-C's 130) keeps its own code.
+// interactiveFlags are --interactive and the policy flags beside it.
+// request reads the flags given: interactive on or off, and the policy
+// request (nil when no policy flag was given). Every value the door is
+// certain to refuse, and the one pair that would undo itself, cost no
+// round trip.
+// appsSetOnOff reads an on|off policy flag.
+// appsSetLimitRequest reads --interactive-limit as seconds: none is 0 (no
+// limit of the app's own); a duration is whole minutes from 5m to 6h, the
+// door's range (spec §6.2).
+// appsSetInteractivePair refuses --interactive off with
+// --interactive-passkey off: off resets passkey approval (§6.2), so the
+// pair would undo itself.
+// setInteractivePolicy is the interactive door's PUT: interactive on or
+// off, or the policy. A tightening or interactive answers 200 and the
+// policy in force; a loosening answers 202 and the settings approval it
+// waits on. The console refuses with its own words (a member turning it on,
+// RFS-6-C38), and they are returned as they came. A 404 with no JSON error
+// is both "not your app" and "a console from before this door" (RFS-6-C67),
+// as for the swap door.
+// approvalPath is the poll door of settings approval id.
+// pollInteractiveApproval reads settings approval id's state. A refusal
+// with a status is an *approvalRefusedError; a request that got no answer
+// is any other error.
+// cancelInteractiveApproval cancels settings approval id (the CLI's
+// Ctrl-C). The door answers 200 whether it cancelled it or it was already
+// decided.
+// approvalRefusedError is the poll door's answer that is not a state: the
+// wait ends on it, where a request with no answer is tried again.
+// How a settings approval is waited on (spec §6.3): a poll every
+// approvalPollEvery, each bounded by approvalPollTimeout, for at most
+// approvalWaitMax (the approval's 10 minutes, and a margin for a slow
+// clock). Its prompt and progress go to approvalOut, stderr, so stdout
+// keeps only the results. Tests shorten and capture them.
+// appsSetInteractiveRun is the interactive half of appsSetRun: interactive
+// and the policy, in two requests when both are given, since the door takes
+// them apart (§6.3). --interactive on goes FIRST, so the on edge's passkey
+// reset (§6.2) cannot undo the policy just set; --interactive off goes
+// LAST, after the policy. Each request's result is printed as it lands.
+// appsSetInteractiveOnOff turns interactive sessions on or off and prints
+// what the console stored, then, from a console with the passkey gate, the
+// policy in force and whether passkey approval was turned back on.
+		// A console from before the passkey gate: nothing more to say.
+// appsSetPolicyChange sends the policy request and returns the policy in
+// force: at once for a tightening, or once the owner has approved a
+// loosening with their passkey.
+// awaitInteractiveApproval prints the settings approval's link and code and
+// polls until it is approved (the policy now in force), denied, expired or
+// cancelled. Ctrl-C (or ctx ending) cancels it in the console and ends the
+// command with exit 130. A poll that gets no answer is tried again; one the
+// console refuses ends the wait.
+// cancelApproval cancels settings approval id in the console, on its own
+// deadline: ctx may be the one Ctrl-C ended. A failure is said, not fatal;
+// the approval lapses on its own.
+// printInteractivePolicy states the policy in force (§6.4): who approves a
+// session, and how long it may last.
+// limitWords is a session limit in words: "30 minutes", "2 hours", "1
+// hour and 30 minutes".
+// or --size was, then the interactive door when --interactive or an
+// interactive policy flag was (appsSetInteractiveRun), with lines for each.
+// The first failure stops it. --interactive off with --interactive-passkey
+// off is refused before any request.
+// The interactive passkey gate (spec
+// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
+// §7.1, §7.6). DRAFTS: the copy review replaces these verbatim; tests
+// compare against the constants.
+	// Status approval: the host, the approve page's link, the code to
+	// compare.
+	sessionApprovalMsg = "%s needs your approval to open this session.\nOpen %s\nand check it shows %s. Waiting up to 10 minutes. Ctrl-C cancels."
+	// Status owner-approval: the host, the link to send, the code.
+	sessionOwnerApprovalMsg = "%s: you approved. the session now waits for another owner of the account. send them %s and ask them to check it shows %s. Ctrl-C cancels."
+	// A limit End with the console's Detail, the app's own limit ("shop's
+	// 30-minute session limit"): the host, the Detail.
+	sessionAppLimitMsg = "%s: the session ended at %s"
+// size, held within 1 to 1000 (80x24 when it cannot be read), and Approve.
+	// This CLI prints the approval prompts (§7.1); a console that gates
+	// sessions refuses an Open without it, and an older one ignores it.
+					// The keepalives go on while it waits: the console
+					// drops a CLI that falls silent.
+// all; 2 for the console's refusal, whose sentence is the Detail (the
+// passkey gate's approval-* refusals among them).
+		// The app's own limit comes with its words in Detail (§7.6); the
+		// 6 hour limit, and an older console, with none.

```

### 3. Approve page notes from the UX pass

- copyApproveCheck -> "Same code on your terminal?"
- copyApproveWaitingOwner -> "Waiting for another owner. Send them this page's link."
- copyApproveDenyNote: duplicates copyDecidedDenied; could go.
- stepUpUnavailable (stepup.go, shown on Keymail-unavailable): long, has an em dash -> "Keymail can't confirm your passkey right now. Nothing was changed. Try again in a moment."
- copyApproveEmail -> "Approving needs your passkey. Sign out, sign in with your passkey, then open this link again."

### 4. Docs (new prose; ordinary sentence case)

The new and changed parts of `docs/site/cli.md`, `docs/site/rootfs.md` and
the release-notes draft, as a diff:

```diff
diff --git a/docs/site/cli.md b/docs/site/cli.md
index d82e9f510..0274532f4 100644
--- a/docs/site/cli.md
+++ b/docs/site/cli.md
@@ -230,7 +230,7 @@ box, after the first one has stayed up for ten seconds; it starts at 1. Any
 member of the app can change both, here or on the app's settings page in the
 console.
 
---interactive on lets any member open a terminal session on the app's instances with carlos run -it or carlos console. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off.
+--interactive on lets any member open a terminal session on the app's instances with carlos run -it or carlos console. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off. Each session also needs a passkey approval: [Interactive sessions](#interactive-sessions) below says how that works and how to change it.
 
 ```sh
 carlos apps set shop --interactive on
@@ -271,6 +271,36 @@ After a size change, the command prints each box's memory committed to awake ins
 
 The console records a change, and the app's boxes apply it. A box that follows the deployment's change index does so within seconds; any other box within about 33 minutes. `carlos apps show` prints the egress allow, the app's size, and every instance with a size of its own. A `!` before an entry means one of the deployment's boxes now holds that address, or an address in that range.
 
+#### Interactive sessions
+
+Every terminal session, from carlos run -it or carlos console, needs a passkey approval in the console before it opens. This is on for every app with interactive sessions on, so a stolen CLI credential alone cannot open a shell on your instances. [carlos run](#carlos-run) shows what you see when you open one.
+
+Three settings change it:
+
+- `--interactive-passkey on|off`: whether each session needs a passkey approval. It is on unless an owner turns it off.
+- `--interactive-owner-approval on|off`: whether each session also needs another owner of the account to approve it with their passkey, after the person who asked. It needs passkey approval on and at least two owners.
+- `--interactive-limit <duration>|none`: how long a session may last, in whole minutes from `5m` to `6h`, such as `30m` or `2h`. `none` leaves the 6 hour maximum. A change applies from the next session.
+
+```sh
+carlos apps set shop --interactive-owner-approval on
+carlos apps set shop --interactive-limit 30m
+carlos apps set shop --interactive-passkey off
+```
+
+Any member can make sessions stricter: turn an approval on, or set or lower the limit. Making them less strict, by turning an approval off or raising or removing the limit, is for owners, and needs the owner's passkey too. carlos apps set prints a link and a code, and waits up to 10 minutes while you approve the change in the console. Ctrl-C cancels it. Passkey approval can only be turned off while interactive sessions are on.
+
+Turning interactive sessions on or off always turns passkey approval back on. Owner approval and the limit are kept. A deploy script that runs `carlos apps set <app> --interactive on` each time therefore turns approvals back on for an app an owner had turned them off for.
+
+After the console upgrade that brought this in, approval is on for every app that already had interactive sessions on. An older carlos is refused with a message telling you to update it with carlos update. Sessions need a terminal, so no unattended job is affected. Plain carlos run, without -it, needs no approval.
+
+#### carlos apps interactive
+
+Shows whether interactive sessions are on for an app, who approves each session, and how long a session may last. Any member of the app can run it. `carlos apps set` changes these settings.
+
+```sh
+carlos apps interactive shop
+```
+
 ### carlos ship
 
 Ship with --stateless when your app keeps its data outside its box. The release gets no local database, CARLOS_DB or Litestream. You provide and operate its database and other data services.
@@ -867,15 +897,25 @@ For a rootfs app the command after -- runs inside the instance's image and is fo
 
 On a customer fleet, the instance's box reaches the console for the run itself, so carlos run works there as it does on any other box.
 
-With -it, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with carlos apps set <app> --interactive on, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, after 6 hours, or soon after your connection drops. A deploy, a restart or a move of the instance ends it too. Ctrl-C and Ctrl-D go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept.
+With -it, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with carlos apps set <app> --interactive on, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, after 6 hours or the app's shorter limit, or soon after your connection drops. A deploy, a restart or a move of the instance ends it too. Ctrl-C and Ctrl-D go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept.
 
 ```sh
 carlos run -it --app shop --instance shop.example.com -- bin/rails console
 ```
 
+Before the session opens, you approve it with your passkey. carlos prints a link and a code:
+
+```text
+shop.example.com needs your approval to open this session.
+Open https://console.example.com/sessions/approve?code=WXYZ-2345
+and check it shows WXYZ-2345. Waiting up to 10 minutes. Ctrl-C cancels.
+```
+
+Open the link in a browser signed in to the console, on this computer or another such as your phone. Check that the page shows the same code, the app, the instance and the command, then approve with your passkey. If you did not ask for it, choose That wasn't me. With owner approval on, carlos then prints a second link: send it to another owner of the account, and the session opens once they approve it too. If nobody approves within 10 minutes, nothing opens; run the command again for a fresh code. [Interactive sessions](#interactive-sessions) says how an owner changes this.
+
 carlos run exits with the command's own status, 128 plus the signal number when a signal ended it, 124 when it timed out, 125 when it was interrupted or the instance let go of it without a result, 130 when you cancelled it, 3 when the box refused it or did not pick it up within 60 seconds, and 2 when the console refused it.
 
-A session exits with the command's own status, 124 when it ended for lack of keystrokes or at 6 hours, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when carlos lost its connection to the console.
+A session exits with the command's own status, 124 when it ended for lack of keystrokes or at its time limit, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when carlos lost its connection to the console.
 
 carlos logs shows when each run started, who asked for it and how it ended. The command's output is not kept there. A service's run reads "started by service ci", with the person it named, if any, marked as the service's statement.
 
@@ -957,6 +997,8 @@ Opens the console process your app's manifest declares, in a terminal session, a
 carlos console --app shop --instance shop.example.com
 ```
 
+It needs the same passkey approval before it opens, with the same link and code (see [carlos run](#carlos-run)).
+
 ### carlos schedule
 
 Gives an app a timetable. A schedule is a time and a path: at each fire the
diff --git a/docs/site/rootfs.md b/docs/site/rootfs.md
index a385c82d7..2ddaae5f0 100644
--- a/docs/site/rootfs.md
+++ b/docs/site/rootfs.md
@@ -97,7 +97,7 @@ carlos run --app shop --instance shop.example.com -- python manage.py clearsessi
 
 A command with a slash in it, like bin/rails, is found from web's working_dir. A bare name, like php, is found along the image's PATH. Commands are not run through a shell, so for a pipe or a variable, run sh -c with the line in quotes.
 
-A console runs the same way, in a terminal session. Sessions are off until an owner turns them on for the app. Then carlos console starts the app's console process, and carlos run -it starts any other command, such as a shell.
+A console runs the same way, in a terminal session. Sessions are off until an owner turns them on for the app, and each one needs a passkey approval in the console ([interactive sessions](/docs/cli#interactive-sessions)). Then carlos console starts the app's console process, and carlos run -it starts any other command, such as a shell.
 
 ```sh
 carlos apps set shop --interactive on
diff --git a/docs/superpowers/notes/release-notes-interactive-passkey.md b/docs/superpowers/notes/release-notes-interactive-passkey.md
new file mode 100644
index 000000000..2850c9ee2
--- /dev/null
+++ b/docs/superpowers/notes/release-notes-interactive-passkey.md
@@ -0,0 +1,17 @@
+# Release notes draft: a passkey approval for every interactive session
+
+Draft for the release that ships the interactive passkey gate (spec
+`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md` §10).
+For the copy review before it is published.
+
+---
+
+**After the console upgrade, every app with interactive sessions on needs a passkey approval for each session.** When someone runs `carlos console` or `carlos run -it`, carlos prints a link and a code, and the session opens once they approve it in the console with their passkey. An owner can turn this off for an app with `carlos apps set <app> --interactive-passkey off`, and that change itself needs the owner's passkey approval.
+
+- **Older CLIs are refused, not left waiting.** An older carlos gets a message telling the person to update with `carlos update`, or to ask an owner to turn approvals off. `carlos run -it` and `carlos console` already need a terminal, so no unattended job breaks.
+- **Two new settings beside it.** `--interactive-owner-approval on` makes each session also wait for another owner's passkey approval. `--interactive-limit 30m` ends sessions sooner than the 6 hour maximum. `carlos apps interactive <app>` shows all of them to any member.
+- **Turning interactive sessions on again turns approvals back on.** Any `carlos apps set <app> --interactive on`, including one a deploy script repeats on every run, re-gates an app an owner had made ungated. Owner approval and the limit are kept.
+- **Older CLIs say "6 hour limit" for a shorter limit.** When an app has its own limit, a session ended at that limit is reported by an older carlos as ending at 6 hours. The session still ends at the app's limit.
+- **Plain `carlos run` is not covered.** A run without `-it` needs no approval, as before.
+- **Rolling the console back removes the gate.** A console from before this release ignores the approval settings and opens sessions without an approval.
+- **No box roll needed.** Only the console and the CLI change.
```

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every constant
in sections 1 and 2 that is human text (skip internal fragments), `new`
equal to the current text where no change is needed. Key = the Go constant
name. For section 3, give the constant name and your final text. For
section 4, return the full new text of each changed docs paragraph or
bullet, keyed `DOC-cli-<n>`, `DOC-rootfs-1`, `DOC-notes-<n>` in order of
appearance. Write `<br>` for a line break and `\|` for a pipe inside a
cell. Then a section `Flags` for anything Paul must decide: fact conflicts,
a placeholder you could not keep in order, or a meaning you could not tell.
Do not edit any files.
