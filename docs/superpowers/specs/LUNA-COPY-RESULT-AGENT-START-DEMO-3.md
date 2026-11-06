| key | new | why |
|---|---|---|
| demoClaimSignupBusy | Too many new accounts have been made from here in the last hour. Try again later. | unchanged |
| demoClaimPending | This app is being claimed. Try again when the claim finishes. | unchanged |
| demoClaimPlacement | This demo cannot be kept in the selected region yet. The demo is still running. | unchanged |
| demoClaimReserveFailed | The destination could not be prepared. Try again. | unchanged |
| demoClaimUnavailable | unavailable | Keep the machine value. It is a closed or unwired state, and the deck does not say that people see it. |
| demoClaimBadRequest | Invalid claim request. | unchanged |
| demoClaimWrongSite | Cross-site request blocked. | unchanged |
| demoClaimBadProof | This code cannot be used. Request another email. | unchanged |
| demoClaimEmailSubject | Confirm your email to keep your demo | unchanged |
| demoClaimEmailBody | To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes and does not sign you in.\n | unchanged |
| demoClaimLinkTitle | Confirm your email to keep your demo | unchanged |
| demoClaimLinkButton | Confirm email | unchanged |
| demoClaimLinkDone | Email confirmed. Return to where you started to continue. | unchanged |
| demoClaimPageTitle | Keep your demo | unchanged |
| demoClaimIntentExpired | Open the claim link from your demo to start again. | unchanged |
| demoClaimExchangeFailed | The claim link could not be opened. Try again. | unchanged |
| demoClaimNeedsScript | JavaScript is needed to open the private claim link. | unchanged |
| demoClaimIdentityLabel | You are signed in as | unchanged |
| demoClaimEmailLabel | Email address | unchanged |
| demoClaimEmailContinue | Continue | unchanged |
| demoClaimCodeLabel | Email code | unchanged |
| demoClaimCodeConfirm | Confirm email | unchanged |
| demoClaimBrowserEmailBody | To keep your demo, enter this code where you started: %s\n\nOr confirm your email here: %s\n\nThis proof expires within 15 minutes. It signs you in so you can choose where to keep your demo.\n | unchanged |
| demoClaimEmailSent | Check your email for a code or confirmation link. | unchanged |
| demoClaimSignin | Sign in to continue | unchanged |
| demoClaimAccountLabel | Account | unchanged |
| demoClaimChooseAccount | Choose an account | unchanged |
| demoClaimNewAccount | Create a personal account and keep this demo in it. Your plan limits apply. | unchanged |
| demoClaimConfirm | Keep this demo | unchanged |
| demoClaimWorking | Your demo is being copied. Reload this page to check its progress. | unchanged |
| demoClaimReload | Check progress | unchanged |
| demoClaimComplete | Your demo is now a permanent app. | unchanged |
| demoClaimAppLabel | App | unchanged |
| demoClaimURLLabel | Open app | unchanged |
| demoClaimCLINext | To deploy changes, sign in with the CLI: carlos login | unchanged |
| demoClaimAborted | This claim did not finish. Open the original demo link to try again if the demo has not expired. | unchanged |
| demoClaimBack | Back to your claim | unchanged |
| demoClaimNoEligibleAccount | You cannot create apps in any of your accounts. Ask an account owner for access. | unchanged |
| demoClaimAccountCap | This account has reached its plan limit. Choose another account or free up capacity. | unchanged |
| MovedTitle | This demo has moved | unchanged |
| MovedBody | The owner kept this demo. You can visit it at its new address. | unchanged |
| MovedLink | Visit the app | unchanged |
| MovedMethodRefusal | This demo has moved. Open this address in your browser to visit its new home. | unchanged |
| DEMO-DATA | Only a verified claim can move a demo's data into a permanent app. Generic move, copy and import tools cannot do this. Demos have no backup. | Replaces false claims that demo data can never leave its server or be restored. |

**Flags**

- Several strings leave key facts unstated: claiming does not extend the demo’s original 24 hours; an expired demo cannot be claimed; the old address works only until that original expiry and is never reused; and claims briefly pause the demo while the new app cannot be changed. The deck has no clearly suitable string for all of these.
- `demoClaimEmailBody` correctly says agent-path proof does not sign the person in, but does not mention the 24-hour limit.
- `demoClaimBrowserEmailBody` says proof signs the person in, but does not say that it creates a console session for choosing an account.
- `demoClaimNoEligibleAccount` could imply that asking an owner for access is enough, but the claim also needs room under the account’s plan limit.
- `demoClaimAccountCap` does not say that the person can create apps in the account or that no payment or plan change happens here.