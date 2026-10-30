# Review brief: Region HA P1b-2 plan (forwarding between boxes), round 2 of 3

Repo carlos/platform, branch `region-ha-p1b2-forwarding`, the commit that adds this brief (rev 2).
Under review: `docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md`.
Authorities: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§6, §4.3; rulings N-HA8, N-HA9), P1a and P1b-1
as merged on main, and the code on this branch. Do not review against unmerged branches.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- The slicing in the plan's "Scope" table (Paul, 2026-10-29: pick up region HA, small slices). Report only mechanisms in this slice that
  fail, not the absence of deferred pieces, unless a deferred piece makes this slice unsafe.
- N-HA9 and the lease rules from P1a/P1b-1 are unchanged by this slice.

## What to check

1. **Single writer and loops.** Can forwarding ever cause a second wake, a wake on a box that should not wake, or a forwarding loop?
   Check the activator's decision order against `Service.serve`/`begin` (`internal/activator/activator.go` ~5943-6070), the edge's one-hop
   rule (`internal/edge/homemap.go:58-63`, `edge.go:3375-3402`) and how a verified hop reaches the activator.
2. **The view test.** Is `boxInView` sound given how `homeMap` folds files (`homemap.go:440-530`, `:783-800`) and the writer's
   `generation` (`internal/edgesfile/snapshot.go:86`)? Can a box out of region, stale, or self be chosen?
3. **The forward.** Does sharing `backhaulTo`'s sign/admit/proxy path (`edge.go:3398-3445`, `:3589-3636`) with a 2 s connect timeout,
   a 503 `Retry-After: 10` on connect failure, and a `ModifyResponse` reading `X-Carlos-Holder` work without changing `backhaulTo`'s own
   behaviour? WebSocket upgrades through it?
4. **The holder cache.** Are its set/drop rules enough to stop a stale entry from black-holing a host? Is its bound and TTL right?
5. **S3 budget.** Does a cache hit really skip the lock GET, and a miss cost at most today's one GET?
6. **Tests and the drill.** Do the named tests prove the claims? Is Task 5 runnable on dev (pool `hapair` on leo and sophie)?

## Round 2

Earlier round: `docs/superpowers/plans/CODEX-PLAN-REGION-HA-P1B2-R1.md` (NOT READY: 4 P1, 3 P2). The plan's "Round 1 dispositions"
table says how each was handled; r1.4 is answered by refusing regional names up front (no production region is HA). First give one line
per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved finding forward at its severity, then add new findings, in
particular any other edge path that runs once per request on BOTH boxes now that both serve the route (the class r1.1-r1.4 came from):
look for every observer, gate, guard, rate limit, cache, asset or analytics step between route lookup and the activator in
`internal/edge/edge.go` ServeHTTP and say whether a forwarded request double-runs it harmfully.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, problem, evidence (file:line), failure scenario, fix and fault family. End with exactly one
verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files, spawn subagents of your own, or run full suites.
