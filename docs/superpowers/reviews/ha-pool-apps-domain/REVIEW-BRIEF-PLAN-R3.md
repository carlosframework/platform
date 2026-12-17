# Review brief: #1091 option B plan (HA pool members carry the apps domain), round 3 of 3

Repo carlos/platform, branch `ha-pool-apps-domain`, the commit that adds this brief (HEAD of the branch; `git log -1`).
Under review: `docs/superpowers/plans/2026-12-11-ha-pool-apps-domain-1091.md`.
Authorities: `docs/superpowers/specs/2026-11-11-g6-pool-path-design.md`, `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, `docs/region-ha-runbook.md`, all on main. The problem statement and the 2026-11-15 audit are in the plan's "What changed since the 11-15 audit" section; the original discussion is not in the repo, so treat the plan's summary of it as the request.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Option B is chosen (8a3d302, 2026-11-15; Paul's go 2026-12-11): group members get PLATFORM_APPS_DOMAIN through the SSM parameter path, rather than the console refusing allowlisted accounts.
- No new bucket polling on members (coordinator's requirement). Report a mechanism in the plan that adds a bucket request; do not propose ones that add them.
- The round-2 scope cut (discussion #1893, 8a3d302): members never arm the domains loop and never stamp DNS; custom domains on HA apps homed on members stay unsupported (a follow-up); the rollout is refused up front per AWS region and does not trim CARLOS_WILDCARD_DOMAINS. Do not propose member DNS stamping or a trim in this plan.

## What to check

1. D1/Task 1: adding PLATFORM_APPS_DOMAIN to hostenv.Optional and SharedKeys. Does it select any box authority the Optional doc says must stay out? Is the validation right and applied at every door (Assemble, AssembleGroup, Seed, the maintenance path)? Does anything else read Optional/SharedKeys (seed from a fixed box, `carlos system host-env` CLI, moves' envreport) and change behaviour?
2. D2/Task 2: the member edge set from /etc/carlos/group-ingress.json (hairpin.Load). Is it right that every name a member homes should resolve to its region's ingress addresses? Is the file readable by the agent process at domainsLoop arm time, on every member, including after a reboot or an in-place maintenance? Does the stand-down on an empty set hold? Does anything else consume cfg.EdgeIPs or envIPs on a member (stampwatch.go edgeIPsFor, the early stamper, repairPlatformAliases, Reconcile) in a way the plan misses?
3. D3/Task 3: does the issuer really learn member-only HA hosts through the home map with the platform-class mark? Check the edges-file publisher for group members and pool/HA routes (internal/host/edgesfile.go), homeMap.Hosts/parentInput, deploymentHosts, and parentsFor/names.
4. D4: a member's alias pass with the apps domain now writes derived account-subdomain rows for local HA routes and also fills AliasIngress for the same names. Any conflict, double publication, or a name served by the wrong box? Any edges-file consequence on other boxes (DeploymentRoutes, AliasIngress `deployment[name]`)?
5. D5: the bucket request table. Find any reader the apps domain switches on for a member that makes a bucket request (grep PLATFORM_APPS_DOMAIN across internal/edge and internal/host, and anything gated on it indirectly: pending page, cookie scope, configbeforewake's #344 guard, certsync, aliaspass).
6. Anything else the apps domain switches on for a member that the plan misses and that would break serving, cookies, config sync or moves.
7. Rollout order (D6) and the dev witness: can any step break a running member or the fixed boxes?
8. Tests: will each named test exercise the behaviour it claims (positive controls, seams that exist)?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.

## Round 3 (the last)

Earlier rounds: round 1 at 7553a46f (`ASTRA-PLAN-R1.md`, `FABLE-PLAN-R1.md`), round 2 at a1748948 (`ASTRA-PLAN-R2.md`, `FABLE-PLAN-R2.md`), all in this directory. The plan's "Review history" records the cut and each disposition. Task 1 is already built at d7880d11 (review its diff against the plan's Task 1 too).

First give one line per P1 and P2 from BOTH round-2 files: resolved (including "removed by the cut"), partly, or not. Carry anything unresolved forward, then add new findings on rev 3: Task 2 (the gate), Task 2b, Task 3's serving tests, D5, D6 and the witness. A NOT READY must also say whether the P1s share one cause, and whether refusing the case up front or cutting would remove them.
