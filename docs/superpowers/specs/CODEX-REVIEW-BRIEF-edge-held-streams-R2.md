# Review brief: edge-held event streams design, round 2 of 3

Repo carlos/platform, branch `edge-held-streams-432`, commit: the tip of
that branch when you start (`git rev-parse HEAD`; name it in your output).
Under review: `docs/superpowers/specs/2026-10-28-edge-held-streams-design.md`.
Authorities: the code on this branch (it is `main` plus this spec), chiefly
`internal/activator/activator.go` (`serve`, `BeginSidecarRequest`, `begin`,
`beginStopLocked`, the idle sweep), `internal/edge/edge.go` (`Reload`'s
`hibernating` upstream flag, `ServeHTTP`, the backhaul hop),
`internal/edge/ratelimit.go` (`slotWriter`), `internal/edge/compress.go`,
and the zero-downtime deploy specs under `docs/superpowers/specs/`.
The request is amadan discussion carlos/platform #432 and its post 835; the
spec's §1-§2 restate it. Do not review against unmerged branches; if this
work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code. Read it also as the
engineer who must write the implementation plan from it alone: report the
places where you would have to guess and a wrong guess would matter.

## Fixed: do not re-argue

- Paul's ruling (#432): the edge holds the stream; the browser does not
  retry on its own. Report only mechanisms that fail to honour it.
- Paul's ruling (2026-10-28): the opt-in is the URL marker `carlos_hold=1`
  (spec §3.1), not a list of paths in app config.
- Post 835: an opted-in stream is activity-invisible and non-waking in every
  outcome; no proxied fallback when a cap is reached.

## What to check

1. G1/G2: is there any path (first leg, reopen, over-cap, error, swap,
   reload, hop, tunnel) where an opted-in stream reaches `begin`, earns
   in-flight or `lastActive`, or causes a wake?
2. G4: can a held downstream sit with no upstream while the host is awake
   for longer than one tick? Check the register-then-check order, the hook
   (`Awake`/`Stopping`) and where those transitions really happen in the
   activator, including waking-then-failed, generation swaps, fences,
   probes and shutdown.
3. Stopping: does closing upstream legs on `Stopping` interact badly with
   the stop path, the SIGTERM drain, `actStopTimeout`, or the sidecar
   rules? Is `beginStopLocked` the only path to a stop that ends a
   process's streams?
4. Zero-downtime overlap swaps: does §3.5's reload rule match how the edge
   actually picks a generation's upstream (`genManaged`, `e.gens`)? Would a
   drain wait on a held leg?
5. Edge placement (§3.8): is the proposed position in `Edge.ServeHTTP` real
   (gate, rate limit, analytics, usage meter, cache, activator call), and
   does the writer it gets support Flush there?
6. The hop and tunnel (§3.4): does a forwarding edge pass the marker and
   the stream through untouched, and do any of its timeouts cut a quiet
   stream before a 25 s heartbeat?
7. SSE framing (§3.3): is per-event relay with `id:` tracking correct
   against the SSE spec, and does the over-cap `retry:` answer actually make
   a native `EventSource` reconnect?
8. Anything an outsider can do with the marker that the spec does not
   bound.

## Round 2

Earlier rounds: round 1, `docs/superpowers/specs/CODEX-FINDINGS-edge-held-streams.md`
(NOT READY: P1-1..P1-4, P2-1..P2-6). Rev 2 marks where each landed.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, round 1 included. Check especially that rev 2's new
mechanisms are real against the code: `cancelHeldLegsLocked` at every
process-stop and generation-retire site (§3.2), running each leg through
`up.proxy` into an internal writer (§3.3a), and the §3.8 position.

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

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family).
Then a short list headed "Builder questions": decisions the spec leaves
open that a planner could not settle alone, most important first. End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
