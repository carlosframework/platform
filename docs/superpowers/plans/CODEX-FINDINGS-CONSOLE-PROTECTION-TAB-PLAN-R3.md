**One new P1 and one new P2.** Reviewed HEAD `71aa5a81533c1cb2ebe7e571c2912bdcc14718fe`. Source inspection only; no files changed or tests run.

“Fixed” below means addressed in the revised plan.

| Earlier finding | Disposition | Evidence |
|---|---|---|
| R1-1: incorrect tier conversion | **Fixed** | Task 2 specifies `rule.Tier.String()` ([plan:100](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:100)). |
| R1-2: ownership changes separate groups from totals | **Fixed** | Hourly counts and groups share the host-account-app tally ([plan:52](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:52)). |
| R1-3: window-dependent coverage | **Fixed by cut** | Paul’s ruling removes the claim ([plan:13](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:13)). |
| R1-4: group-cap overflow | **Fixed** | `AddGroup` reserves the `other` slot ([plan:56](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:56)). |
| R1-5: size gate exceeds cache limit | **Fixed** | Task 8 requires under 768 KiB and verifies caching ([plan:382](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:382)). |
| R1-6, carried through R2: Logs population and start time | **Fixed** | Watch/block union, burst exclusion and retention-clamped UTC start are specified ([plan:302](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:302)). |
| R2-1: far asset checks omitted | **Fixed** | Both observer sites count, using the far handler’s existing handoff condition ([plan:126](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:126)). |
| R2-2: another app’s mode certifies traffic | **Fixed by cut** | Aggregation derives counts only ([plan:202](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:202)). |
| R2-3: filtering after collection limits | **Fixed** | `Filter.Match` receives the predicate before collection caps, with an over-cap test ([plan:302](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:302), [plan:316](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:316)). |

The following findings are new.

1. **P1 — Task 3: one fleet can break unrelated accounts’ reads.**

   **Invariant:** tenant-controlled fleet data must not determine whether another account’s reads succeed.

   `readEdgeDays` reads **every fleet**, failing the entire call on any malformed object; account filtering happens afterward. `rateLimitCounts` must adopt this reader ([plan:153](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:153), [plan:157](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:157)).

   A fleet credential can write anywhere under its own prefix ([storedoor.go:648](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/storedoor.go:648)). The PUT handler stores the supplied body without JSON validation ([storedoor.go:204](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/storedoor.go:204)). Writing `{` to its own edge-day object therefore breaks every account’s Protection read for that date. It also makes unrelated instance rate-limit GETs return 502 ([apiinstances_ratelimit.go:160](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/console/apiinstances_ratelimit.go:160)). The later ownership predicates cannot prevent this.

   **Fix:** give the reader an account scope. For account-specific reads, exclude fleets whose registry owner differs **before listing or reading their objects**. Keep an explicit all-account mode for the operator page. Test that a malformed foreign fleet day is never accessed, while malformed relevant days still fail visibly.

2. **P2 — Tasks 1, 2 and 4: ownership tests do not isolate account changes.**

   **Invariant:** account identity independently separates protection totals, even when host and app name stay unchanged.

   Every transfer fixture changes both account and app, from `acct1/shop` to `acct2/blog` ([plan:65](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:65), [plan:107](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:107), [plan:209](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:209)). A defective key containing only host and app would still produce two entries.

   Moreover, `acct1` and `acct2` are invalid account identifiers: the validator accepts only 3–16 lowercase letters ([names.go:10](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/launchctx/controlname/names.go:10)). Task 2’s required `release.RouteAccount` normalizes both to `OpsAccount` ([adopt.go:1363](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/release/adopt.go:1363)), so its meter test never exercises two account identities.

   **Fix:** use valid distinct accounts, such as `bab` and `bdk`, with the **same host and app name**. Assert the exact owner keys and each owner’s counts through accumulation, merge and aggregation.

The sole P1 comes from reading foreign fleet objects before applying account scope. Refusing those sources before I/O removes it; cutting fleet aggregation would also remove it. Round 3 exhausts the review budget; no fourth round is initiated.

**NOT READY.**