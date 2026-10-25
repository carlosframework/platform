| Round 2 finding | Disposition | Evidence at reviewed HEAD |
|---|---|---|
| Incomplete sidecar enumeration | **Fixed** | [sidecar.go:404](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/provision/sidecar.go:404) reads the complete listing and propagates record errors, skipping only deleted records. `TestAlwaysOnRefusedPastAnUnreadableSidecarRecord` covers unreadable data. |
| Rollback restores prohibited daemon releases | **Fixed** | [plancaps.go:338](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/plancaps.go:338) adds the execution-time guard. Coverage: `TestRollbackToADaemonReleaseRefusedUnderAPlan`, `TestRollbackDaemonGuardReadsThePointerAtWriteTime`, and `TestPendingRollbackToADaemonReleaseRefusedUnderAPlan`. |
| Compliant weekly crons refused | **Fixed** | [mingap.go:67](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/schedule/mingap.go:67) includes calendar restrictions and cycle wraparound. `TestCronMinGap` covers weekly, seasonal, leap-day and combined day-field cases. |

Reviewed **`eb0c40ceb92f23bc5fc4a65d02e1688e68f00d45`**. Test names above identify inspected coverage, not successful executions.

1. **Important — Rollback gains a manifest dependency even with plans off.**  
   [plancaps.go:323](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/plancaps.go:323)

   `checkDaemonVersion` reads and validates the manifest before checking whether plans apply. Both direct rollback doors call it unconditionally.

   **Failure scenario:** With `PlanCatalog == nil`, the channel and history remain readable, but fetching the historical manifest fails. Previously, rollback could swap the signed pointer using its history; now the API returns 502 and the browser refuses. Returning a nil `rollbackDaemonGuard` does not help because this earlier check already failed. This violates “plans off changes nothing.”

   **Fix:** Short-circuit the plan check before fetching the manifest when no effective limits apply. Add plans-off rollback tests that fail manifest reads while allowing pointer operations.

2. **Minor — Guard read failures are handled as deploy-authorization failures.**  
   [apicli.go:1258](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/apicli.go:1258), [server.go:4884](/home/paulca/.cache/tmp/claude-1001/plans-3b-never-sleep/internal/console/server.go:4884)

   **Failure scenario:** The initial checks succeed, but the guard’s pointer or manifest reread fails. `RollbackAuthorized` wraps that failure in `AuthorizationError`. The API forwards it to `writeDeployRefusal`, which returns an unlogged generic 500 because it is not a deploy refusal. The browser instead exposes the underlying error through its generic rollback flash. Neither uses the required plan-check failure handling.

   **Fix:** Distinguish guard failures from deploy-scope refusals. Preserve cap responses and genuine deploy 403s; log other guard failures and use `planCheckFailedCopy` with API status 502.

No additional finding emerged from listing pagination/deletion semantics, deploy-scope composition, cron month/OR rules, or bounded calendar cost. Strict listing costs one complete listing plus one read per record. An independent calendar calculation matched all 17 cron expectations. Census digests, envelope hashes and seals match; the card correctly states that renewed approval is needed.

**Declined to judge:** approved wording and external approval provenance. Targeted Go tests could not start because the sandbox denied temporary build-directory creation. HEAD and the clean working tree remained unchanged.

**Verdict: Changes required — one Important and one Minor finding.**