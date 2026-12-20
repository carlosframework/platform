# Review brief: edge image resizing plan 2, Task 6 (delivery, units and arming), round 3 of 3

Repo carlos/platform, branch `edge-image-resize-2`, commit 13f8933cc.
Under review: the diff `07dfe6035..13f8933cc`, which is Paul's ruling on
round 2 and round 2's P2 and P3 fixes. The next commit, 2b3ab54cd (plan 2
Task 7, acceptance tests with the real helper), is not under review.

Read first: round 2's findings
(`docs/superpowers/reviews/REVIEW-FINDINGS-image-resize-p2-t6-astra-R2.md`)
and plan 2's review log, "### Task 6", which records Paul's ruling and each
disposition. This is the last round the budget allows.

## Fixed: do not re-argue

- Everything in rounds 1 and 2's "Fixed" lists, R1 P1-1's decline included.
- **Paul's ruling (2026-12-18, stopping rule 2):** the invariant "a stored
  picture was made by the engine its variant key names" is enforced in one
  place, where the edge stores a helper's output. Every resized reply names
  its engine; a body from any engine but the one the edge armed on is
  `busy`, and nothing is stored. The installer's ordering against updates
  and rollbacks is no longer what keeps the cache right, so do not reopen
  it as such. It is still in scope if it can do something else wrong.
- A box listening when unasked for a short while (round 2's second window)
  harms nothing the ruling does not cover: an agent that is not asked never
  connects. Raise it only with a harm.

## What to check

1. **The ruling as built.** `internal/imagewire/wire.go` (a resized reply
   must carry a valid engine), `image-helper/src/wire.rs` and `main.rs`
   (the helper names `ENGINE` on every resized reply),
   `internal/edge/imagehelper.go` (`exchangeImageJob` compares before it
   reserves anything; `errImageEngine` is busy in `runImageJob`) and
   `imageserve.go` (the armed engine passed in). Is there any path where a
   body reaches the store, or a waiter, without that comparison? Is busy
   the right answer, and is metering right for such a job?
2. **The tests.** `TestImageFromAnotherEngineIsNotStored`,
   `TestHelperNamesItsEngineOnEveryPicture` (in
   `internal/imagehelper/contract_test.go`, committed in 2b3ab54cd beside
   Task 7; read it there) and the wire test's new refusal: would each fail
   without its change?
3. **Round 2's P2s.** `bootstrap.go` keeps `imageSlots` when it drops the
   refused settings (`TestBootstrapKeepsTheSlotsPastARefusedLine`);
   `ConditionPathExists=!/etc/carlos/group.json` on the installer. Is the
   condition checked before `StateDirectory=` is made, and does it leave a
   managed fleet box alone?

## Severity

As before: P1 blocks merge (unsafe, would not compile, a test fails, or it
would not work), P2 is fixed without reopening, P3 is a follow-up. A P1
states its failure scenario and evidence (file:line). Name each finding's
fault family and say if an earlier round had it.

## Output

Findings ranked P1, P2, P3, with evidence, failure scenario, fix and fault
family; which round-2 findings you mark resolved; then exactly one verdict:
**READY**, **READY AFTER FIXES** (no P1; the P2s listed) or **NOT READY**
(the P1s listed).

Do not edit files other than your findings file. Do not spawn subagents. Do
not build or run tests.
