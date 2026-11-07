package console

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
	demoClaimEmailIntro = "To keep this demo, enter your email. We’ll send a six-digit code, or send you to Keymail to sign in."
	// CLAIM-EMAIL: email field label.
	demoClaimEmailLabel = "Email address"
	// CLAIM-EMAIL: discovery action.
	demoClaimEmailContinue = "Continue"
	// CLAIM-CODE-INTRO: pending code explanation.
	demoClaimCodeIntro = "Enter the six-digit code from your email."
	// CLAIM-EMAIL: code field label.
	demoClaimCodeLabel = "Email code"
	// CLAIM-EMAIL: code action.
	demoClaimCodeConfirm = "Confirm email"
	// CLAIM-EMAIL: browser email body; code and nonce-confirmed link.
	demoClaimBrowserEmailBody = "To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes. It signs you in so you can choose where to keep your demo.\n"
	// CLAIM-EMAIL: awaiting proof.
	demoClaimEmailSent = "Check your email for a code or confirmation link."
	// CLAIM-KEYMAIL: ordinary sign-in action.
	demoClaimSignin = "Sign in"
	// CLAIM-SIGNIN-PROMPT: secondary console sign-in.
	demoClaimSigninPrompt = "Already have a console account?"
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
	demoClaimURLLabel = "Open app"
	// CLAIM-CLI-LABEL: next workflow.
	demoClaimCLICommandLabel = "To deploy changes, sign in with the CLI:"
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
	// CLAIM-ROOM-AVAILABLE: the account has room for the app and its instance.
	demoClaimHasRoom = "Has room"
	// CLAIM-ROOM-FULL: current use is at or above the catalog cap.
	demoClaimFull = "Full: %d of %d apps and instances in use"
	// CLAIM-ROOM-INSUFFICIENT: one slot remains, but the claim needs two.
	demoClaimNoRoom = "Not enough room: %d of %d apps and instances in use. This demo needs room for one app and its instance."
	// CLAIM-ROLE-DENIED: membership cannot create apps.
	demoClaimRoleDenied = "Your role cannot create apps in this account."
	// CLAIM-STEP-COPYING: first progress step.
	demoClaimCopying = "Copying your data"
	// CLAIM-STEP-STARTING: second progress step.
	demoClaimStarting = "Starting your app"
	// CLAIM-STEP-DONE: final progress step.
	demoClaimDone = "Done"
	// CLAIM-STOPPING: undoing an unfinished claim.
	demoClaimStopping = "The claim did not finish. The demo is not serving its pages while we undo the claim. When this finishes, the demo resumes if its 24 hours have not ended."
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
