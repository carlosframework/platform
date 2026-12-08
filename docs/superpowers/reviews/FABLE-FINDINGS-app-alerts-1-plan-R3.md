**Verdict: READY AFTER FIXES.** No P1, three P2s (one carried, two new), four P3s. Checked against the code at a1aaf604d; no tests run, no files edited.

## Round-2 status

Astra P1:
1. Filtered fresh reporter counted as absent: resolved (`copyReporters` runs before `activeStatusRows`, with a test).
2. Prober created after shutdown began: resolved (sticky `e.replicaStopping`, with a test).
3. Purged app rejoins: resolved (`copyAdmitted` on every candidate, `LiveApps`).
4. Queued "now also" identity: ruled out by P2-C.
5. Clear lost before the receipt check: ruled out by P2-C (queue and drain unchanged).
6. Simulation demands a forbidden fire: resolved (liveness on the observed reading, three witnesses).

Astra P2:
1. C17 mislabels the unmarked tier: resolved (size test, last diagnostics kept on a failed LIST).
2. Keys reach display paths: partly; carried as P2-2.
3. Incomplete listing metadata: resolved (listings only from a complete reading).
4. Fallback tests built from the stripper: resolved (capture first).
5. Size evidence: resolved (33,887 bytes measured, formula given).
6. Form races removal: resolved (`SetAppRuleForLiveApp`).
7. Context and code-health: partly; see P3-2.

Fable P2:
1. Raw member keys in messages: partly; carried as P2-2.
2. Dropped fire leaves an unannounced incident: ruled out by P2-C.
3. Measured size: resolved.

## P2

**P2-1. Task 5: a per-app "on" under a fleet row that is off never sends.**
- **Problem:** the plan says "Queue and send are unchanged", and `alertEmitRows` is not in the file list. That function drops every emit whose kind has a scope row with `enabled` false.
- **Evidence:** `internal/console/alertengine_pass.go:348-350`. `handleAlertRuleSave` writes such a row whenever the operator saves the rule card unticked (`alertpages.go:748`, `:786`).
- **Failure:** an operator saves the fleet rule off (to set N or connectors), then switches `shop` on. The incident opens and is marked notified, and nothing is queued. `TestCopyUnhealthyPerAppOnUnderFleetOff` ("fires and sends") cannot pass as the Interfaces block is written.
- **Fix:** add `alertEmitRows` to the task. For `copy_unhealthy` it skips the scope-off test, because members are already admitted. Say what a whole-rule switch-off does to the clear (with the gate skipped, it sends), and add that test (spec §5.1 last bullet).
- **Family:** effective setting per member. New.
- **Why not P1:** the named test fails as written, but it points straight at a one-line fix and needs no redesign.

**P2-2 (carried: Astra R2 P2-2, Fable R2 P2-1). Task 5: clear and update messages still print raw member keys.**
- **Problem:** the display copy relabels `Subject` and `Members` only. `What` is formatted at queue time from the raw members.
- **Evidence:** `alertengine_pass.go:420-422` (clear joins `in.Members`), `:447` (update joins `em.Joined`). `TestCopyUnhealthyMessagesShowLabels` covers fires only.
- **Failure:** a clear reads "No further reports of … on acct/shop/shop.example.com, acct/blog/blog.example.com."
- **Fix:** `alertEmitNote` passes copy members and joined names through `copyMemberLabel` when it builds `What`. Extend the test to clear, update and reminder through all three senders.
- **Family:** operator-visible incident identity. Repeated.

**P2-3. Tasks 3 and 5: listings of copies that are not admitted are never deleted.**
- **Problem:** Task 3 says `copySignal` removes listings (rule 3). Task 5 sends only admitted copies through `copySignal`, yet writes a listing for every complete reading "whatever the app's setting".
- **Evidence:** plan lines 176, 228, 230.
- **Failure:** the rule is off by default, so on most deployments every copy placement ever seen leaves a row in `alert_copy_listings` for good. A purged app's rows stay too, and `CopyListings` loads them all each pass.
- **Fix:** every listed copy gets a verdict from `copySignal`; admission gates only the signal. A `copyGone` verdict drops the listing whether or not the app is admitted. Add a test: app off, copy unassigned, listing gone after the hub's next complete omission.
- **Family:** evidence for copy removal and app lifetime. New.

## P3 (follow-up list)

- **Task 5:** name `feedAlertsNow` (`alertengine_pass.go:632`) in the file list. It looks up `alertConsoleRules[in.Rule]` by full name, so a missed edit shows copy members as boxes on the dashboard.
- **Task 5:** `CommitAlertStepWith` has no `ctx` in its signature, against the plan's own constraint. The moved body's `Begin` and `Exec` have ratchet allowances only under `CommitAlertStep` (`.amadan/code-health.tsv:1406-1407`).
- **Task 5:** `copyDiag` needs each body's length, but `readBoxReport` returns only the decoded box (`alertsignals.go:166-179`). Say it comes from `r.cache[key].body`.
- **Task 3:** `MoveApp` (`store.go:2680`) leaves `alert_app_rules` under the old account. Spec §4.4 defers moves to 1b; note it there.

## Checked and sound

- **Task 1:** `noteRunning` covers every `State` write (`reset`, both `connection` branches, the stale return, the final state, `Eject`, `EjectConn`). `current.sample = c` is at `replicaprober.go:286`. A prober made at `edge.go:1279` stays unsynced until `:1722`. Both shutdown paths call `beginShutdown` (`edge.go:5823`, `:6086`).
- **Task 2:** `WriteBox` is the only heartbeat writer (`agent.go:5160`, `dryrun.go:430`); it has no size cap today, so the last tier is today's behaviour. The budget test's uses are at `replica_request_budget_test.go:421-493`.
- **Task 3:** `forgetAppTx` serves purge and unlink (`store.go:2434`, `links_store.go:500`). `Route.Account` is the account sqid (`apex.go:344`), so the `LiveApps` keys match copy keys.
- **Task 4:** rules 0 to 6 match spec §3.3; `starting` never fires. The simulation's direct safety checks would catch a wrong rule shared with the model.
- **Task 5:** `withGone` treats a `copy_unhealthy@` rule as a box rule read every pass (`alertsignals.go:340-343`), so `keepMissing` on every pass is needed, and the plan sets it. `AlertIncidentRuleOff` joins on the full rule name, consistent with P2-C.
- **Task 6:** gate order is POST, operator, CSRF (`alertpages.go:481`).
- **Task 7:** the four packages cover every root-binary change.
- **Missing tasks:** none beyond the tests named in P2-1 and P2-3.
