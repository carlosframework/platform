Reviewed `7002d13231f02e53bb1b17ffab84f1901926a05a` against local `origin/main` (`02fa02e3`). No network calls, edits, subagents or full suites. The targeted offline tests could not start because Go’s work directory is read-only.

1. **P1 — A: Deleting the floor re-enables writer-unaware rollback.**

   **Evidence:** [consolefloor.go:72](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/consolefloor.go:72) admits every console when the floor is absent. Region hosts have `s3:DeleteObject` over the deployment bucket at [main.tf:191](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/infra/modules/region-host/main.tf:191). There is no durable local floor, and subsequent mints with existing state do not restore the object.

   **Failure scenario:** After a writer exists, a deployment-bucket writer deletes the floor. A subsequent promotion of a valid, older console passes this gate. That console can purge the store while leaving its writer behind—the rollback failure this change must prevent.

   **Fix:** Protect the floor against deletion by deployment-bucket writers, including deletion through versioning or lifecycle rules, or enforce a durable floor through trusted state. Test floor removal after issuance.

   **Fault family:** Version changes must preserve credential retirement and storage enforcement.

2. **P1 — A: A forged floor can exhaust the adopting process’s memory.**

   **Evidence:** [consolefloor.go:72](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/consolefloor.go:72) calls `Store.Get` even though it only needs existence. Production `S3Store.Get` uses unbounded `io.ReadAll` at [store.go:987](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/store.go:987).

   **Failure scenario:** A region host writes a sufficiently large floor object. The next console adoption loads the entire object into memory, potentially killing the root or agent process and interrupting unrelated adoption work. Its effect exceeds refusing an old console.

   **Fix:** Use a streaming existence check without buffering the body, preserving refusal on read errors. Add an oversized-object test that verifies bounded consumption.

   **Fault family:** Lower-trust bucket input must not control root’s memory consumption.

3. **P1 — C: Legacy name collisions can share a writer and undo revocation.**

   **Evidence:** [writeStore:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred.go:370) validates record coordinates but never checks ownership or colliding stores. [claimRawConvergeWriterIn:345](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred.go:345) then overwrites the deterministic writer’s policy. Existing grants explicitly reject these collisions at [nameclaim.go:243](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/nameclaim.go:243).

   **Failure scenario:** Legacy stores `bab/shop-eu` and `bab/shop`, environment `eu`, both resolve to `carlos-w-bab-shop-eu`. Store A mints and revokes. Store B’s first mint uses its separate, unrevoked state and overwrites the shared writer policy, removing A’s revocation. Teardown also deletes this writer unconditionally, despite the shared-user handling immediately above it ([walk.go:823](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:823)).

   **Fix:** Enforce exclusive store-name ownership before writer creation or policy mutation, including legacy collisions. Make teardown respect writer ownership. Extend the existing shared-user fixture to cover mint, revoke and teardown.

   **Fault family:** One store must not rewrite or destroy another store’s credential authority.

4. **P1 — C: The root-read census has not been updated.**

   **Evidence:** The chain still ends with `release-copy-across-consoles` at [plan14-root-reads-chain.tsv:293](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/provision/testdata/plan14-root-reads-chain.tsv:293). The changed infrastructure remains pinned to the previous fingerprints at [plan14-root-reads-store-versioning.tsv:11](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/provision/testdata/plan14-root-reads-store-versioning.tsv:11).

   **Failure scenario:** `TestPlan14RootReadCensus` rejects this tip. I independently calculated both region-host directory fingerprints in memory; neither matches its effective census entry. The new root reads also have no branch proposal card.

   **Fix:** Generate the complete census proposal and card, obtain independent disposition approval, and verify the census after the security fixes.

   **Fault family:** Changes to root authority must match the reviewed census.

5. **P1 — C: The new command is missing from the CLI projection and parity table.**

   **Evidence:** [store.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/store.go:125) registers `store credential`. Neither parity file contains it. [TestCLIProjection:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/cli_projection_test.go:54) requires the checked-in projection to match the command tree.

   **Failure scenario:** `TestCLIProjection` fails. Regenerating only the projection then exposes the missing parity row through `TestParityCLIPaths` and `TestParityCLIAudience`.

   **Fix:** Add the customer command’s parity row and regenerate the projection and parity page.

   **Fault family:** Every runnable command must appear in the enforced command inventory.

6. **P2 — B: The implementation still claims the write-then-validate guarantee rejected in design round 3.**

   **Evidence:** [writecred.go:338](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred.go:338) says an older-input write is “always followed” by a newer one. Yet validation failure returns immediately at line 356, and retries stop after three attempts. [TestWriterPolicySurvivesRacingRevoke:431](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/writecred_test.go:431) covers successful validation only.

   **Failure scenario:** A policy write succeeds and its validation read fails; no corrective write follows. The ordinary callers’ locks supply the safety argument, but the implementation comment attributes it to retries.

   **Fix:** Document the single-console and caller-lock requirements here, describe validation as retry assistance, and test failure after a successful policy write. This is not a demonstrated ordinary same-process revocation race.

   **Fault family:** Security policy convergence must remain safe when a writer fails.

**NOT READY**