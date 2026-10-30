# Review brief: rootfs-fleet-followups (process names in carlos logs, fleet HEALTH), round 1 of 3

Repo carlos/platform, branch `rootfs-fleet-followups`, review the diff `1fa2a99b..<this brief's parent>`.
Authorities on main: docs/superpowers/specs/2026-10-24-rootfs-apps-design.md, docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md (row RFS-4-C99: "carlos logs shows all three processes"), AGENTS.md (census, request budget, tenant isolation, production-wired witnesses, stopping rules).

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

## The changes
1. a19a0c42: rootfs app log lines carry Fields["process"] = web | release | <worker name> (applog.Sink.AppProcess via an optional processSink interface; the platform's value wins over the app's JSON key; stream stays `app`; binary instances unchanged).
2. 7545ef9a: `carlos instances list` HEALTH for fleet-placed records comes from the fleet box's rollout view via join.rollout(host, acct, app) (fleetHealth after instanceHealth in handleAPIInstanceList); Unavailable/Transient views stay unknown; "failed" on AttemptDown. The console's Running tab is deliberately NOT changed (its remote facts come only from cached platform box reports; fleet reports are an uncached per-request read).
3. b0d928c0: census proposal (card docs/superpowers/notes/census-proposal-rootfs-fleet-followups.md; record-write re-pin internal/provision/rootfs_fleet_followups_census_test.go).

## What to check
1. Tenant isolation for item 2: can a caller see HEALTH derived from another account's or app's fleet report, or from a box of a fleet its account does not own? (Task 9 / #155 tenant join rules; TestInstanceListWorkersStayInTheirTenant.)
2. Item 2's health words: do they mirror the platform-remote branch exactly (always-on vs hibernating, crashed web, held build still serving)? Any row that now shows a misleading word?
3. Item 1: can an app spoof another process's name, or inject a field that changes how the console or CLI filters or renders? Is every rootfs capture site covered (web generations including overlap swaps, workers including restarts, release including retries), and nothing else changed for binary instances?
4. Request budget: do either change add S3 requests per list or per pass?
5. Census: a verdict for every unit and envelope on the card and the re-pin, per AGENTS.md "Getting a change approved".
6. Tests: production-wired, and do the stated mutations pin the behaviour?

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

## Output
Findings ranked P1, P2, P3 with evidence (file:line), failure scenario, fix, invariant. Census verdicts. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
