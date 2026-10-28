# Rootfs first-boot marker: repairing an interrupted first boot

A rootfs instance must never boot with an empty database after it has
served. A box can't tell that from its own registry: a replacement box
starts with a fresh one. So the first boot of each instance lifetime
leaves a marker in the hibernate bucket, beside the replica:

    <CARLOS_HIBERNATE_PREFIX>/<host>/rootfs-initialized/<incarnation>.json

`<incarnation>` is the instance record's `incarnation` (the lifetime
number; a deleted and recreated host gets a new one, and so a new key).

## The order on a first boot

On a fresh wake with no good build, no local database and no replica, the
agent, holding the instance's lease:

1. reads the marker. Present, or unreadable: refuse, nothing placed.
2. writes it create-only, then reads it back at the key. Only that read
   back confirms it. A write conflict on its own proves nothing.
3. places the empty database and starts the instance.

A warm wake never asks the bucket.

## When an instance refuses with "no database and no replica"

The log line is `lifetime N has booted before (its first-boot marker is
there): refusing an empty boot`. There are two causes:

- **The instance served and its data is gone.**
- **The first boot was interrupted** (the agent stopped after the marker
  was confirmed). The instance may never have served. This refusal is by
  design (Paul's ruling, 2026-10-27, "refuse interrupted init"). This
  includes a first boot whose release command never passed and whose box
  was then lost: the local, partly migrated placeholder database went
  with the box, and nothing of it was replicated.

Nothing on the box or in the bucket tells these apart. An empty replica
prefix proves nothing: a first upload that fails only logs, and the
instance serves anyway; and a replica that was uploaded can be lost later.
Deleting the marker of an instance that served boots it empty, over the
owner's data.

To repair:

1. If a replica or any other copy of the database exists, restore it.
   Don't delete the marker.
2. Otherwise treat the data as lost, unless you have evidence from outside
   the box and the bucket that this lifetime never served: for example,
   the instance's owner confirms they had only just created it and never
   used it. Without that evidence, the decision is the owner's: they
   delete the instance and create it again, which gives it a new lifetime
   and a new marker key.
3. With that evidence, delete
   `<CARLOS_HIBERNATE_PREFIX>/<host>/rootfs-initialized/<incarnation>.json`
   from the bucket in `CARLOS_HIBERNATE_BUCKET`. The next request wakes the
   instance as a first boot.

The code is `internal/activator/rootfsmarker.go`.
