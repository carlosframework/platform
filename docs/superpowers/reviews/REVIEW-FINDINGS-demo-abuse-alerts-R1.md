# Opus review: demo abuse alerts, round 1

I found no P1s and two P2s, so the verdict is **READY AFTER FIXES**. I reviewed `9622c65a..5c9fb44b` against the brief. A follow-up commit, `b9f4b53a` ("Keep late report arrivals in digests and invalidate rejected mail"), landed on the branch while I was reviewing. It is outside the reviewed range and I did not review it.

**Tests run:** the 17 new `TestDemoAlert*` tests plus `TestClaimSQLTablesClassified` and `TestDemoProtectionsSQLScopes` all passed (`-count=1`, niced, default Go cache). That run already included the two new tests from `b9f4b53a`. The sandbox mounts the Go cache read-only, so I ran the tests outside it. A wider first run that also matched the heavy `TestClaimConsoleMutationInvariant` suite hit the 10-minute test timeout, and I did not rerun that suite.

## P1
None.

## P2

**1. A slow or failing mail path holds up fleet alerting**
- **Problem:** the demo pass runs inside the fleet alert pass, before the fleet step and its heartbeat (`internal/console/alertengine_pass.go:125`).
- **Evidence:** each send gets its own 20-second timeout (`alertnotify.go:48`, used at `demo_alerts.go:216`). Sends loop over every recipient, every firing unseen signal and the digest (`demo_alerts.go:186-211`). Failures are retried on every pass, and `SendReady` can also wait on a stalled mail lock.
- **Failure scenario:** Keymail or SES stops answering while 2 recipients have 5 firing signals each. That is 10 sends plus 2 digests at 20 seconds each, about 4 minutes. This repeats every minute, so fleet incidents and reminders run minutes late, and the heartbeat can be delayed enough to trip `engine_silent`.
- **Fix:** run the demo pass after the fleet step and heartbeat, or as its own worker. Give the whole pass one deadline, and stop sending for the pass after the first transport timeout.
- **Fault family:** fleet alert liveness must not depend on demo delivery.

**2. The digest skips late-committed reports for good (fixed by `b9f4b53a`, not reviewed)**
- **Problem:** in the reviewed commit, the digest counts `created_at>=through AND created_at<now` and then moves `through` to `now` (`demo_alerts.go:247`, `:257`).
- **Failure scenario:** a report's timestamp is taken before its upload is read. If it commits after a digest has already moved the watermark past that timestamp, no digest ever counts it.
- **Fix:** `b9f4b53a` keeps a per-recipient list of report IDs already counted. It needs its own check: its migration and that ID list have not been reviewed.
- **Fault family:** every report reaches the digest.

## P3
- **Demo errors turn the fleet job red** (`alertengine_pass.go:146`, `:150`). The demo error is joined into the "Alert checks" job result. A demo setup problem, such as no recipients or mail not ready, marks that job failed every minute even when fleet alerts are fine. Report it under its own job name or just log it.
- **Refusals are written even with alerts off** (`apidemo.go:363`, `demo_alert_admission.go:70`).
  - Every refused create runs a SQLite write transaction on the request path, which takes the `demo_settings` lock with a 5-second timeout. This happens even when `ENABLED=false` and when edge protections are off, while the budget check before it only reads. Skip recording when alerts are disabled.
  - Line 362 also counts refusals while serving is switched off. Turning serving off for a takedown will trigger the refusal alert from clients that keep retrying. Either leave serving-off refusals out or say so in the note.
- **Signals can re-alert as they cross the threshold back and forth** (`demo_alerts.go:193-197`). One quiet pass rearms a signal, and all windows are rolling. A count sitting near the threshold, such as the 80% budget as old rows expire, can send mail on every crossing. This is within the design you fixed, but a minimum quiet time or a small margin below the threshold would cut the noise.
- **Alerts go silent in claims mode with no log** (`demo_alerts.go:162`). With `ENABLED=true` on a claim-gated store, the pass returns nil and logs nothing. The impact is low because demos refuse claims mode anyway.

Everything else in the brief checked out against the code: the thresholds, UTC windows and top-K grouping, the salted /24 and /48 prefix hashes, 24-hour retention, the migration, refusal counting, the SQL table classifications, recipients, the dedupe and retry state, the fleet-cutover exclusion and the `SendReady` cache-only path.

**Verdict: READY AFTER FIXES**
