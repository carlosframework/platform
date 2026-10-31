# Review brief: #471 WebSockets through the fleet tunnel, whole branch and census, round 1 of 3

Repo carlos/platform, branch `design-tunnel-websockets-471`, commit d21e40f19d7f691d61ee674f26bdd360b0e65160.
Under review: the diff `c24e7a04..d21e40f1` (main has not moved since c24e7a04), plus the census proposal
`docs/superpowers/notes/census-proposal-tunnel-websockets.md` and overlay
`internal/provision/testdata/plan14-root-reads-tunnel-websockets.tsv` (seal 949bc734…).
Authorities: the spec `docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md` (rev 4, approved by Paul 2026-10-30, amended in-branch with recorded rulings), the plan `docs/superpowers/plans/2026-10-30-tunnel-websockets.md`, and the fleet public routes spec merged on main (65fd8060). The build ledger `.superpowers/sdd/2026-10-30-tunnel-websockets/progress.md` holds every ruling.

You are an independent reviewer. Read the spec, then the code it names, and check every claim against that code. Every task was reviewed on its own already; this review is for what only shows across the whole branch.

## Fixed: do not re-argue

- Paul's approval of spec rev 4 (option B: the upgrade travels in one HTTP/2 tunnel stream; cap 128 per box; no idle timeout; no WebSocket byte metering; no release floor or switch).
- Controller rulings in progress.md. Report only mechanisms that fail to honour them:
  - the registration re-check under TunnelHub.mu
  - a login passes through only when `next` resolves to the ungated ArmTunnel front row itself
  - the login body read deadline
  - the §4.8(c) bound covers process-held bytes, with kernel queues excluded
  - Task 8's arm64 check moves to Task 10
- The copy TWS-C01..C03 is approved byte for byte.

## What to check

1. The trust rule. The Carlos-Tunnel-Upgrade marker reaches a box only with an admission: right host, right path, tenancy with Arm != ArmNone, a capability the box advertised, and a reservation. Can any path (fleetProxy, tunnelProxy, a forward row, a hand tunnel row, the static t1 client, a stale or missing admission context, a hub without EnableTunnels) send an upgrade without one, or let a box treat an ordinary request as an upgrade?
2. The reservation's terminal paths. Every reserved slot is released exactly once on: refusal, transport error, malformed 101, ordinary non-101 answer, success then close, request-context cancellation (the backstop), hijack unsupported, sweep, CloseAccountUpgrades, tunnel loss and hub restart. Can the count leak upward and 503 a box permanently, or go negative?
3. reloadMu and the sweep. Every Reload serialises publication, sweep and fingerprint recording. A socket's recorded tenancy (account, app, fleet, box channel) closes within the stated bound when the route stops being served for it, including owner change, a move to another fleet, app removal and box detach. Is there any Reload or route-publishing path that bypasses reloadMu? Does the sweep take locks in an order that can deadlock with admission, SetDynamicAuth or the TunnelHub lock?
4. The limits invariant. With the maximum admitted upgrades stalled, plain requests to the same box still get stream slots and connection credit (spec §4.8). Check the production SETTINGS and initial WINDOW_UPDATE values in code, not only the test.
5. The login pass-through (edge.go loginPassesThrough and the ServeHTTP login branch). The body read happens before rate admission: is it bounded in size and time? Is the body restored byte for byte? Can a password reach a box other than the one whose gate rendered the form? Does every other row type behave exactly as on main?
6. Compatibility. An old box (no Carlos-Tunnel-Caps upgrade/1) or an old hub gets the same 502 as on main, and nothing else changes for plain traffic. The box shim refuses a marker it did not expect.
7. Startup ordering (Task 9's concern). New's startup Reload runs before enableTunnelsFromEnv in production. Does a hub log a spurious refusal per forward row at every start, or worse, briefly refuse or misroute forward rows until the next Reload? Say which, with evidence.
8. Census. For each unit on the card and each re-pinned envelope (internal/apperr, internal/edge, internal/tunnelclient), APPROVE or REJECT with evidence. Earlier per-task census verdicts are in the task review files under .superpowers/sdd/2026-10-30-tunnel-websockets/.
9. Cross-compile: anything linux-only (ioctls such as SIOCOUTQNSD) behind a linux build tag with a non-linux stub where non-test code needs it. CI builds darwin and windows.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
