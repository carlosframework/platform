# Plan review brief: Plans 6b (Checkout flow, team plans, billing page)

You are a senior Go reviewer on the carlos platform. Review the
implementation plan docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md
at this branch's HEAD, before anything is built. Read-only: do not modify
the working tree, index, HEAD or branches. No network calls.

Context:
- Spec: docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md.
- 6b builds on 6a (Checkout core), this branch's parent, plans-6-checkout:
  plan docs/superpowers/plans/2026-10-25-plans-6a-checkout.md, findings
  CODEX-FINDINGS-PLANS-6A-CODE.md. 6a is in a fix pass that changes
  billingpass.go discovery, pending-replacement adoption in billingsync.go,
  and closing the subscription_missing problem under the billing lock.
  Flag anywhere 6b assumes the old behaviour.
- Product facts (Paul's rulings, not to reopen): flat yearly plans and
  packs through Stripe Checkout, no metered overages. Team plans are in
  v1. Community is 6/5/4.50 usd/eur/gbp and Business 60/50/45 per member
  per year, minimum 10 members. Limits are Personal x 0.2 (Community) or
  x 2 (Business) per member, pooled. Adding a member is charged
  immediately, prorated. A member who leaves comes off at renewal.
  Business adds 7-day history and priority support. The page publishes
  only when checkout is live.
- The plan's "Calls for Paul" are provisional: assume the recommended
  answer for each. Say if a recommendation is unsafe or contradicts a
  ruling above.

Report:
1. Findings graded Critical / Important / Minor, each with a concrete
   failure scenario and the plan section or task it lands in. Look hard
   at: seat quantity versus member count races (join charged before the
   member is admitted, failed payments, rejoin within the year, removal
   at renewal), proration and Stripe subscription-item updates,
   idempotency of Checkout start/return and of seat updates under
   webhook reordering, currency fixed after first purchase, the /upgrade
   contract (open redirects through next=, account selection, refusing
   unsold currencies), the locked portal and house-coupon readiness
   checks, deleting an account while it renews, and that every plan
   change still goes through the single plan-change path
   (applyAccountPlan / transitionAccountPlan) and the lock order
   billing -> lapse -> store.
2. Gaps: a missing task, test or census step; provider request budget
   (S3 and Stripe calls per hour and per action); provider-neutral core
   (Stripe stays an adapter behind internal/billing).
3. A verdict: accept, accept with fixes, or changes required.

Do not review the wording (a Luna pass covers copy).
