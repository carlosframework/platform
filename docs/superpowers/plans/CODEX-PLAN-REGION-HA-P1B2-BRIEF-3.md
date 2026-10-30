# Review brief: Region HA P1b-2 plan (forwarding between boxes), round 3 of 3 (final)

Repo carlos/platform, branch `region-ha-p1b2-forwarding`, the commit that adds this brief (rev 3).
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

## Round 3 (final)

Earlier rounds: `CODEX-PLAN-REGION-HA-P1B2-R1.md` (NOT READY: 4 P1, 3 P2) and `CODEX-PLAN-REGION-HA-P1B2-R2.md` (NOT READY: 1 P1, 3 P2).
After round 2, stopping rule 2 applied to the accounting fault family and Paul ruled N-HA10 (in the plan): forward at the front, right
after route lookup and before every per-request step. N-HA10 is fixed: do not argue for the rev 2 design. Check that the front-door
placement really runs no per-request step on the forwarding box (walk `Edge.ServeHTTP` from the top to the insertion point and list
everything that has already run), and that nothing the holder needs is lost by forwarding that early.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved finding forward at its severity, then add
new findings. This is round 3: a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting
the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, problem, evidence (file:line), failure scenario, fix and fault family. End with exactly one
verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files, spawn subagents of your own, or run full suites.
