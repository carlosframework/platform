Reviewed commit `84997183390cc068c97dd7e47607bcbc8d0ae392` against base `c24e7a04`. No files changed; no test suites run.

References to **Plan** below mean [2026-10-30-fleet-alerts-1-engine-connectors.md](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md). **Spec** means [2026-10-30-fleet-alerts-and-traffic-design.md](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md).

1. **P1 — Task 5: `Dialer.Control` alone does not enforce the outbound boundary.**  
   **Evidence:** Plan:235–249 specifies the dial check but never disables proxies. Go’s transport connects to the proxy address when one is configured ([transport.go:2079](/usr/local/go/src/net/http/transport.go:2079)).  
   **Failure:** With `ProxyFromEnvironment`, an allowed public proxy resolves and connects to the destination; `Control` checks only the proxy. A connector can therefore reach a forbidden destination through it.  
   **Fix:** Require `Transport.Proxy = nil`, validate scheme and port on every send, normalize mapped addresses before checking, and specify the production source of fleet addresses. Test proxy environment variables through the production client.  
   **Fault family:** Outbound destination enforcement.

2. **P1 — Tasks 4–6: transport errors can defeat connector sealing.**  
   **Evidence:** Plan:181 stores `last_error`; Plan:239 returns a POST error; Plan:267 passes delivery errors to `FinishDelivery`. HTTP client errors contain the request URL ([client.go:622](/usr/local/go/src/net/http/client.go:622)), and `url.Error.Error()` prints it ([url.go:39](/usr/local/go/src/net/url/url.go:39)).  
   **Failure:** A timeout or TLS failure exposes the Slack secret in plaintext error storage, replicas, logs or job status.  
   **Fix:** Sanitize errors at the HTTP boundary into URL-free error categories. Test a failed request with a distinctive secret against database contents, rendered errors and captured logs.  
   **Fault family:** Connector-secret confidentiality.

3. **P1 — Task 3: the heartbeat read follows console-controlled symlinks.**  
   **Evidence:** Plan:163 prescribes `os.Stat` on the env-named path; Plan:345 puts it beside console.db. Root-run agents remain supported ([agent.go:2519](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/agent.go:2519)). AGENTS.md:359–364 explicitly rejects new root follows through agent-writable inputs.  
   **Failure:** Replacing the heartbeat with a symlink makes a root-run agent inspect another inode. Merely recording this on the census card does not make it acceptable.  
   **Fix:** Define an anchored, no-symlink metadata read, including parent-directory handling. Reject invalid file types and future timestamps; define missing/unreadable heartbeat behavior. Test these through `alertTick`.  
   **Fault family:** Root filesystem traversal.

4. **P1 — Task 8: seeded connectors outlive operator authorization.**  
   **Evidence:** Plan:347 seeds confirmed connectors once; Plan:342 subsequently selects confirmed fleet connectors. Today recipients are rederived from `Operators()` on each pass ([alertwatch.go:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch.go:167)); revocation changes only the user’s operator bit ([store.go:2499](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/store.go:2499)).  
   **Failure:** A revoked operator continues receiving private fleet alerts through their seeded connector.  
   **Fix:** Identify automatically seeded personal connectors explicitly and recheck recipient authorization before delivery, including queued retries. Test revocation after queuing.  
   **Fault family:** Fleet-information authorization.

5. **P1 — Tasks 6 and 10: the test-send door bypasses the stated opt-in boundary.**  
   **Evidence:** Plan:268 exposes `sendTestAlert(scope, id)` for connectors; Plan:397 exposes its POST route. The only unconfirmed-delivery witness, Plan:413, exercises an engine pass.  
   **Failure:** An operator adds an arbitrary unconfirmed email address and repeatedly invokes `/test`, sending messages beyond the confirmation allowance without recipient consent.  
   **Fix:** Enforce confirmation eligibility inside the shared sender/test-send boundary. Unconfirmed email may receive only a rate-limited confirmation. Add an HTTP-route test covering repeated test sends.  
   **Fault family:** Recipient consent and confirmation limits.

6. **P1 — Tasks 4, 7 and 8: incident persistence and delivery queuing are not atomic.**  
   **Evidence:** Plan:191 defines separate `SaveIncident` and `QueueDeliveries` operations; Plan:342 runs them sequentially. Plan:307 tests only feeding an in-memory result back into the pure function.  
   **Failure:** A crash after saving a clear but before queuing it loses the clear permanently. A successful external send followed by a crash before `FinishDelivery` can repeat the message.  
   **Fix:** Commit incident transitions and uniquely identified outbox entries in one transaction. Test failures between persistence operations and across database reopen. State the unavoidable ambiguous-send behavior for destinations without idempotency support; the present no-duplicate guarantee is stronger than the mechanism.  
   **Fault family:** Durable notification transitions.

7. **P1 — Task 8: a claim worker is not a fleet-wide single runner.**  
   **Evidence:** Plan:332 relies on `RunClaimWorker` and `s.jobs.Run`. Registration only attaches context ([claim_workers.go:35](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/claim_workers.go:35)); execution simply calls the handler ([claim_workers.go:57](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/claim_workers.go:57)). The serve lock protects one database path ([main.go:310](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/cmd/console/main.go:310)).  
   **Failure:** Two claim-mode consoles with separate databases both observe the same fleet transition and send it.  
   **Fix:** Specify and enforce one fleet-wide engine owner, including ownership transfer and preservation of incident state and seal-key availability. Add a two-console witness.  
   **Fault family:** Fleet-wide notification ownership.

8. **P1 — Task 1: a disk forecast cannot clear after growth stops.**  
   **Evidence:** Plan:83 returns `ok=false` for a nonpositive slope; Plan:98–100 says a nil ETA preserves firing state. Spec:581 requires deletion to clear the forecast.  
   **Failure:** A firing forecast followed by deletion or sustained flat usage eventually produces no ETA and remains firing indefinitely.  
   **Fix:** Distinguish insufficient data from valid evidence of no growth. Define the latter as a clearing observation without serializing infinity, and test deletion/flat usage through the ring and evaluator together.  
   **Fault family:** Forecast clearing semantics.

9. **P1 — Tasks 4 and 7: flapping history disappears between incidents.**  
   **Evidence:** Plan:191 loads `OpenIncidents`; Plan:291 accepts open incidents; Plan:293 closes ordinary incidents immediately when every member clears. Plan:294 requires three fire times within an hour.  
   **Failure:** Fire → clear → fire → clear creates separate incidents. Once each closed incident drops out of the input, the next episode cannot count earlier cycles.  
   **Fix:** Persist and load recent transition history independently of open incidents, or retain explicit rule/subject cycle state. Test three cycles through the production store, including a restart between cycles.  
   **Fault family:** Flapping suppression across incident lifetimes.

10. **P1 — Tasks 7 and 8: immediate delivery contradicts five-minute grouping.**  
    **Evidence:** Plan:352 expects a POST on the first engine pass. Plan:292 joins subsequent members, while Plan:296 permits updates only after 30 minutes. Spec:259–263 requires one message listing members that fire within five minutes.  
    **Failure:** Box A fires at minute zero and is sent immediately. Boxes B–E join over the next four minutes, but the recipient never receives the promised grouped list.  
    **Fix:** Persist a pending initial notification until the grouping deadline, then send the accumulated members. Test staggered arrivals across separate passes and a restart inside the window.  
    **Fault family:** Notification grouping.

11. **P1 — Task 8: `alerts/boxes/` is not a box-membership registry.**  
    **Evidence:** Plan:336 limits `box_silent` to boxes listed there. The producer writes an alert object only when an event occurs ([metrics_loop.go:525](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/metrics_loop.go:525)); the existing watcher explicitly recognizes an empty prefix as “no box has ever published an alert” ([alertwatch.go:115](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch.go:115)).  
    **Failure:** A previously healthy box dies without ever having fired a rule. It has heartbeat history but no alert object, so `box_silent` never fires.  
    **Fix:** Derive monitored membership from the fleet inventory and define retirement separately from alert-object disappearance. Test a never-alerted box going silent.  
    **Fault family:** Fleet liveness membership.

12. **P1 — Tasks 2, 4, 8 and 10: editable box thresholds have no path to evaluation.**  
    **Evidence:** Plan:178–190 stores console thresholds; Plan:399 exposes editing. Box rules are loaded from environment once ([metrics_loop.go:847](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/metrics_loop.go:847)). The engine consumes already-evaluated rule state.  
    **Failure:** An operator changes the disk forecast threshold, but the box continues using its environment/default threshold. The control appears to work while alerts remain unchanged.  
    **Fix:** Specify how settings reach the box evaluator through an existing control path within the request budget. Add a production-path test demonstrating that a saved threshold changes firing behavior.  
    **Fault family:** Configuration-to-evaluation consistency.

13. **P1 — Tasks 2, 6 and 8: the prescribed changes leave compilation failures.**  
    **Evidence:** Three verified conflicts:
    - Changing `readDiskFrac` to return additional values, Plan:110, breaks `sampleProbes.diskFrac func() *float64` ([metrics_loop.go:34](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/metrics_loop.go:34)) and the status caller ([agent.go:4330](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/agent.go:4330)).
    - The new `type alertMessage`, Plan:264, collides with the existing package-level function ([alertwatch.go:340](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch.go:340)).
    - Deleting `alertPass`, Plan:318, leaves calls in [alertwatch_test.go:83](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch_test.go:83), [alertnow_test.go:64](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnow_test.go:64) and other tests.
    
    **Failure:** The named package test commands cannot compile the intermediate/final implementation as written.  
    **Fix:** Preserve a fraction-only wrapper or update every caller, choose a noncolliding message type, and explicitly migrate watcher tests. Also replace the worker probe’s `alert_seen` assertion ([claim_invariant_probes_worker_test.go:121](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/claim_invariant_probes_worker_test.go:121)); renaming its registry key is insufficient.  
    **Fault family:** Buildable task integration.

14. **P1 — Task 10: the new record-write census layer is never selected.**  
    **Evidence:** Plan:391 creates a new inventory layered on `fleetPublicRoutesWriteCensusInventory`, but does not modify the test selecting the inventory. That test still calls the old function ([plan9_b8_census_test.go:369](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/provision/plan9_b8_census_test.go:369)).  
    **Failure:** Changing `NewServer` still fails the required census test; the new fingerprint is unused.  
    **Fix:** Include the census entry-point change in Task 10 and select the new inventory.  
    **Fault family:** Census enforcement wiring.

15. **P2 — Task 8: the budget test misses the expensive pass.**  
    **Evidence:** Plan:353 tests only the second pass. The fifth-pass dependencies include unconditional reads in [view.go:924](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/view.go:924), [fleet.go:292](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/status/fleet.go:292), and another box load through [apidomains.go:1649](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/apidomains.go:1649). `s3fake.Requests()` is only an aggregate counter ([s3fake.go:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/s3fake/s3fake.go:85)).  
    **Failure:** The test passes while every fifth pass violates the stated conditional-read budget.  
    **Fix:** Define conditional cached loaders and shared decoded heartbeat inputs. Assert methods, keys and conditional headers over a complete five-pass cycle, including fleet-summary reads.  
    **Fault family:** Store-request accounting.

16. **P2 — Task 10: public token authorization is underspecified.**  
    **Evidence:** Plan:401–404 specifies random hashed tokens, but Task 4 provides only `confirm_token`; it defines no snooze/unsubscribe token records, action binding, expiry or consumption rules.  
    **Failure:** Implementers must invent whether tokens are interchangeable, reusable, or able to renew a snooze indefinitely. The proposed tests do not establish cross-action or cross-scope isolation.  
    **Fix:** Specify token records bound to action, scope and exact connector or rule/subject; define expiry and replay behavior. Test wrong action, wrong scope, reuse and invalid duration. Ensure every alert email includes its unsubscribe link.  
    **Fault family:** Public-token capability scope.

17. **P2 — Tasks 6 and 10: Slack verification has no completion step.**  
    **Evidence:** Spec:151 requires the person to confirm seeing the test. Plan:396–404 provides creation, testing, deletion and email confirmation, but no Slack acknowledgement operation.  
    **Failure:** Slack either remains unconfirmed forever or is marked confirmed merely because Slack accepted a POST.  
    **Fix:** Add an operator-protected acknowledgement tied to a successful test; specify webhook confirmation on successful signed-test delivery separately.  
    **Fault family:** Connector verification lifecycle.

18. **P2 — Task 8: one-off routing loses structured identity.**  
    **Evidence:** Plan:346 preserves only `(level, subject, body)`, while Plan:349 needs distinct rule IDs and quiet windows. Existing callers carry useful identity outside their formatted text, such as region in [nocapacity.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/nocapacity.go:125) and condition/loss ID in [claim_loss_pages.go:130](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/claim_loss_pages.go:130).  
    **Failure:** Rule selection, grouping and quiet-window assignment depend on parsing prose. Binding package-global callbacks to one `Server` also risks routing another server’s events into it.  
    **Fix:** Use per-server typed adapters carrying rule ID, stable subject key, level and quiet window. Persist one-offs before acknowledging acceptance or draining them.  
    **Fault family:** Durable signal identity.

19. **P2 — Tasks 4 and 8: key-loss and watcher-cutover witnesses are incomplete.**  
    **Evidence:** Plan:205 tests decryption failure and setting a flag, but not the promised operator incident or unreadable-key startup. Plan:342–347 starts new incident state without importing the watcher’s per-recipient `alert_seen` state ([alertwatch.go:279](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch.go:279)).  
    **Failure:** Restore handling may fail silently, and an already-notified standing alert is resent as a new fire during rollout.  
    **Fix:** Specify recovery notification and re-entry behavior end to end, including email-target availability after key loss. Add an explicit cutover migration and tests for already-sent fires, pending recipients and subsequent clears.  
    **Fault family:** Restore and rollout continuity.

20. **P2 — Task 11: the live witness and final gate order are incorrect.**  
    **Evidence:** Plan:442 calls setting the threshold to `100000` “lowering” it and promises a fire after two hours. Plan:83 requires two hours of samples before forecasting, followed by the two-hour hold at Plan:96. Flat usage never qualifies. Plan:444 pushes and gates before the final commit at Plan:445.  
    **Failure:** The live check need not fire, and the checked tip excludes the final changes.  
    **Fix:** Define controlled growth and sufficient warm-up/hold time, with scoped authorization for any required deployment changes. Commit all changes before pushing and checking the exact final tip. Keep the first merge as the complete observable Slack slice.  
    **Fault family:** Valid release evidence.

NOT READY