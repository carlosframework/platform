# Review brief for #1935, round 4 (Paul approved on 14 December)

Review the tip of `backup-freshness-check` on carlos/platform against the
merge base with Amadan main. Record the full tip supplied by the coordinator
in the verdict. The two
earlier #290 designs concerned detection and have no implementation here.

Use the merged durability design §5.2, member backups design §5 and plain
backup design §4 under docs/superpowers/specs. Read the actual call sites.
Do not review against unmerged branches. If this work needs one, report a
P1 and stop.

## Fixed scope

Paul requested an independent Astra 6.3 reviewer for this branch through
the coordinator on 2026-12-13, overriding the usual reviewer family.
The census still needs an independent verdict for every change.

The coordinator narrowed the task to reporting unknown freshness in both
nightly journals. Unknown alone must leave the unit successful and must
not page. Detecting stalled replication behind a permission boundary needs
a separate ruling. No new reader, access grant or replication change.

## Round 1

Independent Astra at 1747bda750d4fc804d77df00c9ee700d6591ec4a found
one P1 and approved the census for that tip. The invariant is that a
journal result must never imply more than a change-counter comparison.
A different one-insert source and a copy truncated to 28 bytes both
elicited success and a claim of currency. Round 2 closed this finding.

The coordinator ruled that a valid rollback-journal source with a counter
no higher than the restored counter must be reported as not behind.
Do not collapse that case into unknown. Neither identity nor latest writes
can be proved. Reject malformed or incomplete header evidence and keep
inconclusive WAL comparisons unknown. No extra path or sidecar access.
The counter and mode now come from the full fixed header with a size
check on the already open descriptor.

## Round 2

At 18be79ae51d2adec3e56721f2a98a849b51fe1a8 independent Astra approved
read scope and found one new P1. The invariant is that inconclusive
freshness evidence must never invalidate a successful restore. The strict
header reader affected offline landing, generation verification and the
agent drill. Byte 72 set to one passed integrity but generated repeated
storage_unavailable verdicts. There was also a caveat about the source
mtime coming from a different open. First give dispositions on these,
then any new findings. Check the regenerated census independently.
## Round 3

At ebb7ee26c26a5b2dfc2d333524089c0b9facb376 independent Astra closed
the previous P1 and approved census scope. One new P1 remained. A missing
expected live source could go unnoticed if the restored counter was
unavailable. Paul authorised this fourth round and one shared rule.
Check that expected source absence still fails in both drills, a
non-holder never reads the source, and unavailable evidence otherwise
remains unknown. Both new guards failed on the preceding code.
No further round without Paul.

## What to check

1. A clean restore with unknown freshness gets a distinct row and count,
   even alongside failures. Check permission denial, WAL, recent writes and
   the lease guard. A missing source and a proved stale copy still fail.
2. Check both exit paths, saved verdicts, alerts, plain-copy outcomes and
   request counts. The existing published pass measures restore integrity.
3. Read the census proposal in docs/superpowers/notes and the whole diff.
   Give a verdict for each unit and envelope with file and line evidence.
   Apply AGENTS.md census rejection criteria, including changed root inputs,
   weakened checks, invalid dispositions and any unresolved uncertainty.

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
