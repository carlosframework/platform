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
	// CLAIM-EMAIL: email field label.
	demoClaimEmailLabel = "Email address"
	// CLAIM-EMAIL: discovery action.
	demoClaimEmailContinue = "Continue"
	// CLAIM-EMAIL: code field label.
	demoClaimCodeLabel = "Email code"
	// CLAIM-EMAIL: code action.
	demoClaimCodeConfirm = "Confirm email"
	// CLAIM-EMAIL: browser email body; code and nonce-confirmed link.
	demoClaimBrowserEmailBody = "To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes. It signs you in so you can choose where to keep your demo.\n"
	// CLAIM-EMAIL: awaiting proof.
	demoClaimEmailSent = "Check your email for a code or confirmation link."
	// CLAIM-KEYMAIL: ordinary sign-in action.
	demoClaimSignin = "Sign in to continue"
	// CLAIM-ACCOUNT: account selector label.
	demoClaimAccountLabel = "Account"
	// CLAIM-ACCOUNT: empty picker choice.
	demoClaimChooseAccount = "Choose an account"
	// CLAIM-ACCOUNT: zero membership confirmation.
	demoClaimNewAccount = "Create a personal account and keep this demo in it. Your plan limits apply."
	// CLAIM-ACCOUNT: explicit claim action.
	demoClaimConfirm = "Keep this demo"
	// CLAIM-RESULT: in-progress status.
	demoClaimWorking = "Your demo is being copied. Reload this page to check its progress."
	// CLAIM-RESULT: reload action.
	demoClaimReload = "Check progress"
	// CLAIM-RESULT: completed claim.
	demoClaimComplete = "Your demo is now a permanent app."
	// CLAIM-RESULT: result app label.
	demoClaimAppLabel = "App"
	// CLAIM-RESULT: result URL label.
	demoClaimURLLabel = "Open app"
	// CLAIM-RESULT: next workflow.
	demoClaimCLINext = "To deploy changes, sign in with the CLI: carlos auth login --console %s"
	// CLAIM-RETIRED: unsuccessful operation.
	demoClaimAborted = "This claim did not finish. Open the original demo link to try again if the demo has not expired."
)

const (
	// CLAIM-ERROR-BACK: return from a browser form refusal.
	demoClaimBack = "Back to your claim"
	// CLAIM-ACCOUNT-NONE: memberships exist but none allow app creation.
	demoClaimNoEligibleAccount = "You cannot create apps in any of your accounts. Ask an account owner for access."
	// CLAIM-ACCOUNT-CAP: plan cap refusal during browser reservation.
	demoClaimAccountCap = "This account has reached its plan limit. Choose another account or free up capacity."
)

// CLAIM-RESUME-SUBMITTING: the previously confirmed selection is being posted.
const demoClaimResuming = "Keeping your demo in the account you chose…"
