# Review brief: census re-base C2 (branch census-rebase-c2), round 2 of 3

Repo carlos/platform, branch `census-rebase-c2`, commit 99fe26b8cd4cb39231a158e9ae2cc1f4793a9b7e.
Under review: the whole branch against origin/main, and in particular the round-1 fixes since 1a2e87a9.
Authorities: AGENTS.md on main ("The census", "Stopping rules"); the census tests in internal/provision on main; R0 (merged 6bead9d).

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling 2 on amadan #280 and his go on #404: the census covers only code ROOT runs; root code keeps the independent reviewer; the old chain is archived behind one new base. Paul wants far fewer census approvals.
- Claim code stays in the tree. The console being back in scope because of the inert claim wrapper's ServeHTTP call in root instance-control is known and accepted for this branch; a separate branch deletes that wrapper. Do not raise it.

## What to check

1. Each round-1 P1 (docs/superpowers/reviews/CODEX-FINDINGS-census-rebase-c2.md): resolved, partly, or not, with evidence: references outside dispatch switches; package initialisers (init and var initialisers, incl. library calls and function values); amd64 and arm64 union; import bindings in fingerprints; all methods of a reached type.
2. Any other way code that runs as root can sit outside scope after these fixes (the same fault family): goroutines, deferred calls, function values in maps or struct fields, interface dispatch from dependencies to local types not otherwise reached, cgo, assembly, go:linkname, build tags other than GOARCH, generated code.
3. The migration test still checks every carried row byte for byte; the seal chain is append-only from the new base.

## Round 2

Earlier rounds: docs/superpowers/reviews/CODEX-FINDINGS-census-rebase-c2.md (round 1). First give one line per round-1 P1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with section, problem, evidence (file:line, verified), failure scenario, concrete fix and the invariant it breaks. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites.
