# Astra plan review, #892 S2, round 1

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only). Brief: ASTRA-PLAN-BRIEF-S2 (round 1 addendum). Final answer verbatim below.

Round 1: **NOT READY**. Read-only review completed; no Go commands run and no files changed.

**P1 — Must fix before building**

1. **Task 1’s validator cannot distinguish `4g` from `xlarge+xlarge`.**  
   The plan requires `/parent` to reject every fleet row on shared boxes while accepting `xlarge+xlarge` (plan line 54). Both are exactly 4 GiB, and [`Limit`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/cgroup/cgroup.go:94) contains only `MemoryMax`. [`ValidParentLimit`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/cgroup/gen.go:65) receives no component information. The proposed `FleetLimit(l)` therefore cannot satisfy both requirements.

   Separate single-generation validation from parent validation. Preserve the existing parent-limit set, including 4 GiB, while refusing a single 4 GiB generation on shared boxes. Test both operations with the identical byte value.  
   **Fault family:** preserving existing parent limits while restricting new generation sizes.

2. **Task 1 misses the live `/size` authority.**  
   [`handleSize`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/instancectl/size.go:69) accepts any table row and writes its CPU/IO settings at line 81. Adding the rows therefore lets a shared-box request apply `192g`’s **38,400% CPU quota**, despite the new start and parent gates. This handler is absent from Task 1.

   Apply the fleet/sandbox eligibility check here before any write. Test shared-box refusal through the real handler and assert zero `Systemctl` calls.  
   **Fault family:** fleet-only resource authority.

3. **Tasks 2–3 omit destination-changing paths.**  
   Updating `replicaCandidates` does not cover:
   - App placement, which updates placement and rewrites existing records through [`SetRecordRegion`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/fleets.go:1081).
   - Fleet relabel and drain, which select destinations at [`fleetrelabel.go:246`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/fleetrelabel.go:246) and line 610 using [`chooseMoveDestination`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/fleetbox.go:161). That selector checks neither size nor `FleetSizesFloor`.

   A binary app can be moved from its fleet to platform placement while retaining its fleet-size policy. A non-assigned fleet record can also be relabelled onto a newly added smaller or below-floor box. Root refusal then causes an outage; an old binary may reject the policy instead.

   Include these writers in the shared admission rule, or explicitly refuse these operations while fleet sizes are configured. Test app moves, drain and automatic relabel after roster changes.  
   **Fault family:** every destination change preserves size and release eligibility.

4. **The “every reader” test does not cover the actual policy boundary.**  
   An override currently checks only its host’s record: [`policySizeRecords`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/policysize.go:455). The existing floor barrier follows only the app’s stored placement: [`replicaPolicyBarrier`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/replicafloor.go:354). Merely adding a `floor` argument does not widen either inventory.

   However, [`Policy.Validate`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/apppolicy/apppolicy.go:98) validates **every override**, including overrides for another instance. An old reader rejects the whole policy, and reconciliation clears its policy columns at [`apppolicy_reconcile.go:137`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/provision/apppolicy_reconcile.go:137).

   Specify an app-wide reader inventory independently of the instance whose size changes. Add a test with one updated fleet instance and another instance on an old/shared destination; setting the first instance’s override must refuse. Cover stale override entries too.  
   **Fault family:** whole-policy compatibility across every reader.

5. **Task 4 leaves reservation ownership undefined after `swapOverlap` returns.**  
   [`dropMember`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/opset.go:511) can return false and retain the member. [`swapOverlap`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/swap.go:892) then returns while [`reapExited`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/opset.go:660) supplies proof later. Promotion also replaces the successor member with a retiring member at `swap.go:848`.

   A function-local deferred release frees the reservation too early; retaining only that local callback loses the eventual release. Specify an exactly-once reservation token, its owner before promotion, its transfer at promotion, and its release from proven cleanup. Include the sweep and operation-set files, or explicitly describe an equivalent completion mechanism.

   Tests need unproven candidate termination, unproven incumbent retirement, later sweep success, cancellation and failure before spawn. Clarify that `incumbentStops == 0` concerns the **refused** overlap; a successful admitted overlap normally stops its incumbent.  
   **Fault family:** reservations remain owned until termination proof.

**P2 — Should fix**

6. **Task 1 needs concrete validator plumbing and a boundary witness.**  
   A `Server` method cannot directly serve `cgroup.Prepared` methods or the standalone `claimTier`. The separate production [`ClaimUnits` construction](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/host/claimlaunch_production.go:93) receives neither proposed field. Specify a shared validator interface and its wiring, or retain old-size-only acceptance in unsupported paths. Also add an exact-budget root case: none of the listed accepted limits equals the 7 GiB budget, so the proposed `<` mutation need not fail.

7. **The committed-total warning lacks prospective arithmetic.**  
   [`sizeCommitted`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/policysize.go:355) returns heartbeat information; [`sizeCommittedMiB`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/host/sizestatus.go:137) describes awake instances. Those observations predate the policy write. Define how the requested change affects the warning, including pending changes and sleeping instances. Test with a heartbeat still below budget when the new setting crosses it.

8. **Record S3’s release dependency explicitly.**  
   The supplied spec, lines 223–224, requires S2 and S3 in the same release behind the same floor. The plan’s release instructions do not carry that condition. S2 may be implemented separately, but its release handoff must prevent fleet-size activation before S3 is included.

No P3 findings.

`CARLOS_FLEET` is a reasonable trusted signal for the service launched with its existing root-owned `EnvironmentFile`. P4’s parent budget cap is consistent with the intended conservative rule: 4g→8g and 8g→8g fit a 32 GiB box’s budget; larger overlaps may require S3. Reserving the successor’s full limit against `MemAvailable` is implementable as admission accounting, once ownership and cleanup are specified.

The table’s larger rows are explicitly required by the spec, so I would not cut them as YAGNI. Extending dormant claims machinery is avoidable: refusing fleet tiers there is sufficient unless supporting that path is an explicit requirement.

The cited design commit is also **not an ancestor of the locally available `origin/main`**. Resolve the merged-authority prerequisite in the review template before implementation proceeds.

---

**FIRST PROMPT:**  
Read the S2 review brief and do what it says.

**WHAT:**  
Review the fleet-size implementation plan against the source.

**STATUS:**  
Round 1 complete: five substantive P1s and three P2s; merged-authority prerequisite unresolved.

**NEEDED:**  
Nothing from you for this review.

**RECOMMENDED:**  
Revise the named boundaries and lifecycle tests before building; retain this round’s findings.

**SESSION:**  
Safe to close. No files changed or processes started.

**NOT READY**