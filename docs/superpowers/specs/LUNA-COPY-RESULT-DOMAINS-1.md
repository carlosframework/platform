| key | new | why |
|---|---|---|
| `browser.title` | Buy a domain | Clear action label. |
| `browser.name` | Domain | Clear field label. |
| `browser.check` | Check availability | Clear button label. |
| `browser.quote` | Price for one year | Says what the price covers. |
| `browser.paymentDetails` | You will review the final payment details at checkout. | Clarifies when payment details appear. |
| `browser.background` | Your purchase will continue in the background. Reload this page to check its progress. | Keeps the customer informed without implying the purchase stopped. |
| `browser.contact` | Your contact details | Avoids the unexplained term “registrant”; the form collects the customer’s details. |
| `browser.pay` | Continue to checkout | Describes the button’s action. |
| `browser.back` | Back to domains | Clear link label. |
| `browser.contactError` | Enter your name, email address, postal address, country code and phone number. Use digits for the phone number and calling code, and two uppercase letters for the country. | Uses familiar terms and clarifies the required formats. |
| `browser.nameError` | Enter a domain name that can be registered. | Plain explanation. |
| `browser.unavailable` | buying domains is unavailable right now | Already follows the neutral lower-case style. |
| `browser.rate` | Too many requests. Wait a minute and try again. | Clear instruction. |
| `browser.refused` | Refused | Neutral short title. |
| `browser.csrf` | This request was blocked. | Plain explanation that does not expose account or name information. |
| `browser.notOffered` | This domain ending is not offered. | Clear refusal. |
| `browser.premium` | Premium domains are not offered. | Clear refusal. |
| `browser.taken` | This domain is not available. | Neutral wording; this draft has no current caller. |
| `browser.progress` | Your domain purchase | Clear progress heading. |
| `browser.pollError` | We could not check progress. We will try again shortly. | Plain, reassuring retry message. |
| `browser.awaiting_payment` | Waiting for payment approval. | Clear progress update. |
| `browser.authorised` | Payment approved. Preparing your domain. | Distinguishes approval from taking payment. |
| `browser.zone_ready` | Domain settings are ready. | Clear progress update. |
| `browser.registering` | Registering your domain. | Clear progress update. |
| `browser.registered` | Your domain is registered. Taking payment now. | Makes clear registration has succeeded and payment is being taken afterward. |
| `browser.captured` | Payment taken. Connecting your domain to your app. | Avoids payment jargon and says what happens next. |
| `browser.done` | Your domain is connected. Waiting for HTTPS to be ready. | Makes clear connection is complete but the domain is not yet live. |
| `browser.live` | Your domain is live. | Clear completion state. |
| `browser.failed` | We could not complete the purchase. | Plain failure message. |
| `browser.expired` | Checkout expired before you completed it. Nothing was charged. Start a new purchase to try again. | Clarifies that the checkout expired, nothing was charged and a new purchase is needed. |
| `browser.unpaid` | Your domain is registered and still yours, but we could not take payment. Auto-renew is off while payment is outstanding. Review your billing details. | Explains ownership, payment status and auto-renew accurately. |
| `browser.FirstName` | First name | Clear field label. |
| `browser.LastName` | Last name | Clear field label. |
| `browser.Company` | Company (optional) | Clear field label. |
| `browser.Email` | Email | Clear field label. |
| `browser.PhoneCountryCode` | Phone country code | Clear field label. |
| `browser.Phone` | Phone number | Clear field label. |
| `browser.Street` | Street | Clear field label. |
| `browser.HouseNumber` | House number (optional) | Clear field label. |
| `browser.City` | City | Clear field label. |
| `browser.State` | State or region (optional) | Clear field label. |
| `browser.PostalCode` | Postal code | Clear field label. |
| `browser.Country` | Country (two uppercase letters) | Clear field label and format. |
| `browser.dailyCap` | You have reached today's domain purchase limit. Try again tomorrow. | Clear refusal and next step. |
| `browser.sharedRefused` | Refused | Neutral short title. |
| `door.hostUnavailable` | hostname unavailable | Already neutral and lower case. |
| `door.customDomain` | custom domains need a paid plan. on this plan the app keeps its platform address | Already follows the shared lower-case door style and explains the refusal. |
| `door.planCheckFailed` | could not check this account's plan. try again | Lower-case shared refusal with a simple next step. |
| `cli.help` | &#32;&#32;check &lt;name&gt; [flags]<br>&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;check availability and the price for one year<br>&#32;&#32;buy &lt;name&gt; --app &lt;a&gt; [--contact-file contact.json] [--yes] [--no-wait] [flags]<br>&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;&#32;buy a domain and wait for it to serve the app<br><br> | Uses lower-case CLI wording and preserves indentation and line breaks. |
| `cli.checkUsage` | usage: carlos domains check &lt;name&gt; [--account &lt;a&gt;] [--account-id &lt;id&gt;] [--console &lt;origin&gt;]<br> | Already lower case; preserves command syntax and final line break. |
| `cli.buyUsage` | usage: carlos domains buy &lt;name&gt; --app &lt;a&gt; [--contact-file contact.json] [--yes] [--no-wait] [--account &lt;a&gt;] [--account-id &lt;id&gt;] [--console &lt;origin&gt;]<br> | Already lower case; preserves command syntax and final line break. |
| `cli.appFlag` | app the domain will serve | Already clear and lower case. |
| `cli.accountFlag` | account (sqid or name) | Already clear and lower case. |
| `cli.accountIDFlag` | account sqid, matched as a sqid only | Already clear and lower case. |
| `cli.consoleFlag` | console to use (default: the only logged-in one) | Already clear and lower case. |
| `cli.contactFileFlag` | JSON file containing your contact details | Avoids an unexplained term and makes clear whose details to supply. |
| `cli.yesFlag` | confirm the purchase without prompting | Already clear and lower case. |
| `cli.noWaitFlag` | print the checkout link and return without waiting | The output is a checkout link; this does not imply a payment link or that the purchase is cancelled. |
| `cli.quote` | %s: %s, %s %s for one year<br> | Already concise and preserves placeholder order. |
| `cli.available` | available | Already clear and lower case. |
| `cli.unavailable` | unavailable | Already clear and lower case. |
| `cli.confirm` | buy this domain? [y/N]&#32; | Lower-case prompt; preserves choice and trailing space. |
| `cli.confirmNonTTY` | use --yes to confirm the purchase when stdin is not a terminal | Already clear and lower case. |
| `cli.cancelled` | purchase cancelled | Lower-case CLI style. |
| `cli.contactNonTTY` | %w; supply contact details with --contact-file contact.json | Already lower case and preserves the wrapped error. |
| `cli.contactFile` | read --contact-file: %w | Already clear and lower case. |
| `cli.contactJSON` | --contact-file must contain one contact JSON object | Already clear and lower case. |
| `cli.contactSize` | --contact-file is too large (maximum 16 KiB) | Already clear and lower case. |
| `cli.contactPrompt` | enter your contact details | Lower-case CLI style and plain wording. |
| `cli.firstName` | first name:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.lastName` | last name:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.company` | company (optional):&#32; | Lower-case prompt; preserves trailing space. |
| `cli.email` | email:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.phoneCountryCode` | phone country code (digits only):&#32; | Lower-case prompt; preserves trailing space. |
| `cli.phone` | phone number (digits only):&#32; | Lower-case prompt; preserves trailing space. |
| `cli.street` | street:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.houseNumber` | house number (optional):&#32; | Lower-case prompt; preserves trailing space. |
| `cli.city` | city:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.state` | state or province (optional):&#32; | Lower-case prompt; preserves trailing space. |
| `cli.postalCode` | postal code:&#32; | Lower-case prompt; preserves trailing space. |
| `cli.country` | country (two uppercase letters):&#32; | Lower-case prompt; preserves format and trailing space. |
| `cli.inputEnded` | input ended before the answer was complete | Already clear and lower case. |
| `cli.checkout` | checkout: %s<br> | Lower-case CLI style; preserves placeholder and line break. |
| `cli.purchaseState` | purchase: %s<br> | Lower-case CLI style; preserves raw state value. |
| `cli.domainState` | domain: %s<br> | Lower-case CLI style; preserves raw state value. |
| `cli.failed` | %s: %s | The raw state and reason do not explain whether payment was taken, whether a domain is registered, or whether checkout expired. |
| `cli.background` | the domain will finish setting up in the background | Lower-case CLI style; states that setup continues. |
| `cli.missingID` | purchase response is missing its ID | Already clear and lower case. |
| `cli.unreadableCheck` | domains check: unreadable response: %w | Already clear and lower case. |
| `cli.unreadablePurchase` | domains buy: unreadable response: %w | Already clear and lower case. |
| `email.owner.unpaidSubject` | Payment for %s needs attention | Clear subject; preserves placeholder. |
| `email.owner.unpaidBody` | We registered %s for you, but could not take payment. The domain is still yours. Auto-renew is off while payment is outstanding.<br><br>Review your billing details:<br>%s<br> | Uses plain payment language and confirms ownership; preserves the billing URL and line breaks. |
| `email.operator.subject` | Domain purchase needs attention | Clear, concise operator subject. |
| `email.operator.body` | Domain: %s<br>Purchase: %s<br>Account: %s<br>Reason: %s<br> | Keeps the identifying details and their order. |
| `operator.reason.registrar_balance` | registrar balance | Fixed raw reason value. |
| `operator.reason.registering` | registering | Fixed raw reason value. |
| `operator.reason.unconfirmed` | unconfirmed | Fixed raw reason value. |
| `operator.reason.unpaid` | unpaid | Fixed raw reason value. |

## Flags

- The browser form has no string explaining that the customer is the registrant and owns the domain, or that it usually takes one to five minutes after checkout to become available over HTTPS. Add a customer sentence and place it near the contact form or progress view.
- The owner email and unpaid progress text link to the account billing page, which is not a payment link and may not settle this purchase. The product needs to define how customers resolve an unpaid purchase before copy can give a recovery instruction.
- `cli.failed` needs state-specific wording or a structured result so it can explain `failed`, `expired` and `unpaid` accurately, including an empty reason. Keep `taken` neutral and do not reveal private ownership or purchase information.
- `door.planCheckFailed` is shared. Changing its capitalization affects other callers, so apply the lower-case wording only if the shared refusal style is intended across those callers.