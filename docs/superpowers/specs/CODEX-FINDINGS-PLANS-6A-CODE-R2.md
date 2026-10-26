**Verdict: changes required** at `05b28473491179ea6829019aba97265cb5b80cda`.

Three new **Important** findings. No Critical findings. Review was read-only, with no network calls. Targeted Go tests could not start because the sandbox refused creation of Go’s build directory; test references below describe coverage inspected, not tests passed.

Round 1 dispositions:

| # | Disposition | Evidence |
|---|---|---|
| 1. Replacement rejected using stale state | **Partly fixed** | [billingsync.go:195](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:195) rereads the previous subscription and returns transient errors for retry. `TestReplacementSubscriptionBeforeOldCancellation` and `TestReplacementWaitsForTheOldRead` cover this. A pending replacement introduces finding 2 below. |
| 2. Billing state committed before the plan | **Fixed** | [billingstore.go:331](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:331) commits billing state, guarded plan change, lapse mark and grace resets together. `TestSyncFailureBetweenWritesIsRetried` injects a failed plan write and checks rollback and recovery. |
| 3. Missed first purchase never discovered | **Partly fixed** | [billingpass.go:108](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:108) discovers subscriptions for recently bound customers. `TestSyncPassDiscoversAMissedFirstPurchase` covers one successful candidate, but discovery can lose outstanding work: finding 1 below. |
| 4. Missing subscription has no actionable problem | **Partly fixed** | [billingsync.go:247](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:247) opens a deduplicated problem; closing it can end entitlement. `TestMissingSubscriptionOpensAProblemThenCloses` covers the sequential path. Closure has the race in finding 3. |
| 5. Billing bypasses lapse lifecycle | **Fixed** | [planlapse.go:106](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/planlapse.go:106) shares `transitionAccountPlan` with the operator path. `TestBillingCancellationStartsALapse`, `TestBillingPackReductionAtRenewalStartsALapse` and `TestBillingRepaymentTurnsThingsBackOn` cover the intended integration. |
| 6. `unpaid` problem closes prematurely | **Fixed** | [adapter.go:102](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/billingstripe/adapter.go:102) separates settlement (`Live`) from entitlement (`State`). Closure checks `Live`. `TestLiveOf` and `TestCloseRefusedWhileUnpaid` cover unpaid losing limits while closure remains refused. |
| 7. Provider-request budget understated | **Fixed** | [plan:93](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/docs/superpowers/plans/2026-10-25-plans-6a-checkout.md:93) now documents two subscription reads, a conditional third, discovery lists and readiness’s price/product reads. This reconciles the budget rather than reducing requests; no regression test was added. |

The new findings are:

1. **Important — discovery can permanently discard a failed paid-subscription sync.**

   [billingpass.go:123](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:123) logs a candidate’s sync failure and continues processing other subscriptions for the same customer.

   Concrete scenario: a recently bound customer has an older `incomplete_expired` subscription A and a successful purchase B; all purchase webhooks were missed. Discovery lists B first, but reading B times out. It then successfully syncs A, recording A as ended. Subsequent discovery excludes the customer because its subscription is no longer empty, and the live pass excludes it because its state is ended. B keeps charging while the account remains free, with no retry or billing problem.

   Preserve outstanding discovery work independently of the selected subscription until every candidate has been resolved. Add a regression with two candidates and a transient failure, followed by another hourly pass.

2. **Important — adopting a pending replacement preserves the canceled subscription’s paid limits.**

   [billingsync.go:204](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:204) updates the previous subscription’s state in memory without applying its ended entitlement. The pending branch at [billingsync.go:98](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:98) then adopts the replacement without changing the plan.

   Concrete scenario: A is stored as paid, but has been canceled at the provider. B’s `incomplete` event arrives before A’s cancellation. The new reread sees A canceled and permits adoption of B. The billing row now names pending B, while the plan retains A’s paid plan and packs. A’s later cancellation is ignored as an old subscription. Repeated syncs of pending B preserve those limits and never start A’s lapse.

   Apply the old subscription’s ended entitlement when replacing it with a subscription that grants no recognized entitlement. Keep that transition and adoption atomic. Extend the replacement regression to pending B and verify the default plan, lapse mark and late cancellation behavior.

3. **Important — closing a missing-subscription problem can overwrite a newer successful sync.**

   [apibilling.go:130](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/apibilling.go:130) reads the provider before acquiring the billing account lock. [billingsync.go:274](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:274) acquires that lock later, checks only the subscription ID, and synthesizes an ended subscription without rereading the provider.

   Concrete interleaving: closure receives a temporary not-found response; a concurrent sync subsequently reads the same subscription successfully as active and commits paid state; closure then acquires the lock and overwrites that newer result with ended/free. It also closes the problem. The account is now excluded from both hourly recovery lists despite its active purchase.

   Make the decisive provider read under the same billing lock as the resulting transition. Recheck that the problem remains open there. Add a coordinated close-versus-sync regression.

The shared transition otherwise preserves the intended behavior: the transactional source guard protects operator/sponsored rows; unchanged billing assignments preserve revisions and throttle; lapse marking and grace resets roll back with the plan write. I found no path taking the billing and lapse locks in reverse order.

`TestOnlyApplyAccountPlanSetsAccountPlans` still holds **in substance at this HEAD**: production billing writes reach `SaveBillingSync` only through `applyBillingPlan` and the shared transition. Its string-based check does not itself enforce that new route. Also, `TestBillingSyncGracePassAndOperatorDoNotDeadlock` exercises two billing paths and grace, but never an operator write.

The remaining Review Focus checks retain their implementations and regression coverage: unchanged sync, protected ownership, stale events for the same subscription, pack reductions at renewal, and startup readiness returning 503 before recovery. Discovery’s request bound is per customer—one list followed by at most ten syncs—not a fixed budget for the whole pass. The seven-day window and first-ten limit restrict recovery coverage.

**Census verdicts:** approve the following units for their recorded read/authority dispositions. These approvals do not waive the functional findings above.

| Card unit | Verdict and evidence |
|---|---|
| [serve, main.go:304](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/cmd/console/main.go:304) | **Approve.** Explicit operator configuration, console-store bookkeeping and worker wiring; existing data-path reads preserved. |
| [Store.SetAccountPlan:109](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:109) | **Approve.** Same parameterized upsert through shared SQL and arguments. |
| [Store.MarkLapse:333](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:333) | **Approve.** Existing statement moved to `markLapseSQL`; account binding unchanged. |
| [Store.DeleteCapState:95](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/plangrace_store.go:95) | **Approve.** Existing statement moved to `deleteCapStateSQL`; account/cap binding unchanged. |
| [NewServer:1396](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/server.go:1396) | **Approve.** Billing configuration and route wiring add no privileged filesystem reader. |
| [Store.migrate:138](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/store.go:138) | **Approve.** Adds fixed console-owned billing schema after the lapse migration. |

All twenty handwritten overlay units:

| Unit | Verdict and evidence |
|---|---|
| [Client.do:175](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/billingstripe/client.go:175) | **Approve.** Bounded API response; redirects refused; no new filesystem input. |
| [billingSetPlan:220](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:220) | **Approve.** Existing plan upsert, fixed billing source, within the guarded transaction. |
| [setBillingPlanTx:175](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:175) | **Approve.** Live-account check, ownership guard and unchanged-write suppression share the transaction. |
| [Server.handleAPIBillingProblems:72](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/apibilling.go:72) | **Approve.** Operator gate precedes listing; `URL.Query` is not a filesystem read. |
| [Store.BillingProblem:296](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:296) | **Approve.** Parameterized lookup in the console-owned table. |
| [Store.BillingProblems:274](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:274) | **Approve.** Fixed query variants over that table. |
| [Store.CloseBillingProblem:309](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:309) | **Approve.** Parameterized update restricted to an open problem. |
| [Store.DiscoverableBillingAccounts:377](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:377) | **Approve.** Fixed account/billing query with bound paging and time parameters. |
| [Store.LiveBillingAccounts:219](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:219) | **Approve.** Existing console-owned query and account scope. |
| [Store.NotePriceBook:34](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:34) | **Approve.** Parameterized version/digest bookkeeping. |
| [Store.OpenBillingProblem:261](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:261) | **Approve.** Parameterized, deduplicated insertion. |
| [Store.SaveBillingSync:331](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:331) | **Approve.** Console-owned transaction; fixed lapse/grace SQL; production caller holds the lapse lock. |
| [Store.SetBillingCustomer:161](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:161) | **Approve.** Adds bound time without weakening customer uniqueness or reassignment refusal. |
| [Store.billingAccountWhere:136](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:136) | **Approve.** Callers supply fixed predicates and bound values, including subscription lookup. |
| [Store.migrateBilling:17](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:17) | **Approve.** Fixed console-owned schema. |
| [Store.migrateBillingAccounts:64](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:64) | **Approve.** Adds `bound_at`; fixed tables and indexes remain console-owned. |
| [putBillingState:195](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:195) | **Approve.** Parameterized upsert usable inside the transaction; customer binding untouched. |
| [type sqlExecer:191](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:191) | **Approve.** Interface declaration, not an executed read. |
| [Server.handleBillingWebhook:29](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingwebhook.go:29) | **Approve.** Bounded body, signature verification and provider reread; no tenant-selected filesystem path. |
| [LoadPriceBook:59](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/plans/pricebook.go:59) | **Approve.** Operator-configured input, unchanged from round 1. |

Removed census readers:

- **`Store.SetBillingPlan`: approve removal.** Replaced by the transaction-aware path above.
- **`Store.PutBillingState`: approve removal as a direct reader.** The method still exists at [billingstore.go:186](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:186), forwarding to separately inventoried `putBillingState`.

Each of the eight envelope re-pins is **approved**: `.`, `cmd/console`, `cmd/pricebook-export`, `internal/billing`, `internal/billing/billingtest`, `internal/billingstripe`, `internal/console`, and `internal/plans`. The changes preserve the recorded boundaries: operator-selected local files, authenticated provider input, console-owned SQL and the existing limits-publication path.

Direct recomputation matched all **26 unit source digests**, legacy fingerprints, **eight package envelopes**, and **three record-write digests**. Both cumulative seals match:

- `plans-6a-units`: `d206d109846b6656385256cc44a75a9a866d8b5d0b4cad742140107880a54d38`
- `plans-6-checkout`: `a7d4bb220e3274151c522bd913eacadc6da1645f35b42b6d33116d050609c0ff`

These hash checks do not substitute for executing the full census scanner. No verdict was posted to #280; the handwritten classifications still need the owner’s decision record.

---

**FIRST PROMPT:**
“Follow the brief docs/superpowers/specs/CODEX-REVIEW-BRIEF-PLANS-6A-CODE-R2.md exactly, at the branch's current HEAD.”

**WHAT:**
Review the Plans 6a fixes, Plan 4d integration and census.

**STATUS:**
Review complete: changes required. Three Important findings. Census hashes match; Go tests blocked by filesystem permissions.

**NEEDED:**
Owner decision record for the handwritten census classifications.

**RECOMMENDED:**
Fix the three recovery cases, add focused regressions, then rerun tests and review.

**SESSION:**
Safe to close. HEAD, index and working tree unchanged; no files created or processes left running.