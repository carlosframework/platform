# Review brief: DPA follow-ups, round 2 (scoped to one P2 fix)

Repo carlos/platform, branch `dpa-followups`. Under review: commit 1a54f5d1 only
(`b905638b..1a54f5d1`). Round 1: `docs/superpowers/reviews/CODEX-FINDINGS-dpa-followups.md`
(READY AFTER FIXES: P2-1 oversize refusal after billing mutations; P2-2 copy approval,
handled outside the code).

Verdict P2-1: resolved, partly or not. The fixer moved the encoded-size check to the start
of the step-up gate and, for account deletion with billing on, before the retirement mark;
the stash keeps its own check as a backstop. Its report lists every step-up caller it
checked (`.superpowers/followups-report.md`). Check: the size is measured on the same
encoding the stash uses, so nothing passes the early check and fails the backstop; no
caller mutates before the early check; the early refusal writes nothing (no pending action,
no audit row claiming an action, no rate-limit or lock left held). Report only problems in
this commit. End with READY or NOT READY. Do not edit files or run full suites.
