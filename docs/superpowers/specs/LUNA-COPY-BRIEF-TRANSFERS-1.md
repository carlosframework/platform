You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report into a scratch file.

# Copy pass brief: domain transfers in (transfers 1)

This is the brief for Task 11 of the domain transfers-in plan. An owner can now move a domain registered elsewhere to Carloku: “Move to Carloku” on the domain's page and its card, a short form (price, how long it takes, the nameservers it keeps, the transfer code, Registered to), payment, then a transfer card that follows the move to done or to a failure that says what happened to the money. A moved-in domain is a bought domain whose DNS is hosted elsewhere. The CLI gains `carlos domains transfer`. Owners get an email when a sent transfer ends; operators get alerts while an outcome is unknown or the money needs a hand, and a new alert before any registration expires. The strings below are the build's drafts. Replace them where you can say it better and keep them where they are fine. Do not edit any file in the repository; write your answer only to the scratch file the controller names. A later step applies your table verbatim.

## Who reads what

- `browser.*` strings are console text. Owners see the transfer form, the transfer card and Move to Carloku. Every member sees a moving domain's chip and status line, and a moved-in domain's page. Sentence case; full stops on sentences, none on titles, headings, buttons, chips, step labels or short labels.
- `door.*` strings are refusals from shared console/API doors. They can reach the browser and the CLI. Lower case, no final full stop.
- `email.owner.transfer.*` is the email every owner of the account gets when a transfer that was sent ends (done, unpaid, failed). The subject names the domain; the body is the text given, with no greeting or sign-off added.
- `operator.*` strings are read by the platform operator only: alert reasons inside the paging body, the new expiry alert, and the refusals of the operator's resolve door (`POST /api/cli/system/domains/purchases/{id}/resolve`, a JSON error the operator reads). Operators may see the registrar's own name elsewhere; these strings still name none.
- `cli.*` strings are `carlos domains transfer` output, help and refusals. Readers use a terminal but cannot see the platform's infrastructure. Lower case, no final full stop (prompts keep their trailing space; output lines keep their final line break).
- `docs.cli.*` is prose on the public CLI reference page, `docs/site/cli.md`, section “carlos domains”. `docs.buying.*` is prose on the operator's setup page, `docs/site/domains-buying.md`, which already names the registrar and DNS host the operator configures and uses straight apostrophes throughout.

## House rules

- Plain short words. Lead with the state, then what to do.
- No em dashes or en dashes. End the sentence and start another.
- Curly quotes and apostrophes in prose (browser, email and the public docs). Keep straight characters inside commands, flags, JSON values and code.
- `cli.` and `door.` keys: lower case, no final full stop.
- No exclamation marks. No marketing tone.
- Keep every placeholder, the same number of each and in the same order. `%s` and `%w` are Go formats (`%w` wraps an error; never turn it into `%s`). `{domain}`, `{date}`, `{amount}`, `{n}`, `{account}`, `{reason}` and `{kind}` are filled by the code. Values filled at runtime are not reviewed.
- Keep command names, flags, `<name>`, `<code|->`, `<id>`, `contact.json`, `stdin`, `[y/N]`, `refunded_outside`, `"failed"`, `"completed"`, `transferable`, `transfer`, `renew`, `max_cost`, `com` and `net` exactly as written.
- “Move to Carloku” is the entry point's name in the spec (§12.2 R15). Carloku is the product's name and may appear; no registrar or DNS host may.
- Where a string names a button, field or command, the name must match that button, field or command in this brief.
- Do not promise a feature the build does not supply, and do not add new strings to the table. If one is needed, describe it under Flags.

Table encoding: `<br>` is a line break, `&#32;` is a significant space, `&lt;` and `&gt;` are literal angle brackets, `\|` is a literal pipe. CLI help and usage are given as fenced blocks instead, exact to the character.

## Facts that must stay true

- the domain's DNS and email don't change
- a year is added to the expiry
- nothing is taken for a transfer that doesn't happen (the card hold is released, or a captured payment is refunded in full)
- the card is held at submit and charged only when the current registrar accepts
- the transfer can take up to five days and can be approved sooner at the current registrar
- an unconfirmed transfer stays open until the registrar answers or an operator settles it
- no registrar or DNS host names (the example nameservers are data)
- nothing renews domains yet

Authority: `docs/superpowers/specs/2026-11-01-domain-registration-design.md` rev 5, §12 (§12.3 is what the customer sees). Plan 1's and Plan 2a's approved strings (`LUNA-COPY-RESULT-DOMAINS-1.md`, `LUNA-COPY-RESULT-DOMAINS-2A*.md`) stay approved; they are not in this table unless a merge point below names them.

How the money moves, so the card's words can be checked: at submit (“Continue to payment”) Checkout places a hold on the card. The transfer request is sent once the hold is in place. When the current registrar accepts the request, the hold is captured (the charge is taken). A refusal before acceptance releases the hold; a failure after the charge is refunded in full. If the console never learns whether the request was accepted, it neither charges nor releases: the transfer stays open, the card keeps waiting, and an operator settles it once the registrar says. If the domain arrives but the charge could not be taken, the domain is recorded unpaid and the owner is contacted.

## How the strings appear

Kit mockups are under `docs/superpowers/mockups/domains-account-kit/`; the “kit” column names the file. The build is close to the kit but not identical; where they differ, the build's draft is what is reviewed (see note 9). The kit's example nameservers are data, not copy.

- **Transfer form** (`internal/console/templates/account_domain_transfer.html`, kit `transfer-form.html`, first state). Eyebrow (approved `Domains · {account}`), title “Move {domain} to Carloku”, a lede, two tiles (Price with its detail; Takes with its detail), one line listing the nameservers it keeps, then a form: “Before you start” with a two-item list, the Transfer code field (a password field, never filled back in), “Registered to” (approved heading) with a note and the saved-contact picker shared with buying (approved labels), Back and the approved “Continue to payment”, and a money line under the buttons.
- **Refused before payment** (same template, kit `transfer-form.html`, second and third states). The form is not drawn: the title, one banner line saying why (a `browser.transferRefusal.*` line, a `door.transfer.unavailable` line, or an approved buy-door refusal), Back, and Check again where asking again could help. Check again is not offered for `notOffered`, `dnssec`, `not_registered` and the approved premium refusal. The banner line is also the API error `carlos domains transfer` prints.
- **Transfer card** (`domain_buy.html`, `transfer_card`; kit `transfer-card.html`). The page Checkout returns to and the link from the domain. Eyebrow, heading “Move to Carloku”, then a card: a title; for failures two chips (“Didn’t move” and what happened to the money); a lede; while it moves, four steps (Paid, Sending the transfer or Sent with its day, Waiting for the current registrar, Registered here) with the active one spinning; a note; then a primary button (See {domain} or Try again) and the approved “Back to domains”. A hidden live region reads the active step's label or the card's title. The card polls while the transfer is live and redraws in place.
  Stages: awaiting payment (not drawn; approved “Continue to payment” button), sending (kit state 1), waiting (kit state 2), slow, five days after the send with no answer (kit state 3), arrived and the charge being taken (not drawn), done (kit state 4), releasing the hold after a refusal (not drawn), refunding after a failure (not drawn), failed not charged (kit state 5), failed refunded (kit state 6), failed refunded another way (not drawn), expired before anything was sent (not drawn), unpaid (not drawn).
- **Domains page card and a domain's page while it moves** (`account_domains.html`, `account_domain.html`; kit `transfer-card.html`, last state). Chip “Moving here”, the status line (the card's active step label, or `StatusAwaiting` / `StatusReleasing` / `StatusRefunding`), and for owners “See the move”.
- **A domain registered elsewhere** (`account_domain.html`, `account_domains.html`; kit `domain-elsewhere.html`). Owners see a Registration section at the foot of its page (heading, Move to Carloku button, note) and a Move to Carloku link in its card's header on the Domains page.
- **A moved-in domain** (`account_domain.html`, `account_domains.html`; kit `domain-bought.html`, the example.org state). Chips “Bought here” (approved) and “DNS hosted elsewhere”; the approved Expires and price tiles; Addresses with “Add an address” for owners (it links to the Domains page's “Add a domain you own”); Registered to; then either “DNS records to set” (approved heading) with the new note, or, with no records to list, the approved “DNS” heading with one line. No Point at an app: the point door refuses it (`door.point.dnsElsewhere`).
- **Owner email** (no kit). Sent once when a transfer that was sent ends.
- **Operator alerts** (no kit). The approved subject “Domain purchase needs attention” and the approved body `Domain: %s<br>Purchase: %s<br>Account: %s<br>Reason: %s<br>`, then a new line `Alert: {kind}` with the alert's key (for example `24h-unknown`). The `operator.transfer.*` and `operator.lapse.*` strings fill Reason. The expiry alert is separate, with its own subject and body, sent once per registration 60 days before it expires (or once, with the Expired lines, if it has already passed).
- **CLI.** `carlos domains transfer <name> --auth-code <code|->` with the buy contact flags, `--yes` and `--no-wait`. A run prints, for example:

  ```
  example.org: £12 GBP to move it here, adding one year to its expiry
  it keeps the nameservers it uses today: ns1.example-dns.test, ns2.example-dns.test
  move this domain here, registered to Alex Smith (you@example.com)? [y/N] y
  transfer: p7h2k
  checkout: https://checkout.example/p7h2k
  transfer: awaiting_payment
  transfer: authorised (sending)
  transfer: transfer_pending (waiting)
  waiting for the domain’s current registrar to let it go, which can take up to five days. approve the transfer there to finish sooner. you can stop waiting: the move carries on, and carlos domains list --all shows it
  transfer: done (done)
  example.org is registered here now. its DNS and email didn’t change
  ```

  The states and stages in brackets (`authorised`, `transfer_pending`, `waiting` and so on) are runtime values, not reviewed. A failed run ends with a `cli.transfer.failed*` line as its error, built from a `cli.transferReason.*` line.

## Notes from the build

Questions for the pass. They do not prescribe an answer. Notes 1 to 7 come from the code and plan reviews.

1. **“Paid” while only held.** The first step is `StepPaid` (“Paid”) and the sending lede opens “Payment received, thanks.” From the sending stage until the current registrar accepts, the card is only held, not charged; if acceptance is never confirmed it stays only held. Plan 1's approved purchase card also says “Payment received”, where the charge is likewise taken later.
2. **“5 days” and “up to five days”.** The form's tile says `Takes` / `5 days` / “at most, sooner if you approve it”; the card, the CLI and the docs say “up to five days”. The slow stage appears five days after the send with no answer and says “This is taking longer than usual”, so “at most” is not always true. The facts need: up to five days, can be approved sooner, and an unconfirmed transfer stays open.
3. **Other domains.** `browser.move.Note` says “to keep it with your other domains”, which assumes the account has others here; a first domain can be moved too.
4. **The Waiting card is wordy.** The waiting stage shows `WaitingLede` (three sentences) and `WaitingNote` (three more), and the DNS-and-email reassurance repeats on most stages.
5. **Past expiry.** `operator.expiry.ExpiredBody` says “Renew it at the registrar now, while it can still be renewed”. Whether it can still be renewed depends on the registry's grace period, which the alert does not know.
6. **CLI expired.** `cli.transfer.expired` says “checkout was not completed”. A transfer also ends expired when the card hold was cancelled or lapsed before the request was sent, after checkout was completed. “nothing was charged and nothing was sent” is always true.
7. **Doubled status words.** `cli.transfer.stateStage` prints “transfer: {state} ({stage})”. For an ended transfer the stage is the state, so it prints “transfer: failed (failed)” or “transfer: done (done)”. Also, `cli.transfer.id` and `cli.transfer.state` share the prefix “transfer: ”, so the ID line and the state lines look alike. The format is reviewed; the values are not.
8. **Whose domain.** `browser.transferForm.RegisteredNote` is “The domain is legally theirs.” Plan 2a's pass replaced the same line on the buy page with approved “The domain will be registered to you.” (`browser.buy.RegisteredNote`) because “theirs” was ambiguous. The transfer form sits under the same “Registered to” heading with the same contact picker.
9. **Kit drift.** The kit's refusals name the domain (“example.org is locked at its current registrar. Unlock it there, then check again.”), the build's say “This domain …” and “then try again”. The kit's failure reasons are different sentences (“The current registrar didn’t accept the transfer code. Get a new code there and try again.”, “The current registrar refused the transfer. Ask them why, then try again.”); the build's are `browser.transferReason.*`. The kit's records note ends “Add these records there.”; the build's says “at its DNS host”. Choose freely; say so in why.
10. **Try again or Check again.** The refused page's button is “Check again”, while most refusal lines end “then try again”. `dnssec` and `not_registered` get no button but `dnssec` still says “then try again”.
11. **Mixed audience.** The `browser.transferRefusal.*` lines are sentence case with full stops, and are also the API error the CLI prints. `door.transfer.unavailable` is lower case (door style) but also shows in the browser banner on the refused page. `door.point.dnsElsewhere` is lower case, as the point door's other refusals, and shows as a browser flash when someone points a moved-in domain.
12. **One nameserver.** `browser.transferForm.Nameservers` (“It keeps the nameservers it uses today:”) and `cli.transfer.nameservers` read oddly when the domain has one nameserver. Code joins the names with “, ” and `And` before the last, then a full stop.
13. **Renew elsewhere.** `browser.transferRefusal.expired` ends “Renew it at its current registrar first.” Nothing renews domains here; this asks the customer to renew at the other registrar. Is that clear?
14. **“Registered here” while the charge is taken.** In the arrived stage the fourth step, “Registered here”, is the active (spinning) one while the charge is taken, so the domain's status line reads “Registered here” although the move has not finished.
15. **Curly apostrophes in the CLI.** The new `cli.transfer.*` and `cli.transferReason.*` lines use ’ (“domain’s”, “didn’t”, “don’t”, also in the help block). Older CLI lines in the same command family avoid contractions (approved `unpaid`: “did not go through. we will contact you”). Pick one for this set.
16. **“Bought here” for a moved-in domain.** The spec (§12.3) says a completed transfer's card reads “Bought here”. It sits beside “DNS hosted elsewhere”. Keep, or flag a better pair.
17. **Money back.** `browser.transferForm.MoneyBack` and `docs.cli.transfer` say “you get your money back”. Usually nothing is taken (the hold is released); only a failure after the charge gets a refund.
18. **Emails without the domain.** The owner email bodies do not name the domain; only the subject does.
19. **Operator subject.** Transfer alerts reuse approved “Domain purchase needs attention” as the subject; the Reason line says it is a transfer.

## Strings

### Transfer form

Source: `internal/console/domaintransfer_copy.go`, `transferFormCopy`; drawn by `account_domain_transfer.html` and `accountdomaintransfer.go`. Kit `transfer-form.html`, first state, unless noted.

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.transferForm.Title` | Page title and heading of the form and of the refused page | transfer-form.html (all states) | {domain} | Move {domain} to Carloku |
| `browser.transferForm.Lede` | Lede under the heading (not on the refused page) | transfer-form.html | none | Your DNS and email don’t change. Only the registration moves. |
| `browser.transferForm.Summary` | Hidden label of the tiles row, read by screen readers | not drawn | none | The move |
| `browser.transferForm.TilePrice` | Tile label; value is the transfer price | transfer-form.html | none | Price |
| `browser.transferForm.PriceDetail` | Detail under the price | transfer-form.html | none | adds one year to its expiry |
| `browser.transferForm.TileTakes` | Tile label (see note 2) | transfer-form.html | none | Takes |
| `browser.transferForm.TakesValue` | Tile value (see note 2) | transfer-form.html | none | 5 days |
| `browser.transferForm.TakesDetail` | Detail under it (see note 2) | transfer-form.html | none | at most, sooner if you approve it |
| `browser.transferForm.Nameservers` | Line before the nameserver names (see note 12) | transfer-form.html | none; names follow | It keeps the nameservers it uses today: |
| `browser.transferForm.And` | Joins the last two names in that line | transfer-form.html | none | &#32;and&#32; |
| `browser.transferForm.BeforeTitle` | Heading above the list | transfer-form.html | none | Before you start |
| `browser.transferForm.BeforeNote` | Line above the list | transfer-form.html | {domain} | At the registrar where {domain} is now: |
| `browser.transferForm.Unlock` | First list item | transfer-form.html | none | Unlock the domain. |
| `browser.transferForm.GetCode` | Second list item | transfer-form.html | none | Get its transfer code. It may be called an auth code. |
| `browser.transferForm.AuthCode` | Field label | transfer-form.html | none | Transfer code |
| `browser.transferForm.RegisteredNote` | Note under the approved “Registered to” heading (see note 8) | transfer-form.html | none | The domain is legally theirs. |
| `browser.transferForm.Back` | Secondary button on the form and the refused page | transfer-form.html (all states) | none | Back |
| `browser.transferForm.CheckAgain` | Button on the refused page when asking again could help (see note 10) | transfer-form.html (second state) | none | Check again |
| `browser.transferForm.MoneyBack` | Small line under the buttons (see note 17) | transfer-form.html | none | If the move doesn’t go through, you get your money back. |

### Refused before payment

Source: `domainTransferCopy` and `domainTransferNotNow` in `domaintransfer_copy.go`. Each is the banner on the refused page (kit `transfer-form.html`, second and third states) and the API error `carlos domains transfer` prints (see note 11). `authCode` instead shows as a banner over the redrawn form when the code is missing.

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.transferRefusal.authCode` | The form was sent without a transfer code | not drawn | none | Enter the transfer code from the domain’s current registrar. |
| `browser.transferRefusal.notOffered` | The domain's ending is not offered for transfers; no Check again | not drawn | none | Moving domains with this ending isn’t offered yet. |
| `browser.transferRefusal.dnssec` | The domain is DNSSEC-signed; no Check again | transfer-form.html (third state) | none | This domain uses DNSSEC, which can’t be moved here yet. Turn DNSSEC off where its DNS is hosted, wait a day, then try again. |
| `browser.transferRefusal.dnsUnread` | Public DNS could not be read just now | not drawn | none | We couldn’t check this domain’s DNS just now. Try again in a minute. |
| `browser.transferRefusal.nameservers` | The domain's nameservers could not be read | not drawn | none | We couldn’t read this domain’s nameservers. Check that it’s registered and its DNS works, then try again. |
| `browser.transferRefusal.locked` | The registrar's check says it is locked | transfer-form.html (second state) | none | This domain is locked at its current registrar. Unlock it there, then try again. |
| `browser.transferRefusal.recent` | Registered or moved in the last 60 days | not drawn | none | This domain was registered or moved in the last 60 days, so it can’t move yet. Try again once 60 days have passed. |
| `browser.transferRefusal.expired` | Expired past the point it can move (see note 13) | not drawn | none | This domain expired too long ago to move. Renew it at its current registrar first. |
| `browser.transferRefusal.notRegistered` | Nobody has registered it; no Check again | not drawn | none | This domain isn’t registered, so there’s nothing to move. You can buy it instead. |
| `browser.transferRefusal.notNow` | The check says no, with no reason given | not drawn | none | This domain can’t be moved right now. |
| `door.transfer.unavailable` | Transfers are switched off or not set up on this console; also the browser banner (see note 11) | not drawn | none | moving domains here is unavailable right now |

### Transfer card

Source: `transferCardCopy` in `domaintransfer_copy.go`; drawn by `domain_buy.html` (`transfer_card`) and `appdomainbuy.go` (`transferCard`). `{domain}` is the domain, `{amount}` the price as charged (for example £12), `{date}` the new expiry (for example 2 Dec 2027), `{n}` a whole number of days (2 or more).

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.transferCard.Heading` | Page title and heading above the card | transfer-card.html | none | Move to Carloku |
| `browser.transferCard.StepPaid` | Step 1 (see note 1) | transfer-card.html | none | Paid |
| `browser.transferCard.StepSending` | Step 2 while the request is being sent; also the status line | transfer-card.html (state 1) | none | Sending the transfer |
| `browser.transferCard.StepSent` | Step 2 once sent, followed by its day | transfer-card.html (states 2, 3) | none | Sent |
| `browser.transferCard.StepWaiting` | Step 3; also the status line while waiting | transfer-card.html | none | Waiting for the current registrar |
| `browser.transferCard.StepRegistered` | Step 4; also the status line in the arrived stage (see note 14) | transfer-card.html | none | Registered here |
| `browser.transferCard.SentToday` | Day after “Sent” | transfer-card.html (state 2) | none | today |
| `browser.transferCard.SentYesterday` | Same | not drawn | none | yesterday |
| `browser.transferCard.SentDaysAgo` | Same | transfer-card.html (state 3) | {n} | {n} days ago |
| `browser.transferCard.StatusAwaiting` | Status line while Checkout is open | not drawn | none | Waiting for payment |
| `browser.transferCard.StatusReleasing` | Status line while the hold is released after a refusal or failure | not drawn | none | Releasing your card hold |
| `browser.transferCard.StatusRefunding` | Status line while a refund is under way | not drawn | none | Refunding your payment |
| `browser.transferCard.AwaitingTitle` | Card title while Checkout is open | not drawn | none | Almost there |
| `browser.transferCard.AwaitingLede` | Its lede | not drawn | {domain} | Finish paying to move {domain} here. Your checkout stays open for an hour. |
| `browser.transferCard.MovingTitle` | Card title while it moves (sending, waiting, slow, arrived) | transfer-card.html (states 1 to 3) | {domain} | Moving {domain} |
| `browser.transferCard.SendingLede` | Lede while sending (see note 1) | transfer-card.html (state 1) | {domain} | Payment received, thanks. We’re sending the transfer to {domain}’s current registrar. Your DNS and email keep working. |
| `browser.transferCard.WaitingLede` | Lede while waiting (see notes 2, 4) | transfer-card.html (state 2) | {domain} | Waiting for {domain}’s current registrar to let it go. This takes up to five days. You can approve it there to finish sooner. |
| `browser.transferCard.WaitingNote` | Note under the steps while waiting (see note 4) | transfer-card.html (state 2) | none | To approve it, look for an email from the current registrar, or the transfers section of your account there. Your DNS and email keep working the whole time, and you can leave this page. |
| `browser.transferCard.SlowLede` | Lede five days after the send with no answer (see note 2) | transfer-card.html (state 3) | {domain} | Still waiting for {domain}’s current registrar. This is taking longer than usual. We keep checking, and this page changes when there’s an answer. |
| `browser.transferCard.SlowNote` | Note in the slow stage | transfer-card.html (state 3) | none | You can still approve it at the current registrar. Your DNS and email keep working the whole time. |
| `browser.transferCard.ArrivedLede` | Lede when the domain has arrived and the charge is being taken | not drawn | {domain} | {domain} has arrived. We’re taking the payment now, and this page changes when it’s done. Its DNS and email didn’t change. |
| `browser.transferCard.DoneTitle` | Card title when done; also the screen-reader status | transfer-card.html (state 4) | {domain} | {domain} is registered here |
| `browser.transferCard.DoneLede` | Its lede when the new expiry is known | transfer-card.html (state 4) | {date} | It now expires on {date}, a year later than before. Its DNS and email didn’t change. |
| `browser.transferCard.DoneLedeNoDate` | Its lede when the new expiry is not known | not drawn | none | A year was added to its registration. Its DNS and email didn’t change. |
| `browser.transferCard.SeeDomain` | Primary button when done or unpaid | transfer-card.html (state 4) | {domain} | See {domain} |
| `browser.transferCard.Ownership` | Small line at the foot of the done card; same words as approved `cardOwnership` | transfer-card.html (state 4) | none | It’s registered in your name, so it’s yours to keep or take elsewhere. |
| `browser.transferCard.FailedTitle` | Card title of every failure (releasing, refunding, failed) | transfer-card.html (states 5, 6) | {domain} | {domain} didn’t move |
| `browser.transferCard.ChipFailed` | First chip on a failure | not drawn (the kit shows only the money chip) | none | Didn’t move |
| `browser.transferCard.ChipNotCharged` | Money chip when nothing was taken; also on the expired card | transfer-card.html (state 5) | none | Not charged |
| `browser.transferCard.ChipRefunding` | Money chip while a refund is under way | not drawn | none | Refunding |
| `browser.transferCard.ChipRefunded` | Money chip once refunded | transfer-card.html (state 6) | none | Refunded |
| `browser.transferCard.ReleasingNote` | Note while the hold is being released | not drawn | none | Nothing was charged. We’re releasing the hold on your card. The domain stays where it was, and its DNS and email didn’t change. |
| `browser.transferCard.NotChargedNote` | Note on a failure with nothing taken | transfer-card.html (state 5) | none | The hold on your card has been released. The domain stays where it was, and its DNS and email didn’t change. |
| `browser.transferCard.RefundingNote` | Note while a refund is under way | not drawn | {amount} | We’re refunding the {amount} to your card. The domain stays where it was, and its DNS and email didn’t change. |
| `browser.transferCard.RefundedNote` | Note once refunded to the card | transfer-card.html (state 6) | {amount} | We refunded the {amount} to your card. It can take a few days to show. The domain stays where it was, and its DNS and email didn’t change. |
| `browser.transferCard.RefundedOutsideNote` | Note once an operator refunded it another way | not drawn | {amount} | We refunded the {amount} in full. The domain stays where it was, and its DNS and email didn’t change. |
| `browser.transferCard.TryAgain` | Primary button on a failure and on the expired card; opens the form | transfer-card.html (states 5, 6) | none | Try again |
| `browser.transferCard.ExpiredTitle` | Card title when it ended before anything was sent | not drawn | none | The move didn’t start |
| `browser.transferCard.ExpiredLede` | Its lede | not drawn | {domain} | Nothing was charged and nothing was sent. If you still want to move {domain}, start again. |
| `browser.transferCard.UnpaidTitle` | Card title when the domain arrived but the charge failed | not drawn | {domain} | {domain} has moved, but the payment didn’t go through |
| `browser.transferCard.UnpaidLede` | Its lede | not drawn | none | Its registration is here now, and its DNS and email didn’t change. We’ll be in touch about paying for it. |
| `browser.transferCard.PollError` | Line on the card when a status check fails | not drawn | none | We can’t check on the move just now. It carries on regardless, so try refreshing in a minute. |

### Why it didn't move (card)

Source: `transferFailureReason` in `domaintransfer_copy.go`. The lede on a failed, releasing or refunding card (kit `transfer-card.html`, states 5 and 6, see note 9), and the first sentence of `email.owner.transfer.failed*`.

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.transferReason.authCode` | The code was refused | transfer-card.html (state 5, kit wording differs) | none | The transfer code was wrong or out of date. |
| `browser.transferReason.rejected` | The current registrar refused it | transfer-card.html (state 6, kit wording differs) | none | The current registrar turned the transfer down. |
| `browser.transferReason.timeout` | No answer in time | not drawn | none | The current registrar didn’t answer in time. |
| `browser.transferReason.locked` | Still locked | not drawn | none | The domain was still locked at its current registrar. |
| `browser.transferReason.recent` | Within 60 days | not drawn | none | The domain was registered or moved in the last 60 days. |
| `browser.transferReason.expired` | Expired too long ago | not drawn | none | The domain had expired too long ago to move. |
| `browser.transferReason.notRegistered` | Not registered | not drawn | none | The domain isn’t registered. |
| `browser.transferReason.other` | Any other or no reason | not drawn | none | The transfer didn’t go through. |

### A domain registered elsewhere, and one moving

Source: `domainMoveCopy` in `internal/console/accountdomains_copy.go`. Owners only, except `Moving`.

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.move.Title` | Section heading at the foot of the domain's page | domain-elsewhere.html | none | Registration |
| `browser.move.Move` | Button in that section; link in the domain's card header on the Domains page | domain-elsewhere.html (both states) | none | Move to Carloku |
| `browser.move.Note` | Line under the section heading (see note 3) | domain-elsewhere.html | none | Move the registration here to keep it with your other domains. Its DNS and email don’t change. |
| `browser.move.Moving` | Chip on the card and the page while a transfer is live (every member) | transfer-card.html (last state) | none | Moving here |
| `browser.move.SeeMove` | Link after the status line, to the transfer card | transfer-card.html (last state) | none | See the move |

### A moved-in domain

Source: `domainDNSElsewhereCopy` in `accountdomains_copy.go`. Kit `domain-bought.html`, the example.org state.

| key | where it appears | kit | placeholders | current draft |
|---|---|---|---|---|
| `browser.dnsElsewhere.Chip` | Chip beside “Bought here” on the card and the page (see note 16) | domain-bought.html | none | DNS hosted elsewhere |
| `browser.dnsElsewhere.Line` | Under the approved “DNS” heading when there are no records to list | not drawn | {domain} | {domain}’s DNS is hosted elsewhere, not here. |
| `browser.dnsElsewhere.RecordsNote` | Under the approved “DNS records to set” heading (see note 9) | domain-bought.html | {domain} | {domain}’s DNS is hosted elsewhere, not here. Add these records at its DNS host. Checks run every few minutes. |
| `browser.dnsElsewhere.AddAddress` | Owner's link under Addresses, to the Domains page's “Add a domain you own” | not drawn | none | Add an address |
| `door.point.dnsElsewhere` | Point door's refusal for a moved-in domain: browser flash and CLI `carlos domains point` error (see note 11) | not drawn | none | this domain’s DNS is hosted elsewhere, so it can’t be pointed at an app here. attach its addresses on the app instead |

### Owner email

Source: `transferOwnerCopy` in `domaintransfer_copy.go`; sent by `domaintransfer_notices.go`. `%s` is the domain. The failed body is a `browser.transferReason.*` sentence, a space, then `FailedRefunded` or `FailedNothingTaken` (see note 18).

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `email.owner.transfer.doneSubject` | Subject when it arrived and was paid | %s = domain | %s has moved |
| `email.owner.transfer.doneBody` | Body | none | Your domain’s registration has moved here, with a year added to it. Its DNS and email haven’t changed. |
| `email.owner.transfer.unpaidSubject` | Subject when it arrived but the charge failed | %s = domain | Payment for %s needs attention |
| `email.owner.transfer.unpaidBody` | Body | none | Your domain’s registration has moved here, but the payment didn’t go through. We’ll contact you about paying for it. |
| `email.owner.transfer.failedSubject` | Subject when a sent transfer failed | %s = domain | %s didn’t move |
| `email.owner.transfer.failedRefunded` | Second part of the failed body, when the charge had been taken | none | We’ve refunded your payment in full. The domain stays where it was, and nothing about it has changed. |
| `email.owner.transfer.failedNothingTaken` | Second part of the failed body, when nothing was taken | none | Nothing was charged, and the hold on your card has been released. The domain stays where it was, and nothing about it has changed. |

### Operator alerts

Source: `transferAlertCopy`, `transferAlertReason`, `transferLapseCopy` in `domaintransfer_copy.go`; `domaintransfer_notices.go` (the Alert line); `domaintransfer_start.go` (the cost reason). Each fills Reason in the approved operator body (see “How the strings appear”). Operator only.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `operator.transfer.alertLine` | New last line of every transfer alert body, after the approved Reason line | {kind} = the alert key | Alert: {kind}<br> |
| `operator.transfer.unknown24h` | Reason: outcome unknown a day after the send | none | transfer outcome unknown for a day; check the registrar, then resolve it |
| `operator.transfer.lapse` | Reason: the hold lapses within a day, outcome unknown (fallback for `operator.lapse.*`) | none | transfer outcome unknown and the card authorisation lapses within a day |
| `operator.transfer.unknownWeekly` | Reason: weekly while still unknown | none | transfer outcome still unknown; resolve it once the registrar says |
| `operator.transfer.captureRefused` | Reason: accepted, but the charge was refused or the hold ended | none | transfer accepted but the capture was refused or the hold ended |
| `operator.transfer.captureFailing` | Reason: charging keeps failing while the hold lasts | none | capture of an accepted transfer keeps failing while the hold is in place; check the payment provider |
| `operator.transfer.refundRefused` | Reason: the provider refuses the refund | none | the payment provider refuses the refund of a failed transfer; retried with backoff. Once refunded another way, resolve it as refunded_outside |
| `operator.transfer.refundMismatch` | Reason: a refund for less than the charge | none | a refund of a failed transfer succeeded for less than the capture; refund the rest by hand |
| `operator.transfer.paymentWrong` | Reason: the hold is not for this purchase's amount, currency or payment | none | a transfer's authorisation is not for its amount, currency or payment; check the payment provider |
| `operator.transfer.unpaid` | Reason: arrived with nothing charged | none | transfer completed but nothing was captured: recorded unpaid |
| `operator.transfer.refundFailed` | Reason: one refund attempt failed | {n} = attempt number | transfer failed and refund attempt {n} failed; a new attempt is under way |
| `operator.lapse.notSent` | Lapse reason when the request was not sent yet | none | transfer not sent yet and the card authorisation lapses within a day |
| `operator.lapse.unknown` | Lapse reason when the outcome is unknown | none | transfer outcome unknown and the card authorisation lapses within a day |
| `operator.lapse.pending` | Lapse reason when accepted but not charged | none | transfer accepted but not captured, and the card authorisation lapses within a day |
| `operator.lapse.completed` | Lapse reason when completed but not charged | none | transfer completed but not captured, and the card authorisation lapses within a day |
| `operator.lapse.failed` | Lapse reason when failed and the hold not released yet | none | transfer failed and the card authorisation, not yet released, lapses within a day |
| `operator.reason.transferCost` | Reason when the registrar's transfer cost is above the catalog's ceiling (the customer sees an approved refusal) | none | registrar transfer cost above ceiling |

### Expiry alert

Source: `domainExpiryCopy` in `internal/console/domainexpiry_copy.go`; sent by `domainexpiry.go`. Operator only. Dates read like 2 December 2027. The account is its short ID, or `#` and its number if it cannot be read.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `operator.expiry.Subject` | Subject, 60 days or less before expiry | %s = domain, %s = date | Domain %s expires on %s |
| `operator.expiry.Body` | Body | %s = domain, %s = account, %s = date | Domain: %s<br>Account: %s<br>Expires: %s<br><br>Nothing renews domains yet. Renew it at the registrar before that date, or the account loses it.<br> |
| `operator.expiry.ExpiredSubject` | Subject once the date has passed | %s = domain, %s = date | Domain %s expired on %s |
| `operator.expiry.ExpiredBody` | Body (see note 5) | %s = domain, %s = account, %s = date | Domain: %s<br>Account: %s<br>Expired: %s<br><br>Nothing renews domains yet. Renew it at the registrar now, while it can still be renewed, or the account loses it.<br> |

### Operator resolve door

Source: `transferResolveCopy` in `internal/console/domaintransfer_resolve.go`. JSON errors of the operator's resolve door; the operator reads them from the response.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `operator.resolve.outcome` | The outcome sent is not one of the three | none | outcome must be "failed", "completed" or "refunded_outside" |
| `operator.resolve.notUnknown` | The transfer is not live with an unknown outcome | none | only a live transfer whose outcome is unknown can be resolved |
| `operator.resolve.notRefused` | refunded_outside asked for too early | none | only a failed transfer whose refund the payment provider has refused at least three times can be resolved as refunded_outside |
| `operator.resolve.notOurs` | completed asked for, but the registrar does not show the domain | none | the registrar does not show this domain in our account, so it cannot be resolved as completed |
| `operator.resolve.registrar` | The registrar could not be read | none | could not read the domain at the registrar; try again |
| `operator.resolve.busy` | The resolution could not be recorded | none | could not record the resolution; try again |

### CLI: `carlos domains transfer`

Source: `domainsTransferCopy` in `domains_buy_copy.go`; used by `domains_transfer_cli.go`. See note 15 on apostrophes.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `cli.transfer.authCodeFlag` | Help for `--auth-code` | none | the transfer code from the domain’s current registrar, or - to read it from stdin |
| `cli.transfer.yesFlag` | Help for `--yes` | none | confirm the transfer without prompting |
| `cli.transfer.codePrompt` | Prompt on a terminal with `--auth-code -`; keep the trailing space | none | transfer code:&#32; |
| `cli.transfer.codeEmpty` | Refusal when stdin gave no code | none | --auth-code - read no transfer code from stdin |
| `cli.transfer.quote` | First output line | %s = domain, %s = price, %s = currency code | %s: %s %s to move it here, adding one year to its expiry<br> |
| `cli.transfer.nameservers` | Second line (see note 12) | %s = names, comma separated | it keeps the nameservers it uses today: %s<br> |
| `cli.transfer.confirm` | Prompt with new contact details; keep `[y/N]` and the trailing space | none | move this domain here? [y/N]&#32; |
| `cli.transfer.confirmContact` | Prompt with a saved contact | %s = “First Last (email)” | move this domain here, registered to %s? [y/N]&#32; |
| `cli.transfer.confirmChanged` | Prompt when the price changed between the check and the start | none | move this domain at the new price? [y/N]&#32; |
| `cli.transfer.confirmNonTTY` | Refusal without `--yes` when stdin is not a terminal | none | use --yes to confirm the transfer when stdin is not a terminal |
| `cli.transfer.cancelled` | Printed when the prompt is declined | none | transfer cancelled |
| `cli.transfer.id` | The purchase's ID, after confirming (see note 7) | %s = ID | transfer: %s<br> |
| `cli.transfer.state` | A state line with no stage (see note 7) | %s = state | transfer: %s<br> |
| `cli.transfer.stateStage` | A state line with its stage (see note 7) | %s = state, %s = stage | transfer: %s (%s)<br> |
| `cli.transfer.waitingNote` | Printed once when the wait begins | none | waiting for the domain’s current registrar to let it go, which can take up to five days. approve the transfer there to finish sooner. you can stop waiting: the move carries on, and carlos domains list --all shows it |
| `cli.transfer.done` | Last line when done | %s = domain | %s is registered here now. its DNS and email didn’t change |
| `cli.transfer.failed` | Error when it failed and the console does not say what happened to the money | %s = reason | transfer failed: %s. the domain stays where it was, and the hold on your card was released or your payment refunded in full |
| `cli.transfer.failedNotCharged` | Error when it failed with nothing taken | %s = reason | transfer failed: %s. the hold on your card has been released. the domain stays where it was, and its DNS and email didn’t change |
| `cli.transfer.failedRefunded` | Error when it failed and was refunded to the card | %s = reason, %s = amount | transfer failed: %s. we refunded the %s to your card. it can take a few days to show. the domain stays where it was, and its DNS and email didn’t change |
| `cli.transfer.failedRefundedOutside` | Error when it failed and an operator refunded it another way | %s = reason, %s = amount | transfer failed: %s. we refunded the %s in full. the domain stays where it was, and its DNS and email didn’t change |
| `cli.transfer.expired` | Error when it ended before anything was sent (see note 6) | none | checkout was not completed. nothing was charged and nothing was sent |
| `cli.transfer.unpaid` | Error when it arrived but the charge failed | none | the domain has moved here, but the payment did not go through. we will contact you about paying |
| `cli.transfer.redacted` | Put in place of the code if a refusal ever repeats it | none | [transfer code] |

### CLI: why it didn't move

Source: `domainsTransferFailureReason` in `domains_buy_copy.go`. Fills the first `%s` of the `cli.transfer.failed*` lines.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `cli.transferReason.authCode` | The code was refused | none | the transfer code was wrong or out of date |
| `cli.transferReason.rejected` | The current registrar refused it | none | the current registrar turned the transfer down |
| `cli.transferReason.timeout` | No answer in time | none | the current registrar didn’t answer in time |
| `cli.transferReason.locked` | Still locked | none | the domain was still locked at its current registrar |
| `cli.transferReason.recent` | Within 60 days | none | the domain was registered or moved in the last 60 days |
| `cli.transferReason.expired` | Expired too long ago | none | the domain had expired too long ago to move |
| `cli.transferReason.notRegistered` | Not registered | none | the domain isn’t registered |
| `cli.transferReason.other` | Any other or no reason | none | the transfer didn’t go through |

### CLI help and usage

Sources: `domains_buy_copy.go` (`domainsTransferHelp`, `domainsTransferUsage`) and `domains_cli.go` (`domainsUsage`, first line only). Indentation is 2 spaces before a verb and 18 before its description; keep it. Blocks are exact, including the final line break.

`cli.usage.domains`: first line of `carlos domains` help; only the verb list changed (transfer added after buy).

```
usage: carlos domains <check|buy|transfer|attach|verify|detach|list|point|contacts|paths|placements> [flags]
```

`cli.help.transfer`: printed in `carlos domains` help straight after the approved buy entries and before the existing attach entry (see merge point 6).

```
  transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
                  move a domain registered elsewhere here. it keeps the
                  nameservers it uses today, so its DNS and email don’t
                  change. --auth-code - reads the transfer code from stdin.
                  waits until the move is done or fails, which can take up
                  to five days. owners only
```

`cli.usage.transfer`: printed by `carlos domains transfer -h` and on a usage error.

```
usage: carlos domains transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]
```

### Docs

`docs/site/cli.md`, “carlos domains”: the example block gains `carlos domains transfer shop.example --auth-code -` (a command, not reviewed), and one paragraph sits after the contacts paragraph and before the `list --all` paragraph. The `<!-- COPY: … -->` marker above it is removed when the result is applied.

`docs/site/domains-buying.md` (operator setup): one paragraph after the catalog paragraph that ends “automatic renewal is outside this buy-only plan.” This page keeps straight apostrophes.

| key | where it appears | placeholders | current draft |
|---|---|---|---|
| `docs.cli.transfer` | `cli.md`, new paragraph (see note 17) | none | `transfer` moves a domain registered elsewhere here. Unlock it at its current registrar and get its transfer code first. The domain keeps the nameservers it uses today, so its DNS and email don’t change, and `transfer` shows them with the price before you confirm. Pass the code with `--auth-code`, or `--auth-code -` to type it or pipe it in on one line of stdin, which keeps it out of your shell history. The code is never printed. After you pay, `transfer` waits until the move is done or fails, which can take up to five days. You can stop waiting: the move carries on, and `carlos domains list --all` shows it. If it doesn’t go through, you get your money back. It takes the same contact flags as `buy`. |
| `docs.buying.transferable` | `domains-buying.md`, new paragraph | none | Set `"transferable": true` on a TLD to let customers move domains under it in from another registrar. Mark only TLDs where a transfer adds one year to the existing expiry, as `com` and `net` do. Some country-code TLDs keep or restart the expiry instead, so the year the customer pays for would not be added; leave those unmarked. A TLD without the flag refuses transfers. The optional `transfer` map sets the one-year transfer price per currency, in the same format as `renew`; a currency missing from it uses the `renew` price. The `max_cost` ceiling applies to the registrar's transfer cost as it does to purchases. The console never computes a transferred domain's expiry: it records the date the registrar reports when the transfer completes. |

## Merge points with approved or existing text

These drafts sit next to strings that are already approved (Plans 1 and 2a) or already shipped. Review the new text so the pair reads as one; flag any change you think the approved neighbour needs rather than rewriting it here.

1. **Form buttons and headings.** The form reuses approved `browser.buy.Pay` (“Continue to payment”), `browser.domains.RegisteredTo` (“Registered to”), `browser.domains.PageEyebrow` (“Domains · {account}”) and the contact picker (`FindContact` “Find a contact”, `AddContact` “Add a new contact”, `SavedForNext` “Saved for future purchases.”, the contact field labels). `browser.transferForm.RegisteredNote` sits where approved `browser.buy.RegisteredNote` (“The domain will be registered to you.”) sits on the buy page (note 8).
2. **Refusals shared with buying.** The refused page can also show approved buy-door lines: `premium`, `rate`, `currency`, `contactError`, `priceChanged`, `billingSetup`, `DailyCap` and the neutral claim refusal (already registered here, or another account holds the name). They should read as one set with `browser.transferRefusal.*`.
3. **Card neighbours.** The awaiting card shows approved `continuePayment` (“Continue to payment”); every card shows approved `back` (“Back to domains”). `SendingLede` opens as approved `progressLede` does (“Payment received, thanks.”). `browser.transferCard.Ownership` is approved `cardOwnership` with curly apostrophes.
4. **CLI flags and lines shared with buy.** `transfer` reuses approved `--account`, `--account-id`, `--console`, `--contact-file` and `--no-wait` help (“print the checkout link and return without waiting”), `--contact` help (“saved contact to use when registering the domain; list contacts with carlos domains contacts”), `contactUsed` (“registered to %s”), `contactNonTTY`, `checkout` (“checkout: %s”) and `missingID`. `cli.transfer.expired` and `cli.transfer.unpaid` sit beside buy's approved `expired` (“checkout was not completed. nothing was charged”) and `unpaid` (“the domain is registered but the payment did not go through. we will contact you about paying”).
5. **A moved-in domain's page.** The approved tiles (“Expires”, “Price for another year”), “Addresses”, “DNS”, “DNS records to set” and the record table headers stay. Approved `MoveHint` and `DNSManaged` are not shown on a moved-in domain. On a domain registered elsewhere, approved `RecordsNote` (“Add these where {domain} is registered. Checks run every few minutes.”) stays; the moved-in note replaces it there.
6. **`carlos domains` help.** `cli.help.transfer` comes after approved `domainsBuyHelp` (the `--app` and `--not-yet` forms) and before the existing attach entry, whose text has an em dash (“— otherwise --route is required”, outside this pass).
7. **Operator body.** The approved subject “Domain purchase needs attention” and body (`Domain`, `Purchase`, `Account`, `Reason` lines) carry the new reasons, then `operator.transfer.alertLine` (note 19). The approved reason “registrar balance” is reused for a transfer refused for the same cause.
8. **cli.md order.** The transfer paragraph comes after the contacts paragraph (approved `docs.cli.contacts`) and before approved `docs.cli.listAll`, which does not mention transfers being listed while they move.

## Answer

Return one Markdown table with columns `key | new text | why` for every key in the tables above, plus the three `cli.usage.*` and `cli.help.*` keys (160 keys in all). Where a string is fine, repeat it as `new text` and write `keep` as `why`. Use the same encoding as the tables. For the three help and usage keys, write `see block` in `new text` and give each new text in a fenced block under `## Help blocks`, keyed by its name, exact to the character.

Then a `## Flags` section: fact conflicts (a string that cannot stay true to the facts above in the place it appears), unclear placeholders, any string you think is missing (for example a separate line for a stage), and any change an approved neighbour needs. If there is nothing, write `None.`

## Excluded (for the record)

Not reviewed in this pass, because they are not text a person reads in normal use, or are unchanged:

1. `domainsTransferCopy` `unreadableCheck` and `unreadableStart` (“domains transfer: unreadable response: %w”): diagnostics for a malformed console answer.
2. Every `log.Printf` line added on this branch (for example “console: domain transfer: account=%s domain=%s reason=already registered here”).
3. Internal errors: `errTransferStopped`, `errTransferNotUnknown`, `errPurchaseUnreadable`, “console: transfer %s: …”, “console: DS lookup: …”, “console: unknown domain purchase kind %q”, “operator alert: %w”, the expiry pass wrappers, `domainreg.ErrNotTransferable` and the catalog loader's “TLD %q: invalid transfer price for %q”.
4. The registrar adapter and billing packages (`internal/registrar/…`, `internal/billing…`): errors and test fixtures.
5. JSON field names, codes and values: `stage`, `money`, `nameservers`, `auth_code`, `"code": "auth_code"`, `price_changed`, `not_charged`, `refunded`, `refunded_outside`, `resolution`, and the alert keys (`24h-unknown`, `lapse` and the rest) that fill `{kind}`.
6. Raw runtime values the CLI prints: purchase states and card stages.
7. The audit record “purchase %s domain %s outcome %s note %q” (audit log).
8. `parity/parity.tsv` and `parity/cli.tsv` notes, the generated `docs/parity.md`, and `testdata/clireg-golden.jsonl`.
9. Spec, plan and review files under `docs/superpowers/`.
10. Code comments, CSS comments in `console_chrome.html` and `domain_buy.html`, the kit's “Mockup: …” annotations, and the kit's example data (domain, contacts, prices, nameservers).
11. Approved strings reused unchanged, listed in the merge points.
12. Existing text with em dashes next to new drafts, outside this pass (the attach help).
13. The `domains-buying.md` page's existing prose, which names the operator's registrar and DNS host by design.
