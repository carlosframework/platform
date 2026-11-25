Reviewed commit `bd09d8f619393e3ef11e611ac9d289df6a58c1a3`. No network calls, file edits or tests.

1. **P1 — §2.3, §5: `RotateFinish` can race with policy convergence and lose revocation.**

   **Evidence:** The design adds policy convergence to `RotateFinish`, but the existing handler takes only the store walk lock ([apistore.go:1067](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/apistore.go:1067)). Storage-limit convergence takes the account lock and calls `GrantIn` without the walk lock ([planstorage.go:66](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/planstorage.go:66), [planstorage.go:144](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/planstorage.go:144)). `EnsureUser` replaces the entire inline policy ([aws.go:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/aws.go:484)).

   **Failure scenario:** Convergence reads the record before revocation, pauses, then overwrites the newly installed revocation Deny with its stale policy. Previously revoked sessions regain access. `WithAppMutation` supplies no exclusion on ordinary deployments ([app_mutation.go:12](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/app_mutation.go:12)).

   **Fix:** Explicitly require `RotateFinish` to acquire the account lock before the walk lock, covering the record read, revocation write and policy convergence. Add an interleaving test against another policy writer.

   **Fault family:** Revocation must survive every concurrent policy rewrite.

2. **P1 — §2.3: A repeated rotation retires a key without revoking its sessions.**

   **Evidence:** The design attaches revocation to `RotateFinish`. However, `RotateIn` itself deletes an earlier pending key ([walk.go:544](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:544)); the documented contract explicitly treats a second rotation as finishing the oldest key ([walk.go:492](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:492)).

   **Failure scenario:** A leaked key mints a 36-hour session. The member rotates twice. The leaked key is deleted, but its session remains usable because neither rotation calls the proposed revocation path.

   **Fix:** Apply session revocation when `RotateIn` retires a pending key too, using a shared, retryable retirement operation. Test rotation twice without an intervening finish.

   **Fault family:** Retiring a credential must also retire the sessions derived from it.

3. **P1 — §7: The proposed boundary does not grant two promised operations.**

   **Evidence:** The current boundary permits `AbortMultipartUpload` and `ListMultipartUploadParts` only when `store_conversion` is enabled ([main.tf:837](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/infra/modules/region-host/main.tf:837)). Section 7 adds only `sts:GetFederationToken` and requires only `store_bucket_prefix`.

   **Failure scenario:** With `store_write_credentials=true` and `store_conversion=false`, minting succeeds, but the issued credential cannot list parts or abort an upload despite §1 and §3 promising those permissions.

   **Fix:** Include those two S3 actions when either switch is enabled. Test the write-credentials-only configuration against the rendered boundary.

   **Fault family:** Every advertised operation must be permitted through all policy layers.

4. **P2 — §2.3: The one-minute mint refusal does not establish the stated clock guarantee.**

   **Evidence:** [Design:122](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:122) sets the cutoff to console time plus one minute and resumes minting when that local timestamp passes.

   **Failure scenario:** The console is 30 seconds ahead of AWS. After waiting one local minute, AWS’s issue time is still 30 seconds before the cutoff. The returned credential is born revoked, contrary to the stated guarantee.

   **Fix:** Define an explicit clock-error bound and a holdoff that accounts for it, or use a trustworthy AWS-time reference. Test both positive and negative skew.

   **Fault family:** Mint admission and revocation must compare times consistently.

5. **P2 — §9: Older writers can restore revoked access, not merely disable minting.**

   **Evidence:** Section 9 describes losing the STS Allow when an older console drops the block. The same block also holds `revoked_before`. Older code unmarshals into a struct without that field and marshals that struct back ([objstore.go:348](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/objstore.go:348), [objstore.go:379](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/objstore.go:379)); convergence replaces the policy wholesale.

   **Failure scenario:** After revocation, an older console rewrites the record and converges it. Removing the revocation Deny can restore an unexpired session’s S3 access. Removing permission to mint new sessions does not substitute for that Deny.

   **Fix:** State this consequence explicitly and define the rollback restriction, covering every record/policy writer. If rollback remains supported, preserve revocation state independently or enforce a compatibility gate. Account for app-minted sessions lasting 36 hours.

   **Fault family:** Revocation state must remain durable across version changes.

6. **P2 — §2–§3: The three-policy intersection is not a complete permission ceiling.**

   **Evidence:** The locally installed, repository-pinned STS SDK documents that a resource policy naming the federated session can grant permissions in addition to session policies ([api_op_GetFederationToken.go:69](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/service/sts@v1.45.6/api_op_GetFederationToken.go:69)). The proposed session policy relies on omitted Allows for reads and out-of-prefix access.

   **Failure scenario:** A resource policy granting the session access can invalidate the unconditional claim that its permissions are confined to the three listed policies.

   **Fix:** Either enforce explicit session Denies for prohibited actions and resources, or state and enforce the resource-policy restrictions required by the proof. Include resource-based grants in the policy-evaluation tests.

   **Fault family:** The credential ceiling must account for every source of authorization.

7. **P2 — §5: The two-key refusal gives an ineffective recovery instruction for an orphan key.**

   **Evidence:** [Design:188](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:188) tells both unfinished rotations and stray-key cases to finish rotation. Existing `RotateFinish` refuses when `PrevKeyID` is empty ([walk.go:620](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:620)).

   **Failure scenario:** A crashed mint leaves an extra key without a pending rotation. Following the 409’s instruction cannot recover the store.

   **Fix:** Distinguish pending rotation from an occupied slot without one. For the latter, direct the member through the existing rotate-and-finish recovery; retain the rule against mint-side reaping.

   **Fault family:** Every refusal must offer recovery that works for the detected state.

**NOT READY**