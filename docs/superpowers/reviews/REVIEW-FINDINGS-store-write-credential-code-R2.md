R1 #1 — **Partly resolved, P1:** floor deletion is blocked, but named-unit recovery still bypasses the rollback gate.
R1 #2 — **Resolved:** production checks existence through a bounded listing without reading the floor’s body.
R1 #3 — **Resolved:** writer ownership now gates minting, policy changes and deletion.
R1 #4 — **Resolved:** the census proposal and chain entry exist; the changed fingerprints and final seal match.
R1 #5 — **Resolved:** the command projection and parity row are present.
R1 #6 — **Resolved:** the comment states the lock requirements, and a test covers validation failure after a policy write.

Reviewed `a246a44b68d375e37149f501c9ba670ca72a38e7` against local `origin/main` (`d74dff114597775618926c0400842b5d728d1018`). No network calls, edits, subagents or full suites. Targeted offline tests could not start because Go attempted to update the read-only `go.mod`.

1. **P1 — A: Named-unit recovery can install a writer-unaware console despite the floor.**

   **Evidence:** The new check exists in [adopt.go:1739](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/adopt.go:1739). However, `PassFilter` invokes recovery first and excludes handled routes from ordinary adoption at [adopt.go:588](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/adopt.go:588). Active named-unit recovery directly calls `PointLive`, then restarts the unit at [namedrecovery_active.go:191](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/host/namedrecovery_active.go:191). Stopped-unit recovery also calls `PointLive` directly at [namedrecovery.go:120](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/host/namedrecovery.go:120). Neither path checks the floor; their shared [StageSignedHead](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/signedhead.go:11) does not either.

   **Failure scenario:** After phase 2 creates a writer and floor, promote a valid, signed console release predating writers. With nonlegacy named-unit recovery enabled, the root pass can install and restart that release before reaching `adoptHost`. The older console can then purge the store without retiring its writer or maintain storage denial without updating the writer.

   **Concrete fix:** Enforce console-floor admission through one shared operation covering ordinary adoption and both named-unit recovery paths. Add witnesses with an existing floor and a signed pre-floor console for each path, including floor-read failure.

   **Fault family:** Version changes must preserve credential retirement and storage enforcement. This carries forward R1 #1’s unresolved invariant and design round 3’s P1.

2. **P2 — C: A failed first mint can leave a writer-name claim that teardown never releases.**

   **Evidence:** Minting acquires the writer claim at [writecred.go:465](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred.go:465), before either the floor write or state write can fail. Teardown releases that claim only inside `wc != nil` at [walk.go:825](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:825). Its final name cleanup covers only the store user and bucket at [nameclaim.go:330](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/nameclaim.go:330).

   **Failure scenario:** `bab/shop-eu` claims its writer name, then the floor or state write fails. Destroying the store succeeds but leaves the global writer claim. Subsequently, `bab/shop` with environment `eu` can provision its store yet cannot mint credentials because the deleted store still owns the colliding writer name. App-prefix purging cannot remove this global claim.

   **Concrete fix:** Release this store’s owned writer claim during teardown even when no write-credentials state exists, preserving ownership checks and user-before-claim deletion ordering. Test failures at both writes followed by teardown and name reuse.

   **Fault family:** Teardown must release names reserved by partially completed creation.

No additional P1 or P2 found in part B.

The census fingerprints match, but I withhold integration approval for `adoptHost` and the `internal/release` envelope because of finding 1, and for `internal/objstore` pending finding 2. The other proposed units and envelopes preserve their stated root-read boundaries. No verdict was posted externally.

The rollback fault family has recurred. Under stopping rule 2, stop incremental fixes and choose between refusing unsupported recovery upfront, cutting the affected feature, or enforcing the invariant centrally with guard tests. I recommend the central invariant.

**NOT READY**