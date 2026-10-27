# Luna copy result: checkout, team plans and the billing page (plans 6b)

Model gpt-5.6-luna via codex, reasoning medium, run 2026-10-27 against docs/superpowers/specs/LUNA-COPY-BRIEF-PLANS-6B.md. Unedited below. Applied verbatim; the flagged strings go to Paul's copy review.

| key | new | why |
|---|---|---|
| `change.done` | Done. Your new limits apply now. | Kept. |
| `change.pending` | Your card didn't go through, so nothing changed. Pay from Payment and invoices to finish. | Kept. |
| `change.declined` | Your card was declined, so nothing changed. | Kept. |
| `change.uncertain` | We couldn't confirm this payment yet. Check again in a few minutes. | Works whether this was a change or a new purchase. |
| `change.failed` | We couldn't make that change. Try again in a minute. | Kept. |
| `change.retry` | Your plan just renewed. Try again in a minute. | Kept. |
| `change.clock` | We can't make that change right now. Try again in a few minutes. | Kept. |
| `confirm.title` | Pay for this change? | Kept. |
| `confirm.line` | You'll pay about %s now for the rest of the year, plus any tax. | Kept. |
| `change.no_estimate` | Stripe charges the difference for the rest of the year. | Kept. |
| `confirm.button` | Pay now | Kept. |
| `change.outstanding` | Another change is still being confirmed or paid for. Finish or wait for it first. | Kept. |
| `change.none` | That's already your plan. | Kept. |
| `change.book` | This change isn't available at your current prices. An operator can make it at renewal. | More direct wording. |
| `change.near_renewal` | Your plan renews within a day. Try again after it renews. The pack will then be a normal purchase. | Replaces the semicolon with two sentences. |
| `renewal.stopped` | Renewal stopped. Your plan ends on %s. | Kept. |
| `renewal.resumed` | Renewal is back on. | Kept. |
| `portal.none` | This account hasn't bought anything yet. | Kept. |
| `portal.failed` | We couldn't open Payment and invoices. Try again in a minute. | Kept. |
| `seats.invite_line` | When %s joins, the account pays about %s now for the rest of the year, plus any tax. | Kept. |
| `seats.join_wait_title` | Not yet | Kept. |
| `seats.join_wait` | This account can't add you yet because its payment didn't go through. Its owners can see this on their billing page. Try the link again later. | Kept. |
| `seats.join_consent` | This invitation doesn't cover a new paid seat. Ask an owner to invite you again. | Kept. |
| `seats.join_busy` | This account can't add you right now. Try the link again in a minute. | Covers both known busy cases. |
| `seats.join_uncertain` | We couldn't confirm the account's payment for your seat. Try the link again in a few minutes. | Kept. |
| `seats.join_near_renewal` | This account renews within a day. Try the link again after it renews. | Kept. |
| `seats.revoke_wait` | This person's payment is still going through. Try again in a minute. | Kept. |
| `checkout.already` | This account already has a paid plan, or a payment is finishing. Check back in a minute. | Kept. |
| `checkout.failed` | We couldn't start the payment. Try again in a minute. | Kept. |
| `checkout.uncertain` | We couldn't confirm the payment yet. Check again in a few minutes. | Avoids naming a button that may not be available. |
| `checkout.done` | You're on %s. | Kept. |
| `checkout.expired` | That payment page has expired. Start again. | Kept. |
| `billing.retiring` | This account is being deleted. | Kept. |
| `delete.renewing` | This account renews on %s. Stop renewal first, then you can delete it. | Kept. |
| `delete.collecting` | A payment for this account is still being collected. Settle it in Payment and invoices first. | Kept. |
| `delete.pending` | A change is still being confirmed or paid for. Finish it first. | Kept. |
| `delete.checkout` | A payment for this account is finishing. Try again in a few minutes. | Kept. |
| `delete.unverified` | We couldn't check every subscription for this account. Try again later, or ask an operator. | Kept. |
| `page.title` | Billing | Kept. |
| `notice.not_ready` | Billing isn't available right now. Try again in a few minutes. | Kept. |
| `notice.retiring` | This account is being deleted, so nothing can be bought or changed. | Kept. |
| `notice.problem` | We're checking this purchase. Your plan hasn't changed yet, and nothing more will be charged. | Kept. |
| `notice.seats_unpaid` | This account has more members than it pays for. Remove members, or ask an operator. | Kept. |
| `notice.unresolved` | We couldn't confirm a recent change, and someone is checking it. Nothing more will be charged. | Kept. |
| `notice.operator_plan` | An operator set this account's plan, so there's nothing to buy here. | Kept. |
| `notice.confirming` | We're confirming a recent change. Nothing more will be charged. | Kept. |
| `notice.settling` | We're confirming your payment. This page shows your new plan once it's done. | Kept. |
| `notice.pending_payment` | A change is waiting for payment. Pay it from Payment and invoices, or it will be dropped after a day. | Makes the consequence explicit. |
| `notice.checkout_open` | Your payment page is still open. | Kept. |
| `notice.collecting` | Your last payment didn't go through. Update your card in Payment and invoices. Your plan stays while we retry. | Kept. |
| `notice.ending` | Your plan ends on %s. After that the account moves to the free plan. | Kept. |
| `notice.seat_drift` | Your next renewal bills %d seats for %d members. | Kept. |
| `notice.owners_only` | Only an owner of this account can change its plan. | Kept. |
| `currency.refused` | We don't sell in %q. Choose usd, eur or gbp. | Kept. |
| `currency.refused_unshown` | We don't sell in that currency. Choose usd, eur or gbp. | Kept. |
| `currency.fixed` | This account pays in %s. To change that, ask an operator. | Kept. |
| `buy.title` | Choose a plan | Kept. |
| `buy.button` | Continue to payment | Kept. |
| `team.price` | %s per member a year, for at least %d members | Kept. |
| `team.members` | %d members, paid for %d | Kept. |
| `renews` | Renews on %s | Kept. |
| `button.confirm` | Confirm now | Kept. |
| `button.continue` | Continue to payment | Kept. |
| `button.start_over` | Start over | Kept. |
| `button.match_seats` | Match seats to members | Kept. |
| `button.portal` | Payment and invoices | Kept. |
| `upgrade.not_owner_title` | Only owners can upgrade | Kept. |
| `upgrade.not_owner` | Only an owner of an account can upgrade it. Create an account of your own to choose a plan. | Kept. |
| `pick.title` | Which account? | Kept. |
| `fact.plan` | Plan: %s | Kept. |
| `fact.packs` | Packs: %s | Kept. |
| `fact.currency` | Pays in %s | Kept. |
| `plan.price` | %s a year | Kept. |
| `pack.price` | %s a year each | Kept. |
| `team.total` | Today that's %s a year. | Kept. |
| `currency.legend` | Currency | Kept. |
| `button.change` | Change | Kept. |
| `button.upgrade` | Upgrade to %s | Kept. |
| `button.stop` | Stop renewal | Kept. |
| `button.resume` | Turn renewal back on | Kept. |
| `page.eyebrow` | Account · %s | Kept. |
| `upgrade.new_account` | Create an account | Kept. |
| `error.title` | Error | Kept. |
| `page.read_failed` | We couldn't read billing. Please try again. | Warmer and more direct. |
| `upgrade.read_failed` | We couldn't read your accounts. Please try again. | Warmer and more direct. |
| `browser.cap.free_account` | You already own a free account, and each person can own one. Upgrade that account to create another, or ask an operator. | Kept. |
| `browser.cap.members` | This plan has room for %d members. Move to a team plan to add more. | Kept. |
| `browser.cap.members_join` | This account is full on its plan. Ask an owner to move it to a team plan. | Kept. |
| `door.op_evidence` | start with -note saying whether it ran, based on the request log in the stripe dashboard | Clearer operator instruction. |
| `door.op_executed_unseen` | the request log says it executed, but the subscription does not show it. fix the subscription in stripe first, then close | Clearer action and lower-case style. |
| `door.seats_still_over` | the account still has more members than paid seats. remove members first | Kept. |
| `door.house_note` | say why with -note | Kept. |
| `cli.usage` | usage: carlos billing problems [-all] \| close -id N -note "..." \| house -account A -on\|-off -note "..." | Kept. |
| `cli.house_on` | account %s is now the house: its checkout is free | Kept. |
| `cli.house_off` | account %s pays like everyone else | Kept. |
| `cli.house_on_off` | say -on or -off, one of them | Kept. |
| `cli.house_account` | say which account with -account | Kept. |
| `cli.house_note_required` | say why this account is the house with -note | Kept. |
| `cli.flag_account` | account to mark or clear | Kept. |
| `cli.flag_on` | make the account a house account | Kept. |
| `cli.flag_off` | clear the house mark | Kept. |
| `cli.flag_house_note` | why. this note is kept in the console log | Kept. |
| `cli.cap.free_account` | you already own a free account, and each person can own one. upgrade that account to create another, or ask an operator | Kept. |
| `cli.cap.members` | this plan has room for %d members. move to a team plan to add more | Kept. |
| `cli.cap.members_join` | this account is full on its plan. ask an owner to move it to a team plan | Kept. |
| `usage.billing` | billing problems, house accounts: problems \| close \| house | Shorter than the current help text. |

## Flags

- `checkout.uncertain`: Confirm whether one neutral message is sufficient, or whether checkout needs separate strings for an unanswered customer create and an existing payment that can use `Confirm now`.
- `confirm.title` and `confirm.button`: Confirm whether the invite page should say `Pay for this change?` and `Pay now`, even though payment happens only when the invited person joins.
- `seats.join_busy`: Confirm whether the neutral wording covers both an account change in flight and an open billing problem at join time.