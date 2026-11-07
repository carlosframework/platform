| ID | surface/state | approved text | source (mockup file or shipped constant) | note |
|---|---|---|---|---|
| CLAIM-UX-01 | Claim page title | Keep your demo | Shipped `demoClaimPageTitle` | Keep shipped constant verbatim. |
| CLAIM-UX-02 | Claim page, email entry heading | Keep this app | `s3-keymail.html` | Mockup wording. |
| CLAIM-UX-03 | Claim page, email entry explanation | It moves to a permanent address, and everything saved in it comes along. | `s3-keymail.html` |  |
| CLAIM-UX-04 | Email field label | Your email address | `s3-keymail.html` |  |
| CLAIM-UX-05 | Email entry hint | We’ll send a code, or take you to Keymail if you use it. | `s3-keymail.html` |  |
| CLAIM-UX-06 | Email entry button | Continue | Shipped `demoClaimEmailContinue` | Keep shipped constant verbatim. |
| CLAIM-UX-07 | Email entry working label | Checking your email address… | Approved loader line | Reuse approved line. |
| CLAIM-UX-08 | Sign-in prompt | Already have an account? | `s3-keymail.html` |  |
| CLAIM-UX-09 | Sign-in link | Sign in | Shipped `demoClaimSignin` | Keep shipped constant verbatim. |
| CLAIM-UX-10 | Keymail step heading | Finish with Keymail | `s3-keymail.html` |  |
| CLAIM-UX-11 | Keymail explanation | Your address uses Keymail, so you’ll confirm it there. | `s3-keymail.html` |  |
| CLAIM-UX-12 | Keymail explanation detail | One sign-in, then straight back. Keymail confirms it’s you and signs you in to the console at the same time. You won’t be asked again. | `s3-keymail.html`; `notes.html` | Mockup includes this approved one-sign-in promise. |
| CLAIM-UX-13 | Keymail button | Continue with Keymail | `s3-keymail.html` |  |
| CLAIM-UX-14 | Keymail working label | Opening Keymail | `s3-keymail.html` |  |
| CLAIM-UX-15 | Alternate email action | Use a different email | `s3-keymail.html` |  |
| CLAIM-UX-16 | Email code heading | Check your email | `s4-email-code.html` |  |
| CLAIM-UX-17 | Email code explanation | We sent a six-digit code to {address}. It works for 15 minutes. | `s4-email-code.html` | Use `{address}`; spelling out six avoids mixed number styles. |
| CLAIM-UX-18 | Code field label | Code | `s4-email-code.html` |  |
| CLAIM-UX-19 | Code button | Confirm | `s4-email-code.html` |  |
| CLAIM-UX-20 | Code working label | Checking the code… | Approved loader line | Reuse approved line. |
| CLAIM-UX-21 | Code recovery prompt | No email? Check your spam folder, or | `s4-email-code.html` |  |
| CLAIM-UX-22 | Alternate email action | use a different address | `s4-email-code.html` |  |
| CLAIM-UX-23 | Resend-code timing | You can ask for a new code in {time}. | `s4-email-code.html` | Use dynamic `{time}`. |
| CLAIM-UX-24 | Account picker heading | Where should it go? | `s4-email-code.html` |  |
| CLAIM-UX-25 | Account picker explanation | You have {used} accounts. Choose one with room for it. | `s4-email-code.html` | Use `{used}`. |
| CLAIM-UX-26 | Account list accessible label | Accounts | `s4-email-code.html` |  |
| CLAIM-UX-27 | Account card name | {account} | `s4-email-code.html` | Dynamic account name. |
| CLAIM-UX-28 | Account plan label | {plan} plan | `s4-email-code.html` | Dynamic plan value. |
| CLAIM-UX-29 | Account capacity, available | Room for it | `s4-email-code.html` |  |
| CLAIM-UX-30 | Account capacity, full | Full: {used} of {limit} apps. Remove one, or see plans. | `s4-email-code.html` | Use placeholders; mockup’s app count omits instance capacity in current shipped copy. |
| CLAIM-UX-31 | Account capacity, no permission | You can view this account but not add apps. Ask one of its owners. | `s4-email-code.html` |  |
| CLAIM-UX-32 | Account picker disabled button | Choose an account | `s4-email-code.html` |  |
| CLAIM-UX-33 | Account picker selected button | Keep in {account} | `s3-keymail.html` |  |
| CLAIM-UX-34 | Account selection working label | Starting | `s3-keymail.html` |  |
| CLAIM-UX-35 | Claim submission working label | Keeping your demo in the account you chose… | Shipped `demoClaimResuming` | Keep shipped constant verbatim. |
| CLAIM-UX-36 | Claim submission working label | Keeping your demo in the account you chose… | Approved loader line | Reuse approved line. |
| CLAIM-UX-37 | Progress: data stage | Copying your data | Shipped `demoClaimCopying` | Keep shipped constant verbatim. |
| CLAIM-UX-38 | Progress: data stage detail | Everything saved in your demo comes with it. | `s3-keymail.html` |  |
| CLAIM-UX-39 | Progress: app stage | Starting your app | Shipped `demoClaimStarting` | Keep shipped constant verbatim. |
| CLAIM-UX-40 | Progress: app stage detail | Getting it ready at its permanent address. | `s3-keymail.html` |  |
| CLAIM-UX-41 | Progress: final stage | Ready | `s3-keymail.html` |  |
| CLAIM-UX-42 | Progress live status | {status} | `s3-keymail.html` | Status region speaks its current progress text. |
| CLAIM-UX-43 | Completion heading | {app} is yours | `s3-keymail.html` | Replace example app name with `{app}`. |
| CLAIM-UX-44 | Completion explanation | It has a permanent address now, and everything saved in it came along. | `s3-keymail.html` |  |
| CLAIM-UX-45 | Completion button | Open your app | `s3-keymail.html` |  |
| CLAIM-UX-46 | Completion app address | {app} | `s3-keymail.html` | Display and link to the assigned address. |
| CLAIM-UX-47 | Next steps heading | Keep going | `s3-keymail.html` |  |
| CLAIM-UX-48 | Agent next-step heading | Keep building with your agent | `s3-keymail.html` |  |
| CLAIM-UX-49 | Agent next-step explanation | Paste this into your agent to keep changing the app the proper way. | `s3-keymail.html` |  |
| CLAIM-UX-50 | Agent instruction | Help me keep working on {app}. Follow the directions on https://carlosframework.com/start | `s3-keymail.html` | Substitute `{app}` for the mockup example. |
| CLAIM-UX-51 | Clipboard button | Copy | Shipped `demoClaimCopy` | Keep shipped constant verbatim. |
| CLAIM-UX-52 | Command-line disclosure | Prefer the command line? | `s3-keymail.html` |  |
| CLAIM-UX-53 | Command-line explanation | Sign in once, then send changes with `carlos deploy`. | `s3-keymail.html` |  |
| CLAIM-UX-54 | Command-line instruction | `carlos auth login --console {console}` | `s3-keymail.html` | Substitute `{console}` for the mockup address. |
| CLAIM-UX-55 | Old address notice | The old address now sends visitors here until {date}. | `s3-keymail.html` | Use `{date}`. |
| CLAIM-UX-56 | Console link | See it in your console | `s3-keymail.html` |  |
| CLAIM-UX-57 | Expired claim heading | This demo has expired and been deleted. Nothing can be recovered. Ask your agent to build it again. The new demo will have a new link. | Shipped `demoClaimExpired` | Keep shipped constant verbatim. |
| CLAIM-UX-58 | Already kept claim heading | Someone has already kept this demo as a permanent app. If that was you, you can find it in your console account. This link can no longer be used. | Shipped `demoClaimAlreadyKept` | Keep shipped constant verbatim. |
| CLAIM-UX-59 | Taken-down claim message | The platform operator took down this demo. Nothing can be recovered. | Shipped `demoClaimTakenDown` | Keep shipped constant verbatim. |
| CLAIM-UX-60 | Broken claim link message | This link is wrong or incomplete. Copy the whole link again from where your agent gave it to you. | Shipped `demoClaimLinkBroken` | Keep shipped constant verbatim. |
| CLAIM-UX-61 | Claim failure heading | That didn’t finish | `s5-failures.html` |  |
| CLAIM-UX-62 | Claim failure explanation | Nothing is lost. We’re putting your demo back the way it was. While we do, it’s paused for a moment. | `s5-failures.html` |  |
| CLAIM-UX-63 | Failure recovery action | See what happens next | `s5-failures.html` |  |
| CLAIM-UX-64 | Failure recovery working label | Undoing | `s5-failures.html` |  |
| CLAIM-UX-65 | Retry state heading | Your demo is back | `s5-failures.html` |  |
| CLAIM-UX-66 | Retry state explanation | It’s running at its old address with all its data, until {date}. You can try keeping it again. | `s5-failures.html` | Use `{date}`. |
| CLAIM-UX-67 | Retry action | Try again | `s5-failures.html` |  |
| CLAIM-UX-68 | Retry working label | Starting again | `s5-failures.html` |  |
| CLAIM-UX-69 | Open demo action | Open the demo | `s5-failures.html` |  |
| CLAIM-UX-70 | Retry fallback | If it fails again, try later. Your demo keeps running either way. | `s5-failures.html` |  |
| CLAIM-UX-71 | Aborted claim message | This claim did not finish. Open the original demo link to try again if the demo has not expired. | Shipped `demoClaimAborted` | Keep shipped constant verbatim. |
| CLAIM-UX-72 | Expired page heading | This demo has ended | `s5-failures.html` |  |
| CLAIM-UX-73 | Expired page explanation | Demos last 24 hours. This one ended on {date}, and its data was removed, so it can’t be kept now. | `s5-failures.html` | Use `{date}`. |
| CLAIM-UX-74 | New demo instruction | You can make a new one any time. Paste this into your coding agent: | `s5-failures.html` |  |
| CLAIM-UX-75 | New demo instruction | Follow the directions on https://carlosframework.com/start | `s5-failures.html` |  |
| CLAIM-UX-76 | Expired page clipboard button | Copy | Shipped `demoClaimCopy` | Keep shipped constant verbatim. |
| CLAIM-UX-77 | Already kept page heading | This app has already been kept | `s5-failures.html` |  |
| CLAIM-UX-78 | Already kept page explanation | It was kept on {date} and now has a permanent address. If that was you, you’ll find it in your console. | `s5-failures.html` | Use `{date}`. |
| CLAIM-UX-79 | Already kept page app action | Open the app | `s5-failures.html` |  |
| CLAIM-UX-80 | Already kept page sign-in action | Sign in to the console | `s5-failures.html` |  |
| BANNER-UX-01 | Edge banner summary | Made by an AI. Temporary. Don’t enter real passwords. {hours} h left | `s1-newcomer.html` | Shortened wording retains AI origin, temporary status and password warning; details retain sensitive information warning. |
| BANNER-UX-02 | Edge banner details | This is a demo that someone made with their coding agent. It ends {date} unless they keep it, and nothing in it is backed up. | `s1-newcomer.html` |  |
| BANNER-UX-03 | Edge banner details | Don’t enter real passwords or personal details. | `s1-newcomer.html` | Preserves the shipped warning about sensitive information. |
| BANNER-UX-04 | Edge banner report link | Report abuse | Shipped `DEMO-REPORT-LINK` | Keep shipped constant verbatim. |
| BANNER-UX-05 | Edge banner warning | This app was built by an AI. It is temporary. Do not enter real passwords or sensitive information. | Shipped `DEMO-BANNER` | Approved Plan 2 text, verbatim. |
| BANNER-UX-06 | Edge banner details disclosure accessible label | Made by an AI. Temporary. Don’t enter real passwords. {hours} h left | `s1-newcomer.html` | Summary is the disclosure’s accessible name; warning remains present when details are collapsed. |
| MOVED-UX-01 | Moved page title | This app has moved | `s7-moved.html` |  |
| MOVED-UX-02 | Moved page old address | {old address} | `s7-moved.html` | Displayed as the crossed-out prior address. |
| MOVED-UX-03 | Moved page new address | {new address} | `s7-moved.html` |  |
| MOVED-UX-04 | Moved page notice expiry | This notice stays here until {date}. After that, this address stops working. | `s7-moved.html` | Use `{date}`. |
| MOVED-UX-05 | Moved page action | Visit your app | `s7-moved.html` | Mockup CTA adapted to avoid tenant name. |
| MOVED-UX-06 | Moved page refusal for non-browser method | This demo has moved. Open this address in your browser to visit its new home. | Shipped `MovedMethodRefusal` | Keep shipped constant verbatim. |

Strings changed from the mockup:

- The banner keeps the AI origin, temporary status, and warning against real passwords in its collapsed line. The expanded details retain the warning against personal or sensitive information, matching the approved Plan 2 text.
- Replaced example account, app, address, time, and date values with the requested placeholders.
- Changed “This app has moved” to the shipped “This demo has moved” in the non-browser refusal to preserve existing behavior.