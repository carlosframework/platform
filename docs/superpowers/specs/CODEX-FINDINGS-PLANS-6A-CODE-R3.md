**Verdict: changes required** at `0a9b202aab4027e2059d50b63ca6bebee138c933`.

One Important finding remains in the new retry implementation. No Critical findings. Review was read-only, with no network calls.

| Round 2 item | Disposition | Evidence |
|---|---|---|
| Failed discovery candidate lost | **Partly fixed** | [billingpass.go:127](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:127) accumulates candidate failures; [billingstore.go:379](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:379) retains flagged accounts regardless of subscription or age. `TestDiscoveryKeepsAFailedCandidate` covers recovery on the next pass. Persisting the flag can still fail after discovery eligibility has been removed; see below. |
| Pending replacement preserves canceled entitlement | **Fixed** | [billingsync.go:100](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:100) selects the default plan when adopting pending B after ended A. [SaveBillingSync:332](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:332) commits adoption, plan and lapse together. `TestPendingReplacementAppliesTheOldEnd` checks the default plan, lapse, late cancellation of A and subsequent payment of B. B’s payment follows the shared transition. |
| Missing-subscription close overwrites newer sync | **Fixed** | [apibilling.go:177](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/apibilling.go:177) acquires the billing lock before rechecking the problem and making the decisive provider read. `TestCloseMissingRacingASyncKeepsTheSync` covers the reported interleaving. The resulting transition retains billing → lapse → store lock order. |
| Deadlock test omits operator writes | **Fixed** | [billinglapse_test.go:132](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billinglapse_test.go:132) now drives `applyAccountPlan` concurrently with sync, discovery and grace. No reverse lock acquisition found. |

**Important — discovery commits can remove recovery eligibility before the retry marker is durable.**

At [billingpass.go:134](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:134), `SetBillingDiscoveryRetry` runs only after all candidate syncs. Its failure is logged without preserving another recovery path.

Concrete scenario: all purchase webhooks were missed. Reading paid subscription B times out; syncing older ended subscription A succeeds and commits A. The console then restarts before saving `discover_retry`, or that update fails. The persisted row names ended A with `discover_retry=0`. It qualifies for neither live sync nor discovery, so B continues charging while the account stays free.

An in-memory SQLite reproduction using the actual schema and selection predicates confirmed that both lists exclude this state after an injected retry-update failure. Setting the flag successfully restores discovery eligibility. This was a SQL reproduction, not an executed Go regression test.

Persist outstanding discovery **before processing candidates**, and stop processing that customer if persistence fails. Clear the marker only after all candidates succeed. Add interruption and retry-write-failure regressions alongside the existing transient-provider-error test.

Discovery otherwise advances its account cursor, so a failing customer does not loop within one pass or prevent later customers from being visited. A permanently failing candidate remains eligible indefinitely, with no backoff or expiry. The Stripe implementation costs at most one list plus ten three-read syncs: **31 requests per discovery customer per pass**, plus two if that customer also appears in live sync. There is no global pass budget; retained retries extend the documented seven-day discovery cohort.

**Census verdicts**

These approve the recorded read/authority boundaries, independently of the functional finding.

| Changed unit or envelope | Verdict and evidence |
|---|---|
| [Store.DiscoverableBillingAccounts:379](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:379) | **Approve.** Fixed console-owned query; account, deletion and pagination constraints remain. |
| [Store.migrateBillingAccounts:64](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:64) | **Approve.** Adds a fixed column to the console-owned schema; no tenant-selected resource or path. |
| [Store.ResolveBillingProblem:403](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:403) | **Approve.** Parameterized update constrained by account, subscription, reason and open status. |
| [Store.SetBillingDiscoveryRetry:414](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:414) | **Approve.** Parameterized update of one account’s bookkeeping flag. |
| `internal/console` envelope | **Approve.** Reviewed changed discovery, decision, sync and closure functions and their transition/store calls. Operator gating, plan ownership guards and lock order remain intact; no new privileged filesystem input. |
| `internal/billing/billingtest` envelope | **Approve.** The subscription hook runs outside the fake’s mutex; changes affect test support, not production authority. |

The other eighteen units in the 22-unit overlay and the other six envelope hashes are unchanged from round 2.

Direct recomputation matched all **28 declaration digests**, legacy fingerprints, **eight package envelopes**, and both cumulative seals:

- `plans-6a-units`: `ff9bed97d0d1a1bdafba39ff84eb0180c24288c6069222e00bad80d14f8245fc`
- `plans-6-checkout`: `d15a9e830b9165c0b246160c33962fa86fdb85a8ba1ac1be94363048f312bf41`

The typed census scanner and targeted Go regressions could not run: Go’s build-directory creation was refused by the read-only sandbox. Test references above describe inspected coverage, not passing executions. No verdict was posted to #280.

Neither named CI failure has an identified causal path from this billing branch. `internal/instancectl` is identical to main `96564cf3`. The branch’s own changes do not touch edge code, and the awake-throttle test and implementation are unchanged against that main. I could not independently reproduce either failure or establish that the edge failure is flaky.

---

**FIRST PROMPT:**
“Follow the brief docs/superpowers/specs/CODEX-REVIEW-BRIEF-PLANS-6A-CODE-R3.md exactly, at the branch's current HEAD.”

**WHAT:**
Review the round 3 fixes and census.

**STATUS:**
Complete: changes required for discovery retry durability. Census hashes match; Go execution blocked.

**NEEDED:**
Nothing to complete this review.

**RECOMMENDED:**
Persist discovery work before candidate commits, add failure regressions, then rerun tests and review.

**SESSION:**
Safe to close. HEAD, index and working tree unchanged; no files created or processes left running.