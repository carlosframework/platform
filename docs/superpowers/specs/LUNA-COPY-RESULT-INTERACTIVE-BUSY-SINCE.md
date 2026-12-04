# Luna copy result: who holds an interactive session, and since when (#1678 interim)

Approved by delegation (Luna). Model gpt-5.6-luna via codex (copy-review reroll.sh), run 2026-12-04 against docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-BUSY-SINCE.md. Applied verbatim. Unedited below.

| key | new | why |
|---|---|---|
| `interactiveBusySinceMsg` | `%s already has an interactive session open, held by %s since %s` | says who holds the session and uses the admission time |
| `SinceText` (format) | `14:02 UTC (12 minutes ago)` | clear UTC time and elapsed time |
| `agoUnderMinute` | `under a minute ago` | clear and accurate |
| `agoMinutes` | `1 minute ago / 12 minutes ago` | clear and accurate |
| `agoHours` | `1 hour ago / 6 hours ago` | clear and accurate |
| `agoHoursMinutes` | `1 hour 1 minute ago / 2 hours 5 minutes ago` | clear and accurate |
| `appsInteractiveSessionsNone` | `%s: no interactive sessions are open` | no change needed |
| `appsInteractiveSessionsHead` | `%s: interactive sessions open now` | no change needed |
| `appsInteractiveSessionLine` | `  %s  %s, since %s` | no change needed |

## Flags

- Paul should confirm that “held by” is preferred to “opened by”. “Held by” identifies the current session holder, while “opened by” identifies who admitted the session.
- The `SinceText` date prefix should use the earlier UTC date only, as specified.

## Docs (docs/site/cli.md, carlos apps interactive), same day, same model

Brief: copy-edit the paragraph with two new sentences; first and last approved. Applied verbatim. Luna's answer, unedited:

Shows whether interactive sessions are on for an app, who approves each session, and how long a session may last. It also lists interactive sessions open on the app's instances, including the instance, who opened each session, when it opened in UTC, and how long ago. An instance allows one interactive session at a time. If someone else holds it, `carlos console` and `carlos run -it` are refused with a message naming who holds it and since when. Any member of the app can run it. `carlos apps set` changes these settings.

Flags: none