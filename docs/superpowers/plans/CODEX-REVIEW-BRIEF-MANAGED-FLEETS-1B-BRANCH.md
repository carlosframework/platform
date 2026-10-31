# Review brief: managed fleets 1b branch, round 1 of 3

Repo carlos/platform, branch `managed-fleets-1b`, tip: the commit that adds this brief.
Under review: the diff `c24e7a04b1..HEAD` (merge base with origin/main), code and tests; docs/superpowers files are context.
Authorities (approved by Paul): spec `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` §4 "1b addendum" rules 1-11; plan `docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md` rev 4 (after three plan-review rounds; Paul ruled to skip a fourth). Build rulings and deferred minors: `docs/superpowers/notes/managed-fleets-1b-ledger.md`. Per-task Astra reviews passed for Tasks 1-7 (and 6a/6b).

You are an independent reviewer. Read the diff, then the code it reaches, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec: assignment time + marker (rule 6), gate and alert (rule 8: the accepted risk is a below-floor box added after labelling serving its own stale copy until an operator acts), two-step drain with drainDone as the only detach gate (rule 5), the start rule (rule 6), sidecars and HA and unmanaged processes out of the move machinery (rules 10, 11 and the build ruling on HA).
- Build rulings in the ledger note. Raise one only with a concrete failure scenario.

## What to check

1. The two central invariants, end to end across tasks: (a) a fleet instance never boots stale or empty data it should not (startAllowed, set-aside, marker, moved flag); (b) a box is never detached before drainDone holds (heartbeat composed 2 minutes after draining_since, no routes, LeasesHeld 0, ReplicationFailures 0, at-floor release), with both doors under the fleet lock.
2. One writer: labels, ownsRecord in every reconcile path, authoritative forward rows with no edge fallback, the relabel worker's conditional writes (FleetBoxExpect, ErrFleetBoxImportInFlight before ErrMoveConflict).
3. Mixed versions and the gate: loadDeploymentBoxesComplete, missing heartbeats, incomplete listings, LABELS PAUSED/unknown.
4. Request budget: the inventory cache and lifetime slot reads; no new per-box bucket polling.
5. The merge of origin/main c24e7a04 into the branch (commit c822ac47): forward-row behaviour of 1a's follow-ups and the branch's label rule both hold.
6. Plan Review Focus (verbatim below).
7. Census approval: the card `docs/superpowers/notes/census-proposal-managed-fleets-1b.md`. Give a verdict per unit and per re-pinned envelope using the card's own review question. The record-write census entries for Task 6b's console units too.
8. Triage the deferred minors in the ledger note: say which, if any, must be fixed before merge.

## Review Focus

1. **A box partitioned from the console but still renewing its lease** while its records move. Expect: the destination waits out the lease; the source drops the rows when it next reads the record; no writes are lost (the source's copy is set aside on any later return). Task 7.
2. **First labelling of a running fleet.** Expect: every record is labelled to the box already serving it; nothing moves; each box sets its copy aside once and restores the same data. Tasks 4, 6, 7.
3. **A rollback of one box below the floor after labelling.** Expect: relabelling pauses with an alert; nothing else changes. Task 6.
4. **Drain with one record that has nowhere to go.** Expect: the drain refuses up front, naming the app, and relabels nothing. Task 6.
5. **A placement change racing a relabel.** Expect: the relabel loses (`ErrFleetBoxMoved`) and the record stays unlabelled in its new fleet. Tasks 1 and 6.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the file, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). Then census verdicts, one line per unit and envelope. Then the minors triage. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites; targeted `go test -run` is fine if your sandbox allows it.
