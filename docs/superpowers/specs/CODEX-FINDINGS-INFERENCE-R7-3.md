- **R2-1 — partly resolved, P1:** the lease fences publication attempts, but stale-state detection and adoption can still resurrect revoked credentials; R3-1 and R3-2.
- **R2-2 — resolved by scope refusal:** automatic serving after restore is gated; replica authenticity remains explicitly unprovided and subject to §16 question 10.
- **R2-3 — resolved:** requests are now bound to their admitting token’s lifetime. Contradictory test instructions remain as R3-6, P2.
- **R2-4 — partly resolved, P1:** entry IDs remove the cumulative-total error, but recovery omits the account’s fixed inference currency; R3-3.
- **R2-5 — resolved:** inference credits no longer write billing currency.
- **R2-6 — resolved:** supplementary `carlos` membership permits reading the off-cloud credentials without granting other `carlos` processes access to the private key or database.
- **R2-7 — partly resolved, P1:** individual purge and unlink reach `forgetAppTx`; account reaping does not; R3-4.
- **R2-8 — partly resolved, P2:** changed GETs and periodic bundle comparisons are corrected, but the budget remains incomplete; R3-7.
- **R1-3 — resolved:** another token’s renewal no longer extends an admitted request.
- **R1-7 — resolved:** the off-cloud credential-file access gap is closed.
- **R1-9 — partly resolved, P1:** financial recovery still omits currency reconciliation; R3-3.
- **R1-11 — resolved:** first-credit currency fixing has its own transaction and requires no billing customer.
- **R1-12 — partly resolved, P2:** remaining request-budget omissions are carried in R3-7.

1. **R3-1 — P1 — §6.3: replaying the bucket object bypasses the stale-publisher gate.**

   **Evidence:** publication stops only when the bucket revision exceeds the database revision; an unverifiable object becomes revision zero ([spec:875](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:875)). The gateway rejects only lower revisions ([spec:998](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:998)). Platform-box roles can replace the object ([main.tf:191](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/infra/modules/region-host/main.tf:191)). The policy lease fences concurrent attempts; it does not recover their authoritative state ([policylease.go:23](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/policylease.go:23)).

   **Failure:** revision 10 enables a credential; revision 11 disables it. A successor has revision-10 SQL state. A compromised box replays the signed revision-10 object before the successor acquires the lease. The successor passes the comparison and signs its stale state as revision 11 with a fresh expiry. Even a gateway that saw the disable accepts that equal revision. Subsequent re-signing preserves the resurrected credential indefinitely, defeating the one-hour bound.

   **Fix:** refuse publishing after restore or writer takeover until freshness is established independently of this mutable object. If that cannot be established, require a recovery procedure that retires recovered credentials. Also reject conflicting content at an already-seen revision; that alone does not solve later stale revisions.

   **Fault family:** authoritative state and revocation must survive writer changes and restore.

2. **R3-2 — P1 — §6.3: the adoption exception can preserve a credential disabled after the backup.**

   **Evidence:** adoption retains a credential absent from the newer object if it was minted locally after the last publish ([spec:905](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:905)). The lifecycle persists the credential before publication ([spec:773](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:773)).

   **Failure:** take a backup after minting credential K but before publishing it. Subsequently publish K, then disable it and publish that removal. Restore the backup and adopt the current object. K is absent from the object but qualifies as “minted … after its last publish,” so adoption preserves it and publication restores its authority. This requires no malicious bucket writer.

   **Fix:** remove the exception for recovered state: credentials absent from the adopted object must be retired and explicitly re-enabled with new secrets. Keeping unpublished mints would require durable provenance that distinguishes genuinely new work from work subsequently published and revoked.

   **Fault family:** authoritative state and revocation must survive restore; “revocation wins” must hold across the backup boundary.

3. **R3-3 — P1 — §6.3/§8.1/§8.8: adoption imports credits without reconciling their immutable currency.**

   **Evidence:** adoption unions credit entries but specifies no merge for `inference_accounts` ([spec:911](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:911)). The first credit fixes currency permanently ([spec:1112](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1112)). New credits after restore are permitted, while wrong-currency entries are permanently refused ([spec:1356](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1356)).

   **Failure:** the gateway has applied an account’s first EUR credit. Restore the console to before that credit and record a USD credit before adoption. The console fixes USD locally. Adoption imports the authentic EUR entry without resolving the conflicting account currency. The existing EUR gateway permanently refuses the new USD credit; the console continues creating credits in its immutable USD currency.

   **Fix:** gate new credits until recovery reconciles the fixed inference currency. Carry that currency as durable signed account state independently of the 90-day credit window, and refuse adoption on conflicting bindings rather than permanently consuming new credit IDs.

   **Fault family:** financial history and currency consistency across restore.

4. **R3-4 — P1 — §6: account reaping bypasses the proposed identity cleanup.**

   **Evidence:** the spec attributes account-deletion cleanup to `forgetAppTx` ([spec:795](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:795)). However, `ReapAccount` directly deletes app rows and tombstones the account without calling that helper ([store.go:1943](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/store.go:1943), [store.go:1974](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/store.go:1974)). The proposed changes name neither this path nor a cascading constraint or projection join that excludes orphaned identities.

   **Failure:** reconciliation reaps a tombstoned account containing an enabled app. Its `inference_apps` row survives the specified cleanup and remains publishable. Existing app keys and grants can continue spending its remaining balance.

   **Fix:** include `ReapAccount` in transactional inference cleanup and pending publication. Bind identities to the existing `apps.lifetime` identifier ([lifetimes_store.go:476](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/lifetimes_store.go:476)), and require projection to match a surviving app lifetime in a live account. Test account reaping alongside individual purge and unlink.

   **Fault family:** credentials must not outlive their parent identity.

5. **R3-5 — P2 — §7.2/§8.8: the heartbeat cannot establish which older credits remain unapplied.**

   **Evidence:** the heartbeat contains only 90 days of applied IDs ([spec:1083](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1083)), but the console retains all entries and promises to identify unapplied older entries for re-entry ([spec:1338](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1338), [spec:1364](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1364)).

   **Failure:** after day 90, an applied entry and an unapplied entry are both absent from the heartbeat. Comparing IDs reports both as missing. Re-entering an already-applied credit with a fresh ID applies it again. Adoption likewise cannot reconstruct all lost console history from a recent-only object.

   **Fix:** distinguish “unknown outside the reporting window” from “unapplied.” Specify durable application acknowledgements or an operator reconciliation path before recommending re-entry, and narrow the claim that adoption restores every applied entry.

   **Fault family:** financial-history completeness and truthful reconciliation.

6. **R3-6 — P2 — §8.5/§17: the cut rules and required tests contradict token-bound streams.**

   **Evidence:** §4.2 requires retirement to cut the retiring token’s streams ([spec:424](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:424)). §17 still requires the third mint to retire the oldest token **without** cutting its streams ([spec:1748](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1748)); §8.5 still names only the grant’s last-token expiry ([spec:1230](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1230)).

   **Failure:** an implementation following §4.2 cannot satisfy the stated retirement test.

   **Fix:** update both passages to require cuts on the admitting token’s expiry or retirement, including while another token remains live.

   **Fault family:** credential lifetime must bound continuing authority.

7. **R3-7 — P2 — §10: the request budget still omits feature-owned traffic.**

   **Evidence:** lease renewals are counted as zero additional requests ([spec:1478](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1478)), but the existing lease is lazy and costs 288 renewals daily once acquired ([policylease.go:15](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/policylease.go:15)). The feature also adds a dedicated replicator ([spec:568](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:568)); replicated writes issue storage requests ([replica.go:192](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/third_party/litestream/replica.go:192)). These are absent from the total.

   **Failure:** enabling inference on a deployment without an already-active policy writer introduces the lease traffic. Persisting authority revisions and financial activity also produces replication traffic outside the proposed `release.Store` call counter.

   **Fix:** state when the lease cost is shared, include its otherwise-incremental cost, and budget replication separately with explicit quiet-day and active-day assumptions. Extend measurement beyond gateway and console store calls.

   **Fault family:** request-budget completeness.

The P1s do **not** all share one cause. R3-1 through R3-3 concern recovery without complete authoritative state; R3-4 concerns a deletion path bypassing cleanup. Refusing restore/takeover until independently verified recovery, and cutting adoption’s credential-preservation exception, would remove the corresponding recovery cases. Removing adoption alone would leave R3-1. Account reaping needs the stated cleanup or an upfront refusal while inference identities remain. This is the final round; these are decisions for Paul, not authorization for another revision cycle.

**NOT READY — P1s R3-1, R3-2, R3-3 and R3-4 remain.**