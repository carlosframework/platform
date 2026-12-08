1. **P1 — Task 4: a failed publication suppresses its own retry.**  
   **Evidence:** [plan:505–519](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:505) records `ContentHash` before `Put`, while [plan:525–531](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:525) schedules publication only when that hash differs or the previous success is 15 minutes old.  
   **Failure:** Immediately after a successful publication, disable an app and fail the next `Put`. The database now contains the new hash, but the bucket still authorizes the disabled key. Subsequent ticks skip the retry until the 15-minute threshold. This contradicts `TestInferencePublishRecordsBeforePut` and `TestInferenceCreditPublishFails`.  
   **Fix:** Persist a pending-publication marker or separate attempted and successfully published revisions/hashes. Clear pending state only after a successful fenced write. Test failure immediately after a recent successful publication.  
   **Fault family:** Durable publication intent must survive failed writes.

2. **P1 — Task 4: registering the publisher does not start it.**  
   **Evidence:** [plan:450–457](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:450) adds registration and a label, but specifies only configuration changes in `cmd/console/main.go`. [claim_workers.go:38–46](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/claim_workers.go:38) merely stores worker functions; actual startup requires calls such as [main.go:971](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/cmd/console/main.go:971).  
   **Failure:** Door-triggered publications work, but production never runs periodic re-signing, orphan cleanup or interrupted-operation recovery. The last authority object eventually expires. Tests directly invoking `StartInferencePublisher` would miss this.  
   **Fix:** Explicitly add `startClaimWorker("StartInferencePublisher")` to console startup and cover its startup and cancellation through the worker harness.  
   **Fault family:** Production worker lifecycle wiring.

3. **P1 — Tasks 4–5: the worker resumes operations before acquiring their required holding.**  
   **Evidence:** [plan:521–529](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:521) orders resume before acquiring `policyWriter`. However, [plan:614](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:614) requires a `policyHolding`, and [plan:662–666](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:662) resumes bundle writes under it. A zero holding is rejected by [policylease.go:237–239](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/policylease.go:237).  
   **Failure:** An interrupted `config` phase cannot resume on a bucket-backed console following the stated ordering; bypassing the check would perform unfenced writes.  
   **Fix:** Acquire a holding whenever unfinished operations or publication require writes, before calling resume, and pass that holding through every attempt. Test an interrupted operation with `cfg.Bucket` set and no existing holding.  
   **Fault family:** Every resumed write must belong to a live writer holding.

4. **P1 — Tasks 4, 6–8: required route and worker inventories are omitted.**  
   **Evidence:** The plan adds ten routes and one worker but omits their claim fixtures and inventory updates. [claim_routes_test.go:28–46](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/claim_routes_test.go:28) requires exact membership in `testdata/claim-routes.txt`; [claim_invariant_test.go:358–368](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/claim_invariant_test.go:358) requires fixtures and probes. Separately, [jobs_test.go:503–506](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/jobs_test.go:503) rejects a worker without a `jobPassFuncs` entry.  
   **Failure:** Implementing the listed file changes leaves these existing gates failing. Task 6’s own `-run 'Svc|Route|Parity'` selection reaches the route census failure.  
   **Fix:** Add the route inventory, applicable mutation fixtures/read probes, and worker function inventory to the responsible tasks, with targeted verification.  
   **Fault family:** Every registered entry must retain the repository’s executable coverage.

5. **P1 — Task 6: alias validation can poison the entire authority projection.**  
   **Evidence:** [plan:744–752](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:744) validates alias and vendor names but provides no model validation or effort-count bound. The consumed signer requires a model matching `^[A-Za-z0-9._:/-]{1,128}$` and at most eight efforts ([authority plan:59–60](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:59)); `Sign` enforces those rules ([authority plan:223–237](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:223)).  
   **Failure:** An empty model, or nine otherwise permitted effort entries, passes the specified door validation and commits. Every subsequent publication then fails signing, eventually expiring authority for all apps.  
   **Fix:** Validate the complete alias against the signer’s contract before committing, preferably through shared validation. Test that rejected inputs leave tables unchanged and ordinary re-signing functional.  
   **Fault family:** Committed operator settings must remain signable.

6. **P2 — Task 8: hibernating routes can be reported as adopted.**  
   **Evidence:** [plan:924–929](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:924) checks identity equality before `Hibernating`. Task 3 populates identity beside relay suffixes, which are populated before hibernation is recorded in [sync.go:813–842](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/appconfig/sync.go:813).  
   **Failure:** A sleeping route receives the current config and acknowledges its identity without waking. Status calls it adopted even though its process has not loaded the key.  
   **Fix:** Check schema and hibernation before identity-based adoption. Include an ack containing both the current identity and `Hibernating: true`.  
   **Fault family:** Delivered configuration is not proof of running-process adoption.

7. **P2 — Task 5: enabling a drifted app changes incarnation without a disable.**  
   **Evidence:** [plan:631–636](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:631) gives an enabled, finished but drifted row a new incarnation. [spec:824–826](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:824) says incarnation changes only on disable followed by enable; repeated enable preserves it.  
   **Failure:** Running enable against drift silently replaces the parent identity and invalidates its grants outside the specified lifecycle.  
   **Fix:** Require disable followed by enable for a drifted, completed enablement, using the already planned drift refusal. Test that direct enable leaves the incarnation unchanged.  
   **Fault family:** Incarnation changes follow the specified lifecycle transition.

8. **P2 — Task 4: two planned security mutations lack discriminating fixtures.**  
   **Evidence:** [plan:553–558](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:553) tests a reaped account and a replacement app with a different lifetime. [plan:590–593](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:590) expects removing the account-deletion and app-name predicates to fail tests.  
   **Failure:** A reaped account’s app is already excluded by the missing app row; the replacement is already excluded by lifetime mismatch. Those fixtures do not establish that either predicate is necessary.  
   **Fix:** Add a tombstoned account whose app row survives, and an inference row matching lifetime/account but differing in app name. Require each predicate mutation to expose its corresponding identity.  
   **Fault family:** Security witnesses must isolate the invariant they claim to enforce.

**NOT READY**