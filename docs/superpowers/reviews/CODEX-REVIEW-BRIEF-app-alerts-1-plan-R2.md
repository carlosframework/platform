# Review brief: app alerts slice 1 plan (Copy unhealthy), round 2 of 3

Repo carlos/platform, branch `app-alerts-1790`, the commit that adds this brief.
Under review: `docs/superpowers/plans/2026-12-07-app-alerts-1-copy-unhealthy.md`.
Authorities: the spec it implements, `docs/superpowers/specs/2026-12-07-app-alerts-addendum.md`
rev 4 (§3, §5, §7 slice 1, §9, §10, rulings in §11), and the merged parent spec
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`; the code on
this branch (main 345d85ade plus docs). Do not review against unmerged branches.

You are an independent reviewer. Read the plan and the spec, then the code each task
names, and check every claim and interface against that code.

## Fixed: do not re-argue

- The spec is settled for slice 1 (rev 4). Rulings R3-1 to R3-4 (§11) are fixed:
  judge a copy only while exactly one fresh root heartbeat reports it; thresholds on
  a monotonic duration from the hub; one incident per box; an unsynced or stopping
  prober's table is incomplete. Report only where the plan fails to implement the
  spec, or where the spec's mechanism cannot be built as the plan says.
- Slice 1b (Errors) and later slices are out of scope here.

## What to check

1. Does each task's Interfaces block match the code it modifies (names, signatures,
   call sites, locks)? Would an implementer who sees only one task build the right
   thing?
2. Task 1: is `noteRunning` called at every place a sample's State changes? Is the
   "synced and not stopping" completeness right against the edge's Reload,
   `syncReplicaProbes` and shutdown order (`internal/edge/edge.go`, `internal/host/agent.go`)?
3. Task 2: the heartbeat tiers in `WriteBox` (`internal/status/snapshot.go`); any other
   writer of `status/boxes/` or of fleet box heartbeats that bypasses it?
4. Task 4: do `copySignal`'s rules and the simulation's assertions implement spec §3.3
   exactly? Is the simulation's ground truth strong enough to catch a wrong rule?
5. Task 5: engine wiring (`alertsignals.go`, `alertengine_pass.go`, `alertengine.go`,
   `alertstore.go`, `alertnotify.go` drain): per-box incidents with per-app members
   and per-member settings at signal, queue and send; the administrative gone past
   the flap hold; `keepMissing`; listings committed in the step's transaction;
   the request budget test.
6. Task 6: page and routes (operator gates in order, CSRF), the notes C17, C20, C21.
7. Census (Task 7): is every root-binary change covered?
8. Missing tasks: anything the spec's slice 1 requires that no task builds.

## Round 2

Round 1 on 8e21cd88f: `docs/superpowers/reviews/CODEX-FINDINGS-app-alerts-1-plan-R1.md`
(Astra, NOT READY, 9 P1) and `FABLE-FINDINGS-app-alerts-1-plan-R1.md` (Fable, NOT
READY, 1 P1). First give one line per round-1 P1 and P2 from both files: resolved,
partly or not. Carry every unresolved finding forward at its severity, then add new
findings, each with its fault family, and say when one repeats a round-1 family
(stopping rule 2). The copy review now has a page preview built on a real render of
/fleet/alerts (Task 0); the string ids in it are the keys the plan uses.

## Severity

- **P1**: the plan would not work, would not compile, a test it names cannot pass,
  or it is unsafe. Blocks building.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1
to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and its fault family. End with exactly
one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full
test suites.
