# Review brief: branch paid-email-caps, round 2 of 3

Repo carlos/platform, branch `paid-email-caps`.
Under review: the diff `origin/main..HEAD` (the code commit; this brief is
the only other file besides the round 1 findings).
Authorities: `docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md`
§5.6 and `docs/superpowers/plans/2026-10-25-plans-4b-email-and-storage-stages.md`.

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code.

## Fixed: do not re-argue

- A sender's cap follows the account's plan (Paul, 2026-12-23), and spec
  §5.6 already asks for existing grants to be re-derived when the limit
  changes.
- An operator's cap is never rewritten by a plan.

## What to check

1. `planSenderCap`: the cap is the account's pause point, never above the
   plan's ceiling; unlimited sponsored limits do not overflow; the free plan
   and a plan with no email limit stay at 50.
2. `mail.SetPlanCap`: CAS, the app lock and claim admission are used as
   the neighbouring writers use them; no deadlock with a caller holding the
   app lock or the account's lapse lock; no field of the sender is lost,
   including on the legacy record fallback and per-instance apps.
3. `convergeSenderCap`: only a cap pause on a plan-sourced cap is lifted;
   never a rate, manual, plan or plan-hour pause, and never while the day's
   or hour's allowance is spent. Races with enforceMailLimits.
4. `resumePlanMail`: one sender's failure does not hold back the others,
   and the hourly pass writes nothing when nothing changed.
5. The enable and instance-create doors: a failure cannot leave an app
   without a cap on record or refuse a create that succeeded.
6. Tests: does each fail without the change it covers?

## Round 2

Earlier round: `docs/superpowers/reviews/ASTRA-FINDINGS-paid-email-caps-R1.md`
(3 P1, 7 P2, 1 P3). All are fixed in the second code commit, with one
part declined: the effective limit and the ceiling are still two reads of
the plan row, because `settlePlanCap` reads both again after writing and
`transitionAccountPlan` converges after every row write, so a torn read
corrects itself.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Then check the new code: the app lock now held by `SetSenderPausedIf` and
`SetPaused` (any path that already holds it, in internal/mail or through
`mail.LockApp` in the console, would deadlock), and the wider allowance
check in `resumeStaleCapPause`.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. A follow-up list.

A P1 states its failure scenario and the evidence (file:line).

## Output

Findings ranked P1, P2, P3, each with evidence, the failure scenario, a
concrete fix and the invariant it breaks. End with exactly one verdict:
**READY**, **READY AFTER FIXES** or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
