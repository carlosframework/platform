# Review brief: offline move stage/start refusals (#339 items 1, 2, 4), branch, round 1 of 3

Repo carlos/platform, branch `offline-move-stage-refusals-339`, commit b7aa5590792d1c05c12fa2af586b3badc91db327.
Under review: the diff `4c6416787a42ce5da5964588de721817d25fc15d..b7aa5590792d1c05c12fa2af586b3badc91db327`.
Authorities, merged on main: the offline-move runbook `docs/superpowers/plans/2026-10-21-offline-move-runbook.md`; `docs/superpowers/plans/2026-10-20-offline-operator-move.md`; AGENTS.md (stopping rules, census). The report: `amadan discuss show carlos/platform 339`. Do not review against unmerged branches (offline-move-pool-target-413 is in flight separately).

You are an independent reviewer. Read the diff, then the code it touches, and check every claim.

## What to check
1. The new private status-report block (`offline_move`: stale live links for hosts with no route row; app directories beside an instance's files directory, empty or not): can a tenant influence what the agent reports (symlinks, races, names), and does the agent read anything as root or follow tenant-controlled links? Is it attributed to the right box and host, and bounded in size?
2. The stage and start door refusals: do they refuse before anything goes offline or changes on the record; does start refuse even after stage passed; is "older box sends nothing, door lets it through" safe (backstops at landing and seal unchanged)? Any way a refusal could strand a move mid-state?
3. `offlineFilesAt` refactor: the seal's refusal rule is byte-for-byte the same as before.
4. Status after an abort from staging: correct for every abort path; older consoles handled by the CLI.
5. Tests: would each fail if its guard were removed? The E2E's status-report writing mirrors the real status loop?
6. **Census:** `docs/superpowers/notes/census-proposal-offline-move-stage-refusals-339.md` and its overlay: you are the census reviewer (AGENTS.md "The census: the reviewer decides"); give APPROVED or REFUSED per changed unit.
7. Copy rows MV-O200..O203: accurate to the behaviour (wording is reviewed separately).

## Severity
P1 blocks; P2 fixed without another round; P3 follow-up. A P1 states its failure scenario and evidence (file:line).

## Output
Findings ranked with evidence, failure scenario, fix and invariant. Then a Census verdict table. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files; no subagents; targeted `go test -run` only (GOCACHE unset).
