**Verdict: READY AFTER FIXES.** No P1, five P2s (two carried from round 1 in reduced form, three new), and P3s for the follow-up list. I read the code at c8c7cdd6b and ran no tests.

## Round 1 status

Astra:
- P1-1 down copy never fires: resolved (§3.1, §3.3).
- P1-2 two copies, one member: resolved (§3.2).
- P1-3 evidence to remove a member: **partly**, see P2-3.
- P1-4 reqrec hook misses answers: resolved at spec level (§4.1), see P3 on attribution.
- P1-5 invented crossing from missing successes: **partly**. The routine timing case is closed; the residue is P2-1 and P2-2.
- P1-6 shared crossing: resolved.
- P1-7 customer-reported counts: resolved (root heartbeats only).
- P1-8 fleet reads over budget: resolved.
- P1-9 heartbeat byte bound: resolved (§4.2), see P3.
- P2-1 cap and swap: resolved.
- P2-2 expiry transition: resolved.
- P2-3 off before grouping: **partly**, the slice 2 scope handling is still unnamed (P2-4).
- P2-4 failed commit: resolved.
- P2-5 Too busy floor, Slow decimals: resolved.

Fable:
- P2-1, P2-2, P2-3, P2-4, P2-6, P2-7: resolved.
- P2-5 partial sums: **partly** (P2-1).
- P2-8 unnamed engine changes: **partly** (P2-3, P2-4).

## P2

**P2-1. §4.3 step 2: a box that goes unread, dies or reboots drops out of the denominator instead of blocking the interval.**
- **Family:** an established denominator before a crossing. Same family as Astra P1-5 and Fable P2-5, carried at P2 because it now needs a fault, not just timing.
- **Problem:** "expected" means a heartbeat *read* with `GeneratedAt` after the interval began and `booted_at` before it ended, using each box's *latest* values. That contradicts §4.3's own guarantee that an unread heartbeat makes an interval unjudgeable.
- **Evidence:** a listed box whose read fails only lands in `unreadBoxes` (`internal/console/alertsignals.go:218-223`), as does one past the key cap (`:214`).
- **Scenario, reboot:** box B's last heartbeat is 12:03. It serves 950 clean requests until 12:07, reboots, and reports `booted_at` 12:20. For interval 12:05 to 12:15, B is never expected: before it returns its `GeneratedAt` is too old, and after it returns its boot is too late. Box A's 5 of 50 is judged alone as 10%; the truth is 0.5%.
- **Scenario, unread:** B's object fails to read on two heartbeat passes. The result is the same.
- **Consequence:** §10's simulation invariant fails under "restarts" and "drops".
- **Fix:** a box is expected if it was fresh going in (last read `GeneratedAt` within `BoxStale`'s 15 minutes before the interval began) or has reported since with a boot before the interval's end. A listed but unread box is expected. A later boot never erases an earlier expectation. If the box never covers the windows, the interval is abandoned.

**P2-2. §4.3: a root box on an older release is undefined.**
- **Family:** established denominator (same as P2-1).
- **Problem:** a fresh heartbeat with no `booted_at` or `app_windows` cannot satisfy "booted before it ended". Read literally, the box is not expected. §3.1 says what an old hub does for copies; §4 says nothing for Errors.
- **Scenario:** during the roll that ships slice 1, upgraded boxes are judged alone while un-upgraded boxes carry most of the traffic. That produces partial-denominator crossings on the first day.
- **Fix:** a fresh root heartbeat without the fields is expected and uncovered. The rule page names the boxes that need the newer release, as §8 does for the hub.

**P2-3. §3.3 "Leaving" needs per-member state the engine does not have, and §5.2 does not name it.**
- **Family:** evidence to remove a member (Astra P1-3, partly resolved).
- **Problem:** the rule keys on "the hub that last reported it" and "not listed for an hour". Neither is stored anywhere.
- **Evidence:**
  - Incident members are bare subject strings (`internal/console/alertengine.go:9-14`).
  - `withGone` knows only covered and unknown per rule (`alertsignals.go:333-355`).
  - Engine state is in memory.
  - `replica_copies_complete` will be true on every root box with an edge, because the source answers with an empty map on non-hubs (`internal/host/agent.go:4756-4770`, `internal/edge/replicaprober.go:512-520`). The reporter is therefore the only thing that stops a non-hub's empty snapshot from removing members.
- **Scenario:** the console restarts on a release. The next heartbeat pass has open members and no reporter. Either any complete snapshot lacking the copy removes it (a "no further reports" close, then a re-fire, then the flap hold), or nothing ever does.
- **Fix:** persist `(subject, hub, last_listed_at)` in console.db inside the ingest transaction. List it in §5.2. Add a console-restart case to §10.

**P2-4. §5.2 and §7: slice 2's engine changes are still hidden.**
- **Family:** off before the step, engine changes (Astra P2-3, Fable P2-8, partly resolved).
- **Evidence:**
  - `withGone` skips every non-fleet incident (`alertsignals.go:336`).
  - The step loads settings and connectors for the fleet scope only (`internal/console/alertengine_pass.go:185-192`).
- **Scenario:** in an account scope, a switched-off app or an unassigned copy never gets its Gone signal, so the member stays for ever.
- **Fix:** add per-scope gone handling and per-scope settings and connectors to §5.2, marked slice 2.

**P2-5. §3.2 and §7: grouping is not decided, and the engine's default hides the second app.**
- **Family:** new, incident grouping for independent subjects.
- **Problem:** an incident is one (scope, rule) (`alertengine.go:9`), so every app on the deployment is a member of one fleet `app_errors` incident.
- **Evidence:** a member joining an incident younger than 30 minutes sends nothing, and later joins send at most one update an hour (`alertengine.go:78-81`, `:273-276`).
- **Scenario:** app X crosses at 12:00 and fires at 12:05. App Y starts failing every request at 12:10 and joins silently. The operator is never told about Y until the 24-hour reminder. One chronically noisy app keeps the incident open and mutes the rest, which undercuts slice 1's "switch on, point at Slack".
- **Fix:** use the per-subject rule shape that already exists (`alertRuleKind`, `alertsignals.go:861-869`): `app_errors@<account>/<app>`, and `copy_unhealthy@<account>/<app>` with the copies as members. Name the engine change this needs: `covered` and `alertConsoleRules` are keyed by the full rule name today (`alertsignals.go:339-340`).

## P3 (follow-up list)

- **§3.2 merge rule:** with no hub reading `running`, use the newest `not_running_since`, not the oldest. Otherwise a hub that never held the tunnel makes a two-minute failure look weeks old. Hub HA part 2 is not in this code, so nothing fires today.
- **§3.3 new copy:** a new copy on a box whose tunnel is not yet connected reads `down` from job start (`replicaprober.go:161-163`, `:178-180`) and fires N minutes after assignment. Say so.
- **§4.1 attribution:** say which app is counted for:
  - a prefix served on another box (`servePathRemote`, `internal/edge/edge.go:2603`);
  - a login POST re-resolved by `next`;
  - a linked request (`ServeLinked`, `edge.go:2127`), which is not listed among the skipped deliveries.
  
  Door calls are not visitors, so "counted where they entered" reads wrong for them.
- **§4.2 and §4.3 truncation:**
  - The same window can be truncated differently in successive heartbeats. State that the first complete write wins.
  - Above 300 active apps on a box, apps outside the top rows are unjudgeable for good. Show abandoned intervals on the rule page.
- **§4.2 size:** `not_running_since` and empty windows are not trimmable, so "can never make a heartbeat unreadable" holds only for the rows. The measured size of the largest live hub heartbeat is still owed (Fable R1 P3).
- **§4.3 storage:** state the retention for `alert_app_crossings` and `alert_app_intervals`, and that a failed crossings read leaves the rule uncovered.
- **§9 budget:** ingest writes console.db every 5 minutes for ever, even when idle (coverage rows, `GeneratedAt`). An idle pass writes nothing there today. I did not verify what replication does with that; state it either way.
- **§5.1 and §7 defaults:** say what happens when a whole rule is switched off with an incident open, and what existing apps default to when slice 2 lands.

## Brief questions without a finding

- **Q1, copy source:** the hub heartbeat is the right and sufficient source. With `not_running_since` on the job I found no restart, swap, eject or reconnect path that fires inside N, and none that leaves a dead copy silent past the 15-minute cap. The graceful-shutdown tunnel drain lasts seconds.
- **Q2, forged windows:** only root heartbeats are evidence, so the §4.3 trust paragraph is enough.
- **Q4, thresholds and no traffic:** coherent.
- **Q6, slice 1:** stands alone once the P2s are in. Confirm with the asker that their visitors enter through root boxes, since direct managed-fleet ingress is uncounted (§4.1's stated limit).
