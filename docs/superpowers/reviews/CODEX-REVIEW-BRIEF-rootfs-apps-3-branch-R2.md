# Review brief: whole branch rootfs-apps-3-lifecycle, round 2 of 3

Repo carlos/platform, branch `rootfs-apps-3-lifecycle`, commit 46cd42f22bf070b5a2cf547157c999fbdf6abda4.
Under review: the diff `origin/main...46cd42f22bf070b5a2cf547157c999fbdf6abda4` (merge base bf55f29e, 202 files): rootfs apps Plan 3 Group A (lifecycle: runtime column predicates, Record.Runtime, reconcile, readers, cmd environment, swaps/holds/planned wakes, start placement and wake bound, residency, declared-but-unrun processes, move refusals, the rollback floor) and Plan 4's console first slice (single-tenant setting, where a rootfs instance may run, instance create mints rootfs records, first rootfs ship refused while binary instances exist, fleet owner record). It ships as platform v0.29.0 to dev first, then serves a Rails 8 app on a dev fleet box.
Authorities on main: docs/superpowers/specs/2026-10-24-rootfs-apps-design.md (rev 5), docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md, AGENTS.md ("Stopping rules"). Intent on the branch: docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md (Group A, its Invariants INV-1..7) and -4-console-and-docs.md ("First-slice amendments (preflight 2026-10-27)" overrides task text). Every task was reviewed on its own; this review looks at what crosses tasks.

You are an independent reviewer (the code was written by Claude models). Read the diff, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings R1-R11 (spec). Build rulings, recorded in the plans' amendment sections and commit messages: unknown non-empty runtime is fixed and inert; layout never applies to a row with a runtime (activator.LayoutExempt asked first); every binary launch asks the runtime first (refuseRuntimeBinaryLaunch); installProcLocked is the single resident install point and installs the lease watch; Task 12 (carlos run on rootfs, --version) CUT, so rootfs runs stay refused; moves and `apps place` refuse rootfs (by established app kind; SetPlacement refuses runtime rows; Upsert keeps a runtime row's region and hibernation unless the tenant changed); the rollback floor is v0.29.0, judged at the console before any activation reservation, with the override in the reservation's identity and a box-side refusal on a hand-run `carlos system apply` only; Group R (release process) and Group W (workers) come later, and apps migrate in their own web command meanwhile; Plan 4 Task 4 cut.
- Per-task findings already resolved, in each task's commits. Raise one again only with new evidence.

## What to check

1. Cross-task invariants INV-1..7 (Plan 3 plan, "Invariants"), end to end: from a rootfs record minted by the console (Plan 4 Task 3) through reconcile (Task 4), the registry row, the box's placement and fleet owner checks (Plan 2, Plan 4 Task 5a), start, swap, hold, planned wake, residency and stop. Can any path start, stop, delete or launch anything without its proof or outside its row's account, app or host; let a rootfs row take a binary path; change a binary row's behaviour; record a refusal as a build failure; or let an unknown runtime admit anything?
2. WriteRecord now has two guards, runtimeFixed (this branch) and main's checkKindUnchanged. Check their interplay and order on create, rewrite, tombstone and write-back, including JSON key aliases of protected fields.
3. The first-kind boundary across ship and create (Plan 4 Tasks 3 and 5: firstKindRecheck under the record writers' lockApp, the ship slot's lockApp with strict record and pending-allocation counts, the recovery backstop) together with Plan 1's EstablishedKind and the kind marker: can an app end up with records of both kinds?
4. The rollback floor: the console judges the channel's current pointer, not each box's installed version. A systemd-started apply gets no box refusal, and the pointer carries a signed allow_below_rootfs_floor that boxes do not read. Is there a realistic path to a box with rootfs instances running a release below v0.29.0 without an explicit operator override? (The ruling accepts a box lagging its channel.)
5. Binary rows, static sites and existing apps: does anything on this branch change their behaviour, their wakes, swaps, moves or create door, beyond the reads the per-task reviews accepted?
6. Mixed versions: a v0.29.0 console with older boxes, and v0.29.0 boxes with an older console. Do older boxes ignore rootfs rows safely? Can an older console write anything a v0.29.0 box misreads?

## Round 2

Earlier rounds: `docs/superpowers/notes/branch-review-rootfs-apps-3-r1.md`. Fix wave 1 commits: d35fcb1f (rootfs spawn keeps the swap tier), 6189a9db (lifetime-scoped first-boot marker beside the replica; fresh wake reads it, first boot writes it create-only before start; local pending file), 3c087d8e (floor bound to the judged pointer ETag; override forwarded on the unreserved rollback), ceea6353 (console refuses a rootfs create unless every fresh active box of the placement reports a release >= v0.29.0; box Reconcile leaves a runtime-less record of a rootfs-kind app unmaterialized), 46cd42f2 (census). Controller rulings for these are in the fix commits' messages. Accepted, do not re-raise: old boxes that are stale at create time or join a placement later; a marker written then box lost before serving needs an operator to delete the marker.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family (the invariant or trust boundary it breaks). End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
