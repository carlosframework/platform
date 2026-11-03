# Litestream memory cap and restart alert (#284 slice A): copy deck

Every human-facing string slice A adds, as the code has it after the merge
of main on 2026-11-03. The October deck (10 strings) was written before main
replaced the console's alert watcher with the fleet alerts engine. Its mail
strings are gone, and the engine needed the new rows in groups B and C.

Status: APPROVED by delegation (Luna, 2026-11-03, on Paul's instruction).
Every row is approved as below: the `current` column is the draft Luna read,
and "Luna's changes" at the end gives the final text of the rows she
changed. Rows she left alone are approved as drafted.

How to read it: `current` is the text in the code. `%s` and `%d` are Go
format verbs; the notes say what each one holds. Keep every verb, in order.

## What the feature does (the facts the copy must match)

- The box agent asks systemd once a minute for each `carlos-*.service`
  unit's restart counter. A unit that restarts **more than 3 times in 10
  minutes** fires its own alert, one per unit. It clears only after a whole
  10 minutes with no restart **and** the unit is not failed or between
  restarts. A unit that stopped restarting because systemd gave up has not
  recovered, so the alert stays up. A unit that is no longer loaded clears.
- The rule's ID on the wire is `restarts@<unit>`, e.g.
  `restarts@carlos-litestream.service`. Its kind is `restarts`.
- The incident that started it (#284): `carlos-litestream.service`, the
  backup replicator, was killed for running out of memory four seconds into
  every start, restarted over 900 times in two hours, and nothing reported
  it. While it loops, the box's databases are not being copied off the box.
- `carlos ops litestream` now writes a systemd drop-in sizing the
  replicator's memory cap from the number of databases: 256M + 8M per
  database, never under 512M. It runs on a box, as root, by an operator or
  a timer.

## Group A. The box's own alert (SNS email, or Slack when the box's webhook is a Slack URL)

`internal/host/alertsink.go`. Lower case, like every box alert. The fire
sentence is also the subject, after `carlos alert: `; the clear sentence
after `carlos alert cleared: `. The body adds a full stop. Subject must stay
ASCII and under 100 characters.

| key | current | notes |
|---|---|---|
| A1 box.fire | `%s restarted %d times in %d minutes on %s` | unit, count, window (10), box. e.g. "carlos-litestream.service restarted 12 times in 10 minutes on box-a" |
| A2 box.clear | `%s has stopped restarting on %s` | unit, box |
| A3 box.level | `more than %d restarts in %d minutes` | 3, 10. Shown as "the alert level is %s." (that frame is main's, not in scope) |
| A4 box.footer | `rule: Restart loop (%s)` | the footer names the rule by B1 with the unit in brackets. Only the brackets are new; "rule:" is main's |

## Group B. Shared rule text (`alerting.BoxRuleText["restarts"]`)

Used by the box's alert (A) under "How long you have" / "What to do", and by
the console's messages (C), so both say the same.

| key | current | notes |
|---|---|---|
| B1 rule.restarts.title | `Restart loop` | the display name. The console shows it as "Restart loop (carlos-litestream.service)" |
| B2 rule.restarts.how_long | `What the service does is down or unreliable until it stays up.` | for litestream: backups stop |
| B3 rule.restarts.what_to_do | `Read the service's journal on that box to see why it keeps stopping.` | |

## Group C. The console (alert messages and the `/fleet/alerts` and metrics pages)

`internal/console`. Messages go to email, Slack or a webhook. The headline is
main's frame `%[1]s on %[2]s` with B1 and the unit as `%[1]s`, e.g. "Restart
loop (carlos-litestream.service) on box-a". The `what` takes only the box.

| key | current | notes |
|---|---|---|
| C1 rule.restarts.what | `A platform service on %s keeps restarting.` | box. The unit is in the headline, not here |
| C2 rule.restarts.what.none | `A platform service keeps restarting.` | every box snoozed, none to name |
| C3 value.restarts | `%d restarts in 10 minutes` | count. Follows C1 as "Reading: %s." and fills the value column of the metrics page's alert table |
| C4 rules.when.restarts | `A platform service on a box restarts more than 3 times in 10 minutes. Each service is its own alert.` | the Rules section of `/fleet/alerts`, under the rule's title |

## Group D. `carlos ops litestream` (operator CLI on a box)

`internal/ops`. Lines go to stderr. Leading `litestream: ` is the verb's
existing prefix on every line.

| key | current | notes |
|---|---|---|
| D1 flag.memory-dropin | `systemd drop-in receiving the replicator's memory cap, sized from the database count (default %s when --out is %s; "none" to leave the unit's cap alone)` | `--help` text. %s are the default drop-in path and default config path |
| D2 warn.cap | `litestream: WARNING: could not set the memory cap in %s: %v` then on the next line, indented, `The replicator keeps its current cap. The next run will try again.` | drop-in path, error. Not fatal: the config is written |
| D3 info.cap | `litestream: memory cap %dM for %d databases (%s)` | MiB, count, drop-in path |
| D4 dropin.header | `# GENERATED by `carlos ops litestream` — do not hand-edit; it is rewritten when` / `# the number of replicated databases changes. To override it, add a drop-in` / `# that sorts after this one.` | the comment at the top of the generated drop-in, read with `systemctl cat`. Note the em dash |

## Not in the deck

Error fragments (`systemd did not reload: %w`, `systemctl daemon-reload:
...`, `ops verbs lock box-side (linux) only`), journal log lines
(`agent: restart watch: save ...`), JSON keys, and code comments, including
those in `carlos-litestream.service`.

## Luna's changes (gpt-5.6-luna, high effort, 2026-11-03)

Brief: `LUNA-COPY-BRIEF-litestream-284.md`. Luna raised no flags.

| key | new | why (Luna) | applied |
|---|---|---|---|
| A4 | `rule: restart loop (%s)` | Box alerts use lower case. | **No.** Main's footer names every rule by its capitalised display name ("rule: Disk nearly full"), by the fleet alerts ruling R-31. Lower-casing only this rule would make it the odd one out. Left for Paul. |
| B2 | `The service may be down or unreliable after repeated restarts.` | Avoids implying recovery while the alert remains active. | yes |
| B3 | `Read the service's journal on that box to find out why it restarted repeatedly.` | Matches the observed condition. | yes |
| C1 | `A platform service on %s has restarted repeatedly.` | Remains accurate if systemd has stopped retrying. | yes |
| C2 | `A platform service has restarted repeatedly.` | Same accuracy fix without a box name. | yes |
| D1 | `systemd drop-in that sets the replicator's memory cap from the database count (default %s when --out is %s; "none" leaves the unit's cap alone)` | "Sets" is clearer than "receiving." | yes |
| D2 | `litestream: WARNING: could not apply the memory cap from %s: %v` / `  The replicator keeps its current cap. The next run will try again.` | Covers both write and reload failures. | yes |
| D4 | `# GENERATED by `carlos ops litestream`. Do not hand-edit. It is rewritten when` / (rest unchanged) | Removes the prohibited em dash and improves sentence boundaries. | yes, with the house rule's lower case where the sentence continued: `# GENERATED by `carlos ops litestream`. do not hand-edit. it is rewritten when` |

## Added after the Luna pass

| key | text | why |
|---|---|---|
| C5 rules.th.restarts | `Fixed at more than 3 restarts in 10 minutes. Not configurable.` | Astra's merge review (P2): the Rules row said "No threshold." Worded on main's pattern for fixed thresholds (`rules.th.lag`, `rules.th.engine_silent`); not seen by Luna. |
