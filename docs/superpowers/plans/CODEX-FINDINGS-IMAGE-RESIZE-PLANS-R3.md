| Round-2 finding | Disposition |
|---|---|
| P1-1: unit-count fallback does not prove exit | **Resolved:** uncertain exits now retain admission and block new jobs until zero units remain. |
| P1-2: early dispatch bypasses serving-authority checks | **Partly resolved:** tenant admission and name authority are covered; request-protection checks remain bypassed. Carried below. |
| P2-3: deletion copy contradicts idempotent recovery | **Resolved:** IMG-16 now applies only to rotation. |
| P2-4: fence command missing from parity | **Resolved:** both plans include their new system commands in parity and documentation checks. |
| P2-5: signing vector is non-canonical | **Resolved:** option order is corrected and positive vectors must round-trip canonically. |

Reviewed checkout `7ff58cc2`. Both plans match the brief’s `a924c2a9`; implementation files are unchanged from `3791cfaf`. No files edited, subagents spawned, or test suites run.

1. **P1 — Plan 1, Task 12: source fills still bypass the home’s request protection.**  
   **Carried from R2 P1-2, partly resolved.**

   **Evidence:** [Plan 1:474](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:474) enumerates the checks inside `servingRefusal`, but omits hard/probe protection and burst refusal. Ordinary requests run these before asset fills at [edge.go:2558](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/edge.go:2558). The existing asset-fill placement explicitly preserves that ordering at [edge.go:2580](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/edge.go:2580). The proposed early handler runs before guard state exists; merely calling `guardDecide` there would also do nothing, because it requires that state ([guard.go:222](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/guard.go:222)).

   **Failure scenario:** The far edge uses protection mode `watch`, while the home blocks hard rules. An unsigned declared-size request names `/media/.env`, under a published `/media/` prefix. The far edge permits it; the proposed home handler can fetch or return a cacheable source and acknowledge it. Unknown image magic then produces passthrough bytes. An ordinary request to the same home would be blocked. Both protection modes are supported independently per box ([guard.go:40](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/guard.go:40)).

   **Fix:** Include the home’s protection decision for the actual source URL before any cache read or acquisition, respecting mode, record-only settings and burst state. A blocking verdict must produce the bodyless, unmetered 409. Add a two-edge test with different protection modes and warm/cold sources. Extend the coverage guard to include free functions such as `guardDecide`, not only methods.

   **Invariant:** Internal image fills must preserve the request protection preceding ordinary asset fills; spec §6 requires existing request protection.

2. **P2 — Plan 1, Task 6: default-bundle writes do not deliver keys to owned environments.**

   **Evidence:** [Plan 1:305](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:305) delivers `CARLOS_IMAGE_KEY` only through `appconfig.Apply` to the default bundle. The signer test opens that bundle directly at [Plan 1:324](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:324). Actual config resolution deliberately excludes every default-bundle value from an owned environment ([environments.go:225](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/appconfig/environments.go:225)).

   **Failure scenario:** Mint succeeds and records publish the new key, but an instance bound to an owned environment receives no `CARLOS_IMAGE_KEY`, even after restart. The prescribed signer test passes without exercising that instance’s delivered configuration.

   **Fix:** Specify the v1 handling explicitly. A conservative implementation refuses unsupported owned-environment key setup before mutation and reports the affected instances. Supporting those instances needs an explicit delivery task that preserves their isolation. Test rendered configuration for both owned and ordinary environments, including rotation.

   **Invariant:** Spec §5’s key-delivery promise must agree with actual config delivery; existing owned-environment isolation must remain intact.

3. **P2 — Plan 1, Tasks 9–11: the helper interface does not carry exit proof to admission.**

   **Evidence:** [Plan 1:388](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:388) makes `runImageJob` own the connection but return only reply, fill, busy and error. The next line requires `awaitImageExit(conn, …)`, and [Plan 1:433](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:433) requires its result to reach `release`. Neither the connection nor an exit result crosses the stated interface.

   **Failure scenario:** Task 11 cannot perform the specified release sequence using Task 9’s declared API. An implementer must invent connection ownership and cleanup rules during integration. Moreover, Task 9’s `-run 'TestHelper'` command excludes both named exit tests, `TestAbortHalfClosesAndWaitsForEOF` and `TestNoEOFReportsUnproven` ([Plan 1:391](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:391)).

   **Fix:** Make `runImageJob` finish termination handling and return an explicit exit-proof result, or give it ownership of the admission release callback. Specify final connection closure on proven and unproven exits. Include both exit tests in the targeted command and test the complete job-to-admission handoff after Task 10.

   **Invariant:** Spec §6 step 5: admission remains held until exit is proven; task interfaces and their validation must implement that rule.

4. **P2 — Plan 1, Tasks 11–12: ordinary backhaul removes image diagnostics during mixed-fleet rollout.**

   **Evidence:** [Plan 1:419](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:419) adds `Carlos-Image` to `clientScrubVocabulary`. Task 12 preserves only internal acknowledgement headers in its new mode ([Plan 1:465](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:465)). Ordinary backhaul removes the entire vocabulary ([assetcatch.go:1381](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/assetcatch.go:1381)).

   **Failure scenario:** An unarmed far edge running the new release forwards an image request to an armed home. The home returns `Carlos-Image: resized`, `busy` or another prescribed diagnostic; the far edge strips it before delivery.

   **Fix:** Specify how ordinary image-request backhaul preserves trusted home-generated diagnostics while continuing to remove app-supplied values and internal fill headers. Add an unarmed-far/armed-home test covering success and refusal headers.

   **Invariant:** Spec §6’s mixed-fleet serving path must retain the prescribed `Carlos-Image` response contract.

The remaining P1 has one cause: the early source-fill branch still omits a serving gate. Refusing fills when the home’s source-protection decision blocks removes it; cutting far-edge transforms also removes that bypass. This is the second consecutive round in the internal-fill serving-gate family, so stopping rule 2 applies. The recommended choice is one shared refusal decision with a guard test, rather than another open-ended review round.

**NOT READY (P1 finding 1).**