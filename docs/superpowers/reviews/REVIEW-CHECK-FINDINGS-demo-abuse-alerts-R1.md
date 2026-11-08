# Opus round 1 fix check

Reviewed tip: `4f0f08a3aec542f11e3782375befe6864f5d6979`.

**Verdict: READY.** Both P2s are fixed, and the fixes add no P1 or P2. I found two P3 follow-ups. As the brief asked, I ran no tests, made no edits and created no scratch files.

## P2.1, fleet liveness: resolved
- The demo pass now runs after `s.jobs.Run(..., alertEnginePass)` and outside it (`alertengine_pass.go:99-104`). The fleet step, the drain and the heartbeat all finish first. Demo errors are only logged, through `demoAlertPassLog`. They are no longer joined into the job result (`alertengine_pass.go:128-152`).
- The whole pass has one 60-second deadline (`alertPassBudget`, `demo_alerts.go:172`). Each send's own 20-second timeout comes from that pass deadline, so a send can't outlast it.
- The pass stops on the first timeout. `sendDemoAlert` adds the per-send `ctx.Err()` to the send's error (`demo_alerts.go:236`, `:244`), and `demoAlertTimedOut` stops the pass on a signal send (`:209`) or a digest (`:218`). The digest error keeps the timeout visible because `demoAlertDeliveryError` wraps with `%w`.
- A stalled mail lock is also covered. `acquire` wraps `ctx.Err()` with `%w` (`consolemail.go:113`), so the timeout check sees it.
- At worst, the next fleet pass now starts about 60 seconds late. The heartbeat counts as stale only after 10 minutes (`host/enginebeat.go:29`), so `engine_silent` won't trip.
- The signals and recipients still read only SQLite: `demoAlertSignals`, then `GrantToken` in `grantRecipients`. There are no S3 reads.

## P2.2, report completeness: resolved
- **Schema:** `report_ids TEXT NOT NULL DEFAULT '[]'` (`demo_alerts.go:86-89`). It is added through `CREATE TABLE IF NOT EXISTS`, which is acceptable only because the table was never deployed.
- **Bound:** the 2,000-row cap is real (`demo_reports.go:131`). IDs are a Unix time plus a random 16-byte nonce (`:137`), so an ID is never reused.
- **Commit only after success:** the snapshot of IDs is taken from rows with `created_at<now` (`:279`). It is written only after the send succeeds (`:317`). A failed send returns at `:315` without writing anything.
- **Late commits:**
  - A report that commits after the read is missing from the saved snapshot. The next digest counts it as unseen, whatever its timestamp.
  - A report whose ID is already in the snapshot is never counted twice.
- **Empty days:** the update at `:309` only removes IDs whose reports were deleted. It doesn't use up the day's send.
- **First digest:** with no row yet, it counts only the last 24 hours. Every ID it sees, older ones included, goes into the snapshot, so older reports are never counted later.
- **Mail cache (fix 3):** when a later check finds the domain not verified, it clears `ensuredConfigSet` (`consolemail.go:170`). `Send` is unchanged. `SendReady` still reads only memory under the lock, never the control store.
- **SQL gate (fix 4):** only the NonApp description changed (`store_gate.go:201`). The table carries no app authority.

## New issues from these fixes (P3 only)
1. **The empty-day prune rewrites the snapshot every minute** (`demo_alerts.go:309`). After a digest day with no new reports, every pass rescans up to 2,000 rows and writes up to about 100 KB of JSON per recipient, even when nothing changed. That adds a needless SQLite write every minute, which a database replica would have to copy. Fix: write only when the encoded list differs from `raw`. Fault family: efficiency, not completeness.
2. **A digest sent near the 60-second deadline can go out twice** (`demo_alerts.go:317`). The receipt write uses the pass context. If a send succeeds just before the deadline, `ExecContext` fails on the expired context and the receipt is never saved. The next pass then sends the same digest again that day. Reports are never lost, so completeness holds. Fix: write the receipt with `context.WithoutCancel(ctx)` and a short timeout of its own. Fault family: digest dedupe and retry.
