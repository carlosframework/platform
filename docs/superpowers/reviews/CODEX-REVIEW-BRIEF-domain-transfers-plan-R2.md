# Review brief: domain registration transfers-in plan, round 2 of 3

Repo carlos/platform, branch `design-domain-transfers`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md`.
Authorities: `docs/superpowers/specs/2026-11-01-domain-registration-design.md` revision 5 §12 (approved by Paul 2026-11-21, on this branch; §12 is the only part not yet on main, and it is approved), Plans 1 and 2a (merged), `AGENTS.md`, and the code on this branch (main at 21e821a6 plus the spec commits).

You are an independent reviewer. Read the plan as the builder would: an engineer who has not seen this codebase implements each task from its text alone. Check every claim against the code.

## Fixed: do not re-argue
- Paul's rulings R1-R16 and the builder-check calls B1-B4, C1-C3, T1-T7 (spec §3, §11.2, §12.2, §10, §11.10, §12.9).
- Registration-only transfers (keep nameservers); DNS moves wait for Plan 4.
- Buying is off while CARLOS_HOST_CLAIM is on; transfers ride that switch.

## What to check
1. Money: can any path take money without a transfer that completes or is refunded, or leave an authorisation neither captured nor cancelled forever without an operator alert? Does the state machine terminate on every registrar and payment outcome, including crash between steps?
2. The auth code: is there any place it can be logged, echoed, put in a URL, or survive in storage after the submit is recorded?
3. The registrar seam and Openprovider: are the transfer calls and the neutral states mappable from Openprovider's API (`/v1`, or say if only `/v1beta` exists)? Is "best effort" transfer checking safe?
4. Plan 2a interactions: every path that assumes a bought domain has a zone (Point, pages, purchase card, account deletion, Unpointing, the app-gone path); the one-live-purchase-per-domain index across kinds.
5. The DS lookup via dnsmessage and the system resolver: correct and testable without the network?
6. Route registers, parity, census, gitleaks, perf budget: anything CI will fail on that the plan doesn't name?
7. Task right-sizing, interface consistency, and whether each step lets the builder write exactly one reasonable thing.

## Round 2

Round 1, Astra, on b77e1ec7: `docs/superpowers/reviews/CODEX-FINDINGS-domain-transfers-plan.md` (7 P1, 4 P2, all accepted; the plan marks each change **(r1 N)**). First give one line per round 1 P1 and P2: resolved, partly, or not, carrying unresolved ones forward at their severity; then new findings. The verdict covers everything outstanding.

## Severity
- P1: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- P2: wrong or missing. Fixed without reopening this review.
- P3: clarity or polish. Follow-up list; never a reason for another round.
A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3: section or task, problem, evidence (file:line, verified), failure scenario, concrete fix, and the invariant it breaks (its fault family). End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run full suites.
