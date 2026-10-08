# Astra (codex, GPT, reasoning high) final review of zdd plan 2 (containment), round 1

Range `98d09867..1f75ae65` (origin/zdd-1-generations..zdd-2-containment). Brief: ~/.cache/zdd-impl/plan2/brief-r1.md. Run read-only, 2026-10-08.

**ACCEPT WITH FIXES**

Reviewed `98d09867..1f75ae65` against spec rev 17, the plan, index and execution ledger. Read-only review; no builds or tests run. `git diff --check` passed.

**Findings affecting the dormant branch (flag off)**

1. **Medium — subtree enumeration is not actually bounded.** [cleanup_linux.go:212](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/cgroup/cleanup_linux.go:212). A flat tenant can leave many empty sub-cgroups. After termination, `Members()` reads every directory entry into memory before checking `maxCleanupGroups`. The 1,024-group limit therefore does not bound allocation or enumeration work, and this path runs without `GenContainment`. **Smallest fix:** read directory entries in bounded batches and enforce the group budget during enumeration; add a width-bound regression test. **Fix before merge.**

2. **Medium — kernel-test cleanup can hang on the failure it should contain.** [gen_kernel_linux_test.go:209](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/cgroup/gen_kernel_linux_test.go:209). If `OpenCleanupChild` fails—or `KillAndEmpty` fails while the incumbent remains alive—the cleanup calls `incumbent.Wait()` without killing it or closing its input. The echo child remains blocked, so the test hangs. The strict kernel test also lacks failure-path cleanup after starting children. These opt-in tests do not depend on the backend flag. **Smallest fix:** register cleanup immediately after each spawn, provide direct-process termination when cgroup cleanup fails, close pipes, and bound reaping. **Fix before merge.**

Dormancy is otherwise preserved for ordinary spawn selection, names, launch files and ordering. However, **literal byte-identical behaviour is not true across the whole branch**: flag-off `/sweep` adds the generation glob; startup sweeping removes recognised child groups; `Members()` descends and sorts; the sampler includes populated subtrees; installation adds the template and widens the control unit’s writable paths. These are requested compatibility changes, including accepted D1/D5 decisions. Retain them, but qualify the blanket dormancy claim.

**Findings latent until the flag is on**

1. **High — a failed generation-start response can discard a live process.** [gen.go:157](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/instancectl/gen.go:157), [backend_exec.go:1527](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/activator/backend_exec.go:1527). `systemctl start` succeeds; the subsequent invocation lookup fails or its context expires; the server returns 502 without stopping the generation. The activator closes its listeners and returns a nil process. The generation can continue writing its database while wake failure releases ownership. The earlier start-error branch also removes files after a stop whose failure is only logged.

   **Smallest fix:** handle uncertain generation starts in this branch: stop and prove the named generation empty using an independent bounded context, or retain and return an unresolved cleanup handle. Do not discard ownership or files while termination is uncertain. Add successful-start/failed-show and failed-cleanup tests. The ledger’s “future caller contract” is insufficient because the caller already exists here. **Fix before merge.**

2. **High — `ParentLimit` reports success when containment is unavailable.** [containment.go:158](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/activator/containment.go:158). When cgroup setup returns nil, flag-on `ParentLimit` returns nil through the manager’s nil-safe method. A caller can therefore proceed past its overlap admission check, and `StartChild` starts the successor without a generation cgroup. `KillGen` subsequently returns `ErrNoDelegation`. No parent was raised and the promised per-generation termination mechanism does not exist.

   **Smallest fix:** make the backend’s flat/foreign `ParentLimit` refuse a nil manager with `ErrNoDelegation`; preserve the legacy manager contract if other callers require it. Test that refusal before admitting a successor. **Fix before merge.**

3. **Medium — generation files accumulate on ordinary exits and failed starts.** [unitproc.go:102](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/activator/unitproc.go:102), [backend_exec.go:1511](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/zdd-2-containment/internal/activator/backend_exec.go:1511). A generation exits naturally; observation marks it exited; later `Stop()` skips `StopGen`, leaving its runtime drop-in and executable directory. Clean inactive units are also skipped by `/sweep`. Separately, a refused start after `writeLaunchFor` leaves `launch.gen.N.json`, and the foreign-invocation exit branch omits launch cleanup. Successive generation numbers turn these into accumulating files rather than overwritten leftovers.

   **Smallest fix:** finalise generation files after proven termination, including natural and foreign-invocation exits; remove launch files on proven pre-execution failure. Give inactive generation leftovers a recovery cleanup path. Coordinate uncertain starts with finding 1. **Fix before merge.**

**Rulings**

- **Branch from plan 1 — agree.** This matches the controller’s explicit sequencing and the dependency being reviewed. Reconcile with landed main before merge.
- **Override `GOCACHE` — disagree as documented.** The supplied machine instructions expressly require the default cache and say it is writable. The ledger’s contrary memory-based rule does not substantiate this exception. This does not itself invalidate the code review.
- **Defer the dev-box kernel run — agree.** Scoped production approval is absent. DOCS-T1 results do not discharge the later dev requirement.
- **Push and describe after final review — agree.** This follows the controller’s requested order.
- **Extract shared `pinChild` — agree.** The final implementation preserves the role path’s intent-before-mkdir ordering and its refusal of `EEXIST`, including the intervening-directory case.
- **Add `SuccessExitStatus` — agree.** The generation template uses the same signal-translating trampoline as the existing templates.
- **Return the settlement callback from `spawnInCgroupAt` — agree.** Dropping it would break cleanup obligations inherited from the legacy strict path.
- **Preserve strict-host/owner gates and strict-aware cleanup — agree.** Generation placement must not bypass existing ownership restrictions.
- **Keep `spawnClaimedGen` closed — agree.** Reintroducing in-process tenant execution would reverse the isolation decision. However, `RoleLaunch.Start` is also closed at this tip: routing to it alone does not implement claimed generation spawning.

The burst-allocation kernel-test adjustment is reasonable. It proves containment under that workload, not that gradual growth promptly produces an OOM kill.

**Cross-plan consequences**

- **Plan 3 Task 1:** change `spawnInCgroupAtTier`, forwarding helpers, callers and tests to return `(*exec.Cmd, func(), error)`. Preserve the strict gate and call settlement after reaping.
- **Plan 3 Task 10:** replace the assumed working `spawnClaimedGen` body with an explicitly designed isolated root launch protocol carrying reservations and the final authority check. `RoleLaunch.Start` currently refuses execution too.
- **Plan 5:** keep claimed generation activation unavailable until that protocol exists. Require usable containment before overlap, route instance wakes through nonzero `StartGen`, and prevent switching a populated legacy parent directly into the generation layout.
- **Plans 3 and 5:** preserve cleanup ownership after ambiguous start errors. Never retry a running generation’s start as recovery.
- **Index:** correct the three-result signature, document the closed claimed-spawn contract and missing root integration, record the activation prerequisites, and qualify dormancy’s shared compatibility exceptions.
- Keep the accepted dev kernel run and D1 reload-cost measurement as prerequisites to enabling the flag.

**Deferred-minor triage**

“Defer” below means it does not block this dormant merge; any stated activation prerequisite still applies.

| Item | Disposition |
|---|---|
| T1: initially unused `isGenName` | Defer/closed: `CloseRemove` consumes it. |
| T1: failed spawn leaves empty parent | Defer: sampler excludes it; later cold wake resets it. |
| T1: fallback placement lacks a direct assertion | Defer; add when exercising generation spawn integration. |
| T1: populated legacy parent skips delegation | Defer to plan 5; migration/drain is required before activation. |
| T1/T3/T6: reconstructed or placeholder RED evidence | **Fix before merge:** correct the evidence record; do not present reconstructed text as captured output. |
| T2: deterministic member sorting | Defer: harmless ordering change; acknowledge it in dormancy wording. |
| T2: missing width-cap test | **Fix before merge**, with dormant finding 1. |
| T2: missing ENOENT, replaced-child identity and public-wrapper tests | Defer: no demonstrated incorrect result in those paths. |
| T2: non-atomic member walk | Defer: it remains supplementary evidence; retain the fence and kernel population checks. |
| T2/T5: attribution and trailer formatting | Defer: correct the final squash attribution. |
| T3: strict-parent success branch lacks fixture coverage | Defer/closed for success: covered by the reported kernel run; refusal coverage can follow. |
| T3: write-only `Prepared.tier` | Defer. |
| T3: invalid `CloseRemove` drains a parent | Defer: fail-closed API misuse; validate handle kind before mutation in a follow-up. |
| T3: `_ = g1` and inaccurate report line count | Defer; remove cosmetic debris and correct reporting. |
| T4: missing g2/strict-test cleanup; potentially hanging incumbent cleanup | **Fix before merge**, with dormant finding 2. |
| T4: swallowed mmap error | Defer/closed: tip checks the error and exits nonzero. |
| T4: discarded strict-child wait statuses | Defer: emptiness and surviving-sibling checks establish the containment result. |
| T4: shared three-second cleanup context | **Fix before merge** with cleanup work; give independent cleanup operations fresh budgets. |
| T4: swap-dependent OOM timeout; gradual-growth observation | Defer to rollout notes; accurately describe the burst-allocation evidence. |
| T4: ignored `StdinPipe` error and `cgroupOf` fatal bypass | **Fix before merge** with unconditional child cleanup. |
| T4: g2 swap limit not asserted | Defer; strengthen the next kernel validation. |
| T5: stale sampler comment | Defer. |
| T5: substring population match; missing-events coverage | Defer: kernel-generated values are constrained; exact field parsing would be clearer. |
| T6: escaped input passed to `ParseGenInstance` | Defer: filesystem cleanup separately unescapes and rejects unsafe components; trampoline parsing uses unescaped input. |
| T6: three-sample key-collision test | Defer: hostname validation and the identifier construction establish `@` exclusion. |
| T6: generation sweep glob | Defer/closed: present. |
| T7: permissive template-specifier test | Defer: inspected template has the intended split. |
| T7: stale template count | Defer/closed: changed hardening comment now says four templates plus probe. |
| T8: malformed-generation test passes for unrelated reasons | **Fix before merge:** plant otherwise-valid launch files and assert parser refusals, including traversal and extra-colon cases. |
| T8: missing malformed exit-record cases | Defer; shared parser already has direct validation coverage. |
| T9: starting an already-running generation | Defer as an explicit fresh-generation-only contract; plans 3/5 must enforce it. |
| T9: successful start followed by failed invocation lookup | **Fix before merge**, latent finding 1. |
| T9: naturally exited generation retains files | **Fix before merge**, latent finding 3. |
| T9: missing write/reload-failure cleanup tests | **Fix before merge** alongside start-failure cleanup. |
| T9: long-host cleanup round trip; empty test-only `ExeRoot` | Defer. |
| T10: duplicated strict-gate mapping and different error wrapping | Defer: refusal remains intact. |
| T10: missing end-to-end flag-on spawn cleanup coverage | Defer to integration before activation. |
| T10: redundant removal survives mutation | Defer: redundant cleanup need not be independently observable. |
| T10: nil-manager `ParentLimit` success | **Fix before merge**, latent finding 2. |
| T10: weak no-cgroup error assertion; stale seed comment | Defer. |
| T11: record-read and legacy-log non-interference assertions; missing comment | Defer. |
| T11: foreign-invocation launch-file leak | **Fix before merge**, latent finding 3. |
| T11: old `exit.run.*` records retained | Defer to migration cleanup; generation preparation must not delete another live role’s records. |
| T11: flag-on `Start` rejects generation zero | Defer/intentional: plan 5 must use `StartGen`. |
| T12: stale commit subject and helper/test descriptions | **Fix before merge:** describe a closed helper accurately, particularly in the index and final squash. |
| T13: literal replacement coupling in `claimUnitContent` | Defer: current replacement and its test agree; an explicit no-match failure would strengthen future edits. |