# Plan 6b follow-ups (P3 and deferred minors)

Per AGENTS.md stopping rule 1, these never start a review round. From the per-task reviews (SDD ledger) and the copy pass.

- Task 1: minor (deferred): team_test idle-ceiling assertion proves nothing (plan idle == ceiling 900)
- Task 1: minor (deferred): no test of team factor <= 1 (ceilings unscaled boundary)
- Task 1: minor (deferred): TestCatalogRefusesBadTeams checks only err != nil, not which rule fired
- Task 1: minor (deferred): near-MaxInt64 pooled ceilings make team Effective fail rather than saturate
- Task 2: minor (deferred): FormatMinor fixed %02d vs MinorPerMajor; empty currency leading space; no thousands separator
- Task 2: minor (deferred): TestPublicExportSchema3Team Pooled compared with PooledLimits itself
- Task 3: minor (deferred): acceptInviteLocked maps any transition error to 410 gone (pre-existing)
- Task 3: minor (deferred): membership rise keeps 4c throttle on the CLI path until the hourly pass
- Task 3: minor (deferred): CLI reads old row outside the transaction (cross-process race, pre-existing)
- Task 4: minor (deferred): price swap onto an already-present price not refused; no test of invoice lines past one page; fake.go ~1300 lines
- Task 5: minor (deferred): PrepareChange accepts duplicate ItemID; ProrationDate to the second; redundant ids=nil
- Task 5: fix round 1/5 (7 addressed, 0 open; af3b406a). minor (deferred): no test pins Content-Type on POSTs
- Task 6: minor (deferred): intent state list twice (NonTerminalCheckoutIntents vs intentTerminal) without a tie test; race subtest asserts only != 200
- Task 7: review 1 (38bcc5e9): Important raiseExplained loose+untested; minors taken: stall on unmoved/missing, restore pass paging, forged hold, missing-path evidence, stall opened_at clock, dead code, crash test budget, gate test comment; + restore first-send margin in sendOpLocked. minor (deferred): billingops.go 723 lines mixed
- Task 8: review 1 (Astra, 219045d5): P1 prices don't follow currency radios; P2 upgrade not-owner lacks /accounts/new link; P2 strings outside billingCopy; P2 action order. P3 (follow-up): flaky store/scan/object probe returned pending once.
- Task 9: review 1 (Astra, de7e00bb): P1 (Invariant 8) indeterminate create/expiry classification lost when the following observation fails, then resendable; P1 (return contract) a completed intent skips observe+sync on /done. P3 follow-ups: broad-pattern lifetimes timeout; page offers Buy while checkout.uncertain says "Use Confirm now" for an unanswered customer create (copy pass).
- Task 11: review 1 (Astra, e5c17749): P1 unknown historical price recorded as 0 covers a charge; P1 DB read errors return admitJoined; P2 CSRF literal copy; P2 outstanding mapping (ruled: keep admitUncertain); P2 TDD order (recorded); P3 fresh-read test opens problem before the request (taken).
- Task 8: follow-up (P3): TestClaimConsoleMutationInvariant's GET /api/cli/apps/{account}/{app}/store/scan/object probe answered pending instead of clean once locally; the rerun passed.
- Task 9: follow-up (P3, copy pass): with an unanswered customer create the page offers Buy (Task 8's !Live row) while checkout.uncertain says "Use Confirm now".
- Task 7 Minor 9: billingops.go mixes store, decisions and the HTTP door; split the store into its own file.
- The perf walk runs with billing off, so the billing page, /upgrade, continue and done are walked as 404s; a billing-on perf fixture would measure the real page (0a48ec9f).
- CI flake seen at 7e6ca675 (not billing): root TestDBForwardLongRequestThroughTheEdge, the db read's restore took 20.02 s and the CLI gave up (dbforward_e2e_test.go:609). File against db-region-forward if it repeats.
- CI hit the known rollout flake #425 twice on this branch (5af3d04e, 469a77eb); passed on re-run.
