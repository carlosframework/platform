# Copy pass brief: plan throttle notices (plans 4c)

You are reviewing user-facing strings for a hosting console (the carlos platform). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks.
- CLI strings (keys starting `cli.`) are entirely lower case, with no full stop at the very end. Banner strings use normal sentence case.
- Keep the one `%s` placeholder in each string.
- Do not name the product.
- Facts that must stay true: the account has used twice its monthly bandwidth or awake hours; its apps are served more slowly (a reduced request rate) until the month ends, not cut off; for awake hours, apps are also put to sleep after 15 minutes awake and wake on their next request, and open live connections (WebSockets) are closed; it all lifts when the month ends or the plan grows.

## How the strings combine

`%s` is a usage phrase. Examples: `25 GB of 10.7 GB bandwidth this month`, `210 of 100 awake hours this month`.

- banner, bandwidth: This account is slowed down until the month ends: it has used 25 GB of 10.7 GB bandwidth this month.
- banner, awake: This account's apps are slowed down and put to sleep after 15 minutes awake until the month ends: 210 of 100 awake hours this month.

## Strings

| key | current |
|---|---|
| `banner.bandwidth_throttled` | This account is slowed down until the month ends: it has used %s. |
| `cli.bandwidth_throttled` | this account is slowed down until the month ends: it has used %s |
| `banner.awake_throttled` | This account's apps are slowed down and put to sleep after 15 minutes awake until the month ends: %s. |
| `cli.awake_throttled` | this account's apps are slowed down and put to sleep after 15 minutes awake until the month ends: %s |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed. Then a section `Flags` for anything Paul must decide. Do not edit any files.
