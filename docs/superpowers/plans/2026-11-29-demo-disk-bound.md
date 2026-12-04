# Demo disk bound (F5): plan (rev 3.1)

**Goal:** on a demo box, no demo's runtime writes can take bytes or inodes from the root volume, `/run` or the readiness probe. All demo data lives on one fixed, fully reserved demo disk, and demo run dirs live on one capped tmpfs. A demo that fills either is noticed, attributed and cleared through the CLI.

**Why now:** F5 of Fable's gVisor audit (3793aa49) was cut from the gVisor flagship-demos plan (`docs/superpowers/plans/2026-11-16-gvisor-flagship-demos.md`, "Cut: per-demo disk bound (F5)") to its own design. Until this lands, the plan's "accepted, uncovered" outage stands: one demo can fill `/data`, `/run` or the inodes and take the flagship demo box down with no warning.

**Authority:** `docs/superpowers/specs/2026-11-29-demo-disk-bound-design.md`, **approved by Paul 2026-11-29 (rev 4.1)**, with all six recommended answers:
- a 4 GiB demo disk (262,144 inodes) and a 16 MiB run tmpfs (8,192 inodes);
- switch-over option (a), only after every cleanup is confirmed;
- bounded build-output retention first, then measure; volume growth only with Paul's scoped approval;
- no new visitor page;
- the failed-check path, with Paul's explicit OK before any demo data is deleted.

Section and decision numbers below (§7.5, D6) are the spec's.

**One implementation refinement of the spec, by this plan (round 1 P1):** the boot helper never creates the image. Only an explicit enable step at the switch-over creates it (slice 9). That step ships only in the release that holds every other slice. Spec §7.1's "first mount at the reboot" therefore becomes: enable makes the image, then the reboot mounts it. Nothing else in the spec changes. The spec records this as an implementation note (controller ruling, 2026-11-29).

**Review history:**
- Plan rev 1 (061665e4b), Astra round 1 (`~/.cache/sec-review-20261116/reviews/F5plan-R1-astra.md`): NOT READY, 1 P1 and 6 P2. Paul's decisions stand. Rev 2 answers all seven; the last section maps each.
- Plan rev 2 (f9382cb82), Astra round 2 (`F5plan-R2-astra.md`): NOT READY, 2 P1 and 1 P2. Seven round-1 items resolved, two partly. **Stopping rule 2 fired** on the geometry family ("reproducible, verified filesystem geometry"), which had findings in rounds 1 and 2. **Controller ruling (2026-11-29): centralize the invariant**: one format and recovery validator, used by the boot helper and every check, held by clean, dirty and already-mounted witnesses. Rev 3 applies it and answers the other two findings. The round tables at the end map each.
- Plan rev 3 (97d1534fa), Astra round 3 (`F5plan-R3-astra.md`), the last round: NOT READY, 1 P1 and 1 P2, both local. R2-1 and R2-2 resolved, R2-3 partly. **Paul (2026-11-29): fix both, then one tiny scoped Astra check.** Rev 3.1 applies the two fixes (slice 1 and slice 9).
- Rounds used: 3 of 3, plus Paul's tiny scoped check of rev 3.1. Nothing further without Paul.

**Scope:** demo boxes only (`CARLOS_DEMO_BOX=1`). Shared pools, non-demo instances and per-demo isolation between demos are out (spec §3).

## Global constraints (AGENTS.md)

- **Round limit:**
  - At most three cross-model review rounds for this plan, and separately for each slice's branch. Astra reviews Claude's work; Opus or Fable reviews Codex's.
  - A review stops at the first round with no P1. That round's P2s are applied without another round. P3s go on the branch's follow-up list. A fourth round needs Paul's go.
  - Two rounds in the same fault family stop the fixing and go to Paul with stopping rule 2's three choices.
  - Every brief and handoff carries the round history; a revision or handoff does not restart the count. Briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`.
- **Review sized to risk (rule 3):** every slice except slice 2 touches root, termination, purge, storage or activation, so each gets its own task-level review. Slice 2 is covered by its whole-branch review.
- **Census:** every slice that changes the root binary's packages or `internal/host/units` needs `make census-card`, a CLAIMS file, `make census-propose`, and an approval from the other model family, recorded on #280. That includes agent code in `internal/host` (slice 8's agent half included). Only console-package code is outside it.
- **Never review against unmerged work (rule 4):** each slice is reviewed against `main` with its predecessors merged.
- **No dormant feature (rule 5), dated:**
  - Slices 4 to 8 cannot activate anything: only slice 9's enable step can make the image.
  - The switch-on commitment: the dev demo box switches within 3 days of slice 9's release, and flagship at the first #421 window after the dev witnesses. The session lead records that date on #1096 when slice 9 merges.
  - Merging slices does not wait for a booked window. **The switch-over itself** requires a booked window, release-lock coordination with 8a3d302, and Paul's GO.
- **Something Paul can see lands first (rule 6):** slice 1 carries the inode and `/run` reporting with the retention change.
- **One session per slice (rule 7),** ending when the slice merges. After three days or three compactions, write the handoff and stop.
- **Say so before Paul asks (rule 8):** 24 hours without a merge, or rule 1 or 2 firing, gets a post on the branch's discussion and a note to Paul.
- **Branches and commits:** work lands through reviewed branches on amadan; commit subjects stay under 80 characters; never push to `main`.
- **Production infrastructure needs scoped approval:** growing a volume, and any root operation on a flagship box.
- **Operate via API and CLI.** The exceptions are the switch-over's one root command and spec §7.7's failure path, both over SSM inside an approved window.
- **Wire shapes are additive:** new status, door and receipt fields are added, never renamed, and old readers ignore them.
- **Provider-neutral core:** Linux features only, no cloud API.
- **Go here:**
  - Pure Go (`CGO_ENABLED=0`): `fsopen`, `fsmount`, `move_mount`, `LOOP_CONFIGURE` and `LOOP_GET_STATUS64` go through `golang.org/x/sys/unix`.
  - Linux-only code sits behind build tags with `_other.go` stubs, because the cross-compile gate builds darwin and windows.
  - Functions stay under 300 lines and files under 3,000.
  - Tests wait on seams, not sleeps.
  - `make code-health` passes before each push.
- **Tests:** targeted `-run` on changed packages while iterating, and the full gate once before handing a branch off. Root-runner tests compile under `-tags rootrunner`. A root-runner test may activate a disk through the internal enable function; production activation is only slice 9's verb.
- **User-facing text** (status fields, alert text, CLI output) goes through copy review, and any console surface through the UX pass, before merge.

## The pinned format (spec D3, settled here)

Task 1 and production use exactly this command. Production runs it only in slice 9's enable step.

```
MKE2FS_CONFIG=/dev/null /usr/sbin/mkfs.ext4 -q -F -t ext4 \
  -b 4096 -I 256 -N 262144 -m 0 -J size=32 -L carlos-demo \
  -O none,has_journal,ext_attr,dir_index,filetype,extent,64bit,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum \
  -E nodiscard,lazy_itable_init=0,lazy_journal_init=0,root_owner=<carlos uid>:<carlos gid> \
  <store>/demo.img.new 1048576
```

### One validator (the controller's ruling on the geometry family)

Every reading of the image or of the mounted demo filesystems goes through **one package**, `internal/demodisk`. Its functions are used by the boot helpers, enable, control's door and pre-start checks, and the agent's wake check. A guard test fails if any other package runs `dumpe2fs`, parses superblock output, or compares a receipt.

It separates three things that rev 2 mixed.

**1. Provenance and permanent geometry: `CheckFormat`.** It runs on the image file, never on a mounted or loop-associated image. It checks the descriptor checks of D2 (owner root, mode 0600, link count 1, exact size, store ancestors), then these **stable** superblock fields only:

| Field | Expected value |
|---|---|
| Block size | 4096 |
| Block count | 1048576 |
| Inode count | 262144 |
| Inode size | 256 |
| Reserved block count | 0 |
| Blocks per group | 32768 |
| Inodes per group | 8192 |
| Journal | present (`has_journal`); `Total journal size` 32M (the label `dumpe2fs -h` prints in e2fsprogs 1.47.2; task 1) |
| Filesystem volume name | carlos-demo |
| Permanent features | exactly the 13 listed in the `-O` option, after `none` |

It never compares UUIDs, hash seeds, timestamps, free block or inode counts, mount counts, the last-mounted path, or the error and check history: these change in normal use. Task 1 records one full `dumpe2fs -h` output for reference only.

**2. Recovery state: `NeedsRecovery`.** These are the fields that may legitimately differ after an unclean shutdown:
- the `needs_recovery` feature (ext4's incompat RECOVER bit, which e2fsprogs prints among the features);
- a filesystem state other than `clean`.

They are allowed **only on an image that no loop device backs** (decision 10's reconciliation finds none). Any other extra or missing feature is a format failure, never recovery.

**3. The sequence before any mount** (boot helper only; enable makes a fresh image and then runs steps 1 and 4):
1. `CheckFormat` passes, with recovery state allowed.
2. If `NeedsRecovery`, run `e2fsck -p`. Exit 0 or 1 continues; anything else leaves the disk unmounted and reported (spec §9 F4).
3. Read the superblock again.
4. `CheckClean`: `CheckFormat` with recovery state **not** allowed. That means exactly the 13 features, no `needs_recovery`, and state `clean`.
5. Mount.

**Already mounted (a helper rerun):** if a loop device backed by this image is already mounted at `/data/.instances`, the helper never runs `dumpe2fs`, never runs `e2fsck`, and never re-mounts. A mounted ext4 carries `needs_recovery` by design. It verifies instead through `VerifyMounted`:
- the loop device's backing identity (`LOOP_GET_STATUS64` device and inode equal the image's);
- `statfs` of each mount against the receipt.

Control and the agent use only `VerifyMounted`'s receipt comparison, from their own namespaces (D11). It compares the receipt's `f_type`, `f_bsize`, `f_blocks`, `f_files`, `f_flags` and device. Those are stable for a mounted filesystem. Free counts are never compared.

**Witnesses for the validator** (root runner, slice 5, with test activation):
- **clean boot:** `CheckFormat` then `CheckClean`, no `e2fsck`, mount;
- **dirty-shutdown recovery:** demos writing, then an unclean reset (`echo b > /proc/sysrq-trigger`). At the next boot the image shows `needs_recovery`; `CheckFormat` passes with recovery allowed; `e2fsck -p` runs; `CheckClean` passes; it mounts and demos wake with their data;
- **mounted-helper rerun:** `systemctl restart carlos-demo-disk.service` while mounted: no `dumpe2fs` or `e2fsck` call (a seam counts them), no second loop device, the same receipt.

Unit tests feed recorded superblock outputs: clean; `needs_recovery`; not clean; one extra permanent feature; one missing feature; a wrong count. Each gets the right verdict in each mode, and recovery state on an associated image is refused.

## Task 1: settle the decisive facts (root runner and dev demo box; stop if any fails)

No slice code is written until this is done. Each item is decisive: a failure stops the plan, and the finding goes to Paul with the cut options (spec §9 F13, §13). The root runner is its own approval scope (`root-runner`); the dev demo box is a separate scope.

1. **W2 prototype: boot-time mounts, receipt and verification inside both generated units.** On the root runner, build a hand-made prototype, not merged code:
   - an image made by the pinned command above, its superblock checked against the stable fields;
   - a scratch phase-1 and phase-2 oneshot with D6's ordering lines;
   - mounts by descriptor at boot: the demo disk, the run tmpfs, and **both** probe tmpfs (`/data/instances/_probe` and `/run/carlos/instances/_probe`);
   - a receipt written as D10 specifies.

   Then:
   - `systemd-analyze verify` on the unit set reports no cycle.
   - A prototype of D11's comparison runs inside the generated control unit and inside the generated agent unit. It is a test binary started in each unit's own namespace (`systemd-run` with that unit's properties, or a debug verb in the shipped binary), not a look through `/proc/<pid>/root`. Each records, separately:
     - its `statfs` of each of the four mounts against the receipt;
     - the device comparison with `/data`;
     - the resulting state.
   - Then repeat with each refusal case and record the refusal for each: receipt missing, receipt device wrong, one total wrong, one flag missing, store unreadable, and image present with no mount.
   - A native demo and a gVisor demo see their data and run dirs on the demo disk and run tmpfs.
   - The probe units see both probe tmpfs.
   - A clean shutdown leaves no busy-unmount error and no loop device.
   - Ext4's `statfs` `f_blocks` is recorded beside the superblock block count (D10).
2. **W3: native temporary directories.** In a native demo under the demo drop-in, record what backs `/tmp` and `/var/tmp`, with `PrivateTmp=yes` and then with `PrivateTmp=disconnected`. With `disconnected`, write past the memory cap: the host `/var/tmp` does not grow, and it composes with the drop-in's read-only `/var`.
3. **W11: purge from the generated control unit.** On the dev demo box, read the effective generated control unit (`systemctl show`, `claimUnitContent`'s `ReadWritePaths=`). Run one complete demo purge and record that every removal lands. Repeat on the root runner with the prototype disk mounted, so `/data/.instances` is a submount of the writable `/data`.
4. **Legacy geometry and control's memory** (for slice 3). Read from each demo box, through status:
   - the root volume's `statfs` `f_files` and `f_ffree`;
   - control's effective `MemoryMax` in the generated unit (256 MiB by default; 1 GiB with the build worker, `replaceClaimControlMemory`).
5. **Facts the slices need,** recorded on #1096:
   - the flagship demo box's root volume size and current use;
   - staged build outputs held per demo today, and the box's demo build concurrency;
   - `e2fsprogs` version and the loop driver on both demo boxes;
   - no non-demo instance on either demo box.

**Finish line:** a task-1 note on #1096 with every result, including each comparison and refusal recorded separately, and Paul told. Any failure: stop.

**Results (2026-11-29): PASS, with Paul's cut option (a).** See `docs/superpowers/notes/2026-11-29-demo-disk-task1-results.md`.

- The first runs stopped on W2's clean shutdown: the views unmounted busy under the probe tmpfs, in three runs.
- Paul chose option (a): phase 2 stays active (`RemainAfterExit=yes`) and its `ExecStop=` unmounts both probe tmpfs. The re-run passed twice, and every other fact passes.
- The spec (rev 4.2) and slices 2, 5, 6 and task 2 below carry the corrections.

## Task 2: consumer audit (code only, before slice 4)

1. **Search.** Grep every use of:
   - `RawInstanceDir`, `rawInstanceDir`, `rawRunDir`, `InstanceRunDir`, `NestedDBPath`, `DataRoot`, `DemoRunRoot`;
   - the literals `/data/instances`, `/data/.instances`, `/run/carlos/instances` and `/run/carlos/.instances`;
   - every `rename`/`Renameat*`, `os.SameFile` and `st_dev` comparison that can touch those trees;
   - every reader that lists `/data/instances` or `/data/.instances` (the layout pass, readiness sweeps, status, census, the look under the views). Each must handle the root-owned `lost+found` (0700, made by `mkfs`) at the demo disk's root, and the probe tmpfs at both `/data/instances/_probe` and `/data/.instances/_probe` (task 1).

   Write the list to `docs/superpowers/notes/2026-11-29-demo-disk-task2-audit.md` (the coordinator's name for it; done 2026-11-29), with one row per consumer and every site listed.
2. **A disposition for each site:**
   - **unaffected:** stays on one filesystem;
   - **cross-device:** a rename that would cross the demo disk boundary, with the fix;
   - **device comparison:** what it compares and why it stays right;
   - **unreachable for demos:** with the guard that makes it so.
3. **Refusal tests where reachability is the safety argument.** Each lands with the slice that owns the consumer, or with slice 5 if none does:
   - activator set-aside (`internal/activator/startrule.go:251`) refuses for a demo route, or is shown unreachable by a test;
   - claim-census migration refuses a demo route;
   - offline moves refuse a demo route;
   - flat-to-nested layout migration refuses or never sees a demo.
4. **Finish line:** the note merged, with every site disposed of and every refusal test named.

**Results (2026-11-29):** `docs/superpowers/notes/2026-11-29-demo-disk-task2-audit.md`. 33 consumers: 20 unaffected, 6 that change in a named slice, 7 that must refuse.

- The set-aside, layout migration, the claim family (claim-census migration included), region HA and seeds are unreachable for demos. Their tests pass today and stay as guards.
- **Offline operator moves are reachable today.** Their pending test (tag `demodiskaudit`) fails, and slice 5 adds the refusal.
- Slice 5 also handles mkfs's `lost+found` in the box listing and the boot run sweep, each with a pending test.

## Slice 1: bounded build-output retention, and the numbers (first; visible)

Paul's Q3 and Q4 answer: retention shrinks the biggest term in the capacity sum, and the volume is measured after it.

1. **The deletion-safety contract.** Retention for demo apps:
   - **Pin sources, all of them:**
     - live links (`release.LivePins`);
     - every registry row, demo or not;
     - settings pins (`settingsPins`);
     - generation pins (`release.GenerationPins` over the generations file);
     - root generation pins (`productionRootGenerationPins`, the source today's sweep is given, `internal/host/agent.go:6146`).

     A source that cannot be read in full makes the pass delete nothing.
   - **Exclusion:** retention runs inside the adopt pass, under the adoption pass lock (`lockAdoptPass`, `agent.go:6075`), held from the first pin read until the last removal. With no lock, it does nothing.
   - **When:** after every actual adoption of a demo version, in whatever pass adopted it: the hourly pass, relayed adoption, and `-stage-only`, which on hardened boxes stages **and adopts** a relayed version (`internal/host/agent.go:6303`). Also in the hourly pass as a backstop. Never in a `-config-only` or `-restart-only` pass, which adopts nothing.
   - **Staged but not adopted:** a demo app's version staged after its newest adopted version is in flight and kept until a later pass sees it adopted or superseded.
   - **What is kept per demo app:**
     - the complete **distinct** pin set (below);
     - pending outputs;
     - nothing else.

     The rollback is `PrevVersion`, already a pin.
   - **Deletion unit:** per app. Retention removes `<version>/<account>/<app>` and its `.manifest.json` beneath the version store with no symlinks, as `purgeDemoVersions` does. It never removes a whole version directory, which can hold other apps. The existing time-graced sweep (`release.SweepStaged`) stays the only remover of whole version directories, and is unchanged.
   - **Non-demo apps** are untouched.
   - **Failure and backlog.** A retention run that cannot take the lock or read a source deletes nothing and logs why. The next adoption or hourly pass retries. Box status reports **retention backlog**: the demo versions held beyond the bound, and since when. While it is non-zero the root-volume disk alert is the guard, and a backlog older than 24 hours raises its own status line for the operator.
2. **Tests:**
   - 61 updates leave pinned, in-flight and one rollback version only;
   - a version pinned only by a root generation pin survives;
   - a version pinned only by a settings pin survives;
   - an unreadable source deletes nothing;
   - a pass that cannot take the lock deletes nothing;
   - a staged, not yet adopted version survives;
   - a version directory shared with a non-demo app keeps the non-demo app's files and the directory;
   - concurrent adoption: a second pass blocked on the lock, then run, deletes nothing the first adopted (a seam, not a sleep);
   - **successive relayed updates with no hourly pass:** ten `-stage-only` adoptions in a row keep the store within the bound after each;
   - **distinct pin values:** a demo route whose `Version`, `PrevVersion`, `GoodVersion`, settings pin, `LastExecuted` and resolved target all name different builds, plus a root generation pin on a seventh build: all seven survive, and only the unpinned ones go;
   - a failed run (lock busy, then an unreadable source) deletes nothing and reports backlog; the next run clears it;
   - **failed outputs do not accumulate:** three jobs for one demo each stage an output and fail settlement (never adopted). Before each next stage, the previous unadopted, unpinned output is removed, so the store holds the pins plus at most one unadopted output after every step. When the cleanup cannot read a pin source, the new stage is refused and nothing is deleted.
3. **The numbers Paul sees (spec slice 1):**
   - Box status gains free inodes on `/data`, free bytes and inodes on `/run`, and staged build-output bytes held for demos.
   - The disk alert reads the higher of blocks and inodes used, on `/data` and `/run`, and on any filesystem a later slice reports.
   - **Tests:** the fields are additive; the alert fires on inodes alone; the incident lifecycle runs through the alerts engine's tests.
   - Copy review for the text.
4. **Capacity, as a bound from the complete distinct pin set, not an observation.**
   - **Per demo app,** the distinct union of:
     - the registry's `Version`, `PrevVersion` and `GoodVersion` (`internal/release/pins.go:138`);
     - the settings pin, `LastExecuted` and the resolved target (`SettingsRefs`, `pins.go:197`);
     - the live link, which names `Version`;
     - the previous link (`<opt>/previous/<host>`), which after a failed adoption rolls back names the failed build, which no row names;
     - generation pins (none for gVisor demos, which have no generation overlap; natively at most what the generations file holds for the app, G);
     - reserved trees on the box that cover one of the app's outputs (R): a root generation's Tree is `<ver>/<demo account>`, shared by every demo, so one native demo's reservation at demo.n keeps every demo's demo.n output; R can be as large as the number of distinct reserved versions on the box.
   - So at most 7 + G + R builds.
   - **Pending outputs: at most one per demo, enforced on the box.** `ActiveJobID` alone does not bound them: a failed settlement frees the job slot (`internal/console/demo_publish.go:370`) without proving the output was adopted or removed. So before the box stages a new output for a demo app, under the adoption lock, it deletes every staged version of that app that is neither adopted nor pinned (a failed job's leftover). This uses the same selection and per-app deletion as retention, in the staging pass (`-stage-only` or the hourly pass). If that cleanup cannot run in full (lock busy, a pin source unreadable), the new output is **not staged**: the stage fails, the job fails, and the next attempt retries the cleanup first. So a demo never holds more than one unadopted output. The pass admits a demo route only with the adoption lock held on a correctly configured demo box, before it can reuse, restage or adopt any output (`release.WithRouteAdmission`). An app held by a registry row that is not a valid demo binding, or by unread settings references, keeps everything, reports what it keeps beyond the bound as backlog with the reason, and stages nothing new.
   - **Bound per demo:** (8 + G + R) × 32 MiB: the 7 + G + R pins and one pending output. Under gVisor (G = R = 0): 256 MiB, and 5.0 GiB for 20 demos. Natively, with G = 1 and one root reservation per demo at distinct versions (R ≤ 20): 928 MiB a demo, about 18.1 GiB for 20; more reservations raise R. Executable bytes only: manifests, filesystem overhead and crash-left temporary files are outside these totals, and after a repoint whose registry stamp failed the live link names one more build until the next stamp.
   - The worst case is written into spec §10's sum for the flagship box with task 1's volume size.
   - After the dev roll, the observed numbers are recorded beside the bound, not instead of it.
   - If the sum does not fit 20 demos, stop and ask Paul: scoped volume growth, or a lower `CARLOS_DEMO_MAX_LIVE`.

Census applies (`internal/release`, `internal/host`). Usual dev-first roll.

## Slice 2: native demos use `PrivateTmp=disconnected` (D13)

- Add `PrivateTmp=disconnected` to `internal/host/demo_units/demo.conf`, and read it back in `assertDemoUnit` (`internal/instancectl/demo_policy.go`) from `PrivateTmpEx=`, which shows `connected` or `disconnected`. `PrivateTmp=` shows `yes` for both modes on systemd 257 (task 1).
- **Tests:** a unit-text test, and a readback test that fails without it.
- **Witness:** W3 on the root runner, and on the dev demo box if it runs native.
- Independent of the demo disk; live on release. Census applies (`internal/host` embeds the drop-in).

## Slice 3: unlink-only purge on capped filesystems (§7.5)

1. **The walk.** A new removal in `internal/instancefs` (Linux, with an `_other` stub):
   - descends with `openat2` beneath, `RESOLVE_NO_SYMLINKS`;
   - climbs with `..`, checked against a stack of `(device, inode)` pairs; a mismatch is an error, never success;
   - finds a child in its parent by inode number;
   - removes only with `unlinkat` and `unlinkat(AT_REMOVEDIR)`;
   - holds at most three descriptors;
   - reads directory entries in batches of 256.
2. **Memory, on every geometry it runs on.**
   - The stack grows with the actual depth (16 bytes a level), never preallocated from `f_files`. Peak memory is 16 bytes × depth plus one batch buffer.
   - Depth is at most the filesystem's inode count: 262,144 levels (4 MiB) on the demo disk.
   - On today's root volume, task 1's `f_files` sets the worst case. If 16 bytes × `f_files` stays under half of control's effective `MemoryMax`, the walk also replaces today's removal for demo purge on the legacy root volume.
   - If it does not, the walk stays limited to the demo disk and run tmpfs. Legacy purge keeps today's remover, which can hoist because it runs on a volume that is not the capped one. The decision is recorded on #1096 with the numbers.
3. **Purge uses it** (`internal/instancectl/demo_cleanup.go`) for the data and run directories and for each of the three DB names, in today's order. A directory planted at `<host>.db-wal` is then removed, not refused. Version removal keeps `purgeDemoVersions`' unlink-then-select order unchanged.
4. **Tests:**
   - a guard test that the walk calls no rename and no create (a syscall seam);
   - a file or a tree at a DB name;
   - a swapped `..` is an error;
   - an interrupted walk resumes;
   - peak heap measured for a chain of known depth, and linear in depth.
5. **Witnesses** (root runner, `-tags rootrunner`):
   - **W12 (capped):** on a small loop ext4, a chain past 65,536 levels under `<host>.db-wal`, a packed top directory, and a hard-linked filler that fills the disk. Purge completes and the space returns.
   - **W12-legacy (if the walk runs on the root volume):** on an ext4 with the flagship root volume's geometry from task 1, the deepest chain the test can build in its time budget, purged by control's code under its effective `MemoryMax` in a matching cgroup. It completes, and peak memory matches the formula.
   - **W11** again on the dev demo box after release.

Census applies.

## Slice 4: the store and the activation-state door (release A; enforces nothing)

1. **The store exists before anything reads it.**
   - The generated control unit on demo boxes gains `StateDirectory=carlos-demo-disk` with `StateDirectoryMode=0700`. systemd creates `/var/lib/carlos-demo-disk` root-owned before control starts.
   - The phase-1 helper unit is installed in this release with only its store step: on a demo box at boot it makes the store if absent (root, 0700, through D2's descriptor checks) and does nothing else.
   - Status reports `demo disk store: present` or `absent`, from control.
2. **The door, answering only.**
   - Control's `GET /demo-disk` answers `legacy`, `mounted` or `unavailable` per D11. The store, image, marker and receipt reads are all by descriptor.
   - With no image and no marker it answers `legacy`. A missing or unreadable store answers `unavailable`.
   - Nothing calls the door yet, and nothing refuses on it.
3. **Tests:**
   - the store checks (symlinked or carlos-owned ancestor, wrong mode);
   - each of the door's three answers, including every error giving `unavailable`;
   - unit text for the `StateDirectory=` lines and the helper.
4. **Intermediate-release witness (IR, below).**

Census applies.

## Slice 5: mount path, receipt and enforcement (release B; still no image)

Precondition for rolling release B to a box: release A is on it, and its status shows the store present and the door answering `legacy`.

1. **Phase-1 helper, full** (D2, D5 to D7, D9, D10), except creation:
   - check activation from host.env;
   - if the disk is already mounted from this image: `VerifyMounted` only; no fsck, no remount (the validator's rerun case);
   - otherwise, if `demo.img` **and** the `activated` marker both exist:
     - reconcile loop devices by backing identity, refusing if any association remains;
     - refuse over a non-empty underlying `/data/.instances`;
     - run the validator's sequence (`CheckFormat` with recovery allowed, `e2fsck -p` if needed, `CheckClean`);
     - `LOOP_CONFIGURE` from the descriptor, discard off, re-`fallocate`;
     - mount the disk and the run tmpfs by descriptor with the four flags;
     - write the receipt.
   - An image without the marker, or the marker without an image, is not mounted: it is reported for the operator (slice 9's retry rules).
   - With neither: nothing. **It never creates an image.**
2. **Enforcement (D11).**
   - Control's pre-start checks refuse a demo start on anything but `legacy` or a verified `mounted`.
   - The activator asks the door after the termination proof and before `Restore` (`internal/activator/activator.go`, between the `wakeHostProven` block and step 2), and on `mounted` repeats the comparison from its own namespace.
   - A failed request, a timeout, a 404 from an older control, or an unknown answer counts as `unavailable`.
   - This is why release A goes first: on every box, the door exists and the store is present before any agent depends on them.
3. **Consumers:** task 2's refusal tests for every consumer this slice owns, and control's start-time look under the bind mounts accepting the demo disk.
4. **Tests:** spec §14's helper, format, receipt and activation tests.
5. **Witnesses on the root runner** (test activation), native and gVisor:
   - the validator's three witnesses: clean boot, dirty-shutdown recovery, mounted-helper rerun;
   - W5: reboot, `e2fsck -p`, mount, receipt, wake with data;
   - W8: `fstrim -av` keeps the image's allocation;
   - **IR**.

Census applies.

## Slice 6: the probe's own tmpfs (D8)

1. **Phase-2 helper.** `carlos-demo-probe-space.service`, with D6's phase-2 lines, including Paul's option (a): `RemainAfterExit=yes` and an `ExecStop=` stop verb that unmounts both probe tmpfs (skipping a path that is not a mount root). It acts only when the demo disk is mounted: it mounts a tmpfs (`size=1M,nr_inodes=64`, the four flags) by descriptor on `/data/instances/_probe` and on `/run/carlos/instances/_probe`, and adds both to the receipt.
2. **D11 now requires both probe mounts in the receipt for `mounted`.**
3. **Control's start-time look under the bind mounts** (`carlos-instance-control.service` comment, lines 17-25). A plain `umount` of a view now fails "busy" under the probe tmpfs, and the listing would then read the demo disk itself. So the look unmounts the probe tmpfs first (or unmounts recursively), expects the view's mountpoint directory on the root volume to be empty, and still reports anything else it finds (spec §8).
4. **Unchanged:** the probe's code and checks.
5. **Control's pre-start check** reads the demo disk's and run tmpfs's `statfs` flags.
6. **Tests:**
   - unit text;
   - receipt entries;
   - control refuses a demo filesystem missing a flag;
   - the under-view inspection accepts the probe submounts and still reports a stray file.
7. **Witnesses on the root runner** (test activation), native and gVisor:
   - **W2 complete:** task 1's comparisons and refusals, repeated with production code inside both generated units, and the clean-shutdown witness: no "target is busy", no loop device left after the mounts' stop jobs, the next boot clean;
   - **W6:** fill the run tmpfs; `/run` free bytes and inodes do not move; the probe reruns and passes; a build and a claim export complete;
   - **IR**.

Census applies.

## Slice 7: floors on the right filesystems (D12)

- `diskRoom` gets its own root-volume path (`/data`). `DataRoot` stays `/data/instances` because purge uses it (`internal/instancectl/hardening.go`, `server.go`).
- Demo starts need 5% of blocks **and** 5% of inodes free on the demo disk and on the run tmpfs, and get the existing insufficient-storage refusal below that.
- **Tests:**
  - `diskRoom` reads the root volume, never the demo disk;
  - each floor fails alone on blocks and alone on inodes;
  - non-demo boxes are unchanged.
- **IR.** Census applies.

## Slice 8: CLI diagnostics and clearing (§7.6)

1. **Visible numbers (agent, `internal/host`).** While the demo disk or the run tmpfs is over the alert threshold, the agent computes visible bytes and entries for each demo on both devices. It uses a read-only walk (openat2 beneath, no symlinks), on a timer, only while over the threshold.
2. **Held numbers (root, in control).**
   - For each demo's cgroup processes, `stat` (never open) each `/proc/<pid>/fd/<n>`.
   - Keep those with link count 0 on the demo disk's or the run tmpfs's device, from the receipt.
   - Per device, sum allocated bytes and count distinct `(device, inode)` pairs.
   - Serve the results to the agent through a control door with no request input.
3. **Status and CLI.**
   - `GET /api/cli/system/demos` and `carlos system demos status` gain both devices' bytes and inodes, used and free.
   - They gain the usage table: awake, and per device visible bytes and entries, held bytes and held inodes.
   - Each device gets an unexplained-use line.
   - All fields additive; copy review for the labels; `docs/site/cli.md` describes the output. No new command, so no parity row.
4. **Runbook** `docs/superpowers/runbooks/demo-disk.md`:
   - the four clearing steps;
   - the five-step CLI-only fallback, ending in confirmed cleanup and measured capacity;
   - the switch-over (below);
   - the §7.7 failure path, with Paul's OK before any data is deleted.
5. **Witness W4** on the root runner (test activation), native and gVisor:
   - held bytes on each device;
   - held inodes with no bytes on each device;
   - one file opened many times, counted once;
   - the fallback with the diagnostic forced to fail.

   Each case is cleared by the CLI with measured recovery. Plus **IR**.

**Census applies to both halves:** the control code and the agent code in `internal/host`. The console code is outside the census and goes through the whole-branch review.

## Slice 9: the enable step (release C; the activation-ready release)

1. **`carlos demo-disk enable`: create-only, under exclusion.** A root verb of the platform binary (hidden, internal audience; its `parity/cli.tsv` row marked internal like `__demo-snapshot`). Run over SSM in the switch-over.
   - **Exclusion.** It takes the store lock (`flock(LOCK_EX|LOCK_NB)` on the store directory descriptor, the same lock the boot helper holds). A busy lock refuses with "another demo-disk operation is running"; it never waits and never proceeds.
   - **Preconditions:** activation from host.env; the store checks.
   - **State table.** It reads `demo.img` and the `activated` marker by descriptor and acts only on the first row. Every other row leaves the image's identity (device, inode) and contents untouched.

     | `demo.img` | marker | Outcome |
     |---|---|---|
     | absent | absent | **create** (below) |
     | present | absent | **finish an interrupted enable:** `CheckClean` on the image, with no loop association. If it passes, write the marker (`O_EXCL`) and stop. If it fails, refuse and report: a replacement needs Paul's OK through §7.7. It never re-creates. |
     | present | present | **refuse: already enabled.** This includes a populated image after a failed boot mount. |
     | absent | present | **refuse: the disk was lost or deleted.** The only way on is §7.7's path with Paul's explicit OK, which runs `enable --after-loss`. That flag is valid only in this row, and it creates as below, keeping the marker. |

   - **Create** (the absent/absent row, or absent/present with `--after-loss`):
     - **first, with the store lock held and the state table already read, delete every abandoned `demo.img.new.*` temporary** and `fsync` the store. Only names matching `demo.img.new.` plus the random suffix are removed. `demo.img` and the marker are never touched by this step;
     - refuse unless the underlying `/data/.instances` holds only `_probe` and empty directories (W9);
     - only now, refuse unless the reservation room holds (D5), measured after the temporaries' space is freed;
     - create `demo.img.new.<random>` with `O_EXCL`, `fallocate`, run the pinned command, then `CheckClean`, `fsync`;
     - **publish with `renameat2(RENAME_NOREPLACE)`** to `demo.img`, which fails with EEXIST rather than replace anything, then `fsync` the store;
     - write the marker with `O_EXCL`, then `fsync`.

     A crash before publish leaves only a `.new` file. A crash after publish but before the marker is the present/absent row.
   - It does not mount; the reboot does.
2. **Before merge,** the release containing this verb must also contain slices 4 to 8. The verb refuses to run unless every one of them is present: the phase-2 unit file is installed, and the door, floors and diagnostics answer in the binary's own build.
3. **Tests:**
   - each row of the state table;
   - a **populated image after a failed mount:** image with demo data, marker present, underlying directory empty. Enable refuses, and the image's device, inode and content checksum are unchanged;
   - **concurrent enables** (two processes released together through a seam): exactly one creates; the other refuses on the lock; the published image is the first one's;
   - `RENAME_NOREPLACE` publication refusing over an existing `demo.img` planted between the check and the rename;
   - a crash injected after publish and before the marker, then a retry that writes only the marker;
   - **crash after allocation, with room for exactly one image:** on a test filesystem sized so the floor, the claim scratch and one 4 GiB image fit and no more, a crash injected after `fallocate` (and again after `mkfs`) of `demo.img.new.<random>`. The retry removes the temporary, passes the room check, creates and publishes with no extra capacity. Run once for the initial enable and once for `--after-loss`. The marker and any existing final image are untouched by the cleanup;
   - `--after-loss` refused in every row but absent/present;
   - refusal over a non-empty directory, without room, on a non-demo box;
   - the pinned arguments and environment.
4. **The full witness on the root runner,** native and gVisor, with the real verb:
   - **W1:** a demo fills the demo disk with bytes, then with inodes. The root volume's and `/run`'s free bytes **and** inodes do not move. The edge, the agent and control answer their health checks throughout. With the disk still full, the probe reruns and passes, a build completes and a claim export completes. The alert fires; `carlos system demos status` names the cause and the demo; takedown frees the space; another demo wakes.
   - **W7:** a claim of a demo on the demo disk exports, and **the claimed app starts** on its target with the data.
   - **W12** through a real takedown on the full disk.
   - **W9:** enable refused over live demo data, and the boot helper refusing to mount over it.

   Results go on #1096.

## IR: the intermediate-release witness (every release from slice 4 to slice 9)

Before each of releases A, B and the slice 6, 7, 8 and 9 releases rolls to a demo box, the root runner (and then the dev demo box after roll) shows:
1. **live upgrade without reboot:** adopt the release with demos live; they keep serving and wake; the door answers `legacy`; no image exists;
2. **empty-box reboot:** reboot with no demos; nothing makes an image; the store is present; the door answers `legacy`; a new demo is created and wakes;
3. **reboot with existing demo data:** reboot with live demos; nothing is mounted over them; they wake with their data; the door answers `legacy`.

In every intermediate release, legacy operation keeps working and no image is created. Release C adds the enable verb, but nothing runs it until the switch-over.

## Operation: switch-over (dev, then flagship), with Paul's GO

An operation, not a build session. **Requires:**
- release C rolled to the box;
- the slice 9 full witness passed;
- task 1 facts recorded;
- the capacity sum fits (slice 1, step 4);
- for flagship: a booked #421 window, release-lock coordination with 8a3d302, and Paul's explicit GO.

The dev demo box goes first, within the dated commitment.

**Steps (spec §7.8, Paul's option a):**
1. `carlos system demos serving off`.
2. Let claims in flight finish (`carlos system demos status`).
3. Take down the remaining demos with `carlos system demos takedown --host <host>`.
4. Confirm each cleanup with `takedown-status --host <host>` until it is no longer pending, and confirm the box shows no demo directories.
5. Over SSM, run `carlos demo-disk enable`. If it refuses (W9: live data present), go back to step 3; never force it.
6. Reboot the box. The phase-1 helper mounts the disk and run tmpfs; the phase-2 helper mounts the probe space.
7. Check:
   - the door answers `mounted` and the receipt is present;
   - the probe passes;
   - a disposable witness demo is created, woken and claimed, and the claimed app starts (W7);
   - status shows the demo disk.
8. `carlos system demos serving on`.

Record the box, times and results in the roll log and on #1096. **W9** is this operation, including the refusal, on the dev box.

**Rollback:**
1. Serving off.
2. Revert the release.
3. Do not reboot until the demos made after the switch have expired.
4. Deleting the image needs Paul's explicit OK (spec §13).

**Failed check at boot (§7.7):** serving stays off. An operator repairs it by hand; deleting the image and accepting the loss of demo data needs Paul's explicit OK; serving goes back on only after the new mount is verified.

## Witness map

| Witness | What | Owner |
|---|---|---|
| W1 | full demo disk: protected filesystems' bytes and inodes unchanged; edge, agent, control responsive; probe, build, claim keep working; alert; CLI clears | slice 9 (root runner); dev box after switch |
| W2 | boot-time mounts; receipt comparisons and refusals inside both generated units; both probe mounts; no cycle; clean shutdown | task 1 (prototype); slice 6 (production) |
| W3 | native `/tmp` and `/var/tmp` | task 1; slice 2 |
| W4 | held bytes and held inodes on both devices; fallback | slice 8 |
| W5 | reboot: fsck, mount, receipt, wake with data | slice 5; dev box after switch |
| W6 | full run tmpfs: `/run` unaffected; probe, build, claim keep working | slice 6 |
| W7 | claim export from the demo disk, and the claimed app starts | slice 9; switch-over step 7 |
| W8 | `fstrim` keeps the reservation | slice 5 |
| W9 | switch refused over live data; done on an empty box | slice 9 tests; switch-over |
| W10 | retired in spec rev 3 (per-demo run mounts cut) | none |
| W11 | purge from the generated control unit | task 1; slice 3 |
| W12 | full-disk cleanup of a deep, packed, linked tree; legacy geometry within control's memory | slice 3; slice 9 through takedown |
| IR | live upgrade, empty-box reboot, reboot with demo data: legacy holds, no image | every release from slice 4 to 9 |
| V | the validator: clean boot, dirty-shutdown recovery, mounted-helper rerun | slice 5 |
| E | enable's state table, populated image after a failed mount, concurrent enables | slice 9 |

## Not in this plan

- Per-demo isolation between demos (cut by Paul, spec rev 3).
- A visitor page for a full disk (Paul's Q5).
- Growing the flagship volume: only if slice 1's bound says so, and only with Paul's scoped approval.
- Shared pools and non-demo instances.

## Round 1 findings and where they went

| Finding | Family | Disposition |
|---|---|---|
| P1 slice 4 not inactive alone; store must exist before checks | activation only after all safety prerequisites exist | The helper never creates an image; only slice 9's enable verb does, and it ships only with slices 4 to 8 and refuses without them. Release A creates the store (`StateDirectory=` and the helper's store step) and the door before release B enforces anything. The IR witness (live upgrade, empty-box reboot, reboot with data) runs on every intermediate release. |
| P2 retention deletion-safety contract | never delete a build still in use or being adopted | Complete pin sources including root generation pins; the adoption lock held from collection through deletion; staged-but-not-adopted kept; per-app deletion only; witnesses for a root-only pin, concurrent adoption and a shared version; capacity as a bound including pins and in-flight builds (slice 1). |
| P2 task 1 W2 weaker than the gate | verification inside the actual execution boundary | The task 1 prototype runs the receipt comparison inside both generated units, with both probe mounts and every refusal recorded; repeated with production code in slice 6 (W2 complete). |
| P2 consumer audit has no task | every consumer of the changed layout remains valid | Task 2: exhaustive search, a disposition per site, refusal tests for set-aside, claim-census migration, offline moves and layout migration. |
| P2 feature set undecided | reproducible, verified geometry | "The pinned format": exact command, feature set and expected superblock values, checked before every mount. |
| P2 slice 3 memory on today's root volume | reclamation within control's resource limits | The stack grows with depth; peak = 16 B × depth; task 1 measures legacy `f_files` and control's `MemoryMax`; the walk runs on the legacy volume only if it fits half the budget; W12-legacy witness (slice 3). |
| P2 witness assertions lost | acceptance tests prove the promised outcome | W7 includes the claimed app starting; W9 includes the refusal; W1 checks responsiveness and bytes and inodes on both protected filesystems; slice 6 updates the under-view inspection for probe submounts; slice 8 keeps the census for its agent half. |
| Merge gate on a booked window | | Dropped. Kept: a dated switch-on commitment, and a booked window, release-lock coordination and Paul's GO before the switch-over. |

## Round 2 findings and where they went (stopping rule 2 on geometry; controller ruling: centralize)

| Finding | Family | Disposition |
|---|---|---|
| P1 exact feature check refuses journal recovery; full-output rule too strict | reproducible, verified filesystem geometry (second round: stopping rule 2) | One validator in `internal/demodisk` used by every reader: `CheckFormat` (provenance and stable geometry), recovery state allowed only on an unassociated image, `e2fsck -p`, then `CheckClean` before any mount. The rerun case never fscks and verifies by backing identity and receipt. Only stable fields are compared. Witnesses: clean boot, dirty-shutdown recovery, mounted-helper rerun. A guard test keeps the validator the only reader. |
| P1 enable can replace an existing image | existing demo data is never destroyed by enablement | Create-only under the store lock; a state table for image and marker; `RENAME_NOREPLACE` publication; `--after-loss` only for marker-without-image and only on Paul's OK; tests for every state, a populated image after a failed mount, and concurrent enables, with identity and contents preserved (slice 9). The boot helper mounts only with both image and marker. |
| P2 retention schedule and bound disagree with the code | capacity accounts for every retained and pending build | Retention runs after every actual demo adoption, including relayed adoption and `-stage-only`. The bound comes from the complete distinct pin set (`Version`, `PrevVersion`, `GoodVersion`, settings pin, `LastExecuted`, resolved target, generation and root generation pins) plus one pending output per demo. Failure deletes nothing and reports backlog. Tests for successive relayed updates without an hourly pass, and for distinct pin values (slice 1). |

## Round 3 findings and where they went (Paul's extra fix, 2026-11-29)

| Finding | Family | Disposition |
|---|---|---|
| P1 a leftover temporary image blocks the retry's room check | interrupted enablement remains safely retryable | Under the store lock, after the state table is read, abandoned `demo.img.new.*` temporaries are removed before the room check; `demo.img` and the marker are never touched by it. A crash-after-allocation witness with room for exactly one image covers the initial enable and `--after-loss` (slice 9). |
| P2 `ActiveJobID` does not bound pending outputs | capacity accounts for every retained and pending build | The box removes a demo app's unadopted, unpinned outputs before staging a new one, and refuses the stage if that cleanup cannot run in full. A test covers repeated failed settlements (slice 1). The bound of one pending output per demo now follows from the box, not the console. |
