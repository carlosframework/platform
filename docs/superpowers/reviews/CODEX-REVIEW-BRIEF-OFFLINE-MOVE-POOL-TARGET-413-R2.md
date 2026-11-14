# Review brief: offline move waits only on its pinned target (#413), branch, round 2 of 3

Repo carlos/platform, branch `offline-move-pool-target-413`, commit 79afb1d91ab289d342fd8a5d9db2785fd87c000a.
Under review: the diff `4c6416787a42ce5da5964588de721817d25fc15d..4ecf608d9a20b130327a8dc3c61d2b5e8792f16c`.
Authorities, merged on main: `docs/superpowers/plans/2026-10-20-offline-operator-move.md`, the offline-move runbook `docs/superpowers/plans/2026-10-21-offline-move-runbook.md`, AGENTS.md (stopping rules, census). Report: `amadan discuss show carlos/platform 413`. Do not review against unmerged branches (offline-move-stage-refusals-339 is separate).

## The change (rev 2)
Round 1 (`CODEX-FINDINGS-OFFLINE-MOVE-POOL-TARGET-413-R1.md`) found the record pin lost on rewrite by older writers (P1) and the CLI scanning every target report (P2). Rev 2 removes the pin entirely (provision code back to main). One console helper, `offlineMoveEvidence`, keeps a target report only if its box hibernates and serves the shared pool in the target region, from the same edges facts the start door uses; every door and the operational status view read through it, so any CLI sees only eligible targets. Unreadable edges files: no target report counts and open refuses. Box-side pool check and MV-O194 kept.

## What to check
1. Record compatibility: an additive field on the move record; older consoles and boxes reading or CAS-writing a record that carries it (do they drop it on rewrite, and does that reintroduce the hang or worse?); a mixed-version rollout (console new, boxes old, and the reverse).
2. Can pinning ever make a move wait forever or land on the wrong box: pinned box replaced, renamed or lost mid-move; abort paths; a staged move whose eligible box changes between stage and start.
3. The box-side pool check: same rule reconcile uses to give a row to a box (CARLOS_POOLS, shared pool, hibernation)? Any box that can hold the row but is now refused the target role, or the reverse? (The implementer notes CARLOS_INBOUND=none boxes are not excluded.)
4. Every door and view that counted target reports now consistent (open, finish, status items, failed flag, seal, abort).
5. Tests: would each fail without its guard? The E2E reproduces the dev hang?
6. **Census:** `docs/superpowers/notes/census-proposal-offline-move-pool-target-413.md` and overlay: APPROVED or REFUSED per changed unit (you are the census reviewer).
7. MV-O194 accurate to the behaviour.

## Round 2

First one line per round-1 P1 and P2: resolved, partly, or not. Then new findings, naming the invariant beside each. Re-check census per changed unit (the overlay now re-pins only internal/host).

## Severity
P1 blocks; P2 fixed without another round; P3 follow-up. P1s state failure scenario and evidence.

## Output
Findings ranked with evidence, scenario, fix and invariant; a Census verdict table; exactly one verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files; no subagents; targeted tests only (GOCACHE unset).
