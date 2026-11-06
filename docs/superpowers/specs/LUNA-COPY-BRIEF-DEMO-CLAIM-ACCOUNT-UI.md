You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit any file. You are writing a review report into your final answer.

The page: a person keeps a temporary 24-hour demo as a permanent app. They choose an account on a page in a web console. Accounts appear as cards. They press a button naming the account, then watch progress steps, then see the result. The audience is a person, often not technical.

Facts that must stay true:
- The app keeps its data. Its address changes; the exact name can have a suffix, so only the domain is promised before the claim.
- A claim needs room for 2 under the plan: one app plus its instance. The plan copy elsewhere calls them "apps and instances"; keep that term.
- The old address shows a short notice with a link until the demo's original 24 hours end. It does not forward automatically.
- A new personal account is made only if they have none. Plan limits apply; no payment happens here.

House rules: plain words, short sentences, no marketing tone, no exclamation marks. No em or en dashes used as dashes. Sentence case, full stops on sentences. Labels, headings and button text have no full stop. Keep %s and %d placeholders, their number and order. Do not name the product.

Answer with one markdown table, `| key | new | why |`, one row per deck row in deck order, `unchanged` in why when you keep a string. Then a short **Flags** list only if needed. Nothing else.

## Deck

| key | Surface | Draft |
|---|---|---|
| demoClaimNewAccount | CLAIM-ACCOUNT-NEW: zero membership confirmation. | We will create a personal account and keep this demo in it. |
| demoClaimNoEligibleAccount | CLAIM-ACCOUNT-NONE: memberships exist but none can take the claim. | None of your accounts can take this demo right now. |
| demoClaimUnavailableAccounts | CLAIM-UNAVAILABLE-ACCOUNTS: the disabled account list. | Unavailable accounts |
| demoClaimSaved | CLAIM-SAVED: what the person keeps. | Its saved data comes with it. |
| demoClaimPermanent | CLAIM-PERMANENT: domain only; the eventual name may need a suffix. | It gets a permanent address on %s. |
| demoClaimDestination | CLAIM-DESTINATION: the only eligible account. | This goes into %s |
| demoClaimKeepIn | CLAIM-KEEP-IN: action after choosing an account. | Keep in %s |
| demoClaimHasRoom | CLAIM-ROOM-AVAILABLE: the account has room for the app and its instance. | Has room |
| demoClaimFull | CLAIM-ROOM-FULL: current use is at or above the catalog cap. | Full: %d of %d apps and instances in use |
| demoClaimNoRoom | CLAIM-ROOM-INSUFFICIENT: one slot remains, but the claim needs two. | Not enough room: %d of %d apps and instances in use. This demo needs room for 2. |
| demoClaimRoleDenied | CLAIM-ROLE-DENIED: membership cannot create apps. | Your role cannot create apps in this account. |
| demoClaimCopying | CLAIM-STEP-COPYING: first progress step. | Copying your data |
| demoClaimStarting | CLAIM-STEP-STARTING: second progress step. | Starting your app |
| demoClaimDone | CLAIM-STEP-DONE: final progress step. | Done |
| demoClaimPollFailed | CLAIM-POLL-FAILED: repeated status failures, with a reload link. | Progress could not be checked. Reload to try again. |
| demoClaimOldAddress | CLAIM-OLD-ADDRESS: notice lifetime, without a redirect promise. | The old address shows a short notice with a link to this app until the demo's original expiry. |
