# Review brief: branch retire-app-lock-407, round 1 of 3

Repo carlos/platform, branch `retire-app-lock-407`, commit named in the
prompt (the tip that adds this brief).
Under review: the diff `origin/main...HEAD` (console-only: internal/console).
Authorities: discussion #407 (the gap), the canary-retire guard as merged
on main (`handleRetireCanary` and `channelHosts` in
`internal/console/server.go`; `retireUnsettled`, `recordStamps` in
`internal/console/remoteinstances.go`), and the app lock as merged
(`keyedLocks`, `lockApp` and its lock order in `internal/console/applocks.go`;
`withAppHost`/`lockAppHost` in `internal/console/lifetimes.go`).
Do not review against unmerged branches; if this work needs one, say so as
a P1 and stop. A sibling branch, `retire-window-all-deletes-415`, is NOT an
authority here.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul accepted the canary-retire guard and its 15-minute window on
  2026-10-25 (#280), with an app lock to follow (#407). This branch is that
  lock. Report only mechanisms that fail to honour it.
- The lock is in-process (`keyedLocks`): "one console per deployment
  bucket" is the deployment assumption written in `applocks.go`. Do not ask
  for a bucket-level lock.
- Box-side record writers are out of scope (boxes do not write instance
  records except through hostops, which belongs to the shelved claims
  work and is inert). Say so if you find one that is live.
- A create or channel change that waits for the retire and lands after the
  pointer is gone is the accepted outcome (the create door already allows
  an instance on an unpromoted channel).

## What to check

1. **The claim.** Between the retire's final re-list (`recordStamps`
   "after") and its `DeleteIfMatch` of the pointer, no console write that
   could add a follower of a channel can land: a record create (instance
   or sidecar), or a record write that changes its channel. Writes that
   leave the channel as it was (moves, seed and run state, asset
   generations, tombstones, deletes) cannot add a follower and are out of
   the invariant on purpose. Find any console path that creates a record
   or sets its channel without holding `s.lockApp` for that record's
   account and app, with file:line. Lifetime paths hold it through
   `withAppHost`; the others through `withRecordLock`
   (`internal/console/recordlock.go`).
2. **Deadlocks.** `lockApp` is not reentrant. For each newly locked writer
   (`createRecordMarked`, `createSidecarMarked`, each `withRecordLock`
   call site, the retire), check every caller chain for a
   lockApp of the same app already held, and the lock order (account, then
   app, then hostname) against every other holder. Also check that nothing
   inside the retire's locked section (`appMutation`, `recordStamps`, the
   pointer `Get` and `DeleteIfMatch`, `retireBeforeDeleteHook`) can take
   the same app lock.
3. **Hold time.** The retire holds the lock across two bucket listings, a
   Get and a delete; creates hold it across the hostname-history mark and
   the write. Is any of that unbounded (a context without a deadline)?
4. **The witness** (`internal/console/record_write_lock_test.go`, installed
   by `newConsoleFixtureWith`): does it fail a test whose console code
   creates a record, or changes a record's channel, without the app lock
   held (`followerWrite` compares the body's channel with the stored one)? Can `consoleCaller`
   misclassify a console write as the test's own? `held` reports the lock
   held by anyone: is that a hole in practice?
5. **The record-write census (9B8).** `internal/provision/retire_app_lock_407_census_test.go`
   re-pins ten console units with the classes they had; each keeps its own
   provision call, now inside `withRecordLock`. You decide it (AGENTS.md,
   "The census", and #280 2026-10-26: the reviewer decides every class).
   Give a verdict per unit, approve or reject, citing the lines. The
   root-read census does not apply: `internal/console` is outside its
   scope since C2 (7c9e9d6a), and `TestPlan14RootReadCensus` passes.
6. **The test** (`TestRetireSerialisesWithFollowerWrites`): does it fail on
   main's code for the stated reason, and pass here for the right one?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
