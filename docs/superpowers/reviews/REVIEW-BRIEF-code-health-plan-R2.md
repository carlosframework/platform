# Review brief: plan docs/superpowers/plans/2026-11-16-go-code-health.md, round 2 of 3

Repo carlos/platform, branch `code-health-plan` (tip named in the reviewer's prompt).
Under review: `docs/superpowers/plans/2026-11-16-go-code-health.md`.
Authorities: AGENTS.md on main ("Stopping rules", "The census", "Build &
test"). Context: amadan discussion #1123 (audit backlog, reports, and the
recheck table against c4b44c34).

You are an independent reviewer. This is a plan for keeping the Go code
healthy over time, not a feature. Check it against the code and the repo's
rules.

## What to check

1. The code-health ratchet (Part 2): is the design sound? A test-only
   package `internal/codehealth` parsing the tree with go/parser and
   comparing against `.amadan/code-health.tsv`; failing on increase and
   also on decrease (forcing the record down in the same branch). Will it
   be stable across parallel branches (merge conflicts in the record), fast
   enough for the gate, and outside the census as claimed? Are the chosen
   metrics measurable reliably, and do they track something that matters?
   Is any metric gameable in a way that makes code worse?
2. Batch ordering: is anything in batch 3 or 4 more urgent than batch 2?
   Does the census `moved` class really need to come first for the
   structural work?
3. The AGENTS.md rules: each enforceable as stated, and none contradicting
   existing AGENTS.md rules or the stopping rules?
4. The monthly pass and quarterly audit: realistic in cost, and do they
   respect the stopping rules (no review spirals) and the shared-machine
   CPU budget?
5. Anything missing that a strong Go team would hold the line on (for this
   codebase specifically), with evidence.
6. Factual claims (counts, commits, file:line) against main at c4b44c34.

## Round 2

Earlier rounds: round 1, Astra, `docs/superpowers/reviews/FINDINGS-code-health-plan-R1.md`
(NOT READY: one P1, six P2s, one P3). The plan is now rev 2.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything outstanding.

Rev 2 answers: the ratchet no longer fails on a decrease (so parallel
decreases merge cleanly), the record command only lowers, a separate CI
step refuses raised numbers or added sites against the merge base unless
the line carries a `# raised:` reason; "no new ones" rules are site
records (package, enclosing function, callee) with explicit MOVE transfers
that cannot increase an allowance; the database metric is type-based and
covers DB/Tx/Conn and interfaces with Context forms, in every package;
line metrics count code lines only; batch 3 now leads with console request
cancellation in place and the remaining production deadline gaps; `moved`
is a dependency only of root-graph relocations; the edge sleep branch is
marked census-touching; the growth figures are corrected and labelled as
grep estimates; the monthly pass reports and lowers records only through
a reviewed branch.

## Severity

- **P1**: unsafe, would not work, or contradicts a repo rule. Blocks.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

## Output

Findings ranked P1, P2, P3, each with the section, the problem, evidence
(file:line, verified), and a concrete fix. End with exactly one verdict:
READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run builds or tests.
