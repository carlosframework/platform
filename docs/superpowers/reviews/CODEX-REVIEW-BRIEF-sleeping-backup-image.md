# Sleeping database comparisons, round 4 authorised by Paul

Review carlos/platform branch sleeping-backup-image at the coordinator's
supplied tip. State the full reviewed commit in the verdict. Review
against Amadan main including #1935, landed as 0aecba152.
Do not authorise a merge against an unmerged dependency.

Paul chose the nonroot approach on 14 December. No new privileged reader,
permissions, instance wake or writes beside the live file. The coordinator
authorised one lifetime GET for absent leases and a second check of an
initially held local lease for the counter path. Paul also approved
checking explicit absence again after comparing sleeping images. No new replica listings
or downloads. The root helper is dropped. Earlier #290 reviews rejected two position-based monitors.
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

## Previous findings

Round 1 at 6c07ab2a9 was NOT READY. Authority scope was approved. Give a
disposition for each item before new findings and review the new census.

1. P1 ordering. Lease release after selection could make a healthy final
   upload look stale. Observe absence before generation resolution and
   listing. A held local owner must still own the lease after restore.
2. P1 lifetime. A stale record could agree with itself. Require the
   authoritative slot to vouch for the record before image comparison.
3. P1 delivery. A 1 MiB local overflow hid failures and a published body
   could exceed 4 MiB. Check the fitting paths and first-night evidence.
4. P2 evidence. Preserve evidence through an inconclusive observation.
   Validate the full binding against the next stable comparison.
5. Follow-up. Exercise real cross-process locks with a separate writer.

CI also required classifying the new verdict fields. The console guard
test now identifies all three as bookkeeping. They remain outside console
acceptance, and the next drill reads its own prior record directly.

## Round 2 at 8f5f60706

NOT READY. Paul approved exactly three rules on 14 December after the
lease and size findings recurred. Check each invariant and give a
disposition before any new finding.

1. Lease window. A wake after the first observation still produced a
   sleeping decision. Require explicit absence at both boundaries.
2. Copy boundary. Re-homing reused a previous first-night observation.
   Enforce CopySince and discard evidence on a different generation,
   prefix or transaction, including during inconclusive comparisons.
3. Size. 6,400 mismatches exceeded the published limit. Check the 512
   evidence ceiling, unvisited reservations, byte check and local alerts.

CI also required a record-write census entry for PublishOver. Check
the unchanged CAS target and classification.

## Round 3 at c7bb4410c

NOT READY. With 512 observations saved, the drill returned UNKNOWN and
exit 0 for a proven quiet mismatch. Paul approved round 4 on 14 December.
Check that only publication limits evidence, that the failure reaches
the alert, and that departures and recoveries free slots regardless of
visit order. The branch includes Amadan main at 83624b6c6.
Stop and ask Paul if the same fault family recurs. No merge to main
during the v0.61.1 hold.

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

A NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
