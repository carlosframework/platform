# Copy pass brief: buying a domain (domains 1)

Reviewer: gpt-6-luna via codex, reasoning medium.

You are reviewing user-facing strings for a hosting console and its command line (the carlos platform). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings. These are the build's drafts. Replace them where you can say it better, and keep them where they are fine.

This is the brief for Task 11 of domain registration Plan 1, buy a domain. Phase A only prepares this brief. The Luna pass, result file, application of approved strings and approved-copy tests belong to the next phase. No copy review has run in this phase. Do not edit any files when answering this brief.

## Who reads what

The audiences differ. Write each string for its own reader.

- Customers read the `browser.*` strings on an app's Domains tab, the buy form, the progress page and refusal pages. They are account owners who want a domain for their app. They need to know what they own, whether money has been taken and what happens next. Use sentence case, with full stops for sentences and none for titles, buttons or short labels.
- Customers also read `cli.*` strings when running `carlos domains check` and `carlos domains buy`. These readers can use a terminal, but do not have access to the underlying infrastructure. Preserve command and flag spelling; explain payment and progress in ordinary words. The CLI house style is lower case with no final full stop.
- `door.*` strings are shared console/API refusals that can reach both the browser and CLI. Use the lower-case door style, and keep neutral refusals neutral. They must not reveal who holds a name or whether a private claim or purchase exists.
- Account owners receive `email.owner.*` when a domain was registered but payment could not be taken. The domain remains theirs. Write these as customer sentences, not an incident report.
- Operators receive `email.operator.*` through the fleet alert system, including email where configured. They need the domain, purchase ID, account and reason to investigate. Keep those details and their order. The `operator.reason.*` rows are the literal reason values inserted by the engine.

## House rules

- No em dashes or en dashes used as dashes. End the sentence and start another instead.
- Plain words, short sentences, no marketing tone, no exclamation marks. Avoid unexplained terms such as capture, authorisation hold, registry, TLD and propagation in customer explanations. The word registrant means the person the domain is registered to; make that relationship clear.
- `cli.*` and `door.*` strings are lower case, with no full stop at the very end. Preserve the spelling of commands, flags, placeholders, identifiers, JSON, HTTPS and units such as KiB. A line break is still a line break.
- Browser and email sentences use sentence case and full stops. Titles, subjects, button labels and short field labels have no final full stop. Keep the operator subject under 100 characters.
- Keep every placeholder (`%s` and `%w`) and its order, with exactly the same number of each. `%w` wraps an underlying error; do not replace it with `%s`. Do not rewrite values inserted at runtime.
- Preserve line breaks, indentation in CLI help, and trailing spaces in interactive prompts. In the tables, `<br>` means a line break and `&#32;` means a significant space. `&lt;` and `&gt;` mean literal angle brackets; `\|` means a literal pipe.
- Do not name the product in the copy. No registrar or DNS host name may appear in any reviewed string, including a refusal or email. Do not introduce provider names in explanations.
- Keep command names, flags, argument markers, `contact.json`, the input choices `[y/N]`, and the maximum `16 KiB` exactly as written. Keep the fixed raw state/reason values in the operator reason rows; suggest explanatory text separately under Flags if needed.
- Where a string names an action or field, its name must match the corresponding label in this brief. Do not invent a payment button, a direct payment link, a recovery command or a promise of a feature the build does not supply.
- Human text only. This inventory includes every entry in the two buy-copy files, including errors printed to the CLI. Leave unrelated logs, protocol field names, shared site navigation and unrelated attach/detach controls alone. `docs/site/domains-buying.md` is an operator document and is OUT of scope.

## Facts that must stay true

- The customer is the registrant and owns the domain. It is registered using their contact details, not the platform's details.
- Buying takes about one to five minutes until the domain answers over HTTPS. This is the expected time after checkout is completed, not a guarantee or a deadline for cancelling a purchase. Taking payment or finishing registration does not yet mean HTTPS is ready.
- Payment is authorised first and only taken once the domain is registered. Approval of payment is not the same as collecting it. A failed registration cancels the authorisation; do not describe that as refunding a payment already taken.
- `unpaid` means the domain was registered but the payment could not be taken. The customer still owns it. Auto-renew is off while payment is outstanding; do not imply the domain has been taken away or is already serving the app.
- `expired` means checkout was never completed and nothing was charged. It describes the checkout, not the domain's registration expiring. There is no registered domain or hosted zone from that expired purchase.
- `taken` is a registration-failure reason when the name becomes unavailable between the check and registration. The payment authorisation is cancelled. The up-front neutral refusal must never hint whether a name is held by someone, whether another account has a claim, or whether another purchase exists. Never turn it into “someone else owns this” or distinguish private reasons for refusal.
- An uncertain answer is still pending while the engine checks it. It is not proof of success or failure and must not invite a second purchase or promise another charge.
- The quoted price is for one year, in the account's currency. The checkout supplies the final payment details. Do not promise that a price includes tax unless the build establishes that.
- Buying requires a paid plan and an account owner. Premium names and domain endings outside the offered list are refused. There is a daily purchase limit; its configured number is not part of the copy.
- The domain and its `www` name are connected to the chosen app. `done` means the connection step finished; success for the customer is `live`, when HTTPS is ready. Stopping the local progress wait does not cancel the purchase.
- Plan 1 buys domains. Do not add promises about renewal controls, transfers, customer DNS editing or registrant email verification screens from later plans.

Authority: `docs/superpowers/specs/2026-11-01-domain-registration-design.md`, especially §§4.1, 4.4, 5.1, 6 and 7.3; `docs/superpowers/plans/2026-11-01-domain-registration-1-buy.md`, Global Constraints and Task 11. The build's current display and delivery paths are described below. If a better string cannot keep these facts true in that path, retain it and explain the issue under Flags.

## How the strings appear

Customer side. Examples use a domain such as `shop.example`.

- The app's Domains tab has a buy link using `browser.title`. The same string supplies the buy page's document title and heading. `internal/console/templates/app_settings.html` reuses this key; it adds no separate buy label.
- `internal/console/templates/domain_buy.html` has three views. The first has the Domain field and Check availability button. The second has `Domain: shop.example`, `Price for one year: €12.00`, the payment-details sentence, the contact heading, twelve contact fields and Continue to checkout. Company, house number and state/region are optional. Back to domains is present in all three views.
- The browser purchase redirects to checkout. On return, the third view has `Your domain purchase: shop.example` and one progress sentence. The browser polls every three seconds. The raw purchase states select the corresponding `browser.*` strings; `done` plus domain state `live` selects `browser.live`. The browser stops on failed, expired, unpaid or live. After ten minutes of browser polling it uses `browser.background`; the purchase can continue.
- Field labels come from `domainBuyCopy` through `buyContactFields`. All buy-specific human text in `domain_buy.html`, including polling fallback text, is in the browser table. Literal colons between labels and values are template punctuation. The common layout and existing attach/detach forms are outside this copy pass.
- A browser refusal uses a title and body. The CSRF refusal uses `browser.refused` and `browser.csrf`. Other refusal pages get the same current title from `renderDoorRefusal`, recorded as `browser.sharedRefused`. API refusals are printed by the CLI too. The actual unavailable-name body is `door.hostUnavailable`, not the unused `browser.taken` draft. All unavailable-name causes share the same neutral body.
- The CLI first prints a quote, for example `shop.example: available, €12.00 EUR for one year`. Unless `--yes` was given, it prompts with `cli.confirm`. A negative answer ends before checkout. Contact details can come from a file; otherwise an interactive user is prompted if the console needs them. A user without a terminal must supply the confirmation and any required contact file through flags.
- The CLI prints the checkout link and waits for progress, or returns after printing it with `--no-wait`. `cli.purchaseState` prints raw purchase states, such as `Purchase: authorised`. After `done`, `cli.domainState` prints the raw domain state until `live`. A terminal purchase state uses `cli.failed`, with state then reason, such as `failed: taken` or `unpaid: ` with an empty reason. These are runtime values, not separately translated strings. The CLI's ten-minute HTTPS wait starts at `done`; its background sentence is not a failure.
- The owner email goes to every account owner when capture fails after registration. `email.owner.unpaidSubject` takes the domain. Its body takes the domain and then the account billing URL. That URL is the billing page, not a dedicated payment link. There is no separate successful-purchase email in the current engine.

Operator side.

- `purchaseAlert` in `internal/console/domainbuy.go` sends `email.operator.subject` and `email.operator.body` through `alerting.Page`. The body takes domain, purchase ID, account sqid and reason, in that order. A low-balance alert can have an empty purchase ID because it happens before a purchase is created.
- Literal reasons are `registrar balance` before checkout, `registering` after an unresolved registration has lasted an hour, `unconfirmed` at the registration deadline, and `unpaid` after collection fails. An attach failure after ten attempts instead passes the shared attach refusal text as the reason; it has no separate purchase-email wording. These alerts are operator messages, not customer progress sentences.

## Notes from the build

Questions for the copy pass. These do not prescribe an answer.

1. The form and progress drafts do not yet explain that the customer owns the domain or give the one-to-five-minute expectation. Can the existing contact, payment-details and progress strings carry both facts clearly? If a separate string is needed, describe its key and placement under Flags rather than silently adding it to the result table.
2. `browser.unpaid` and the owner email direct the customer to billing details. The implemented email link opens the account billing page. Do not call it a direct payment link or imply updating details automatically settles this purchase. Flag any recovery wording that needs product support.
3. The CLI uses one `cli.failed` format for failed, expired and unpaid, with raw reasons that can be empty. Can one format explain those outcomes accurately? It must not say nothing was charged for every failure, nor that an unpaid domain was lost. Flag any need for separate state-specific copy. `browser.expired` should make the no-charge fact clear.
4. `browser.taken` is in the draft map but has no current caller. The actual neutral refusal is the shared `door.hostUnavailable`. A change to that shared string would need to remain identical across all callers. Keep it unchanged if the pass cannot establish that, and flag any proposed change. The plan's registration-race description does not permit exposing private claim ownership in an admission refusal.
5. Some current CLI drafts are capitalised or end in a full stop; apply the CLI house style. The shared plan refusals and shared refusal title are included to show exactly what the buy flow displays. Flag proposed changes that affect their other callers; do not assume this phase authorises changes to shared code.

## Strings

Keys below use prefixes to distinguish their source and audience. `browser.*` maps to the exact suffix key in `domainBuyCopy`; `cli.*` maps to `domainsBuyCopy`, except the three named constants. `browser.dailyCap` and the email rows map to `domainPurchaseCopy` fields. Shared rows and literal operator reasons name their source separately. Current drafts are transcribed verbatim, including capitalisation, punctuation and whitespace.

### Strings for customers: browser and shared refusals

Sources: `internal/console/domainbuy_copy.go`; usage in `internal/console/appdomainbuy.go`, `internal/console/apidomainbuy.go`, `internal/console/domainbuy.go`, `internal/console/templates/domain_buy.html` and the buy link in `internal/console/templates/app_settings.html`. Shared refusal sources are stated in their rows.

| key | where it appears | current draft |
|---|---|---|
| `browser.title` | Domains-tab buy link, buy page title and heading. | Buy a domain |
| `browser.name` | Domain search field and quoted domain label. | Domain |
| `browser.check` | Submit button on the domain search form. | Check availability |
| `browser.quote` | One-year price label above the contact form. | Price for one year |
| `browser.paymentDetails` | Sentence below the quoted price, before contact details. | Final payment details appear at checkout. |
| `browser.background` | Browser progress after ten minutes of polling. | Your purchase will continue in the background. Reload this page to check progress. |
| `browser.contact` | Heading above the twelve contact fields. | Registrant contact details |
| `browser.pay` | Contact form submit button; opens checkout. | Continue to checkout |
| `browser.back` | Link back to the app’s Domains tab in every buy view. | Back to domains |
| `browser.contactError` | Browser/API refusal for missing or invalid contact details. | Enter your name, email, address, country code and phone number. Use digits for the phone and calling code, and two uppercase letters for the country. |
| `browser.nameError` | Browser/API refusal for a name that is not registrable. | Enter a registrable domain name. |
| `browser.unavailable` | Browser/API refusal when buying cannot proceed; also printed by the CLI. | buying domains is unavailable right now |
| `browser.rate` | Browser/API request-budget refusal. | Too many requests. Wait a minute and try again. |
| `browser.refused` | Title on the browser cross-site request refusal. | Refused |
| `browser.csrf` | Body on the browser cross-site request refusal. | Cross-site request blocked. |
| `browser.notOffered` | Browser/API refusal for an unsupported domain ending. | This domain ending is not offered. |
| `browser.premium` | Browser/API refusal for a premium domain. | Premium domains are not offered. |
| `browser.taken` | Unused draft in the map; actual admission refusal is door.hostUnavailable. | This domain is not available. |
| `browser.progress` | Progress heading, followed by a colon and the domain. | Your domain purchase |
| `browser.pollError` | Progress fallback after a failed status request or unknown state. | Could not check progress. Retrying shortly. |
| `browser.awaiting_payment` | Progress while checkout awaits payment authorisation. | Waiting for payment approval. |
| `browser.authorised` | Progress after payment authorisation, before zone setup. | Payment approved. Preparing your domain. |
| `browser.zone_ready` | Progress after domain settings are prepared, before registration. | Domain settings are ready. |
| `browser.registering` | Progress while registration is being attempted or reconciled. | Registering your domain. |
| `browser.registered` | Progress after registration, before payment collection succeeds. | Domain registered. Collecting payment. |
| `browser.captured` | Progress after payment collection, while attaching the domain and www. | Payment collected. Connecting your app. |
| `browser.done` | Progress after attach completes, while HTTPS is not yet live. | Domain connected. Waiting for HTTPS to be ready. |
| `browser.live` | Progress only when purchase is done and domain state is live. | Your domain is live. |
| `browser.failed` | Terminal progress when purchase fails. | The purchase could not be completed. |
| `browser.expired` | Terminal progress when checkout was never completed. | The checkout expired. Start a new purchase to try again. |
| `browser.unpaid` | Terminal progress after registration succeeded but collection failed. | Your domain is registered, but payment needs attention. Check your billing details. |
| `browser.FirstName` | Contact form field label: FirstName, required. | First name |
| `browser.LastName` | Contact form field label: LastName, required. | Last name |
| `browser.Company` | Contact form field label: Company, optional. | Company (optional) |
| `browser.Email` | Contact form field label: Email, required. | Email |
| `browser.PhoneCountryCode` | Contact form field label: PhoneCountryCode, required. | Phone calling code |
| `browser.Phone` | Contact form field label: Phone, required. | National phone number |
| `browser.Street` | Contact form field label: Street, required. | Street |
| `browser.HouseNumber` | Contact form field label: HouseNumber, optional. | House number (optional) |
| `browser.City` | Contact form field label: City, required. | City |
| `browser.State` | Contact form field label: State, optional. | State or region (optional) |
| `browser.PostalCode` | Contact form field label: PostalCode, required. | Postal code |
| `browser.Country` | Contact form field label: Country, required. | Country (two uppercase letters) |
| `browser.dailyCap` | Browser/API daily purchase-limit refusal; domainPurchaseCopy.DailyCap. | You have reached today's domain purchase limit. Try again tomorrow. |
| `browser.sharedRefused` | Other buy refusal page titles; literal in internal/console/appdomains.go:renderDoorRefusal. | Refused |
| `door.hostUnavailable` | Neutral name refusal in browser/API/CLI; internal/console/apidomains.go:hostUnavailableMsg, used by claimRefusal. | hostname unavailable |
| `door.customDomain` | Paid-plan refusal returned by customDomainRefusal to both buy doors; internal/console/plancaps_copy.go:cli.cap.custom_domain. | custom domains need a paid plan. on this plan the app keeps its platform address |
| `door.planCheckFailed` | Plan-read failure in customDomainRefusal; internal/console/plancaps_copy.go:planCheckFailedCopy. | could not check this account's plan. Try again |

### Strings for customers: command line

Source: `domains_buy_copy.go`, used by `domains_buy_cli.go` and the buy/check API response readers. `cli.help`, `cli.checkUsage` and `cli.buyUsage` are `domainsBuyHelp`, `domainsCheckUsage` and `domainsBuyUsage`. Every entry of `domainsBuyCopy` is included, including contact-file and response errors a customer can see.

| key | where it appears | current draft |
|---|---|---|
| `cli.help` | Buy/check section of carlos domains help; keep indentation and both final line breaks. | &#32;&#32;check &lt;name&gt; [flags]<br>&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;check availability and the price for one year<br>&#32;&#32;buy &lt;name&gt; --app &lt;a&gt; [--contact-file contact.json] [--yes] [--no-wait] [flags]<br>&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;buy a domain and wait for it to serve the app<br><br> |
| `cli.checkUsage` | Usage line for carlos domains check; keep the final line break. | usage: carlos domains check &lt;name&gt; [--account &lt;a&gt;] [--account-id &lt;id&gt;] [--console &lt;origin&gt;]<br> |
| `cli.buyUsage` | Usage line for carlos domains buy; keep the final line break. | usage: carlos domains buy &lt;name&gt; --app &lt;a&gt; [--contact-file contact.json] [--yes] [--no-wait] [--account &lt;a&gt;] [--account-id &lt;id&gt;] [--console &lt;origin&gt;]<br> |
| `cli.appFlag` | Help for --app. | app the domain will serve |
| `cli.accountFlag` | Help for --account on check and buy. | account (sqid or name) |
| `cli.accountIDFlag` | Help for --account-id on check and buy. | account sqid, matched as a sqid only |
| `cli.consoleFlag` | Help for --console on check and buy. | console to use (default: the only logged-in one) |
| `cli.contactFileFlag` | Help for --contact-file. | JSON file containing the registrant's contact details |
| `cli.yesFlag` | Help for --yes. | confirm the purchase without prompting |
| `cli.noWaitFlag` | Help for --no-wait. | print the payment link without waiting for completion |
| `cli.quote` | Quote output: domain, availability word, formatted amount, uppercase currency code, in that order. | %s: %s, %s %s for one year<br> |
| `cli.available` | Availability word inserted into cli.quote. | available |
| `cli.unavailable` | Availability word in cli.quote and refusal if a check reports unavailable. | unavailable |
| `cli.confirm` | Interactive purchase confirmation after the quote; keep [y/N] and trailing space. | Buy this domain? [y/N]&#32; |
| `cli.confirmNonTTY` | Refusal when confirmation is required but stdin is not a terminal. | use --yes to confirm the purchase when stdin is not a terminal |
| `cli.cancelled` | Output after a negative confirmation, before checkout. | Purchase cancelled. |
| `cli.contactNonTTY` | Contact-required API error plus instruction when stdin is not a terminal; %w is the original error. | %w; supply contact details with --contact-file contact.json |
| `cli.contactFile` | Contact-file read/decode failure; %w is the underlying error. | read --contact-file: %w |
| `cli.contactJSON` | Refusal for null or multiple JSON values instead of one contact object. | --contact-file must contain one contact JSON object |
| `cli.contactSize` | Contact file exceeds the 16 KiB limit. | --contact-file is too large (maximum 16 KiB) |
| `cli.contactPrompt` | Introduction before interactive contact prompts. | Enter the registrant's contact details. |
| `cli.firstName` | Interactive contact prompt: firstName; keep trailing space. | First name:&#32; |
| `cli.lastName` | Interactive contact prompt: lastName; keep trailing space. | Last name:&#32; |
| `cli.company` | Interactive contact prompt: company; keep trailing space. | Company (optional):&#32; |
| `cli.email` | Interactive contact prompt: email; keep trailing space. | Email:&#32; |
| `cli.phoneCountryCode` | Interactive contact prompt: phoneCountryCode; keep trailing space. | Phone country code (digits only):&#32; |
| `cli.phone` | Interactive contact prompt: phone; keep trailing space. | Phone national number (digits only):&#32; |
| `cli.street` | Interactive contact prompt: street; keep trailing space. | Street:&#32; |
| `cli.houseNumber` | Interactive contact prompt: houseNumber; keep trailing space. | House number (optional):&#32; |
| `cli.city` | Interactive contact prompt: city; keep trailing space. | City:&#32; |
| `cli.state` | Interactive contact prompt: state; keep trailing space. | State or province (optional):&#32; |
| `cli.postalCode` | Interactive contact prompt: postalCode; keep trailing space. | Postal code:&#32; |
| `cli.country` | Interactive contact prompt: country; keep trailing space. | Country (two uppercase letters):&#32; |
| `cli.inputEnded` | Error when interactive input ends before an answer. | input ended before the answer was complete |
| `cli.checkout` | Checkout URL printed after starting a purchase; %s is the URL. | Checkout: %s<br> |
| `cli.purchaseState` | Each newly observed purchase state; %s is a raw state value. | Purchase: %s<br> |
| `cli.domainState` | Each newly observed domain state after done; %s is a raw state value. | Domain: %s<br> |
| `cli.failed` | Terminal failed, expired or unpaid result; state then reason, which may be empty. | %s: %s |
| `cli.background` | Output when the ten-minute HTTPS wait after done ends. | The domain will finish setting up in the background. |
| `cli.missingID` | Error when a purchase cannot be polled because its ID is absent. | purchase response is missing its ID |
| `cli.unreadableCheck` | Check response JSON cannot be decoded; %w is the decode error. | domains check: unreadable response: %w |
| `cli.unreadablePurchase` | Start/status response JSON cannot be decoded; %w is the decode error. | domains buy: unreadable response: %w |

### Strings for account owners: purchase email

Source: `internal/console/domainbuy_copy.go`, `domainPurchaseCopy.UnpaidSubject` and `UnpaidBody`; sent by `purchaseOwnerNotice` in `internal/console/domainbuy.go` to every owner. This is the engine's only customer purchase email.

| key | where it appears | current draft |
|---|---|---|
| `email.owner.unpaidSubject` | Owner email subject after registration succeeded but payment collection failed; %s is the domain. | Payment for %s needs attention |
| `email.owner.unpaidBody` | Owner email body; domain then account billing URL. Keep the blank line and final line break. | We registered %s for you, but could not collect the payment. Your domain is still yours. Auto-renew is off while payment is outstanding.<br><br>Review your billing details:<br>%s<br> |

### Strings for operators: purchase alerts

Sources: `internal/console/domainbuy_copy.go`, `domainPurchaseCopy.OperatorSubject` and `OperatorBody`; `purchaseAlert` calls in `internal/console/domainbuy.go`. Alerts use the existing fleet delivery path. Raw reason values are included for completeness; retain them and flag any need for a separate explanatory sentence.

| key | where it appears | current draft |
|---|---|---|
| `email.operator.subject` | Subject of each purchase alert, including operator email where configured. | Domain purchase needs attention |
| `email.operator.body` | Alert body: domain, purchase ID, account sqid, reason. Keep all four placeholders and final line break. | Domain: %s<br>Purchase: %s<br>Account: %s<br>Reason: %s<br> |
| `operator.reason.registrar_balance` | Reason inserted when the prepaid balance cannot cover the registration; purchase ID is empty. | registrar balance |
| `operator.reason.registering` | Reason inserted at one hour of unresolved registration. | registering |
| `operator.reason.unconfirmed` | Reason inserted at the 24-hour registration deadline when lookup still finds no registration. | unconfirmed |
| `operator.reason.unpaid` | Reason inserted when registration succeeded but payment collection failed. | unpaid |

## Answer

Return one Markdown table with columns `key`, `new`, `why` for every key above (98 in all). Use `new` equal to `current draft` where no change is needed. Keep the keys exactly as supplied. Write `<br>` for a line break, `&#32;` for a significant space, `&lt;` and `&gt;` for literal angle brackets, and `\|` for a literal pipe.

Then return a `## Flags` section listing only unresolved facts, meanings or changes that need a product or implementation decision, including any missing string or shared-string change identified above. If there is nothing, write `None.` Do not edit any files or apply the copy. The next phase will record the result in `LUNA-COPY-RESULT-DOMAINS-1.md` and apply the approved strings verbatim.
