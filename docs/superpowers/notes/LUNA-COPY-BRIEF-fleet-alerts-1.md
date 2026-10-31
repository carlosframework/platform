# Copy pass: fleet alerts Plan 1 (alert messages, /fleet/alerts pages, token doors, box alert text)

You are reviewing copy for CARLOS, a hosting platform. The feature sends alerts to platform operators before something breaks. A disk forecast to fill within 72 hours is the reference case. Alerts go to Slack, email or a signed webhook.

Paul is the platform owner and an operator himself. He wants alerts that are worth acting on. Noise is the anti-goal. Every alert says three things:
- what is wrong
- how long you have
- what to do

The deck is `docs/superpowers/notes/copy-fleet-alerts-1.md`, at this brief's commit. Read all of it, including its "Flags for the reviewer".

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence, in lower case.
- Plain, direct, calm. No exclamation marks, no marketing tone, no "Oops", no "simply".
- Say what happened, then what to do. Name the box, the rule and the time where the string has them.
- Operator-facing, so technical words (webhook, host.env, Slack, SNS) are fine. Undefined jargon is not.
- Keep every placeholder (`%s`, `%d`, `%[1]s`, `{{.Field}}`) in the same order. If you must reorder, say so in "why".
- Slack posts are short. The first line must stand alone in a phone notification.
- Never promise a channel. Box-side text may go to Slack or email, so don't write "you will get another email".
- Leave out diagnostics, log lines and JSON keys. The deck already excludes them.

## Controller rulings already made (don't re-argue)

- **R-27:** the job label stays the approved "Alert checks". Mark row 8's label as reverted to that.
- **R-28:** snooze links in messages carry no duration. The snooze page offers three buttons: 1 hour, 1 day, 1 week.
- **R-29:** threshold bounds are box silent 5 to 1440 minutes, certificate expiring 1 to 60 days.
- **R-30:** the signing-key route returns the bare key, so there is no prose to review in group 18.
- Gone or quiet closes say "no further reports", not "resolved".
- A clear may list no members when every member is snoozed. Fix the "on the fleet" reading.
- Use the group 2 display names instead of raw rule IDs everywhere a person reads them.

## What to return

1. A table `key | new | why`, with only the rows you change. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what Paul must decide: a fact you can't verify, a placeholder you can't make work, or a string that needs splitting. Keep it short.
