# Review brief: fleet policy backstop (#1717), the branch, round 2 of 3

Repo carlos/platform, branch `fleet-policy-admission-1717`, commit c497aedba57a5465898bc85e3c25758eb2e65771.
Under review: the diff `origin/main..c497aedba57a5465898bc85e3c25758eb2e65771` (code: internal/provision/apppolicy_cache.go,
internal/host/agent.go, their tests, docs/site/cli.md, the census overlay).
The earlier design files on this branch (specs and reviews for revs 1-3) are
history; Paul replaced that design (2026-12-06, #1717 option 1) with this one.
Authorities: `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`
(ruling 11 and §3a), AGENTS.md.

## Fixed: do not re-argue

- Paul's ruling: on fleet boxes the app-policy backstop runs every ~5 minutes
  on full reconcile passes instead of 30-33 minutes; nothing else changes.
  This knowingly raises a fleet box's budget from 48 to at most 288 listings
  of control/app-policy/ a day (GETs only for changed policies).

## What to check

1. Is the backstop period honoured exactly as the cache's rules 1-4 describe,
   with no other read rule changed and the platform-box path byte-identical?
2. Is fleet-box detection the same one the agent uses elsewhere
   (`shouldSkipPublisherElection`), and is the cache armed before any pass?
3. The tests: do they pin the period and the daily budget, and would they
   fail on a regression?
4. Census: the overlay and the re-pinned envelopes (`internal/host`,
   `internal/provision`); give the census verdict for each envelope per
   AGENTS.md "The census".
5. The docs sentence matches the behaviour.

## Round 2

Round 1: `CODEX-FINDINGS-fleet-policy-backstop-R1.md` (Astra: 2 P1, 1 P2)
and `FABLE-FINDINGS-fleet-policy-backstop-R1.md` (Fable: 3 P2, 4 P3), at
85bfa49a2. The fixes are in d00955b1e (after a merge of main and a
regenerated census overlay). First give one line per round 1 P1 and P2:
resolved, partly, or not. Carry unresolved ones forward, then add new
findings. The review is of the diff against current origin/main.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing; fixed without reopening this review.
- **P3**: clarity or polish; follow-up list.

## Output

Findings ranked P1, P2, P3, with evidence (file:line). Then the census
verdict per envelope (approve or reject, citing lines read). End with exactly
one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers of your own. Do not run the full
test suites.
