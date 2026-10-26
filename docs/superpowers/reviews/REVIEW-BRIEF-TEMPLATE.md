# Review brief template

Copy everything below the line into `CODEX-REVIEW-BRIEF-<topic>.md` beside
the document under review (`-R<n>` for later rounds), fill in the angle
brackets, commit it, and name that commit in the reviewer's prompt. The
stopping rules in AGENTS.md set the budget; this brief is how the
reviewer learns it. Delete sections that don't apply, never the
severity, verdict or last paragraph.

---

# Review brief: <spec, plan, task or branch>, round <n> of 3

Repo carlos/platform, branch `<branch>`, commit <full sha>.
Under review: `<path>`, or the diff `<base>..<tip>`.
Authorities: <specs and plans MERGED on main, by path>. Do not review
against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings <list, with where they are recorded>. Report only
  mechanisms that fail to honour them.
- Findings declined in earlier rounds, with reasons in `<file>`. Raise one
  again only with new evidence.

## What to check

1. <specific, numbered: the risks this document actually carries>

## Round <n> (delete in round 1)

Earlier rounds: <list each round's findings file>. The round number
counts every earlier review of this design or change, under any file
name or reviewer.

First give one line per P1 and P2 from round <n-1> (`<findings file>`):
resolved, partly, or not. Carry every unresolved or partly resolved
finding forward at its current severity, then add new findings. The
verdict covers everything outstanding, earlier rounds included.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
