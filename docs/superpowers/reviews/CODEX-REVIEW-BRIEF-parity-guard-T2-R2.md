# Review brief: parity guard slice 3, Task 2, round 2 of 3 (scoped)

Repo carlos/platform, branch `design-parity-guard`. Under review: the fix commit acfe4a88 (`git show acfe4a88`) only.
Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-FINDINGS-parity-guard-T2.md` (one P1: mux aliases bypass the registrar scan; fault family: registration completeness). Brief for round 1: `CODEX-REVIEW-BRIEF-parity-guard-T2.md` (same authorities).

First give one line for the round-1 P1: resolved, partly, or not, with evidence. Then report only new breakage introduced by acfe4a88 (P1/P2), and any remaining way, in the same fault family, for non-test code in internal/console to put a handler on the console's mux without passing through registerRoute (and therefore through claimEntries and the scanners). Also state whether you approve the record-write census re-pin in `internal/provision/parity_guard_census_test.go` (round 1 found it only relocates three units).

Severity, output and verdict rules are those of round 1's brief (P1 blocks; P2 fixed without another round; P3 follow-up; verdict READY / READY AFTER FIXES / NOT READY). Do not edit files. Do not spawn subagents. Do not run full suites.
