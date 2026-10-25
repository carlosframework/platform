| Round 1 finding | Disposition | Evidence at reviewed HEAD |
|---|---|---|
| 1. Seasonal crons bypass the minimum | **Fixed** | [mingap.go:34](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/schedule/mingap.go:34) examines every permitted hour/minute combination. `TestCronMinGap` includes seasonal, leap-day and combined day-field cases. A new false-refusal issue remains below. |
| 2. Promotion bypasses daemon refusal | **Partly fixed** | [apicli.go:851](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/apicli.go:851) and the browser, canary and pending execution paths now check. Covered by `TestPromoteRefusesADaemonReleaseUnderAPlan`, `TestBrowserPromoteAndCanaryRefuseADaemonReleaseUnderAPlan` and `TestPendingPromoteOfADaemonReleaseRefusedUnderAPlan`. Rollback remains unchecked. |
| 3. Sidecar creation permits new always-on workers | **Fixed** | [apisidecars.go:332](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/apisidecars.go:332) checks an existing `hibernate:false` manifest before either write path. `TestSidecarCreateRefusedUnderAnAlwaysOnManifest` covers refusal. |
| 4. App placement does not prove sidecars moved | **Partly fixed** | [plancaps.go:350](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/plancaps.go:350) checks individual records. `TestAlwaysOnRefusedWhileSidecarsRemainOnSharedBoxes` covers an ordinary shared worker, but enumeration can silently omit workers. |
| 5. Fleet syntax substitutes for ownership | **Fixed** | [plancaps.go:426](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/plancaps.go:426) requires an existing fleet with matching account and propagates lookup errors. `TestOwnBoxesNeedsAFleetTheAccountOwns` covers owned, foreign, missing and unreadable cases. |
| 6. Census card omits indirect reads | **Fixed** | [approval card:9](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/docs/superpowers/notes/census-proposal-plans-3b-never-sleep.md:9) names indirect reads; its decision section identifies `ownsFleet`. Relevant gates are `TestPlan14RootReadCensus` and `TestPlan9B8RecordWriteCensus`. |

Reviewed `f808aa12b92d522a82ae3deabb4944103886bbed`. Test names above identify coverage inspected; Go tests could not start in this sandbox.

1. **Important — Incomplete sidecar enumeration grants the always-on exception.**  
   [plancaps.go:350](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/plancaps.go:350) discards `truncated`, and [`ListSidecarRecords`:389](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/provision/sidecar.go:389) silently skips individual read failures.

   **Failure scenario:** An app is placed on its owned fleet while a hibernating sidecar remains on shared boxes. Listing succeeds, but reading that sidecar temporarily fails. The helper returns no records and no error, so enabling `hibernate:false` succeeds. When the record becomes readable again, shared-box reconciliation applies the always-on manifest. Likewise, a shared worker sorted beyond the first 500 records is never checked.

   **Fix:** Require complete enumeration and successful reads before granting the exception. Refuse on truncation or unresolved record-read failures. Add tests for both conditions.

2. **Important — The rollback exemption can restore a daemon that no channel currently serves.**  
   [pendinghandlers.go:549](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/pendinghandlers.go:549) explicitly bypasses the check for rollback. Direct API and browser rollback also omit it.

   **Failure scenario:** Before plans are enabled, promote daemon release D, then ordinary release N onto the same channel. Enable plans on shared boxes. A member can now roll back N to D, directly or through an approved proposal. D need exist only in history; it need not remain on any current channel.

   This changes a compliant channel to a prohibited release. It therefore exceeds preserving existing running leftovers. Convergence refusing D does not satisfy §5.2’s required refusal before changing the channel.

   **Fix:** Check the actual rollback target against current limits and placement at execution, including approved rollbacks. Fast-track and retry preserve the current version; that rationale does not cover rollback.

3. **Important — The cron fix rejects schedules that meet the minimum.**  
   [mingap.go:49](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/schedule/mingap.go:49) always includes a next-day wraparound gap, even when consecutive matching days are impossible.

   **Failure scenario:** `0,55 0,23 * * 1` fires Mondays at 00:00, 00:55, 23:00 and 23:55. Its actual shortest interval is **55 minutes**, but the implementation returns **5 minutes**, imagining a Tuesday 00:00 firing. Free accounts therefore receive a cap refusal for a compliant schedule.

   The bound is conservative and closes the seasonal bypass, but violates the requirement to allow schedules meeting the minimum.

   **Fix:** Account for calendar restrictions when evaluating cross-day gaps, while retaining complete seasonal and leap-day coverage. Add this weekly case as an acceptance test.

I independently recomputed both new census seals, frozen fingerprints, touched function digests and package envelope hashes; they match. The record-write inventory correctly retains the existing writer classification.

**Declined to judge:** approved wording, excluded operator paths and external approval provenance. Targeted Go tests failed before execution because temporary build-directory creation was denied. HEAD and the clean working tree remained unchanged.

**Verdict: Changes required — three Important findings.**