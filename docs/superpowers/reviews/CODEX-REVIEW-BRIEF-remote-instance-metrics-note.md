# Review brief: remote instance metrics design note, round 2 of 3

Repo carlos/platform, branch `remote-instance-metrics`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/notes/remote-instance-metrics.md`.
Authorities: the code on main at the branch's base (origin/main 56345380),
and `docs/superpowers/notes/console-remote-instances.md` on main (the
history of the cut this note reverses). Do not review against unmerged
branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the note, then the code it names, and
check every claim against that code. This is a short design note for a
bounded change, not a spec: review the mechanism and its claims, not prose.

## Fixed: do not re-argue

- Paul's rulings for this work (task brief, 2026-10-26): the boxes tag every
  metrics sample with the instance's identity and the console accepts a
  sample on a remote row only when the tag matches the record it shows;
  untagged samples from old boxes are never shown remotely; local rows
  keep today's behaviour; no new per-box polling (ride the existing
  metrics sweep). Report only mechanisms that fail to honour these.
- Remote CPU and memory were cut on main because six rounds of time and
  box bounds on a hostname join leaked. The note does not bring any of
  those bounds back except the record's `created_at` lower bound.

## What to check

Fault family for this review: **tenant identity of samples** (whose
process a sample measured, and whether the console can show it to the
wrong account). Name it beside every finding in that family.

1. The identity choice (account and app, not the incarnation). Check the
   note's claims about `provision.Record`, `registry.Route.Incarnation`,
   `installRowLifetime` / `ownsRowLifetime`, and how a hostname changes
   tenant on a box. Is there a path where a hostname changes tenant on a
   box without the row's account or app changing?
2. The box invariant: "in this agent's life, the host's cgroup has only
   ever held tenant T". Check the sources the note lists against
   `internal/activator` (every insertion into `entries`,
   `wakeRouteChanged`, `Shutdown`), `internal/cgroup` (`Setup`,
   `sweepStale`, `freshen`, `SetupRetaining`) and
   `internal/host/metrics_loop.go`. Is there a spawner into a host's exec
   cgroup that is not an activator entry, a way for a second tenant's
   process or charge to reach the cgroup without the host being marked
   mixed, or a reading (CPU delta, memory) that still mixes tenants?
3. The two reads around the cgroup read, the entry number and
   `CarryTags`. Can a wake, stop or re-tenant during or between ticks
   still produce a tag naming the wrong tenant?
4. The console filter: latest sample's tag, per-sample graph filter,
   `created_at` bound, freshest box. Can any remote row, page,
   `carlos instances list` answer or Overview number show a sample not
   tagged with the record's account and app? Check every caller of
   `ownerAppMetricsFrom` and `appResourceMetrics`.
5. Mixed fleet and wire shape: additive `owner` on `metrics.UnitSample`;
   everything that parses raw chunks or rollups.
6. Request budget: is any new request added?

## Round 2

Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-FINDINGS-remote-instance-metrics-note-r1.md`
(one P1, fault family tenant identity of samples). The round number
counts every earlier review of this design or change, under any file
name or reviewer.

First give one line per P1 and P2 from round 1: resolved, partly, or
not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

Round 2 changed the box rule from per-process checks to the cgroup's
history: a host is vouched only if every activator entry this agent made
for it named one tenant (`putEntryLocked`, `Tenancies`), plus
`CarryTags` for the previous tick. The branch now carries the box-side
code for this (`internal/metrics/owner.go`, `internal/activator/tenancies.go`,
`internal/host/metrics_owner.go`, `internal/cgroup` `Leftover`) with its
tests; check the note's claims against it. The console side is not built
yet: review it as described in the note.

AGENTS.md stopping rule 2 applies: a P1 in the same fault family this
round stops the design and goes to Paul with options, so report one only
with a concrete failure scenario and evidence.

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
