# Review brief: store write credential, phase 2 fixes, round 3 of 3 (the last)

Repo carlos/platform, branch `store-write-credential-phase2-fixes`, at the
commit named in your prompt. Main is `2cadcb43`. Under review: ONLY the
change since round 2's tip `5282e8b1` that answers it, read with
`git diff 7d18acd6..<commit>` (`7d18acd6` moved round 1's cleanup out of
`adoptHost` for the code-health ratchet, behaviour unchanged; include it if
you need it: `git diff 5282e8b1..<commit>`). Also check the design's §14
(`docs/superpowers/specs/2026-11-25-store-write-credential-design.md`)
against the code, and the census card
(`docs/superpowers/notes/census-proposal-store-write-credential-phase2-fixes.md`).

Earlier rounds of this change:
`docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-phase2-fixes-R1.md`
and `-R2.md`. Round 2 stopped under stopping rule 2: its P1 (R2 #1) was in
the family **"admission failures must remain retryable and must not poison
unattempted releases"**, the family of R1 #1; its P2 (R2 #2, the guard) was
in the family **"version changes must preserve credential retirement and
storage enforcement"**, as R1 #2 was.

## Fixed: do not re-argue

- **Paul's choice A of 2026-11-25** (relayed by the coordinator): enforce one
  abort rule in one place. An attempt the console floor refused before any
  effect, a failed floor read included, is cancelled from local state only;
  it never needs the deployment store and is never recorded as a refusal of
  a build that ran. The guard must catch a helper that returns a live-link
  path and a package-level alias of the bare swap, or the bare swap must be
  unreachable by construction. Report only mechanisms that fail to honour
  this.
- Fix 2 (the session policies) drew no finding in rounds 1 and 2; out of
  scope. Everything else from rounds 1 and 2 not named above is closed.
- The floor rule is unchanged (key existence, never the body). Phase 2 stays
  off. Never call AWS or any network service.

## What changed

- `release.AbortBeforeEffect(err, undo...)` (`internal/release/consolefloor.go`):
  for `ErrConsoleFloor` only, runs each undo (every one, even after a
  failure); any other error is returned as it is. Every `PointLive` caller
  passes its error through it: adoption (`passConfig.repointFailed`,
  `roothistory_pass.go`, with `RootHistoryPass.undo`), adoption's D1
  rollback (`adopt.go`), the D1 group (`rollback.go`), held publish and
  restore (`materializeheld.go`), repair (`namedrecovery.go`), active
  recovery (`namedrecovery_active.go`, undo `abandonRollbackCapture`), and
  root's two resumes (`rootrollback_resume.go`, `roothistory_recovery.go`,
  undo: the journal written back as it was before `Recovering`).
  `resumeRootRestart`'s deferred settle is skipped for a floor refusal.
- `RootHistoryPass.abandon` (which re-read the deployment record) is gone.
  `RootHistoryPass.undo` runs a new `Abort` hook, then
  `RootHistory.Settle(binding, id, nil)`; the host's `linkRootHistory` sets
  `Abort` beside `Prepare`, which now keeps the journal it found before its
  capture.
- The guard (`internal/release/consolefloor_guard_test.go`): the bare-swap
  rule covers every `pointLive` identifier in package release outside
  `PointLive`'s body, in any declaration, and any `go:linkname`; the
  second-door rule gains return summaries (functions returning a live-link
  path, named results, pass-through helpers), kept for `string` and
  `*os.File` results, with field access no longer carrying a live path.
- Witnesses (`internal/host/consolefloor_recovery_test.go`):
  `TestAdoptionOutageThroughTheSwapLeavesNoPoison` (production `Prepare`,
  `Abort`, history callbacks), `TestNamedActiveRecoveryOutageThroughTheSwapLeavesNoPoison`,
  `TestRootRollbackResumeOutageLeavesTheJournal`,
  `TestRootHistoryRollbackOutageLeavesTheJournal`. The author reports all
  four fail with `AbortBeforeEffect` undoing nothing and the resume's
  deferred settle ungated.

## What to check

1. Does every path where the floor can refuse after something was recorded
   for the attempt cancel it from local state only, with no deployment
   read anywhere on the cancellation path, and leave nothing root's resume,
   a later pass or the history can read as a tried or refused build? Is
   §14's claim right that the paths passing no undo record nothing before
   the swap?
2. Can an undo destroy state that is not the refused attempt's: another
   attempt's journal, a concurrent pass's capture, a history attempt begun
   by someone else, a settled prior? Locks, IDs and ordering.
3. After a refusal, does the next pass or resume actually retry the same
   build once the store answers, on every path (no lingering deadline, lock
   or unsettled attempt that blocks it)?
4. Does the guard now catch a helper returning a live-link path and a
   package-level alias of the bare swap, and is the bare-swap rule's
   completeness argument (identifier or `go:linkname`) right? Any other
   second door the scan still misses that matters?
5. Do the four witnesses exercise what they claim, with production wiring,
   and would each fail without the rule?

## Census

Give a verdict for every unit on the card and every re-pinned envelope,
in particular the units withheld in round 2: `adoptHost`,
`passConfig.repointFailed` (and `RootHistoryPass.abandon`, now removed), and
the `internal/release` envelope; also the units this change touches
(`linkRootHistory`, `type RootHistoryPass`, `resumeRootRestart`,
`resumeHistoryRestart`, `namedUnitRecovery.recover`). Reject if the change
lets root open, run, query or follow anything it did not before from a path
or input a tenant, an app or a box agent can create, write or name; if it
weakens a check root relies on; or if the diff cannot settle either.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

First, one line each for R2 #1 and R2 #2: resolved, partly, or not. Then
findings ranked P1, P2, P3, each with the problem, evidence (file:line,
verified), failure scenario, a concrete fix and its fault family. Then the
census table. End with exactly one verdict: READY, READY AFTER FIXES, or NOT
READY. This is round 3 of 3: a NOT READY also says whether the P1s share
one cause, and whether refusing the case up front or cutting the feature
would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` is fine.
