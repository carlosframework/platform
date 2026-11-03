# litestream-oom-284 merge-diff review findings (gpt-6-astra, high, read-only)

Tip bfb7367b, brief d06b5ad9. Verbatim reviewer output.

P1: None found.

P2 — Section 1, console port: the restart rule incorrectly displays “No threshold.”

- **Evidence:** `rules.th.restarts` is missing, so [alertpages.go:437](internal/console/alertpages.go:437) falls back to “No threshold.” The evaluator actually fires above `RestartCount`, fixed at 3 ([alert.go:437](internal/metrics/alert.go:437)).
- **Failure scenario:** An operator viewing Rules sees “more than 3 times in 10 minutes” beside a contradictory threshold description.
- **Fix:** Add `rules.th.restarts` describing the fixed threshold; verify the rendered restart row.
- **Fault family:** Operator-facing rule descriptions must match the evaluator’s behavior.

P3: None.

The incident identity, clear/close paths, startup beat handling and non-root persistence checks revealed no additional findings. SNS formatting has no truncation for long unit names, but that behavior predates this review’s baseline; restart events now bypass box sinks.

Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. No files were edited, no subagents were spawned, and no full suites ran. Fix the P2 without reopening review.

READY AFTER FIXES