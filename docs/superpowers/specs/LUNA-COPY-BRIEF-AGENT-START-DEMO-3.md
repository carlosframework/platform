# Copy pass brief: claim a demo by email (branch agent-start-demo-3)

You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit any file. You are writing a review report into your final answer.

The feature: anyone can ask their own AI coding agent to build a small app, with no account. The platform runs it for 24 hours at a random address such as `bright-otter-42.example.com`. This release lets the person keep that demo: they prove an email address (a six-digit code or a link in an email), or sign in through the console in a browser, choose an account (a personal account is created if they have none), and the platform copies the same app and its data into a permanent app in that account, at a new address. The old address then shows a short "moved" page until the demo's original 24 hours end. The deck is the table at the end: key, surface, draft text.

Audiences:
- **The person keeping the demo** (email, claim page, account picker, results, refusals). Often not technical; they may have reached this through their agent. Plain words, say what happened and what they can do next.
- **Visitors to the old demo address** (moved page). Anyone on the web who opened an old link.
- **Agents** read the same JSON error messages and relay them to a person, so those must make sense read aloud.

## House rules

- Plain words, short sentences, no marketing tone, no exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new sentence.
- Sentence case, full stops on sentences. Labels, field names and button text have no full stop.
- Leave command lines (`carlos login`), placeholders (`%s`), `\n` line breaks, HTTP codes and paths exactly as they are. Keep the number and order of `%s` placeholders.
- Do not name the product. Neutral examples only (`shop`, `example.com`).
- Human text only. A key whose current text is a lowercase machine token (for example `unavailable`) is a JSON error value an agent may show; give it a short sentence only if you are sure it is shown to people, else keep it and say why.

## Facts that must stay true

- The demo lives 24 hours from creation. Proving an email, retrying or copying never extends it. If the demo expires before the claim finishes, the claim does not happen.
- Email proof expires within 15 minutes. On the agent path it does not sign the person in and creates no session. On the browser path the code or link signs them in to the console so they can choose an account.
- Keeping a demo needs an account the person may create apps in. The account's plan limits apply; a claim needs room for one more app. No payment or plan change happens here.
- The app keeps its code and data. Its address changes. The old address shows a notice with a link to the new address until the original 24 hours end, then stops; the old address is never reused.
- No account credential or deploy token is issued by claiming. To change the app later the person signs in with the CLI: `carlos login`.
- While a claim is running, the demo pauses briefly and the new app cannot be changed until the claim finishes.
- DEMO-DATA: the generic move, copy and import tools still refuse demos and demos still have no backup. Only this verified claim can carry a demo's data into a permanent app. Do not promise a backup, and do not say the data can never leave the server.

## Output

Answer with one markdown table, `| key | new | why |`, one row per deck row in deck order, every row included, `unchanged` in why when you keep a string. Then a short **Flags** list for anything you could not fix within these rules (a fact conflict, an unclear placeholder, a string that seems to be missing). Nothing else.

## Deck

| key | Surface | Draft text |
|---|---|---|
| demoClaimSignupBusy | CLAIM-PROOF: new-person signup budget exhausted after proof consumption. | Too many new accounts have been made from here in the last hour. Try again later. |
| demoClaimPending | CLAIM-BUSY: pending destination mutation refusal. | This app is being claimed. Try again when the claim finishes. |
| demoClaimPlacement | CLAIM-PLACEMENT: unsupported normal placement. | This demo cannot be kept in the selected region yet. The demo is still running. |
| demoClaimReserveFailed | CLAIM-PLACEMENT: reservation or retry failure. | The destination could not be prepared. Try again. |
| demoClaimUnavailable | CLAIM-PROOF: closed admission and unwired selection. | unavailable |
| demoClaimBadRequest | CLAIM-PROOF: invalid request shape. | Invalid claim request. |
| demoClaimWrongSite | CLAIM-PROOF: browser origin refusal. | Cross-site request blocked. |
| demoClaimBadProof | CLAIM-PROOF: uniform failed proof. | This code cannot be used. Request another email. |
| demoClaimEmailSubject | CLAIM-EMAIL: claim message subject. | Confirm your email to keep your demo |
| demoClaimEmailBody | CLAIM-EMAIL: claim message body; arguments are code and confirmation link. | To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes and does not sign you in.\n |
| demoClaimLinkTitle | CLAIM-PROOF: emailed link confirmation title and button. | Confirm your email to keep your demo |
| demoClaimLinkButton | CLAIM-PROOF: emailed link confirmation action. | Confirm email |
| demoClaimLinkDone | CLAIM-PROOF: confirmation after link redemption. | Email confirmed. Return to where you started to continue. |
| demoClaimPageTitle | CLAIM-PROOF: browser page title. | Keep your demo |
| demoClaimIntentExpired | CLAIM-PROOF: absent or expired intent. | Open the claim link from your demo to start again. |
| demoClaimExchangeFailed | CLAIM-PROOF: fragment exchange failure. | The claim link could not be opened. Try again. |
| demoClaimNeedsScript | CLAIM-PROOF: no-script explanation. | JavaScript is needed to open the private claim link. |
| demoClaimIdentityLabel | CLAIM-PROOF: identity confirmation. | You are signed in as |
| demoClaimEmailLabel | CLAIM-EMAIL: email field label. | Email address |
| demoClaimEmailContinue | CLAIM-EMAIL: discovery action. | Continue |
| demoClaimCodeLabel | CLAIM-EMAIL: code field label. | Email code |
| demoClaimCodeConfirm | CLAIM-EMAIL: code action. | Confirm email |
| demoClaimBrowserEmailBody | CLAIM-EMAIL: browser email body; code and nonce-confirmed link. | To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes. It signs you in so you can choose where to keep your demo.\n |
| demoClaimEmailSent | CLAIM-EMAIL: awaiting proof. | Check your email for a code or confirmation link. |
| demoClaimSignin | CLAIM-KEYMAIL: ordinary sign-in action. | Sign in to continue |
| demoClaimAccountLabel | CLAIM-ACCOUNT: account selector label. | Account |
| demoClaimChooseAccount | CLAIM-ACCOUNT: empty picker choice. | Choose an account |
| demoClaimNewAccount | CLAIM-ACCOUNT: zero membership confirmation. | Create a personal account and keep this demo in it. Your plan limits apply. |
| demoClaimConfirm | CLAIM-ACCOUNT: explicit claim action. | Keep this demo |
| demoClaimWorking | CLAIM-RESULT: in-progress status. | Your demo is being copied. Reload this page to check its progress. |
| demoClaimReload | CLAIM-RESULT: reload action. | Check progress |
| demoClaimComplete | CLAIM-RESULT: completed claim. | Your demo is now a permanent app. |
| demoClaimAppLabel | CLAIM-RESULT: result app label. | App |
| demoClaimURLLabel | CLAIM-RESULT: result URL label. | Open app |
| demoClaimCLINext | CLAIM-RESULT: next workflow. | To deploy changes, sign in with the CLI: carlos login |
| demoClaimAborted | CLAIM-RETIRED: unsuccessful operation. | This claim did not finish. Open the original demo link to try again if the demo has not expired. |
| demoClaimBack | CLAIM-ERROR-BACK: return from a browser form refusal. | Back to your claim |
| demoClaimNoEligibleAccount | CLAIM-ACCOUNT-NONE: memberships exist but none allow app creation. | You cannot create apps in any of your accounts. Ask an account owner for access. |
| demoClaimAccountCap | CLAIM-ACCOUNT-CAP: plan cap refusal during browser reservation. | This account has reached its plan limit. Choose another account or free up capacity. |
| MovedTitle | CLAIM-MOVED: page title. | This demo has moved |
| MovedBody | CLAIM-MOVED: page body. | The owner kept this demo. You can visit it at its new address. |
| MovedLink | CLAIM-MOVED: link text. | Visit the app |
| MovedMethodRefusal | CLAIM-MOVED: non-GET refusal. | This demo has moved. Open this address in your browser to visit its new home. |
| DEMO-DATA | Existing refusal shown when someone tries to move, copy or import a demo's data with the generic tools (must stay true now that a verified claim transfer exists) | Demo data stays on its assigned server and has no backup. The demo cannot be moved, copied or imported. If that server loses the data, it cannot be restored. |
