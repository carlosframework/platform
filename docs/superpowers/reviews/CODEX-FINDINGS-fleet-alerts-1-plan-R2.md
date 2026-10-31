- R1 #1, P1 — **Resolved:** proxy disabled; send-time URL validation and address normalization specified.
- R1 #2, P1 — **Resolved:** URL-free errors at the HTTP boundary, with storage/log witnesses.
- R1 #3, P1 — **Partly resolved:** final-component symlinks refused; the root trust boundary remains unsafe.
- R1 #4, P1 — **Resolved:** seeded recipients’ operator status is checked before queued sends.
- R1 #5, P1 — **Resolved:** unconfirmed email test sends are refused.
- R1 #6, P1 — **Resolved:** atomic incident/outbox commit and explicit at-least-once delivery.
- R1 #7, P1 — **Resolved by cut:** HostClaim deployments are excluded.
- R1 #8, P1 — **Resolved:** no-growth and insufficient-data verdicts are distinct.
- R1 #9, P1 — **Resolved:** flap history survives incident closure.
- R1 #10, P1 — **Resolved:** the first notification waits five minutes.
- R1 #11, P1 — **Resolved:** membership comes from heartbeat objects.
- R1 #12, P1 — **Resolved by cut:** box thresholds remain read-only.
- R1 #13, P1 — **Partly resolved:** watcher removal still leaves incompatible consumers and tests.
- R1 #14, P1 — **Resolved:** the record-write census selects the new inventory.
- R1 #15, P2 — **Partly resolved:** conditional reads are covered; their complete request count is not.
- R1 #16, P2 — **Resolved:** token action, target, expiry and replay rules are specified.
- R1 #17, P2 — **Resolved:** Slack has a confirmation-link completion step.
- R1 #18, P2 — **Partly resolved:** durable one-off records lose required identity and message data downstream.
- R1 #19, P2 — **Partly resolved:** key-loss handling is covered; cutover preserves only the all-recipients-notified case.
- R1 #20, P2 — **Resolved:** controlled growth, warm-up, scoped approval and commit-before-push are specified.

Reviewed `5e17b11ab7163e18dd4ef64dc21caace964c5f3d` against `c24e7a04`. No files changed; no tests run. **Plan** below means [the revised implementation plan](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md); **Spec** means [the approved design](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md).

1. **P1 — Task 3: the heartbeat read still crosses the root trust boundary.** Carries R1 #3.

   **Evidence:** Plan:177 anchors `OpenTrustedFileFrom` at `filepath.Dir(path)`. [file_linux.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/rootstate/file_linux.go:48) opens that anchor by pathname: `O_NOFOLLOW` protects its final component, not preceding components. Lines 54–61 derive trust from whichever owner that open finds. Root-run agents remain supported at [agent.go:2516](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/host/agent.go:2516). [AGENTS.md:359](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/AGENTS.md:359) also rejects new root opens through agent-writable inputs.

   **Failure:** A symlink above the selected anchor is followed. Even without a symlink, the proposed root path accepts a regular file written by the console user; calling it “trusted” does not satisfy the census rule.

   **Fix:** Prefer refusing this backstop in root mode before any path lookup, with an operator-visible explanation. If root-mode coverage is required, choose an explicit privilege boundary before implementation. Test ancestor substitution as well as the final-file symlink.

   **Fault family:** Root filesystem traversal.

2. **P1 — Task 8: watcher removal still leaves compilation failures and a contradictory claim probe.** Carries R1 #13.

   **Evidence:** Plan:398–408 removes `alertPass` and enumerates migrations, but [opdashboard_test.go:147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/opdashboard_test.go:147) still calls it. [jobs_test.go:188](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/jobs_test.go:188) also needs migration beyond the named registry entry. Separately, Plan:408 requires an incident row from the claim-worker probe, whose fixture sets `HostClaim: true` at [claim_invariant_world_test.go:521](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/claim_invariant_world_test.go:521).

   **Failure:** The prescribed removal leaves the console tests uncompilable. Enforcing the accepted HostClaim cut also makes the prescribed incident-row probe fail.

   **Fix:** Include every remaining caller in the migration. Change the HostClaim probe to assert refusal, explanatory status and zero engine effects; test successful incident creation in a non-HostClaim fixture.

   **Fault family:** Buildable task integration.

3. **P1 — Task 3: an engine that never writes its first heartbeat is never reported.** New.

   **Evidence:** Plan:181–184 fires for a missing file only “after it was once seen.” Plan:448 writes the file only at the end of an engine pass. Spec:434–436 requires paging when the engine has not written its heartbeat for ten minutes.

   **Failure:** Enable the backstop on a fresh installation or replica-only restore, then let the engine fail before completing its first pass. The beat remains absent forever, and `engine_silent` never fires.

   **Fix:** Start a bounded grace period when the configured backstop is armed, independent of whether a beat was previously observed. Return distinguishable missing/untrusted/future/fresh states instead of only `ok`, and test a never-created beat and an agent restart while it remains absent.

   **Fault family:** Backstop liveness.

4. **P2 — Task 8: the request-budget witness does not bound all GET counts.** Carries R1 #15.

   **Evidence:** Plan:469 specifies conditional headers, exact LIST counts and one fleet-summary GET. It does not assert the number of alert-object or heartbeat GETs. Plan:52 and Spec:455–462 constrain request volume, not only response-body reuse.

   **Failure:** Fetching every alert or heartbeat twice still satisfies the listed assertions if both requests are conditional.

   **Fix:** For a fixed fixture with A alert objects and B heartbeat objects, assert the complete five-pass request multiset: `5A` alert GETs, `B` heartbeat GETs, one summary GET and the stated LISTs. Reject additional requests.

   **Fault family:** Store-request accounting.

5. **P2 — Tasks 4, 7 and 8: one-off consumption loses data needed for delayed notification.** Carries R1 #18.

   **Evidence:** Plan:222 stores one-off `id`, `at`, `title` and `body`. `AlertStepInputs` returns `[]alertOneOff` at Plan:229, but that type at Plan:423 contains neither ID nor timestamp. `CommitAlertStep` requires consumed IDs at Plan:228. The signal and incident types at Plan:365 and Plan:226 also provide no durable home for the title/body while the first message waits five minutes.

   **Failure:** The caller cannot identify returned rows for consumption through the specified interface. Consuming them before the grouping deadline also discards details such as the account, app and conflicting address from an egress alert; those details exist in [egressfleet.go:448](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/egressfleet.go:448).

   **Fix:** Return stored one-off records with their IDs and timestamps. Preserve their notification details transactionally until the initial outbox message is created. Test a restart between consumption and the grouping deadline.

   **Fault family:** Durable signal identity.

6. **P2 — Task 8: cutover collapses per-recipient history into one bit.** Carries R1 #19.

   **Evidence:** Plan:437 imports only currently firing rules already reported to every operator. The existing watcher deliberately records delivery separately per recipient at [alertwatch.go:215](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertwatch.go:215). Plan:434 describes first-run initialization without a durable cutover-completed marker.

   **Failure:** If one operator received the fire and another did not, cutover sends another fire to both. A clear pending at cutover is omitted because the rule is no longer firing. Reapplying old `alert_seen` state after a later restart can also suppress a new episode.

   **Fix:** Make cutover a durable, transactional, one-time migration. Preserve outstanding fire and clear deliveries per recipient, including mixed-success histories. Add those cases and a second-start witness.

   **Fault family:** Restore and rollout continuity.

7. **P2 — Tasks 6 and 8: confirmation is not enforced for explicitly subscribed Slack/webhook connectors.** New.

   **Evidence:** Plan:325–328 requires the drain to check confirmation only for email. Plan:445 restricts the fallback connector list to confirmed connectors, but states no equivalent restriction on explicit rule subscriptions. Spec:149–154 requires verification before first use.

   **Failure:** A Slack connector awaiting its confirmation click can be explicitly subscribed and receive ordinary incidents. The same gap permits an unverified webhook subscription.

   **Fix:** Require confirmation for ordinary deliveries of every connector kind at the shared drain boundary. Allow only the narrowly defined verification messages before confirmation. Test explicit subscriptions and queued retries.

   **Fault family:** Connector verification lifecycle.

8. **P2 — Task 6: the webhook payload omits required message content and snooze links.** New.

   **Evidence:** Plan:321 defines `What`, `HowLong`, `WhatToDo` and `SnoozeURL`, but the explicit webhook shape at Plan:323 omits them. Spec:297–299 requires every message to explain the problem, time remaining and action, and provide a scoped snooze link.

   **Failure:** A disk-forecast webhook reports the rule and members without the promised ETA, action or snooze capability.

   **Fix:** Include these fields in the versioned webhook body and verify their values and token scope through a signed delivery test.

   **Fault family:** Notification content contract.

Stopping rule 2 now applies to **root filesystem traversal** and **buildable task integration**, which remain outstanding across R1 and R2. Do not start a third patch cycle without choosing the prescribed approach. For the root read, I recommend refusing root-mode execution up front; the alternatives are cutting the local-file backstop or defining one enforced privilege boundary with a guard test.

**NOT READY**