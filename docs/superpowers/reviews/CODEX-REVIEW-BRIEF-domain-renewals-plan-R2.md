# Review brief: domain registration plan 3 (renewals), round 2 of 3

Repo carlos/platform, branch `domain-renewals`, commit 77f0c60c52fb7341ddaeaa3a6285d112e43ed0dd.
Under review: `docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md`.
Authorities: `docs/superpowers/specs/2026-11-01-domain-registration-design.md` (R5, §4.2 Renewal, §5.1, §6.1, §6.2, the registrar-side auto-renew rule), the merged plans 1, 2a and transfers-in beside this one, AGENTS.md.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, carlos/platform discussion 1483: renewals ship first, charged to the account's card on file off-session; the per-domain auto-renew switch is one operation a later service role can call. And (same discussion) caps on a future reseller credential never refuse a renewal. Report only mechanisms that fail to honour them.
- The plan's stated resolutions of spec ambiguities (its list: the notice price, late arrivals never charged automatically, charge in full per §5.1, "card on file" defined as default else newest card, unpaid registrations left out). Challenge one only with evidence that it is unsafe or does not work.

## What to check

1. Money: exactly one charge per registration and term across retries, crashes and restarts (the Stripe invoice's idempotency, what is persisted before each external call, the order charge, renew, record); refunds on a definite registrar failure; an ambiguous renew reconciled by Lookup, including a domain in grace that Lookup may not read (the plan's Task 3 check).
2. The decision function: every state and transition, and the randomized test's invariants.
3. Existing registrations all have auto_renew on by default though no owner saw it: is the plan's flagship gate (a list before anything is notified or charged) sufficient and enforced in code, not only in a runbook.
4. Off-session charging: SCA, no card, declined card, retries and emails, and what the account owner can do.
5. Claims about current code (no renew call in the registrar, expiry alert once per domain, Lookup's reach, the payment link gap): verify.
6. Task order and risk classes (stopping rules 3 and 6): the first merge is visible, and the tasks named for their own review are the right ones.

## Round 2

Earlier rounds: round 1 on 9f5546f1 (brief b9d0b360a), `docs/superpowers/reviews/CODEX-FINDINGS-domain-renewals-plan-R1.md`. The plan's Review history says how each was resolved (the invoice replaced by an off-session PaymentIntent with a Stripe Tax calculation; one automatic attempt per term; restore in grace cut; an activation gate in console.db; renamed types).

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings, especially in what changed: the PaymentIntent and tax hook path and its lost-creation discovery, the activation gate and preview, and `renewal_date` replacing `expiration_date`. The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY (listing the P1s).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
