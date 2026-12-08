- **R1-1 — resolved:** credential hashes and enablement now come from inference-specific console tables.
- **R1-2 — resolved:** conditional authority reads and signed expiry replace the unsigned-index lease.
- **R1-3 — not resolved, P1:** renewal still extends streams admitted with expired or retired tokens; R2-3 below.
- **R1-4 — resolved:** registration under the grant mutex, the transactional revocation check and the closing tombstone address the reported races.
- **R1-5 — resolved:** failed settlements retain their usage figures and reservations until commit; the sweeper skips them.
- **R1-6 — resolved:** a downstream disconnect no longer selects estimated settlement.
- **R1-7 — partly resolved, P1:** EC2 credentials work, but the existing off-cloud credential-file path remains inaccessible; R2-6.
- **R1-8 — resolved:** the private directory and dedicated replicator address the original ownership conflict.
- **R1-9 — partly resolved, P1:** decreasing totals no longer reverse money, but new transactions can disappear into restored totals; R2-4.
- **R1-10 — resolved:** §2.2 explicitly accepts nullable assistant content with tool calls.
- **R1-11 — partly resolved:** the currency-only operation is specified, but its proposed serialization introduces a **P1** currency race; R2-5.
- **R1-12 — partly resolved, P2:** aggregation removes credit pagination, but the budget still omits recurring reads; R2-8.

1. **R2-1 — P1 — §6/§7: publication has no complete writer or restore protocol.**

   **Evidence:** [spec:864](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:864) requires publication on changes and every 15 minutes, with increasing revisions. It specifies neither writer fencing nor recovery of the console’s revision and authority after restore. The cited precedent explicitly handles competing writers and restored revisions ([apidoorkeys.go:63](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/apidoorkeys.go:63)). The policy writer additionally binds signing and publication attempts to a particular lease holding ([policylease.go:23](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/policylease.go:23)).

   **Failure:** console A disables an app; console B, holding older SQL state, subsequently signs that app as enabled with a fresh expiry. Equal revisions are not refused, and a higher revision is accepted. Even adding a writer lease would not make B’s stale database current when it takes over. Restoring the console creates the same problem: keeping its old counter stalls publication; advancing it without recovering the underlying state resurrects authority. Fresh signatures defeat the advertised one-hour bound.

   **Fix:** specify one fenced publisher, atomic revision/content recording, conditional publication, and a recovery gate that refuses signing from a restored or successor database until its authority state is reconciled. Test disable against re-sign, takeover and restore.

   **Fault family:** authoritative state and revocation must survive writer changes and restore.

2. **R2-2 — P1 — §5.1/§7.1: the replica bypasses the database’s isolation.**

   **Evidence:** [spec:548](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:548) treats write access to balances as equivalent to access to the vendor key. Nevertheless, [spec:555](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:555) places the replica in the deployment bucket, and [spec:935](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:935) restores it without an authenticity check. Platform-box roles have Get, Put and Delete access across that bucket ([main.tf:188](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/infra/modules/region-host/main.tf:188)).

   **Failure:** a compromised box replaces the replica with a valid SQLite database containing an inflated balance for an enabled app. The next restore imports that balance. Verification of the console’s authority object does not authenticate existing database balances.

   **Fix:** protect the replica from ordinary box-role writes using dedicated credentials and storage policy, or authenticate backups with a key unavailable to those roles and verify them before restore. Include tampered-replica refusal in the storage test.

   **Fault family:** untrusted storage becoming financial authority.

3. **R2-3 — P1 — §4.2: another token’s renewal extends a stolen token’s streams. Carry-forward R1-3.**

   **Evidence:** [spec:407](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:407) says renewal never extends an old token, but the following lifetime rule checks whether the **grant has any unexpired token**. It explicitly preserves streams belonging to retired tokens. The maximum stream duration remains 20 minutes ([spec:1169](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1169)).

   **Failure:** an attacker starts a stream just before stolen token A expires. The legitimate app renews the grant with token B. A’s stream continues receiving output for almost another 20 minutes, despite A having expired or been retired. The fallback now bounds an abandoned grant, not each leaked credential.

   **Fix:** bind downstream delivery to the token that admitted the request. Cut its streams at that token’s expiry or retirement; renewal authorizes subsequent requests. Upstream settlement may continue under §8.5. Pin this invariant with expiry and retirement tests while another token remains live.

   **Fault family:** credential lifetime must bound continuing authority.

4. **R2-4 — P1 — §8.8: forward-only totals can silently consume new credits or debits after restore. Carry-forward R1-9.**

   **Evidence:** [spec:1216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1216) applies positive differences and advances each folded total independently. The following text promises that new credits remain pending until reconciliation, but specifies no persistent recovery state or publication barrier enforcing that promise.

   **Failure:** the gateway has folded 100. The console restores to 60, then records a new credit of 50. Its total becomes 110; the stated fold applies only 10. The missing 40 is no longer detectable by comparing totals, and `credit_behind` clears. A new negative correction can be partially swallowed in the same way. This can happen before the gateway ever observes the lower total.

   **Fix:** gate new financial mutations and publication after console restore until history and folded positions are reconciled. Preserve new transactions separately from recovery adjustments; numerical catch-up must not count as reconciliation. Test restore followed by mutations both before and after the next gateway poll.

   **Fault family:** financial history and rollback protection across restore.

5. **R2-5 — P1 — §8.1: one SQLite connection does not serialize currency fixing with checkout. Carry-forward R1-11, with a new unsafe race.**

   **Evidence:** [spec:995](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:995) relies on `SetBillingCustomer` and the single connection. Checkout instead spans multiple database operations and provider calls under a billing lock ([billinghold.go:15](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/billinghold.go:15)). Subscription checkout calls `ensureCustomerLocked` without fixing currency, then creates the selected-currency session ([billingcheckout.go:307](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/billingcheckout.go:307)). Subsequent billing writes can overwrite currency ([billingstore.go:465](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/billingstore.go:465), [billingsync.go:92](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/billingsync.go:92)).

   **Failure:** a USD Checkout is open while billing currency remains unset. An inference credit fixes EUR. Completing the existing Checkout supplies USD subscription state, which overwrites the billing currency while `inference_accounts` remains EUR. Concurrent checkout preparation can also overwrite the new currency using a previously read row.

   **Fix:** coordinate first-credit currency fixing with the billing lock and existing checkout intents, including sessions already open or delivery-uncertain. Refuse conflicting outstanding purchases and prevent stale billing writes from changing a fixed currency.

   **Fault family:** account currency consistency.

6. **R2-6 — P1 — §5.1: retaining the off-cloud environment does not grant access to its credential file. Carry-forward R1-7.**

   **Evidence:** [spec:567](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:567) runs as `carlos-inference` using the host’s ordinary store environment. Off-cloud bootstrap points `AWS_SHARED_CREDENTIALS_FILE` at `/etc/carlos/credentials` ([bootstrap.go:420](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/bootstrap.go:420)). Credential repair enforces root ownership, group `carlos`, and mode 0640 ([offcloudcredentials_linux.go:83](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/offcloudcredentials_linux.go:83), [offcloudcredentials_linux.go:115](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/offcloudcredentials_linux.go:115)).

   **Failure:** on an off-cloud platform host using that supported credential-file arrangement, the gateway inherits the filename but cannot read it. There is no IMDS fallback. Authority reads and bucket writes fail.

   **Fix:** specify credential delivery readable by the gateway and its replicator, including ownership, rotation and environment configuration. Test the existing off-cloud file arrangement with IMDS unavailable.

   **Fault family:** isolation without required service authority.

7. **R2-7 — P1 — §6: moving inference identities into SQL loses the app-purge revocation path.**

   **Evidence:** [spec:741](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:741) changes inference incarnation only through disable/enable. The proposed table is keyed by account and app, without a binding to the app row’s lifetime ([spec:791](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:791)). Existing reconciliation can purge an app row ([materialize.go:477](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/materialize.go:477)); `forgetAppTx` explicitly removes or revokes credentials that must not survive name reuse ([store.go:2343](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/store.go:2343)). Neither the lifecycle nor plan 4 adds inference to that path.

   **Failure:** an enabled app is purged without an explicit inference disable. Its SQL inference row survives and keeps being signed. A former holder can continue spending the account’s balance; recreating the app under the same name does not establish a fresh inference identity.

   **Fix:** bind inference authority to the actual app lifetime and revoke it transactionally when that lifetime ends. Include purge, account deletion, unlink, rename and move handling, either implementing safe transitions or refusing them while enabled. Test purge and same-name recreation.

   **Fault family:** credentials must not outlive their parent identity.

8. **R2-8 — P2 — §10: the request budget omits reconciliation and double-counts changed GETs. Carry-forward R1-12.**

   **Evidence:** [spec:736](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:736) schedules bundle-digest comparison every five minutes. Its cited implementation fetches the bundle ([relayops.go:700](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/relayops.go:700)). These reads are absent from [spec:1344](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1344). Conversely, a changed conditional GET returns the body in the same request; it needs no additional GET ([store.go:1302](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/store.go:1302)).

   **Failure:** checking N enabled apps every five minutes adds approximately `288 × N` bundle reads daily. The claimed constant deployment total therefore does not hold. The separate 96 post-re-sign GETs are also counted twice.

   **Fix:** include reconciliation, publication and writer-lease traffic; distinguish changed responses from additional requests. Run the budget simulation with multiple enabled apps and the console reconciliation loop active.

   **Fault family:** request-budget completeness.

R2-3, R2-4 and R2-6 repeat fault families from round 1. Stopping rule 2 applies: before another fix cycle, choose an upfront refusal gate, remove the affected case, or enforce the invariant in one place with a guard test. The fixes above describe that third option.

**NOT READY**