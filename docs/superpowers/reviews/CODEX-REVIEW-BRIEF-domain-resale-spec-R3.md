# Review brief: domain resale design, round 3 of 3

Repo carlos/platform, branch `design-domain-resale`, commit 8d68bb994264968a34aa217ed8595e121f2943b2.
Under review: `docs/superpowers/specs/2026-11-28-domain-resale-design.md`.
Authorities: `docs/superpowers/specs/2026-11-01-domain-registration-design.md` (renewal §4.2 and its sequence, the registrar and billing rules), `docs/superpowers/specs/2026-11-19-platform-accounts-design.md` (§6.2, §6.3 which this reverses for the new role only, §8), AGENTS.md. Renewals are designed in the registration spec and planned, unmerged, on branch `domain-renewals`; review this spec against the merged registration spec's §4.2, not that branch.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, carlos/platform discussion 1483 (`amadan discuss show carlos/platform 1483`): the consumer app is the merchant and Carloku bills the consumer's account; purchases and renewals by the service credential charge the account's saved card off-session within spend caps, no prepaid balance; renewals ship first; the end customer is the legal registrant. Report only mechanisms that fail to honour them.
- Paul's later rulings, same discussion (second reply), recorded as P4-P6 in the spec's §2: caps never refuse a renewal; transfer out first; flagship switch-on 2026-12-15. The round 1 P1 about renewals bypassing caps is resolved within P4 by admitting renewal spend at commitment (§5.2); judge that mechanism, not the ruling.

## What to check

1. Authority: can a `domains` credential reach anything beyond what §the role lists (check svcrole, routedecls Allow sets, the gate functions, Admin's union); can it see or change a domain a person bought; can any existing credential gain spending power.
2. Money: the caps' enforcement under concurrency (the billing lock named), idempotency end to end (Idempotency-Key to the Stripe key, a retry after an ambiguous answer, a crash between authorise and register), refunds and the unpaid path for off-session charges, SCA/authentication-required handling, tax.
3. Registrant data: an inline contact never reaching the owners' contact list, who can read it back, logs and audit not leaking it.
4. Ownership and departure: a consumer's customer's domain when the consumer's card fails at renewal or the account closes; transfer out by a person.
5. Claims the spec makes about current code (the point door, route paths, the Checkout path, DailyCap, linked accounts): verify each.
6. The switch and testing: off by default, no live registration without approval, a first user and date (stopping rules 5, 6).

## Round 3

Earlier rounds: round 1 on 38cf6052 (`CODEX-FINDINGS-domain-resale-spec-R1.md`), round 2 on 55b1c805 (`CODEX-FINDINGS-domain-resale-spec-R2.md`), both in docs/superpowers/reviews/. The spec's §14 says how each was resolved.

Also fixed, do not re-argue: Paul's ruling P7 (discussion 1483, 2026-11-28, under stopping rule 2): a `domains` credential refuses up front to point a domain with claims on any app other than its bound one; a person does that recovery. Judge whether §6.6 implements it, not the ruling.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved finding forward, then add new findings, especially in what changed: §6.6's refusal, §6.3's two margins (`captureMargin` 6 h, `registrationStartMargin` 30 h, in provider time) against Stripe's authorisation lifetime, §4.2's person and service admission on the list, §6.2's error scrubbing. This is the last round in the budget: a NOT READY must say whether its P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY (listing the P1s).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
