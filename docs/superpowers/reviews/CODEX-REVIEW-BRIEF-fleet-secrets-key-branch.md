# Review brief: fleet secrets key, whole branch and census, round 1 of 3

Repo carlos/platform, branch `design-fleet-secrets-key`, commit named in your prompt.
Under review: the diff `1c5db50e..<commit>` (merge base with main; `git diff 1c5db50e <commit>`), and the census proposal `docs/superpowers/notes/census-proposal-fleet-secrets-key.md` with its overlay `internal/provision/testdata/plan14-root-reads-fleet-secrets-key.tsv` and the 9B8 layer `internal/provision/fleet_secrets_key_census_test.go`.
Authorities: the spec `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` (APPROVED rev 5, on this branch; its §2.1 binds) and the plan `docs/superpowers/plans/2026-10-29-fleet-secrets-key.md` (reviewed, three Astra rounds) as the argument; `AGENTS.md` ("The census", "Stopping rules", "Rules this repo has paid for"). Do not edit files.

You are an independent reviewer from the other model family (the author is Claude). Two jobs in one pass.

## Fixed: do not re-argue

- Paul's rulings (2026-10-29, amadan #366): a per-fleet key; split invariant (I1 confidentiality hard, I2 availability best effort, spec §2.1); spec approved without a fourth round.
- Every `Ruling:` line in `.superpowers/sdd/2026-10-29-fleet-secrets-key/rulings.txt` (worktree-local, read it there) is the controller's call; challenge one only with an I1 failure or a would-not-work failure.
- Deferred minors are listed in `.superpowers/sdd/2026-10-29-fleet-secrets-key/deferred-minors.txt`; triage them (say which, if any, must be fixed before merge) but do not raise them again as new findings.

## What to check

1. I1 across the whole branch: any path by which a value for app X of account A is sealed to a key held by a box outside A's fleets and platform boxes: console doors and walks, the CLI in both modes, the key door, moves, forks, offline moves, the guard `TestOnlySealKeyForBuildsSealers` (is it tight enough to catch a NEW seal site?).
2. Tenant boundaries: the key door (owner-only, unique key, 404 parity), the instance list's refusal join, the stale queries.
3. Locks: `lockAccount` is non-reentrant; any path that takes it twice, or an app lock before it; any door that holds it across an unbounded wait.
4. Behaviour changes for existing platform (non-fleet) apps: anything that refuses, re-seals or re-delivers what worked before on main (secrets set from an older CLI, store/mail/relay/scan, webhook rotate, plan storage, env fork, app create).
5. The census: for every unit and envelope in the card, and every 9B8 re-pin, approve or reject with the lines you read. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check root relies on; if a disposition is wrong for the unit's reads.
6. Tests: do the security tests go through production wiring and bite (their mutations are in the task reports under `.superpowers/sdd/2026-10-29-fleet-secrets-key/task-*-report.md`)?

## Severity

- **P1**: unsafe (an I1 or tenant break), would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Name the invariant beside each finding. Do not raise a P2 to P1 to keep the review open.

## Output

1. Findings ranked P1, P2, P3, each with the file:line, the problem, the invariant and the fix.
2. Census: one verdict line per card unit, per re-pinned envelope and per 9B8 re-pin: APPROVE or REJECT, citing the lines read.
3. Deferred-minor triage: which must be fixed before merge.
4. One verdict line: READY, READY AFTER FIXES (no P1), or NOT READY. A round with no P1 ends the review.
