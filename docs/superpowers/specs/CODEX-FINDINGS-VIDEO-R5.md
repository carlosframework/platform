Reviewed only `0d8eb009..0e7e991d` and necessary surrounding text. The worktree’s spec matches the reviewed revision. No files were modified; no live AWS tests were run.

**Findings: 1 P1, 0 P2.**

1. **P1 — §§5.3, 5.5, 7.2: the reaper does not establish the claimed 17-minute bound.**

   **Invariant / fault family: hostile execution has an enforced duration bound independent of the compromised container and console — R4-2.**

   [Lines 236–243](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:236) derive a maximum execution time from a one-minute schedule and 30-second stop grace. That omits scheduler delivery delay, function execution delay, and failed or throttled stop requests.

   EventBridge Scheduler permits invocation anywhere within the scheduled minute. A permitted timing sequence is a check at task age **14:59**, followed by the next check at **16:58**; adding the specified stop grace reaches **17:28**, before API latency. This is an inference from AWS’s documented timing contract. [https://docs.aws.amazon.com/scheduler/latest/UserGuide/schedule-types.html](https://docs.aws.amazon.com/scheduler/latest/UserGuide/schedule-types.html)

   Delays can be substantially longer: asynchronous Lambda invocations can be throttled and retried for hours. Moving the reaper outside the console removes the console dependency but does not provide a maximum termination time. [https://docs.aws.amazon.com/lambda/latest/dg/invocation-async-error-handling.html](https://docs.aws.amazon.com/lambda/latest/dg/invocation-async-error-handling.html)

   Consequently, a hostile task can exceed its reservation while the console is down. If it later stops and its record expires before recovery, the [unknown transition](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-video-conversion/docs/superpowers/specs/2026-11-16-video-conversion-design.md:214) charges only 17 minutes. The activation drill proves one successful stop, not the claimed bound.

   **Concrete disposition:** keep dispatch disabled until a trusted runtime mechanism enforces the deadline independently of scheduled delivery and remains effective after container compromise. Otherwise cut unattended Fargate conversion from v1. Increasing the reservation alone does not repair this invariant.

| R4 finding | Disposition |
|---|---|
| R4-1: endpoint policies | Closed at design level. ECR and Logs admit only the execution role, with repository/log-group scope. The S3 layer-bucket exception permits only reads; `GetAuthorizationToken` retains principal restriction despite lacking repository scope. |
| R4-2: deadline and charging | **Still open.** Reaper authority is restricted to the dedicated engine cluster, but its timing does not establish the bound. |
| R4-3: missing-ARN recovery | Closed at design level: both desired statuses are searched, described `startedBy` values are matched, the ARN is saved, and launch is not replayed. |
| R4-4: launch rejection | Closed at design level: definitive rejection with no task created releases capacity uncharged; ambiguous errors retain the recovery path. |

R4 and R5 now contain findings against the same duration-bound invariant. Stopping rule 2 applies: stop iterative fixes and choose refusal, a feature cut, or one independently enforced invariant. I recommend refusal pending that enforcement; no further review round is proposed.

**Verdict: revise.**