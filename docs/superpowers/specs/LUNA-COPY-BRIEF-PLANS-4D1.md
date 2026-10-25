# Copy pass brief: lapse notices, the keep page and the turned-off page (plans 4d-1)

You are reviewing user-facing strings for a hosting console (the carlos platform). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

## What the feature does

When a paid account's plan shrinks (a lapse, a downgrade, a pack removed), whatever the smaller plan no longer covers gets 7 days' grace. After grace, and only once an owner has been told at least 3 days earlier, it is turned off: apps and instances beyond the plan's count (newest first, unless an owner chose which stay), workers beyond the per-app count, and custom domains on a plan without them. A turned-off thing stops serving. Its settings and data are kept, and it comes back within a few minutes when the plan covers it again. Owners choose which things stay on a console page ("the keep page"). Visitors to a turned-off site see a plain page that says nothing about plans or payment.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks.
- CLI strings (keys starting `cli.`) are entirely lower case, with no full stop at the very end. Banner, email, keep-page and edge strings use normal sentence case.
- Audit strings (keys starting `audit.`) are activity-log lines: keep the leading `plan: ` and lower case, with no full stop at the end.
- Keep every placeholder (`%s`, `%d`), the same number of them, in the same order. Keep `\n` line breaks where they are.
- Do not name the product.
- The edge page (keys starting `edge.`) is seen by any visitor to a turned-off site: it must never mention plans, payment, billing or the account, and must not suggest waiting helps.
- Facts that must stay true: grace is 7 days; things are turned off, not deleted; settings and data are kept; they come back when the plan covers them again (the keep-page save and paying again reach the sites within a few minutes); without a choice the newest go first; only owners choose; the plan's numbers count apps and instances together ("running things"), and workers per app separately. Do not promise data is kept forever.

## How the strings combine

`usage.*` phrases fill the first `%s` of the `banner.`, `cli.` and `email.` lapse strings. Examples:

- `usage.running_things` (existing, approved, do not change): `5 of 3 apps and instances`
- `usage.sidecars`: `2 workers over the 1 per app this plan allows` (first number is how many workers are over in total, second the per-app count)
- `usage.custom_domains`: `2 custom domains, which this plan does not include`

The second `%s` of `*.lapse_grace` is a date like `1 November 2026`.

Example renderings with the current drafts:

- banner.lapse_grace: This account's plan no longer covers 5 of 3 apps and instances. On 1 November 2026 the newest are turned off. Their settings and data are kept, and they come back when the plan covers them again. You can choose which stay.
- cli.lapse_grace: this account's plan no longer covers 2 custom domains, which this plan does not include. on 1 November 2026 the newest are turned off. settings and data are kept. choose which stay in the console
- banner.lapse_off: Turned off because this account's plan no longer covers them: 5 of 3 apps and instances. Their settings and data are kept, and they come back when the plan covers them again.
- email.lapse_grace: - 5 of 3 apps and instances. On 1 November 2026 the newest are turned off unless the plan covers them again.
- email.lapse_off: - Turned off: 5 of 3 apps and instances.
- email.lapse_off_list (after the lines above): Turned off: blog-1.example.com, shop-2.example.com.\n\nChoose which stay:\nhttps://console.example.com/a/bab/plan/keep
- audit.turned_off: plan: shop-2.example.com turned off because the plan covers 3 apps and instances
- audit.turned_on: plan: shop-2.example.com turned back on
- keep.intro: This account's plan covers 3 apps and instances and 1 workers per app. Tick the ones to keep. The rest are turned off, newest first. Settings and data are kept either way.
- keep.too_many: You ticked 4, and the plan covers 3. Untick some and save again.

Note the awkward "1 workers" and "the newest are turned off" for custom domains (domains have no "newest": all of them go). Fix wording so every combination reads correctly, within the placeholder rule.

## Strings

| key | current |
|---|---|
| `usage.sidecars` | %d workers over the %d per app this plan allows |
| `usage.custom_domains` | %d custom domains, which this plan does not include |
| `banner.lapse_grace` | This account's plan no longer covers %s. On %s the newest are turned off. Their settings and data are kept, and they come back when the plan covers them again. You can choose which stay. |
| `cli.lapse_grace` | this account's plan no longer covers %s. on %s the newest are turned off. settings and data are kept. choose which stay in the console |
| `email.lapse_grace` | - %s. On %s the newest are turned off unless the plan covers them again. |
| `banner.lapse_off` | Turned off because this account's plan no longer covers them: %s. Their settings and data are kept, and they come back when the plan covers them again. |
| `cli.lapse_off` | turned off because this account's plan no longer covers them: %s. settings and data are kept |
| `email.lapse_off` | - Turned off: %s. |
| `email.lapse_off_list` | Turned off: %s.\n\nChoose which stay:\n%s |
| `audit.turned_off` | plan: %s turned off because %s |
| `audit.turned_on` | plan: %s turned back on |
| `audit.reason.running_things` | the plan covers %d apps and instances |
| `audit.reason.sidecars` | the plan covers %d workers per app |
| `audit.reason.custom_domains` | the plan does not include custom domains |
| `keep.title` | Choose what stays |
| `keep.intro` | This account's plan covers %d apps and instances and %d workers per app. Tick the ones to keep. The rest are turned off, newest first. Settings and data are kept either way. |
| `keep.save` | Save |
| `keep.too_many` | You ticked %d, and the plan covers %d. Untick some and save again. |
| `keep.stale` | Something you ticked is no longer there. Look at the list again and save. |
| `keep.saved` | Saved. The change reaches your apps within a few minutes. |
| `keep.nothing` | Nothing to choose: this account's plan covers everything it runs. |
| `keep.link` | Choose what stays |
| `keep.failed` | Could not read what this account runs. Try again in a moment. |
| `keep.on` | On |
| `keep.off` | Turned off |
| `edge.title` | Not available |
| `edge.heading` | This site is not available right now |
| `edge.body` | If it is yours, sign in to your console to see why. |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed. Then a section `Flags` for anything Paul must decide. Do not edit any files.
