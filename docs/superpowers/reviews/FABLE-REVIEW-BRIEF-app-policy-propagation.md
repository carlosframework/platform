# Review brief: branch app-policy-propagation (#1357), round 1 of 3

Repo carlos/platform, branch `app-policy-propagation`, commit 330877d43508f8c0cfe45891e72b2ba9f4887aac.
Under review: the diff `baf94e4d1..330877d43508f8c0cfe45891e72b2ba9f4887aac` (also in one file:
`.superpowers/sdd/2026-12-08-app-policy-propagation/review-baf94e4d1..330877d43.diff`).
Authorities: Paul's decision post on #1357 (2026-12-08, propagation
"building now, scoped"), and the plan `docs/superpowers/plans/2026-12-08-app-policy-propagation.md`
(its Design section is the spec), plus #1717's merged design
`docs/superpowers/specs/2026-12-06-fleet-policy-admission-design.md`.

You are an independent reviewer. Read the plan, then the diff, and check every claim against the code.

## Fixed: do not re-argue

- Paul: zero added storage requests when no policy changed; a revoke reaches a fleet box within one signal cycle; a box that missed an update still notices; the 5-minute fleet backstop stays.
- Controller rulings (plan Design): one deployment-wide random token on control/serial, not per account or app; fleet boxes only; 1-minute clamp; ordinary 12-hour re-signs do not move the token.

## What to check

1. A bare serial move (token unchanged) can never cause a listing or GET of control/app-policy/ beyond today's backstop. Check fastTick, NoteRevision, backstopDue and every path that calls read() with backstop scope.
2. A revoke (entry removed, or the policy deleted by clearAppPolicy) moves the token in every console write path, including ambiguous outcomes, and only after the write settles; nothing in the console waits on the bump inside a holding whose deadline matters.
3. Missed and mixed-version cases: a box that misses a token, an older binary's BumpSerial that drops the field, an agent restart (seed), a failed listing while pending.
4. Tenancy: the token leaks nothing about other accounts; the store door is unchanged.
5. Triage these deferred minors from per-task review (fix before merge, or follow-up): the console guard test keeps only the first same-named method declaration (internal/console/apipolicy_serial_test.go ~355-371); demo_publish.go:107-118, the demo deny-all publish now bumps inside its outer policy attempt, so a slow bump may eat the pipeline read's deadline; S3 access-denied counts as may-have-landed (moves the token); two provision tests read unexported cache fields; internal/release/trash.go purge deletes policies without moving the token.
6. The agent.go split (fastdeps.go) is a pure move; the record-write census layer and the plan14 overlay are consistent.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks. End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another round), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
