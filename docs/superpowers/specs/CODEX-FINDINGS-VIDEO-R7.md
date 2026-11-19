Reviewed `63af7003..6bfbd8f9`, changes only, with necessary surrounding text. The worktree’s spec matches the reviewed revision. No files were modified or live AWS tests run.

**Findings: 0 P1, 2 P2.**

1. **P2 — §§5.4–5.5: the execution deadline and grant expiry start from different clocks.**

   **Invariant / fault family: execution stays within its authorised window — deadline family R4-2 → R5-1 → R6-1, extended by R-K.**

   The console mints the grant [before calling `RunTask`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:268), but [the deadline container](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:410) sleeps for the full relative deadline after startup. Consequently, [the claimed ten-minute margin](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:369) is not guaranteed.

   For example, a grant issued at 12:00 and a timer starting at 12:12 permit execution until 13:02, although new transfers become unauthorised at 13:00. AWS documents pending and activation phases before execution; the spec supplies no upper bound on that delay. This sequence is an inference from those lifecycle semantics. [https://docs.aws.amazon.com/AmazonECS/latest/developerguide/task-lifecycle-explanation.html](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/task-lifecycle-explanation.html)

   **Disposition:** retain the single trusted deadline mechanism. Pass the actual grant expiry and enforce the earlier of the relative execution deadline and that expiry, allowing for termination grace. Refuse an already-expired start. Test delayed startup across the expiry boundary; another estimated margin does not close this gap.

2. **P2 — §§5.4, 6, 7.4: `grant_expired` cannot use the specified error-reporting channel.**

   **Invariant: a failed execution reaches a defined terminal error even when its transfer authority expires.**

   [All five transfers share the one-hour grant](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:360), including the result PUT that carries named errors. When [a resumed download fails after expiry](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:585), the handler also cannot upload its `grant_expired` result. Presigned requests expire with their signing session. [https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-presigned-url.html](https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-presigned-url.html)

   The generic stopped-failure transition can settle the row, but no rule maps this missing-result case to the promised error. The expiry drill therefore lacks an end-to-end reporting contract.

   **Fix:** reserve a codec exit code for `grant_expired` and specify the console’s mapping when no result object exists. ECS exposes each container’s exit code. Test that the reconnect-after-expiry drill produces `failed/grant_expired`, records ECS runtime, and cleans partial outputs without a result PUT. [https://docs.aws.amazon.com/AmazonECS/latest/APIReference/API_Container.html](https://docs.aws.amazon.com/AmazonECS/latest/APIReference/API_Container.html)

| R6 finding | Disposition |
|---|---|
| R6-1: codec starts before timer | Closed at design level by `START`, explicit stop timeouts, refusal gate and startup drills. Finding 1 concerns the new absolute grant window. |
| R6-2: caller-key authority | Closed by R-K: the caller user and standing key are removed. |
| R6-3: insufficient reservations | Closed: atomic reservation covers the greater of success and failure charges, including stop grace. |
| R6-4: short-job starvation | Closed: classification precedes dispatch, class queues are separate, and long-class resubmission has a distinct job ID. |
| R6-5: incompatible loudness promises | Closed at design level: peak ceiling takes precedence, quieter output is allowed, and silence is addressed. |

The provisional sizes and maximums remain subject to the stated pre-build spike; no further finding is raised against those estimates.

This is the first round without a P1. Apply the P2 corrections without reopening review. Stopping rule 2 remains active for the deadline family; use the existing enforcement point and upfront refusal.

**Verdict: revise.**