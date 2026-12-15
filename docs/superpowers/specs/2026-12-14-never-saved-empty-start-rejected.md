# Rejected: every fleet instance gets a saved copy (#1969)

**NOT READY after two review rounds; not to be built as written.** Round 2
findings: `docs/superpowers/reviews/CODEX-FINDINGS-never-saved-1969-R2.md`.
Both rounds failed on one invariant (an instance never starts empty, or from
an empty copy, over data it wrote), so stopping rule 2 applies: the choice
between refusing up front with an owner's answer, accepting a bounded loss,
or only reporting the reason is Paul's. The proposal for the first is in the
session's report; no third design is written until he has chosen.

Status: design, round 2. Paul's go for the fix is ruling 42 (2026-12-14).
Round 1 recorded evidence that an instance had never written data and let it
start empty on the strength of it. Astra found seven ways that evidence could
outlive a write (`docs/superpowers/reviews/CODEX-FINDINGS-never-saved-1969-R1.md`).
All seven are accepted. They share one cause: a new kind of proof, which
every box, build and storage change would have to keep true. This revision
drops the proof.

## Problem

A fleet instance whose record has moved (`FleetBoxMoved`: tied to a box, or
moved between boxes) starts only from a local copy kept under its current
assignment or from a replica. A binary app that never creates its database has
neither, so it never starts again after a tie, a drain, a box removal or a box
loss. The owner is not told why.

A rootfs instance does not have this problem. Its first boot places an empty
SQLite database, which is replicated like any other (`rootfsdb.go`, D7). A
demo's first boot does the same, binary apps included.

## Design

**The start rule does not change.** Not one refusal is relaxed.

**INV-S.** A fleet instance that is serving has a saved copy in the bucket. If
its app has created no database by the time it is up, the box creates an empty
one and uploads it before the wake finishes.

In `doWakeOnce`, between step 4 (the app's socket answers) and step 5
(`Replicate`), when all of these hold:

- the row is a fleet-placed binary instance on the nested layout, started
  with a database: not stateless, rootfs, demo, HA, sidecar or worker;
- `Restore` reported `fresh` on this wake: no local database, no replica, and
  the start rule allowed an empty start;
- there is still nothing at the database path;

the box places the empty database with the existing `placeEmptyDB`: written
aside, checked, then renamed into place without ever replacing anything. If
the app creates its own file first, the app's file stays and nothing is
placed. `Replicate` then treats it as any new database: it uploads a full
image and fails the wake if the upload fails (`startProtected`). So a wake
that succeeds leaves a saved copy.

After that the instance is ordinary. If the app writes to the database later,
it writes to the replicated file. Ties, drains, box removal, box loss, crashes,
older boxes, rollbacks and storage changes all work as they do for every
instance with a database, with the durability of its replication class.

Why after the app is up and not before: the app guide says the app creates its
database on boot. An app that checks "does my file exist?" at its first boot
must see that it does not.

## Cases

| Case | Answer |
|---|---|
| Ran on this release, then tied, drained, removed, crashed or its box lost | Starts from its saved copy |
| Existing instance with no saved copy, not yet tied or moved | Gets one at its next wake, then as above |
| Existing instance already tied or moved, no saved copy | Refuses, as today: nobody can be sure. The owner is told why |
| Created, never opened, then moved | See decision 1 |
| Database written but never uploaded, box lost | Refuses if no copy was ever saved; otherwise starts from the last saved copy, as every instance does |

Mixed versions: an older box restores the placed database like any other, and
never places one. Rollback needs nothing.

Not covered: the flat layout (managed fleet boxes are nested). Those rows
refuse as today.

## Decisions for Paul

1. **An instance created but never opened** has no saved copy when its box is
   drained or lost. (a) *Recommended:* the box opens each such instance once
   by itself, soon after it is created, one at a time, so it has a saved copy
   before anything can move it. The same pass covers instances already on the
   box when it upgrades. Cost: the app starts once without a visitor. (b) It
   keeps refusing, and the owner is told; nothing is lost because nothing was
   ever there, but the link stays dead until an operator acts.
2. **Files an app keeps beside its database** (`./data/blobs`) are not in the
   saved copy. That is already so for every app with a database. Today an app
   with such files and *no* database refuses to start after a move, by
   accident; with this change it starts without them. Nothing is deleted from
   the old box. *Recommended:* accept, and say it plainly in the docs.

A small compatibility risk, the same one rootfs apps have: an app that
creates its database lazily, long after boot, and then checks whether the file
exists, finds an empty one.

## What the owner sees

A refused start is reported the way a config refusal is today
(`config_refusal`: box report, console instance page, `carlos instances list`
and `show`), as `start_refusal` with a closed reason and a time, plus one event
in the app's log. Two reasons, both facts the refusing box knows:
`no_saved_copy` and `set_aside_copy`. It clears when the instance starts or
leaves the box. The text says that nothing was deleted and what to do: if the
app keeps nothing on its box, ship it with `--stateless`; otherwise keep the
old box and contact the operator. A test proves that shipping `--stateless`
brings a refused instance back, and the text names its conditions.

Docs: `carlos instances label` stops suggesting a tie before a second box is
added (the growth check asks for it only for untied `--stateless` instances);
what moves with an instance is stated once, in the fleet docs; an app with no
local database should ship `--stateless`.

## Alternatives rejected

- **Evidence of "never had data"** (round 1): needs new proof kept true
  across versions, storage changes and stateless runs, and still refuses when
  a box is lost with the instance running.
- **Place the database before the first start**, as rootfs does: breaks an app
  that checks for its file at first boot.
