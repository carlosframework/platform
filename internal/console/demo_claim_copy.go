package console

import "fmt"

const (
	// CLAIM-PROOF: new-person signup budget exhausted after proof consumption.
	demoClaimSignupBusy = "Too many new accounts have been made from here in the last hour. Try again later."
	// CLAIM-BUSY: pending destination mutation refusal.
	demoClaimPending = "This app is being claimed. Try again when the claim finishes."
	// CLAIM-PLACEMENT: unsupported normal placement.
	demoClaimPlacement = "This demo cannot be kept in the selected region yet. The demo is still running."
	// CLAIM-PLACEMENT: reservation or retry failure.
	demoClaimReserveFailed = "The destination could not be prepared. Try again."

	// CLAIM-PROOF: closed admission and unwired selection.
	demoClaimUnavailable = "unavailable"
	// CLAIM-PROOF: invalid request shape.
	demoClaimBadRequest = "Invalid claim request."
	// CLAIM-PROOF: browser origin refusal.
	demoClaimWrongSite = "Cross-site request blocked."
	// CLAIM-PROOF: uniform failed proof.
	demoClaimBadProof = "This code cannot be used. Request another email."
	// CLAIM-EMAIL: claim message subject.
	demoClaimEmailSubject = "Confirm your email to keep your demo"
	// CLAIM-EMAIL: claim message body; arguments are code and confirmation link.
	demoClaimEmailBody = "To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes and does not sign you in.\n"
	// CLAIM-PROOF: emailed link confirmation title and button.
	demoClaimLinkTitle = "Confirm your email to keep your demo"
	// CLAIM-PROOF: emailed link confirmation action.
	demoClaimLinkButton = "Confirm email"
	// CLAIM-PROOF: confirmation after link redemption.
	demoClaimLinkDone = "Email confirmed. Return to where you started to continue."
)

const (
	// CLAIM-PROOF: browser page title.
	demoClaimPageTitle = "Keep your demo"
	// CLAIM-PROOF: absent or expired intent.
	demoClaimIntentExpired = "Open the claim link from your demo to start again."
	// CLAIM-PROOF: fragment exchange failure.
	demoClaimExchangeFailed = "The claim link could not be opened. Try again."
	// CLAIM-PROOF: no-script explanation.
	demoClaimNeedsScript = "JavaScript is needed to open the private claim link."
	// CLAIM-PROOF: identity confirmation.
	demoClaimIdentityLabel = "You are signed in as"
	// CLAIM-EMAIL-INTRO: signed-out email explanation.
	demoClaimEmailIntro = "It moves to a permanent address, and everything saved in it comes along."
	// CLAIM-EMAIL: email field label.
	demoClaimEmailLabel = "Your email address"
	// CLAIM-EMAIL: discovery action.
	demoClaimEmailContinue = "Continue"
	// CLAIM-CODE-INTRO: pending code explanation.
	demoClaimCodeIntro = "Enter the six-digit code from your email."
	// CLAIM-EMAIL: code field label.
	demoClaimCodeLabel = "Code"
	// CLAIM-EMAIL: code action.
	demoClaimCodeConfirm = "Confirm"
	// CLAIM-EMAIL: browser email body; code and nonce-confirmed link.
	demoClaimBrowserEmailBody = "To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes. It signs you in so you can choose where to keep your demo.\n"
	// CLAIM-EMAIL: awaiting proof.
	demoClaimEmailSent = "Check your email for a code or confirmation link."
	// CLAIM-KEYMAIL: ordinary sign-in action.
	demoClaimSignin = "Sign in"
	// CLAIM-SIGNIN-PROMPT: secondary console sign-in.
	demoClaimSigninPrompt = "Already have an account?"
	// CLAIM-ACCOUNT: empty picker choice.
	demoClaimChooseAccount = "Choose an account"
	// CLAIM-ACCOUNT-NEW: zero membership confirmation.
	demoClaimNewAccount = "You don't have an account yet. We will create a personal one and keep this demo in it."
	// CLAIM-ACCOUNT: explicit claim action.
	demoClaimConfirm = "Keep this demo"
	// CLAIM-RESULT: reload action.
	demoClaimReload = "Check progress"
	// CLAIM-RESULT: completed claim.
	demoClaimComplete = "Your demo is now a permanent app."
	// CLAIM-RESULT: result URL label.
	demoClaimURLLabel = "Open your app"
	// CLAIM-CLI-LABEL: next workflow.
	demoClaimCLICommandLabel = "Sign in once, then send changes with carlos deploy."
	// CLAIM-RESULT: command format consumed by the existing page renderer.
	demoClaimCLINext = "carlos auth login --console %s"
	// CLAIM-COPY: command clipboard action.
	demoClaimCopy = "Copy"
	// CLAIM-COPIED: clipboard confirmation.
	demoClaimCopied = "Copied"
	// CLAIM-RETIRED: unsuccessful operation.
	demoClaimAborted = "This claim did not finish. Open the original demo link to try again if the demo has not expired."
)

const (
	// CLAIM-ERROR-BACK: return from a browser form refusal.
	demoClaimBack = "Back to your claim"
	// CLAIM-ACCOUNT-NONE: memberships exist but none can take the claim.
	demoClaimNoEligibleAccount = "None of your accounts can take this demo right now."
	// CLAIM-ACCOUNT-CAP: plan cap refusal during browser reservation.
	demoClaimAccountCap = "This account has reached its plan limit. Choose another account or free up capacity."
)

const (
	// CLAIM-FOOTER-TERMS: link to the configured demo terms.
	demoClaimFooterTerms = "Demo terms"
	// CLAIM-FOOTER-ABUSE: precedes the abuse address, which is a mailto link.
	demoClaimFooterAbuse = "Report abuse: "
)

// CLAIM-RESUME-SUBMITTING: the previously confirmed selection is being posted.
const demoClaimResuming = "Keeping your demo in the account you chose…"

const (
	// CLAIM-UNAVAILABLE-ACCOUNTS: the disabled account list.
	demoClaimUnavailableAccounts = "Unavailable accounts"
	// CLAIM-SAVED: what the person keeps.
	demoClaimSaved = "Its saved data comes with it."
	// CLAIM-PERMANENT: domain only; the eventual name may need a suffix.
	demoClaimPermanent = "It gets a permanent address on %s."
	// CLAIM-DESTINATION: the only eligible account.
	demoClaimDestination = "This goes into %s."
	// CLAIM-KEEP-IN: action after choosing an account.
	demoClaimKeepIn = "Keep in %s"
	// CLAIM-ROOM-AVAILABLE: status chip; the account has room for the app and its instance.
	demoClaimHasRoom = "Has room"
	// CLAIM-ROOM-FULL: status chip; current use is at or above the catalog cap.
	demoClaimFull = "Full"
	// CLAIM-ROOM-INSUFFICIENT: status chip; one slot remains, but the claim needs two.
	demoClaimNoRoom = "No room"
	// CLAIM-ROOM-INSUFFICIENT-NOTE: muted line under a no-room row.
	demoClaimNoRoomNote = "Needs room for an app and its instance."
	// CLAIM-ROLE-DENIED: status chip; membership cannot create apps.
	demoClaimRoleDenied = "View only"
	// CLAIM-ROLE-DENIED-NOTE: muted line under a view-only row.
	demoClaimRoleDeniedNote = "Ask an owner to add apps."
	// CLAIM-USAGE-CAPPED: row usage figure against a plan cap; used, limit.
	demoClaimUsageOf = "%d of %d running"
	// CLAIM-USAGE-UNLIMITED: row usage figure when the plan has no cap; used.
	demoClaimUsage = "%d running"
	// CLAIM-SEARCH-LABEL: search box label and placeholder above a long account list.
	demoClaimSearchLabel = "Find an account"
	// CLAIM-SEARCH-EMPTY: no account name matches the search.
	demoClaimSearchEmpty = "No accounts match."
	// CLAIM-STEP-COPYING: first progress step.
	demoClaimCopying = "Copying your data"
	// CLAIM-STEP-STARTING: second progress step.
	demoClaimStarting = "Starting your app"
	// CLAIM-STEP-DONE: final progress step.
	demoClaimDone = "Ready"
	// CLAIM-STOPPING: undoing an unfinished claim.
	demoClaimStopping = "Nothing is lost. We’re putting your demo back the way it was. While we do, it’s paused for a moment."
	// CLAIM-POLL-FAILED: repeated status failures, with a reload link.
	demoClaimPollFailed = "Progress could not be checked. Reload to try again."
	// CLAIM-OLD-ADDRESS: notice lifetime, without a redirect promise.
	demoClaimOldAddress = "The old address shows a short notice with a link to this app until the demo's original 24 hours end."
)

const (
	// CLAIM-LINK-EXPIRED
	demoClaimExpired = "This demo has expired and been deleted. Nothing can be recovered. Ask your agent to build it again. The new demo will have a new link."
	// CLAIM-LINK-KEPT
	demoClaimAlreadyKept = "Someone has already kept this demo as a permanent app. If that was you, you can find it in your console account. This link can no longer be used."
	// CLAIM-LINK-TAKEN-DOWN
	demoClaimTakenDown = "The platform operator took down this demo. Nothing can be recovered."
	// CLAIM-LINK-BROKEN
	demoClaimLinkBroken = "This link is wrong or incomplete. Copy the whole link again from where your agent gave it to you."
)

// Approved claim journey deck; placeholders are replaced by the renderer.
const (
	demoClaimUX02    = "Keep this app"
	demoClaimUX05    = "We’ll send a code, or take you to Keymail if you use it."
	demoClaimUX07    = "Checking your email address…"
	demoClaimUX10    = "Finish with Keymail"
	demoClaimUX11    = "Your address uses Keymail, so you’ll confirm it there."
	demoClaimUX12    = "One sign-in, then straight back. Keymail confirms it’s you and signs you in to the console at the same time. You won’t be asked again."
	demoClaimUX13    = "Continue with Keymail"
	demoClaimUX14    = "Opening Keymail"
	demoClaimUX15    = "Use a different email"
	demoClaimUX16    = "Check your email"
	demoClaimUX17    = "We sent a six-digit code to {address}. It works for 15 minutes."
	demoClaimUX20    = "Checking the code…"
	demoClaimUX21    = "No email? Check your spam folder, or"
	demoClaimUX22    = "use a different address"
	demoClaimUX24    = "Where should it go?"
	demoClaimUX25    = "You have {used} accounts. Choose one with room for it."
	demoClaimUX26    = "Accounts"
	demoClaimUX34    = "Starting"
	demoClaimUX38    = "Everything saved in your demo comes with it."
	demoClaimUX40    = "Getting it ready at its permanent address."
	demoClaimUX43    = "{app} is yours"
	demoClaimUX44    = "It has a permanent address now, and everything saved in it came along."
	demoClaimUX45    = "Open your app"
	demoClaimUX47    = "Keep going"
	demoClaimUX48    = "Keep building with your agent"
	demoClaimUX49    = "Paste this into your agent to keep changing the app the proper way."
	demoClaimUX50    = "Help me keep working on {app}. Follow the directions on https://carlosframework.com/start"
	demoClaimUX52    = "Prefer the command line?"
	demoClaimUX61    = "That didn’t finish"
	demoClaimUX65    = "Your demo is back"
	demoClaimUX72    = "This demo has ended"
	demoClaimUX74    = "You can make a new one any time. Paste this into your coding agent:"
	demoClaimUX75    = "Follow the directions on https://carlosframework.com/start"
	demoClaimUX77    = "This app has already been kept"
	demoClaimUX80    = "Sign in to the console"
	demoClaimOpening = "Opening your demo…"
)

// Progress reassurance, the stuck state and the result actions.
const (
	// CLAIM-PROGRESS-LABEL: accessible name of the progress bar.
	demoClaimProgressLabel = "Progress"
	// CLAIM-ELAPSED: shown after 30 s of progress; {elapsed} is "45 s" or "1 min 10 s".
	demoClaimElapsed = "{elapsed} so far. This can take a few minutes."
	// CLAIM-STUCK-HEADING: past the server's own deadline and the claim still reports running.
	demoClaimStuckHeading = "This is taking longer than it should."
	// CLAIM-STUCK-DETAIL: what is true while stuck, and what to do.
	demoClaimStuckDetail = "Nothing is lost. A move that does not finish is undone, and your demo goes back to how it was."
	// CLAIM-STUCK-ACTION: reloads the page to read the claim's state again.
	demoClaimStuckAction = "Check again"
	// CLAIM-FINISHING-HEADING: committed (the move cannot be undone) but the
	// last steps are slow. New after copy review; awaiting review.
	demoClaimFinishingHeading = "Your app is yours now. It is still finishing."
	// CLAIM-FINISHING-DETAIL: what is true while a committed claim finishes. New; awaiting review.
	demoClaimFinishingDetail = "The move is done and stays done. The last steps are taking longer than usual."
	// CLAIM-OPEN-CONSOLE: done page primary action, the app's page in the console.
	demoClaimOpenConsole = "Open in the console"
	// CLAIM-OPENS-NEW-TAB: screen-reader suffix on the live address link.
	demoClaimOpensNewTab = "(opens in a new tab)"
)

// CLAIM-HINTS-*: reassurance lines that rotate under the active step, one at
// a time, after the step's own detail line.
var (
	demoClaimHintsCopying  = []string{"Pausing the demo so nothing changes mid-copy", "Packing up its saved data", "Checking everything arrived"}
	demoClaimHintsStarting = []string{"Placing it on a server", "Restoring its saved data", "Waiting for its secure address", "Checking it answers", "Still working. A first start can take a minute or two."}
)

// COUNTDOWN-01..14, with the controller's singular-unit ruling.
func demoClaimCountdown(seconds int64) (visible, accessible string) {
	unit := func(n int64, name string) string {
		if n != 1 {
			name += "s"
		}
		return fmt.Sprintf("%d %s", n, name)
	}
	switch {
	case seconds <= 0:
		return "Expired", "Expired"
	case seconds >= 3600:
		h, m := seconds/3600, seconds/60%60
		return fmt.Sprintf("%d h %d m left", h, m), unit(h, "hour") + " " + unit(m, "minute") + " left"
	case seconds >= 300:
		m := seconds / 60
		return fmt.Sprintf("%d min left", m), unit(m, "minute") + " left"
	case seconds >= 60:
		m, s := seconds/60, seconds%60
		return fmt.Sprintf("%d min %d s left", m, s), unit(m, "minute") + " " + unit(s, "second") + " left"
	default:
		return fmt.Sprintf("%d s left", seconds), unit(seconds, "second") + " left"
	}
}
