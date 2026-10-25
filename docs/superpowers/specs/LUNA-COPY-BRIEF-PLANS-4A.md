# Copy pass brief: plan warnings (plans 4a)

You are reviewing user-facing strings for a hosting console (the carlos platform). Paul, the owner, delegated this review to you instead of reading every string himself. Apply his house rules and return improved strings.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks.
- CLI strings (keys starting `cli.`) are entirely lower case, with no full stop at the very end. Banner and email strings use normal sentence case.
- Keep every `%s` and `%d` placeholder, in the same order and count. `%%` is a literal percent sign.
- Do not name the product (no "Carloku"); the platform is generic. `[carlos]` in the email subject is the platform's mail tag and stays.
- Facts that must stay true: nothing is cut off or slowed by these notices; when a cap is over there is a grace period, which ends on the date shown; the three ways out are buying a pack, moving to a bigger plan, or cleaning up; 80% of a limit triggers the first warning.

## How the strings combine

`usage.*` fills the first `%s` of banner/cli/email lines. Over lines get the grace end date (for example `2 November 2026`) as the second `%s`. An email is `email.intro`, a blank line, one `email.warn` or `email.over` line per cap, a blank line, then `email.ways_out` with the settings link.

Example renderings (current text):

- banner, over: This account is over its plan: 2 GB of 1 GB object storage. Nothing changes until 2 November 2026. To stay within it, buy a pack, move to a bigger plan, or clean up.
- cli, warn: warning: this account has used 4 of 5 apps and instances
- email, over line: - 1200 of 1000 emails today, over the limit. Nothing changes until 26 October 2026.

## Strings

| key | current |
|---|---|
| `usage.running_things` | %d of %d apps and instances |
| `usage.storage` | %s of %s object storage |
| `usage.email` | %d of %d emails today |
| `usage.bandwidth` | %s of %s bandwidth this month |
| `usage.awake_hours` | %d of %d awake hours this month |
| `banner.warn` | This account has used %s. If it goes over, nothing changes for a grace period. |
| `banner.over` | This account is over its plan: %s. Nothing changes until %s. To stay within it, buy a pack, move to a bigger plan, or clean up. |
| `cli.warn` | this account has used %s |
| `cli.over` | this account is over its plan: %s. nothing changes until %s. buy a pack, move to a bigger plan, or clean up |
| `email.subject` | [carlos] Account %s: plan usage |
| `email.intro` | Account %s is near or over what its plan includes: |
| `email.warn` | - %s. |
| `email.over` | - %s, over the limit. Nothing changes until %s. |
| `email.ways_out` | To stay within the plan, buy a pack, move to a bigger plan, or clean up.\n\nAccount settings:\n%s |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed. Then a section `Flags` listing anything you think Paul must decide (facts you could not verify, ambiguous placeholders). Do not edit any files.
