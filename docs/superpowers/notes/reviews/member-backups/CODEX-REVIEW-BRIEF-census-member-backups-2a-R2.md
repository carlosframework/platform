# Review brief: census proposal member-backups-2a, round 2 of 3

Repo carlos/platform, branch `member-backups-2a`, commit 132dc89a94d71a248780c46569fa0b48d4ec50c9.
Under review: the root-read census card
`docs/superpowers/notes/census-proposal-member-backups-2a.md` (overlay
`internal/provision/testdata/plan14-root-reads-member-backups-2a.tsv`, its
chain line, claims `docs/superpowers/notes/census-claims-member-backups-2a.tsv`)
and the record-write census inventory (`memberBackups2aWriteCensusInventory`),
against the branch diff `01d6ca78..132dc89a94d71a248780c46569fa0b48d4ec50c9`.
Authorities: AGENTS.md "The census: the reviewer decides" on main.

You are the independent census reviewer (the author is Claude). Give a
verdict for every unit and envelope the card lists, citing the lines read.

## What to check

1. Reject, as a finding, if the change lets root open, run, query or
   follow anything it did not before from a path or input a tenant, an
   app or a box agent can create, write or name; if it weakens a check,
   refusal, validation, argument or environment root relies on; if a
   disposition is wrong for the unit's reads; or if the diff cannot settle
   any of these.
2. Look hardest at: the files under `<data>/monitor` (self.json,
   verify-assign.json, verify.json and their staging directories), written
   by the agent and the drill (both User=carlos, carlos owns the
   directory) and read or listed by any root pass (the claim census walks,
   hostbox, safefile); the hibernate-verify drill as armed by default;
   the per-box `control/verify/<ref>.json` publish; the move-landing hook.
   The ls284 ruling is the precedent for monitor files.
3. The record-write inventory re-pins dbverify.Publish, dbverify.RemoveHost
   and moves.OfflineManifest: each reason true to its diff.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing; fixed without reopening (the census checks the fix).
- **P3**: clarity or polish; follow-up only.

## Output

Findings ranked P1, P2, P3 (unit, problem, evidence file:line, failure
scenario, fix, invariant). A per-unit/envelope verdict table. End with
exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents.
Do not run the full test suites. Leave GOCACHE unset.

## Round 2

Round 1: `CODEX-FINDINGS-census-member-backups-2a.md` (NOT READY: P1 root
consumes agent-written monitor records; P2 readStrict trailing delimiters).
First give one line per round 1 P1/P2: resolved, partly, or not. Carry any
unresolved finding forward at its severity, then add new findings. The
verdict covers everything outstanding.
