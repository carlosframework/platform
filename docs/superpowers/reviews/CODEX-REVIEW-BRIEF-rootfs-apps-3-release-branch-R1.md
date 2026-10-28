# Review brief: whole branch rootfs-apps-3-release (Plan 3 Group R), round 1 of 3

Repo carlos/platform, branch `rootfs-apps-3-release`, commit 4ea4367e55d7774d43f899d635286e0e78a56e8f.
Under review: the diff `origin/main...4ea4367e55d7774d43f899d635286e0e78a56e8f` on the amadan.net remote (merge base ee066183): rootfs apps Plan 3 Group R, the release process. A rootfs app's declared `release` command (migrations) runs from the new image, in the rootfs cmd unit inside the instance's slice and tier, before the new web serves: before an overlap swap is admitted (R2) and inside a wake (R3), with one per-host release record that outlives the entry (R1). It ships as v0.29.1 to dev, then runs a Rails app's `bin/rails db:migrate` on a dev fleet box.
Authorities on main: docs/superpowers/specs/2026-10-24-rootfs-apps-design.md §5.2 and §5.2.1, docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md (Group R, its invariants, Review Focus 2, 6, 7, 11), AGENTS.md "Stopping rules". Preflight rulings: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3r/.superpowers/sdd/2026-10-27-rootfs-apps-3-rw/preflight-R.md. Every task was reviewed on its own (R1 READY in round 2, R2 READY in round 3, R3 READY in round 2); this review looks at what crosses tasks.

You are an independent reviewer (the code was written by Claude models). Read the diff, then the code it names, and check every claim against that code.

## Fixed: do not re-argue
- Paul's rulings R1-R11 (spec) and Group A's rulings (merged as 7de0f081).
- Controller rulings in /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3r/.superpowers/sdd/2026-10-27-rootfs-apps-3-rw/progress.md (lines starting "Ruling:"), in particular: no root-side kill of the release unit (R0.2); no new version floor (R0.10); the release shares the instance's memory tier under overlap (R0.11); only the release's own errors are excluded from the resident's failure count (R1c); **stopping rule 2: an interrupted rootfs adoption or first wake recovers as a binary one does (a failure on restart, explicit retry, the retry re-runs the release).**
- Per-task findings already resolved in their commits. Raise one again only with new evidence.

## What to check
1. C8 / INV-R5 end to end: the new web never serves unless THIS release passed for THIS build in THIS attempt, across overlap swaps, holds, planned wakes, cold wakes and resident starts; a failed, timed-out, cancelled or unproven release never stops the old web under overlap.
2. C7 and the record (Review Focus 6, 11): across R1-R3 together, can any path (lease loss, failed wake, abandoned swap, Shutdown, agent restart, fence, move, purge, layout pass) give the lease back, start anything, or let another box acquire while a release unit may still write the database?
3. Classification across the tasks: only a proven *ReleaseError is a build failure anywhere (scheduler, holdResult, verdictOf, wake failure events, resident accounting); release execution evidence is never lost (hold-ran marker).
4. Binary rows, static sites and existing rootfs apps without a release: unchanged (INV-6 goldens, the rollout package as on main except the reason words).
5. Mixed versions: a v0.29.0 box with this console and the reverse; a rootfs release with a `release` process on a box without Group R (the docs keep db:prepare in web until every box runs R).

## Severity
- P1: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- P2: wrong or missing. Fixed without reopening this review.
- P3: clarity or polish; a follow-up list, never another round.
A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3, each with area, problem, evidence (file:line, verified), failure scenario, fix and fault family. End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
