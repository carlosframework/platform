# Review brief: passkey gate Tasks 5-6 (policy door, approve page), round 2 of 3

Repo carlos/platform, branch `feat/interactive-approve`.
Under review: commits dc6722e42 (Task 5: the interactive policy door;
passkey-approved loosening; poll and DELETE door) and 9be761ccb (Task 6:
the session approve page bound to step-up attempts):
`git show dc6722e42 9be761ccb`. Read code at those commits with
`git show <sha>:<path>`; the working tree may move.
Authorities: spec `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(rev 5) §6, §7.3.1, §7.4, §7.4.1, §7.5, §8; plan Tasks 5-6; AGENTS.md
("Console security gates are ordered": session → CSRF → owner/membership,
byte-identical 404 → step-up LAST; "A credential never mints a
credential"). Tasks 1, 3, 4 are reviewed and READY; build on them.

## Fixed: do not re-argue

- Paul's rulings: gate on by default; owner opt-out costs a passkey
  approval (A3: server-side single-use attempts; B: every interactive
  change resets passkey approval to on, DB first).
- The implementer's stated deviations: every loosening refused while
  interactive is off; the two-owner rule checked only when turning owner
  approval on; poll door and approve page not registered on a host-claim
  console, PUT refuses policy fields there; shared device-flow budgets;
  303 back to the page after approving, the GET showing a decided row to
  its parties for 24 h; owner email not built (follow-up); service
  credentials get the closed-door 403 on these routes.

## What to check

1. Can anything approve a session or a settings change without a bound
   step-up attempt for exactly that row and stage whose gesture was
   first? Replay vs non-replay, email sessions, a second tab, a decided
   row, a row of another app or account, a code shown to a non-party.
2. Who-sees-what and oracles: non-requester, non-owner, ex-member,
   requester at the owner stage, owner approving own request; are GET
   and POST answers byte-identical to a wrong code where they must be?
3. Gate order on every new route; CSRF on every POST; budgets checked
   before lookups and not spent twice on replay.
4. Loosening: can a CLI credential alone loosen the policy by any body,
   order or race (mixed fields, interactive on/off interleavings, two
   loosenings, approval landing after interactive went off, after a
   tightening, after purge and recreate)? Is the reset DB-first and is a
   failed bucket write reported truthfully?
5. Poll/DELETE door: only the creating credential; no oracle; idempotent.
6. Settings approval apply: delta applied to the current policy, then
   `Valid`, in one transaction with the transition.
7. Audit rows for each step; copy constants all in interactivecopy.go.
8. Tests: any that could pass vacuously?

## Round 2

Round 1: `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-TASK56-R1.md` (NOT READY: P1
outcome-page fallback bypasses who-sees-what; P2 unconfirmed bucket write
reported as unchanged; P2 no cancellation audit on interactive off). The
fix is commit 037588f15 (`git show 037588f15`). Note: the working tree
holds another agent's uncommitted Task 7 edits and may not build; read
code only at the commits. First give one line per round-1 finding:
resolved, partly, or not. Then new findings in the fix only, unless it
breaks something reviewed in round 1. Say if a finding repeats a round-1
fault family. Implementer's stated choices: `ready` counts as decided for
the outcome view (so the requester sees "Approved" after refresh); an
owner who denied an owner-pending row is not recorded (no denied-by
column), so they get the wrong-code answer afterwards; cancellation audit
rows name the request's code, not its id.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: polish; follow-up list.

## Output

Findings ranked P1, P2, P3 with problem, evidence (file:line), failure
scenario, fix and invariant. End with exactly one verdict: **READY**,
**READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents. Do not run the full suites.
