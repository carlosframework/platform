| Round-1 finding | Disposition |
|---|---|
| P1-1: prepared creations publish retired keys | **Resolved:** keyless creation followed by locked convergence covers delayed publication and recovery. |
| P1-2: missing upstream identity check | **Resolved:** Task 11 now requires the check before authorisation or storage access. |
| P1-3: agent-writable rollback fence | **Resolved:** the fence now uses root-owned state. |
| P1-4: retry requires unavailable plaintext | **Partly resolved:** envelope reuse and deletion retries are specified; contradictory deletion copy remains, carried below as P2. |
| P1-5: acknowledgements scrubbed by backhaul | **Resolved:** a separate image-source mode preserves the required headers. |
| P1-6: ordinary-hop exits precede source-fill dispatch | **Resolved:** dispatch now precedes those exits. Its new authority-check gap is reported below. |
| P1-7: worker/engine import cycle | **Resolved:** shared definitions are in a leaf package; the root injects the engine. |
| P1-8: admission released before worker exit | **Partly resolved:** cancellation and forced exit are specified, but the unit-count fallback still permits premature release. Carried as P1. |
| P1-9: format tests contradict negotiation | **Resolved:** browser expectations and explicit exclusions now agree with the spec. |
| P2-10: inferred output dimension exceeds cap | **Resolved:** geometry and tests now cover both output dimensions. |
| P2-11: canonical-source interface loses `RawPath` | **Resolved:** `SplitURL(*url.URL)` checks it before splitting. |
| P2-12: interference measurement outlasts transform load | **Resolved:** synchronised WebP and AVIF workloads cover their complete measurement windows. |

Reviewed checkout `69258c6a`; the plan content matches the brief’s `d7c56236`. Implementation files are unchanged from `3791cfaf`. No files edited, subagents spawned, or test suites run.

1. **P1 — Plan 1, Tasks 9–11: the unit-count fallback does not prove worker exit.**  
   **Carried from R1 P1-8.**

   **Evidence:** [Plan 1:389](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:389) permits release when active units are “at most the number of jobs the edge believes live.” The aborted job still holds admission; the plan specifies neither its exclusion from that count nor a separate orphan-admission gate. The cited precedent explicitly tracks connections, decrements them on close, checks for orphan units before admission, and retains finished reservations until **zero** units remain: `internal/dbreads/admission.go:36–56,75–85,187–191`.

   **Failure scenario:** One aborted job holds the only slot and has not produced EOF. Systemd reports one active unit. Comparing that with one live job already satisfies the fallback, releasing admission while the helper remains alive. Concurrent jobs make an aggregate count still less suitable as proof that a particular worker exited.

   **Fix:** Centralise worker termination and admission accounting. Require an identified worker’s termination, or conservatively block new admission and retain uncertain slots until the unit set drains to zero. Test a still-running aborted worker alongside another worker starting or finishing; a matching aggregate count must not release the aborted worker’s slot.

   **Invariant:** Spec §6 step 5: admission remains held until the helper process exits.

   This is the second round with a finding in the helper-exit family. Stopping rule 2 applies; the recommended choice is to enforce this invariant in one place with a concurrency test.

2. **P1 — Plan 1, Task 12: early source-fill dispatch bypasses serving-authority checks.**

   **Evidence:** [Plan 1:465](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:465) dispatches immediately after `acceptHop`. The replacement handler’s checks at line 474 cover a local ready route, asset eligibility, owner/generation matching, signature and throttle. They do not include tenant admission or current name authority.

   Those are separate checks in the existing code: `internal/edge/edge.go:2134–2136` calls `admissionRefuses`; lines 2164–2191 refuse held names or a different authoritative owner. `lookupUpstreamPath` only selects from the route snapshot (`edge.go:1840–1846`), while `localAssetCatch` checks route fields and the asset-policy snapshot (`assetcatch.go:257–278`). Neither replaces those authority checks.

   **Failure scenario:** A box closes tenant admission while retaining a ready route and warm asset-policy snapshot. A far edge still has its publication and sends a valid image-source assertion. The proposed handler can return an acknowledged cached source although the ordinary request path refuses all serving for that route. A held or superseded alias has the analogous problem.

   **Fix:** Preserve the early dispatch, but require shared, non-writing checks for tenant admission and current name/serving authority before any cache read or source acquisition. Any refusal becomes the prescribed bodyless, unmetered 409. Add two-edge tests with admission closed and with a held or superseded alias while the route and asset snapshots remain warm.

   **Invariant:** Internal fills cannot bypass the authority checks that determine whether this box may serve the host.

3. **P2 — Plan 1, Tasks 0 and 6: deletion copy still contradicts idempotent recovery.**  
   **Carried from R1 P1-4 at reduced severity.**

   **Evidence:** [Plan 1:127](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:127), IMG-16, still says “rotate **or delete** with no key” must first run `carlos images key`. Task 6 explicitly makes deletion idempotent at lines 304 and 314, and its refusal test covers rotation only at line 315.

   **Failure scenario:** Task 0 approves instructions telling someone retrying a partial deletion to mint a key first, contradicting the recovery operation Task 6 implements.

   **Fix:** Limit IMG-16 to rotation without a key. Keep deletion without state successful and convergent.

   **Invariant:** A partial deletion can be completed without minting or restoring a key.

4. **P2 — Plan 1, Tasks 14 and 16: the new fence command is missing from the parity work.**

   **Evidence:** [Plan 1:527](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:527) adds the box-local `system image-fence note` command. Task 16’s parity changes at line 560 name only the three `images` commands. Existing box-local system commands are enumerated in `parity/parity.tsv:227`; `internal/parity/repo_test.go:62–69` requires command coverage.

   **Failure scenario:** Regenerating the CLI projection includes the fence command, but the parity table has no matching member.

   **Fix:** Add `system image-fence note` to the box-local system row, regenerate the projection and parity page, and include its CLI documentation in the same task.

   **Invariant:** Every new command has its registry, parity and documentation changes in the branch.

5. **P2 — Plan 1, Tasks 2 and 16: one shared signing vector is non-canonical.**

   **Evidence:** [Plan 1:225](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:225) requires a vector containing `f=png,q=90`. Task 1 requires `q` before `f` at lines 204–206. Task 16 canonicalises CLI options and requires the resulting signature to match the shared vectors at lines 566–568.

   **Failure scenario:** The independent vector signs `f=png,q=90`, while the CLI signs `q=90,f=png`. Their HMAC inputs differ, so the prescribed CLI comparison cannot match.

   **Fix:** Change the vector to `q=90,f=png` and require every positive vector’s options to round-trip through `ParseOptions` and `Canonical`.

   **Invariant:** Shared positive vectors represent canonical URLs that the CLI and edge accept.

**NOT READY (P1s 1–2 listed).**