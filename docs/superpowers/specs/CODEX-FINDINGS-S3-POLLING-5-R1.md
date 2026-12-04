Round 1 of 3, reviewed against `7af4f03cb21111e216f90f80a5c4b4624b01a670`. The worktree differs only by the added review brief. No files changed or tests run.

1. **P1 — §3.2: A successful listing is not proof that a delivered overlay cannot be dropped.**

   The proposed cache stores and marks the host set before config delivery succeeds. A cache miss returns “no overlay” without a GET ([instances.go:373](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/instances.go:373)). Delivery can subsequently fail while leaving the previous file intact ([syncexec.go:1570](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/syncexec.go:1570)).

   **Failure scenario:** An overlay is delivered. Its deletion is observed, and the refreshed listing excludes the host, but writing the replacement file fails. The overlay is recreated with its app-scope bumps lost. On the next pass, the cache still excludes the host; with the filesystem recovered, `SyncExec` replaces the previously delivered overlay with the group config even though the overlay exists. Today’s fresh listing would find it. The replacement deliberately has no lost-keys guard ([syncexec.go:1510](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/syncexec.go:1510)).

   **Fix:** Require a live overlay read before a cached absence authorizes replacing or removing an existing config file. Add the delete → failed delivery → recreate with lost bumps witness.
   
   **Fault family:** Config delivery integrity; cached absence must not remove a live, previously delivered overlay.

2. **P1 — §3.3, account stamping: The live-owner check misses cached decisions that appear unchanged.**

   The proposed fence runs before `SetAccount`. Existing code skips that call when the cached resolution equals the route’s account ([reconcile.go:211](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:211)). Minting then uses that account through `candidateApps` and `firstReadyUpstream` ([reconcile.go:323](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:323)).

   **Failure scenario:** The index contains owner A. A custom route stamped A appears before the next domains pass; meanwhile, the app’s objects move to B with the bumps lost. Cached resolution retains A, so no live-owner check runs. The pass mints an A platform domain. Today’s flat walk would resolve B first and mint under B. This can survive the backstop: after the wrong apex is restamped B, `hasApex` prevents minting B’s correct hostname ([reconcile.go:309](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:309)).

   **Fix:** Resolve ownership live before ownership-dependent minting, including when the cached account appears unchanged. Add a witness asserting both the account and hostname after migration and backstop.
   
   **Fault family:** Account attribution; a cached no-op must not authorize a new account-stamped route.

3. **P1 — §3.3, minting: Cached pointer presence can mint a retired canary.**

   The assertion that stale keys only delay minting is false. Canary minting derives the channel from the key and calls `Upsert` without reading the pointer ([reconcile.go:353](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:353), [reconcile.go:395](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:395)).

   **Failure scenario:** The index records a canary pointer while the app has no ready upstream, so nothing is minted. The pointer is deleted with its bump lost. A static upstream subsequently becomes ready. The cached pointer now causes a canary mint for a nonexistent channel; its cached presence also prevents the retirement check from running. Today’s flat walk would not mint it. Copying a ready static upstream does not validate the canary channel—the mint replaces the copied channel.

   **Fix:** Live-read the nominated pointer before minting; absence or error prevents the mint. Also live-check trash eligibility before minting, since a cached absence of `deleted.json` is not proof that the app remains live.
   
   **Fault family:** Mint eligibility; historical presence cannot authorize a new route.

4. **P2 — §3.5: Failed uploads can leave the prune ledger undercounting.**

   Both shippers call `ledger.wrote` only after `Put` returns success ([logship.go:138](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/logship.go:138), [errship.go:93](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/errship.go:93)). Thus “records every write” excludes an upload that commits but whose response is lost.

   **Failure scenario:** A ledger is just below the byte cap. An upload into a new hour commits but returns an error. Today’s hourly `ListDirs` discovers that hour and sizes it ([logretention.go:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/logretention.go:167)), allowing the required drop. The proposed skip trusts the smaller total and misses that drop until the daily rewalk.

   **Fix:** Invalidate the app’s ledger after an uncertain upload outcome in both shippers. Test a store that commits the object and then returns an error.
   
   **Fault family:** Retention accounting completeness; the skip requires a conservative total.

5. **P2 — §7, proof step 1: The meter ceiling counts walks as requests.**

   The proposed acceptance criterion is at most two `apps-flat` LISTs per hour. The meter counts each SDK attempt ([meter.go:199](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/s3meter/meter.go:199)), and `List` paginates through `ListMod` ([store.go:1264](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/store.go:1264)).

   **Failure scenario:** Two successful 402-page builds produce approximately **804 `apps-flat` LIST requests**, not two. A correct rollout fails the stated proof by roughly 402×.

   **Fix:** Express the meter ceiling in page requests, allowing retries, or add a separate build counter and apply the two-per-hour criterion to that. The stated 19.3k daily backstop requests already uses the correct units.
   
   **Fault family:** Request-budget measurement; logical walks and billed requests are distinct.

**NOT READY**