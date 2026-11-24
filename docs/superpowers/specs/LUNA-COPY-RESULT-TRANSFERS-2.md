| key | new text | why |
|---|---|---|
| `operator.alert.cancel-failing` | releasing the card hold for a transfer keeps failing; retried with backoff. check the payment provider before the hold lapses | Smoother and keeps the deadline and action clear. |
| `operator.alert.refund-failing` | sending the refund for a failed transfer keeps failing; retried with backoff. check the payment provider | “Sending the refund” is clearer than “refund ... failing to send.” |
| `operator.alert.notice-dropped` | the owner email %s for this transfer could not reach every owner (an address was refused or blocked, no email sender is configured, or the account was deleted) and was given up; contact the owners another way | Names the actual causes and gives the operator a clear action. |
| `browser.card.StaleNote` | This page has stopped updating. The move is not affected. | Directly states the important customer reassurance. |
| `browser.card.Reload` | Reload the page | Keep. |
| `cli.pollGaveUp` | could not check on the move (%v). the move carries on. check on it with carlos domains list --all | Covers connection, server, and rate-limit failures without claiming the console was unreachable. |
| `cli.account.moving` | moving here: %s | Keep. |
| `cli.account.dnsElsewhere` | its DNS is hosted elsewhere, so it cannot be pointed at an app here. attach its addresses to an app with: carlos domains attach --app <app> %s | Clearly explains why `point` is unavailable while preserving the exact command. |

## Flags

None.