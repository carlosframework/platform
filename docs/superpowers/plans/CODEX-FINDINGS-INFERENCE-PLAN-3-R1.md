1. **P1 — Tasks 2, 3 and 10: a same-box restore can bypass confirmation.**  
   **Evidence:** [Plan:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:129) claims hand restores are detected; [plan:852](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:852) expects a same-path restore to become pending. But [R2:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md:189) detects only a missing or mismatched sidecar.  
   **Failure:** Confirm, replicate, incur further spending, then restore that post-confirmation snapshot over the database while retaining `.home`. Both markers still match. Serving and replication resume without confirmation, potentially restoring an older, higher balance. Task 2 tests only a **pre-confirmation** copy.  
   **Fix:** Make the supported restore procedure invalidate `.home` before replacement, and test a post-confirmation snapshot with the existing sidecar. Resolve the unsupported bare-restore guarantee in R2 before implementation.  
   **Invariant / fault family:** Every restored database requires fresh operator confirmation.

2. **P1 — Task 6: the expanded isolation guard rejects the inference units themselves.**  
   **Evidence:** [Plan:687](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:687) extends `mailerPaths` while retaining its derivation. The existing test examines every embedded unit at [units_isolation_test.go:687](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/units_isolation_test.go:687), and requires every listed path hidden whenever `/run/carlos-control` is hidden at [line 833](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/units_isolation_test.go:833). Both proposed inference units hide that control directory.  
   **Failure:** The guard demands that the gateway hide its own key, database and socket directories. Following Task 6’s instruction to add every flagged hide makes the gateway unusable; retaining access fails the test.  
   **Fix:** Classify the two inference units explicitly and apply their own access contract separately, while retaining the complete tenant-carrier checks. Add regression cases for both classifications.  
   **Invariant / fault family:** Tenant isolation must preserve the owning service’s required access.

3. **P1 — Task 10: the restore witness never restarts the replicator.**  
   **Evidence:** [Plan:845](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:845) stops both units, starts only the gateway, then expects replication to resume after confirmation. The unit relationship at [plan:607](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:607) supplies ordering only; `After=` does not activate another unit. [systemd documentation](https://www.freedesktop.org/software/systemd/man/latest/systemd.unit.html).  
   **Failure:** The replicator remains stopped, so the subsequent restore cannot contain the required post-confirmation write.  
   **Fix:** Explicitly start the replicator while the restored gateway is pending. Assert that its running process waits without writing, then confirm and verify replication resumes.  
   **Invariant / fault family:** The storage witness must exercise a running, confirmation-gated replicator.

4. **P2 — Task 4: evidence is captured before its box identity is available.**  
   **Evidence:** [Plan:506](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:506) orders `CaptureEvidence` before resolving `BoxLabel`, although [plan:320](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:320) requires that label as an argument. Evidence is captured only once.  
   **Failure:** The confirmation display can lack this box’s identity and read the wrong heartbeat key, even though the reader subsequently receives a valid label. The proposed order test preserves this mistake.  
   **Fix:** Resolve and validate the label before capturing evidence, still before recovery and reader startup. Assert the evidence label and exact heartbeat keys after initially empty or invalid label responses.  
   **Invariant / fault family:** Confirmation evidence identifies the actual gateway box.

5. **P2 — Task 1: the key-file interface omits vendor capabilities.**  
   **Evidence:** [Plan:249](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:249) declares only `BaseURL` and `Key`, with no capabilities accessor. [R11:258](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md:258) requires `caps` in each entry and delivery to the adapter.  
   **Failure:** Implementing the stated interface rejects required `caps` under `DisallowUnknownFields`, or leaves Task 4 without the declared means to supply them.  
   **Fix:** Add the required `wire.Caps` field, presence validation and accessor; explicitly pass it into `vendor.HTTPConfig`. Test the value received by the constructed adapter.  
   **Invariant / fault family:** Cross-plan capability configuration remains complete.

6. **P2 — Global constraints: the scratch-directory command violates machine policy.**  
   **Evidence:** [Plan:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:85) explicitly creates `/tmp/g.XXXX`, contrary to the supplied DOCS-T1 rule.  
   **Failure:** Following the plan places test scratch on the shared RAM-backed filesystem.  
   **Fix:** Use the existing disk-backed `$TMPDIR`, retaining cleanup and leaving Go caches unchanged.  
   **Invariant / fault family:** Task scratch must not consume shared `/tmp`.

**NOT READY**