| Round-1 finding | Disposition | Revision-2 resolution or remaining gap |
|---|---|---|
| 1. Helper inspection bypasses admission | **Resolved** | §6 step 5 puts every helper operation behind admission and single-flight; §§8–9 add the socket connection limit and bounded queue. |
| 2. App recreation restores a retired signing key | **Partly — P1 remains** | §5 replaces derivation with random keys, but [line 213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:213) caches decrypted keys by `(host, epoch)`. Recreating an app on the same hostname restarts at epoch 1, so a warm edge can reuse the old decrypted key despite receiving a different envelope. Bind cache entries to the published owner and envelope identity, and test recreation without restarting the edge. |
| 3. Busy fallback leaks metadata | **Resolved** | §6 step 5 returns a non-cacheable 503 instead of original bytes. §7 explicitly limits the metadata guarantee to `resized` responses. |
| 4. Failed far-source fills lack consistent billing | **Partly — P1 remains** | §6’s internal-fill protocol fixes generation mismatch and disarming on a compatible home. However, [lines 342–347](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:342) assume published image support proves the home still understands the protocol. After a rollback, a far edge can retain that publication for an hour ([homemap.go:1324](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/homemap.go:1324)). The old home treats the unknown assertion as an ordinary metered hop ([assetcatch.go:333](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/edge/assetcatch.go:333)); the far edge then meters its refusal too. Specify a rollback barrier that drains published capability before removing protocol support, or retain a compatible refusal handler. Test stale capability against an old home. |
| 5. Helper output lacks a byte bound and reservation | **Resolved** | §6 step 6 and §8 specify a 16 MiB output cap, reservation before receiving output, bounded reads, and cleanup on failure. |
| 6. Busy fallback extends freshness | **Resolved** | §6 removes the cacheable fallback and preserves source expiry and age for variants. §15 includes expiry while waiting for admission. |
| 7. Cacheable sources may forbid transformation | **Resolved** | §6 step 4 explicitly refuses `no-transform`, including cached sources and signed requests. |

Reviewed revision 2 at `15b07973aef69715d5fbdd09b36c01eb35207c2c`. The following findings are new.

1. **P2 — Signers receive the key but not its epoch.**

   **Sections:** §5, §12. **Invariant:** An app must receive everything required to construct a valid signature.

   [§5:197](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:197) defines `CARLOS_IMAGE_KEY` as only the base64url-encoded random bytes. The signature requires an epoch at [line 238](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:238), but no app-facing epoch value is specified. The CLI likewise promises signing from that environment variable alone.

   After rotation, a signer receives a new key but cannot determine its epoch. Continuing to use `1` produces invalid URLs.

   **Fix:** Deliver the epoch and key together in one versioned value, or specify an accompanying epoch variable updated atomically with the key. Include rotation in the Go, JavaScript, and CLI signing tests.

2. **P2 — Newly created instances have no defined way to inherit image keys.**

   **Section:** §5. **Invariant:** Every instance of an enabled app must publish the same current and previous signing keys.

   [§5:204–232](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:204) specifies fan-out to existing instance records at mint and rotation. It does not specify where the authoritative key pair persists or how later instances acquire it. The asset-purge precedent only walks existing records ([apiassets.go:87](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/console/apiassets.go:87)); instance creation separately initializes its asset generation ([apiinstances.go:2186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/internal/console/apiinstances.go:2186)).

   Creating another instance after enabling signed resizing can therefore produce a hostname that rejects the app’s signed URLs.

   **Fix:** Define authoritative app-level key state and require every instance-creation path to copy it, coordinated with rotation and deletion. Test creation after mint, after rotation, and during rotation.

3. **P2 — Automatic format selection depends on information unavailable at lookup time.**

   **Sections:** §6 steps 2–5, §7, §8. **Invariant:** Cache lookup and single-flight identity must be computable before decoding.

   [§6:265](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:265) requires the resolved output format for variant lookup before acquiring the source. But [§7:373](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:373) chooses JPEG versus PNG based on source transparency. The helper request also requires an already resolved format at [§8:391](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize/docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:391).

   For an uncached transparent source and a client accepting neither AVIF nor WebP, the specified sequence cannot determine that format.

   **Fix:** Define a pre-decode negotiation identity such as `jpeg-or-png`, use it for lookup and single-flight, and let the admitted helper resolve transparency and report the actual output format. Alternatively, specify a persisted source-metadata lookup that resolves this dependency.

**Verdict: revise.**