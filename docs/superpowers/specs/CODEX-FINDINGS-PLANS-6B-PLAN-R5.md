**Verdict: changes required** at `51a331c28cfe4cae69fbc880f0cd663525d998c6`.

Two new Important findings and one Minor finding. Calls 1–17 and the acceptance of R1/R2 remain settled. This was an offline, static review; wording was not reviewed.

| Round-4 finding or risk | Disposition | Plan evidence |
|---|---|---|
| 1. Retirement retries invalidate earlier checks | **Fixed** | Operations and intents finish before the final exhaustive subscription checks; nothing afterward writes to the provider. The fresh-auth regression test is explicit. [Task 13](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:1186). |
| 2. Admission reconciliation removes available paid capacity | **Fixed** | Admission uses present seats first; reconciliation during admission never reduces quantities. [Task 11](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:1095). |
| 3. Revocation omits `unresolved` | **Fixed as reported** | Revocation uses `opOutstanding`; the index must match its state set. Recovery still mishandles `sending`: new finding 2. [Invariant 7](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:65), [revocation](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:1105). |
| 4. Checkout retries resolve a different coupon | **Fixed** | The console resolves the coupon before preparation; stored method, path, body and key are resent verbatim. An actual HTTP-body comparison across configuration changes is required. [Preparation](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:559), [test](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:977). |
| 5. Retry budgets omit prerequisite reads | **Fixed for subscription retries; partly fixed overall** | `2R` includes a read and resend, but does not represent paginated Checkout reads or the customer exception. New finding 3. [Budget](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:227). |
| R1. Restore first applies after renewal | **Accepted risk; detection incomplete** | The provider-time margin and skew guard constrain sends. The detector misses later observations within the same period. New finding 1. [Detection](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:747). |
| R2. Abandoned Checkout create completes late | **Accepted residual; consistent with its stated boundary** | Abandonment follows exhaustive discovery, and the unknown session’s URL was never presented. This is explicitly an exception, not proof of non-execution. [Checkout lifecycle](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:934). |

Only new findings follow.

1. **Important — R1 detection stops after the first renewal observation.**

   `lateRestoreCheckLocked` runs only when `sub.PeriodEnd` advances beyond `prev.PeriodEnd`, after `applyBillingRead` has saved the new period. [Task 7](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:683), [trigger](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:747).

   A restore from one pack to three remains in flight across renewal. Renewal bills one. The console observes renewal **before** the restore applies, so quantities match the invoice and no problem opens. The restore then applies. Subsequent reads see three packs, but the stored period already matches: detection is skipped.

   The same trigger loses retries after `ErrIncomplete` or a crash between saving the renewal and checking its invoice. The promised “next observation” no longer satisfies the condition.

   Persist the outstanding verification obligation by subscription, period and restore. Recheck subsequent observations, retaining retry work across failures and restarts. Add `Renew → observe → delayed apply → observe`, invoice-read failure, and crash-after-sync tests.

2. **Important — a crash leaves `sending` operations permanently outstanding without recovery or escalation.**

   `BeginBillingOp` persists `sending` before transmission. However, `finishOpLocked` is specified only for `unresolved`, and the observation pass opens an operator problem only for `unresolved`. A negative read leaves other states unchanged. [Send and recovery](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:728), [observation pass](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:753).

   Persist a seat operation, then crash before sending it. After restart, the provider still has the old quantity. The operation neither retries nor escalates, while `opOutstanding` correctly prevents another change, revocation and deletion indefinitely.

   Define recovery for persisted `sending` rows: treat delivery as unknown, apply the same read/retry restrictions, and escalate when necessary. Test crashes before transmission and after transmission but before outcome persistence. The shared predicate currently covers exclusion more completely than recovery.

3. **Minor — the revised retry budget still assumes every prerequisite read costs one request.**

   Checkout creation retries discover the session through exhaustive `CustomerCheckouts`, whereas the budget charges `1 + 2R`. [Retry algorithm](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md:936).

   With three pages per discovery and three retries, creation costs `1 + 3 × (3 + 1) = 13` requests, not seven. Conversely, customer creation explicitly has no prerequisite read, so three retries cost four requests. The new renewal-invoice lookup also lists invoices before listing lines, exceeding its one-request lookup allowance when invoice enumeration spans pages.

   Use branch-specific retry costs and count both invoice and line pagination. Assert these cases against the adapter or a pagination-faithful fake.

The customer-create read-before-resend exception is otherwise coherent: without a returned customer ID, the identical same-key request recovers the result. Prepared requests fix the coupon problem, and background passes consistently prohibit provider writes.

**Invoices-read decision:** no complete permission-free substitute is established at this HEAD.

The current subscription decoder does not expose `latest_invoice` or invoice lines. Expanding it is a possible optimization, but the supplied material does not establish that expansion works without Invoices read. Moreover, a later proration invoice can replace the renewal invoice as `latest_invoice`; reliable detection needs a retained renewal baseline.

Signed invoice webhook payloads could provide cheaper diagnostic evidence without another API permission. However, the current adapter reduces them to subscription IDs, and the inherited policy uses events only to trigger fresh reads. Missing deliveries and incomplete embedded lines also need recovery. They are therefore not a complete drop-in replacement. [Current event handling](/home/paulca/.cache/tmp/claude-1001/plans-6b-checkout-flow/internal/billingstripe/adapter.go:113).

I recommend Paul approve **Invoices read** if complete, recoverable invoice evidence remains required, after fixing detection. Permission behavior for expansion remains unverified under the no-network instruction.

No tests, network calls or repository writes were made. HEAD, index and working tree remain unchanged.

---

**FIRST PROMPT:**
“Follow the brief docs/superpowers/specs/CODEX-REVIEW-BRIEF-PLANS-6B-PLAN-R5.md exactly, at the branch's current HEAD.”

**WHAT:**
Review revision 5 of the Plans 6b implementation plan.

**STATUS:**
Complete: changes required; two new Important findings and one Minor finding.

**NEEDED:**
Paul’s decision on granting Invoices read for R1 detection.

**RECOMMENDED:**
Fix durable late-restore verification, crash recovery for `sending`, and request accounting before implementation.

**SESSION:**
Safe to close. Repository unchanged; nothing started or left running.