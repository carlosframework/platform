# Copy pass brief: who holds an interactive session, and since when (#1678 interim)

You are reviewing user-facing strings for a hosting platform's CLI and its
console's refusals. Paul, the owner, delegated this review to you. Apply his
house rules and return improved strings.

The feature: an app can let its members open a live terminal on a running
instance (`carlos console`, `carlos run -it`). An instance allows one such
session at a time. Today, a second person who tries gets "shop-1 already has
an interactive session open, started by bill@example.com", with no idea how
long it has been open. This change adds when the session opened and how
long ago, so the second person can decide whether to wait or ask. It also
makes `carlos apps interactive <app>` list the sessions open on the app's
instances: which instance, who opened it, and since when. Times are in UTC.
The date is added when the session opened on an earlier UTC day.

## House rules

- Plain words, short sentences, no jargon, no marketing tone, no
  exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the
  sentence with a full stop and start a separate sentence that continues in
  lower case, the way Go error strings and this CLI write. Semicolons are
  fine.
- These are CLI and door strings: lower case at the start and after every
  full stop, no full stop at the very end. Command names, flag names,
  `UTC` and email addresses keep their own spelling.
- Keep every placeholder (`%s`) and their order. Go cannot reorder them. If
  a placeholder must move, say so in Flags instead.
- Do not name the product. Use neutral examples only (`shop`, `shop-1`,
  `bill@example.com`).

## Facts that must stay true

- "Since" is when the console admitted the session, not when the process
  inside it started.
- The time is always UTC, minutes only. "under a minute ago" covers 0 to 59
  seconds; after that, whole minutes and hours, rounded down.
- The list covers every instance of the app; one instance has at most one
  session today.
- An older console does not send the list, and the CLI then prints nothing
  about sessions.

## How the strings appear

The CLI prints `carlos apps interactive shop` like this today (approved
copy, for style; not under review):

```
shop: interactive sessions are on. any member can open a terminal on its instances with carlos run -it
shop: each session needs a passkey approval in the console
shop: no session limit of its own. sessions end after 6 hours at most
```

and then, after this change, either

```
shop: no interactive sessions are open
```

or

```
shop: interactive sessions open now
  shop-1  bill@example.com, since 14:02 UTC (12 minutes ago)
  shop-2  ann@example.com, since 2026-12-03 23:40 UTC (2 hours 22 minutes ago)
```

The refusal is printed by the CLI as one line (and shown the same way by
older CLIs).

## Strings

| key | current | notes |
|---|---|---|
| `interactiveBusySinceMsg` | %s already has an interactive session open, started by %s at %s | placeholders: instance, email, then the since text below. Example: shop-1 already has an interactive session open, started by bill@example.com at 14:02 UTC (12 minutes ago) |
| `SinceText` (format) | 14:02 UTC (12 minutes ago) | built in code: [date ]HH:MM UTC (<ago>); `<ago>` is one of the next rows |
| `agoUnderMinute` | under a minute ago | |
| `agoMinutes` | 1 minute ago / 12 minutes ago | |
| `agoHours` | 1 hour ago / 6 hours ago | |
| `agoHoursMinutes` | 1 hour 1 minute ago / 2 hours 5 minutes ago | |
| `appsInteractiveSessionsNone` | %s: no interactive sessions are open | placeholder: app |
| `appsInteractiveSessionsHead` | %s: interactive sessions open now | placeholder: app; the lines below follow it |
| `appsInteractiveSessionLine` | `  %s  %s, since %s` | two leading spaces; placeholders: instance, email, since text |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every row
above, `new` equal to the current text where no change is needed. For the
`ago` rows, give every form. Then a section `Flags` for anything Paul must
decide. Do not edit any files.
