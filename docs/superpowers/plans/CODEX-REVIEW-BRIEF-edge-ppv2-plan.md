# Review brief: Edge PROXY protocol v2 implementation plan, round 1 of 1

Repo carlos/platform, branch `edge-ppv2`, the commit named in your prompt.
Under review: `docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md`.
Authority (MERGED on main): `docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md` (rev 5, approved).
Code at the branch's base on main.

You are an independent reviewer. Read the plan, the spec, then the code the plan names, and check every
interface, file:line and assumption against that code.

## Fixed: do not re-argue

- Everything the spec decides (one-way PPv2, the trust rule, the trust barrier as state, the activation
  guard, the alarm, the cutover order). Its §11-§15 record the decisions and three spec review rounds.
- Report only places where the plan fails to implement the spec, would not compile or work against the
  real code, or leaves an implementer a choice the spec forbids.

## What to check

1. Every file:line, function, type and seam the plan names exists and has the shape the plan assumes
   (systemapply.go stageCandidate/restoreFiles/guardRun, hadrain socket and drain-call plumbing,
   memwatch/group_metrics, hostenv validators, edge Serve listener block, hairpinConnContext,
   publicServers, lbHealthAnswer, versionCommand).
2. Task 2's parse-state contract: lazy resolution on the serving goroutine, Close never waiting, the
   barrier check at resolution, CloseTrusted covering pending conns. Do the two mandatory race tests
   really test the races spec §15 names?
3. Task 4: does the handler gate run before every other handler on both servers, including ACME and the
   demo redirect on :80? Does wrapping order preserve hairpin? Is the barrier file read before bind?
4. Task 5: is the metric published on group members as well as fixed boxes with the dimensions the alarm
   uses, and does the IAM allow it for both? Is the drain socket reachable on every armed box?
5. Task 6: does the guard cover every way a binary becomes active on an armed box (apply, system-update
   adoption, install-channel at member boot, operator rollback)? Is "boot recovery proceeds" safe given
   spec §6.1's order?
6. Task 7: OpenTofu version support for cross-variable validation in this module; the data source filter;
   the group precondition expression against the provider's attribute types.
7. Task 8: can the scripts do what spec §6.3 and §6.4 require with the inputs named?
8. Task sizing and order: can each task's tests pass with only earlier tasks merged?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks the build.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the
failure scenario, a concrete fix and the invariant it breaks (its fault family). End with exactly one verdict:
READY, READY AFTER FIXES (no P1), or NOT READY (P1s listed).

This plan gets one review round (agent manager's instruction). Do not edit files. Do not spawn
Anthropic-model reviewers or subagents of your own. Do not run the full test suites. No AWS calls.
