# Review brief: process sizes spec (rev 5), the one review cycle Paul allowed

Repo carlos/platform, branch `process-formation-1743`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-process-formation-design.md`
(rev 5).
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
`docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`,
`docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`, AGENTS.md.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in §5: approach C (a memory cap per worker unit inside each
  copy; the slice is web plus capped workers; root validates the sum during
  an overlap; census card); #1717 split out; CLI/console setting only; owned
  fleets only.
- The sizes spec's rulings 11 (no new polling) and 12 (no live memory
  change).
- Revs 1-4 (approach A) and their three review rounds are history; do not
  review them. This is the single review cycle Paul allowed on rev 5
  (stopping rule 1, "a fourth round needs Paul's go": he gave it for one
  cycle). There is no further round: a P1 here goes to Paul.

## What to check

1. §6.4 root: does taking components and building every sum itself keep
   root's guarantees (`parseRequest`, `parseTierRequest`, `Fleet.GenAllowed`,
   `FleetMemoryBudget`, `handleParent`, `ValidParentLimit`, `slicePopulated`,
   `restoreParent`)? Any path where a slice, parent or unit limit could be a
   value root did not build from rows, or a worker-first start could set the
   slice to the worker's cap?
2. §6.4/§6.5 overlap: is "incumbent composite + successor web" always enough
   (the handover stops old workers before new ones start, per
   `handOverRootfsWorkers`), including hold swaps, config and restart
   attempts, a worker restarting during the overlap, and restore after a
   failed swap?
3. §6.5 persistence and the no-lowering rule for workers: do restart and
   agent-restart recovery use the same parts?
4. §6.2/§6.7: the field in the signed policy. Are the re-sign and write paths
   really typed round-trips that keep a known field; is the residual risk
   (an older serving console drops it; copies fall back to today's shape)
   stated correctly and visible in status?
5. §6.4 mixed versions on one box (agent and root at different releases):
   is a capability the right gate, and does the plain fallback hold?
6. §9/§2 goal 5: is the plain case really byte-identical?
7. §7: is the census scope right and complete?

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
- **NOT READY**: one or more P1s, listed. Also say whether the P1s share
  one cause, and whether refusing the case up front or cutting the feature
  would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
