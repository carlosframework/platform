# Review brief: video conversion, revision 4 (round 4, narrow, approved by Paul)

Review `docs/superpowers/specs/2026-11-16-video-conversion-design.md` at
commit 0d8eb009 on branch `design-video-conversion`. Report format as in
`CODEX-REVIEW-BRIEF-VIDEO.md` (P1/P2/P3, section, evidence, smallest
fix, verdict). Round history: R1 5 P1 + 5 P2; R2 1 P1 + 5 P2; R3 2 P1
(Lambda isolation) + 2 P2. All findings files are beside the spec.

Paul approved this fourth round, **scoped narrowly**: review only

1. ruling **R-F** (amadan discussion 1120, fixed, not up for review as a
   choice): one ECS Fargate task per execution replaces Lambda. Check
   its execution in the text: task isolation and non-reuse, that the
   container holds no AWS credentials, the engine VPC and its S3
   endpoint policy, interface endpoints and DNS allow-list, the
   container overrides carrying the transfers (size, exposure via
   DescribeTasks), the result object in the deployment bucket, the
   RunTask idempotency and ARN-in-row recovery, the StopTask deadline
   and charging from ECS timestamps, and the one retry for a task
   that never started;
2. whether **R3-1 to R3-4** are closed, without opening a new hole.

Do not review sections the R-F change and the R3 fixes do not touch,
and do not re-raise closed findings from rounds 1 to 3. There is no
fifth round: a P1 here goes to Paul as a choice to cut, simplify or
refuse up front, so make each P1's fix the smallest that holds. End
with a verdict: accept, or revise.
