- **R1-1 (P1): resolved** — rendered hashes excluded from public responses; audit versions removed.
- **R1-2 (P1): partly resolved** — stored-layer scope clarified, but override detection remains incomplete.
- **R1-3 (P1): resolved** — owned writes now compare and mutate using the same guarded read.
- **R1-4 (P1): resolved** — refusals supersede deferred successes through an ordered writer.
- **R1-5 (P1): resolved** — named-unit restart obligations survive inactivity.
- **R1-6 (P2): resolved** — `last_confirmed` explicitly describes historical evidence.
- **R1-7 (P2): resolved** — the unsupported stale-age distinction is removed.
- **R1-8 (P2): resolved** — partial presence and conflicting new keys stop the retry.
- **R1-9 (P2): resolved** — fleet acknowledgements are treated as untrusted telemetry with restricted uses.

Reviewed rev 3 at `ea786db1509edd98765cf816aa51693072df3e1a` against the specified base.

1. **P1 — §§5.3–5.6: override detection still permits false `delivered` results. Carries R1-2 forward.**

   The spec obtains exec overrides from `LaunchLayers`’ shadowed names and unit overrides from the EnvironmentFile list ([spec:660](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:660)). Neither covers all platform transformations.

   `LaunchLayers` collects only names shared by the two files ([backend_exec.go:3081](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:3081)). Separately, `agentOwnedVars` replaces or removes control variables, including `CARLOS_HOST` ([backend_exec.go:2568](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:2568)). Unit rendering removes `CARLOS_CONTROL_SOCKET` and replaces `CARLOS_PURGE` inside the managed file itself ([agentvars.go:36](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/agentvars.go:36)).

   **Failure:** store `CARLOS_HOST=other.example` for an exec route whose own file omits that key. The shadowed list is empty, versions match, and the new process starts after the write. The verdict is `delivered`, although the process receives its actual hostname. The equivalent unit case needs no unmanaged EnvironmentFile.

   **Fix:** derive override/removal evidence from the complete environment transformation used for that launch, including agent-owned and runtime-specific variables. Bind it to the acknowledged generation or invocation. Cover both replacement and removal in tests.

   **Fault family:** delivered-file evidence versus actual process configuration.

2. **P1 — §4.5: DirStore cannot provide the promised conditional-write guarantee across writers.**

   The spec relies on the existing store CAS to catch every write after comparison ([spec:285](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:285)). DirStore’s mutex belongs to each store instance ([store.go:406](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/release/store.go:406)); the etag check and replacement are protected only by that mutex ([store.go:496](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/release/store.go:496)). Direct CLI mode constructs its own instance ([cli.go:2346](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/cli.go:2346)).

   **Failure:** console and CLI both read A. Each independently passes the etag check for A. The CLI writes B; the console then replaces B with its A-derived update and returns success. The precondition fails to protect the concurrent change.

   **Fix:** require a shared writer or cross-process atomic CAS covering every supported writer. Until that exists, explicitly refuse `if_version` on DirStore. Test independent store instances/processes sharing one directory.

   **Fault family:** conditional-write atomicity across all writers.

3. **P1 — §5.5: scheduler activation does not prove older generations have stopped.**

   The spec retains the existing activation gate for delivery success ([spec:569](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:569)). An overlap swap returns `SwapDone` even when the retiring generation’s termination is unproven ([swap.go:817](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/swap.go:817)). That generation remains in the operation set for later reaping ([opset.go:508](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/opset.go:508)). The scheduler nevertheless activates the new config revision on `SwapDone` ([scheduler.go:278](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/rollout/scheduler.go:278)).

   **Failure:** generation A runs old config; B starts with current config. B becomes current, but A cannot be proven stopped. The deferred success is released and the route reads `delivered` while A may still execute with the old values.

   **Fix:** account for live and termination-unproven generations in delivery evidence. Withhold an unqualified route-wide `delivered` verdict until older generations are accounted for; expose the outstanding generation and update the acknowledgement when reaping completes.

   **Fault family:** route-wide delivery proof across overlapping generations.

4. **P2 — §4.11: the specified test hook cannot exercise the compare-to-Put race.**

   The test names `configPutBeforeApply` as the seam for a concurrent write between comparison and storage ([spec:432](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:432)). That hook runs before calling the apply function ([apiconfig.go:548](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/console/apiconfig.go:548)), whereas the revised design correctly places the comparison inside that function.

   **Failure:** the test exercises an already-stale version, leaving the later CAS-conflict path untested.

   **Fix:** interleave through a store wrapper or internal seam after the guarded read and before `Put`. Assert 412 and preservation of the competing writer’s bytes.

   **Fault family:** conditional-write race validation.

The existing Operate/Admin gate remains acceptable. The revised census treatment of prior acknowledgements and reads of properties for already-authorized systemd units is acceptable at design level; implementation still needs its census review.

R1-2’s fault family has recurred in two rounds, triggering stopping rule 2. I recommend one enforced launch-evidence invariant with guard tests; the alternatives are gating unsupported delivery cases or cutting the current-process claim.

No files were changed or test suites run. Sandbox network restrictions prevented independent verification against #522 and oficina/home #103.

**NOT READY**