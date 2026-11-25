R1 #1 (P1) — **Resolved for revocation:** the proposed doors take both locks; the separate write-then-validate claim needs correction below.
R1 #2 (P1) — **Moot under option B:** app keys cannot mint sessions.
R1 #3 (P1) — **Resolved:** either feature switch enables the multipart actions.
R1 #4 (P2) — **Resolved:** the skew allowance, extended holdoff and returned-session check address premature minting.
R1 #5 (P2) — **Resolved for existing revocations:** older consoles do not rewrite the writer’s policy; rollback has another failure below.
R1 #6 (P2) — **Resolved:** explicit session Denies constrain resource-policy grants.
R1 #7 (P2) — **Moot under option B:** writer-key cleanup is independent of app rotation.
R2 #1 (P1) — **Moot under option B:** app-key retirement no longer leaves app-minted sessions.
R2 #2 (P1) — **Resolved within the single-console lock model:** issuance cannot bypass the console’s revocation checks.
R2 #3 (P2) — **Partly resolved:** teardown’s description changed, but the claimed preservation of the state object fails during app purge.
R2 #4 (P2) — **Resolved:** console-only issuance limits the stated residual to prefix writes for 24 hours.

Reviewed design at `ae294e14f71de70b4d7e77e7af657b9fd904f5d8`, against locally available `origin/main` at `edaed8360ab2dd9e093f78b1558029ebecc40beb`. No network calls, file edits, subagents or test suites. In-memory calculations give 1,274 characters for the maximum writer policy and 1,337 for the maximum session policy.

1. **P1 — §10: rollback can erase the writer’s inventory while leaving its authority live.**

   **Evidence:** [Design:384](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:384) claims the state object survives older teardown and prevents name reuse. However, the existing app-purge door tears down stores and then sweeps the app prefix ([ownership.go:625](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/ownership.go:625), [ownership.go:670](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/ownership.go:670)). The sweep lists and deletes arbitrary keys under that prefix, including `write-credentials.json` ([trash.go:354](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/trash.go:354), [trash.go:401](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/release/trash.go:401)).

   **Failure scenario:** Mint a session, roll back, then purge the app. The older console removes the store and state object but leaves the writer user and policy. Recreating the bucket—or adopting that now-unclaimed bucket name for another store—leaves the old session authorized to write its original prefix until expiry. This requires no assumption about sessions surviving user deletion: the writer was never deleted.

   Rollback also leaves storage enforcement stale beyond merely restarting a current console: the older convergence pass records `WritesDenyApplied=true`, and subsequent passes skip an apparently applied denial ([planstorage.go:91](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/planstorage.go:91), [planstorage.go:150](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/planstorage.go:150)).

   **Fix:** Prohibit rollback to writer-unaware consoles while writer estate exists. Specify a pre-rollback procedure that stops issuance, retires writer authority and handles outstanding sessions before allowing older teardown or convergence. Alternatively, require a compatibility release that preserves this inventory and enforces its lifecycle.

   **Fault family:** Version changes must preserve credential retirement and storage enforcement.

2. **P2 — §2.3: write-then-validate does not establish the claimed last-write guarantee.**

   **Evidence:** [Design:148](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:148) writes the policy before validation, bounds retries, and then claims the last write necessarily uses current inputs.

   **Failure scenario:** For the concurrent-writer interleaving this section claims to handle, a writer reads old inputs, another writer installs the current policy, and the first overwrites it. A failed validation read, cancellation or exhausted retry budget can leave that stale overwrite last.

   This is **not a demonstrated same-process revocation race**: mint and revoke take both locks. Moreover, private-store callers take the account lock when plans are enabled ([instanceprivatestore.go:211](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/instanceprivatestore.go:211), [plancaps.go:247](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/internal/console/plancaps.go:247)). The safety argument needs those exclusions.

   **Fix:** State and require the lock discipline that prevents security inputs changing across policy writes, including the single-console assumption. Treat validation as retry assistance, not an unconditional safety proof. Cover failure after a successful policy write in the proposed tests.

   **Fault family:** Security policy convergence must remain safe when a writer fails.

3. **P2 — §7: “store users … nothing new” understates the boundary change.**

   **Evidence:** [Design:330](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/docs/superpowers/specs/2026-11-25-store-write-credential-design.md:330) says existing app keys gain nothing. On `main`, `storePolicyJSON` already allows both multipart actions (`internal/objstore/aws.go:240–242`), while the boundary permits them only with `store_conversion` ([main.tf:839](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential/infra/modules/region-host/main.tf:839)).

   **Failure scenario:** Enabling write credentials with conversion disabled newly permits existing app keys to list multipart parts and abort uploads.

   **Fix:** Say that app keys gain those two operations in that configuration, while gaining no STS authority. Test that effective permission change.

   **Fault family:** Permission-impact descriptions must account for every affected principal.

The single P1 comes from allowing writer-unaware rollback. Refusing that case until writer authority is retired removes it without cutting the requested feature. Round 3 is exhausted; another review round requires Paul’s approval.

**NOT READY**