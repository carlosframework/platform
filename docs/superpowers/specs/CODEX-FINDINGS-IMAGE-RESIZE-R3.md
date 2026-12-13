| Prior finding | Disposition at revision 3 | Revision-2 section; revision-3 resolution or remaining gap |
|---|---|---|
| R1-1 — Helper inspection bypasses admission | **Resolved** | Revision 2 §§6, 8–9 place every helper operation behind admission and bound connections and waiters. |
| R1-2 — Recreation restores a retired signing key | **Resolved** | Revision 2 §5 introduced random keys. Revision 3 [§5:225](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:225) completes the fix by binding cached keys to owner, `kid`, and envelope identity, and checking current publication before use. |
| R1-3 — Busy fallback leaks metadata | **Resolved** | Revision 2 §6 step 5 replaces original-byte fallback with a non-cacheable 503; §7 limits the metadata guarantee to resized responses. |
| R1-4 — Failed far-source fills lack consistent billing | **Partly — P1 remains** | Revision 2 §§6, 10 define internal fills and unmetered refusals. Revision 3 [§6:373](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:373) adds a rollback fence, but one poll does not establish that every edge read the rewrite: failed reads retain prior state ([homemap.go:637](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/homemap.go:637)). The backstop explicitly bills source bytes discarded before the visitor’s 503. The delivered-byte invariant remains broken. |
| R1-5 — Helper output lacks bounds and reservations | **Resolved** | Revision 2 §6 step 6 and §8 specify framing, a 16 MiB output cap, reservation before receipt, and abort cleanup. |
| R1-6 — Busy fallback extends freshness | **Resolved** | Revision 2 §6 removes the cacheable fallback and preserves source expiry and age; §15 covers expiry during admission waits. |
| R1-7 — Cacheable sources may prohibit transformation | **Resolved** | Revision 2 §6 step 4 refuses `no-transform`, including cached sources and signed requests. |
| R2 carry-forward — Warm edges reuse recreated apps’ old keys | **Resolved** | No complete revision-2 resolution. Revision 3 §5 supplies the owner/envelope cache binding described under R1-2. |
| R2 carry-forward — Stale capability survives home rollback | **Partly — P1 remains** | No complete revision-2 resolution. Revision 3 §6 prevents double-counting through its backstop, but does not preserve delivered-byte accounting. Same outstanding finding as R1-4. |
| R2-1 — Signers receive no epoch | **Resolved** | No revision-2 resolution. Revision 3 §5 delivers `<kid>.<key>` atomically in `CARLOS_IMAGE_KEY`; §15 tests signing after rotation. |
| R2-2 — New instances cannot reliably inherit keys | **Partly — P2 remains** | No revision-2 resolution. Revision 3 [§5:207](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:207) adds authoritative state and a final re-list. Creation can still read old state, pause, and commit after that listing. The proposed copy point ([apiinstances.go:2186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/console/apiinstances.go:2186)) precedes record publication. Read current key state at publication under the same app lock used by key mutations; test that interleaving. |
| R2-3 — Format lookup requires undecoded transparency | **Resolved** | No revision-2 resolution. Revision 3 §§6–8 introduce the pre-decode `legacy` class; the helper reports the actual JPEG/PNG media type. |

Reviewed revision 3 at `878d80c9656ee3acafc4e47b046278655f2b74d2`, against that commit’s code and both prerequisite specs. Only new findings follow.

1. **P2 — Automatic format selection can choose an explicitly rejected format.**

   **Sections:** §§6–7. **Invariant:** Automatic output must respect the client’s supported formats.

   [§7:411](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:411) selects AVIF when `Accept` “lists” it, then WebP. With `Accept: image/avif;q=0, image/webp`, that rule selects AVIF despite an acceptable WebP alternative. A zero quality value means unacceptable ([https://www.rfc-editor.org/rfc/rfc9110.html#section-12.4.2](https://www.rfc-editor.org/rfc/rfc9110.html#section-12.4.2)). The existing encoding negotiator already handles this distinction ([compress.go:26](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/compress.go:26)).

   **Fix:** Define media-range and quality parsing, exclude formats with effective quality zero, and specify preference and fallback behavior. Test explicit exclusions, wildcards, and multiple header lines. Use the same decision for lookup and transformation.

2. **P2 — Key deletion promises a revocation deadline the publication mechanism cannot meet.**

   **Section:** §5. **Invariant:** The stated revocation deadline must cover edges retaining stale authority.

   [§5:248](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:248) promises signed URLs stop working within a minute. However, keys are accepted from the current local publication snapshot, and [§6:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:274) permits that snapshot to remain authoritative for an hour. An edge unable to refresh can therefore continue accepting the deleted key and transforming cached sources.

   The inherited asset contract explicitly distinguishes healthy propagation within a minute from disconnected-edge expiry within an hour ([asset design:622](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-10-24-edge-asset-cache-design.md:622)).

   **Fix:** State those two bounds for key deletion and retirement, or introduce a shorter enforced key-authority lifetime if one-minute revocation is required. Test deletion while publication reads fail.

The outstanding P1 remains the same billing fault family across rounds. This is the final round: I recommend refusing rollback below protocol support until the full stale-publication window and in-flight fills have drained. Retaining a compatible refusal handler is the alternative; another nominal poll delay does not close the gap.

**Verdict: revise.**