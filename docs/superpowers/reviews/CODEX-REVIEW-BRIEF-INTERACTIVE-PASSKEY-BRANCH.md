# Review brief: whole branch, interactive passkey gate (#1678 part 1), round 1 of 3

Repo carlos/platform, branch `feat/interactive-approve`, tip named in the
reviewer's prompt. Under review: the whole branch against main,
`git diff $(git merge-base origin/main HEAD) HEAD` (a merge of main is in
the branch; review this branch's changes, not main's).
Authorities (on the branch, reviewed): the spec
`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(rev 5, four review rounds, complete); the plan
`docs/superpowers/plans/2026-12-03-interactive-passkey-gate.md`; AGENTS.md.
Per-task reviews are in `docs/superpowers/reviews/*INTERACTIVE-PASSKEY*`:
Tasks 1, 3-4, 5-6 READY; Task 8 resolved; census READY (#280).

You are an independent reviewer. This is the whole-branch final review:
look for what per-task reviews cannot see, i.e. how the pieces fit, and
anything a person using the feature will hit.

## Fixed: do not re-argue

- Paul's rulings: gate on by default with an owner opt-out that costs the
  owner's passkey; A3 (server-side single-use step-up attempts, spent
  gestures); B (every interactive change resets passkey approval to on, DB
  first); a fourth spec round; the non-interactive run door stays out of
  part 1 (release notes say so).
- KNOWN AND PENDING (do not report again): Task 7's Astra round-2 P1, a
  keepalive pending during the re-check blocks the single reader so a
  disconnect goes unseen (`ASTRA-FINDINGS-INTERACTIVE-PASSKEY-TASK78-R2.md`).
  It waits on Paul's stopping-rule-2 choice; the planned fix is a
  pre-splice reader that never blocks on a consumer. Report other issues
  in that area only if they are a different cause.
- Accepted deviations recorded in the per-task findings and reports (read
  them before raising one again).

## What to check

1. End to end, as a person: owner turns sessions on; a member opens
   `carlos console`, approves on a phone, gets a shell; owner approval;
   the limit; turning approvals off and on; `carlos apps interactive`;
   an old CLI; a console restart mid-wait; Keymail down.
2. Security across task boundaries: any path from a CLI credential alone
   to a session or to a loosened policy; any approval reusable across
   rows, stages, apps, lifetimes, connections or consoles; any oracle.
3. Upgrade and rollback: an existing app with interactive on; old CLIs and
   boxes; a console rolled back; existing step-up-gated actions (billing,
   member removal, token revoke, device approval, demo claim) unchanged
   apart from the server-side attempts.
4. Wire compatibility: additive only; the box never sees `approve`.
5. Concurrency and lifetimes: hub reservations, PF-4 units, sweeps,
   restarts, claim mode.
6. Tests: coverage of the review-focus items in the plan; anything
   vacuous; anything sleeping.
7. Docs, release notes and copy: true to the code.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: polish; follow-up list.

## Output

Findings ranked P1, P2, P3 with problem, evidence (file:line), failure
scenario, fix and the invariant (fault family). End with exactly one
verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents of your own. Do not run the full
suites (targeted `go test -run` is fine).
