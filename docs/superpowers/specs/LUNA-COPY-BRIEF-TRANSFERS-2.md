You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report into a scratch file.

# Copy pass brief: domain transfers in (transfers 2, final-review fixes)

Eight new strings from the final review's fix wave on the transfers-in branch. Context, who reads what, house rules and the facts that must stay true are those of docs/superpowers/specs/LUNA-COPY-BRIEF-TRANSFERS-1.md (read its sections "Who reads what", "House rules" and "Facts that must stay true"); your earlier verdicts are in docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md, and the approved strings around these are in internal/console/domaintransfer_copy.go and domains_buy_copy.go. Operator alert reasons fill `Reason:` in the approved paging body. Placeholders: `%s` and `%v` are Go formats filled at runtime; keep each, in order. Keep `carlos domains list --all`, `carlos domains attach --app <app> %s` exactly (both commands exist; attach also takes `-app`).

What each is for:
1. `operator.alert.cancel-failing` (operator, alert reason): releasing the card hold after a transfer was refused has failed three sends in a row; the console retries with backoff and repeats this alert daily. The hold lapses on its own about seven days after it was placed.
   Draft: releasing the card hold of a transfer keeps failing; retried with backoff. check the payment provider before the hold lapses
2. `operator.alert.refund-failing` (operator, alert reason): the refund of a captured, failed transfer has failed three sends (not refused; errors or no answer); retried with backoff; daily.
   Draft: the refund of a failed transfer keeps failing to send; retried with backoff. check the payment provider
3. `operator.alert.notice-dropped` (operator, alert reason; %s is the email's kind: done, unpaid or failed): the owner email for a transfer that ended could not reach every owner (an address refused or blocked, no email sender configured, or the account deleted), so the console stopped trying those owners; sent once.
   Draft: the owner email %s for this transfer could not reach every owner (blocked, no email sender, or the account is gone) and was given up; tell them another way
4. `browser.card.StaleNote` (customer, transfer card, shown in place of the live steps' updating when the page stops polling: repeated errors or a lapsed session): the move itself is unaffected.
   Draft: This page has stopped updating. The move carries on.
5. `browser.card.Reload` (customer, link text beside StaleNote; reloads the page).
   Draft: Reload the page
6. `cli.pollGaveUp` (customer, CLI; %v is the last failure, e.g. a connection error): `carlos domains transfer` waits for the move; after about 30 minutes of failed status checks it stops waiting with this line; the move continues.
   Draft: can’t reach the console to check on the move (%v). the move carries on. check on it with carlos domains list --all
7. `cli.account.moving` (customer, CLI, `carlos domains list --all` line for a domain whose transfer is live; %s is the transfer's state word, e.g. waiting):
   Draft: moving here: %s
8. `cli.account.dnsElsewhere` (customer, CLI, the hint under a domain that came in by transfer, whose DNS stays where it was; there is nothing to point, but its addresses can be attached to an app; %s is the domain):
   Draft: its DNS is hosted elsewhere, so there is nothing to point. attach its addresses to an app with: carlos domains attach --app <app> %s

Answer with a key | new text | why table for all eight (new text = the draft when you keep it), then a Flags section for anything that needs the controller. Do not edit files.
