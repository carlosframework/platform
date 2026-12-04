# Review brief: census for branch s3-polling-4, round 1 of 3

Repo carlos/platform, branch `s3-polling-4`, commit b63f48a7b5296ad256b855e165c04f94d44bedba.
Under review: the census card `docs/superpowers/notes/census-proposal-s3-polling-4.md`, its overlay `internal/provision/testdata/plan14-root-reads-s3-polling-4.tsv`, the record-write census re-pins (`internal/provision/s3_polling_4_task*_census_test.go`), and the diff `583fac44f..b63f48a7b5296ad256b855e165c04f94d44bedba` (package: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/.superpowers/sdd/2026-11-27-s3-polling-4/review-583fac44f..b63f48a7b.diff).
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules" (on main).

You are the independent census reviewer (AGENTS.md: a model from the other family than the author; the author is Claude). Give a verdict for every unit and envelope on the card, citing the lines you read. Reject, as a finding, if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went; or if the diff cannot settle any of these. Otherwise approve.

## What to check

1. provision: the judged-selection walk (judgeselect.go, lifetime_judge.go) and Reconcile's selector (reconcile.go: passSelector, instanceScan, the keep rules). Selection reads record bodies and local registry state (rows, import journals) before any slot read; it must add no read root follows from tenant-controlled input beyond what the existing walk already read, and skip only slot reads.
2. host: reconcile_filter.go (the moved reconcileSerialized* functions, passMayFilter reading the local registry departure summary and admission facts, ReplicaWatched), retention.go's reordered PruneEligible / settingsProtected, movespass.go movesIdle; activator and rollout ReplicaHeld accessors.
3. release: DirStore.GetHook (test-only hook, nil in production).
4. The record-write census re-pins (Task 1/2/7 inventories): each write's condition and key unchanged or correctly re-described.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review (the census still checks the fix).
- **P3**: clarity or polish.

## Output

A verdict line per unit and envelope (approve / reject with reason and file:line), then findings ranked P1-P3, then exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
