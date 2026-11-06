# Nearest-region placement without claims: no new record over data that still exists

Rev 5, 2026-10-26, **accepted 2026-10-26** (Paul). Branch `design-nearest-region-199`. Design review is over (AGENTS.md stopping rule 1): Option B had three Astra rounds (docs/superpowers/notes/reviews/ASTRA-FINDINGS-nearest-region-optionB-r1.md, -r2.md, -r3.md). Round 3's P1, a marked allocation started before activation publishing after `complete`, is closed by the cut Paul accepted: a one-time activation maintenance window (§3a). Rev 5 adds that window and round 3's three P2 fixes and nothing else.

## 1. The invariant

**No new data-kind record can be created for a hostname whose data from an earlier record still exists anywhere a box could read it.**

The hazard is data that still exists, not names ever used. **Option B is bound to claims off (`HostClaim` false) and Phase 1 off (`CARLOS_MOVES_PHASE1`, moves/switch.go:6, default off).** `complete` refuses with either on. In that configuration, once a hostname's data is gone it is harmless to reuse, because every reader sees current objects and present files only:
- A wake restores through `lease.Restore` (lease.go:533). Its litestream S3 client lists with `ListObjectsV2` and GETs without a version id (litestream v0.5.14 `s3/replica_client.go:1405`, `:657`).
- Staging promotion lists current objects and copies without a version id (mirror.go:616, :683).
- `db pull`, `db query`, forwarding and dbreads use the same `ReadReplicaClient` (apidb.go:492, host/dbreads.go:154).
- Seeds read replica coordinates (seeddoer.go:28) and place snapshots by an unversioned GET (seedwiring.go:27, release/store.go:924).
- Offline stage, seal and land mirror, record and check current listings (movesoffline_stage.go:174, movesoffline_seal.go:473, movesoffline_land.go:700).
- The warm cache needs a present database (backend_exec.go:819).

Pinned-version reads exist (`SealedClient.OpenLTXFile`, moves/sealedclient.go:147), but they belong to the claims and Phase 1 generation machinery, which Option B excludes. This is not a repository-wide property.

Noncurrent versions also expire after `data_noncurrent_days`, 7 by default (deployment-buckets/main.tf:95-100).

**Mechanism.** A permanent create-only mark `control/hosts-used/<host>.json` means "this hostname may hold data". After activation, a data-kind create whose mark PUT conflicts is refused (S1), whether the conflict comes from an old mark or a concurrent winner, since the store gives one answer for both (release/store.go:34-46). Marks are never cleared: conservative and cheap.

**No-data kinds (exempt, never marked):** `static` and `service`. `RouteFor` derives a DB path only when `DerivesPaths` holds, that is an addressless `instance` (provision.go:456-458, reconcile.go:505). `ValidateShape` refuses hibernate on `static` (provision.go:710-720), requires an upstream for `service` and refuses hibernate with one (:722, :731), and refuses the replica role on both (:656). Seed and import refuse both (apiinstanceseed.go:90). Updates revalidate shape. Plan task 1 adds `Kind` immutability. An addr-backed `instance` is not exempt, because its `Addrs` can change (apiinstances.go:2110). Sidecars are always data kinds.

## 2. Writers (mark first, after every other check of the door)

Each writer first reads its own record and answers with the door's duplicate response if it is present. The rail does this read only in the home bucket (createleftovers.go:136), so the mark step does it itself. Then it marks, then it persists.

| Writer | Mark |
|---|---|
| lifetimes on: `createRecordWithLifetimeLocked` for the instance door (apiinstances.go:1702) and `createSeedRecord` (apiinstanceseed.go:84; seeds and imports, apiinstanceimport.go:179) | before `BeginAllocation` (lifetimes_create.go:107) |
| lifetime recovery: every replay branch publishes through `allocRecordLocked` (lifetimes_recovery.go:201, :207) | inside `allocRecordLocked`: after activation it publishes only if the mark exists. An absent mark invalidates the history (§4) and leaves the allocation pending. Before activation it marks create-only and ignores a conflict |
| lifetimes off: `CreateRecord` (apiinstances.go:1706), `createSeedRecord` (apiinstanceseed.go:87) | immediately before the write |
| sidecars, always the direct writer even with lifetimes on (`CreateSidecarRecord`, apisidecars.go:391) | immediately before the write |
| attach (domainattach.go:250, :675), deploy's first create (deploy.go:1023), temporary static sites | exempt: **no mark** |
| `carlos accounts migrate` (accounts_record_sequence.go:17-40) | **cut:** it never creates a data-kind record, in any mode (S6, §3b). An identical present destination and unrelated objects still migrate. It retains its sources (accounts.go:69), so a re-run would otherwise resurrect a record |
| `internal/hostops` writers | claims-on only, unreachable with claims off (#404). A witness asserts that |

A successful mark followed by a failed write or a crash leaves the hostname refused for ever. That is accepted.

## 3. Inventory: hazard-complete, once

**Roster**, fixed when the operator opens the window: every region and pool from `control/edges/*.json`, every fleet in the console's fleet table, and every box in those edges files and fleet bindings. **Sources**, each one a union of marks:
1. **Current records:** raw keys under `apps/`, whatever the body, including Trash, orphans, soft-deleted or missing accounts and malformed bodies (the strict listings skip these: reconcile.go:2509, provision.go:2980, sidecar.go:353). Only a body that decodes to an exempt kind is skipped.
2. **Current objects** in every roster region's data bucket, under the box's **configured** replica prefix (`activator.Config.Prefix`, activator.go:147, read from each box's configuration, not assumed) and under `moves/`, `moves/@offline/` and `seeds/` (`seeds/<host>/<id>/snapshot.db`, read by boxes at seedwiring.go:25). An orphan snapshot whose seed record is gone still marks its host.
3. **Local data on every box** (platform, pool, fleet) under its configured data directory: flat `<host>.db*` and `<host>` entries, nested `instances/<InstanceID>` and `.instances/<InstanceID>`, and `.offline-moves/<host>`. A hashed `InstanceID` (`_` + prefix + hash, provision.go:3127-3145) maps to its hostname by the full host in the file names inside (provision.go:3147-3158).
4. **Console tables:** `complete` refuses while **any** `host_allocations` or `record_retirements` row is not terminal, whatever console version wrote it (§3a).

Deleted history and noncurrent versions are not sources, because they are harmless (§1).

**`complete` refuses** on any failed, partial or unmappable source (an object key or directory it cannot map to a hostname), a roster change since `begin`, a pending row from source 4, an unfinished move, or claims or Phase 1 on. Provider discovery (S3 listing, an SSM read-only listing) lives in the adapter in infra. The core imports lists per target, each with its result.

**An uninventoried fleet can be closed instead.** Its old data is reachable only by a record placed on that fleet. Platform boxes never mint fleet records, and fleet boxes mint only their own fleet's (`inScope`, reconcile.go:443-455). Moves refuse fleet routes (apiinstancemove.go:65), and placement changes are cut (§5). A closed fleet refuses data-kind creates placed on it and app creation with `--place` on it (apicli.go:411-445), with S4. Regions and pools cannot be closed. Their inventories must succeed.

**After completion, unexamined targets are refused.** A region, pool or fleet that was not in the roster gets S4 for data-kind creates, and the nearest-region picker skips it, until its own inventory is imported.

**A fleet created after completion is recorded at its first box (#519, 2026-11-02).** Activation records every fleet on its roster, so a fleet the history has not recorded was created since. No box of it existed before completion, so none holds its old data. Its first add-box, with the console serving, records the fleet as examined before it adds the box: its targets are its bucket, its boxes so far and the new box, and the new label is its first box (`first_box`). Its next add-box is N9 like any recorded fleet's, except its first-box label while no box of that label is active, which completes the enrollment. A box is never added before the record lands and never detached, so a write of the mode that errs, lands late or never lands is finished by the same add-box again (Paul's ruling on Astra r2; `TestNewFleetEnrollmentSimulation`). A bucket that a closed fleet also uses was never scanned: such a fleet is left unrecorded and completes offline, as before. **What this takes on trust (Paul, 2026-11-02, on Astra r1 P1 1):** the console never reads a fleet's bucket or boxes, so storage the owner names is examined as new, as anything they copy into an examined fleet's storage later would be. The first-box label stays completable after a detach, on the same terms. A registry restored to a snapshot from before activation is outside it too.

**A group member that joins a region is not a target the history waits for (Paul's ruling on #421, 2026-11-06, option A).** S4's coverage check refuses every data-kind create in a region whose edges files name a box that completion did not record, because a box that joins from infra may carry old data on its disk. Each replacement in a region's Auto Scaling group mints a new `g-` reference, so before this ruling every replacement refused all data-kind creates in its region, legacy creates included, until the history was completed again offline. A group box cannot carry old data: it starts from the launch template with a root volume deleted on termination, `restore-box` refuses group boxes (durability §3.1 item 3), it runs no unit, platform or non-hibernating records (region HA §6.1), and it holds only copies of state in its region's data bucket. So the coverage check skips a box's `box:` target only when the current HA capacity observation proved the box a group member of that region: its edges file was read within the region's scope, its signed identity verified, its reference is `haGroupReference` of that identity's account and instance, no other file conflicts with it, the configuration does not pin its reference as a fixed box, and every edges file naming it is its own (key and `box_id` are its reference) (`provenGroupTarget`). The box's data bucket stays a checked target. A member the observation has not proved, or no observation, or a stale one, refuses as before. Nothing is written to the mode: the excused box never becomes a recorded target. **What this takes on trust:** a box whose host.env an operator deliberately switches to `CARLOS_BOX_REFERENCE=group` is treated as a group box. The proof needs a fresh edges file. A terminated member's file is deleted by the departure scan, and until it is, that file refuses as before.

## 3a. The activation window (accepted 2026-10-26)

A one-time maintenance window wraps the inventory. It closes round 3's P1: a marked allocation started before activation and still pending could otherwise publish over old data after `complete` (recovery's "our slot, absent record" branch, lifetimes_recovery.go:204).

1. **`carlos system hosts-used begin`** puts the console in **activating**. It stops admitting data-kind creates (S8), offline move admissions and their cleanup (S7), and `apps place` (S7). Exempt kinds and every other door keep working.
2. **Drain.** Work admitted before `begin` finishes on its own. In-flight create and place requests are counted in process and leave when their handler returns. Offline moves already admitted keep running on boxes from record state, since the worker dispatches them itself (movespass.go:1149, movesoffline.go:416). Lifetime recovery keeps settling allocations and retirements. `carlos system hosts-used status` reports what is left: in-flight requests, pending `host_allocations` and `record_retirements` rows of any writer version, and records whose `Move` is not terminal. **The scans may start only when every count is zero.** `status` reads every record body each time it runs: one `apps/` listing (a page per 1,000 keys) plus one GET per record. That is an operator action, not a poll.
3. **Scan and import** (§3), with admissions still stopped.
4. **`complete`** re-checks the drain and every source result, writes `control/hosts-used/@mode` = `active`, and switches the console to **active** in the same step. Admissions resume with the rule enforced.
5. **`cancel`** at any point returns to **initial incomplete**.

**How consoles observe the mode.** The doors live on the console, and a deployment runs one console process (the same assumption self-serve moves plan 1 makes for `console.db`). The roll stops the old process before starting the new one. A console reads `@mode` (`incomplete`, `activating`, `active` or `invalidated`) once at start, before serving, and the doors change it in process and in the store together. Cost: one GET per console start and nothing per request. A second console process is out of scope. The README says so, and it would need its own mode read per create.

## 3b. Offline activation (rev 6, Paul's cut on #404, 2026-10-26)

The live window of §3a is cut. Its build (merge B) took Astra rounds that kept finding interleavings of one cause, the mode checked in one place and acted on in another: Task 5 r1-r3 (the drain, three times; budget spent), Task 6 r1-r2 (a fleet closure waiving an open target; stopping rule 2), Task 7 r1-r2 (a breach's creates; stopping rule 2), Task 8 r1, Task 10 r1 (findings under docs/superpowers/notes/reviews/). Activation and operator invalidation now run offline, on the console's box with the console stopped: `console hosts-used roster` lists what to scan; `console hosts-used activate` (holding the console's serve lock, a flock on `<CONSOLE_DB>.serve.lock` that `console serve` holds for its life, so it refuses while the console runs and the console cannot start under it) reads the console database directly, refuses on any pending lifetime row, any unfinished move or seed, a roster changed since it was taken (target names and each region's and fleet's targets), a missing, failed or unmappable listing, or claims or Phase 1 on, then marks, writes the floor and the active mode; `console hosts-used invalidate` is the operator's invalidation. There is no activating mode, no drain and no in-process counter. On start the console runs the tripwire before it serves a data-kind create; until it passes, data-kind creates are refused (S5) and the region switch stays off. `carlos accounts migrate` never writes a data-kind record once the history exists. Pools are no separate target: their boxes are on the roster through their edges files.

**Round 1 of the reworked branch (Paul's rulings on #404, 2026-10-26).** `carlos accounts migrate` never creates a data-kind record, in any mode: a plan with one refuses before anything is written (S6), since no legacy app with data remains. Once active, a fleet the history recorded (examined or closed) takes no new or reactivated box (N9); growing it means invalidating, adding the box and completing the history again. Every data-kind create, at the one step each writer passes before its mark (`gateDataCreate`: the lifetimes-off record create, the sidecar create, the lifetime create), is refused while the start-up check has not passed (S5), on an unexamined or closed target (S4), and when the region's or fleet's targets now include one activation did not record (S4; a box that joins a region does so from infra, so the create is what is refused; targets that cannot be read refuse with S5). `console serve` refuses on any serve-lock error, `roster` takes the lock too, placement refuses when the mode cannot be read, and a box listing's platform-suffixed name marks every host-like prefix of its stem (`<host>.backup.db` marks `<host>`).

## 4. Modes and the floor

| Mode | Behaviour |
|---|---|
| **initial incomplete** (from the release until `complete`) | today's behaviour: the rail in the home region only, and creates honour an already stored non-home app region as today (apiinstances.go:1232). `CONSOLE_APP_REGIONS=on` has no effect: no new non-home app regions are assigned, and the console logs that once |
| **active** | §1-§3 enforced; nearest-region works |
| **activating** (from `begin`) | §3a: data-kind creates, move admissions and `apps place` refused; drain, scan, `complete` or `cancel` |
| **invalidated** (after activation: tripwire, absent mark in recovery, or operator) | every data-kind create refused (S5), nearest-region off, page. Leaving it needs a fresh full inventory and `complete` |

A re-inventory restores the invariant. A create-and-delete during a breach either left current data, which the scan finds, or did not, which is harmless. Live breach records are current records. What a breach already exposed cannot be undone. That is why the floor exists.

**The floor covers every record-writing binary:** the console and the `carlos` CLI's `accounts migrate`. The console's floor is enforced by `roll-console.sh` (carloku-infrastructure). Today it builds the checkout's HEAD after a cleanliness check (roll-console.sh:39). Plan task 12 makes it refuse a version below the floor once `@complete` exists, with a refusal test, landed **before activation**. The CLI's floor is the README and the operator recipe. From this release the CLI also reads `control/hosts-used/@floor` and refuses below it.

**Tripwire** at each console start: list `apps/` keys and `control/hosts-used/`, then GET the body of every record key with no mark, to tell exempt kinds from breach records. Cost per start: two listings (one page per 1,000 keys) plus one GET per unmarked record, which is every current static and service record. There is no per-request cost.

**Restores:** restoring console SQLite alone is safe. A control-store restore must keep the union of marks. Any restore that may have dropped keys enters **invalidated**.

## 5. Placement and moves

- **`apps place` is cut after activation:** refused (S3) at the top of `placeAppTarget` (fleets.go:578), its only implementation, called by the API (:747) and both page entry points (:810, :859). The refusal comes before its temporary-app check, before the registry is opened and before any write (`SetPlacement` :679, `SetRecordRegion` :702). The create-versus-place race and route-only rows therefore never arise. Placement at app creation (`carlos apps create --place fleet/<f>`, apicli.go:411) stays, and its instances go through the gated door.
- **Offline moves:** a host created after activation is never recreated, so a move destination can hold only that host's own older data. Promotion mirrors staging exactly (mirror.go:185-216, deletes at :332). On versioned buckets the deletes leave noncurrent versions for `data_noncurrent_days`, the same time-limited recovery as today. Landing parks local warm files (movesoffline_land.go:550-596). Hosts reused before activation are scoped out: the operator runbook's destination check stays their guard.
- **Remedy:** choose another hostname. No string points at moves.

## 6. Strings (drafts for Paul's copy review)

- S1: "<host> is in use or has held an app's data before, so it can't be created. Choose another address."
- S2: "Could not check whether <host> is free. Try again."
- S3: "An app's placement can't be changed once it exists."
- S4: "New instances can't be created on <target> yet. Choose another region."
- S5: "New instances can't be created right now. Try again later."
- S6 (CLI): "<host>: not migrated. Its destination record is gone, and recreating it would reuse a hostname that held data."
- S7: "Moves and placement are paused for maintenance. Try again later."
- S8: "New instances can't be created during maintenance. Try again in a few minutes."
- Operator log: "app regions are off until the hostname history is complete"

## 7. Findings

| Round, # | Disposition |
|---|---|
| r1-1 home reuse | fixed: no reuse anywhere; §1 says why gone data is harmless |
| r1-2, r2-5 writers | fixed: §2, mark before `BeginAllocation`, recovery inside `allocRecordLocked`, sidecars always direct, exempt cases unmarked |
| r1-3 concurrency | fixed: a conflict is S1, with one string |
| r1-4, r2-2 inventory | reframed to current data (§1). Sources with configured prefixes and hashed directories, a fixed roster, a window that freezes moves, refusal on any gap. Fleets close; regions and pools cannot |
| r1-5, r2-4 rollback | three modes, a floor over console and CLI, the roll-script refusal as a task before activation, a tripwire with its real cost, and a stated breach cost |
| r1-6, r2-3 placement | cut: `apps place` refused after activation, before any write |
| r1-7 moves | fresh hosts: own data only, time-limited version recovery. Pre-activation reuse scoped out |
| r1-8 move remedy | fixed: another hostname |
| r1-9, r2-5 plan | §8 applies Astra's task table |
| r1-10 table | this table separates fixes, cuts and scope-outs |
| r2-1 migrate | cut: refused at an absent destination after activation |
| r3-1 pre-activation allocation | cut: the activation window (§3a) refuses `complete` while any allocation or retirement is pending, whatever wrote it. Plan witness: Astra's sequence |
| r3-2 freeze boundary | §3a: `begin` stops admissions, admitted moves and placements drain, scans wait for zero |
| r3-3 version reads | §1: bound to claims and Phase 1 off; `SealedClient` attributed |
| r3-4 seed snapshots | §3 source 2 includes `seeds/`; orphan-snapshot witness |
| lifetime design (rev 1) | its mechanisms are gone. Its local and process reuse findings are fixed by §1's invariant |

## 8. Plan

docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md: one plan, with the witnesses from rounds 1-3.

## 9. Switch-on, dev first

1. Roll the marking console and CLI (boxes unchanged), dev then flagship. Land the `roll-console.sh` floor.
2. Announce the window, then `begin`, drain to zero, scan every roster target, import and `complete`. Dev first.
3. Dev check: create a data-kind instance and a sidecar, delete them, then recreate each host in every region (all S1). A new host through nearest-region lands in the nearest region.
4. README "Turning app regions on", steps 1-6, with **new probe hostnames on every run**, and `scripts/region-service-gate.sh` per eligible region, dev then flagship.
