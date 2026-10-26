**Verdict: changes required** at `7826d2e04b64d3ab8dd81cc36ebbc7a4333bcce2`, reviewed against `c743efeafef23567c9e2c37d29d351043690e1e4`.

No Critical findings. Six Important findings and one Minor finding follow. These are static findings: Go tests could not start because the read-only filesystem blocked creation of Go’s build directory. No network calls or repository changes were made.

1. **Important — out-of-order events can reject a valid replacement subscription.**  
   [billingsync.go:72](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:72) treats the *stored* previous subscription state as proof that it remains live. Suppose A has ended at Stripe, but B’s successful purchase events arrive before A’s cancellation event. B is recorded as a `second_subscription` problem and acknowledged with 204. A’s later event drops the account to free. The hourly pass never revisits B, so a paying account remains free until another event or operator intervention.

   Re-read the previously bound subscription under the account lock before declaring a second live subscription. Preserve retryable work for B until that comparison is settled.

2. **Important — a partially completed sync can leave paid access permanently active after cancellation.**  
   [billingsync.go:196](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:196) commits `PutBillingState` before `SetBillingPlan`. If an hourly sync records `ended` and the process crashes—or the plan write fails—the plan remains paid. [billingstore.go:210](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:210) excludes that account from all subsequent hourly passes.

   Commit billing state and the guarded plan change together, or persist outstanding reconciliation work that survives the transition to `ended`. Add a failure-between-writes regression test.

3. **Important — readiness recovery cannot recover a missed first purchase.**  
   [billingstore.go:210](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:210) requires an already recorded subscription and a paid/pending state. A bound customer starts with neither. If readiness remains unavailable until the initial webhook retries expire, the eventual successful check scans past that customer forever. The provider interface has no discovery operation to recover the subscription.

   Persist purchase reconciliation work or provide bounded discovery by bound customer. The existing missed-event test covers changes to an already discovered subscription only.

4. **Important — the unknown-subscription ruling leaves unpaid access without an actionable problem.**  
   [billingsync.go:141](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:141) and its second-read equivalent return success on `ErrNotFound`, retaining paid limits and acknowledging the webhook. Hourly retries produce the same log but never open a billing problem. Thus the executor’s “until an operator acts” outcome has no entry in the operator’s billing-problem workflow and no bounded resolution.

   Retaining limits while investigating an ambiguous 404 is reasonable. Silently retaining them indefinitely is not. Open a deduplicated problem for a previously bound subscription and provide an explicit resolution path.

5. **Important — billing bypasses Plan 4d’s lapse transition.**  
   [accountplans.go:206](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:206) shares the upsert SQL, but does not share the lifecycle operation. The local `plans-4d-lapse` branch’s `internal/console/planlapse.go:74` confirms that `applyAccountPlan` takes the lapse lock, reads the previous assignment, marks a fall, resets grace, reconverges, and publishes.

   Combining the branches without integration lets a billing cancellation or pack reduction lower limits without starting the lapse lifecycle. Repayment also misses immediate reconvergence. A fall processed before integration loses the previous assignment needed to detect it later.

   Dormant code can land before 4d, but billing activation needs this integration. It requires a shared server-level transition with a transaction-aware ownership guard, unchanged-write suppression, consistent lock ordering, and durable lapse bookkeeping. Calling the existing server function from inside `billingSetPlan`’s transaction is not a safe one-line swap.

6. **Important — an `unpaid` subscription’s problem can be closed prematurely.**  
   [apibilling.go:136](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/apibilling.go:136) uses `liveState(sub.State)` to decide whether closure is allowed. The adapter maps `unpaid` to `StateEnded`, so closure succeeds without cancellation. Paul’s accepted Call 2 explicitly requires refusal while the subscription is `unpaid`; Call 12 separately ends its paid entitlement.

   Separate settlement eligibility from entitlement state at the provider boundary. Test that `unpaid` loses paid limits but still prevents problem closure.

7. **Minor — the stated provider-request budget is exceeded.**  
   [adapter.go:198](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/billingstripe/adapter.go:198) reads all 18 prices, their products, and the merchant account: ordinarily 25 requests with six shared products, exceeding the stated maximum of 16. [billingsync.go:140](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingsync.go:140) also makes two subscription reads per sync, rather than the promised one. This increases startup readiness time and ongoing provider traffic.

   Reconcile the budget and implementation explicitly. Preserve the fresh read under the account lock.

The five Review Focus checks are accounted for:

| Focus | Assessment |
|---|---|
| Unchanged subscription | Plan revision, publication and throttle are preserved. Billing bookkeeping still updates `synced_at`. |
| Sponsored/operator ownership | The transactional source guard prevents overwrites. |
| Out-of-order events | Same-subscription updates use fresh state correctly; replacement subscriptions fail as described above. |
| Pack reductions | Highest quantities persist within the period; reductions apply when the period changes. |
| Startup provider outage | The console serves, webhook returns 503, and readiness retries. Recovery lacks first-purchase discovery. |

The remaining requested checks look sound on inspection: billing activation is explicit and independent of hostname; off mode ignores billing configuration and writes no billing rows; live mode refuses drafts; version digests prevent edits under an existing book version; price identifiers remain outside the book and public export; the schema-2 exporter follows the documented ordering and shape. Restricted-key configuration errors omit values, client errors are sanitized, and formatted client/provider values redact secrets. Webhook verification bounds the body, verifies signatures before interpretation, supports rotation, and rejects timestamps outside tolerance. Duplicate deliveries do not repeat plan changes. The console uses the provider interface rather than importing Stripe.

**Census verdicts:** approve each listed unit for its stated census disposition. These approvals concern privileged reads and authority; they do not waive the billing defects above.

| Existing unit | Verdict and evidence |
|---|---|
| [serve, main.go:300](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/cmd/console/main.go:300) | **Approve.** Operator configuration, console-store bookkeeping and a claim worker; existing data-path literals remain unchanged. |
| [Store.SetAccountPlan, accountplans.go:92](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:92) | **Approve.** Same parameterized upsert, now shared as SQL and arguments. |
| [NewServer, server.go:1367](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/server.go:1367) | **Approve.** Configuration validation and route/runtime wiring introduce no privileged filesystem reader. |
| [Store.migrate, store.go:138](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/store.go:138) | **Approve.** Adds console-owned billing schema through `migrateBilling`. |

For the handwritten `plans-6a-units` decision overlay:

| New unit | Verdict and evidence |
|---|---|
| [Client.do, client.go:175](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/billingstripe/client.go:175) | **Approve.** Bounded response read; fixed production API destination; redirects refused. |
| [Store.SetBillingPlan, accountplans.go:157](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:157) | **Approve.** Console-owned SQL, transactional ownership guard and deleted-account check. |
| [billingSetPlan, accountplans.go:206](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/accountplans.go:206) | **Approve.** Parameterized existing plan upsert within that transaction. |
| [Server.handleAPIBillingProblems, apibilling.go:72](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/apibilling.go:72) | **Approve.** Operator gate precedes listing; `URL.Query` is not a filesystem read. |
| [Store.BillingProblem, billingstore.go:285](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:285) | **Approve.** Parameterized lookup in the console’s problem table. |
| [Store.BillingProblems, billingstore.go:263](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:263) | **Approve.** Fixed query variants over that table. |
| [Store.CloseBillingProblem, billingstore.go:298](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:298) | **Approve.** Parameterized update restricted to an open problem. |
| [Store.LiveBillingAccounts, billingstore.go:208](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:208) | **Approve.** Console-owned account/billing query. |
| [Store.NotePriceBook, billingstore.go:34](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:34) | **Approve.** Parameterized version/digest bookkeeping. |
| [Store.OpenBillingProblem, billingstore.go:250](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:250) | **Approve.** Parameterized, deduplicated problem insertion. |
| [Store.PutBillingState, billingstore.go:184](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:184) | **Approve.** Parameterized billing-state upsert; customer binding remains unchanged. |
| [Store.SetBillingCustomer, billingstore.go:159](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:159) | **Approve.** Binding is parameterized and refuses reassignment. |
| [Store.billingAccountWhere, billingstore.go:134](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:134) | **Approve.** Both callers supply fixed SQL predicates; values are bound arguments. |
| [Store.migrateBilling, billingstore.go:17](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:17) | **Approve.** Fixed console-owned schema creation. |
| [Store.migrateBillingAccounts, billingstore.go:63](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:63) | **Approve.** Fixed tables and uniqueness indexes. |
| [Server.handleBillingWebhook, billingwebhook.go:29](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingwebhook.go:29) | **Approve.** Bounded request body; verified event identifies a provider reread, never a filesystem path. |
| [LoadPriceBook, pricebook.go:59](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/plans/pricebook.go:59) | **Approve.** Path comes from operator configuration or the operator-run exporter. |

Each re-pinned envelope is also **approved**:

| Envelope | Basis |
|---|---|
| `.` | Billing CLI dispatch and API requests; no new privileged local reader. |
| `cmd/console` | Explicit environment configuration and console worker wiring. |
| `cmd/pricebook-export` | Operator-selected input/output paths; no service or tenant-controlled path. |
| `internal/billing` | Provider-neutral types, parsing and purchase recognition. |
| `internal/billing/billingtest` | In-memory fake provider. |
| `internal/billingstripe` | Validated API identifiers, bounded responses, refused redirects and authenticated webhooks. |
| `internal/console` | Console-owned SQL and existing limits publication; no new root reader or weakened root-input validation. |
| `internal/plans` | Operator-loaded book, validation and deterministic export. |

Direct recomputation matched all 21 unit source digests, legacy fingerprints, eight package envelopes and three updated record-write digests. Both seals match:

- `plans-6a-units`: `291e567c156ae95916ea1a1425788ac2ee6bbb71a1829cc722f4dc24fa3a82f0`
- `plans-6-checkout`: `31b160764c5b171d0549cb9b07a500b0fcfd90beb4a9f6198d61237e59370094`

This does not substitute for running the full census scanner. No verdict was posted to #280 under the no-network instruction; the handwritten new-unit classifications still require the owner’s decision record.

---

**FIRST PROMPT:**  
“Follow the brief docs/superpowers/specs/CODEX-REVIEW-BRIEF-PLANS-6A-CODE.md exactly, at the branch's current HEAD.”

**WHAT:**  
Review Plans 6a code and census at the pinned HEAD.

**STATUS:**  
Review complete: changes required. Hash checks passed; Go tests were blocked by filesystem permissions.

**NEEDED:**  
Owner decision on the new census classifications.

**RECOMMENDED:**  
Fix the billing recovery defects, integrate the lapse transition, then rerun targeted tests and review.

**SESSION:**  
Safe to close. Working tree and HEAD unchanged; nothing running.