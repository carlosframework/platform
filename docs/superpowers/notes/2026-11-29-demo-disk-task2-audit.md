# Demo disk bound: plan task 2, the consumer audit (2026-11-29)

Plan: `docs/superpowers/plans/2026-11-29-demo-disk-bound.md`, task 2. Spec:
rev 4.2, §8. Code audited at 4a0176244 (main plus the task-1 branch). No
production code changed.

**What changes on a demo box.**

- The demo disk (ext4 on a loop device) is mounted on the raw directory
  `/data/.instances`, so `/data/instances` and every instance directory now
  sit on a different filesystem from `/data`.
- The demo run tmpfs is mounted on `/run/carlos/.instances`.
- The probe tmpfs sits on `/data/instances/_probe` and also appears at
  `/data/.instances/_probe`, because the view and the raw directory share
  propagation. The same holds for the run side.
- The disk's root carries mkfs's `lost+found` (root, 0700).

**What can break.**

- A rename that crosses `/data` and an instance directory (EXDEV).
- A device comparison between paths on the two sides.
- A reader that lists the instance trees and meets `lost+found` or a probe
  mount.

**Method.** I grepped the non-test Go for:

- the APIs the plan names: `RawInstanceDir`, `rawInstanceDir`, `rawRunDir`,
  `InstanceRunDir`, `NestedDBPath`, `DataRoot`, `DemoRunRoot`;
- the literals `/data/instances`, `/data/.instances`, `/run/carlos/instances`,
  `/run/carlos/.instances`, `"instances"` and `.instances`;
- every `os.Rename`, `Renameat*` and `Link*` (75 files);
- every `os.SameFile` and `st_dev` comparison (about 90 sites);
- every listing of the instance trees.

Each site was then followed to its caller to see whether a demo can reach
it. The console's URL and bucket-key uses of "instances" (for example
`apps/<a>/<app>/instances/<host>.json`) are not filesystem paths and are
left out. Sites that do the same thing are one row.

**Count: 33 consumers.** 20 unaffected, 6 that change in a named slice, and
7 that must refuse for demos. Five of the seven are unreachable for demos
today and keep a test that says so. One, offline operator moves, is
**reachable today** and needs a slice-5 refusal. The seventh, phase-1 moves
and relocation, is reachable only if the moves switch is set on a demo box,
and the same slice-5 guard closes it.

## Must refuse for demos (cross-device renames and device comparisons)

| # | Consumer and sites | Why it matters | Demo reachability today | Test (state now; slice that makes or keeps it pass) |
|---|---|---|---|---|
| R1 | Activator set-aside: `internal/activator/startrule.go:189-320`. Covers `reconcileAssignment`; `setAsideSource`, whose `os.SameFile` compares the view with the raw directory; and `supersede`, which renames into `<data>/.superseded` | Cross-device rename. The raw directory no longer shares `.superseded`'s filesystem, so preferring it no longer avoids EXDEV | Unreachable. `Restore` sends a demo to `restoreDemoLocal` (`demo_durability.go:105`), which never calls `reconcileAssignment`. The seed and HA callers return early for demos (`activator.go:3531`, `hawake.go:143`) | `TestDemoDiskAuditDemoRestoreNeverSetsAside` (`internal/activator/demodisk_audit_linux_test.go`): **PASSES now**. Its contrast shows an ordinary labelled row does get set aside. It stays as a guard; slice 5 keeps it green |
| R2 | Layout migration, flat to nested and back: `internal/layout/journal.go` (renames), `plan.go:109-181`, `preflight.go:209,430`, `extras.go:189`, `pass.go:377` | Moving `<data>/<host>.db` into the raw directory is a cross-device rename | Unreachable. `RouteFor` mints a demo nested whatever the box's layout (`reconcile.go:670`). `Classify` answers nested, so the pass never moves it, and `AssertDemoRoute` refuses a flat demo row | `TestDemoDiskAuditDemoMintedNested` (`internal/provision/demodisk_audit_test.go`) and `TestDemoDiskAuditDemoClassifiesNested` (`internal/activator/...`): **PASS now** |
| R3 | Claim-census migration and every claim-mode user of the raw tree. Covers `internal/host/claimcensus_migration_linux.go:215` and `layout/census.go` (`VerifyInstanceCensusAlias` compares mount points). Also the claim serving park and maintenance (`claimservingpark*_linux.go`, `claimservingmaintenance_linux.go:48`); `claimstop_writers_linux.go:257`; `claimlaunch_*`; `claimroleassembly*`; `claimtoken_inventory_linux.go`; `claimfilesseed_*`; `claimservingretire.go`; `claimretire_transport.go`; `rootrecord_claim.go`; `rootmigration_census.go`; `rootinventory_sibling.go`; `claimunit_definition.go`; the socket and journal migrations; `claimproduction.go:249` | Renames and identity checks across the raw tree, and mount-point comparisons | Unreachable. Root control refuses to start on a demo box in claim mode (`instancectl/sandbox.go:98`, `demo.ErrConfig`). The agent's gate refuses every demo route when claims are on (`provision/demo_policy.go:95`) | `TestDemoDiskAuditDemoBoxRefusesClaimMode` (`internal/instancectl/demodisk_audit_test.go`) and `TestDemoDiskAuditDemoRouteRefusedWithClaimsOrFlat` (`internal/provision/...`): **PASS now** |
| R4 | **Offline operator moves.** The source report and retire (`internal/host/movesoffline.go:776-890`); the seal (`movesoffline_seal.go:682`); landing (`movesoffline_land.go`, `moveslandinstall.go`); the park (`internal/park/local_linux.go`, which renames into `<data>/.offline-moves`); revert (`movesrevert.go:749`) | Cross-device renames in both directions: park out of the raw directory, land into it | **Reachable.** Neither the moves pass (`movespass.go:1172`), nor `offlineRound`, nor the console's offline-move doors (`internal/console/apiinstancemove_offline*.go`) check for a demo. A demo box is offline-capable: hibernation configured, claims and the moves switch unset | `TestDemoDiskAuditOfflineMoveRefusesDemoRoute` (`internal/host/demodisk_audit_pending_linux_test.go`, tag `demodiskaudit`): **FAILS now** ("the box took part in an offline move of a demo: it wrote a source report"); its ordinary-row contrast passes. **Slice 5** adds the refusal and drops the tag |
| R5 | Phase-1 moves and relocation (`movesphase1.go`, `movesretire.go`, `movesstage.go`, `moveslogoutbox.go`, `relocationinstall.go:348`) | Cross-device renames out of and into the raw tree | Not reached while the moves switch is unset, which it is on both demo boxes. `AssertDemoRoute` refuses a moved row (`rt.Moved`) | Covered by R4's slice-5 refusal, which is placed in the moves pass for any demo record. R4's test is the witness |
| R6 | Region-HA park, handover and restore (`internal/hostbox/typedpark_linux.go:114`, `typedretire.go`, `coldhandover.go`, `restore.go`, `servinghandover.go:67,208`, `inventoryscope.go:48,72`, `parkleases.go`, `reconcile_adapter.go`) | Cross-device renames, and a device comparison | Unreachable: `demoDataShape` refuses an HA demo. Should it ever run, `typedpark` refuses on its own (`srcFS.Dev != dstFS.Dev`), so it fails closed | Existing `TestDemoDatabaseRejectsOtherDurabilityPaths` (`internal/activator/demo_durability_test.go`): **PASSES** |
| R7 | Seed placement (`internal/activator/seedplace.go:230,258,435`; its `os.SameFile` at `:553`) | Renames toward the instance directory, and an identity check | Unreachable: `activator.go:3531` skips seed placement for demos, and `AssertDemoRoute` refuses a seeded row | Existing `TestDemoDatabaseRejectsOtherDurabilityPaths` (demo `Seed` and `SeedExe` refused, and demo never classified HA): **PASSES** |

## Changes in a named slice

| # | Consumer and sites | What changes | Slice |
|---|---|---|---|
| C1 | Demo purge removals (`internal/instancectl/demo_cleanup.go:110-148`; `instancefs.RemoveAllBeneath`'s hoist, `dirs_linux.go:315`) | The unlink-only walk on the demo disk and run tmpfs; task 1's W11 witnessed today's removals landing | 3 |
| C2 | `diskRoom` (`internal/instancectl/hardening.go:570`, `statfs(DataRoot)`) | Gets a root-volume path; the demo floors are separate (D12). The claim-only `DiskRoom(<data>/instances)` in `claimlaunch_production.go:101` is unreachable (R3) | 7 |
| C3 | The disk reading and alert (`internal/host/probes.go:214`, `readDiskFrac`, `readDiskBytes` on `/data`) | Inodes and `/run` in slice 1; the demo disk and run tmpfs readings later (§7.6) | 1, then 8 |
| C4 | Control's look under the views (`internal/instancectl/server.go:1754-1810`, `inspectMountpoints`) | A plain `umount` of a view fails "busy" under the probe tmpfs. The listing would then read the demo disk, and readiness fails. It must unmount the probe tmpfs first (or unmount recursively), then expect an empty mountpoint (spec §8, rev 4.2) | 6 |
| C5 | The box listing's host map (`internal/layout/hostsused.go:48`, `HostsFromBoxListing`) | `instances/lost+found` and `.instances/lost+found` are reported as unmapped. They are the box's, like `_probe` | 5: `TestDemoDiskAuditBoxListingKeepsLostFound` (`internal/layout/demodisk_audit_pending_test.go`, tag `demodiskaudit`), **FAILS now** with unmapped `[".instances/lost+found" "instances/lost+found"]` |
| C6 | The agent's boot run sweep (`internal/runs/stage.go:110`, called from `internal/host/runs.go:141` at every agent start) | It cannot open `lost+found` as carlos (EACCES), and logs a failed sweep at every start. It must skip `lost+found` | 5: `TestDemoDiskAuditRunSweepSkipsLostFound` (`internal/runs/demodisk_audit_pending_test.go`, tag `demodiskaudit`), **FAILS now** with `fstatat .../lost+found/.carlos-run: permission denied` |

## Unaffected

| # | Consumer and sites | Why it is unaffected |
|---|---|---|
| U1 | Path definitions (`internal/provision/provision.go:3263-3312`: `InstanceID`, `InstanceDir`, `NestedDBPath`, `InstanceRunDir`, `NestedSocket`, `NestedPaths`) | Strings only |
| U2 | Mint of nested paths (`internal/provision/reconcile.go:657-684`) | Strings; a demo is always minted nested (R2's test) |
| U3 | Row-shape comparisons with no I/O: `internal/appconfig/syncexec.go:67`; `internal/activator/layout.go:124`, `paths.go:49`, `generations.go:135`; `internal/provision/sidecar_reconcile.go:134`, `seedfleet.go:269`, `seedreconcile.go:314`, `seedrollback.go:80,250`, `demo_claim_seed.go:150,201`; `internal/registry/aliassocket.go:43-59`; `cli.go:409` | String comparisons of a row's paths |
| U4 | gVisor OCI binds (`internal/instancectl/ocibundle.go:72-73`) | The bind sources resolve to the demo disk and run tmpfs; witnessed (task 1, run B2) |
| U5 | The native trampoline and its exit record (`internal/instanceexec/exec.go:164`, `exit.go:119`; `exec_rootfs.go:53` is rootfs-only, which demos refuse) | Reads and writes inside one instance's own directories; witnessed (task 1, native demo) |
| U6 | The readiness probes (`internal/instanceexec/probe.go:300-304`, the namespace's exact `instances/_probe` shape; `probe_gvisor_linux.go:73`; `internal/instancectl/gvisorprobe.go:30`) | Only the filesystem under `_probe` changes; both probes passed on their tmpfs (task 1) |
| U7 | The agent's nested gate (`internal/host/agent.go:1792`) | The three views are still nosymfollow mounts |
| U8 | Demo restore and its init proof (`internal/activator/demo_durability.go:105-200`) | Same-directory atomic writes inside the instance directory |
| U9 | Same-directory atomic renames in the instance and run trees: `internal/activator/canonlink.go:43`; `instancefs.WriteAtomic` (`instancefs_linux.go`); `internal/appconfig/sync.go`, `dropin.go`; `safefile`; and, for non-demo or HA rows only, `installed.go:58`, `harecord.go:74`, and `backend_exec.go:1176` (the quarantine) | Source and target are in one directory, so one filesystem |
| U10 | The claim snapshot's read of the DB (`internal/host/demo_claim_snapshot.go:26`; `internal/democlaim/source_linux.go:135`) | Read through the view; the scratch is its own loop image (spec §7.4) |
| U11 | The snapshot scratch's device check (`internal/instancectl/demo_snapshot_linux.go:40`) | Compares its own mount with its parent, under `/var/lib` |
| U12 | Legacy claim-launch cleanup on every start and stop (`internal/instancectl/legacy_claim_cleanup.go:17-25`, `claimlaunch_snapshot.go:20,65`) | Removes files inside one instance directory |
| U13 | Purge's version pins (`internal/instancectl/demo_versions.go:51`) | Reads `<data>/...` generations on the root volume |
| U14 | The nested config reaper (`internal/appconfig/syncexec.go:1667`) | Lists `<data>/instances`; skips `lost+found` silently (`ReadDir` error, `continue`) |
| U15 | The platform litestream glob (`internal/ops/litestream.go:399`) | `filepath.Glob` ignores the unreadable `lost+found` |
| U16 | Bootstrap's directories and `chown -R /data` (`internal/host/bootstrap.go:517-529, 798`) | Unchanged. A re-bootstrap with the disk mounted would chown `lost+found` and the probe tmpfs to carlos: harmless, and rolls do not run it |
| U17 | The tmpfiles lines (`internal/host/bootstrap.go:72-136`) | Witnessed over the mounts (task 1): owner, mode and `_probe` right on both |
| U18 | Identity-over-time checks, one object before and after: `execsandbox` file and cleanup; `instancectl/server.go:1563`; `edge/static.go`; `mailer/keys.go`; `safefile/reap_linux.go`; `rootstate`; `cgroup`; `hostfiles`; `maintenanceexec`; `demobuild/bundle.go`; `rootfsimage`; `release/digestcache_linux.go`; `stopevidence`; `moves/archive`; `mediahandler`; `history_cli.go`; `instancefs/purge_linux.go`; `dirs_linux.go:289,581`; `activator/rolelaunch*` | Never compare two paths across the new boundary |
| U19 | Control's roots (`internal/instancectl/server.go:383,397`, `DataRoot`, `DemoRunRoot`) | Configuration; purge (C1) and `diskRoom` (C2) are their own rows |
| U20 | `ship_check.go:39-40` | Checks a build image, not a box |

## Tests, and how to run them

- The tests that pass now are ordinary tests, so they guard from today:
  - `go test ./internal/activator -run TestDemoDiskAudit`
  - `go test ./internal/provision -run TestDemoDiskAudit`
  - `go test ./internal/instancectl -run TestDemoDiskAudit`
- The tests that fail now carry the `demodiskaudit` build tag, so `main`'s
  CI stays green:
  - `go test -tags demodiskaudit ./internal/host ./internal/layout ./internal/runs -run TestDemoDiskAudit`
    (`internal/host` needs `TMPDIR` set for its socket tests)
  - The slice that makes each pass removes its tag in the same change.

## What this changes in the slices' scope

- **Slice 5 grows by three production fixes**, each with its pending test:
  - the demo refusal in the box's moves pass (R4, which covers R5);
  - `lost+found` in `HostsFromBoxListing` (C5);
  - `lost+found` in the boot run sweep (C6).

  The plan already gave slice 5 "offline moves refuse a demo route". What is
  new is that it is a real, reachable gap, not a reachability proof.
  `internal/host` and `internal/runs` are in the root binary, so slice 5's
  census covers them.
- **Recommended, outside the census:** a console-side refusal of offline
  and phase-1 moves for demo apps, so the operator gets a clear answer
  rather than a box that will not take part. It would land with slice 5 or
  as a small console change.
- **Slice 6:** the look under the views (C4), already corrected in the plan
  and the spec at rev 4.2.
- No other slice changes. The set-aside, layout migration, the claim
  family, region HA and seeds need no production change for demos, only
  the guards above, which pass today.

## Noticed, not fixed

- `GOOS=darwin go vet ./internal/instancectl` fails on
  `edgefence_test.go:102` (`mustHaveCallsInOrder` undefined), before and
  after this change. The CI cross-compile builds only non-test code, so
  only a darwin `vet` sees it.
