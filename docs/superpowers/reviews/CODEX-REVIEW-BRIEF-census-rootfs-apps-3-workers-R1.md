# Review brief: census for branch rootfs-apps-3-workers, round 1 of 3

Repo carlos/platform, branch `rootfs-apps-3-workers`, commit b7953789ad94140dea4c07ed3642d416e4a0e72a, worktree /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3w.
Under review: the census card `docs/superpowers/notes/census-proposal-rootfs-apps-3-workers.md` (9 changed units, 20 new, 1 reads, 1 removed (rootfsProcessesHook); 4 envelopes re-pinned: internal/activator, internal/rollout, internal/rolloutwords, internal/status), its overlay `internal/provision/testdata/plan14-root-reads-rootfs-apps-3-workers.tsv`, the claims `docs/superpowers/notes/census-rootfs-apps-3-workers-claims.md` (written by the gate agent from W's diff; check it), and the card's hand sections. Read them against the diff `origin/main...b7953789ad94140dea4c07ed3642d416e4a0e72a` (merge base cca7c9c3).
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules"; the rootfs spec §5.2.1, §5.4 and the Plan 3 Group W text on main. The branch is Plan 3 Group W (workers).

You are the independent census reviewer (the code was written by Claude models). You decide every class.

## What to check
1. For every unit and envelope: approve or reject per AGENTS.md. Reject if the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new unit's disposition is wrong for its reads; or if the diff cannot settle it.
2. The worker's launch: LaunchRootfsWorker, prepareWorker, writeRootfsWorkerLaunch, rootfsWorkerVars and the worker unit names/paths. The process must come from the staged manifest of the generation's build (never the live link or tenant config); the environment is rootfsLaunchEnv(composed vars) only; the memory limit is the generation's tier; worker names are validated (release.ValidWorkerName) before they reach any path or unit name; no internal/instancectl change.
3. The record-write census: confirm no record-write site changed (TestPlan9B8RecordWriteCensus passes with main's inventory).

## Severity
P1 blocks merge; P2 fixed without another round; P3 follow-up. A P1 states its failure scenario and evidence (file:line).

## Output
First a table with one row per unit and envelope: unit, class/disposition, verdict (APPROVE/REJECT), lines read. Then findings ranked P1, P2, P3. End with exactly one verdict: READY (every unit approved, no P1, no P2) / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
