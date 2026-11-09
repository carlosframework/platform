# Review brief: gVisor demos design note, round 4 (narrow, Paul's go)

Repo carlos/platform, branch `gvisor-demos`, commit e577d5dce7ab65c43dcf2154922040324b58da88.
Under review: the diff `77e2943c..e577d5dc` of
`docs/superpowers/specs/2026-11-08-gvisor-demos-design.md` (rev 4), and only
as far as it answers round 3. Authorities: the code on this branch.

Paul approved this fourth round on 2026-11-08 ("Round 4 as recommended"),
scoped to round 3's two P1 fixes and the diff since round 3. Stop rule: no
P1 ends the review; otherwise the author returns to Paul with a cut. Do not
reopen sections the diff does not touch, and do not re-argue Paul's
rulings A-D or the §4.1 sequencing.

## What to check

1. Round 3 P1-1 (activation baseline, §7 "Activation baseline"): with
   conditions (a) no open apply journal, (b) guard executor absent or
   aware, (c) installed recovery unit equal to this binary's copy, checked
   at every Ready, is there still a path by which an unaware binary runs
   instances, builds or probes on a box whose host.env says gvisor? Check
   the first roll, its in-process rollback, boot recovery (both branches),
   guard-exec, bootstrap, and a journal opened later by an aware binary.
2. Round 3 P1-2 (§7 unit identity, §6.1, §6.2): is reusing today's fenced
   `/stop` (legacystart.go) for both families, with the bundle removal
   inside the same fence and the gen role refused in gVisor mode, enough
   to exclude a delayed earlier start submitting after cleanup answered?
   Is the claim that the agent's original-unit uncertain cleanup already
   calls `/stop` true (backend_exec.go around 2818)?
3. Round 3 P2-3 and P2-4 as answered in the diff: one line each,
   resolved or not.

First give one line per round 3 finding: resolved, partly, or not.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing; fixed without another round.
- **P3**: polish; follow-up list.

A P1 states its failure scenario and evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with section, problem, evidence, failure
scenario, fix and fault family. End with exactly one verdict: READY,
READY AFTER FIXES (no P1), or NOT READY (P1s listed; say whether refusing
up front or cutting would remove them).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
