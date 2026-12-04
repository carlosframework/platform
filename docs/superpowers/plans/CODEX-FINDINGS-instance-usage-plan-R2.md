Round 1 dispositions:

- R1-1 P1 — **Resolved:** CLI-only parity row with a registered work package.
- R1-2 P2 — **Resolved:** both mint handlers enforce the switch; the store enforces app binding.
- R1-3 P2 — **Resolved:** unread history returns 503 without changing `@from`.
- R1-4 P2 — **Resolved:** prefetch uses valid per-key dry bodies.
- R1-5 P2 — **Resolved:** CLI resolution returns errors and uses `ContinueOnError`.
- R1-6 P2 — **Resolved:** the three missing regression witnesses are specified.
- R1-7 P2 — **Resolved within the brief’s scope:** the form excludes Usage; the authorized Luna copy gate stands.

1. **P1 — Task 7: the selected HTTP helper truncates supported responses.**

   [Plan:595](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/docs/superpowers/plans/2026-11-29-instance-usage.md:595) directs the CLI to use `sess.getJSON` and print the received body unchanged for `--json`. That helper delegates to `getJSONHeader`, which reads through `io.LimitReader(res.Body, 1<<20)` and returns the truncated body without an error ([apimode.go:817](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/apimode.go:817)).

   **Failure scenario:** a valid answer containing 10,000 instances with 253-character hostnames exceeds that limit. An in-memory fixture using those hosts and two ten-digit counters produced **3,100,244 bytes**. Human output cannot decode the truncated JSON; `--json` prints an incomplete answer.

   **Fix:** specify a usage-specific bounded reader, or a helper accepting a response limit, large enough for the maximum supported answer. Read one extra byte and return an explicit overflow error. Test both human output and byte-for-byte JSON output with a response exceeding 1 MiB.

   **Fault family:** end-to-end response-size compatibility.

2. **P2 — Task 6: unreadable objects are not recorded as failed jobs.**

   [Plan:527](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/docs/superpowers/plans/2026-11-29-instance-usage.md:527) specifies logging and a 503, but omits the failed-job record explicitly required by [spec:421](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:421). Its read-fault tests likewise check only the response. Calling `jobFailed` directly from the handler would not suffice: it does nothing without a job-run context ([jobs.go:242](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/jobs.go:242)).

   **Failure scenario:** corrupt or oversized usage objects repeatedly cause 503 responses without the required failure appearing in the operator’s job status.

   **Fix:** specify the job-recording boundary around the real read operation, propagate its error into the registry, and extend the fault tests to assert a failed-job record.

   **Fault family:** operational visibility of usage-read failures.

Reviewed commit `1b6a8b90b4e1d216f148a259e49a0616875c3e8b`. No files changed or test suites run.

**NOT READY**