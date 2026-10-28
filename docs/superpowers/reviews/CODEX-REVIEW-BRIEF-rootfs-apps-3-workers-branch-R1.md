# Review brief: whole branch rootfs-apps-3-workers (Plan 3 Group W), round 1 of 3

Repo carlos/platform, branch `rootfs-apps-3-workers`, commit b7953789ad94140dea4c07ed3642d416e4a0e72a, worktree /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3w.
Under review: the diff `origin/main...b7953789ad94140dea4c07ed3642d416e4a0e72a` (merge base cca7c9c3): rootfs apps Plan 3 Group W, workers. A rootfs app's declared worker processes (up to 4) run beside its web under its lease, are restarted with the co-spawn backoff when they exit, never take web down, stop first and are proven gone before the lease goes, stop at once at lease loss, are handed over in an overlap swap (old set proven gone before the new is registered), and are reported per host in the rollout report.
Authorities on main: docs/superpowers/specs/2026-10-24-rootfs-apps-design.md §5.2, §5.2.1, §5.4, §5.6; docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md (Group W, its invariants and Review Focus); AGENTS.md "Stopping rules". Preflight rulings: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3w/.superpowers/sdd/2026-10-28-rootfs-apps-3-workers/preflight-W.md. Task briefs and reports in /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3w/.superpowers/sdd/2026-10-28-rootfs-apps-3-workers. Every security task was reviewed on its own (W1 over W1a+W1b: three rounds, READY AFTER FIXES in round 3, P2s applied in 01eb5532; W2: READY in round 2); W3 had no per-task review (AGENTS.md rule 3). This review looks at what crosses tasks, and at W1's round-3 P2 fix diff (a8ea6162..01eb5532), which changed termination behaviour after its last review.

You are an independent reviewer (the code was written by Claude models). Read the diff, then the code it names, and check every claim against that code. Read-only.

## Fixed: do not re-argue
- Paul's rulings R1-R11 (spec), Group A's rulings (7de0f081), Group R's (5e6ed964).
- **Paul's ruling 2026-10-28 (stopping rule 2 on W1, C7 in two rounds): no worker is launched anywhere except from the 2 s tick on an awake entry whose lease watch is present, through workerGate. doWake and swap step 8 only register workers as pending. Cost accepted: up to ~2 s with no workers after a wake or an overlap swap.**
- Controller rulings in /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3w/.superpowers/sdd/2026-10-28-rootfs-apps-3-workers/progress.md (lines starting "Ruling:" and "Paul"), e.g. C09's status for a signal death is 128 + signal; no root kill for a worker; the 82 s headroom gate before a worker start.
- Per-task findings already resolved in their commits. Raise one again only with new evidence.

## What to check
1. C7 end to end: across W1-W3, can any path (lease loss, failed wake, abandoned or second swap, config attempt, hold swap, Shutdown, agent restart, fence, move, purge, layout pass, release record) give the lease back or let another box acquire while a worker of this instance may still run, or start a worker without its gate?
2. Never two sets and the W1.17 listener rule, across the tick restart, the handover and the stop: one handle per name at a time, a log socket never reused while an earlier handle may unlink it.
3. INV-2 and strays: no worker's files, stray entry or pin dropped before its proof; a pending (never-started) declaration needs none; strays retried by the sweep and Shutdown; no unbounded growth.
4. Web is never taken down by a worker path; binary rows, static sites and rootfs apps without workers unchanged (INV-6 goldens; the rollout report adds no `workers` key for them).
5. Mixed versions: a box on v0.30.x (Group R, no W) receiving a release that declares workers; this box with an older console; the rollout report's new `workers` field read by an older CLI.
6. Nothing slow under a.mu.

## Severity
- P1: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- P2: wrong or missing. Fixed without reopening this review.
- P3: clarity or polish; a follow-up list, never another round.
A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3, each with area, problem, evidence (file:line, verified), failure scenario, fix and fault family. End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
