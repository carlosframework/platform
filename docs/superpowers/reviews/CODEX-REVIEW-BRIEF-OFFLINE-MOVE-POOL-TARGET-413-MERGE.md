# Review brief: #413 after Paul's cut and the main merge (census and merge check, same budget)

Repo carlos/platform, branch `offline-move-pool-target-413`, commit 128c09e356ae5f5d066aec7f524ef7f95df8e351.
Paul's ruling (#1005): take the cut. e18f4f3c reverts e2e54f66 (back to round 2's code), e89c968e adds the runbook rule "do not change a target box's CARLOS_POOLS while a move holds it". a5815113 merges main (which gained #339, 94a6471e: stale live-link refusals at stage/start and status-report facts), 128c09e3 re-freezes the census.

Not a new review round. Check only:
1. The revert is exact: internal/host code equals round 2's reviewed state (d024c46d's tree for internal/host apart from the merge) and the round-2 P2 (target that changed pools skips revert) is now the documented limitation, nothing else.
2. The merge's semantics: #339's refusal check and #413's evidence filter together (does #339 consult target facts from non-eligible boxes, or refuse because of a pool box's stale link?); the E2E's shared `reportStatus()` now covering every box; copy IDs and deck.
3. **Census:** the re-frozen overlay `plan14-root-reads-offline-move-pool-target-413.tsv` and the chain order: APPROVED or REFUSED per changed unit.

End with READY, READY AFTER FIXES or NOT READY. Do not edit files; no subagents; targeted tests only (GOCACHE unset).
