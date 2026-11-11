# Review brief: linked deployments slice 1 plan, round 3 of 3

Repo carlos/platform, branch `design-linked-deployments`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md`.
Authorities: the spec `docs/superpowers/specs/2026-11-10-linked-deployments-design.md` rev 3 on this branch (approved by Paul 2026-11-10; it travels with this plan), and the code on main at this branch's base. Specs merged on main for the pieces it reuses: `docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md`, `docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md`.

You are an independent reviewer. Read the plan and the spec, then the code the plan names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec: a peer link, not a fleet; anyone with the link can use a published app (no access control); no fallback to a Carloku standby; data stays at home; Carloku shows only that the link exists, whether it is reachable and what it serves, plus Unlink.
- The spec's designer calls (§6.0 linked app rows, §6.2 channel naming and forward rows placed `link/<id>`, §6.3 enforce by published app, §6.6 no caching for linked dynamic apps, §6.8 hub-only serving accepted, one box per link). Report only mechanisms that fail to honour them.

## What to check

1. **Anti-goal 1 (Carloku reaches only published apps).** Does Task 8's `ServeLinked` plus `linkHandler` really reach nothing but published apps' upstreams? Name any edge surface the plan's `ServeLinked` would still expose, and any way the hub or a client can steer the home side to an unpublished host.
2. **Link credential containment.** Can a link token pass any existing gate: store door, `fleetIdentityOK` callers, `/register` under a fleet name, `cliGateRefused`, `serviceBinding`, person-only doors? Is Task 4's route walk test able to catch a new route added later?
3. **Forward-row reuse.** Every consumer of `IsForward()` / `FleetPlacement()` (grep `internal/provision`, `internal/domains`, `internal/edge`, `internal/activator`, `internal/dbreads`): does any of them mishandle a forward row whose Region is `link/<id>` (delete it, mint for it, treat it as local, crash)? Task 2 covers retirement and domains; find what it misses.
4. **Revocation.** Rotate and unlink with a live tunnel: does the plan's `SetDynamicAuth` change plus `PutLinkChannel`/`RevokeLinkChannel` close the channel and refuse redial? Any window where the old token still serves?
5. **Interfaces.** Do names, signatures and types agree across tasks (registry methods used by console, edge and host; `consoleRegistry` and `remote_dispatch.go` additions; `FleetServeEligible`'s new signature at all call sites)?
6. **Feasibility.** Anything that would not compile or work as described, or a step an implementer could not carry out from the plan plus the code.

## Round 3 (the last)

Earlier rounds: round 1 `docs/superpowers/reviews/linked-deployments-slice1-plan-R1.md` (both NOT READY); round 2 `docs/superpowers/reviews/linked-deployments-slice1-plan-R2.md` (Astra NOT READY, Fable READY AFTER FIXES). Three round-2 P1s recurred in round-1 fault families; Paul ruled on 2026-11-10 (amadan discussion 812) and rev 3 implements his three choices. Treat them as fixed design, under "Fixed" above:

- one writer for link channel state (`syncLinkChannel`, generations, revoked is terminal);
- linked requests run the normal edge pipeline with a pinned upstream, and the app sees the public Host;
- unpublish at home replaces the whole link connection.

Report only mechanisms that fail to honour them, not the choices themselves.

First give one line per P1 and P2 from round 2 (both reviewers' lists): resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding. In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). Keep it under 1500 words. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
