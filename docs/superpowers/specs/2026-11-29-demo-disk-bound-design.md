# Demo disk bound (F5): design

Status: **Approved by Paul 2026-11-29 (rev 4.1); rev 4.2 records plan task 1's corrections, with Paul's option (a)**, with all six recommended
answers in §15. Plan: `docs/superpowers/plans/2026-11-29-demo-disk-bound.md`.
Discussion: amadan carlos/platform #1096
(the gVisor audit's follow-up list). Branch `design-demo-disk-bound`, cut
from `origin/main` at 4799995f7. Line citations are to that commit.

Asked for by the gVisor flagship-demos plan
(`docs/superpowers/plans/2026-11-16-gvisor-flagship-demos.md`, section
"Cut: per-demo disk bound (F5) gets its own design"). The finding is F5 of
Fable's audit at 3793aa49 (`~/.cache/sec-review-20261116/fable-gvisor-report.md`
on docs-t1): one demo can fill the root volume or `/run`, and then bundle
and drop-in writes fail box-wide. Everything not quoted from the plan, the
audit or Paul is the designer's call.

Authorities, all merged: the gVisor demos design
(`2026-11-08-gvisor-demos-design.md`, rev 5.5), the agent /start demo
design (`2026-11-02-agent-start-demo-design.md`), the isolated-exec layout
(`data-instances.mount`, `internal/layout`), and the claim snapshot's
scratch disk (`internal/instancectl/demo_snapshot_disk.go`), whose loop
ext4 image this design reuses.

**Review budget:** AGENTS.md stopping rules, at most three cross-model
review rounds (Astra, since the author is Claude). All three are used.
Paul approved **one scoped fix round** after round 3: this rev 4, then a
scoped Astra check of rev 4's changes only. Nothing beyond that without
Paul.

**Review history:**

- Rev 1 (fa01230b8), Astra round 1 (`~/.cache/sec-review-20261116/reviews/F5-R1-astra.md`):
  NOT READY, 6 P1 and 4 P2, against a per-demo loop image design. Rev 2
  answered all ten.
- Rev 2 (3cfae7716), Astra round 2 (`F5-R2-astra.md`): NOT READY, 3 P1 and
  2 P2. **Stopping rule 2 fired** on "reclamation independent of tenant
  contents". **Paul's choice (2026-11-29): cut the per-demo mounted
  filesystems and simplify to one shared demo disk.** Rev 3 was that
  design.
- Rev 3 (fa0c5b7c9), Astra round 3 (`F5-R3-astra.md`), the last round: NOT
  READY, 3 P1 and 5 P2, all local; the shared-disk choice stands. All five
  round-2 findings resolved. **Paul approved one scoped fix round
  (2026-11-29)**; rev 4 answers all eight. §16 maps every finding of all
  three rounds.
- Rev 4 (c7dc7a04e), Astra's scoped check (`F5-R4check-astra.md`): READY
  AFTER FIXES. Seven round-3 items resolved, R3-8 partly (one P2), no new
  P1. **Rev 4.1** applies that P2 without reopening review (§7.6, §14 W4,
  §16).
- Rounds used: 3 of 3, plus Paul's scoped check of rev 4. Review is
  closed.
- **Rev 4.2** (2026-11-29, no review round): plan task 1's measured
  corrections, with Paul's choice of cut option (a). Decisions 6, 8, 9 and
  13 and §8 change; see "Task 1 corrections" in §15.

## 1. What a user gets, and when

A demo that writes too much can no longer hurt the box. Its writes land on
one fixed-size demo disk that holds every demo's data, so the root volume,
the registry, the agent, the readiness probe, builds, claim exports and
every other service keep working whatever the demos do. Today the same
demo can fill the root volume or `/run` and take the whole box down, with
no warning when it is `/run` or the inodes.

**The cost, stated plainly:** the demos share that disk. One demo can fill
it and stop the other demos on the box from writing or waking until it
expires or an operator takes it down. The box and its other services are
protected; demos are not protected from each other. §7.6 says how that is
noticed and cleared through the CLI.

Visible first (slice 1): `carlos status` on a demo box and the existing
disk alert cover inodes as well as blocks, and `/run`. Then (slice 2): the
demo disk and the demo run tmpfs, reported the same way and in
`carlos system demos status`.

Switch-on: slice 2 is live on a demo box (`CARLOS_DEMO_BOX=1`) from the
reboot in its flagship window (§13), and on the dev demo box first.
Non-demo boxes run none of it.

## 2. The problem, from the code

Where a demo can write, and what bounds it today:

| Where | Backed by | Bound today | Survives the demo's stop? |
|---|---|---|---|
| `/data/instances/<iid>` (data dir) | root volume (ext4) | none | yes |
| `/run/carlos/instances/<iid>` (run dir) | the box's `/run` tmpfs | the unit's memory cap, per run | yes |
| guest `/tmp`, `/dev/shm`, `/dev` (gVisor) | sentry memory | unit memory cap; `/dev/shm` and `/dev` 64 MiB | no |
| `/tmp`, `/var/tmp` (native, `PrivateTmp=yes`) | the host's `/tmp` and `/var/tmp` | none on `/var/tmp` during a run | no |
| build workspace | per-build tmpfs (`internal/demobuild/unit.go:149`) | 512 MiB | no |
| build outputs in the version store | root volume | 32 MiB each, 1 initial build plus 60 updates per demo (`internal/demo/config.go:15`, `internal/console/demo_store.go:513`) | until purge |
| claim snapshot scratch | per-export loop ext4 (`demo_snapshot_disk.go:28`) | 768 MiB | no |

The runtime doors this design closes:

1. **`/data` blocks and inodes.** Every instance directory, the registry,
   the activator's state and litestream's shadow WAL share the root volume
   (`internal/instancectl/hardening.go:539`). The start floor (`DiskFloor`)
   refuses new starts but never stops a writer, and the disk alert
   (`internal/host/probes.go:214`, `readDiskFrac`) reads free blocks only,
   so millions of empty files run the inode table out unseen.
2. **`/run` bytes and inodes.** Run dirs sit on the box's `/run` tmpfs (a
   few hundred MiB on a 2 GiB t4g.small). A demo's files there outlive its
   stop, so one demo woken twice can fill `/run`, and then systemd cannot
   write runtime units or drop-ins and every start on the box fails.
3. **Native `/var/tmp`.** `PrivateTmp=yes`
   (`internal/host/units/carlos-instance@.service:110`) gives a native demo
   a private directory in the host's `/var/tmp`, which systemd mounts over
   the demo drop-in's read-only `/var` (`internal/host/demo_units/demo.conf`).
   Removed at stop, but unbounded during a run.

A scanned cap was rejected by the plan: unlinked open files and fast writes
outrun a scan, and stopping a demo from root bypasses the activator's
fences (`hardening.go:539-555`). The bound has to be one the kernel
enforces on every write.

## 3. Goals and non-goals

### Goals

- No demo runtime write, by any path (unlinked open files and the gVisor
  gofer's writes included), can take bytes or inodes from the root volume,
  `/run`, or the readiness probe's working space.
- The bound refuses writes (ENOSPC); nothing is stopped for using disk.
- Same bound, same code, under native and gVisor.
- Demo data survives hibernation, wake and reboot, and stays readable for
  claim export, as today.
- Cleanup frees space on a full demo disk: it only ever unlinks and
  removes directories there, never needs a new entry.
- A full demo disk keeps builds, claim exports and purges working, is
  noticed by an alert, and is cleared by an operator through the CLI.
- No new host.env setting, no cloud API, no infra producer on the box.

### Non-goals, and the promise they narrow

- **Demos are not protected from each other** (Paul's choice; §1).
- **Build outputs are not bounded here.** One initial build and 60
  updates at up to 32 MiB each allow 1,952 MiB per demo, about 38.1 GiB for
  20 live demos, on the root volume until purge. So this design promises
  the box is safe from demos' *runtime writes*, not from every byte a demo
  can cause. The claim scratch's 768 MiB free-space check protects its
  headroom when the demo disk is made; it is not a permanent reservation
  against build outputs. §10 puts the worst case in the capacity sums and
  §15 Q4 asks for bounded retention. Plan slice 1's retention now bounds
  them at 256 MiB per demo, 5.0 GiB for 20 (§10).
- Shared pools and non-demo instances.
- Other platform-written bytes per demo (unit files, exe links, logs),
  which are small and fixed per demo; runsc's diagnostics (plan slice 3,
  F9); memory, which the unit caps already bound.

## 4. Mechanisms compared

All five were compared in rev 2 against a t4g.small with
`CARLOS_DEMO_MAX_LIVE` at 20 (`internal/demo/config.go:35`).

| | A: loop image per demo | B: project quotas (dedicated device, or inside one image) | C: one shared demo disk | D: tmpfs for run dirs | E: scanned cap |
|---|---|---|---|---|---|
| Protects the box | yes | yes | **yes** | yes (`/run`) | no (plan) |
| Protects demos from each other | yes | natively escapable: a file's owner may change its project ID from the initial user namespace, where native demos run | **no** | per-demo only if one tmpfs each | no |
| Purge | per-demo unmount, loop release and image delete: a teardown state machine that two review rounds could not close | tree walk inside a shared filesystem | **unlink and rmdir only (§7.5)** | ordinary deletion in one shared tmpfs | n/a |
| Mounts at runtime | one per demo, made and torn down while services run | none per demo | **none: mounted at boot, before every consumer** | one at boot | n/a |
| gVisor and native parity | yes | no | **yes** | yes | n/a |
| Infra | volume size | B on a device: a second device per provider | **volume size** | none | n/a |

Rev 2 recommended A. Round 2 found the reclamation family a second time,
and under stopping rule 2 Paul cut A for **C**, which keeps everything the
box needs and has no per-demo mount to tear down. B remains rejected for
the native escape.

## 5. Recommendation

**One fully reserved, pinned ext4 image holding all demo instance data,
mounted by root at boot over `/data/.instances` before anything else uses
it, plus one size- and inode-capped tmpfs over `/run/carlos/.instances` for
all demo run dirs. The readiness probe's two directories get their own
small tmpfs mounts, outside both.** Native demos get
`PrivateTmp=disconnected`. Purge on the demo disk only unlinks and removes
directories.

## 6. Decisions

1. **One demo disk, mounted where demo data already lives.** A demo box
   holds only demo instances (plan: "the flagship demo box serves nothing
   but demos"; task 1 confirms no other instance runs there). The disk is
   mounted on the raw directory `/data/.instances`, so every demo's data
   directory and the `/data/instances` view (`data-instances.mount`, a
   bind of `/data/.instances` made after it) land on it with no change to
   the layout or any path.
2. **Image store, provenance and format (kept from rev 2).** The image is
   `/var/lib/carlos-demo-disk/demo.img`, in a directory root:root 0700 on a
   root-owned ancestor chain (`/`, `/var`, `/var/lib`) that bootstrap's
   `chown -R carlos /data` (`internal/host/bootstrap.go:798`) never
   reaches. The helper opens the store with `openat2` from `/` with
   `RESOLVE_NO_SYMLINKS`, checking every component is root's and not group-
   or world-writable, and opens the image beneath it and checks it by
   `fstat`: regular file, owner root, mode 0600, link count 1, exact size.
   The loop device is configured from that descriptor (autoclear, direct
   I/O, 4 KiB logical blocks), never from a path.
3. **Pinned format, verified before every mount.** `mkfs.ext4` runs with
   `MKE2FS_CONFIG=/dev/null` and every parameter explicit: `-b 4096 -I 256
   -N <inodes> -m 0 -J size=32 -O ^resize_inode -E nodiscard,
   lazy_itable_init=0,lazy_journal_init=0,root_owner=<carlos uid>:<carlos
   gid>`, with an explicit feature list chosen in the plan and pinned in a
   test. Before every mount the helper reads the superblock (`dumpe2fs -h`)
   and checks block size, block count, inode count and size, reserved
   blocks 0, the journal and its size (`Total journal size`), and the exact feature set. These are
   superblock values; they are never compared with `statfs` (decision 10).
4. **Sizes.** Proposed: a 4 GiB image with 262,144 inodes (one per 16 KiB);
   the inode count includes every directory and platform entry, not only
   files. The inode tables (64 MiB), journal (32 MiB) and other metadata
   leave about 3.9 GiB of *allocated* data for all demos together; the plan
   measures it and status shows it. Sparse files can have a logical length
   beyond that, so the claim export keeps its own size checks on DB plus
   WAL (`internal/democlaim/source_linux.go:74,87`). Run tmpfs:
   `size=16M,nr_inodes=8192,mode=2750`, owner carlos, group carlos-sockets.
   Probe tmpfs (decision 8): `size=1M,nr_inodes=64` each. Constants in one
   place in `internal/demo`. §15 Q1.
5. **Fully reserved, and kept so.** The image is `fallocate`d whole when
   made, and only when free space on the store's filesystem (`fstatfs` on
   the store descriptor) stays at or above `DiskFloor(total)` plus the claim
   scratch (768 MiB) afterwards. The loop device's
   `queue/discard_max_bytes` is set to 0 and `fallocate` re-run at every
   mount, so Debian's weekly `fstrim` cannot quietly make the image sparse.
6. **Mounted at boot, by descriptor, by root helpers in two phases.** Both
   are oneshot root services with no namespacing options (so they act in
   the host namespace), shipped in `internal/host/units`, run by the same
   binary with two verbs.
   - `carlos-demo-disk.service` (phase 1): `DefaultDependencies=no`;
     `RequiresMountsFor=/data /var/lib /run`;
     `After=local-fs.target systemd-remount-fs.service`;
     `Before=systemd-tmpfiles-setup.service data-instances.mount
     run-carlos-instances.mount carlos-edge.service
     carlos-instance-control.service`; `Conflicts=shutdown.target`,
     `Before=shutdown.target`; `WantedBy=sysinit.target`. It does not order
     itself after `sysinit.target`, so there is no cycle with
     `systemd-tmpfiles-setup.service` (which runs before `sysinit.target`).
     It opens `/data/.instances` and `/run/carlos/.instances` with
     `openat2` and no symlinks (creating the run one as root: `/run` is
     empty at boot) and mounts the demo disk and the run tmpfs with
     `fsopen`/`fsmount`/`move_mount` onto those descriptors, with
     `nosuid,nodev,noexec,nosymfollow`. tmpfiles then gives the run
     directory its usual owner and mode and makes `_probe` on both.
   - `carlos-demo-probe-space.service` (phase 2): `DefaultDependencies=no`;
     `After=data-instances.mount run-carlos-instances.mount
     systemd-tmpfiles-setup.service`; `Before=carlos-edge.service
     carlos-instance-control.service`; the same shutdown lines and
     `WantedBy=sysinit.target`. It mounts decision 8's probe tmpfs onto the
     view paths. It is `Type=oneshot` with `RemainAfterExit=yes` and an
     `ExecStop=` (the same binary, a stop verb) that unmounts both probe
     tmpfs from the view paths, skipping a path that is not a mount root
     (Paul's option (a), 2026-11-29). Its ordering makes that stop run
     after the edge and control have stopped and before the views unmount.
     That ordering has to be written here: systemd gives the probe tmpfs's
     own mount units `RequiresMountsFor=` the view but no `After=` on it, so
     without this stop the views unmount first and fail "target is busy"
     with the loop device still attached (task 1, three runs).
   Both mounts exist before any carlos service starts, so no service
   depends on mount propagation. At shutdown the mounts go after the
   services that use them (the instance units' `RequiresMountsFor=` and the
   views' `Before=umount.target`); the autoclear loop device is released
   at the last unmount. Task 1 witnessed boot and shutdown (W2) and that
   `systemd-analyze verify` reports no cycle: with the phase-2 stop above,
   the views unmount cleanly and the loop device is gone before the
   mounts' stop jobs finish (two runs).
7. **Activation is checked inside the helper.** No unit condition (systemd's
   `ConditionEnvironment=` does not read `host.env`). The helper opens
   `/etc/carlos/host.env` by descriptor, checks it is root's and not
   writable by others, and does nothing on a box without
   `CARLOS_DEMO_BOX=1`.
8. **The readiness probe never works on the shared disk.** The native probe
   creates a file and a symlink in `/data/instances/_probe`
   (`internal/instanceexec/probe.go:429`); the gVisor probe makes its
   socket in the probe's run directory
   (`internal/instanceexec/probe_gvisor_linux.go:73`). A full demo disk
   would fail the probe, and the builder's proof and claim export's
   `AcquireSnapshot` both require `Ready()`
   (`internal/instancectl/server.go:444`,
   `internal/demobuild/snapshot_slot.go:7`). So phase 2 mounts a small
   tmpfs, with the same four flags (`nosuid,nodev,noexec,nosymfollow`), on
   the view paths `/data/instances/_probe` and `/run/carlos/instances/_probe`,
   opened by descriptor. (The probe units bind the view paths. The view
   and the raw directory are bind peers with shared propagation, so the
   probe tmpfs mounted on the view also appears at `/data/.instances/_probe`
   and `/run/carlos/.instances/_probe`, and the phase-2 stop's unmount
   removes both copies. Task 1 measured both.) The probe's code and checks do not change: it still plants
   its file and symlink, still expects ELOOP from the `nosymfollow` it sees,
   still makes its socket, on a mount carrying exactly the flags demo
   mounts carry. What moves is only the filesystem under it. That the demo
   disk and the run tmpfs themselves carry those flags is checked before
   every demo start by decision 11, from `statfs` flags, so no property the
   probe proved for demos goes unproved.
9. **Never hide data under the mount.** Phase 1 mounts the demo disk only
   when the underlying `/data/.instances` holds nothing but `_probe` and
   empty directories (checked by descriptor); otherwise it refuses and
   reports. At a boot that follows a clean shutdown, the phase-2 stop has
   unmounted the propagated probe tmpfs, so `_probe` there is an ordinary
   empty directory. If `_probe` is itself a mount root (a previous phase 2
   mounted the probe tmpfs over a disk that was never mounted, and nothing
   unmounted it), the check counts it as the probe's and does not look
   inside it; any other entry still refuses. The disk's own root carries a
   root-owned `lost+found` that `mkfs` makes; it is on the disk, not
   underneath, and never reaches this check. That is the case at the switch while demos still live on the
   root volume (§7.8), and after a boot where the disk could not mount and
   something was written underneath (§9 F5).
10. **Recovery before mount, and a receipt with the mounted totals.** At
    boot no loop device backs the image; if one does (the helper was
    rerun), the helper verifies the existing mount instead and never runs
    `e2fsck` or makes a second association. Otherwise it runs `e2fsck -p`;
    exit 0 or 1 continues, anything else leaves the disk unmounted and
    reported (§9 F4). After mounting and checking the loop device's backing
    identity (`LOOP_GET_STATUS64` device and inode equal the image's), it
    reads `statfs` on each of its mounts (demo disk, run tmpfs, both probe
    tmpfs) and writes a receipt to `/run/carlos-demo-disk/receipt`
    (root-owned directory 0755, file 0644): for each mount, its device
    number, `f_type`, `f_bsize`, `f_blocks`, `f_files` and `f_flags`. Ext4
    reports `f_blocks` after its overhead, so these mounted totals are the
    values later checks compare against, not the superblock's. Control
    cannot issue loop ioctls (`PrivateDevices=yes`), so it never tries.
11. **One activation state, from root, never inferred.** Control answers a
    new identity-free door, `GET /demo-disk`, with exactly one of three
    states, derived from root-owned facts it reads as root:
    - `legacy`: the store opens and checks clean (decision 2), holds no
      `demo.img`, and holds no `activated` marker (a root file written at
      the first successful mount and never removed);
    - `mounted`: `demo.img` checks clean, the receipt exists, and control's
      own `statfs` of `/data/instances`, `/run/carlos/instances` and both
      probe paths, run inside its unit, equals the receipt for each mount
      and the demo disk's device differs from `/data`'s;
    - `unavailable`: anything else, including any error reading the store,
      the image or the receipt.
    The agent asks before `Restore` in every demo wake (§7.2) and proceeds
    only on `legacy` or `mounted`; on `mounted` it repeats the `statfs`
    comparison against the receipt (0644) from its own namespace. A failed
    request, a timeout, an unknown answer or a missing receipt is
    `unavailable`, never `legacy`. Control's own pre-start checks use the
    same state and refuse a demo start on anything but `legacy` or
    `mounted`, with the existing insufficient-storage answer.
12. **Floors on the right filesystems.** `diskRoom` keeps checking the root
    volume: it gets a separate root-volume path (`/data`) instead of
    reading `DataRoot`, which stays `/data/instances` because purge uses it
    (`internal/instancectl/hardening.go:566`, `server.go:397`). Without this
    the existing 1 GiB floor would apply to the 4 GiB demo disk and stop
    checking the root volume. Demo starts additionally need 5% of the demo
    disk's blocks **and** 5% of its inodes free, and 5% of the run tmpfs's
    bytes and inodes. Below that, demo starts and wakes are refused: part
    of the accepted cost.
13. **Native demos use `PrivateTmp=disconnected`.** The native demo drop-in
    (`demo.conf`) sets it, so `/tmp` and `/var/tmp` are private tmpfs,
    charged to the unit's memory and gone at stop, as the gVisor guest's
    `/tmp` is. `assertDemoUnit` reads it back from `PrivateTmpEx=`
    (`connected` or `disconnected`); `PrivateTmp=` shows `yes` for both
    modes on systemd 257. W3 verified that it composes with the drop-in's
    read-only `/var`: one private tmpfs backs both `/tmp` and `/var/tmp`.
    systemd sizes it at about 10% of RAM (186 MiB on the demo boxes), so
    writes stop there with ENOSPC, below the unit's memory cap, and the
    host's `/var/tmp` does not grow. Today, with `PrivateTmp=yes`, a native
    demo's `/var/tmp` is on the root volume and writable.
14. **Provider-neutral.** Loop devices, ext4, tmpfs and the mount API are
    Linux. The one provider-facing number is the root volume's size.

## 7. How it works

### 7.1 First mount

At the reboot that activates it (§7.8), with the image absent and
`/data/.instances` holding only `_probe` and empty directories, phase 1
checks the reservation room, creates `demo.img.new` (`O_EXCL`), allocates
it, formats it (decision 3), verifies the superblock, syncs, renames it to
`demo.img`, syncs the store, mounts as at every boot, and writes the
`activated` marker. A crash leaves `.new`, which the next run deletes; the
final name only ever holds a pinned, made filesystem.

### 7.2 Every boot, and every wake

Boot: phase 1 (decisions 6, 9, 10), then tmpfiles, the two views, phase 2
(decision 8), then the carlos services. Wake: in the activator's wake,
after the lease, the route check and the termination proof
(`wakeHostProven`, `internal/activator/activator.go:3081`) and before
`Restore` (line 3096), a demo wake asks control for the activation state
and checks its own view (decision 11); anything but `legacy` or a verified
`mounted` gives the lease back as any failed wake step does. Then control's
pre-start checks (`refuseStart`, `hardening.go:583`, and `assertDemoUnit`)
apply decisions 11 and 12. The native unit and the gVisor view
(`internal/execsandbox/view.go`) bind the same two sources as today, now
on the demo disk and the demo run tmpfs.

### 7.3 Hibernation and wake

Nothing per demo is mounted, so hibernation and wake are as today.

### 7.4 Claim export

The claim freezes the demo, then the agent opens the DB through the view
with `openat2` beneath (`internal/host/demo_claim_snapshot.go:30`), as
today, now on the demo disk. Reading needs no space. The snapshot scratch
is a separate loop image under `/var/lib/carlos-demo-snapshots` on the
root volume, and the readiness proof `AcquireSnapshot` needs no longer
depends on the demo disk (decision 8), so a full demo disk does not stop
an export (W1).

### 7.5 Purge

Purge stays in control (`purgeDemoWithJobs`,
`internal/instancectl/demo_cleanup.go:77`) in today's order: stop and prove
the demo's units gone, delete the DB files, remove the data and run
directories, then the versions (`purgeDemoVersions`, which unlinks this
host's live link before it computes pins and deletes). Two changes:

- **Deletion on a capped filesystem never creates an entry.** Today's tree
  removal (`instancefs.RemoveAllBeneath`) hoists a subtree up with
  `Renameat2` past 65,536 levels (`internal/instancefs/dirs_linux.go:315`),
  which adds a directory entry and can need a new directory block: ENOSPC
  on a full disk, every retry. On the demo disk and the run tmpfs, purge
  uses an **unlink-only walk** instead: it descends by name with `openat2`
  beneath and no symlinks, climbs back with `..`, and removes with
  `unlinkat` and `unlinkat(AT_REMOVEDIR)` only. Instead of a stack of
  names it keeps a stack of `(device, inode)` pairs, which it checks on
  every climb (a `..` that is not the recorded parent is an error, never
  success), and finds the child to remove in the parent by its inode
  number. Its depth is bounded by the filesystem's inode count, so the
  stack is at most 262,144 × 16 bytes, 4 MiB, with no hoist ever needed.
  It holds at most three descriptors, reads entries in batches, and is
  safe without the hoist's tricks because purge runs only after the
  demo's units are stopped and proved empty, so nothing changes the tree
  under it. Unlinking and removing directories on ext4 and tmpfs never
  allocate. The rule is stated once, in `instancefs`, and a guard test pins
  that this walk calls no rename and no create.
- **A planted name must not stop purge.** `RemoveBeneath` refuses a
  directory, so a demo that makes `<host>.db-wal` a directory makes every
  purge fail at that step (`demo_cleanup.go:138-143`). Each of the three
  DB names is removed with the unlink-only walk, which removes a file or a
  whole tree at that name, in the same order.

**Control may write these paths.** On a demo box control runs from the
*generated* unit, not the template: `claimUnitContent`
(`internal/host/claimunit.go:177-190`, installed by bootstrap,
`bootstrap.go:633`) adds `ReadWritePaths=/data /run/carlos/instances
/opt/carlos/live /opt/carlos/versions /var/lib/carlos-release/private` and
the `carlos-demo-snapshots` state directory. Purge's guard also takes the
adoption lock (`internal/host/claimstop_run.go:288`), under `/data`. Rev 3's
"should fail with EROFS" was wrong and is withdrawn. No permission change
is proposed; W11 verifies, on the generated unit, that a complete purge
lands on the demo disk (a submount of the writable `/data`), the run
tmpfs, and the version store.

### 7.6 When one demo fills the disk

**What happens.** Writes by every demo on the box get ENOSPC; SQLite says
"database or disk is full". Decision 12 refuses demo starts and wakes
below 5% free, so visitors to other demos may see the existing wake error.
The root volume, `/run`, the registry, the agent, control, the edge, the
readiness probe, builds, claim exports and purges are unaffected (W1).

**How it is noticed.** The disk alert (slice 1) reads the higher of blocks
used and inodes used on `/data`, `/run`, the demo disk and the demo run
tmpfs. `carlos system demos status` (and its API,
`GET /api/cli/system/demos`) gains, per demo box: the demo disk's and the
run tmpfs's bytes and inodes used and free, and a **usage table** while
either is over the alert threshold. The table lists, per demo, whether it
is awake, and then for **each of the two devices** (demo disk and run
tmpfs) four numbers: visible bytes and visible entries in its directory,
and **held allocated bytes** and **held inodes**, the space and inodes taken
by deleted files still open, which no directory shows. Held bytes find an
unlinked-open file filling either device; held inodes find a flood of
empty unlinked-open files, which holds inodes and no bytes. The agent
computes the visible numbers with the unlink-only walk's read-only twin
over each demo's directories (openat2 beneath, no symlinks, bounded by the
inode count). Root computes the held numbers by `stat`ing, never opening,
each `/proc/<pid>/fd/<n>` of the processes in each demo's cgroup, keeping
those with link count 0 whose device is the demo disk's or the run
tmpfs's (from the receipt), and per device summing allocated blocks over
**distinct** `(device, inode)` pairs and counting those pairs, so one file
open many times counts once. Under gVisor the sentry and gofer hold those
descriptors in the same cgroup. The table also shows, per device, what
the attributed numbers do not explain: the device's used bytes and inodes
less the sum of every demo's visible and held numbers.

**How an operator clears it, with the CLI only:**

1. `carlos system demos status` names the full filesystem (demo disk or run
   tmpfs) and the cause (bytes or inodes) and shows the usage table.
2. On the full device, pick the demo with the most of whatever matches
   the cause: visible bytes plus held bytes when bytes ran out, visible
   entries plus held inodes when inodes ran out.
3. `carlos system demos takedown --host <host>`. Takedown stops the demo's
   units, which releases held bytes at once, and its purge deletes its
   files.
4. Verify: `carlos system demos takedown-status --host <host>` until cleanup
   is no longer pending, then `carlos system demos status` shows the
   filesystem back above the floor. If it is not, repeat from step 1.

**Fallback, when the table does not attribute it** (the unexplained share
is most of the use, the diagnostic failed, or takedowns of the attributed
demos did not bring capacity back), still with the CLI only:

1. `carlos system demos serving off`, so nothing new arrives.
2. Held space and held inodes exist only while a process holds them, so
   take down the **awake** demos first, one at a time, largest total use
   first: `carlos system demos takedown --host <host>`, then
   `carlos system demos takedown-status --host <host>` until cleanup is no
   longer pending, then `carlos system demos status` to read the full
   device again. Stop as soon as it is back above the floor.
3. If it is still below, take down the hibernating demos the same way,
   largest visible use first.
4. Finish when `takedown-status` shows every cleanup done and
   `carlos system demos status` shows the device's free bytes and inodes
   back above the floor, measured, not assumed; then
   `carlos system demos serving on`.
5. If the box holds no demos and the device is still below the floor, the
   use is not a demo's: that is a fault for §7.7's operator path, and
   serving stays off.

Without an operator, the demo's own 24-hour expiry clears it. The runbook
carries these steps; SSM is for the failures of §7.7 only.

### 7.7 Crash recovery

- Crash while demos write: the journal replays at mount; `e2fsck -p` runs
  first (decision 10).
- `e2fsck -p` cannot repair it: the disk stays unmounted and reported,
  control answers `unavailable`, and every demo start is refused. The
  runbook keeps serving off (`carlos system demos serving off`) throughout,
  then either repairs it by hand (`e2fsck` with an operator watching, over
  SSM) or, with Paul's explicit authorization of the data loss, deletes
  `demo.img` and reboots. A fresh disk is made at that boot (the
  `activated` marker stays, so nothing in between reads as `legacy`); the
  old demos then refuse to wake, because `restoreDemoLocal` refuses a
  missing DB once a demo's remote initialization marker exists
  (`internal/activator/demo_durability.go:105-109`), and they expire or
  are taken down. Serving goes back on after the mount is verified.
- Crash while making the image: `.new` is deleted and the make repeats.

### 7.8 The switch from demos on the root volume

Before slice 2, demo data lives in `/data/.instances` on the root volume.
Mounting over it would hide that data, so decision 9 refuses until the box
holds no demo data. The release can roll as usual: until the image exists,
control answers `legacy`, nothing changes, and status says "demo disk not
active". The switch is one step in the flagship window (§13): stop new
demos (`carlos system demos serving off`), let claims in flight finish,
deal with the live demos as Paul chooses (§15 Q2), confirm every cleanup
finished (`takedown-status` for each, and the box status showing no demo
directories), reboot, check the witnesses, turn serving back on.

## 8. Consumer list

Mounting a filesystem over `/data/.instances` changes the shape for
anything that renames between it and the rest of `/data` (EXDEV) or
compares devices. Plan task 1 greps every use of `RawInstanceDir`,
`rawInstanceDir`, `NestedDBPath`, `DataRoot` and `/data/instances` and
checks each on a demo box. Known now:

| Consumer | Effect | Outcome |
|---|---|---|
| activator set-aside (`internal/activator/startrule.go:251`) | renames a local copy into `/data/.superseded` | EXDEV on a demo box; the plan proves set-aside is unreachable for demos (local-only, no replica) or refuses it for them |
| layout migration (flat to nested) | renames `/data/<host>.db` into the raw dir | demos are nested from birth; the plan confirms no demo is flat |
| control's start-time look under the bind mounts (unit comment lines 17-25) | unmounts the views in a private namespace and lists | with the probe tmpfs on the view, a plain `umount /data/instances` fails "busy" and the look would list the demo disk itself; it must unmount the probe tmpfs first (or unmount recursively), then expect the view's mountpoint directory on the root volume to be empty, as today |
| `diskRoom` (`hardening.go:566`, `DataRoot` = `/data/instances`) | statfs | gets its own root-volume path; the demo floors are separate (decision 12) |
| `readDiskFrac` (`probes.go:214`) | statfs `/data` | the root volume, as before; the demo filesystems get their own readings (§7.6) |
| purge's tree removals | `RemoveAllBeneath` | the unlink-only walk on the demo disk and run tmpfs (§7.5) |
| readiness probe (`probe.go:429`, `probe_gvisor_linux.go:73`) | writes in `_probe` | on its own tmpfs (decision 8) |
| claim census migration, offline moves | read raw dirs | refused for demos today; the plan confirms |

## 9. Failure modes

- **F1. One demo fills the demo disk, or its inodes.** The accepted cost
  (§7.6): alert, CLI takedown or expiry. The box, the probe, builds,
  claims and purges are unaffected.
- **F2. One demo fills the demo run tmpfs.** Other demos cannot create
  sockets and fail to wake until it is taken down; `/run` and the probe's
  run tmpfs are unaffected. Same alert, same clearing.
- **F3. Build outputs fill the root volume.** Not bounded here (§3). The
  root-volume floor refuses starts; the alert warns first; §15 Q4.
- **F4. The demo disk fails its check at boot.** Unmounted, reported,
  `unavailable`, demos refused; §7.7 for the operator.
- **F5. Something was written under an unmounted demo disk.** Only possible
  if a boot left the disk unmounted and a non-demo writer used
  `/data/.instances`; decision 11 keeps demo wakes from doing it. The next
  boot refuses to mount over it (decision 9), and the runbook moves it
  aside.
- **F6. `fstrim` punches holes.** Prevented by decision 5.
- **F7. The helper is missing or failed** (a roll in progress, a bad
  build). Control answers `unavailable` once the `activated` marker or the
  image exists; nothing writes demo data onto the root volume.
- **F8. No room to make the image.** The helper refuses and reports;
  control answers `legacy`; demos run as before. The volume or the size has
  to change (§15 Q1, Q3).
- **F9. A deep or hostile tree on a full disk.** The unlink-only walk
  removes it without a new entry (§7.5, W12).

## 10. What the box must provide, and capacity

On the root volume (where `/var/lib` and `/data` both live today), at 20
live demos:

- demo disk: 4 GiB, reserved (§15 Q1);
- claim scratch: 768 MiB free when the disk is made;
- `DiskFloor`: 1 GiB or 10% of the volume, whichever is larger;
- the OS, the platform, the demo toolchain and runsc: measured in task 1;
- staged build outputs: bounded by slice 1's retention at (8 + G + R) ×
  32 MiB per demo, R being the reserved trees on the box that cover a
  demo's output: 256 MiB with G = R = 0 under gVisor, 5.0 GiB for 20;
  natively about 18.1 GiB for 20 with G = 1 and one reservation a demo,
  more with more reservations; executable bytes only (plan slice 1,
  step 4);

Plan task 1 reads the flagship demo box's volume size and fills in the sum.
Growing the volume is an infra change and Paul's approval (§15 Q3).

Also: `e2fsprogs` and the loop driver (already needed by the claim
scratch); kernel 5.14 or later (Debian 13 has 6.12); systemd 256 or later
for `PrivateTmp=disconnected` (the boxes run 257). Nothing in host.env:
the sizes are code constants and the box already knows it is a demo box.

## 11. Provider boundary

Everything is a Linux feature driven from the core; no cloud API is
called, and a self-hosted demo box gets the same bound on any disk.

## 12. Census and review

Slice 2 changes the root binary and `internal/host/units`: two new root
units, new root reads (host.env by descriptor, the store and image by
descriptor, the superblock, loop status, `e2fsck` over a filesystem the
tenant shaped only through the kernel, `stat` of demo processes' fds),
control's new door and checks, and purge's unlink-only walk. The census
applies; the reviewer is from the other model family. The brief names:

- Every byte root formats, checks or mounts comes from an image in a store
  whose whole ancestor chain is root's, opened and checked by descriptor;
  neither the tenant nor the agent ever sees the image or the block
  device.
- Root mounts only onto descriptors it opened with no symlinks, at boot,
  before any carlos process runs, and never over data (decision 9).
- No `e2fsck` while a loop device backs the image; never a second
  association.
- `legacy` comes only from a clean read of root's own store; every error
  is `unavailable`.
- The held-space diagnostic `stat`s fd links and never opens them.
- The unlink-only walk never renames or creates.

Per stopping rule 3, slice 2's root work gets its own review before merge;
slice 1 is covered by the whole-branch review.

## 13. Rollout

**Slice 1: see it.** Box status and the disk alert gain inodes on `/data`
and bytes and inodes on `/run`, and read any further filesystem slice 2
adds. Small, agent-side, no census. Dev-first roll; Paul sees the numbers
on both demo boxes. It turns the plan's "accepted, uncovered" outage into a
warned one before the fix exists.

**Slice 2: bound it.**

1. **Plan task 1 settles three facts first.** Each is decisive; a failure
   stops the slice and goes to Paul.
   - *Boot-time mounts reach every service (W2).* On the disposable root
     runner with the shipped units: reboot with the demo disk active;
     `systemd-analyze verify` shows no ordering cycle; control's `GET
     /demo-disk` answers `mounted` from inside its generated unit and the
     agent's wake check passes from inside the agent (the code itself, not
     an outside look through `/proc/<pid>/root`), both comparing their
     `statfs` with the receipt; a native and a gVisor demo see their data
     and run dirs on the demo disk and the run tmpfs, and the probe units
     see the probe tmpfs. A clean shutdown leaves no busy-unmount error.
   - *Native temporary directories (W3).* In a native demo, the backing of
     `/tmp` and `/var/tmp` with `PrivateTmp=yes` and with `disconnected`
     under the demo drop-in; write past the memory cap and watch the host.
   - *Purge from the generated control unit (W11).* Inspect the effective
     generated unit and run one complete demo purge through it on the dev
     demo box, recording that every removal lands.
   The same task records the flagship box's volume size, retained build
   outputs per demo, `e2fsprogs` and loop there, and confirms only demos
   run on a demo box.
2. Build; witnesses on the root runner under both sandboxes.
3. Release; dev demo box first (gVisor), switched with §7.8's steps;
   witness there.
4. Flagship: the release at the next roll, and the switch (§7.8) in a #421
   window with the release lock holder's version (8a3d302's rules) and
   Paul's go.

Rollback: an older binary ignores the demo disk but the mounts stay until
reboot, so demos keep working. After a reboot on an older binary the demo
data sits unmounted in the image and the older binary would write new demo
data underneath; the runbook's rollback therefore turns serving off,
reverts, and does not reboot until the demos made under slice 2 have
expired, or deletes the image with Paul's authorization of the loss.

## 14. Tests and witnesses

Unit and integration tests:

- The helpers: activation from host.env; store and image checks (symlinked
  or carlos-owned ancestor, non-root, hard-linked, wrong size, non-regular
  image all refused before any loop or fsck); the `mkfs` arguments and
  environment exactly decision 3's; a superblock differing in any checked
  field refused; refusal over a non-empty underlying directory; `.new`
  cleanup; a second run a no-op; never `e2fsck` with an existing
  association; the receipt's mounted totals; the `activated` marker.
- The activation state: `legacy` only from a clean store with no image and
  no marker; `unavailable` on every read error, a missing or mismatched
  receipt, a missing image with the marker present; the agent treats a
  failed request, a timeout and an unknown answer as `unavailable`.
- `diskRoom` reads the root volume; the demo floors on blocks and on
  inodes, for the demo disk and the run tmpfs.
- The unlink-only walk: removes a file or a tree; a guard test pins that
  it calls no rename and no create; a swapped `..` is an error; a tree as
  deep as a small test filesystem's inode count removes, with the stack
  sized from that count.
- Purge: a demo that made `<host>.db-wal` a directory still purges.
- Unit-text tests pin both helper units (including `DefaultDependencies=no`
  and the ordering lines) and the native `PrivateTmp=disconnected`.

Witnesses on the root runner, native and gVisor each:

- **W1** A demo writes until ENOSPC, then creates files until no inode is
  left. Root volume and `/run` free bytes and inodes do not move. With the
  demo disk still full: the readiness probe reruns and passes, a demo
  build completes, and a claim export of another demo completes. The edge,
  agent and control keep serving; the alert fires; `carlos system demos
  status` names the cause and the demo; takedown frees the space and
  another demo wakes.
- **W2** Boot-time mounts and the activation state (task 1).
- **W3** Native `/tmp` and `/var/tmp` (task 1).
- **W4** Diagnostics, each case in its own run, each checked in
  `carlos system demos status` and cleared by the CLI steps of §7.6:
  an unlinked open file filling the demo disk (held bytes on the demo
  disk); an unlinked open file filling the run tmpfs (held bytes on the run
  tmpfs, while the demo's run directory looks empty); many empty
  unlinked-open files exhausting inodes on each device (held inodes, no
  bytes); one file opened many times (counted once). Each names the right
  demo, and takedown brings measured capacity back. The fallback is
  exercised once with the diagnostic forced to fail.
- **W5** Reboot: `e2fsck -p`, mount, receipt; a demo wakes with its data.
- **W6** A demo fills the run tmpfs: `/run` free bytes and inodes do not
  move; with it full, the probe reruns and passes, and a build and a claim
  export complete.
- **W7** A claim of a demo on the demo disk exports and the claimed app
  starts.
- **W8** `fstrim -av`: the image keeps its allocated blocks.
- **W9** The switch: refused over live demo data; done after serving off,
  confirmed cleanup and an empty box.
- **W11** Purge from the generated control unit (task 1).
- **W12** Full-disk cleanup: a demo plants a directory chain deeper than
  65,536 levels under `<host>.db-wal`, packs the top of its data directory
  so a new entry would need a new directory block, and fills the rest of
  the disk with a large file that has a second hard link elsewhere in its
  tree (so its space is freed only when the later link goes). Takedown's
  purge completes on the full disk and the space comes back.

Dev demo box after release: W1, W5, W7 and the switch.

## 15. Open questions for Paul

1. **Size of the shared demo disk.** Proposed: 4 GiB, fully reserved,
   about 3.9 GiB of allocated data for all demos together (measured by the
   plan), and 262,144 inodes, which count every file, directory and
   platform entry. About 200 MiB per demo at 20 live demos, though one demo
   can use all of it. The run tmpfs is 16 MiB and 8,192 entries for all
   demos. The claim keeps its own export size checks either way.
2. **Demos still live at the switch.** The disk cannot be mounted over live
   demo data. Choices: (a) turn serving off, let claims in flight finish,
   take down the remaining demos, confirm each cleanup finished, reboot and
   turn serving on: a few minutes without `/start`, and live demos end
   early; (b) turn serving off and wait for the box to empty, up to 24
   hours without new demos; (c) keep serving and switch whenever the box
   happens to be empty. Recommended: (a), in a quiet hour, only once
   cleanup is confirmed.
3. **Room on the flagship demo box.** The plan measures the volume. Needed
   at 20 live demos: the 4 GiB disk, 768 MiB of claim scratch, the floor
   (1 GiB or 10%), the platform, and up to 5.0 GiB of build outputs once
   retention lands (Q4). Recommended: settle Q4, then measure, then ask
   for scoped approval to grow the volume only if it still does not fit
   (or lower `CARLOS_DEMO_MAX_LIVE`).
4. **Build-output retention.** Each demo may store 61 builds of up to
   32 MiB (1,952 MiB) on the box until purge. Recommended: bounded
   retention, keeping every build a live link, a rollback or a generation
   pins and deleting the rest as each update lands, rather than fewer
   updates. A follow-up plan; until it lands, the worst case stays in the
   capacity sum.
5. **A full demo disk, as visitors see it.** When one demo fills the disk,
   every demo on the box may fail to write or to wake, showing the app's own
   errors or the existing wake error; reads are not promised to keep
   working. Builds, claim exports and the probe keep working (decision 8,
   W1). Recommended: no new page now; the alert and the CLI steps (§7.6)
   clear it. Alternative: an edge page for demos refused by the floor,
   which needs copy review.
6. **The demo disk fails its check after a crash.** Every demo on the box
   is refused until an operator acts. Recommended: serving stays off
   throughout; an operator repairs by hand; if that fails, you authorize
   deleting the disk and losing every live demo's data, and serving goes
   back on only after the new disk's mount is verified (the old demos
   cannot be reset silently; the initialization marker refuses them).

### Implementation note: who creates the image (controller ruling, plan round 1)

The image is created **only by an explicit enable step at the switch-over**
(`carlos demo-disk enable`, run in the approved window after the box is
empty), never by the boot helper. Boot only checks, recovers and mounts an
image that enable made. This implements Paul's approved switch-over (Q2
option a) and replaces §7.1's "first mount at the reboot": enable makes the
image, then the reboot mounts it. Enable is create-only: it never replaces
an existing image (plan, slice 9). Recorded 2026-11-29 on the controller's
ruling after plan round 1 (P1, activation ordering).

### Task 1 corrections (rev 4.2, 2026-11-29)

From `docs/superpowers/notes/2026-11-29-demo-disk-task1-results.md`:

- Clean shutdown failed with the phase-2 unit as first written. Paul chose
  option (a): phase 2 stays active and unmounts both probe tmpfs on stop
  (decision 6). The re-run passed twice.
- The probe tmpfs on a view also shows at the raw path (decision 8). What
  decision 9 and §8's look under the views expect is written there.
- `dumpe2fs -h` (e2fsprogs 1.47.2) labels the journal size `Total journal
  size`. That is the field the format check reads (decision 3; plan).
- `assertDemoUnit` reads `PrivateTmpEx=` (decision 13).
- `mkfs` makes a root-owned `lost+found` at the disk's root, which is an
  entry of `/data/instances`; plan task 2 audits its consumers.

### Paul's answers (2026-11-29)

All six as recommended: Q1 a 4 GiB demo disk and a 16 MiB run tmpfs; Q2
option (a), after every cleanup is confirmed; Q3 and Q4 bounded build-output
retention first, then measure, and volume growth only with his scoped
approval; Q5 no new visitor page; Q6 the failed-check path, with his
explicit OK before any data is deleted.

## 16. Round findings and where they went

### Round 1 (rev 1)

| Finding | Family | Disposition |
|---|---|---|
| P1-1 image store under agent-owned `/data` | provenance of bytes root mounts | Root-owned store, descriptor checks, reservation on the store (decisions 2, 5). |
| P1-2 1 KiB mkfs blocks vs 4 KiB loop sectors | filesystem geometry | Pinned `-b 4096` format, verified before mount (decision 3). |
| P1-3 attach after the first data writes | mount before access | The disk is mounted at boot before every consumer; the wake checks the activation state before `Restore` (decisions 6, 11). |
| P1-4 hostile filename blocks purge | reclamation | Per-demo detach cut; the part that applies to today's purge is fixed with the unlink-only walk (§7.5). |
| P1-5 boot recovery and run dirs | recovery reconstructs prerequisites | Boot mounts on parents; tmpfiles makes the rest (decision 6). |
| P1-6 `ConditionEnvironment` | helper activation | The helper reads host.env itself (decision 7). |
| P2-7 exclusive image before fsck | one owner of filesystem mutation | One image, one association made only at boot; never fsck with one present (decision 10). |
| P2-8 build outputs omitted | tenant-triggered storage | Worst case in §10, promise narrowed (§3), Q4. |
| P2-9 usable capacity | usable capacity | Restated for the shared disk (decision 4). |
| P2-10 quotas inside one image | alternatives on equal assumptions | In §4; still rejected for the native escape. |

### Round 2 (rev 2)

| Finding | Family | Disposition |
|---|---|---|
| R2-1 held-descriptor unmount keeps its target busy | reclamation | Gone with Paul's cut: nothing is unmounted at purge. |
| R2-2 tenant-changed run-dir mode refuses purge | reclamation | Gone: run dirs are plain directories in one shared tmpfs. |
| R2-3 control cannot read loop status | verification at the execution boundary | The helper checks loop identity; control and the agent compare `statfs` with the receipt inside their own units (decisions 10, 11). |
| R2-4 version deletion order | reclamation | Purge's code and order stay in control (§7.5). |
| R2-5 sparse files vs the export limit | usable capacity | "About 3.9 GiB of allocated data"; export size checks stay (decision 4). |
| Stopping rule 2 (reclamation) | | Paul cut per-demo filesystems for one shared demo disk (2026-11-29). |

### Round 3 (rev 3), answered under Paul's one scoped fix round

| Finding | Family | Disposition in rev 4 |
|---|---|---|
| R3-1 the tree removal's hoist can need a new entry on a full disk | reclamation independent of tenant contents | Unlink-only walk with an identity stack bounded by the inode count, no rename or create, pinned by a guard test; the planted DB name removed by it; full-disk witness W12 (§7.5). |
| R3-2 a full shared disk fails the probe, and with it builds and claims | platform recovery services independent of tenant capacity | The probe's two directories get their own tmpfs with the same four flags; probe code and checks unchanged; the demo filesystems' flags checked before every demo start; W1 and W6 rerun the probe and complete a build and a claim on a full disk (decision 8). |
| R3-3 the agent cannot tell legacy from required-but-unavailable | verification at the execution boundary | Control's `GET /demo-disk` gives `legacy`, `mounted` or `unavailable` from root-owned facts and an `activated` marker; every error is `unavailable`, never `legacy` (decision 11). |
| R3-4 early-boot unit dependencies | mount before consumers | `DefaultDependencies=no`, explicit mounts, `WantedBy=sysinit.target`, shutdown lines, no order after `sysinit.target`; `systemd-analyze verify` in W2 (decision 6). |
| R3-5 superblock geometry vs `statfs` totals | correct mount verification | The receipt records the mounted `statfs` totals; checks compare with those; W2 exercises it (decisions 3, 10, 11). |
| R3-6 `diskRoom` would check the demo disk, not the root volume | capacity checks target the intended filesystem | `diskRoom` gets its own root-volume path; `DataRoot` unchanged; separate demo floors on blocks and inodes (decision 12). |
| R3-7 the generated control unit already writes `/data` | review the effective execution boundary | Corrected from `claimUnitContent`; rev 3's EROFS claim and `ReadWritePaths=` proposal withdrawn; W11 runs on the generated unit (§7.5). |
| R3-8 the clearing runbook missed run, inode and held-space cases; wrong takedown syntax | operator can identify and clear the failure through the product | CLI status with a usage table including held bytes; `carlos system demos takedown --host <host>`; `takedown-status` and status as the verify step (§7.6). Scoped check of rev 4: partly resolved (P2, held space counted on the demo disk only, and in bytes only). Rev 4.1, applied without reopening review: held allocated bytes and distinct held inodes for both devices, an unexplained-use line, a CLI-only fallback ending in confirmed cleanup and measured capacity, and W4 extended to the run tmpfs and held-inode cases. |
| Q1 to Q6 notes | | Q1 inode totals include directories and platform entries; Q2 (a) only after confirmed cleanup; Q3 settle Q4 and measure before asking to grow; Q4 keeps the worst case in the sum until retention lands; Q5 now states builds, claims and the probe keep working; Q6 keeps serving off throughout and needs Paul's authorization for data loss. |
