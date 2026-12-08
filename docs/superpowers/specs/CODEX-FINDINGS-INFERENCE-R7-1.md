1. **P1 — §6.1/§7.1: the console would sign attacker-controlled credential hashes.**  
   The authority is projected from per-app bucket records ([spec:690](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:690), [spec:766](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:766)). The copied relay publisher reads those records and includes enabled entries; their reader only unmarshals JSON ([relayops.go:876](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/relayops.go:876), [record.go:88](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/relay/record.go:88)). Platform boxes can overwrite them ([main.tf:191](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/infra/modules/region-host/main.tf:191)).

   **Failure:** a compromised box replaces an enabled app’s hash with its own. The next aggregate publication gives that hash a valid console signature, allowing spending against the victim’s balance. Keeping the existing envelope digest avoids the drift check.

   **Fix:** keep credential identities, hashes and enablement in console-owned SQL and project exclusively from that state. Alternatively, authenticate every source record with equivalent rollback protection before signing.  
   **Fault family:** untrusted bucket data becoming spending authority.

2. **P1 — §5.3/§10: an unchanged index cannot establish current authority.**  
   The spec renews the lease from an unchanged index and waits 30 minutes before a mandatory authority read ([spec:559](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:559)). The index is explicitly unsigned and non-authoritative; mutation bumps can fail without failing the write ([changeindex.go:1](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/changeindex.go:1), [changeindex.go:185](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/changeindex.go:185)).

   **Failure:** disable publishes successfully but its index bump fails. Successful unchanged polls keep the old credential live until the 30-minute backstop, exceeding both advertised bounds. A bucket writer can also preserve an old index while suppressing newer authority.

   **Fix:** separate change detection from authority freshness. Require an authenticated freshness mechanism for the revocation bound; an unsigned unchanged index must never renew it. Make publication notification durable and retryable, and revise the request budget accordingly.  
   **Fault family:** revocation freshness.

3. **P1 — §4.2/§8.6: token expiry does not terminate existing streams.**  
   Tokens last at most 15 minutes, and expiry substitutes for a revoke acknowledgement ([spec:349](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:349), [spec:428](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:428)). However, the cut triggers omit token expiry and oldest-token retirement; streams may run for 20 minutes ([spec:1017](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1017), [spec:1073](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1073)).

   **Failure:** a leaked token starts a stream just before expiry and continues spending for almost another 20 minutes after the consumer treats it as dead.

   **Fix:** bound each request by the earliest token expiry, grant deadline and stream deadline. Cancel and settle existing requests when their token is retired by renewal.  
   **Fault family:** credential lifetime must bound continuing authority.

4. **P1 — §4.2/§8.3: revocation lacks an admission barrier.**  
   Revocation commits, removes the cached grant, then cancels in-flight requests ([spec:410](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:410)). Admission authenticates first, then parses, reserves and dials; the hold transaction only specifies financial checks ([spec:950](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:950)).

   **Failure:** a request authenticates, pauses before reservation or cancellation registration, and resumes after DELETE has enumerated requests and returned 200. Concurrent renewal has the equivalent stale-check race. No specified synchronization excludes either execution.

   **Fix:** give admission, mint, renewal and revoke one per-grant serialization rule. Recheck grant/token/parent validity while atomically reserving and registering cancellation. Revoke must close that gate before draining it; failed commits must leave a tombstone that renewal cannot clear.  
   **Fault family:** truthful revocation acknowledgement.

5. **P1 — §8.5/§8.6: failed settlement loses the cut’s accounting outcome.**  
   Slots are freed regardless of settlement success, while the text promises immediate release of held money ([spec:1031](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1031)). The remaining recovery path charges orphaned holds at the full hold ([spec:1083](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1083)).

   **Failure:** a cut’s settlement transaction fails transiently. Its handler exits, the hold remains for up to 30 minutes, and the sweeper later charges the worst case instead of the observed estimate. A retried DELETE also lacks a specified way to finish that settlement before acknowledging success.

   **Fix:** retain pending settlement work, including its observed amount, until commit succeeds. DELETE retries must join and complete that work. Specify the degraded response while persistence fails; do not report money released before commit.  
   **Fault family:** settlement completion and G5 hold release.

6. **P1 — §8.5/§16 question 4: deliberate disconnects buy a repeatable discount.**  
   Missing usage causes permanent settlement at bytes/4, including the estimated prompt ([spec:1038](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1038)). The spec already acknowledges substantial prompt underestimation ([spec:979](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:979)); reconciliation is deferred.

   **Failure:** a client disconnects after receiving the answer but before the usage chunk. Repeating this avoids actual prompt/output accounting and all unstreamed reasoning charges. The discrepancy accumulates across sequential requests, so multiplying a per-request error by the in-flight cap does not bound it.

   **Fix:** obtain authoritative final usage independently of the downstream connection, or require reconciliation and retain a pending financial reservation until it completes. Refuse unsupported vendor/model cases unless there is an explicit, enforced subsidy budget. The observed-estimate recommendation is unsafe without such a bound.  
   **Fault family:** client-controlled underpayment.

7. **P1 — §5.1/plan 3: the isolated gateway has no bucket credentials.**  
   The proposed unit removes host credentials and denies IMDS ([spec:505](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:505)). The mailer does this successfully because its private key supplies both SES and S3 clients ([ses.go:47](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/mailer/ses.go:47)). The normal deployment-store path uses the AWS default credential chain ([agent.go:5782](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/agent.go:5782), [store.go:955](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/store.go:955)).

   **Failure:** on the intended EC2 platform box, the gateway cannot read authority or credits, or write heartbeats and usage. Its vendor API key supplies no AWS authority.

   **Fix:** specify a separately scoped bucket credential or an authenticated store broker, including provisioning, rotation and permitted prefixes. Add a unit-level integration check with IMDS and inherited credentials unavailable.  
   **Fault family:** isolation without required service authority.

8. **P1 — §5.1/plan 3: database ownership and replication are incompatible as specified.**  
   The new process has its own user, but `/data` is created as 0750 and recursively owned by `carlos:carlos` ([bootstrap.go:501](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/bootstrap.go:501), [bootstrap.go:798](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/bootstrap.go:798)). Litestream also runs as `carlos` and requires write access for checkpointing ([carlos-litestream.service:24](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/units/carlos-litestream.service:24)). Plan 3 only adds directories and database discovery ([spec:1590](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1590)).

   **Failure:** the isolated gateway cannot traverse `/data`; making its database private then prevents the existing replicator from checkpointing it. Discovery alone does not provide replication.

   **Fix:** define directory traversal, database/WAL ownership, creation modes and replication access explicitly. Use a dedicated replicator or narrowly scoped permissions, preserve vendor-key isolation, and make bootstrap preserve that ownership. Verify creation, replication and restore under the actual users.  
   **Fault family:** production-storage access and recoverability.

9. **P1 — §7/§8.8/§8.9: restore can turn lost credit history into a new financial mutation.**  
   Credits fold by cumulative difference, including negative entries ([spec:1118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1118)). The cited door-key precedent advances a restored database’s revision past the bucket revision before publishing ([apidoorkeys.go:123](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/apidoorkeys.go:123)). No corresponding credit recovery rule exists.

   **Failure:** the gateway has folded €100. Restoring the console to a €60 total and advancing its revision produces an unintended €40 debit. Losing a negative correction produces an unintended credit instead. Keeping the older revision merely leaves subsequent projections rejected. Restoring `inference.db` also rolls back its replay-protection watermarks; credit signatures never expire.

   **Fix:** gate publication and serving after restore until credit history, folded totals and revision watermarks are reconciled. Specify a recovery epoch or another independent freshness anchor, and expose reconciliation failures. Do not apply the door-key revision-repair procedure to money without recovering the underlying ledger.  
   **Fault family:** financial history and rollback protection across restore.

10. **P1 — §2.2: normal Pi tool-call history violates the message parser.**  
    Messages permit only string or text-array content ([spec:195](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:195)). Pi initializes assistant content to `null` unless compatibility overrides request otherwise, then adds tool calls; its generic defaults leave those overrides false. Verified in `openai-completions.ts`, lines 1147–1151, 1202–1223 and 1510–1512: [https://raw.githubusercontent.com/earendil-works/pi/main/packages/ai/src/api/openai-completions.ts](https://raw.githubusercontent.com/earendil-works/pi/main/packages/ai/src/api/openai-completions.ts).

    **Failure:** the next request after a tool-only assistant turn receives 400 under the published configuration.

    **Fix:** accept nullable assistant content when accompanied by supported tool calls or reasoning fields, and include those exact cases in the pinned fixtures.  
    **Fault family:** G4 harness compatibility.

11. **P2 — §8.1: first-credit currency fixing needs a new storage operation.**  
    The spec says an account without a billing row uses the existing guarded path ([spec:923](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:923)). That setter requires a nonempty billing-provider customer ([billingstore.go:404](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/billingstore.go:404)).

    **Failure:** directly following the citation rejects an operator credit for an account without a provider customer.

    **Fix:** name a currency-only operation, atomic with the first credit and serialized against checkout, that preserves an already-fixed currency without creating a provider customer. State the existing immutable-currency rule consistently.  
    **Fault family:** account currency consistency.

12. **P2 — §10: the request budget omits credit-object reads and pagination.**  
    The table counts one credit LIST per backstop and claims constant cost in account count ([spec:1228](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1228)). `Store.List` returns keys, not signed bodies, and paginates ([store.go:1205](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/store.go:1205), [store.go:1264](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/release/store.go:1264)).

    **Failure:** fetching and verifying per-account credit records exceeds the stated budget; sufficiently many records also require multiple LIST requests.

    **Fix:** specify ETag caching and account for initial/changed-object GETs and LIST pages. Test both quiet and changed-credit cases with multiple accounts.  
    **Fault family:** request-budget completeness.

**NOT READY**