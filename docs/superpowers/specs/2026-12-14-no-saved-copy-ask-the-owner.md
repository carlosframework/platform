# No saved copy: ask the owner (#1969)

Status: **confirmed by ruling 47 (Paul, 2026-12-14): ship without
confirm-once.** `--stateless` is the only self-service way out; an app that
keeps a database and has no saved copy stays refused, and its owner contacts
support. Built on `never-saved-start-1969`. Finding numbers below are round 3's
(`docs/superpowers/reviews/CODEX-FINDINGS-never-saved-1969-R3.md`). What
changed after round 3, or while building, has had no design review: it is
listed at the end for the code reviewers.
Ruling 46 (Paul, 2026-12-14):
**ask the owner; the platform never guesses.** It replaces ruling 42's "record
it and let it start". The two rejected designs are in
`2026-12-14-never-saved-empty-start-rejected.md` and its history.

## Problem and invariant

A fleet instance whose record was tied or moved (`FleetBoxMoved`) starts only
from a local copy kept under its current assignment or from a saved copy
(replica). With neither, it is refused, for ever, and the owner is not told.

**INV: an instance never starts empty after a tie or a move unless its release
keeps no database.** Missing, unreadable or ambiguous refuses. The start rule
does not change.

## 1. The owner sees why

`emptyStartRefusal` becomes a report beside `ConfigRefusals` in the box's
private metrics: `start_refusals: [{host, account, app, created_at, box,
assignment, reason, since, last}]`, capped with a total, never in the public
feed (the dry-run leak check gets a fixture). Reasons:

- `no_saved_copy`: no replica, nothing set aside.
- `set_aside`: something is set aside on this box. Support must look at it. It
  may turn out to be empty, and the text does not promise otherwise.
- `unusable_copy`: the replica prefix is not empty, but nothing restored, or
  what was restored failed its check.

`created_at` is the record's, read under the lease, never the registry's. An
entry goes when the instance starts, its assignment changes, or nobody has
tried it for 24 hours (the `ConfigRefusals` rule). It is kept in memory, so an
agent restart loses it until the next try. The console joins it by fleet, box,
host, account, app, `created_at` and assignment, and drops it if any differs
or the heartbeat is stale or from the future. On a capped list, an instance
with no entry reads "this box has more refused instances than it can list"
(`RefusalsCapped`), never as fine (12). `carlos instances list` and the
instance page show the reason and the ways out.

## 2. Named before anything changes

**Known saved copy** means: an active box of the fleet lists the host in
`saved_copies` (`{created_at, checked_at}`), for this `created_at`, checked in
the last 26 hours, in the storage the next box reads. That is the storage of
the box the instance goes to, or, when no box is chosen yet, the one storage
of every other box, as each last reported it. A box that has never reported is
not counted; a report that cannot be read makes the answer unknown. The word
of a box that has gone silent counts until it is 26 hours old. The storage id (`lease.StoreID`) is partition,
bucket and prefix on AWS, and adds the endpoint and the effective region for a
custom endpoint; a region that cannot be resolved gives no id. The box lists a
host only after `lease.HasReplica` answered yes. Everything else is "no known
saved copy": no entry, an old box, a read error, a storage mismatch. It says a copy exists, not that it is current or
restorable, and the copy says so.

Cost: a yes is about 2 requests and is checked again daily. A no is about 11
and is checked again after 5, 10, 20, 40 and then 60 minutes. A box checks at
most 100 a minute, except in the first pass after its agent starts, which goes
on until every instance has been asked about: the list is kept in memory, and a
box back from maintenance must not read as one that knows no copies.

The reports never make a heartbeat too large to read: past its size limit it
drops the list of saved copies first, which then reads as unknown, and then
every report of this design.

An instance is **not** named if it runs as assigned copies, or if it is
certain to start stateless: no pin, manual hold or major hold, and both the
build its box says it last started (`route_serving`) and its channel's current
build have verified stateless manifests. Any doubt names it (7).

Each door computes the set under the fleet lock, before its first write. If it
is not empty it answers 409, code `no_saved_copy`, with each host and
`created_at`, and changes nothing. The CLI prints them and asks; the retry
carries that list as `accept_no_saved_copy`. An instance outside it, or one
recreated under the same name, is a 409 again.
Accepting here lets the tie or move go ahead. It does **not** let anything
start empty.

| Door | Instances judged |
|---|---|
| tie (`instances label`; the dry run lists it too) | that instance |
| drain, maintenance start, managed box remove | the drain plan (`drainBoxHeldWith`, before the mark) |
| maintenance end | the records it puts back; the accepted list is kept on the maintenance row, and a later pass leaves any other record where it is |
| detach of a box that still has records (CLI and browser), and confirming a managed box gone | records tied to it |
| add or reactivate a box (own or managed), whenever the fleet then has two or more | the fleet's untied instances |

An instance created while a managed box is being added may still be untied when
it joins (9): tying it at creation was cut. The tie door names it when its
owner ties it. A new own box's storage is not known until it joins; if it differs, every
instance on the fleet then reads as having no known saved copy (10).

Managed fleet remove already refuses while any app is placed. Moves the
platform makes by itself (a lost box, the rest of another box's drain) have no
door; those owners get section 1. Drain, remove and confirm-gone also say that
files left on a managed box are destroyed with it. An old CLI gets the 409
text, which names the instances and says to update the CLI. Without a terminal
the CLI needs `--accept-no-saved-copy` naming every one of them.

## 3. Way out 1: `--stateless`

**It must rescue an instance already refused.** With swaps off,
`doWakeOnce` reads the live build's declaration only after `Restore`
(`activator.go` ~3212), and the refusal comes from `Restore` (~3095). Fix, at
the refusal only: if `Restore` failed with `ErrNothingToRestore` and the wake
is unplanned and unpinned, take the live identity, require
`heldIdentityOK` when the instance is held, ask `askLiveExecGate` (8), then ask
`storageMode`. A verified stateless build gives the lease back and returns
`wakeModeChange`, the existing retry as a stateless wake. Anything else keeps
the refusal. The rescue leaves set-aside copies where they are, and the
stateless start restores and replicates nothing. Planned wakes (swaps on)
already decide first; tests prove both, and the declined-box repoint test
(`rolloutdeclined_test.go:519`) gains this case.

**It must be reachable from a released build.** Today
`carlos ship --from-release` refuses `--version` and `--stateless`
(`shipFromReleaseFlags`), and the manifest cannot be changed, because versions
are immutable. Fix, CLI only: allow the two flags **together**. The same
bytes and settings ship under the new version with the stateless declaration;
digests are still checked both ways. Refused: one flag without the other, the
release's own version, a release that is already stateless, a static site.
Only the binary or image is reused. No rebuild.

    carlos releases pull v12 --app shop --out release
    carlos ship --from-release release --app shop --version v12-stateless --stateless
    carlos promote --app shop v12-stateless edge

The owner's message gives these commands with the instance's app, version and
channel filled in, and the conditions: the app keeps nothing on its box,
neither a database nor files beside it, and the declaration covers every
instance on that channel. It adds a step only when the record or app needs it
(11): promote up the channels in order when the channel is not the first;
change the pin or approve the held update; tie every untied instance of the
app on a fleet of two or more boxes first (`unlabelledFleetRefusal`). If the
box is below the stateless release or the app's secrets cannot be prepared,
the existing refusals say so.

## 4. Cut: an owner confirms once

Round 3 found six P1s in it, four of them not simple (1, 2, 3, 6), and said to
cut it. One cause: the confirmation lives on the record, its use is marked in
the box's storage, and the start happens on the box. Each can change without
the others, so one confirmation could allow two starts, a start after the
instance had been moved away, or a start after it had recovered and taken new
data. A sound version needs one authority that moves and starts both go
through. That is a design of its own, not a fix to this one.

Left without a self-service way out: an app that does keep a database and has
no saved copy. It stays refused, and its message says to contact support.

## Tests (written first)

Must keep refusing: `TestMovedInstanceOnACleanBoxRefusesWithoutReplica`,
`TestLabelledInstanceWithNoDatabaseAnywhereRefuses`,
`TestFirstLabelOnServingBoxWithoutReplicaRefuses`. New: a stateless rescue with swaps off and on, tied on the serving box,
with a set-aside copy left untouched; a missing manifest hint or a refusing live gate keeps the
refusal; a held instance is rescued only on its held build; a pinned stateful
instance on a stateless channel is named; each door changes nothing on its 409; unknown is named in every way
listed; `--from-release` flag pairs, for binary and container releases.

## Docs and copy

`docs/site/cli.md`: correct the advice to tie before adding a second box (an
instance with no saved copy is refused after a tie); the new flags and
command. Paul reviews every new string before merge.

## Not covered

Files an app keeps beside its database are not saved or moved; the drain and
remove texts say so. Moving a set-aside copy back stays a support task.

"Contact support" must read right on a deployment someone hosts for
themselves, so the message adds who that is there: the people who run the
platform.

## For support: delete and create again

Tested (`TestDeleteAndCreateAgainAfterARefusedStart`,
`TestCreatedAgainWhereTheOldCopyWasSetAside`). The new instance starts empty.
The old address is gone for good once the console's hostname history is
active. Before that it can be used again, except that a box which set the old
copy aside refuses the new instance under the old name too. This stays out of
the owner's message.

## Not reviewed as a design

1. Any doubt about a pinned or held instance names it (7).
2. The live exec gate is asked before the stateless rescue (8).
3. `lease.StoreID`, and comparing it with the destination, not every box.
4. A silent box's word counts while its check is under 26 hours old. Without
   this, every detach of a dead box would name everything on it.
5. Tying new instances during a managed add was cut.
6. Records of trashed apps in a drain plan have no box entry, so they are
   always named.
