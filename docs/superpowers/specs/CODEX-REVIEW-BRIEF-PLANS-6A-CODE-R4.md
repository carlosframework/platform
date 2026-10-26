# Code review brief, round 4: Plans 6a (Checkout core)

Round 3 reviewed 0a9b202a; its one Important finding is in
docs/superpowers/specs/CODEX-FINDINGS-PLANS-6A-CODE-R3.md. Since then:
the fix (discovery marker durable before any candidate commits; skip on
a failed marker write; discovery_failing problem after 24 consecutive
failed passes), a merge of origin/main (96564cf3), and the census
re-layer. Review `git diff 0a9b202a..HEAD`, excluding files that come
from main unchanged. Rules and scope as in rounds 1-3.

Report:
1. Disposition of round 3's finding, checked against its scenario
   (restart or failed write between A's commit and the marker).
2. NEW findings in the fix or the merge resolution, graded, with a
   concrete scenario. Check the merge did not undo any earlier fix and
   that discovery_failing opens once, closes on success, and cannot
   block other customers.
3. Census: verdicts for changed units (migrateBillingAccounts; new
   MarkBillingDiscovery and EndBillingDiscovery; removed
   SetBillingDiscoveryRetry) and the moved record-write digest for
   cmd/... main from main's merge; the plans-6a-units overlay (23 units,
   seal 61c5a2d7...) and census-propose (ec611e77...).
4. A verdict: accept, accept with fixes, or changes required.

CI: the one failure, instancectl
TestAStartWhoseRequestEndsWhileWaitingForTheLockLaysNothingOut, also
fails on main at 96564cf3; say if this branch could affect it.
