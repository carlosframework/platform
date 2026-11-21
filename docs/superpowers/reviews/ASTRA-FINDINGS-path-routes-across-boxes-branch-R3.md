- **R2 P1 — Partly resolved.** Direct cross-box imports are refused, but concurrent writes, recovery and stale routing state still bypass the refusal.
- **R1 P1-2, resolved in R2 — Resolved.** The HA identity fix is unchanged.
- **R1 P2-3, resolved in R2 — Resolved.** Home-map and mesh-key upgrade revalidation remain connected.

Reviewed `76c9cd2d..09097e06`. Checkout `b3153fd8` adds review briefs only. The findings below are verified by source inspection, not an executed reproduction.

1. **P1 — A paused republish can restore a cross-box prefix during an import.** Spec §7.6; paths endpoint.

   **Evidence:** [openImportPathsRefusal](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:127) saves `prev` before the write. [SetClaimPaths](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/claims.go:1176) independently rereads the claim and writes against that newer version. The post-write check still compares against the original `prev`; [no additions means immediate acceptance](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:172).

   **Failure scenario:** The claim contains `/far → T` on another box. Publisher P starts republishing that same map and pauses after its precheck. Publisher Q clears the map, then an import begins successfully. P resumes, overwrites the now-empty claim, and passes its postcheck because its requested map equals its original `prev`. An open import and cross-box prefix remain together.

   The rollback has the same stale-predecessor problem: [withdrawRacedPaths](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:163) can restore an older cross-box map after another publisher cleared it and admitted an import. Its fresh ETag protects the restore write, but does not establish that `prev` remains safe.

   **Fix:** Coordinate import admission and path mutation under one durable exclusion mechanism. Bind validation and rollback to the actual claim version being replaced, and restart validation after conflicts. Add the paused-republish and stale-rollback schedules as witnesses.

   **Fault family:** front admission must survive path selection and relocation — concurrent mutation.

2. **P1 — Removing prefixes from the claim does not establish that receivers stopped serving them.** Spec §7.6; import admission.

   **Evidence:** [importPathsRefusal](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:92) checks only the current claim and immediately accepts an empty map. However, [path reconciliation retains rows for unreadable claims](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/pathwrite.go:105), and [home-map refresh retains previous publications after failures](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:641). [Case 3 selection](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:451) can therefore still select the local target using the old map and front permission.

   **Failure scenario:** Follow the new refusal’s instructions: remove H’s cross-box prefix, then import H. Box B retains both the old prefix and H’s old `Front=true` publication. After A installs H’s import gate, B still serves the prefix through ungated T. Failed refreshes can preserve this indefinitely.

   Moving a same-box target away during an open import creates the same exposure. The [move gate](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/apiinstancemove.go:602) checks the moved target’s seed, not imports on fronts that reference it.

   **Fix:** Keep import admission refused until previous cross-box routing is demonstrably withdrawn from serving receivers; refuse when that cannot be established. Prevent target relocation from invalidating the exclusion while the import is open. A fixed propagation delay is insufficient.

   **Fault family:** front admission must survive path selection and relocation — distributed stale authority.

3. **P1 — Lifetime recovery bypasses the new import refusal.** Spec §7.6; pending import creation.

   **Evidence:** [beginImport returns before its recheck for pending lifetime creates](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/apiinstanceimport.go:205). [importOpenAt](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:210) treats an absent record as no open import. Recovery later calls [allocRecordLocked](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/lifetimes_recovery.go:231), whose [record publication](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/lifetimes_create.go:494) does not check cross-box paths. The subsequent [stopped transition](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/apiinstanceimport.go:762) also lacks that check.

   **Failure scenario:** Begin leaves a durable allocation pending before the record exists. A cross-box prefix is then published successfully. Recovery creates the import record without checking the prefix. The recovered import can subsequently advance toward swap with that prefix still present.

   **Fix:** Include pending import allocations in the shared exclusion, and make recovery enforce it before publishing or accepting a recovered import record. Cover recovery after failures before and after the record write.

   **Fault family:** front admission must survive path selection and relocation — recovery bypasses admission.

4. **P1 — The paths endpoint accepts incomplete placement evidence as proof of co-location.** Spec §7.6; placement check.

   **Evidence:** [crossBoxAddedRefusal](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:185) checks `err` but ignores snapshot completeness. [ReadSnapshot](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edgesfile/snapshot.go:263) skips unreadable files, sets `Complete=false`, and returns a nil error. [pathTargetsLeaveFront](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/importpaths.go:52) then reasons only over the surviving files.

   **Failure scenario:** A’s publication lists H and T; B’s publication lists T without H, for example during a move or while an old publication remains. During H’s import, B’s file becomes unreadable. Adding a prefix to T succeeds because the surviving evidence appears co-located, although B can serve T independently of H’s gate.

   Begin’s existing `seedRegionReady` completeness check protects its normal path; the paths endpoint has no equivalent protection.

   **Fix:** Require complete publisher evidence before accepting co-location, including live boxes missing publications. Add a test where the omitted publisher is the only evidence that the target crosses boxes.

   **Fault family:** front admission must survive path selection and relocation — incomplete admission evidence.

No additional P2 or P3 findings in this fix.

**Residual-concern assessment**

| Concern | Assessment |
|---|---|
| Begin/publish race | Still a blocker: the two-operation witnesses miss the additional publisher in finding 1. |
| Pending begin recovered later | Blocker, finding 3. |
| Target moved during an open import | Blocker, finding 2. `PathFront` propagation has no guaranteed completion bound. |
| Restore rereads because no write ETag is returned | Unsafe as implemented, finding 1. The fresh ETag does not validate the saved predecessor. |
| Retired publications and unlisted targets refuse imports | Acceptable conservative refusals. |
| Demo claims excluded | Acceptable: demo routes are excluded by `pathRouteKind`. |
| Pending refusal-copy review | Still required before merge. |
| Stale `PathFront` comment | Keep as a documentation follow-up; it overstates protection before refresh. |

**Deferred-item triage**

- **Must resolve before merge:** the import-admission failures above and pending copy approval.
- **Previously addressed:** missing-trigger fallback, replacement-database epochs, unread-claim preservation, and home-map/mesh-key upgrade invalidation.
- **Keep deferred:** memo lifetime, SQL duplication, mutable fixtures, guard/test-strength improvements, certificate serial generation, mixed-case Host coverage, comments and benchmark defaults.
- **Keep as operational follow-ups:** same-file restore epochs, concurrent intermediate-schema migration, rollout-checker limitations and the broader HA upgrade model.
- **Retain accepted rulings:** cold Reload cost, platform-alias canonicalization, regional fallback, cross-box response-cache removal and login refusal semantics.

The blockers share the existing **front-admission** fault family: the refusal is not maintained across every writer, recovery path and receiver’s retained state. Complete upfront exclusion would remove these cases; cutting cross-box selection would also remove the bypass. This is round **3 of 3**; another review round requires Paul’s authorization.

Targeted tests could not start because Go could not create its work directory on the read-only filesystem. Go diff whitespace checks passed. No files changed, no subagents or full suites ran, and `GOCACHE` remained unset.

NOT READY