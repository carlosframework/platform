# Demo disk bound: plan task 1 results (2026-11-29)

Plan: `docs/superpowers/plans/2026-11-29-demo-disk-bound.md`, task 1. Spec:
`docs/superpowers/specs/2026-11-29-demo-disk-bound-design.md` (W2, W3, W11,
decisions 2 to 13).

**Verdict: PASS, with Paul's cut option (a) (2026-11-29).**

- The first runs stopped on one decisive fact: a clean shutdown with the
  demo disk active left a busy-unmount error and the loop device still
  attached (W2, last bullet). It failed the same way in three runs.
- Paul chose option (a): the phase-2 helper stays active
  (`RemainAfterExit=yes`), and its `ExecStop=` unmounts both probe tmpfs.
- The re-run with that unit passed twice (see "Re-run with option (a)").
  Every other fact passed before and again in both re-runs.
- The spec is now rev 4.2, and the plan carries the corrections.

Prototype code (not production, `-tags rootrunner`):
`internal/host/demodisk_task1_rootrunner_linux_test.go`.

## Scopes used, and every instance

All within Paul's three approved scopes (2026-11-29).

1. **Root runner** (dev account 640012953448, profile kass, eu-west-1).
   Before the first run: no running `purpose=plan14-root-runner` instance
   (one terminated, i-024f69dffa34d5807, not mine). After the last run: no
   running instance. All nine I launched (seven, then two for the re-run)
   were terminated by the script; none leaked. Before and after the re-run,
   no runner instance was running.

   | Run | Instance | What | Result |
   |---|---|---|---|
   | A1 20261129T224206-c4ee3f | i-055f61bca2894465c | reboot pair | prototype bug (`/etc/sysusers.d` absent) |
   | B1 20261129T224517-f207df | i-00bb3ade9908d6c0e | gVisor + legacy walk | legacy walk measured; gVisor stopped on a prototype parser bug |
   | A2 20261129T224701-2d92dc | i-03e75ccefb7855431 | reboot pair | same parser bug |
   | A3 20261129T225150-6d4bdd | i-07276878773e444ad | reboot pair | **shutdown FAIL**; probe/native/purge hit a prototype `/run` fill |
   | B2 20261129T225305-b98eb5 | i-09ec0fb83454f77f4 | gVisor | gVisor facts recorded |
   | A4 20261129T225855-97a76b | i-0f33ac609ce4e2523 | reboot pair | **shutdown FAIL** again; native and W3 recorded |
   | A5 20261129T230311-4697f6 | i-0127020dd0b78d517 | reboot pair | **shutdown FAIL** again; everything else PASS |
   | A6 20261129T232728-674129 | i-02dfb42c1de1fc91a | reboot pair, option (a) | **all PASS**, shutdown clean |
   | A7 20261129T233028-32e222 | i-00c5af1429af51e62 | reboot pair, option (a) | **all PASS**, shutdown clean |

   Full logs: `s3://carlos-dev-640012953448/root-runner/<run>/`.

   The parser bug: `dumpe2fs -h` (e2fsprogs 1.47.2) labels the journal
   `Total journal size: 32M`, not `Journal size`. Slice 4's `CheckFormat`
   must read that label.

2. **Dev demo box** (box-1, i-05789ae978ebf2608, profile kass): one
   throwaway demo created and purged through the real generated control
   unit (W11 below). Otherwise read-only SSM only.
3. **Flagship demo box** (i-035b5187c5e5cc879, profile keymail): read-only
   SSM only (`df -B1`, `df -i`, `lsblk`, `stat -f`, `du` of the version
   store and build trees, `command -v`, `dpkg-query`, `ls /dev/loop*`,
   `losetup -a`, `systemctl --version`, `systemctl cat` and `show` of
   control and the edge, unit listing, `grep` of four host.env keys). No
   writes, restarts or config changes.

## Fact table

| # | Fact | Verdict | Evidence |
|---|---|---|---|
| 1a | Pinned `mkfs` makes the pinned format | PASS | exit 0 in 9 ms; every stable field exact; exactly the 13 features; state clean |
| 1b | Image fully reserved | PASS | size 4,294,967,296, allocated 4,294,971,392 |
| 1c | `systemd-analyze verify`: no cycle | PASS | no output for the unit set or `default.target`; no cycle lines in the boot journal |
| 1d | Boot order (D6) | PASS | phase 1 done 3,758,402 us, tmpfiles starts 3,761,804; view up 4,105,603, phase 2 starts 4,118,422; phase 2 done 4,208,042, control 12,791,966, agent 12,916,647 |
| 1e | Receipt (D10) and `f_blocks` beside the superblock | PASS | Block count 1,048,576; `statfs` f_blocks 1,023,920 (overhead clusters 24,656) |
| 1f | D11 comparison inside the generated control unit | PASS | `mounted` at boot; all four mounts equal the receipt; disk dev 1792 vs `/data` 66305 |
| 1g | D11 comparison inside the agent unit | PASS | `mounted` at boot, uid 999, same fields |
| 1h | Each refusal case, control and agent separately | PASS | table below |
| 1i | Native demo sees data and run dirs on the demo disk and run tmpfs | PASS | data dev 1792 (receipt 1792), run dev = run tmpfs; both writable |
| 1j | gVisor demo, same | PASS | `<host>.db` and `-wal` dev 1792 = demo disk; `app.sock` dev 60 = run tmpfs; guest write and integrity ok |
| 1k | Probe units see both probe tmpfs | PASS | native probe: `symlink-eloop` fails only when the data probe tmpfs is full; gVisor probe: `host-socket` fails only when the run probe tmpfs is full |
| 1l | Clean shutdown: no busy unmount, no loop device | FAIL as specified (three runs); **PASS with option (a)** (two runs) | below |
| 2 | W3 native `/tmp` and `/var/tmp` | PASS, with a note | below |
| 3a | W11 on the dev demo box | PASS | below |
| 3b | W11 on the root runner, disk mounted | PASS | 9 of 9 removals ok, nothing left; 209 inodes back on the demo disk, 3 on the run tmpfs |
| 4 | Legacy geometry and control's memory | recorded | below |
| 5 | Facts the slices need | recorded | below |
| - | Helper rerun while mounted | PASS | no `dumpe2fs` or `e2fsck` call, still one loop device, receipt byte-identical |
| - | Generated control unit, prototype vs flagship | identical | `claimUnitContent` output equals flagship's `systemctl cat` text (blank lines aside) |

## 1. W2 on the root runner

The runner is stock Debian 13 arm64: kernel 6.12.96+deb13-cloud-arm64,
systemd 257.13-1~deb13u1, e2fsprogs 1.47.2-3+b11, util-linux 2.41. The
prototype installs the real units from `unitsFS` and the generated control
unit from `claimUnitContent` (demo box, build worker). It adds the two
prototype helper units, which carry D6's lines exactly, and swaps only the
`ExecStart=` of control and the edge, through a drop-in, for a check verb
in the same binary. Each unit keeps its own namespace settings.

**The image.** The exact pinned command runs with `MKE2FS_CONFIG=/dev/null`.
mke2fs prints "Your mke2fs.conf file does not define the ext4 filesystem
type", and `-F` carries on (exit 0). The 4 GiB image is fallocated first.
`dumpe2fs -h` shows:

- block size 4096, block count 1,048,576, inode count 262,144, inode size 256;
- reserved 0, blocks per group 32,768, inodes per group 8,192;
- total journal size 32M, label `carlos-demo`, state clean;
- features exactly `has_journal ext_attr dir_index filetype extent 64bit
  flex_bg sparse_super large_file huge_file dir_nlink extra_isize
  metadata_csum`.

The full output is in the run logs, for reference only. mkfs also makes a
root-owned `lost+found` (16 KiB) at the disk root, which becomes an entry in
`/data/.instances` (see "Noticed").

**Loop and mounts.** The loop device is configured from the image
descriptor: autoclear 1, direct I/O 1, logical sector 4096,
`discard_max_bytes` set to 0. Each mount is `fsopen`/`fsmount`/`move_mount`
onto an `openat2` (no-symlinks) descriptor. All four mounts carry `f_flags`
12334: nosuid, nodev, noexec, relatime, nosymfollow, and ST_VALID (0x20).
The views and both unit namespaces report the same flags; `ProtectSystem=strict`
adds no read-only bit under `ReadWritePaths=/data`.

**Boot.** Phase 1 ran its one `dumpe2fs` and no `e2fsck`: the image was
clean at every boot, even after the busy shutdowns below. It mounted both
filesystems and wrote the receipt. tmpfiles then made `_probe` on both,
and phase 2 mounted the two probe tmpfs (`size=1M,nr_inodes=64`: 256
blocks, 64 inodes). The control and agent checks, started at boot in
their own units, both answered `mounted`.

**Refusals** (control and agent restarted for each, read separately):

| Case | Control | Agent |
|---|---|---|
| baseline | mounted | mounted |
| receipt missing | unavailable (receipt missing) | unavailable |
| receipt device wrong (dev + 1) | unavailable (`dev got 1792 receipt 1793`) | unavailable |
| one total wrong (f_blocks + 1) | unavailable | unavailable |
| one flag missing (`noexec` cleared on the run view by `mount_setattr`) | unavailable | unavailable |
| flag restored | mounted | mounted |
| store unreadable (a file where the store directory was) | unavailable (`not a directory`) | mounted: the agent never reads the store; in the design it asks control first |
| store fails its check (mode 0777) | unavailable | mounted (same reason) |
| store restored | mounted | mounted |
| image present, no mount, stale receipt | unavailable (dev, f_blocks, f_files differ: root volume seen) | unavailable |
| image present, no mount, no receipt | unavailable | unavailable |
| marker present, image missing | unavailable | unavailable |
| no image, no marker | legacy | unavailable: the prototype agent reads no door, as noted above |

After the last unmount the autoclear loop device was gone at once.

**The failure: clean shutdown.** The reboot between phase 1 and phase 2
ran with the disk, the views and both probe tmpfs mounted. A3, A4 and A5 all
show the same journal:

```
Unmounting data-instances.mount ...
umount: /data/instances: target is busy.
Failed unmounting data-instances.mount - carlos instance data (bind, nosymfollow).
umount: /run/carlos/instances: target is busy.
Failed unmounting run-carlos-instances.mount ...
(7 s later, at umount.target)
Unmounting data-instances-_probe.mount ...
```

The shutdown witness is a unit ordered to stop after all four mounts. It
found `/dev/loop0` still backing `demo.img`, with `/data/instances` and
`/run/carlos/instances` still mounted.

Cause, from `systemctl show` on the booted system: the dynamic mount unit
`data-instances-_probe.mount` has `RequiresMountsFor=/data/instances` but
no `After=data-instances.mount`, and likewise for the run side. So the views'
stop jobs run as soon as the edge and control have stopped, while the
probe tmpfs is still on top of them. The final unmount and loop detach are
left to systemd-shutdown. No damage was seen: every next boot found the
image clean. Still, the fact the plan made decisive does not hold with
D6's units as written.

A second finding, from the same mount table: the probe tmpfs mounted on
the view path also appears at the raw path, as `/data/.instances/_probe`
(`data-.instances-_probe.mount`). The view and the raw directory are bind
peers with shared propagation, so a mount on either shows on both. D8's
sentence "a mount on the raw `_probe` would not show through them" is
therefore wrong in both directions. That is harmless to the probe, but it
means decision 9's "underlying directory" check and §8's look under the
views see a mount there.

**Cut options put to Paul** (he chose (a), 2026-11-29):

- (a) Make phase 2 `RemainAfterExit=yes` with an `ExecStop=` that unmounts
  both probe tmpfs. It is already `After=` the views, so its stop runs
  before theirs. Then re-run W2's shutdown witness.
- (b) Give the probe tmpfs real `.mount` units with explicit `After=` and
  `Before=` lines. This loses decision 8's mount-by-descriptor.
- (c) Mount the probe tmpfs somewhere other than on top of the views (spec
  change to decision 8).

### Re-run with option (a)

The phase-2 unit became `Type=oneshot`, `RemainAfterExit=yes`,
`ExecStart=... __dd-phase2`, `ExecStop=... __dd-phase2-stop`. The stop
unmounts `/data/instances/_probe` and `/run/carlos/instances/_probe` and
skips a path that is not a mount root. All other lines are unchanged, and
mount-by-descriptor is kept. The witness was tightened at the same time.
It requires:

- no "target is busy", "Failed unmounting" or "Failed with result" line in
  the shutdown journal;
- the stop verb's log showing both unmounts ok and 0 probe mounts left in
  the host namespace;
- a shutdown witness, ordered after all four mounts' stop jobs, that sees
  no loop device for `demo.img` and no demo mount;
- a next boot whose phase 1 ran no `e2fsck` and mounted the disk.

Both runs, A6 (i-02dfb42c1de1fc91a) and A7 (i-00c5af1429af51e62), passed
all of it, and both instances were terminated. Every phase-2 subtest passed
in both runs: boot, rerun, probe, native, purge and refusals. A6's shutdown
journal shows the order:

```
Stopping carlos-demo-probe-space.service ...
__dd-phase2-stop: stop: umount /data/instances/_probe: <nil>
__dd-phase2-stop: stop: umount /run/carlos/instances/_probe: <nil>
Unmounted data-.instances-_probe.mount     (the propagated copy goes too)
Unmounted data-instances-_probe.mount
Stopped carlos-demo-probe-space.service
Unmounted data-instances.mount / run-carlos-instances.mount
(at umount.target) EXT4-fs (loop0): unmounting filesystem; Unmounted data-.instances.mount
Stopping carlos-dd-shutdown-witness.service   -> losetup -a: empty, no demo mounts
```

The witness found the loop device already gone (it waited 0 quarter
seconds). A7 shows the same order and the same empty witness.

## 2. W3: native temporary directories

Native demo under the real template, the real demo drop-in and the real
trampoline (`instance-exec run`), on the runner with the disk mounted:

| | `/tmp` | `/var/tmp` |
|---|---|---|
| `PrivateTmp=yes` (today) | host `/tmp/systemd-private-.../tmp` (host `/tmp` is a tmpfs) | host `/var/tmp/systemd-private-.../tmp` on the **root volume** (ext4 `/dev/nvme0n1p1`), writable despite the drop-in's `TemporaryFileSystem=/var:ro` |
| `PrivateTmp=disconnected` | one private tmpfs, `size=190352k`, 409,600 inodes, mode 700 | the same tmpfs (`/var-tmp` on it), writable; the unit starts, so it composes with `/var:ro` |

So today a native demo can fill the root volume through `/var/tmp`, which
is what D13 closes.

Fill with `disconnected`: writing to `/var/tmp` stopped with ENOSPC at
194,920,448 bytes, which is the tmpfs size. The unit's memory peak was
234.6M under `MemoryMax=256M`, and the unit exited cleanly. The host's
`/var/tmp` free blocks dropped by 8 KiB at most during the run (noise), and
`du` stayed at 0. The host does not grow.

One nuance: the write never got past the memory cap. systemd sizes the
private tmpfs at about 10% of RAM (186 MiB on a 2 GB t4g.small), which is
below the 256 MiB cap.

For slice 2: `systemctl show -p PrivateTmp` prints `yes` for both modes.
The mode is in `PrivateTmpEx=` (`connected` or `disconnected`), so
`assertDemoUnit` must read `PrivateTmpEx`.

## 3. W11: purge from the generated control unit

**Dev demo box.** The effective unit's `ReadWritePaths` are
`/var/lib/carlos-demo-builds /data /run/carlos/instances /opt/carlos/live
/opt/carlos/versions /var/lib/carlos-release/private /run/carlos-control
/run/systemd/system -/var/lib/carlos/oci-rootfs`, with
`ProtectSystem=strict` and `PrivateTmp=yes`. There are no drop-ins, and the
unit text is identical to the flagship's. The box runs v0.44.0 in gVisor
mode.

1. 22:25:21Z: created `grand-cloud-71` (POST `/api/demo/apps`, the repo's
   `internal/console/testdata/demo` starter). Building at 22:25:25, live
   at 22:25:45, HTTP 200.
2. Present before the purge:
   - the data dir with `.db`, `-wal`, `-shm`, `.db.assigned`, `.env` and
     `launch.run.json`;
   - the run dir with `app.sock` and `app.sock.control`;
   - `exe/<host>`, the live link, the OCI rootfs and bundle;
   - the gVisor unit and slice;
   - the version `v0.0.0-demo.1/bad/tmp-demo-grand-cloud-71` (17,626,831
     bytes) and its manifest.
3. 22:26:01Z: `carlos system demos takedown --host grand-cloud-71.dev.trycarlos.com`
   against the dev console. The unit stopped at 22:26:02. The first cleanup
   attempt logged `DEMO-POLICY` (status not yet `releasing`, the same as on
   2026-11-09), and the retry ran at about 22:26:40.
4. `takedown-status` showed `Cleanup: Complete` at about 22:31:30. The demo
   URL answers 404.
5. After: every path above is absent; units, slice and version are gone; the
   version store is 0 bytes and root-volume use is back to 4,471,881,728
   bytes.
6. The only leftover is `/data/programs/grand-cloud-71.dev.trycarlos.com.json`,
   the known minor from 2026-11-09, which is not one of purge's removals.

On this box demos still live on the root volume, so this exercises the
generated unit's permissions, not the demo disk.

**Root runner, disk mounted.** The control unit's `ExecStart=` was swapped
for purge's own removal sequence. It ran inside the real
`instanceDemoPurgeGuard` (root release lock and adoption lock under `/data`;
no guard error) and called the same `instancefs` calls in today's order:

- the three DB names;
- the data dir on the demo disk;
- the run dir on the run tmpfs;
- `exe/<id>`;
- the live link;
- the version and its manifest.

All nine returned ok and nothing was left behind. The demo disk got its
inodes back (261,917 to 262,126) and the run tmpfs too (8,183 to 8,186).
`/data/.instances` is a submount of the writable `/data` there.

## 4. Legacy geometry and control's memory (slice 3)

- Root volume `statfs` on both demo boxes: f_files 1,957,888; f_ffree
  1,886,933 (flagship) and 1,823,749 (dev).
- Control's effective `MemoryMax` is 1 GiB (1,073,741,824) with
  `GOMEMLIMIT=768MiB` on both boxes, because both run the build worker.
- The formula: 16 B × 1,957,888 = 31,326,208 bytes (29.9 MiB). That is
  under half of 1 GiB, and under half of the 256 MiB default too. By the
  plan's rule, the walk may also replace today's removal on the legacy root
  volume.
- Measured on the runner, with a prototype unlink-only walk on an ext4 of
  the flagship root's geometry (7,681,218 blocks, `-N 1957888`; f_files
  1,958,960), run under `MemoryMax=1G`:

  | Chain depth | Walk time | Go heap peak | Stack capacity | VmHWM | cgroup memory peak |
  |---|---|---|---|---|---|
  | 100,000 | 2.8 s | 20.0 MB | 1.9 MB (formula 1.6 MB) | 50 MB | 32.4M |
  | 300,000 | 3 min 14 s | 24.9 MB | 5.8 MB (formula 4.8 MB) | 72 MB | **1G** |

  The process's own memory is linear and matches the formula. At 300,000
  levels, though, the unit's cgroup reached its 1 GiB `MemoryMax`, and the
  walk slowed about 70-fold. That is kernel memory charged to the cgroup
  (dentries, inodes and directory blocks), not the walk's heap. It finished,
  and the chain was gone.

  Slice 3's W12-legacy says "peak memory matches the formula". That holds
  for the process but not for the cgroup. This is for Paul or slice 3's
  reviewer; it is not a task-1 stop condition.

## 5. Facts the slices need

| | Flagship demo box | Dev demo box |
|---|---|---|
| Release, sandbox | v0.44.0, systemd (auto) | v0.44.0, gVisor |
| Root volume (EBS) | 32,212,254,720 B (30 GiB) | 32,212,254,720 B (30 GiB) |
| Root filesystem size | 31,462,268,928 B | 31,462,268,928 B |
| Used / available | 2,508,738,560 / 27,569,156,096 B | 4,471,664,640 / 25,606,230,016 B |
| Inodes total / free | 1,957,888 / 1,886,933 | 1,957,888 / 1,823,749 |
| `/run` (tmpfs) | 194,920,448 B, 237,937 inodes | same size, same inodes |
| Kept builds per demo now | none: 0 demos, version store 0 B | none at rest; the one throwaway demo held 17,626,831 B (one version) |
| Demo build concurrency | 1 (build worker on) | 1 (build worker on) |
| e2fsprogs | 1.47.2-3+b12; `mkfs.ext4`, `e2fsck`, `dumpe2fs` under `/usr/sbin` | same |
| Loop | module (`CONFIG_BLK_DEV_LOOP=m`), `max_loop` 8, `/dev/loop0-7`, none in use | same |
| systemd | 257.13-1~deb13u1 | same |
| Only demos | yes: `/data/.instances` holds only `_probe`, no flat instance DB, no non-demo instance unit | yes (old failed demo units only) |

The capacity sum (spec §10) for the flagship root volume, today:

- demo disk 4 GiB;
- claim scratch 768 MiB;
- `DiskFloor` max(1 GiB, 10% of 29.3 GiB) = 2.93 GiB;
- total about 7.7 GiB, against 25.7 GiB available.

The spec's worst case of 1,952 MiB of staged builds for each of 20 demos
(38.1 GiB) does not fit beside it. That is unchanged until slice 1's bounded
retention lands.

## Noticed, not fixed

- `lost+found` (root, 0700, 16 KiB) sits at the root of the demo disk,
  so it is an entry of `/data/.instances`. Task 2's consumer audit should
  check the layout pass, the readiness sweep and the look under the views
  for an unexpected non-host entry.
- The `needs_recovery` bit is set on the mounted image, as the plan
  expects. The receipt's `f_flags` include ST_VALID (0x20).
- On the runner, the native demo's `/var/tmp` with `PrivateTmp=yes` is
  mounted without `nodev`.
