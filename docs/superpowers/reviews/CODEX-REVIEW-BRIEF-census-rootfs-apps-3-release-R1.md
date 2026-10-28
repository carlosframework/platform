# Review brief: census for branch rootfs-apps-3-release, round 1 of 3

Repo carlos/platform, branch `rootfs-apps-3-release`, commit 4ea4367e55d7774d43f899d635286e0e78a56e8f.
Under review: the census card `docs/superpowers/notes/census-proposal-rootfs-apps-3-release.md` (32 units: 10 body, 6 sites, 1 reads, 15 new; 4 envelopes; no record-write site changed), its overlay `internal/provision/testdata/plan14-root-reads-rootfs-apps-3-release.tsv`, the claims `docs/superpowers/notes/census-rootfs-apps-3-release-claims.md`, and the card's hand sections. Read them against the diff `origin/main...4ea4367e55d7774d43f899d635286e0e78a56e8f` (merge base ee066183) on the amadan.net remote.
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules"; the rootfs spec §5.2.1 and the Plan 3 Group R text on main. The branch is Plan 3 Group R (the release process).

You are the independent census reviewer (the code was written by Claude models). You decide every class.

## What to check
1. For every unit and envelope: approve or reject per AGENTS.md. Reject if the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new unit's disposition is wrong for its reads; or if the diff cannot settle it.
2. The release's launch: startRootfsCmd, StartRelease, ReleaseEnv, rootfsReleaseVars. The command must come from the staged manifest root resolved (the new image's), never tenant config; the environment is rootfsLaunchEnv(composed vars) only; the unit is the rootfs cmd template's in the instance's slice and tier. Data a box agent or tenant writes must never steer root.
3. The record-write census: confirm no record-write site changed (TestPlan9B8RecordWriteCensus passes with main's inventory).

## Severity
P1 blocks merge; P2 fixed without another round; P3 follow-up. A P1 states its failure scenario and evidence (file:line).

## Output
First a table with one row per unit and envelope: unit, class/disposition, verdict (APPROVE/REJECT), lines read. Then findings ranked P1, P2, P3. End with exactly one verdict: READY (every unit approved, no P1, no P2) / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
