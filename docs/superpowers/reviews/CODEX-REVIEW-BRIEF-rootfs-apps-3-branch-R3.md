# Review brief: whole branch rootfs-apps-3-lifecycle, round 3 of 3

Repo carlos/platform, branch `rootfs-apps-3-lifecycle`, commit e7479e5b8fc034db33f2d320f04259a6a245fe61.
Under review: the diff `origin/main...e7479e5b8fc034db33f2d320f04259a6a245fe61` (merge base bf55f29e): rootfs apps Plan 3 Group A (lifecycle: runtime column predicates, Record.Runtime, reconcile, readers, cmd environment, swaps/holds/planned wakes, start placement and wake bound, residency, declared-but-unrun processes, move refusals, the rollback floor) and Plan 4's console first slice (single-tenant setting, where a rootfs instance may run, instance create mints rootfs records, first rootfs ship refused while binary instances exist, fleet owner record). It ships as platform v0.29.0 to dev first, then serves a Rails 8 app on a dev fleet box.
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

## Round 3 (the last)

Earlier rounds: `docs/superpowers/notes/branch-review-rootfs-apps-3-r1.md` and `-r2.md`. Round 2 found: P1 database continuity (first-boot recovery can serve without a bucket marker), P1 the mixed-version guard suppresses static and upstream-backed routes, P2 the mixed-version refusal misdiagnoses.

Database continuity hit stopping rule 2. Paul ruled (2026-10-27): **refuse interrupted init**. Confirm the bucket marker (create-only PUT, then a GET) BEFORE placing the empty database; drop the local pending record entirely; a fresh wake with the marker and no replica refuses; a crash during first boot leaves the instance refused until an operator deletes its marker, with the recipe documented. This is fixed: do not propose a different protocol. Check that the code does what the ruling says, and nothing less.

Fix wave 2 commits (4ece7e51..e7479e5b):
- fb201af2: rootfsFirstBoot reads the marker, writes it create-only (WriteRootfsMarker), reads it back, and only then places the database; a CAS conflict goes to the read back and is never taken as the marker; the pending record, BeginRootfsFirstBoot, SettleRootfsFirstBoot and the warm-wake settle are gone; the operator recipe is in rootfsmarker.go and docs/superpowers/notes/rootfs-first-boot-marker.md.
- c45670c6: Reconcile's stripped-runtime backstop applies only to DerivesPaths records; witness TestRootfsAppPlainRecordsReachTheBox (console create door, then Reconcile).
- ee8c1608: rootfsReadyRefusal names the first fresh box below the floor and its release (RFS-4-C139 fleet, C140 region, copy approved). A below-floor box whose heartbeat names no release still gets C05/C06 (my call: no approved words for "no release").
- e7479e5b: census refresh.

Accepted, do not re-raise: old boxes stale at create time or joining a placement later; the interrupted-init refusal itself and its operator repair.

First give one line per P1 and P2 from rounds 1 and 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward, then add new findings. This is the last round: a P1 here goes to Paul, not to another round, so state each P1's failure scenario precisely.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family (the invariant or trust boundary it breaks). End with exactly one verdict: READY / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
