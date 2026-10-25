# Code review brief, round 2: Plans 3b (never-sleep and schedule refusals)

You are a senior Go reviewer on the carlos platform. Round 1 reviewed
`4d2b80284b80165b8dc7a253495303cd7c5ad12f`; its findings are
docs/superpowers/specs/CODEX-FINDINGS-PLANS-3B-CODE.md. The fix pass is
commit 8ecf33fa (`git show 8ecf33fa`), plus a main merge (7d572577, CI
files only) and an approval note (1f329af3). The whole branch is
`bcae2a72b005abe86b99edc1a51d49b6d4f6bbe1..HEAD`. Read-only: do not modify
the working tree, index, HEAD or branches. You may run `go test` with
GOFLAGS=-buildvcs=false, targeted with -run.

Requirements are as in round 1 (CODEX-REVIEW-BRIEF-PLANS-3B-CODE.md), plus
the "Astra review (2026-10-25)" section the fix pass added to
docs/superpowers/plans/2026-10-23-plans-3b-never-sleep.md. Its rulings
(rollback, fast track, pending rollback/retry not checked; no new copy)
are the author's; judge them, but grade by effect.

1. First, a disposition table for round 1's six findings: fixed, partly
   fixed or not fixed, each with the evidence (file:line, test name).
2. Then only NEW findings in the fix pass or that it exposed, graded
   Critical / Important / Minor, each with a concrete failure scenario.
   Look at: the promote doors (CLI, browser, canary, pending execution)
   and any member promote path still missing the check; ownsFleet and its
   callers (registry unset, remote registry, error propagation, the
   sidecar loop); ShortestInterval's bound (is it ever too permissive?);
   the census overlays (hand-written plans-3b-fleet-owner row and seal,
   re-proposed plans-3b overlay, plans3bWriteCensusInventory) and whether
   the card describes them honestly.
3. A verdict: accept, accept with fixes, or changes required.

Do not review the wording (approved copy in plancaps_copy.go).
