# Sleeping database comparisons, round 1 of 3

Review carlos/platform branch sleeping-backup-image at the coordinator's
supplied tip. State the full reviewed commit in the verdict. The branch
starts on #1935. Review against Amadan main once that prerequisite lands.
Do not authorise a merge against an unmerged dependency.

Paul chose the nonroot approach on 14 December. No new privileged reader,
permissions, instance wake, writes beside the live file or extra storage
requests. The root helper is dropped. This is the first review of this
implementation. Earlier #290 reviews rejected two position-based monitors.
The journal prerequisite #1935 has its own round history in its brief.
Neither an equal TXID nor an absent lease proves a local image match.

Use the merged durability and member-backup designs and actual code.
Check the following invariants.

1. Only a fixed non-HA local home, with canonical path, matching route
   and record lifetime, move and staging checks and explicit absent lease,
   may produce a sleeping image decision. Check wake and replacement races.
2. Check committed extent, WAL and index validation, transaction tails,
   lock-byte normalisation, descriptor and memory bounds. Confirm the
   actual restored file can match and a stopped replica misses a real
   outside commit. The scratch lifetime must not change.
3. A stable mismatch outside grace fails through the existing stale
   path. Two eligible recent differences against the same frozen position
   on separate nights must also fail. An upload delay must not page.
   Verify exact request counts, refusal reasons and alert behaviour.
4. Review the census proposal and every changed envelope against the
   independent-review criteria in AGENTS.md. Give a disposition with
   file and line evidence for every unit and envelope.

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
