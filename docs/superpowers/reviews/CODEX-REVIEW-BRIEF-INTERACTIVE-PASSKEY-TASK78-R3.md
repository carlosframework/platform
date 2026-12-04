# Review brief: passkey gate Tasks 7-8 (the door waits for approval; app limit), round 3 of 3

Repo carlos/platform, branch `feat/interactive-approve`.
Under review: commits 80d5ee199 (Task 7: the interactive session door
waits for a passkey approval) and 2ba4ad49a (Task 8: per-app session
limit): `git show 80d5ee199 2ba4ad49a`. 80d5ee199 also carries one copy
constant edit from Task 5 (`auditPolicyCancelledOff`); ignore it.
Authorities: spec `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(rev 5) §7.1, §7.2 (the door's order, steps 1-8, the one reader, the 45 s
deadline, the wake, the re-check before consume, what an approval
authorizes), §7.3.1, §7.6, §9; plan Tasks 7-8; AGENTS.md. Tasks 1, 3-6
are reviewed and READY; build on them.

## Fixed: do not re-argue

- Paul's rulings (gate on by default; A3 server-side single-use step-up
  attempts; B reset on every interactive change); the approval authorizes
  the app's console process as served, not an exact command (§7.2, §9.15).
- The implementer's stated deviations: existing door tests seed
  passkey-off; `gateSession`/`approvalWaiter.wait`/`recheckApproval`
  returning a `recheck` struct; the bearer re-check via
  `CLIPrincipalContext` runs just before the consume transaction (one DB
  connection) with a person-token re-read inside it; re-check reads inside
  a read `lifetimesStep`; `startBoot` cancels other boots' approvals;
  `Status.Expires` uses omitzero; one-owner and no-Keymail refuse
  `approval-unavailable`; fallback `attached` only via the session's own
  end step.

## What to check

1. Can a session be admitted on a gated app without a `ready` approval
   bound to this connection, this instance, this command and this
   requester, consumed exactly once? Old CLI, reconnects, two
   connections, a console restart, passkey turned off and on mid-wait.
2. The re-check: is every element of §7.2 step 7 re-read from current
   state (credential, membership, lifetime/trash, policy incl. owner
   stage, record and incarnation, console command on the re-read
   record's channel) and is the window between the bearer check and the
   consume transaction harmful?
3. The one reader and the deadline: any second reader, any leaked
   goroutine, any path where a silent CLI's approval stays approvable
   past 45 s, any path where a slow box pickup with keepalives is cut off;
   passkey-off path byte-identical to today.
4. Wake and backstop: lost wakes, a wake after the wait ended, channel
   cleanup on every exit.
5. Lifetimes/PF-4: does the wait hold any unit or reservation; does the
   re-check judge reads correctly during a cutover?
6. Limit: no-limit path unchanged; app limit timed from attach; end
   through the hangUp path with the box's `Started`; fallback without an
   invented start; a running session keeps its admitted limit.
7. Wire: additive only in `internal/interactive`; `approve` stripped for
   the box; old CLIs get refusals with Detail sentences.
8. Tests: any that could pass vacuously, or that sleep?

## Round 3 (the last in budget)

Round 1 and 2: `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-TASK78-R1.md`,
`-R2.md`. R2's P1 (a keepalive pending during the re-check blocks the
single reader, hiding a disconnect) repeated R1's family ("an approval
dies with its connection"), so stopping rule 2 applied. Paul chose option
3 (2026-12-04): enforce the invariant in one place, a pre-splice reader
that never blocks on a consumer, with a guard test. The fix is commit
bfc60e552 (`git show bfc60e552`). First give one line per R2 finding:
resolved, partly, or not. Then new findings in that fix only (and in
anything it breaks). Say if a finding repeats the family. A NOT READY
also says whether the P1s share one cause and whether refusing the case
up front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: polish; follow-up list.

## Output

Findings ranked P1, P2, P3 with problem, evidence (file:line), failure
scenario, fix and invariant. End with exactly one verdict: **READY**,
**READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents. Do not run the full suites.
