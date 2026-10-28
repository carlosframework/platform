# Review brief: whole branch rootfs-apps-4-console (rootfs apps Plan 4, remaining tasks), round 1 of 3

Repo carlos/platform, branch `rootfs-apps-4-console`, commit b0f90c61d01276cb43147ecc02e0137b27766b3c, worktree /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4.
Under review: the diff `origin/main...b0f90c61d01276cb43147ecc02e0137b27766b3c` (merge base 674fec48): rootfs apps Plan 4 Tasks 4, 6, 7, 8, 8b, 9 and 10. Task 4: witness tests that `carlos apps place` refuses every rootfs app. Task 6: `carlos instances` shows RUNTIME and WORKERS, with worker states carried from each box's rollout report through the console's rollout join. Task 7: the rootfs contract docs page and CLI page paragraphs. Task 8: the sample Rails 8 app at examples/rails-shop (web, a worker, a release process, uploads to the app's store, a token-gated crash endpoint). Task 8b (added by Paul 2026-10-28): `carlos ship --check --env KEY=VALUE` placeholders. Task 9: the Rails guide, Laravel and Django notes, and a drift test tying the guide's quoted files to the sample. Task 10: copy accounting and the census proposal.
Authorities on main: docs/superpowers/specs/2026-10-24-rootfs-apps-design.md, docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md (Global Constraints, Review Focus), AGENTS.md "Stopping rules". Preflight rulings: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/.superpowers/sdd/2026-10-28-rootfs-apps-4-console/preflight-4.md. Task briefs and reports, and the ledger with every ruling: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/.superpowers/sdd/2026-10-28-rootfs-apps-4-console. No task had a per-task cross-model review (AGENTS.md rule 3); this is the one review before merge.

You are an independent reviewer (the code was written by Claude models). Read the diff, then the code it names, and check every claim against that code. Read-only.

## Fixed: do not re-argue
- Paul's rulings R1-R11 (spec), Plan 3's merged rulings (A, R, W; workers start only from the 2 s tick, and a declared but not-yet-started worker reports `restarting`).
- Paul 2026-10-28: the six revised docs rows (C32, C44, C57, C100, C128, C136) and the --env rows (RFS-1-C34 revised, RFS-4-C141..C146) are approved copy; `--env` may set any name except CARLOS_SOCKET, CARLOS_DB, CARLOS_HOST and CARLOS_REGION.
- Controller rulings in /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/.superpowers/sdd/2026-10-28-rootfs-apps-4-console/progress.md (lines starting "Ruling:").

## What to check
1. Tenant isolation (Review Focus 4): can a worker report from a box (a fleet box of another account, a box reporting a host of another app or account, a refused rollout view) ever reach this app's `carlos instances` list? Read foldRollout and loadRolloutJoin in internal/console: the three places views are written, and which of them carry workers. TestInstanceListWorkersStayInTheirTenant claims three arms; does it cover the real ways in?
2. Placement (Review Focus 2): every placement change for a rootfs app is refused before the claim branch starts an operation, in both the API and the browser form.
3. `ship --check --env`: values reach only the local container runtime's argv as -e KEY=VALUE; refusals happen before any runtime call; the four reserved names can never be overridden; a ship without --env is unchanged; a non-check ship refuses --env.
4. The sample app: no secret, token or credential committed (config/master.key, credentials, .env); the crash endpoint cannot be reached without its token; CSRF protection stays on everywhere except the crash endpoint; the Dockerfile sets no CARLOS_* name; processes.json matches the release.Processes contract and declares release, web and the worker as the guide says.
5. Docs: every fenced carlos command is real and works as typed on this branch (flags exist; `carlos ship --check --env ...` included); no page tells a user to run something that is refused (carlos run on rootfs, apps place for a rootfs app).
6. Binary apps unchanged: the instances list for a binary instance, the create output, and existing copy gates (zero-downtime, seeded) hold their approved text.

## Severity
- P1: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- P2: wrong or missing. Fixed without reopening this review.
- P3: clarity or polish; a follow-up list, never another round.
A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3, each with area, problem, evidence (file:line, verified), failure scenario, fix and fault family. End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
