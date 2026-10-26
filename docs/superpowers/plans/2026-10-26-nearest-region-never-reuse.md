# Nearest-Region Never-Reuse Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** No new data-kind record is ever created for a hostname whose earlier data may still exist, so `CONSOLE_APP_REGIONS` can be turned on without the host lifecycle claim (#199, #404).

**Architecture:** A permanent create-only mark per hostname in the console's control store (`control/hosts-used/<host>.json`), written by every data-kind record writer before it persists anything. A one-time activation window drains in-flight work, inventories every place old data could live, and switches the console to `active`. In `active` mode a mark conflict refuses the create. Nothing on the box data path changes.

**Tech Stack:** Go (console, provision, CLI), the release.Store control-store API, one AWS adapter script, one shell change in carloku-infrastructure.

**Spec:** docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md (rev 5, accepted 2026-10-26). Read §1-§5 before any task.

## Rework (2026-10-26, Paul's cut on #404)

Merge B's live window (Tasks 5 and 6 as written below) is replaced by offline activation (spec §3b): `console hosts-used roster`, `activate` and `invalidate` on the console's box with the console stopped, proved by its serve lock. Task 5 shrinks to the start-up gate and the console's serve lock; Task 6's import, close-fleet and complete become the offline `activate` (roster compared in full, including each region's and fleet's targets); Task 7 keeps S1-S4 and recovery marking, with the invalidation latch taken under the admission lock before paging; Task 8 keeps the tripwire, now run before any create is served, and loses the online invalidate door; Task 10 never writes a data-kind record once the history exists. Round history: Task 5 r1-r3, Task 6 r1-r2, Task 7 r1-r2, Task 8 r1, Task 10 r1 (all NOT READY; findings under docs/superpowers/notes/reviews/). The reworked branch gets one whole-branch review, a new round for the parts that changed.

Whole-branch round 1 (`ASTRA-FINDINGS-nearest-region-b-branch-r1.md`): NOT READY, five P1 and three P2; stopping rule 2 (Task 10's and Task 6's families again). Paul ruled on #404: Task 10 never creates a data-kind record in any mode, and an inventoried fleet refuses add-box and reactivation. The fixes (spec §3b, last paragraph) go to round 2 of the whole-branch review.

## Global Constraints

- The rule applies only with claims off (`cfg.HostClaim` false) and Phase 1 off (`CARLOS_MOVES_PHASE1`, moves/switch.go:6). `complete` refuses otherwise.
- Data kinds are every record whose `KindOrDefault()` is not `static` or `service`, plus every sidecar. Exempt creates never mark.
- Marks are create-only (`Put` with `ifMatch ""`) and are never deleted by any code path.
- Request budget: one conditional PUT per data-kind create; one GET of `@mode` per console start; tripwire at start = two listings plus one GET per unmarked record key. No per-request GET, no box changes, no polling.
- One console process per deployment (spec §3a). No code may assume two.
- Copy: every user-facing string comes verbatim from Task 1's approved list. No em dashes. Error fragments, diagnostics and JSON keys are out of copy review.
- Witnesses go through real entry points (HTTP doors and the CLI), with the lifetimes cutover both off and on, as `lifetimes_create_test.go` does. No fixture-only proofs for gates.
- Provider-neutral core: S3 and SSM appear only in the adapter script (Task 11) and the infra repo (Task 12).
- Local tests: only the touched packages, with `-run`. CI runs the full suite.

## Review Focus

1. A create retried after its record landed: it must get the door's ordinary duplicate answer, not S1. Pinned in Task 3 (`TestRetryAfterLandedCreateIsDuplicate`).
2. A host that differs only by a suffix (`app.example.co` vs `app.example.com`) in a bucket listing: it must map to its own host and never to the other. Pinned in Task 6 (`TestBucketListingSuffixHostsStayDistinct`).
3. A store outage during a create in `incomplete` mode: refuse with S2, never create unmarked. Pinned in Task 3 (`TestMarkErrorRefusesInIncomplete`).
4. A console restart during `activating`: it must come back still `activating`, with admissions stopped. Pinned in Task 5 (`TestActivatingSurvivesRestart`).
5. Uppercase or trailing-dot hostnames in adapter output: they normalise exactly as `controlname.ValidHostShape` does, or count as unmapped. Pinned in Task 6 (`TestListingHostNormalisation`).

## Delivery and review sizing

| Merge | Tasks | What Paul can see |
|---|---|---|
| A | 1-4 | dev console: `carlos system hosts-used status` shows mode `incomplete` and the mark count growing as instances are created |
| B | 5-10, 13 | the window, inventory and enforcement, all inert until `complete` |
| infra | 11, 12 | the adapter script; `roll-console.sh` refuses below the floor |
| ops | 14, 15 | switch-on, dev then flagship |

**Own review (AGENTS.md rule 3, security gate or production storage):** Tasks 2, 3, 5, 6, 7, 8, 10, 12. Tasks 1, 4, 9, 11 and 13 are covered by one whole-branch review per merge. Each review has at most three rounds (stopping rule 1).

## File map

- Create `internal/provision/hostsused.go`: mark store, mode store, `DataKind`.
- Create `internal/provision/hostsused_map.go`: pure listing-to-hostname mapping.
- Modify `internal/provision/record_sequence.go:120` (`WriteRecord`): kind immutability.
- Create `internal/console/hostsused.go`: gate state, `markForCreate`, admissions, doors.
- Create `internal/console/hostsused_inventory.go`: roster, sources 1 and 4, import, `complete`.
- Create `internal/console/hostsused_tripwire.go`: start-up check.
- Modify `internal/console/apiinstances.go` (arms at :1702, :1706; region resolution :1225-1250), `apiinstanceseed.go:82-87`, `apisidecars.go:391`, `lifetimes_create.go:107` and `:370`, `fleets.go:578`, `regionconfig.go:10`, `regioncandidates.go`, and the offline move admission doors (`apiinstancemove_offline.go`).
- Create `system_hostsused.go` (CLI). Modify `accounts_record_sequence.go:17-45`.
- Create `scripts/hosts-used-scan-aws.sh` (adapter).
- Modify `README.md` ("App regions rollback floor", "Turning app regions on").
- carloku-infrastructure: `scripts/roll-console.sh`.

---

### Task 1: Copy review of every new string (Paul)

Runs in parallel with Tasks 2-3. Blocks any task that writes a string.

- [ ] Extract S1-S8 (spec §6), the operator log line, the `status` output lines (Task 4) and the README text (Task 13) into the copy-review skill's format.
- [ ] Run copy review and apply Paul's edits verbatim to spec §6.
- [ ] Commit the approved list as `docs/superpowers/notes/copy/nearest-region-never-reuse.md`.

**Done when:** Paul has approved every string and the approved list is committed.

### Task 2: History store, data-kind predicate, kind immutability (own review)

**Files:** Create `internal/provision/hostsused.go` and `hostsused_test.go`. Modify `internal/provision/record_sequence.go:120`. Test `internal/provision/record_sequence_test.go`.

**Interfaces (produces):**
- `const HostsUsedPrefix = "control/hosts-used/"`
- `func HostsUsedKey(host string) string`: `""` for a host failing `ValidHostShape`.
- `type HostUse struct { Host, Account, App, Kind, Source string; At time.Time }` (json snake_case).
- `func MarkHostUsed(ctx context.Context, s release.Store, u HostUse) (fresh bool, err error)`: `ErrCASConflict` gives `(false, nil)`.
- `func HostIsUsed(ctx context.Context, s release.Store, host string) (bool, error)`
- `func (r Record) DataKind() bool`
- Mode: `HostsModeIncomplete`, `HostsModeActivating`, `HostsModeActive`, `HostsModeInvalidated`. `func ReadHostsMode(ctx, s) (mode, etag string, err error)` (absent gives incomplete). `func WriteHostsMode(ctx, s, mode, ifMatch string) (string, error)`. Key `control/hosts-used/@mode`.
- `type HostsFloor struct { Version, Commit string }`, key `control/hosts-used/@floor`, with `ReadHostsFloor` and `WriteHostsFloor`.
- `var ErrKindChange = errors.New("provision: a record's kind cannot change")`

- [ ] Write the failing tests: `TestMarkHostUsedCreateOnly` (first call fresh, second not, body unchanged), `TestMarkHostUsedStoreError` (error passes through), `TestDataKindExemptsStaticAndService` (`""` and `instance` true, addr-backed `instance` true, `static` and `service` false), `TestHostsModeDefaultsIncomplete`, `TestWriteRecordRefusesKindChange` (`before` kind static, body kind instance gives `ErrKindChange`; same kind passes; `before` `{}` passes).
- [ ] Run `go test ./internal/provision -run 'TestMarkHostUsed|TestDataKind|TestHostsMode|TestWriteRecordRefusesKindChange'`. Expect FAIL.
- [ ] Implement. `WriteRecord` decodes only the `kind` field of `before` and `body` when `before` is not `{}`, with `""` read as `instance`.
- [ ] Run the tests. Expect PASS. Run `go test ./internal/provision -run 'Update|Record'`. Expect PASS.
- [ ] Commit `provision: hostname history store, data-kind predicate, kind immutability`.

**Done when:** the five tests pass and every existing record-update test still passes.

### Task 3: Mark in every create writer (own review)

**Files:** Create `internal/console/hostsused.go` and `hostsused_writers_test.go`. Modify `apiinstances.go` (before :1702 and :1706), `apiinstanceseed.go:82-87`, `apisidecars.go:391`, `lifetimes_create.go` (before `BeginAllocation` at :107).

**Interfaces:**
- Consumes `provision.MarkHostUsed`, `Record.DataKind`, `ReadHostsMode`.
- Produces `func (s *Server) markForCreate(ctx context.Context, u provision.HostUse) *doorRefusal`. With mode `incomplete`, a conflict passes and an error gives 503 S2. With mode `active`, a conflict gives 409 S1 and an error gives 503 S2. The `s.hostsMode()` accessor reads a field set at start (Task 5 adds transitions).

- [ ] Write the failing tests, each through the real door with lifetimes off and on:
  - `TestCreateDoorsMarkBeforePersisting`: a store wrapper records Put order, and for instances create, canary-shaped, `--region`, app-region, seed, import and sidecar the mark key's Put precedes the record Put (or the `BeginAllocation` row).
  - `TestExemptCreatesDoNotMark`: attach (both arms), static first create and a temporary static create write no mark.
  - `TestRetryAfterLandedCreateIsDuplicate`: the second identical create gets the door's existing duplicate answer.
  - `TestMarkErrorRefusesInIncomplete`: a Put error gives 503 and no record.
  - `TestUsedHostRefusedEverywhereWhenActive`: mode forced active, an existing mark, and every door and region (console's own included) gives 409 S1.
  - `TestEveryCreateWriterMarksFirst`: a source-scan guard over `internal/console/*.go` lists every call of `provision.CreateRecord`, `provision.CreateSidecarRecord`, `provision.CreateRecordReplica` and `s.store.BeginAllocation`, and fails on any call site missing from the allowlist of sites Task 3 covers.
- [ ] Run `go test ./internal/console -run 'TestCreateDoorsMark|TestExemptCreates|TestRetryAfterLanded|TestMarkError|TestUsedHostRefused|TestEveryCreateWriter'`. Expect FAIL.
- [ ] Implement. The mark goes after the door's own record-exists read and every other check, immediately before the persisting call. Sidecars use the sidecar host name and kind `sidecar`.
- [ ] Run the tests. Expect PASS. Run `go test ./internal/console -run 'Create|Sidecar|Seed|Import|Lifetime'`. Expect PASS.
- [ ] Commit `console: every data-kind create writer marks its hostname first`.

**Done when:** every listed door marks before persisting in both lifetimes states, exempt creates do not mark, and the guard fails on an unlisted writer.

### Task 4: `hosts-used status` door and CLI (first visible slice)

**Files:** Modify `internal/console/hostsused.go`. Create `system_hostsused.go` and `system_hostsused_test.go` (root CLI).

**Interfaces:**
- Produces operator door `GET /api/system/hosts-used/status`. It returns JSON `{mode, marks, inflight_creates, pending_allocations, pending_retirements, unfinished_moves}`, with the last four filled by Task 5 (0 until then). `marks` counts keys under `HostsUsedPrefix`, listed on request.
- `carlos system hosts-used status` prints them with Task 1's approved lines.

- [ ] Write the failing tests: `TestHostsUsedStatusDoor` (operator-only, counts marks), `TestSystemHostsUsedStatusCLI`.
- [ ] Run them. Expect FAIL. Implement, using the existing `/api/system/*` operator auth. Run them. Expect PASS.
- [ ] Commit, then open merge A (Tasks 1-4) for one branch review.

**Done when:** on dev after merge A, `carlos system hosts-used status` shows `incomplete` and the mark count rises with each new data-kind instance.

### Task 5: The activation window: modes, admissions, drain (own review)

**Files:** Modify `internal/console/hostsused.go`, `apiinstancemove_offline.go` (admission doors) and `fleets.go:578`. Test `internal/console/hostsused_window_test.go`.

**Interfaces:**
- Produces `func (s *Server) admitDataCreate() (done func(), ref *doorRefusal)`: S8 in activating, S5 in invalidated, and an in-flight count otherwise.
- Produces `func (s *Server) admitMoveOrPlace() (done func(), ref *doorRefusal)`: S7 in activating.
- Produces doors `POST /api/system/hosts-used/begin` and `/cancel`. The console reads `@mode` once at start, and doors change it in process and in the store (`WriteHostsMode` with the read ETag) together.
- Drain counts: in-flight from `admitDataCreate` and `admitMoveOrPlace`; any non-terminal `host_allocations` and `record_retirements` row of any writer version; every record whose `Move` is not terminal (one `apps/` listing plus a GET per record, on `status` only).

- [ ] Write the failing tests: `TestBeginStopsAdmissions` (data-kind create S8, offline move start S7, place S7, static create allowed), `TestDrainWaitsForAdmittedMove` (a record with a non-terminal `Move` keeps `unfinished_moves` at 1 until it ends), `TestDrainCountsInflightCreate` (a create blocked inside its handler holds the count at 1), `TestActivatingSurvivesRestart`, `TestCancelReturnsToIncomplete`.
- [ ] Run them. Expect FAIL. Implement. Wrap each data-kind create door's handler in `admitDataCreate` at its top, and the offline-move start doors and `placeAppTarget` in `admitMoveOrPlace`.
- [ ] Run them. Expect PASS. Commit `console: the hostname-history activation window`.

**Done when:** `begin` stops exactly those admissions, the counts fall to zero only when admitted work has finished, and the mode survives a restart.

### Task 6: Inventory, import and `complete` (own review)

**Files:** Create `internal/provision/hostsused_map.go` and its test, and `internal/console/hostsused_inventory.go` and its test.

**Interfaces:**
- `func HostsFromBucketListing(replicaPrefix string, keys []string) (hosts, unmapped []string)`. It maps `<replicaPrefix>/<host>/…`, `moves/<host>/…`, `moves/@offline/<host>/…` and `seeds/<host>/…`, ignores `moves/@lanes/…`, and reports any other key under those roots as unmapped.
- `func HostsFromBoxListing(paths []string) (hosts, unmapped []string)`. Paths are relative to the box's data dir. It maps flat `<host>.db*`, `<host>.env`, `<host>.config.env` and `<host>/`, and `.offline-moves/<host>/…`. For `instances/<id>/…` and `.instances/<id>/…`, the host is the full host named by a file inside; an `id` starting with `_` and no host-named file inside is unmapped.
- `type TargetListing struct { Target, Kind, Prefix, Error string; OK bool; Entries []string }`, the adapter's JSON line format. `Kind` is `bucket` or `box`.
- Doors `POST /api/system/hosts-used/import` (body: TargetListing lines) and `POST /api/system/hosts-used/complete`. Roster: regions and pools from `control/edges/*.json`, fleets from the console's fleet table, and boxes from the edges files and fleet bindings, fixed at `begin`.
- Console-side sources at `complete`: raw keys under `apps/` (every instance and sidecar key, a body decoding to an exempt kind skipped, an undecodable body marked) and every host in `host_allocations`, `record_retirements` and `record_migrations`.
- `complete` refuses when: not activating, any drain count is non-zero, a roster target has no `OK` listing and is not a closed fleet, any unmapped entry exists, the roster changed since `begin`, or `HostClaim` or `MovesEnabled` is on. On success it writes every mark (`Source` = `records`, `tables`, `bucket:<target>` or `box:<target>`), `@floor` (this build's version and commit) and `@mode` = active.
- `carlos system hosts-used import <file>|complete|close-fleet <name>`.

- [ ] Write the failing tests: `TestBucketListingSuffixHostsStayDistinct`, `TestListingHostNormalisation`, `TestHashedInstanceDirMapsByInnerFile`, `TestHashedInstanceDirWithoutHostIsUnmapped`, `TestInventoryMarksOrphanSeedSnapshot`, `TestInventoryMarksRawRecordKeys` (Trash app, orphan, soft-deleted account, malformed body), `TestCompleteRefusesFailedSource`, `TestCompleteRefusesUnmappable`, `TestCompleteRefusesRosterChange`, `TestCompleteRefusesClaimsOrPhase1`, `TestCompleteRefusesPendingAllocationAnyVersion` (Astra round 3: mark H, begin an allocation, fail the record write, scan finds H's bucket data, so `complete` refuses until recovery ends the allocation), `TestLocalOnlyLeftoverRefused` (a box listing names H with no record and no bucket data, so after `complete` a create of H gets S1), `TestHistoricalOnlyNameAllowed` (H with no current data anywhere and no mark can be created).
- [ ] Run `go test ./internal/provision -run 'Listing|Hashed' && go test ./internal/console -run 'Inventory|Complete|LocalOnly|HistoricalOnly'`. Expect FAIL.
- [ ] Implement. Run the tests. Expect PASS. Commit `console: hostname inventory, import and complete`.

**Done when:** every refusal above is witnessed and a clean inventory ends in `active` with the floor written.

### Task 7: Enforcement in `active` (own review)

**Files:** Modify `lifetimes_create.go:370` (`allocRecordLocked`), `apiinstances.go:1225-1250`, `regioncandidates.go` and `regionconfig.go:10`. Test `internal/console/hostsused_active_test.go`.

**Interfaces:**
- In `active`, `allocRecordLocked` publishes only when `HostIsUsed` is true for the allocation's host. An absent mark sets mode `invalidated` (store and process), pages through the existing alert path and leaves the allocation pending. In `incomplete`, it marks create-only and ignores a conflict.
- `appRegionsOn()` becomes `s.cfg.AppRegions && s.cfg.HomeRegion != "" && s.hostsMode() == provision.HostsModeActive`.
- A target (region, pool or fleet) not in the examined set from `complete`, or a closed fleet, refuses a data-kind create with S4 and is skipped by the picker. App creation with `--place` on it (apicli.go:411-445) also gets S4.

- [ ] Write the failing tests: `TestConcurrentCreatesOneWins` (two apps, one new host, a barrier before the mark: exactly one publication and one refusal of any kind), `TestRecoveryRefusesUnmarkedPublication` (both replay branches, lifetimes_recovery.go:201 and :207), `TestStoredNonHomeRegionBeforeComplete` (an app with a stored non-home region creates there as today in `incomplete`, and the switch assigns no new non-home region), `TestNearestRegionAfterComplete`, `TestUnexaminedTargetRefused`, `TestClosedFleetRefused`.
- [ ] Run them. Expect FAIL. Implement. Run them. Expect PASS.
- [ ] Commit `console: enforce the hostname history once active`.

**Done when:** all six witnesses pass with lifetimes off and on.

### Task 8: Tripwire, invalidation and restore (own review)

**Files:** Create `internal/console/hostsused_tripwire.go` and its test. Add the door `POST /api/system/hosts-used/invalidate`.

**Interfaces:** `func (s *Server) hostsTripwire(ctx context.Context) error` runs at start when mode is `active`. It lists `apps/` and `HostsUsedPrefix`, GETs each record key with no mark, and enters `invalidated` on any data-kind body or undecodable body.

- [ ] Write the failing tests: `TestTripwireInvalidatesOnUnmarkedRecord`, `TestTripwireIgnoresExemptUnmarked`, `TestRestoreDroppingMarksInvalidates` (delete one mark key from a test store and restart, so invalidated, S5 on data-kind creates, and the switch off), `TestReinventoryLeavesInvalidated` (begin, clean scans, complete, active).
- [ ] Run them. Expect FAIL. Implement. Run them. Expect PASS. Commit `console: hostname-history tripwire and invalidated mode`.

**Done when:** a dropped mark or an unmarked data-kind record found at start turns creates and the switch off until a full re-inventory completes.

### Task 9: Cut `apps place`

**Files:** Modify `internal/console/fleets.go:578`. Test `internal/console/fleets_place_cut_test.go`.

- [ ] Write the failing test `TestPlaceRefusedAfterActivation`. Through `handleAPIPlace` (:729), `handleAppPlace` (:791) and `handleFleetPlacePage` (:834) in `active` or `invalidated`, an existing app gets S3, the registry is not opened and no record changes. In `incomplete`, behaviour is today's. `carlos apps create --place fleet/<f>` still succeeds.
- [ ] Run it. Expect FAIL. Implement the refusal as the first statement of `placeAppTarget`. Run it. Expect PASS. Commit.

**Done when:** all three entry points refuse with no write after activation.

### Task 10: Cut `accounts migrate` resurrection, and the CLI floor (own review)

**Files:** Modify `accounts_record_sequence.go:17-45` (`putMigrationObject`, `validateMigrationRecords`). Test `accounts_record_sequence_test.go`.

- [ ] Write the failing tests: `TestMigrateRefusesResurrection` (migrate, delete the destination record, migrate again: S6, with lifetimes off and on), `TestMigrateIdenticalDestinationPasses`, `TestMigrateUnrelatedObjectsPass`, `TestMigrateMarksBeforeCopy` (in `incomplete`, a data-kind record copy marks first), `TestCLIRefusesBelowFloor` (an `@floor` naming a later version makes `accounts migrate` refuse before any write).
- [ ] Run `go test . -run 'TestMigrate|TestCLIRefusesBelowFloor'`. Expect FAIL. Implement. Data-kind is decided by decoding the record body's `kind`. Run them. Expect PASS. Commit.

**Done when:** a re-run can never recreate a deleted data-kind record after activation, and an old-floor CLI refuses.

### Task 11: AWS adapter scan

**Files:** Create `scripts/hosts-used-scan-aws.sh`.

- [ ] Write the script. It takes `--profile`, the roster JSON from `status` and an output file. For each region bucket it lists current objects under the configured replica prefix, `moves/` and `seeds/` with `aws s3api list-objects-v2`, all pages. For each box it runs a read-only `find <data dir> -maxdepth 3` through `aws ssm send-command`. It emits one `TargetListing` JSON line per target with `ok:false` and the error on any failure. It never writes or deletes.
- [ ] Dry run on dev with the operator profile. Import with `carlos system hosts-used import`, check `status`, then `cancel`.

**Done when:** the dev dry run lists every roster target with `ok:true`, or a named failure, and the import reports no unmapped entries.

### Task 12: `roll-console.sh` floor (carloku-infrastructure; own review)

**Files:** carloku-infrastructure `scripts/roll-console.sh` and a test beside it in that repo's existing style.

- [ ] Write the failing test: with a fake `@floor` naming commit C, rolling a checkout that does not contain C exits non-zero before building, and a checkout containing C proceeds.
- [ ] Implement. Read `control/hosts-used/@floor` with the operator profile. If present, require `git merge-base --is-ancestor <commit> HEAD` in the checkout. Absent means no floor.
- [ ] Run the test. Expect PASS. Open the infra PR and merge it **before** Task 14 step 3.

**Done when:** the infra script refuses a below-floor console, with a passing test, merged.

### Task 13: README

**Files:** Modify `README.md`.

- [ ] Add, from Task 1's approved text: the modes, the activation window runbook (announce, `begin`, `status` to zero, scan, import, `complete`), the one-console assumption, the floor for the console and `carlos accounts migrate`, the restore rule, closing a fleet, and to "Turning app regions on" a step 0 (window completed) and new probe hostnames on every run.
- [ ] Commit. Open merge B (Tasks 5-10, 13) for its branch review once the own-review tasks are approved.

**Done when:** merge B is reviewed and merged.

### Task 14: Switch-on, dev (operator; Paul's go)

- [ ] Roll the release with merges A and B to the dev console. Boxes are unchanged. Then update the operator's `carlos` CLI.
- [ ] Announce the window. Run `begin`, then `status` until every count is 0.
- [ ] Run Task 11's scan for every roster target, then `import` and `complete`. Check `status` says `active`.
- [ ] Check: create a data-kind instance and a sidecar in each region, delete them, and recreate each host in every region (all S1). Create a new host through nearest-region and check its region.
- [ ] Run README "Turning app regions on" steps 1-6 on dev, with new probe names, and `scripts/region-service-gate.sh <probe-host> <build> <other edge EIPs>` for every eligible region.

**Done when:** dev is `active`, the recreation checks are refused, and every region passes the service gate.

### Task 15: Switch-on, flagship (operator; Paul's go)

- [ ] Confirm Task 12 is merged, then roll the flagship console.
- [ ] Run the window as in Task 14.
- [ ] Run README "Turning app regions on" step 5 (probes per eligible region, with the gate), then step 6 (switch on).

**Done when:** flagship is `active`, every region's gate passes and `CONSOLE_APP_REGIONS=on` places new apps in their nearest region.
