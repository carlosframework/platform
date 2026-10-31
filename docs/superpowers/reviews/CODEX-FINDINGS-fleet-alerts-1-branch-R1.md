Reviewed `6f28faaeeedfc41488f699d681678e7e87c12490` against the brief’s base. No files changed, no subagents spawned, and no Go test suites run.

1. **P1 — Tasks 6/10: testing a connector overrides the recipient’s unsubscribe.**

   Unsubscribe leaves `confirmed_at` intact. `sendTestAlert` accepts that confirmation, sends immediately, then clears both the suspension and unsubscribe marker. A recipient who stopped alerts can therefore be resubscribed by an operator without confirming again. This is the unsafe part of R-35.

   **Evidence:** [alertstore.go:1207](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertstore.go:1207), [alertnotify.go:882](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnotify.go:882), [alertnotify.go:917](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnotify.go:917), [alertstore.go:706](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertstore.go:706). The existing [test explicitly expects this bypass](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertpages_test.go:643). An in-memory execution of the production SQL confirmed it.

   **Fix:** Distinguish delivery-failure suspension from recipient withdrawal. A successful test may repair the former; the latter requires fresh recipient confirmation before tests or ordinary alerts resume.

   **Fault family:** Recipient consent and unsubscribe authority.

2. **P1 — Tasks 4/8: interrupted key-loss recovery can silently disable every sealed connector.**

   After a replica-only restore, the first process creates a replacement key. If it exits before marking existing connectors, the next process sees an existing key and sets `reentryPending=false`. Old ciphertext cannot decrypt, but the drain only holds it with category `seal`. Neither `NeedsReentry` nor `sealErr` becomes set: no `seal_key` incident fires, and confirmed connectors still display **On**.

   **Evidence:** [alertengine_pass.go:228](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:228), [alertengine_pass.go:170](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:170), [alertengine_pass.go:200](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:200), [alertnotify.go:644](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnotify.go:644), [alertpages.go:396](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertpages.go:396).

   **Fix:** Reconcile decryptability on startup regardless of whether the key was just created; persist re-entry state for incompatible ciphertext. Add a restart witness between key creation and marking.

   **Fault family:** Durable recovery and truthful connector health.

3. **P2 — Task 7: Gone can still end a flapping hold early.**

   Consider a flapping group containing A and B. A stops after firing continuously for over an hour; B remains firing, then disappears a minute later. A has already left `Members`, and its last fire has aged out of `recentFires`. The reconstruction finds no retained member and closes immediately, although A has been clear for only a minute.

   **Evidence:** [alertengine.go:196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine.go:196), [alertengine.go:209](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine.go:209), [alertengine.go:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine.go:229).

   **Fix:** Preserve the quiet-hold obligation explicitly instead of reconstructing it from fire timestamps. Cover this timeline with the hold invariant.

   **Fault family:** Flapping hold survives membership removal.

4. **P2 — Task 8: stale heartbeat data is treated as certificate removal.**

   `aliasReadingsFrom` excludes stale boxes, but `heartbeatBoxSignals` still marks certificate coverage complete. An expiring certificate reported only by that box receives Gone, closes, then fires again when heartbeat freshness returns—even though it never renewed.

   **Evidence:** [apidomains.go:1663](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/apidomains.go:1663), [alertsignals.go:396](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:396), [alertsignals.go:404](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:404), [alertsignals.go:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:274).

   **Fix:** Preserve unknown certificate subjects when their reporting boxes are stale. Emit Gone only when adequate fresh coverage establishes removal.

   **Fault family:** Missing evidence must not clear an incident.

5. **P2 — Task 8 / §9: error fallbacks violate the conditional-read contract.**

   A failed conditional GET falls through to an unconditional GET. A failed `ListMod` causes another LIST. Persistent failures therefore add requests on every affected pass. The exact five-cycle test correctly checks healthy steady state, but does not cover these paths.

   **Evidence:** [alertsignals.go:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:77), [alertsignals.go:90](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:90), [alertsignals.go:178](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:178), [alertengine_pass_test.go:169](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass_test.go:169).

   **Fix:** Propagate errors from supported conditional/list-with-mtime operations rather than retrying through unconditional alternatives. Assert the request multiset under failures too.

   **Fault family:** Bounded bucket requests.

6. **P2 — Tasks 6/10: switching a rule Off does not stop queued deliveries.**

   Disabling a rule prevents new outbox rows, but existing retries remain deliverable. For example, a failed fire can arrive hours after the operator switches the rule Off. The page explicitly promises that an off rule sends nothing.

   **Evidence:** [alertengine_pass.go:307](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:307), [alertnotify.go:500](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnotify.go:500), [alertpages.go:122](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertpages.go:122).

   **Fix:** Recheck rule enablement before sending queued incident messages, with a defined cancellation policy for unsent rows. Verify disablement while a retry is pending.

   **Fault family:** Current notification controls govern pending delivery.

7. **P2 — Task 11: documentation copy approval remains unrecorded.**

   The ledger explicitly defers README/roll-note copy review; the supplied Luna result covers the earlier copy deck. At the pinned commit, the documentation has landed without a recorded resolution of that approval gap.

   **Evidence:** [progress.md:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/.superpowers/sdd/2026-10-30-fleet-alerts-1-engine-connectors/progress.md:139), [LUNA-COPY-RESULT-fleet-alerts-1.md:1](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/notes/LUNA-COPY-RESULT-fleet-alerts-1.md:1).

   **Fix:** Complete and record the required copy review for the new documentation; retain the already approved application copy.

   **Fault family:** Required publication review.

8. **P3 — Task 8: the retired-watcher guard is not empty.**

   The required search still finds `StartAlertWatcher` in a census comment.

   **Evidence:** [fleet_alerts_census_test.go:6](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/provision/fleet_alerts_census_test.go:6).

   **Fix:** Describe the historical rename without the retired identifier.

   **Fault family:** Validation guard hygiene.

**Census verdicts**

These approve the root-read classifications and envelopes, not the branch’s overall readiness.

| Class / entry | Verdict and basis |
|---|---|
| Body: `statusLoop` | **Approve.** [agent.go:4348](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/agent.go:4348) passes the effective UID to the status probe; the forecast uses the in-memory ring. Existing read sites retain their disposition. |
| Body: `CollectBox` | **Approve.** [snapshot.go:1156](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/status/snapshot.go:1156) adds private metrics projection, without new authority or reads. |
| New: `engineBeatLstat` | **Approve `legacy/accepted-legacy`.** [enginebeat.go:76](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/enginebeat.go:76) refuses root; construction returns nil, and the nil watch never reaches Lstat. Production wiring supplies `os.Geteuid()` at [metrics_loop.go:886](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/metrics_loop.go:886). |
| Envelope: `.` | **Approve.** CLI changes format reported alert/backstop state only. |
| Envelope: `internal/alerting` | **Approve.** Slack formatting and redirect refusal do not introduce a new endpoint source or root-read authority. |
| Envelope: `internal/host` | **Approve.** The ring is memory-only; `readDiskBytes` uses the existing `diskBytes(dataDir())` probe path. Beat access is root-refused. [metrics_loop.go:567](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/metrics_loop.go:567) retains incident delivery to box sinks. |
| Envelope: `internal/metrics` | **Approve.** Forecast and rule evaluation are pure calculations; environment parsing adds no filesystem authority. |
| Envelope: `internal/status` | **Approve.** Additive private heartbeat fields and delivery-state predicates. |
| Other classes | No changed `sites`, `reads`, `quiet`, `removed`, `left`, or `other` entries proposed. |

The retained legacy helpers still serve `claim_runtime.go` and `storenotify.go`. Dashboard population uses `firingMembers()`. Incident changes, fires and outbox rows commit together; cutover and address seeding have transactional durable markers. HostClaim refusal precedes engine store access. I found no additional outbound-address or token-action bypass.

**Deferred-minor triage**

Line numbers refer to the [build ledger](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/.superpowers/sdd/2026-10-30-fleet-alerts-1-engine-connectors/progress.md). “Follow-up; addressed” means no remaining merge requirement.

| Ledger line | Disposition |
|---|---|
| 35 — forecast complexity | **Follow-up.** Production ring caps inputs at 360. |
| 36 — sparse-sampling step edge | **Follow-up.** Add sparse/jittered witnesses before changing the estimator. |
| 37 — stale/future/zero-size points | **Follow-up.** Production guards cover stale and zero-size samples; future timestamps merit hardening. |
| 38 — forecast tests/comments | **Follow-up.** |
| 42 — wiring/stalled-sampler tests | **Follow-up.** Production wiring is present. |
| 48 — Slack wording, probe comment, local UID guard | **Follow-up.** Wording/probe use addressed; production root guard is sufficient. |
| 50 — hostname in box DNS errors | **Follow-up.** Connector secrets’ path/query are not exposed by that case. |
| 56 — retention | **Follow-up.** |
| 58 — census wording/app-name snoozes | **Follow-up.** Account/app alerts remain deferred. |
| 59 — token RowsAffected and store/test minors | **Follow-up.** RowsAffected is now checked; remaining items are hardening. |
| 60 — atomic confirmation | **Follow-up; addressed.** |
| 65 — cancellation health | **Follow-up; addressed.** |
| 68 — URL-error copy | **Follow-up; addressed.** |
| 70 — URL normalization, test lock, address refusals, error categories | **Follow-up.** |
| 76 — scope links/token retention | **Follow-up.** Fleet-only production scope today. |
| 80 — drain row errors, test charging, coverage, target timing | **Follow-up.** |
| 82 — drain bounds/backoff/diagnostics | **Follow-up.** |
| 90 — flap timestamp precision | **Follow-up.** |
| 93 — Gone/flap hold, subjectless clear, joiners | **Must fix before merge:** Gone/flap hold, finding 3. Remaining items: **follow-up**; subjectless copy is addressed. |
| 95 — simulation coverage/comments | **Follow-up.** Add the concrete hold witness with finding 3. |
| 104 — certificate staleness, request fallbacks, seal recovery, copy/RED evidence | **Must fix before merge:** findings 2, 4 and 5. Copy issues addressed; RED-run history is **follow-up**. |
| 110 — job cadence, first-pass drain delay, notes | **Follow-up.** |
| 112 — deleted connector’s seed marker | **Follow-up.** Consistent with R-24. |
| 126 — copy-test gaps/map/wording/deck flags | **Follow-up.** |
| 131 — expired confirmation resend, limit charging, public rate limit | **Follow-up.** |
| 134 — name bounds, duplicate IDs, polish, tests/file size | **Follow-up.** Duplicate IDs are deduplicated by storage. |
| 139 — CLI suffix/documentation review | **Must fix before merge:** finding 7. CLI suffix is addressed. |
| 142 — envelope justifications | **Follow-up.** The verdicts above supply them for the review record. |

**NOT READY:** P1 findings 1 and 2 block merge.