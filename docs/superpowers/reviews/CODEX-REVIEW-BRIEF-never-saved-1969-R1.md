# Review brief: never-saved empty start (#1969), design, round 1 of 3

Repo carlos/platform, branch `never-saved-start-1969`, the commit that adds
this file. Under review:
`docs/superpowers/specs/2026-12-14-never-saved-empty-start.md`.
It is a design. Nothing is built yet.

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code. Your job is to find a way to LOSE
DATA: any sequence in which this design lets an instance start empty while
data it wrote exists, or may exist, somewhere else.

## Fixed: do not re-argue

- Paul, ruling 42: record when an instance has never had a saved copy, let it
  start in that case, and show the owner the reason when a start is refused.
- The bar is data safety. An empty start needs positive evidence. "No replica
  found" is not evidence. Missing, unreadable or ambiguous refuses.
- `TestLabelledInstanceWithNoDatabaseAnywhereRefuses` and
  `TestMovedInstanceOnACleanBoxRefusesWithoutReplica` stay as they are.

## Code to read

- `internal/activator/startrule.go`, `backend_exec.go` (acquire, Restore,
  restorePlainStaging, Release), `wakeidentity.go` (currentWakeRoute,
  unlabelledFleetFence), `activator.go` (doWakeOnce from the lease to step 5,
  giveBack, giveBackAfterStart, cleanupFailedWake, finishStop,
  closeFleetCheckpoint), `rootfsmarker.go`, `seedplace.go`.
- `internal/lease`: `lease.go` (Acquire, Replicate, Release, RetryRelease,
  CloseProven, provenEmpty, teardownAndRelease), `createlease.go`,
  `legacytake.go`, `self.go`, `lockstate.go`, `tombstone.go`;
  `internal/hafresh/lock.go`.
- `internal/provision`: `provision.go` (Record, SetRecordRegion,
  updateRecordSeeding, the move transitions), `fleetbox.go`, `seed.go`,
  `record_sequence.go`.
- `internal/console/fleetcreate.go`, `instancelabel.go`, `fleetrelabel.go`.
- `docs/site/cli.md`, "What an instance is started with".

## What to check

1. Each link of the chain: can a clean lease, the lock field, the record flag
   or the local file exist, or survive, when data does? Think about crashes
   between any two steps, retried or late-landing PUTs, lease expiry and
   takeover, an agent restart without a reboot, and two boxes racing.
2. Every other taker or writer of the same `lock.json`, and every reader that
   treats a present lock differently from an absent one (moves, drain, delete,
   relocation, `carlos run`, db pull, hibernate verify, console). Does leaving
   an expired lock in place break any of them, or lose the evidence unsafely?
3. Mixed versions and rollback, boxes and console separately. Does an old
   writer really drop an unknown record field? Is there a record writer or a
   raw copy that keeps it? Is the residual window the document names the only
   one, and is it acceptable?
4. Region moves, fleet changes, bucket or prefix changes, a box replaced under
   the same label, a restored disk, a hostname's later lifetime.
5. "The instance's directory holds nothing but the platform's own files": is
   that decidable on the nested layout? On the flat layout, where an app can
   write elsewhere? Where else can an instance persist data on a box?
6. Whether anything that can write runs before link 2's clear or after link
   3's checks: seeds, releases, `carlos run`, interactive sessions, sidecars,
   workers.
7. The refusal in the lost-box case: is it really undecidable, or is there a
   safe answer the document missed?
8. Is there a materially simpler design with the same safety? Say so if any
   link is not worth its cost.

## Severity

- **P1**: unsafe (data can be lost, or the start rule is weakened beyond the
  invariant), or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

A P1 states its failure scenario step by step and the evidence (file:line).
Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant
it breaks. End with exactly one verdict: **READY**, **READY AFTER FIXES** or
**NOT READY** with the P1s listed.

Do not edit files. Do not spawn subagents. Do not run test suites.
