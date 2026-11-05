# Review brief: demo API site route plan, round 1 of 3

Repo carlos/platform, branch `demo-api-site-route`, worktree
`/home/paulca/amadan.net/carlos/platform/.claude/worktrees/demo-api-site-route`.
Under review: `docs/superpowers/plans/2026-11-05-demo-api-site-route.md`
(a plan, written by Astra). The commit is named in your prompt.
Authorities: `docs/superpowers/specs/2026-11-02-agent-start-demo-design.md`,
Plans 1, 2 and 4 under `docs/superpowers/plans/`, and
`docs/superpowers/notes/agent-start-demo-{1,2}-rulings.md`, all merged on main.
Plan 3 (`agent-start-demo-3`) is not merged. Do not review against it. The
plan uses it only as a future path inventory, with claim paths arriving in a
follow-up; that is the agreed shape, not a finding.

You are an independent reviewer. Read the document, then the code it names, and
check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling, 2026-11-05, #527: "put the demo API under carlosframework.com
  itself, so the site host serves /api/demo/* (a platform route/alias from the
  website host to the console's demo endpoints, done the platform way, not a
  workaround in the website) and the second host goes away."
- Requirements from the program controller: a general platform capability, not
  a special case for one site in core; configured as data or an operator
  setting; provider-neutral; off by default; only the anonymous demo and claim
  API forwarded, nothing authenticated or cookie-bearing; no cookies either way;
  X-Carlos-Client and Authorization bearer pass through; the real client IP,
  unspoofable, for per-IP limits; body and rate limits unchanged; status and
  Retry-After pass through; never cached.
- Plan 1 and 2 rulings in the notes above.

## What to check

1. **The IP chain.** Walk it in code for same-box and cross-box delivery, and
   for a source ingress with no console route. Is the plan's description of the
   hop, the XFF handling and the edge signature true at
   `internal/edge/edge.go`, `homemap.go`, `forwardproof.go` and
   `internal/console/authcli.go:1200`? Can a client, or a tenant process on a
   box, spoof attribution or get a chain signed? Does the proof gate in Task 1
   break a legitimate path (fixed boxes, keys not yet cached, a direct console
   request with the setting on, health checks)?
2. **The dispatch point.** Does a hook after `acceptHop` and scrubbing, before
   `lookupUpstreamPath`, actually run first on every ingress? What runs earlier
   in `ServeHTTP` (ACME, redirect to HTTPS, regional gate, demo host handling)
   that would intercept or mis-handle these requests? Does the console-host arm
   ("the configured console's allowlisted API requests") change direct console
   behaviour for people who use the console host, or when the alias is on?
3. **The destination.** Is `homes.ExactHome(consoleHost)` populated for the
   console's own host on an ingress in another region? Does `hopTo` take the
   hooks claimed? Does a console served by replicas, HA pools or more than one
   box still resolve? Is the local "exact console route" test real?
4. **Authority.** Does `domainHostPolicy` treat a configured host as described,
   and does that break the site's existing attach, publish or deploy flow (the
   site's ordinary static deploys must keep working for its owner)? Is the
   console setting enough, or can a tenant still reach the alias host by another
   path? Can a tenant make their own host the alias?
5. **Delivery.** Do `Environment=` drop-ins named `40-demo-api.conf` survive
   named-unit config delivery and rewrites as claimed? Does the plan mis-state
   `hostenv`? Do the units named exist under those names? Is the proof check
   of "edge restarts" honest about downtime (see AGENTS.md if relevant)?
6. **Bypassed layers.** The plan bypasses burst limits, request protection,
   password gates, usage metering and caches for these paths. Is an abuser better
   off through the alias than through the console host today? Is any
   layer missed, such as `Accept` negotiation, analytics or edge request logs that
   might record a token in a path or header? Could a job ID or token leak?
7. **Generality and scope.** Is this general enough to count as a platform
   capability? Is it over-built: can anything be cut (the plan is meant to be
   short, three tasks)? Is any test in the plan impossible to write as named, or
   any interface wrong (`hopTo`, `EnableStatic`, `ArmHomeMap`,
   `forwardha_export_test.go`, `console.NewServer`)?
8. **The agent contract.** Does Plan 4's amendment actually mean an agent never
   needs the console host for create, update, status and (after follow-up)
   claim? What else in a response or error sends an agent to the console host?
   Does `verifyStartOrigin` or the starter need anything else?
9. **Census and rollout.** Are the census expectation and the Switch-on steps
   right? Does anything need a roll order the plan misses, such as an edge with the
   setting on before the console has its reservation? The build controller does not
   release or touch boxes; the program controller does.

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
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
