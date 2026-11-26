# Review brief: store write credential, phase 2 fixes, round 2 of 3

Repo carlos/platform, branch `store-write-credential-phase2-fixes`, at the
commit named in your prompt. Under review: the diff
`origin/main..<that commit>` (main is `2cadcb43`, phase 1). Read it with
`git diff 2cadcb43..<commit>` in this worktree; the branch is pushed to
`origin` (amadan.net).

Authorities, MERGED on main at `2cadcb43`: the design
`docs/superpowers/specs/2026-11-25-store-write-credential-design.md` §10
(the console floor), §12 (the options after code round 2) and §13 (the two
deferred P1s), and `docs/superpowers/notes/store-write-credential-followups.md`.
This branch revises §3 and §6 and adds §14; check those against the code.

You are an independent reviewer. This is a fresh review of this change
(round 1 of 3), but it fixes two P1s from the phase 1 review, so read
their findings first:

- `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-code-R2.md`
  P1: named-unit recovery (`internal/host/namedrecovery.go`,
  `namedrecovery_active.go`, through `release.StageSignedHead`) repointed a
  console with `PointLive` before `adoptHost`'s floor check ran. **Fault
  family: version changes must preserve credential retirement and storage
  enforcement (a console build from before store writers must never be
  pointed live once a writer exists).** This family has recurred three
  times (design round 3, code round 1, code round 2).
- `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-code-R3.md`
  P1: the session policy's action-family Denies left
  `s3:ListObjectAnnotations`, `s3:PutObjectAnnotation`,
  `s3:UpdateObjectEncryption` and any later S3 action open to a resource
  policy granting the session directly. **Fault family: the write-only
  credential boundary must survive resource policies granting directly to
  its session.**

## Fixed: do not re-argue

- Paul's rulings of 2026-11-25 (design §12-§13, the follow-ups note):
  fix 1 is option A, one console-floor admission that every repoint goes
  through, with a guard test and a witness per path; fix 2 is option 1,
  separate session policy documents for AWS (`NotAction`) and MinIO
  (families its STS accepts). Report only mechanisms that fail to honour
  them.
- The floor's rule is phase 1's and must not change: key existence by a
  one-key bounded listing, never reading the body; a read failure refuses.
- Phase 2 stays off: `writeCredentialsReleasedPhase` is still 1. Do not ask
  for it to be switched on.
- Everything else in phase 1 was reviewed and merged; do not re-review it.
- Never call AWS or any network service.

## What changed

**Fix 1.** `release.PointLive(ctx, floor Store, optDir, host, acct, ver,
app, running...)` asks `admitConsoleFloor` (`internal/release/consolefloor.go`)
and only then swaps through the unexported `pointLive`
(`internal/release/versions.go`). Every caller passes a store: adoption
forward and its D1 rollback (`adopt.go`), the D1 group (`rollback.go`), the
held stage and its restore (`materializeheld.go`), named-unit repair and
recovery (`internal/host/namedrecovery*.go`; recovery also asks
`release.CheckConsoleFloor` before capturing its rollback attempt), and
root's two rollback resumes (`rootrollback_resume.go`,
`roothistory_recovery.go`, through `rootRestartChecks.repointLive` and a new
`floor` accessor fed from the same cached deployment store,
`rootrestart.go`). Design §14 lists every path and the ones that do not
repoint. Guard: `TestEveryRepointPassesTheConsoleFloor`
(`internal/release/consolefloor_guard_test.go`). Witnesses:
`internal/release/consolefloor_paths_test.go`,
`internal/host/consolefloor_recovery_test.go`.

**Fix 2.** The core decides a `WriteScope` (`internal/objstore/writecred.go`)
and the provisioner seam's `MintSession` takes it. The AWS adapter renders
`awsWriteSessionPolicy` (`aws_writecred.go`): Allow the three writes on the
prefix; Deny `NotAction` the three writes on `*`; Deny `s3:*` outside the
prefix; Deny a tagged PutObject. MinIO's rendering
(`minio_writecred.go`, `minioWriteSessionPolicy`) keeps phase 1's families
and the MinIO contract runs it. Tests: `writecred_test.go` (shapes, STS
size), `writecred_policy_test.go`, `writecred_actions_test.go` (every S3
action the pinned SDK names, under a direct grant; the evaluator's
`NotAction`), `contract_writecred_test.go`, `aws_writecred_test.go`.

## What to check

1. Is there any path, in any package of the module, by which a box can
   come to run a different console build without `admitConsoleFloor`
   admitting it first? Read every caller of `PointLive`, every writer of a
   live link or of what it names, and the paths §14 says do not repoint
   (cold-wake materialize, bootstrap, `system update`/`apply`, offline
   move landing, `instancectl`'s per-instance `live/`, restarts). Can the
   staged bytes the admission judged differ from the bytes the link names
   after the swap?
2. Does the guard test actually fail on a new second door, and is its
   scan sound (files it skips, names it keys on, helpers that write a link
   for a caller)?
3. Does each witness exercise the path it names, with the control proving
   the path really repoints when the floor is absent? Is any path missing
   a witness, or a floor-read-failure case?
4. What does a refusal leave behind on each path: an attempt journal, a
   history record, a poisoned version, caps drop-ins, a unit started on
   the wrong build, a loop that never settles? Active recovery checks
   before capture; is that enough, and do root's resumes behave on retry?
5. Does the floor rule stay exactly phase 1's (no body read; a failed or
   missing store refuses a console build only; non-console programs
   admitted)?
6. On AWS's evaluation, does `awsWriteSessionPolicy` let a write
   credential do only PutObject (with multipart) and the two multipart
   calls under its prefix, with or without a resource policy granting the
   session directly, for every S3 action including ones not yet defined?
   Does `NotAction` with `Resource: "*"` break a legitimate upload (KMS is
   not used by store buckets)? Does it fit STS's 2,048-character limit?
7. Is the core/backend split honest (`provider-neutral-core`): the core
   decides the scope, each backend only renders it, no SDK in the core,
   and the MinIO document is never sent to AWS?
8. Does the evaluator test's action list really come from the pinned SDK,
   and does its `NotAction` handling match IAM's?

## Round 2

Earlier rounds of this change: `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-phase2-fixes-R1.md`
(NOT READY: P1 1, P2 2 and 3). The answer is commit `de257ed9` (after the
findings commit `55b6953f`); the census proposal was re-run after it.

- R1 #1 (P1, family "admission failures must remain retryable and must not
  poison unattempted releases"): `namedrecovery_active.go` snapshots the
  rollback journal before `captureRollback` and, on `ErrConsoleFloor` from
  `PointLive`, restores it and removes the attempt's capability
  (`abandonRollbackCapture`, `rootrollback.go`). Adoption under root history
  had the same shape (`begin`, whose `Prepare` captures root's rollback
  attempt, then `PointLive`); on `ErrConsoleFloor` it now settles the
  history attempt with no refusal (`RootHistoryPass.abandon`,
  `roothistory_pass.go`). Witnesses:
  `TestNamedActiveRecoveryFloorFailureAtTheSwapIsRetryable`,
  `TestAdoptionFloorFailureAtTheSwapIsRetryable`.
- R1 #2 (P2): the guard is now a taint scan from live-link paths to write
  destinations, through locals, path-preserving calls, directory
  descriptors, aliased imports and helpers to a fixpoint
  (`consolefloor_guard_test.go`), with a self-test for each.
- R1 #3 (P2): no-floor controls on the D1 and held witnesses;
  `TestHeldRestoreThroughPublishMeetsTheConsoleFloor` reaches `restoreLive`
  through a failed second bind.

First give one line per R1 finding: resolved, partly, or not. Carry every
unresolved or partly resolved finding forward at its current severity,
then add new findings. The verdict covers everything outstanding. If a
finding of this round is in the same fault family as R1 #1, say so: under
stopping rule 2 the author stops fixing and asks Paul.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination or
  production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete fix
and the invariant or trust boundary it breaks (its fault family; say
whether it is one of the two families named above). End with exactly one
verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` on the
packages above is fine.
