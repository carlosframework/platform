# Review brief: passkey gate Tasks 3-4 (policy and approvals stores), round 2 of 3

Repo carlos/platform, branch `feat/interactive-approve`.
Under review: commits 571538cd7 (Task 3, interactive policy store bound to
the app's lifetime) and f084dad68 (Task 4, session approvals store,
transitions and lifetime checks): `git show 571538cd7 f084dad68`.
Authorities: spec `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(rev 5) §6.1, §6.2, §7.2 step 5, §7.3, §7.3.1; plan Tasks 3-4;
AGENTS.md. Task 1 (step-up attempts) is reviewed separately; the gesture
check is not in these stores by design (plan Task 4 note).

Read code at the commits with `git show <sha>:<path>`; the working tree
may move.

## Fixed: do not re-argue

- Policy and approvals keyed by `apps.lifetime`; trash keeps the policy and
  cancels approvals; purge (every path) forgets it; rename and move keep
  the lifetime (spec §6.1, round-4 rulings).
- The implementer's stated deviations: the settings change stored as a
  delta (`InteractivePolicyChange`) applied to the current policy then
  validated; a `cancel_reason` column; extra SQL conditions in `approveTx`
  and granting moves (stage/approver and live lifetime); cancels touch only
  unexpired live rows and the sweep marks lapsed ones expired; every
  removal path forgets dead lifetimes in its own transaction; claim SQL
  gate refuses `session_approvals`.

## What to check

1. Transition table: is every edge in §7.3.1 implemented as one
   conditional UPDATE with the stated from-state and `expires_at > now`
   (except into expired/cancelled), and is every other edge refused? Can
   anything reach `ready` or `used` without its required stages?
2. Concurrency: two approvals, two consumes, approve vs cancel vs expire
   racing on one row; the caps (1 per requester per instance, 3 per
   requester, 1 live settings approval per app; other boots excluded)
   under concurrent creation.
3. App lifetime: can an approval be created, approved or consumed against
   an app whose lifetime is gone, trashed, or now names a different app,
   on any path (including the sweep's backstop and a console restart)?
   Is every app removal and trash path covered, and does rename/move
   truly keep `apps.lifetime`?
4. Policy defaults: does absence always mean gated, and can any path
   leave a stale `passkey_off` or a policy row on a dead or reused
   lifetime that a live app reads?
5. Codes and ids: id entropy, hashing, code uniqueness among live rows,
   lookups returning only what the caller may use.
6. Tests: do they exercise the properties, or could any pass vacuously?

## Round 2

Round 1: `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-TASK4-R1.md` (NOT READY: P1
claim-mode approvals block trash; P2 sweep test vacuous; P2 missing
concurrency tests). The fix is commit a75e3d406 (`git show a75e3d406`).
First give one line per round-1 finding: resolved, partly, or not. Then
new findings in the fix only, unless it breaks something reviewed in
round 1. If a finding is in the same fault family as a round-1 finding,
say so.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: polish; follow-up list.

A P1 states its failure scenario and evidence (file:line).

## Output

Findings ranked P1, P2, P3 with problem, evidence, failure scenario, fix
and invariant. End with exactly one verdict: **READY**, **READY AFTER
FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents. Do not run the full test
suites (targeted `go test -run` is fine).
