R1 #1 — **Resolved (P1):** Separate policies prevent stale `GrantIn` convergence from overwriting revocation.
R1 #2 — **Partly resolved (P1):** Both rotation paths are covered, but other key-retirement paths remain uncovered.
R1 #3 — **Resolved (P1):** Either feature switch now grants the multipart actions.
R1 #4 — **Resolved (P2):** The extended holdoff and returned-session check address minting credentials already revoked.
R1 #5 — **Resolved (P2):** Separate state and policy preserve existing revocations across rollback; older rotation behavior is disclosed.
R1 #6 — **Resolved (P2):** Explicit session Denies address resource-policy grants.
R1 #7 — **Resolved (P2):** Pending rotations and orphan keys now have distinct recovery instructions.

Reviewed commit `63de2400d8ff9e276f45e1d43ffe5d441f94cc2f`. Local source and SDK inspection only, plus an in-memory policy-size calculation. No network calls, file edits, or test suites.

1. **P1 — §2.3: Key retirement still has paths without session revocation.** Carried forward from R1 #2.

   **Evidence:** [Design:160](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:160) promises revocation wherever the platform retires a key, but specifies only `RotateFinish` and `RotateIn`’s pending-key deletion. Grant repair also reaps the current key at [walk.go:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:370). Rotation reaps unrecorded keys at [walk.go:552](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:552), including potentially delivered keys whose final record write failed.

   **Failure scenario:** A leaked app key mints a 36-hour session. Missing delivered configuration triggers grant repair, which deletes that key and delivers a replacement. Neither specified revocation hook runs, so the leaked session survives.

   **Concrete fix:** Route every retirement of a potentially delivered key through one durable retirement operation, including grant repair and orphan-key recovery. Test both missing-config repair and delivered-but-unrecorded recovery. Keep single-use mint-key cleanup distinct: deleting that key must preserve the session intentionally returned.

   **Fault family:** Retiring a credential must also retire the sessions derived from it.

2. **P1 — §2.3: The revocation cutoff can precede sessions minted before key deletion completes.**

   **Evidence:** [Design:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:167) writes revocation before deleting the key. [Design:174](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:174) budgets one minute for clock skew, but no additional interval for retirement. The app can mint directly using its still-live key ([Design:150](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:150)).

   **Failure scenario:** AWS time is 12:00:00 and the console is exactly one minute behind, within the stated assumption. The cutoff becomes 12:00:00. Before deletion finishes, the thief mints at 12:00:05. That session falls after the cutoff and survives even once the Deny propagates. Console mint refusal and its returned-session check do not govern this direct STS request.

   **Concrete fix:** Define a retirement protocol that covers the entire remaining issuance interval, including key-disable/delete propagation. Persist an unfinished-retirement state and refuse to report completion until its revocation covers that interval; use a fail-closed session Deny when the interval cannot be bounded. Test direct minting during retirement with maximum permitted clock skew and delayed deletion.

   **Fault family:** Retiring a credential must also retire the sessions derived from it.

3. **P2 — §2.3, §9: Older teardown does not leave the store standing.**

   **Evidence:** [Design:145](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:145) describes the failure as leaving the store standing. Existing teardown empties and deletes the bucket first ([walk.go:777](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/walk.go:777)). `DeleteUser` then removes the keys and `carlos-store` policy before attempting the user deletion that will fail ([aws.go:562](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/objstore/aws.go:562)).

   **Failure scenario:** After rollback, teardown returns an error with the bucket and data already gone, leaving the user, sessions policy, and stale record.

   **Concrete fix:** Describe this partial teardown accurately and require a current console to complete cleanup. Do not describe the remaining estate as an intact store.

   **Fault family:** Rollback documentation must accurately describe destructive partial completion.

4. **P2 — §2.3: The teardown/re-create residual understates duration and authority.**

   **Evidence:** [Design:196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:196) limits the hypothetical residual to prefix writes for 24 hours. The same design permits app-minted sessions lasting 36 hours with the app key’s broader permissions ([Design:150](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:150)); the installed SDK confirms that duration ceiling ([GetFederationToken:35](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/service/sts@v1.45.6/api_op_GetFederationToken.go:35)).

   **Failure scenario:** Under the design’s stated name-reuse hypothesis, an app-minted session could regain broader store access for up to 36 hours.

   **Concrete fix:** Assess and disclose the residual using the maximum app-minted session lifetime and authority, or prevent that reuse. This finding does not assert that AWS actually restores sessions by name.

   **Fault family:** Lifecycle risk assessment must include every credential issuance path.

The retirement fault family remains open for two consecutive rounds. Under stopping rule 2, stop incremental fixes and choose: gate feature enablement, cut the federation-based feature, or enforce retirement through one operation with guard tests. I recommend the third option.

**NOT READY**