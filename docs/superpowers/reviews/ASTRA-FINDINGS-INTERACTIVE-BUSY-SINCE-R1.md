Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-BUSY-SINCE.md, tip 9c7114b1f (diff eab5b6c77..d944e199f). Round 1, with the census verdict. Final answer verbatim below.

Census:

- **APPROVE — envelope `.`.** Read [apps_interactive.go](/home/paulca/.cache/platform-1678-busy/apps_interactive.go:116), lines 116–147, and [apps_swap.go](/home/paulca/.cache/platform-1678-busy/apps_swap.go:170), lines 170–186. Changes decode session metadata and print it through the existing CLI output path. No new root reads, execution, or weakened checks.
- **APPROVE — envelope `internal/interactive`.** Read [since.go](/home/paulca/.cache/platform-1678-busy/internal/interactive/since.go:1), lines 1–40. Both functions are pure formatting; UTC conversion, date inclusion, negative durations and rounding match the brief. No authority changes.

The card contains no individual units. No files under `internal/host` changed.

P1: None.

P2 — Missing cross-account isolation regression test. In [apiinteractivesetting_read_test.go](/home/paulca/.cache/platform-1678-busy/internal/console/apiinteractivesetting_read_test.go:109), lines 109–142, every session uses `fx.acct`; only the app differs. Consequently, removing `sess.acct == acct` from [interactivehub.go](/home/paulca/.cache/platform-1678-busy/internal/console/interactivehub.go:323) would leave this test passing while exposing another account’s same-named app sessions to an authorized member. The current implementation correctly checks both fields; this is a coverage gap, not an observed disclosure. Add a session with another account’s sqid and the same app and host, then assert it is absent from the response. **Trust boundary:** account membership authorizes session metadata only within that account.

P3: None.

Other checks found no defect: reservations are released on admission failure; ended sessions leave `byID`; the new lock acquisition does not nest under `h.mu`; production reserves each fresh session once. Both refusal paths retain verbatim CLI handling, and absent versus empty `sessions` preserves compatibility. The fixture clock affects display timestamps only.

`git diff --check` passed. The targeted `TestSinceText` run could not start because Go attempted to update `go.mod` in the read-only checkout; no test-pass claim is made. No files were edited or full suites run.

**READY AFTER FIXES**