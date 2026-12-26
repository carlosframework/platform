# Review brief: branch worker-limits-reach-running, round 1 of 3

Repo carlos/platform, branch `worker-limits-reach-running`, commit 369f3a3a8fc0ba2f1af71fe815114ebd2a46abfb.
Under review: the diff `a7661d5d95a1fd7f3937736b879b521eac2a2d99..369f3a3a8fc0ba2f1af71fe815114ebd2a46abfb`.

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code.

The claim: a running always-on sidecar kept the idle window and max_run its
entry copied when it was made, because a max_run recycle and a build respawn
both keep the entry. The sweep now updates them from the AlwaysOnWorkers rows
it already reads.

## What to check

1. Every read and write of actEntry.workerLimits is under a.mu, or happens
   before the entry is published. The wake path must not read it.
2. Whether a row can be applied to the wrong entry: a held probe or recovery
   entry, a fenced host, a stopping or respawning entry, an entry that turned
   from hibernating to always-on or back, a host whose kind changed.
3. The rows are read before a.mu is taken. Whether a stale row can undo a
   newer value for longer than one sweep.
4. A lowered ceiling recycles at the next sweep a child already past it.
   Whether many workers of one app being recycled in one sweep is any worse
   than what their own ceilings already did.
5. Whether AlwaysOnWorkers can return a row with zero ceilings for a worker
   whose manifest has them, which would remove its ceiling.
6. The tests fail without the change and do not race under -race.
7. The census: read
   `docs/superpowers/notes/census-proposal-worker-limits-reach-running.md`
   and AGENTS.md "Getting a change approved". Give APPROVE or REJECT for every
   unit and the re-pinned envelope, citing the lines you read.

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

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust
boundary it breaks (that is its fault family). Then the census verdicts. End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
