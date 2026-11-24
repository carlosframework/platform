Reviewed `02a15107`. No files were edited.

| key | new text | why |
|---|---|---|
| `browser.transferForm.Title` | Move {domain} to Carloku | keep |
| `browser.transferForm.Lede` | Your DNS and email don’t change. Only the registration moves. | keep |
| `browser.transferForm.Summary` | The move | keep |
| `browser.transferForm.TilePrice` | Price | keep |
| `browser.transferForm.PriceDetail` | adds one year to its expiry | keep |
| `browser.transferForm.TileTakes` | Time | clearer tile label |
| `browser.transferForm.TakesValue` | Usually 5 days | avoids promising a hard maximum |
| `browser.transferForm.TakesDetail` | Approve it sooner at the current registrar. If the registrar does not answer, it stays open. | states the normal path and the unresolved case |
| `browser.transferForm.Nameservers` | Its current nameservers are: | reads naturally with one or several nameservers |
| `browser.transferForm.And` | &#32;and&#32; | keep |
| `browser.transferForm.BeforeTitle` | Before you start | keep |
| `browser.transferForm.BeforeNote` | At the registrar where {domain} is now: | keep |
| `browser.transferForm.Unlock` | Unlock the domain. | keep |
| `browser.transferForm.GetCode` | Get its transfer code. It may be called an auth code. | keep |
| `browser.transferForm.AuthCode` | Transfer code | keep |
| `browser.transferForm.RegisteredNote` | The domain will be registered to you. | matches the approved buying text |
| `browser.transferForm.Back` | Back | keep |
| `browser.transferForm.CheckAgain` | Check again | keep |
| `browser.transferForm.MoneyBack` | If the move doesn’t go through, a hold is released or your payment is refunded in full. | accurately distinguishes holds from refunds |
| `browser.transferRefusal.authCode` | Enter the transfer code from the domain’s current registrar. | keep |
| `browser.transferRefusal.notOffered` | Transfers for this ending aren’t available yet. | shorter and clearer |
| `browser.transferRefusal.dnssec` | This domain uses DNSSEC, which can’t be moved here yet. Turn DNSSEC off at its DNS host and wait a day before moving it. | removes the unavailable “try again” action |
| `browser.transferRefusal.dnsUnread` | We couldn’t check this domain’s DNS just now. Try again in a minute. | keep |
| `browser.transferRefusal.nameservers` | We couldn’t read this domain’s nameservers. Check that it’s registered and that its DNS works, then check again. | matches the Check again action |
| `browser.transferRefusal.locked` | This domain is locked at its current registrar. Unlock it there, then check again. | matches the Check again action |
| `browser.transferRefusal.recent` | This domain was registered or moved in the last 60 days, so it can’t move yet. Try again once 60 days have passed. | keep |
| `browser.transferRefusal.expired` | This domain expired too long ago to move. Renew it at its current registrar first. | keep |
| `browser.transferRefusal.notRegistered` | This domain isn’t registered, so there’s nothing to move. You can buy it instead. | keep |
| `browser.transferRefusal.notNow` | This domain can’t be moved right now. | keep |
| `door.transfer.unavailable` | moving domains here is unavailable right now | keep |
| `browser.transferCard.Heading` | Move to Carloku | keep |
| `browser.transferCard.StepPaid` | Payment held | “Paid” is false while only an authorisation hold exists |
| `browser.transferCard.StepSending` | Sending the transfer | keep |
| `browser.transferCard.StepSent` | Sent | keep |
| `browser.transferCard.StepWaiting` | Waiting for the current registrar | keep |
| `browser.transferCard.StepRegistered` | Arrived here | avoids claiming the whole move is finished while payment is being taken |
| `browser.transferCard.SentToday` | today | keep |
| `browser.transferCard.SentYesterday` | yesterday | keep |
| `browser.transferCard.SentDaysAgo` | {n} days ago | keep |
| `browser.transferCard.StatusAwaiting` | Waiting for payment | keep |
| `browser.transferCard.StatusReleasing` | Releasing your card hold | keep |
| `browser.transferCard.StatusRefunding` | Refunding your payment | keep |
| `browser.transferCard.AwaitingTitle` | Almost there | keep |
| `browser.transferCard.AwaitingLede` | Finish paying to move {domain} here. Your checkout stays open for an hour. | keep |
| `browser.transferCard.MovingTitle` | Moving {domain} | keep |
| `browser.transferCard.SendingLede` | We’ve placed a hold on your card. We’re sending the transfer to {domain}’s current registrar. Your DNS and email keep working. | accurately describes the payment state |
| `browser.transferCard.WaitingLede` | We’re waiting for {domain}’s current registrar to let it go. It can take up to five days, or longer if the registrar does not answer. Approve it there to finish sooner. | includes both the normal and unresolved paths |
| `browser.transferCard.WaitingNote` | Look for an email from the current registrar, or its transfers section, to approve the move. You can leave this page. Your DNS and email keep working. | shorter and less repetitive |
| `browser.transferCard.SlowLede` | We’re still waiting for {domain}’s current registrar. This is taking longer than usual. We keep checking and will update this page when it answers. | clearer status and next expectation |
| `browser.transferCard.SlowNote` | You can still approve it at the current registrar. Your DNS and email keep working the whole time. | keep |
| `browser.transferCard.ArrivedLede` | The transfer for {domain} was accepted. We’re taking the payment now, and this page will update when it’s done. Its DNS and email didn’t change. | explains why payment is being taken after arrival |
| `browser.transferCard.DoneTitle` | {domain} is registered here | keep |
| `browser.transferCard.DoneLede` | It now expires on {date}, one year later than before. Its DNS and email didn’t change. | more direct |
| `browser.transferCard.DoneLedeNoDate` | A year was added to its registration. Its DNS and email didn’t change. | keep |
| `browser.transferCard.SeeDomain` | See {domain} | keep |
| `browser.transferCard.Ownership` | It’s registered in your name, so it’s yours to keep or take elsewhere. | keep |
| `browser.transferCard.FailedTitle` | {domain} didn’t move | keep |
| `browser.transferCard.ChipFailed` | Didn’t move | keep |
| `browser.transferCard.ChipNotCharged` | Not charged | keep |
| `browser.transferCard.ChipRefunding` | Refunding | keep |
| `browser.transferCard.ChipRefunded` | Refunded | keep |
| `browser.transferCard.ReleasingNote` | Nothing was charged. We’re releasing the hold on your card. The domain stays where it was, and its DNS and email didn’t change. | keep |
| `browser.transferCard.NotChargedNote` | The hold on your card has been released. The domain stays where it was, and its DNS and email didn’t change. | keep |
| `browser.transferCard.RefundingNote` | We’re refunding the {amount} to your card. The domain stays where it was, and its DNS and email didn’t change. | keep |
| `browser.transferCard.RefundedNote` | We refunded the {amount} to your card. It can take a few days to show. The domain stays where it was, and its DNS and email didn’t change. | keep |
| `browser.transferCard.RefundedOutsideNote` | We refunded the {amount} in full. The domain stays where it was, and its DNS and email didn’t change. | keep |
| `browser.transferCard.TryAgain` | Try again | keep |
| `browser.transferCard.ExpiredTitle` | The move didn’t start | keep |
| `browser.transferCard.ExpiredLede` | Nothing was charged and nothing was sent. If you still want to move {domain}, start again. | keep |
| `browser.transferCard.UnpaidTitle` | {domain} has moved, but the payment didn’t go through | keep |
| `browser.transferCard.UnpaidLede` | Its registration is here now, and its DNS and email didn’t change. We’ll be in touch about paying for it. | keep |
| `browser.transferCard.PollError` | We can’t check on the move just now. It carries on, so try refreshing in a minute. | shorter and more reassuring |
| `browser.transferReason.authCode` | The current registrar didn’t accept the transfer code. Get a new code there and try again. | gives the owner a useful next step |
| `browser.transferReason.rejected` | The current registrar refused the transfer. Ask them why, then try again. | gives the owner a useful next step |
| `browser.transferReason.timeout` | The current registrar didn’t answer in time. | keep |
| `browser.transferReason.locked` | The domain was still locked at its current registrar. | keep |
| `browser.transferReason.recent` | The domain was registered or moved in the last 60 days. | keep |
| `browser.transferReason.expired` | The domain had expired too long ago to move. | keep |
| `browser.transferReason.notRegistered` | The domain isn’t registered. | keep |
| `browser.transferReason.other` | The transfer didn’t go through. | keep |
| `browser.move.Title` | Registration | keep |
| `browser.move.Move` | Move to Carloku | keep |
| `browser.move.Note` | Move the registration here. Its DNS and email don’t change. | removes the assumption that other domains are already here |
| `browser.move.Moving` | Moving here | keep |
| `browser.move.SeeMove` | See the move | keep |
| `browser.dnsElsewhere.Chip` | DNS hosted elsewhere | keep |
| `browser.dnsElsewhere.Line` | {domain}’s DNS is hosted elsewhere, not here. | keep |
| `browser.dnsElsewhere.RecordsNote` | {domain}’s DNS is hosted elsewhere, not here. Add these records at its DNS host. Checks run every few minutes. | keep |
| `browser.dnsElsewhere.AddAddress` | Add an address | keep |
| `door.point.dnsElsewhere` | this domain’s DNS is hosted elsewhere, so it can’t be pointed at an app here. attach its addresses to the app instead | fixes the preposition |
| `email.owner.transfer.doneSubject` | %s has moved | keep |
| `email.owner.transfer.doneBody` | Your domain’s registration has moved here, and a year has been added. Its DNS and email haven’t changed. | clearer than “added to it” |
| `email.owner.transfer.unpaidSubject` | Payment for %s needs attention | keep |
| `email.owner.transfer.unpaidBody` | Your domain’s registration has moved here, but the payment didn’t go through. We’ll contact you about paying for it. | keep |
| `email.owner.transfer.failedSubject` | %s didn’t move | keep |
| `email.owner.transfer.failedRefunded` | We’ve refunded your payment in full. The domain stays where it was, and its DNS and email haven’t changed. | states exactly what did not change |
| `email.owner.transfer.failedNothingTaken` | Nothing was charged, and the hold on your card has been released. The domain stays where it was, and its DNS and email haven’t changed. | states exactly what did not change |
| `operator.transfer.alertLine` | Alert: {kind}<br> | keep |
| `operator.transfer.unknown24h` | transfer outcome unknown for a day; check the registrar, then resolve it | keep |
| `operator.transfer.lapse` | transfer outcome unknown and the card authorisation lapses within a day | keep |
| `operator.transfer.unknownWeekly` | transfer outcome still unknown; resolve it once the registrar answers | clearer action |
| `operator.transfer.captureRefused` | transfer accepted but the capture was refused or the hold ended | keep |
| `operator.transfer.captureFailing` | capture of an accepted transfer keeps failing while the hold is in place; check the payment provider | keep |
| `operator.transfer.refundRefused` | the payment provider refuses the refund of a failed transfer; retried with backoff. Once refunded another way, resolve it as refunded_outside | keep |
| `operator.transfer.refundMismatch` | a refund of a failed transfer succeeded for less than the capture; refund the rest by hand | keep |
| `operator.transfer.paymentWrong` | the transfer authorisation does not match its amount, currency or payment; check the payment provider | avoids the awkward possessive |
| `operator.transfer.unpaid` | transfer completed but nothing was captured: recorded unpaid | keep |
| `operator.transfer.refundFailed` | transfer failed and refund attempt {n} failed; a new attempt is under way | keep |
| `operator.lapse.notSent` | transfer not sent yet and the card authorisation lapses within a day | keep |
| `operator.lapse.unknown` | transfer outcome unknown and the card authorisation lapses within a day | keep |
| `operator.lapse.pending` | transfer accepted but not captured, and the card authorisation lapses within a day | keep |
| `operator.lapse.completed` | transfer completed but not captured, and the card authorisation lapses within a day | keep |
| `operator.lapse.failed` | transfer failed and the card authorisation, not yet released, lapses within a day | keep |
| `operator.reason.transferCost` | registrar transfer cost above ceiling | keep |
| `operator.expiry.Subject` | Domain %s expires on %s | keep |
| `operator.expiry.Body` | Domain: %s<br>Account: %s<br>Expires: %s<br><br>Nothing renews domains yet. Renew it at the registrar before that date, or the account loses it.<br> | keep |
| `operator.expiry.ExpiredSubject` | Domain %s expired on %s | keep |
| `operator.expiry.ExpiredBody` | Domain: %s<br>Account: %s<br>Expired: %s<br><br>Nothing renews domains yet. Ask the registrar whether it can still be renewed, or the account loses it.<br> | avoids promising that renewal remains possible |
| `operator.resolve.outcome` | outcome must be "failed", "completed" or "refunded_outside" | keep |
| `operator.resolve.notUnknown` | only a live transfer whose outcome is unknown can be resolved | keep |
| `operator.resolve.notRefused` | only a failed transfer whose refund the payment provider has refused at least three times can be resolved as refunded_outside | keep |
| `operator.resolve.notOurs` | the registrar does not show this domain in our account, so it cannot be resolved as completed | keep |
| `operator.resolve.registrar` | could not read the domain at the registrar; try again | keep |
| `operator.resolve.busy` | could not record the resolution; try again | keep |
| `cli.transfer.authCodeFlag` | the transfer code from the current registrar, or - to read it from stdin | avoids mixed apostrophe styles |
| `cli.transfer.yesFlag` | confirm the transfer without prompting | keep |
| `cli.transfer.codePrompt` | transfer code:&#32; | keep |
| `cli.transfer.codeEmpty` | --auth-code - read no transfer code from stdin | keep |
| `cli.transfer.quote` | %s: %s %s to move it here, adding one year to its expiry<br> | keep |
| `cli.transfer.nameservers` | it keeps its current nameservers: %s<br> | handles one or several nameservers |
| `cli.transfer.confirm` | move this domain here? [y/N]&#32; | keep |
| `cli.transfer.confirmContact` | move this domain here, registered to %s? [y/N]&#32; | keep |
| `cli.transfer.confirmChanged` | move this domain at the new price? [y/N]&#32; | keep |
| `cli.transfer.confirmNonTTY` | use --yes to confirm the transfer when stdin is not a terminal | keep |
| `cli.transfer.cancelled` | transfer cancelled | keep |
| `cli.transfer.id` | transfer id: %s<br> | distinguishes the ID from state output |
| `cli.transfer.state` | transfer state: %s<br> | distinguishes state from the ID |
| `cli.transfer.stateStage` | transfer state: %s (%s)<br> | avoids doubled state words |
| `cli.transfer.waitingNote` | waiting for the current registrar to let it go, which can take up to five days or longer if the registrar does not answer. approve the transfer there to finish sooner. you can stop waiting: the move carries on, and carlos domains list --all shows it | states that the move can remain open |
| `cli.transfer.done` | %s is registered here now. its DNS and email did not change | removes the contraction |
| `cli.transfer.failed` | transfer failed: %s. the domain stays where it was. the hold on your card is released or your payment is refunded in full | removes the ambiguous combined clause |
| `cli.transfer.failedNotCharged` | transfer failed: %s. the hold on your card has been released. the domain stays where it was, and its DNS and email did not change | removes the contraction |
| `cli.transfer.failedRefunded` | transfer failed: %s. we refunded the %s to your card. it can take a few days to show. the domain stays where it was, and its DNS and email did not change | removes the contractions |
| `cli.transfer.failedRefundedOutside` | transfer failed: %s. we refunded the %s in full. the domain stays where it was, and its DNS and email did not change | removes the contractions |
| `cli.transfer.expired` | nothing was charged and nothing was sent | remains true even when checkout completed but the request was never sent |
| `cli.transfer.unpaid` | the domain has moved here, but the payment did not go through. we will contact you about paying | keep |
| `cli.transfer.redacted` | [transfer code] | keep |
| `cli.transferReason.authCode` | the transfer code was wrong or out of date | keep |
| `cli.transferReason.rejected` | the current registrar turned the transfer down | keep |
| `cli.transferReason.timeout` | the current registrar did not answer in time | removes the contraction |
| `cli.transferReason.locked` | the domain was still locked at its current registrar | keep |
| `cli.transferReason.recent` | the domain was registered or moved in the last 60 days | keep |
| `cli.transferReason.expired` | the domain had expired too long ago to move | keep |
| `cli.transferReason.notRegistered` | the domain is not registered | removes the contraction |
| `cli.transferReason.other` | the transfer did not go through | removes the contraction |
| `cli.usage.domains` | see block | keep |
| `cli.help.transfer` | see block | revised for accurate timing and no contractions |
| `cli.usage.transfer` | see block | keep |

## Help blocks

### `cli.usage.domains`

```text
usage: carlos domains <check|buy|transfer|attach|verify|detach|list|point|contacts|paths|placements> [flags]
```

### `cli.help.transfer`

```text
  transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
                  move a domain registered elsewhere here. it keeps the
                  nameservers it uses today, so its DNS and email do not
                  change. --auth-code - reads the transfer code from stdin.
                  waits until the move is done or fails. it can take up to
                  five days, or longer if the registrar does not answer.
                  owners only
```

### `cli.usage.transfer`

```text
usage: carlos domains transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]
```

## Docs

| key | new text | why |
|---|---|---|
| `docs.cli.transfer` | `transfer` moves a domain registered elsewhere here. Unlock it at its current registrar and get its transfer code first. The domain keeps the nameservers it uses today, so its DNS and email don’t change, and `transfer` shows them with the price before you confirm. Pass the code with `--auth-code`, or `--auth-code -` to type it or pipe it in on one line of stdin, which keeps it out of your shell history. The code is never printed. After checkout, `transfer` waits until the move is done or fails. It can take up to five days, or longer if the current registrar does not answer. You can stop waiting: the move carries on, and `carlos domains list --all` shows it. If the move does not go through, the hold is released or your payment is refunded in full. It takes the same contact flags as `buy`. | corrects the money promise and the five-day promise |
| `docs.buying.transferable` | Set `"transferable": true` on a TLD to let customers move domains under it in from another registrar. Mark only TLDs where a transfer adds one year to the existing expiry, as `com` and `net` do. Some country-code TLDs keep or restart the expiry instead, so the year the customer pays for would not be added; leave those unmarked. A TLD without the flag refuses transfers. The optional `transfer` map sets the one-year transfer price per currency, in the same format as `renew`; a currency missing from it uses the `renew` price. The `max_cost` ceiling applies to the registrar's transfer cost as it does to purchases. The console never computes a transferred domain's expiry: it records the date the registrar reports when the transfer completes. | keep |

## Flags

- `browser.transferCard.StepPaid` and `SendingLede` could not truthfully say “Paid” or “Payment received” while the card only has a hold. The approved purchase copy `progressLede` has the same issue and should be revisited outside this set.
- The same `StepRegistered` string is used for the arrived-and-charging stage and the completed stage. I changed it to “Arrived here”, but a separate stage string such as “Taking payment” would make the state fully explicit.
- The form now says “Usually 5 days” because an unanswered transfer stays open beyond five days. The card and CLI explain that longer wait.
- “Bought here” beside “DNS hosted elsewhere” is retained because the specification requires it, though the pair may deserve a later naming pass.
- No unclear placeholders remain.
