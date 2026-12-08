# Review brief: branch process-formation-1743 (#1743), whole branch, round 1 of 1

Repo carlos/platform, branch `process-formation-1743`, commit 0393bd7e5f64fe2eafd6d3d74dabf3d2d4c58ca0, in the clean worktree /home/paulca/.cache/platform-1743-rr.
Under review: the diff `4b5be69ef..0393bd7e5f64fe2eafd6d3d74dabf3d2d4c58ca0` (main is merged in at 4b5be69ef). About 86 non-test, non-doc files, 7,200 lines.
Authorities: the spec `docs/superpowers/specs/2026-12-06-process-formation-design.md` (rev 10 plus the later rulings written into it) and the plan `docs/superpowers/plans/2026-12-07-process-sizes.md`, both on this branch; this branch is the one that adds them. The approved copy record: `docs/superpowers/plans/2026-12-07-process-sizes-copy.md`.

What the branch does: `carlos apps set <app> --process <worker> --size <size>` (operator only, fleet sizes 4g and up, owned fleets and rootfs apps only, not under host claims or gVisor) gives one worker type of an app its own memory cap. In every copy that worker runs in its own sibling slice of the copy's slice, with egress parity to web. The console holds the setting in a table keyed by app lifetime, signs it into the app policy (`process_sizes`), tracks its publication through an 8-state table, and enforces a permanent platform floor (v0.55.0) from first use.

You are an independent reviewer. Read the spec, then the diff, then the code it touches, and check every claim against that code.

## Fixed: do not re-argue

Paul's rulings, recorded in `.superpowers/sdd/2026-12-07-process-sizes/progress.md` (and folded into the spec). Report only mechanisms that fail to honour them:
- approach C' (a cap per worker type, each capped worker in its own sibling slice); fleet sizes only; over-commit is a warning, never a refusal, and errs toward warning (W1);
- egress parity: a worker slice's allow is always a subset of web's slice as read back at that moment, empty if unreadable; revocations always proceed;
- the console floor is permanent from first use, and once the first-use obligation exists every platform publication below v0.55.0 is refused on every channel;
- F1: the status GET only detects drops, never settles a state or marks a row synced;
- F2: one durable per-app "process sizes tracked" marker; untracked apps never touch the new tables; tracked apps fail closed;
- F3: the door refuses with PZ-59 while the bucket is ahead of the database and never adopts; once it returns PZ-59 a later pass adopts without another request (generation-numbered work list; restart covered by the startup listing);
- a create refused after provisioning (only when racing a size change) leaves its store, logged (#408 section 3);
- #1788 (agent-restart start admission) is split out, not part of this branch.

## Review history

- Spec reviews R1 to R5: `docs/superpowers/reviews/{CODEX,FABLE}-FINDINGS-process-formation-R*.md`. Plan reviews R1 to R3: `*-FINDINGS-process-sizes-plan-R*.md`.
- Per-task reviews and Reviews A to D (Astra), all closed: `.superpowers/sdd/2026-12-07-process-sizes/review-{A,B,C,D}-findings-R*.md`, with the fixes in `task-*-report.md`, `review-*-fix-*.md`, `review-CD-fix-R2.md`, `polish-R1-report.md`.
- Real-systemd evidence: `rootrunner-run3.log` in that directory (parity, OOM isolation, teardown).
- The census proposal is on the card `docs/superpowers/notes/census-proposal-process-formation-1743.md`; its verdict is a separate review.

## What to check

1. The plan's "Round 3 disposition" table: check every row against the test it names, row by row, and say whether each test exists and checks what the row says.
2. The plain case (spec §9, goal 5): for an app with no process size, no new request parameter, drop-in line, slice, systemctl call, policy byte, registry value, console read with a new failure mode, or CLI output byte.
3. Root and egress: a worker slice is never more open than web's; root writes only limits it built from validated input; proofs and sweeps read the real worker path; teardown cannot race a start.
4. Console: atomicity of the door's one transaction; every compare-and-set from a store read; only `nextProcessSizePublication` decides a state and only `confirmPublished` applies published; lock order app, name, fleet; the floor; the PZ-59 guarantee.
5. Interactions with main's 49 merged commits (4b5be69ef): anything this branch now contradicts.
6. Security allowlist: 0393bd7e5 lets `internal/console/apiprocesssize.go` and `processsizeresign.go` call `apppolicy.Sign`. Confirm the signing stays where the policy writer lease and the policy lock already govern it.
7. Copy: user-facing strings match the approved record (the gate `TestApprovedProcessSizesCopy`).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family. Then the disposition-table check, row by row. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**. This is the only round: a NOT READY also says whether the P1s share one cause, and whether refusing the case or cutting it would remove them.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full test suites; targeted `go test -run` is fine (leave GOCACHE unset).

## Round 2

Paul's budget for this review is the usual three rounds; this is round 2. Round 1 findings: CODEX-FINDINGS-process-formation-1743-branch-R1.md (Astra) and FABLE-FINDINGS-process-formation-1743-branch-R1.md (Fable). Fixes: 0393bd7e5..<tip named in your prompt> (seven commits; notes in /home/paulca/.cache/platform-1743/.superpowers/sdd/2026-12-07-process-sizes/branch-review-fix-R1.md). The release coordinator confirmed v0.56.0 is the release that will carry this branch.
First give one line per round 1 P1 and P2 from BOTH reviewers' files: resolved, partly, or not. Then new findings in the fix diff only, and judge the implementer's concerns: (1) a publication below v0.56.0 on a deployment that never used process sizes now needs a one-key bucket listing, and a listing error refuses it; (2) a capped start proceeds when the running sibling, unreadable before the write, reads back correctly after it.
