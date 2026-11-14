# Review brief: offline move waits only on its pinned target (#413), branch, round 1 of 3

Repo carlos/platform, branch `offline-move-pool-target-413`, commit 4ecf608d9a20b130327a8dc3c61d2b5e8792f16c.
Under review: the diff `4c6416787a42ce5da5964588de721817d25fc15d..4ecf608d9a20b130327a8dc3c61d2b5e8792f16c`.
Authorities, merged on main: `docs/superpowers/plans/2026-10-20-offline-operator-move.md`, the offline-move runbook `docs/superpowers/plans/2026-10-21-offline-move-runbook.md`, AGENTS.md (stopping rules, census). Report: `amadan discuss show carlos/platform 413`. Do not review against unmerged branches (offline-move-stage-refusals-339 is separate).

## The change
Start (direct or staged) records the one eligible box as `move.target_box` (new `provision.OfflineTargeted`); open, finish, the item list and the failed flag read only that box's report (moves started before the change read all reports, as before); a box takes the target role only if its CARLOS_POOLS admit the record and it is the pinned box or nothing is pinned; a region with no eligible box is refused at stage with its own sentence (MV-O194).

## What to check
1. Record compatibility: an additive field on the move record; older consoles and boxes reading or CAS-writing a record that carries it (do they drop it on rewrite, and does that reintroduce the hang or worse?); a mixed-version rollout (console new, boxes old, and the reverse).
2. Can pinning ever make a move wait forever or land on the wrong box: pinned box replaced, renamed or lost mid-move; abort paths; a staged move whose eligible box changes between stage and start.
3. The box-side pool check: same rule reconcile uses to give a row to a box (CARLOS_POOLS, shared pool, hibernation)? Any box that can hold the row but is now refused the target role, or the reverse? (The implementer notes CARLOS_INBOUND=none boxes are not excluded.)
4. Every door and view that counted target reports now consistent (open, finish, status items, failed flag, seal, abort).
5. Tests: would each fail without its guard? The E2E reproduces the dev hang?
6. **Census:** `docs/superpowers/notes/census-proposal-offline-move-pool-target-413.md` and overlay: APPROVED or REFUSED per changed unit (you are the census reviewer).
7. MV-O194 accurate to the behaviour.

## Severity
P1 blocks; P2 fixed without another round; P3 follow-up. P1s state failure scenario and evidence.

## Output
Findings ranked with evidence, scenario, fix and invariant; a Census verdict table; exactly one verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files; no subagents; targeted tests only (GOCACHE unset).
