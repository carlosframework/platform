Static review of `5d802f2e18c0107c04c0e7a149a2baeab47a2465`, round 1/3. No files edited. Targeted Go tests could not start because the sandbox refused creation of the build directory. GOCACHE remained unset.

1. **P1 — Tasks 7a/9: hibernating rootfs commands never reach the lease kill.**

   The amendment wires termination through `residentLeaseShort` and `residentLeaseLost` ([plan:794](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:794)). However, [installProcLocked:3117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/activator/activator.go:3117) installs that watch only for `Resident()`, which explicitly excludes hibernating rootfs rows ([runtime.go:36](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/registry/runtime.go:36)). The fallback in [rootfs_service.go:693](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/activator/rootfs_service.go:693) also requires residency.

   **Failure:** A hibernating rootfs instance has an attached run or session when its lease reaches safety deadline T. It gets neither the graceful stop at T−30s (`residentDrainBudget`) nor the immediate kill at T. The ordinary sweep can notice up to 30s later, followed by the ordinary stop and `TimeoutStopSec=20`; both exceed the five-second lease margin. The proposed `DeadlineControl=30s` and `roleEmptyBound=20s` proof cannot help when its kill path is never invoked.

   **Fix:** Supervise every rootfs cmd/tty hold’s lease regardless of hibernation, including already-stopping entries and starts in flight. Update both callers of the changed `residentLeaseLostLocked` signature, including the tick fallback, and execute their returned kill functions off `a.mu`. Add hibernating-row witnesses for both roles.

   **Fault family:** C7 — every writer must terminate before ownership can pass.

2. **P1 — Task 8: no interface carries the declared-process selector to the backend.**

   The amended start requires choosing `rootfsCmdLaunch{Process: release.ProcessConsole}` versus `{Argv: args}` ([plan:927](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:927)). Yet its `TTYSpec` carries only terminal dimensions and TERM ([plan:930](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:930)); current [CmdSpec:38](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/activator/cmdunit.go:38) has no process selector either. No amended task produces that missing field.

   **Failure:** `carlos console` and `run -it -- bin/rails console` can arrive with identical resolved argv. The backend cannot distinguish them. Root resolves a declared process with its own environment and working directory, while an argv launch inherits web’s ([rootfs.go:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/instancectl/rootfs.go:274)). Treating both as argv can therefore launch the console with the wrong directory or environment.

   **Fix:** Add an explicit process selector to the activator request, preserve `Open.Process` through the worker, and specify how the backend selects exactly one of Process or Argv. Test identical argv with different console/web environments and working directories.

   **Fault family:** Launch intent — declared-process identity must survive every interface.

3. **P1 — Task 6: renaming the cleanup owner breaks the pinned removal guards.**

   The amendment replaces the cmd cleanup with `cleanOneShotExe` ([plan:593](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:593)). Root’s removal allowlist names only `cleanCmdExe` ([rootfs_removal_guard_test.go:68](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/instancectl/rootfs_removal_guard_test.go:68)). The activator independently pins that name ([rootfs_invariants_test.go:795](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/activator/rootfs_invariants_test.go:795)) and prohibits additions even to the pin list ([rootfs_invariants_test.go:1387](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/activator/rootfs_invariants_test.go:1387)).

   **Failure:** Moving the existing removal literal into the new function fails `TestRootfsFilesAreRemovedOnlyBehindTheProof`. Adding its name to root’s allowlist then fails `TestRootfsRemovalOwnersUnchanged`; merely extending its pins fails `TestRootfsInvariantTablesOnlyGrow`. The amendment supplies no treatment of these guards.

   **Fix:** Keep the guarded removal in the existing owner and parameterize its role, optionally using a forwarding wrapper. Alternatively, specify and review a one-for-one rename across all guard inventories. Include all three tests in Task 6’s checks.

   **Fault family:** INV-2 — root’s file removal remains behind the pinned termination proof.

4. **P1 — Task 4: C47 has a third checked consumer that remains stale.**

   Task 4 updates `appsSetNothing` and the zero-downtime record only ([plan:430](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:430)). The same existing text is also recorded as IP1-57 in [instance-policy-copy.json:82](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-21-instance-policy-copy.json:82), checked by [TestInstancePolicyCopyIsApplied:42](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/approved_instance_policy_copy_test.go:42).

   **Failure:** Applying C47 as instructed removes IP1-57’s expected text from `apps_swap.go`, leaving that gate red. Task 4’s targeted command omits this test.

   **Fix:** Apply Paul’s approved replacement to IP1-57 in the same commit as C47 and `zdd.apps-set.nothing`, and run `TestInstancePolicyCopyIsApplied`.

   **Fault family:** Copy bookkeeping — every checked record of a shared string must agree.

5. **P1 — Task 16: successful pickup retry after draining cannot fit the pickup window.**

   The amendment promises another dial after a refused pickup, and its test expects pickup after activation ([plan:1648](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1648), [plan:1737](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1737)). Activation requires 60 seconds after the latest legacy unit finishes ([lifetimes_cutover.go:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/lifetimes_cutover.go:220)). A queued run’s pickup window is also 60 seconds; [consider:161](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/host/runs.go:161) refuses pickup after its deadline.

   **Failure:** A run admitted just before cutover has its relay pickup refused during draining. By activation, its pickup window has elapsed. The next pass ignores it and the sweep expires it, instead of recovering the run as specified. Holding a legacy unit longer only increases the gap.

   **Fix:** Specify the cutover outcome for queued runs. Preserving them requires coordinated handling of pickup deadlines, grant validity and the expiry sweep; otherwise explicitly finish them with a cutover refusal. Test the chosen outcome with the gate and run clocks advancing together through the full settle period.

   **Fault family:** Cutover recovery — deferred pickup must remain eligible when retries resume.

6. **P2 — Task 10: the request budget omits required reads.**

   [Plan:1095](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1095) omits the console and box reads of the interactive setting. It also describes judged record CAS operations as only GET plus PUT, although the judge additionally reads the host incarnation slot ([lifetime_judge.go:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/provision/lifetime_judge.go:77)). A sweep clear replacing the ordinary clear does not itself create a third successful CAS.

   **Failure:** The stated budget understates normal session traffic, especially after activation.

   **Fix:** Count setting reads and lifetime-slot reads separately, distinguish logical transitions from CAS retries, and explain any extra clear attempt.

   **Fault family:** PF-22 — request accounting must cover the actual store calls.

7. **P2 — The amended deck totals are incorrect.**

   [Copy deck:572](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md:572) reports 379 rows, 377 live and two struck. A read-only census finds **401 rows: 397 live and four struck**. Plan 1 has 99 rows; Plan 4 has 146 rows, including two struck.

   **Failure:** The amendment’s published totals disagree with the deck and inventory, independently of the acknowledged C65 inventory deferral.

   **Fix:** Recompute every per-plan count and the total from the rows present.

   **Fault family:** Copy bookkeeping — reported counts must match the canonical deck.

NOT READY