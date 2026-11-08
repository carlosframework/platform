# Demo abuse alerts (draft)

Paul needs operator alerts before opening the flagship demo window. This branch
adds an opt-in console worker; activation and copy review remain with Paul.

## Findings and choice

Admission budgets already use SQLite and salted HMAC-SHA256
(`internal/console/demo_store.go:135`, `:171`). They count charged attempts,
including invalid uploads, rather than successful deployments. IPv6 budgets
already group by /64 (`internal/demo/config.go:151`). There is a rolling daily
budget; there is no separate hourly create budget in this implementation.
Reports and report attempts are local (`internal/console/demo_reports.go:34`).
The Plan 2 report-key cache exception is unchanged.

The fleet engine has operator scope, not just tenant scope
(`internal/console/alertsignals.go:444`). Its incident step, reminders and
outbox are useful (`alertengine.go:95`, `alertstore.go:366`, `alertnotify.go:41`,
all under `internal/console`). But its pass requires a release store and reads
box objects before evaluating signals (`alertengine_pass.go:126`, `:158`). Its
first notification waits five minutes (`alertengine.go:77`), and its default
recipients are every confirmed fleet connector (`alertengine_pass.go:367`).
Demo managers instead include configured system operators and ops owners
(`internal/console/apisystemupdate.go:144`). Reworking that engine's scheduling,
recipient rules and daily digest is larger than this local alert source.

Use the existing direct notification path: recipient grants from
`internal/console/alertwatch.go:64`, `Server.sendApp` from `server.go:1254`, and
per-recipient success state from `store.go:2721` and `:2738`. Email uses the
existing console sender (`consolemail.go:191`), with a cached-verified-only
entry point: an alert must never call the identity ensure/verify path, which
can read S3 (`consolemail.go:122`, `:154`). The existing startup ensure primes
the cache from its returned record (`consolemail.go:132`); alerts add no S3 reads.
A missing verified sender or grant leaves delivery retryable and visible in
the worker error. Each pass rechecks the recipient list.

## Signals and SQL

All windows exclude future rows. Create windows are rolling; refusal windows
are UTC minute buckets, including the current partial minute. Queries use
parameters, not interpolated operator input.

| Signal | SQL shape | Default |
| --- | --- | --- |
| Daily budget | `count(*) FROM demo_admissions WHERE attempted_at > ? AND attempted_at <= ?` | count × 100 >= daily budget × 80 |
| Few IP budgets | sum the largest K `count(*) GROUP BY ip_hash` in the create window | 20 attempts from the busiest 3 budgets in 1h |
| One prefix | largest `count(*) GROUP BY prefix_hash`, excluding NULL | 30 attempts in 1h |
| Refusals | `sum(refusals) FROM demo_admission_refusals WHERE minute >= ? AND minute <= ?` | 30 in 10 minute buckets |
| Reports now | `count(*) FROM demo_reports WHERE created_at > ? AND created_at <= ?` | more than 5 in a rolling hour |
| Report digest | `SELECT id,created_at FROM demo_reports WHERE created_at < ?`; count IDs not in the recipient's receipt | once per UTC day, if any arrived |

Prefix hashes use the admission salt and HMAC-SHA256 over the masked IPv4 /24
or IPv6 /48 string. /48 catches rotation across the /64 budgets inside a common
site allocation; it is a concentration hint, not proof of one person.
Old admission rows have NULL prefixes until they expire. No raw address is
added. Prefixes disappear with their admission rows after 24h. Refusals store
only bounded minute counters, pruned after 24h, including during quiet periods.
Refusals include serving-off and readiness denials, but exclude invalid uploads
and updates. Counting remains active while notifications are disabled.
Existing app abuse metadata and its retention are unchanged.

A persistent firing bit per recipient prevents repeated mail while a condition
stays true. A quiet observation rearms it without sending a clear. Failed sends
retry on later passes; a stop or receipt-write failure after mail acceptance
can duplicate mail. Failed transient conditions retry while still firing.
No reminders are added. Digests remember the report IDs in each successful
snapshot, bounded by the existing 2,000-report queue. A late commit with an
older request timestamp still appears next time. Failed sends never advance
the receipt. The first digest covers the preceding 24h; later digests cover
surviving arrivals not previously included, even if already resolved. Each
snapshot drops IDs for pruned reports; an empty day also prunes receipts.

## Operator settings

Use console environment/drop-in settings, followed by a console restart. This
is the brief's permitted fallback: existing demo limits already use environment
settings (`internal/demo/config.go:35`), while the operator API currently edits
only serving (`internal/console/apidemooperator.go:20`). It avoids adding a new
CLI command and root-binary census changes for this first demo window.

Every name below starts with `CONSOLE_DEMO_ALERT_`:

| Suffix | Default | Meaning |
| --- | --- | --- |
| `ENABLED` | `false` | explicit opt-in; off means no signals or delivery |
| `BUDGET_PERCENT` | `80` | integer 1 through 100 |
| `IP_COUNT`, `FEW_IPS` | `20`, `3` | attempts across the busiest K IP budgets |
| `PREFIX_COUNT`, `CREATE_WINDOW` | `30`, `1h` | attempts per /24 or /48 |
| `REFUSAL_COUNT`, `REFUSAL_WINDOW` | `30`, `10m` | refusal spike |
| `REPORTS_PER_HOUR` | `5` | send when the count exceeds N; zero means any report |
| `DIGEST` | `true` | daily report digest, still gated by ENABLED |

Counts are bounded positive integers except REPORTS_PER_HOUR, which permits
zero. Windows must be whole minutes from 1m through 24h. Invalid settings fail
startup. To enable, set ENABLED=true, configure CARLOS_SYSTEM_OPERATORS (ops
owners also receive notices), and use an already verified console mail sender
or the operator's existing Keymail grant. A newly verified identity needs an
ordinary mail readiness check or a console restart before alerts can use it.
The existing minute loop attempts the fleet pass and heartbeat, then demo
alerts, even if fleet reads failed. Demo sends have a 60s pass budget and stop
on a transport timeout. Demo errors are logged separately from the fleet job.
Immediate reports therefore arrive on the next pass rather than waiting for
the digest. Costs are a handful of indexed SQLite aggregates per minute,
local counters, digest receipts (up to about 100 KB per recipient on empty
passes; recorded as a P3), and mail on transitions or nonempty digests. Alert text contains aggregate counts, never IP hashes,
report details, demo names or claim tokens.

Implementation: `internal/console/demo_alerts.go:101` evaluates signals;
`:162` runs the guarded pass. The settings loader is at `:27`;
`demo_alert_admission.go:76` persists refusals.

## Open questions before activation

- Paul edits the draft strings in `internal/console/demo_alert_copy.go`.
- Confirm recipients, verified email readiness, thresholds and the switch-on
  date for the flagship demo window. This branch does not activate anything.
- Environment settings require a restart. If live tuning becomes routine,
  extend the demo operator API and CLI in a later reviewed change.
