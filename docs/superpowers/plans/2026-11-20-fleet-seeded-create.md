# Seeded instances on a customer fleet (#1139): Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos instances create --app A --host H --seed-file <db>` creates a new instance whose database starts as the file, on a region (slice 1) and on the account's own fleet (slices 2 and 3). Then Eleven moves its four shared services (push, connect, home, cloud) onto its fleet `eleven` with it (slice 4).

**Architecture:**
- A third seed kind, `file`, with `--from`'s states (`reserving` → `ready` → `placed`, abandoned `aborted` → `rolled-back`). It reuses the import door's begin (the create body's `import` object, with `kind: "file"`) and its streamed upload (`PUT .../instances/{host}/import?seed=<id>`).
- Region apps keep today's snapshot key in the region data bucket. Fleet apps get `apps/<sqid>/<app>/seeds/<host>/<id>/snapshot.db` in the deployment bucket, which a fleet box reads through the store door.
- A fleet box cannot write records, so it reports `placed`, `failed` and `rolledback` to a new console door, `POST /api/fleet/seeds/{account}/{app}/{host}/{op}`, authenticated like the replica doors.
- On a fleet a hostname is released only when the owning box proves nothing of the seed is left: a fenced local purge, then an exhaustive listing of both restore-capable prefixes. That rule is enforced in one place.

**Tech Stack:** Go; `release.Store` (deployment bucket, region data bucket, the fleet store door through `internal/fleetapi`); the activator's `instancefs`; the console's record CAS (`provision.SetRecordSeed`); the `carlos` CLI (`clireg`, `apiSession`).

**Spec:** `docs/superpowers/specs/2026-11-20-fleet-seeded-create-design.md` (final after three rounds; Paul ruled no fourth). Authority: `docs/superpowers/specs/2026-10-08-seeded-instances-design.md` ("the seeds spec"). Findings: `docs/superpowers/specs/CODEX-FINDINGS-fleet-seeded-create-R{1,2,3}.md`. Executors read the design and §3 of the seeds spec. Every file:line below was checked at `94857de17`.

## Review log

Plan round 1 (`CODEX-FINDINGS-fleet-seeded-create-plan-R1.md`): NOT READY, 3 P1 and 2 P2, all fixed in this revision. R1-1 app purge bypassed the hold (Task 16 "Every other retirement entrance"); R1-2 `finishSeed` under the record lock deadlocked with lifetimes on (Task 15); R1-3 region file uploads hit the import's one-box rule (Task 5); R1-4 the fleet sweep skipped trashed apps (Task 16); R1-5 delete answers for every aborted reason (Task 16).

Plan round 2 (`CODEX-FINDINGS-fleet-seeded-create-plan-R2.md`): NOT READY, 2 P1, each in a family round 1 also hit, so stopping rule 2 applied. Paul chose (2026-11-20) "state the invariant, enforce it in one place, guard test" for both. R2-1: the rollback proves both local locations empty under the fence (Task 10 step 7.4, D5, `TestFleetFileSeedRollbackLayoutChangedHolds`). R2-2: `seedStorageRefusal` is the one storage prerequisite, shared by begin and upload (Task 16, `TestSeedStoragePrereqBeginMatchesUpload`).

Plan round 3 (`CODEX-FINDINGS-fleet-seeded-create-plan-R3.md`): NOT READY, 1 P1 and 1 P2, both fixed here. R3-1: `seedFleetReady` refuses a claim-enabled console first (Task 16, `TestFileSeedFleetClaimConsoleRefuses`); the reviewer named this a refuse-up-front case matching the plan's declared scope. R3-2 (P2): `seedsFloorFields` takes the box identity and moves context (Task 11, two tests). A fourth round needs Paul's go.

Task 10's own review (Codex, three rounds; design §11): round 1 fixed a transient check failure reported as terminal and a path-based cleanup scan; round 2 put purge and proof in one function that holds its directories (`instancefs.PurgeProven`); round 3 found two more in the same family, all needing a same-uid writer during cleanup. Paul chose (2026-11-20) to **refuse flat boxes for fleet file seeds** (Decision D13). This revision changes Review Focus 4, Task 9's flat test, Task 10 rule 1 and its tests, Task 16's readiness rule and FS-26. Round 4 (on that change): NOT READY, one P1: nested-only does not give the cleanup exclusive access, because nested instances also run as `User=carlos`, separated only by mount namespaces. It named the mixed-layout path (a flat app still awake on a partly migrated box, `internal/layout/pass.go:390`) and the reversion path (the layout pass moving an interrupted placement's database back into the shared flat directory, `plan.go:186`, `pass.go:397`). **Paul accepted this as a known limit (2026-11-20), with no further code.** Nested-only and `PurgeProven` stay, and the threat model is rewritten to say what is trusted (design §3.6 and §11, the comment on `rollbackFleetFileSeed`). FS-26's new text is approved.

Earlier: no plan review before round 1. The design's round history carries into every brief written from this plan (stopping rule 1). Three design rounds: R1 (6 findings), R2 (abandonment family, cut (a)), R3 (R3-1 exhaustive listing, R3-2 staging, R3-3 sweep). The plan review starts at round 1 and has the usual three-round budget.

## Global Constraints

- **Do not reopen the design.** Where the code forced a choice the design did not make, the plan makes it, says so in "Decisions this plan makes", and lists it under "Design gaps found while planning" for Paul.
- **The invariant (design §3.6, cut (a)).** On a fleet, a `file` seed's hostname is released only when its owning box has proved that nothing of the seed is left: no local file and no object under either restore-capable prefix. Nothing else releases it. The proof is made in one function (`provision.rollbackFleetFileSeed`, Task 11), and the door's `rolledback` op is the only way it is reported.
- **Fail closed everywhere.** A listing error, a marker that cannot be read, a fence that does not proceed, a heartbeat that is missing or stale: each means "not proven", never "empty".
- **Nothing a request supplies picks a bucket or a key.** Keys come from `seeds.SnapshotKey` / `seeds.FleetSnapshotKey` on values from the record, after `seeds.Check`.
- **Wire shapes are additive.** `SeedSource.Kind` gains `"file"`; `SeedSource` gains `held` (`omitempty`, Decision D12); `BoxMetrics` gains one `omitempty` pointer; `seedImportReq` gains `kind`. A record or heartbeat written before this change parses the same.
- **Import, `--from` and the swap behave exactly as today** (design §3.7). `--from` on a fleet keeps its current refusal sentence (`seedPlacementRefusal`, `internal/console/apiinstanceseed.go:113-121`).
- **Protocols (see Decisions D1).** `seeds.FileSeedProtocol = 3` (slice 1, region file seeds) and `seeds.FleetFileSeedProtocol = 4` (slice 2, fleet file seeds). `seeds.ProtocolVersion` becomes 3 in slice 1 and 4 in slice 2. `seeds.RequiredProtocol` (1) is unchanged for the old doors.
- **Ratchet (`make code-health`).** Do not grow these: `internal/host/agent.go` (file-lines 3214, at its ceiling), `apimode.go` (4199), `(*Edge).ServeHTTP` (421), `(*Server).handleAPIInstanceCreate` (769), `provision.Reconcile` (811), and `runInstancesCreate`'s `log.Fatalf` count (6). New code goes in new files. Moving a function out of one of these files is fine.
- **Copy.** Every new user-facing string is in the copy table at the end, marked pending. Implementers use the table's text and add a row for anything missing, flagged in the task report. No em dashes; curly apostrophes in prose; CLI errors lowercase with no closing full stop where the surrounding `instances` copy is; neutral examples (`shop`, `example.com`). The UX pass (Task 1) and copy review (Task 2) come before any task that builds copy.
- **Testing.** Targeted `go test ./<pkg> -run '<Names>' -count=1` only. No full suites, `-race` or e2e locally; CI on amadan runs them. Before handing off a task that touches `internal/host` or the root package: `GOOS=darwin go build ./...` and `GOOS=windows go build ./...`. If socket tests fail on path length, `TMPDIR=/tmp/g` after `mkdir -p /tmp/g`. Leave `GOCACHE` at its default.
- **Census.** Every slice except slice 3's console-only tasks changes the root binary's source: the root package (CLI), `internal/provision`, `internal/seeds`, `internal/activator`, `internal/host`, `internal/edge`, `internal/status`. Each such slice ends with `make census-card`, a CLAIMS file, `make census-propose NAME=<branch>`, and an Astra verdict recorded on #280 (AGENTS.md "The census"). Record-writing units added or changed also get entries in a per-slice record-write census file (`internal/provision/fleet_seeded_create_<n>_census_test.go`), layered on main's newest inventory at branch time, in the shape of `fleet_secrets_key_census_test.go`.
- **Reviews.** Per stopping rule 3, only the tasks marked "own review" get one. Everything else is covered by the slice's whole-branch review (Fable) before merge. Each review has the three-round budget and stops at the first round with no P1.
- **Commits.** Subjects under 80 characters, prefixed by area; body after a blank line; end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Each slice is its own branch, landed through `amadan branch merge -squash` once CI is green.

## Review Focus

1. **The interrupted placement (R2-2, deterministic).** The replica uploads, the `placed` report fails, and the member deletes. The rollback purges local data, finds the replica, reports nothing, and the hostname stays held. Empty the fake fleet bucket's prefix and the next pass reports `rolledback`. A second seed at that hostname places its own snapshot (Task 11, `TestFleetFileSeedInterruptedPlacementHoldsHostname`).
2. **An orphaned generation (R3-1).** `head.json` is gone but generation objects remain, so `lease.HasReplica` says false. The rollback must still report nothing (Task 11, `TestFleetFileSeedRollbackOrphanedGenerationHolds`).
3. **Staging under a matching marker (R3-2).** A retry with this seed's marker and objects under `moves/<host>/` reports `failed`. It never promotes or restores them (Task 10, `TestFleetFileSeedRetryRefusesStaging`, `TestFleetFileSeedRestoreOwnNeverPromotesStaging`).
4. **A flat fleet box takes no file seed** (Decision D13). Nothing is minted, fetched, listed or reported there (Task 10, `TestFlatFleetBoxRefusesFileSeed`, `TestFleetFileSeedMintLayout`). A purge still touches only its own instance's temp files (Task 9, `TestPurgeSeedTargetRemovesOnlyOwnInstanceTemps`).
5. **A box that is not the owner.** Its `placed` from another fleet, another box, or naming another seed id changes nothing and answers 409 or the byte-identical 404 (Task 15, `TestFleetSeedDoorRefusals`).
6. **A fleet with one box below the floor, or missing the new heartbeat block.** The door refuses and names the box (Task 14, `TestSeedFleetReadyNamesBoxes`).

---

## File structure

Create:
- `instances_seedfile.go` (root): the `--seed-file` path (`runSeedFileCreate`), the file-seed poll, `instanceDelete` (moved out of `apimode.go`), and the pending-delete answer. Test `instances_seedfile_test.go`.
- `approved_fleet_seeded_copy_test.go` (root): pins the copy table.
- `internal/console/seedfile.go`: `beginFileSeed`, the file branch of the upload, `seedFileReady` (region) and `seedFleetReady` (fleet). Test `seedfile_test.go`.
- `internal/console/apifleetseeds.go`: the fleet seeds door. Test `apifleetseeds_test.go`.
- `internal/console/seedfile_copy.go`: console copy from the table.
- `internal/activator/seedfleet.go`: fleet admission, the staging check and the failure report. Test `seedfleet_test.go`.
- `internal/provision/seedfleet.go`: `rollbackFleetFileSeed` and `FleetSeedHooks`. Test `seedfleet_test.go`.
- `internal/host/seedfleetdoor.go`: the door client and the fleet `SeedObjects`. Test `seedfleetdoor_test.go`.
- `internal/host/seedsfloorprobe.go`: the heartbeat's seeds-floor block. Test beside it.
- `internal/provision/fleet_seeded_create_{1,2,3}_census_test.go`: record-write census entries per slice.

Modify (refs at `94857de17`):
- `internal/seeds/seeds.go` (kinds `:24-31`, keys `:94-136`), `internal/seeds/floor.go` (`ProtocolVersion :28`, `RequiredProtocol :32`).
- `internal/provision/seed.go` (`Unfinished :68-75`, transitions `:162-209`, `SeedAbortUploadBecause :257-266`), `seedreconcile.go` (`seedAction :151`, `finishAbortedSeed :233-255`, `purgeAbortedFromLocal :291`), `reconcile.go` (`:1963`).
- `internal/activator/seedplace.go` (`SeedObjects :24-27`, `seededRestore :101-275`, `seedTempName :329`, `purgeSeedTarget :388-409`, `fetchSeed :493`), `backend_exec.go` (`restorePlain :1077`, staging `:1131`).
- `internal/host/seedwiring.go` (`storeSeedObjects :23-37`, `seedPlacedHook :54-78`, `wireSeedPlacement :149-186`), `seedsfloor.go` (`withSeedsFields :57-68`), `rootseedsfloor.go` (`withRootSeedsFields :143`).
- `internal/status/snapshot.go` (`Probes :44`, `BoxMetrics :651`, `CollectBox :1125`, presence check `:1299`, literal `:1331`).
- `internal/edge/storedoor.go` (`aclRead :688-701`), `internal/edge/edge.go` (`:2412`), `internal/edge/replicaconsole.go`.
- `internal/console/apiinstanceimport.go` (`seedImportReq :35-41`, `beginImport :111-261`, `importGate :305-357`, `handleAPIImportUpload :389-474`, `staleUploadRefusal :498-509`, `runImportUpload :565-656`, `importDeleteRule :977-1070`), `apiinstanceseed.go` (`seedPlacementRefusal :113-121`), `seedfloor.go` (`seedRegionReadyForEdges :41`), `seedsweep.go` (`StartSeedsPass :66`, `seedStale :95-110`, `seedsPass :140`, `snapshotDecision :278`), `seedfinish.go` (`finishSeedOnce :79-146`, `:124`), `routedecls.go` (`:436-438`), `linkedpolicy.go` (`:293-296`).
- Root: `instances_cli.go` (`runInstancesCreate :316-397`, `runInstancesDelete :805-830`), `instances_seed.go` (`apiSeed :16-26`, `seedCell :29-61`), `apimode.go` (`instanceDelete :4478-4487`, moved out), `parity/parity.tsv` (`:67`, `:267`), `parity/cli.tsv` and `docs/parity.md` (generated), `docs/site/cli.md` (`:1396-1400`, `:3620`).

---

## Slice 1: `--seed-file` for region-placed apps

What Paul sees: on dev, after the boxes roll and the floor is published again, `carlos instances create --app shop --host seeded.<dev> --seed-file shop.db` uploads, checks, prints the instance, and the instance's first wake starts on that data. `instances list` shows it as seeded from a file.

### Task 1: UX pass on the CLI output (all slices)

No code. One pass for every slice's copy, so the copy review sees the whole flow once.

**Model:** Opus. **Own review:** no (Paul looks at the mocks). **Census:** none.

**Files:** this plan (mocks, copy table).

- [x] **Step 1:** Render each mock below at 80 columns in a terminal (a scratch file under `$TMPDIR`). Check it against AGENTS.md "Every UI change gets a UX pass": state first, label/value pairs, about a dozen words, problems visible as a state. Fix what reads badly in the mocks and the copy table.

The mocks use neutral names: app `shop`, host `new.example.com`, fleet `main`, boxes `box-1` and `box-2`. Each block is what the CLI prints; a terminal wraps a long line at 80 columns. A console refusal reads `instances create: <sentence>`, so most refusals wrap once, as their siblings (SD-N2, SD-N118) already do.

```
# 1. Create, success, on a fleet. Begin answers before the first line prints.
$ carlos instances create --app shop --host new.example.com --seed-file shop.db
using https://console.example.com as you@example.com
uploading shop.db (24.0MB)
checking shop.db. A large database can take several minutes.
created instance new.example.com (channel stable, fleet main)
  seed file awaiting first start
  the host comes live on the next reconcile pass on its box

# On a region app only the place differs:
created instance new.example.com (channel stable, the home region)

# 2. Refused at begin. Nothing was uploaded, so there is no "uploading" line.
$ carlos instances create --app shop --host new.example.com --seed-file shop.db
using https://console.example.com as you@example.com
instances create: the platform on box-2 in fleet main is below the seeds floor. Update it, then try again.

# The CLI's own refusals (FS-2 and FS-14 come before the "using" line):
instances create: use --seed-file or --from, not both
instances create: a restore is a plain instance. Drop --seed-file.
instances create: a seeded instance is an ordinary instance. Drop --kind, --addr and --role.
instances create: could not read shop.db. Check the path, then try again.
instances create: shop.db must be more than 0 bytes and at most 4 GiB

# The console's begin refusals, fleet:
instances create: shop places its instances in a pool, so it cannot take a seeded instance.
instances create: fleet main has more than one active box. A seeded instance needs a fleet with one active box for now.
instances create: could not confirm every box in fleet main. Try again in a minute.
instances create: the platform on box-2 in fleet main is below the seeds floor. Update it, then try again.
instances create: claim control is on for box-2 in fleet main. Seeded instances are not supported there yet.
instances create: box-2 in fleet main keeps all its instances in one shared directory. A seed file needs a box that keeps each instance in its own.
instances create: This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish.
instances create: This console runs with claim control on. Seeded instances are not supported here yet.

# The console's begin refusals, region (FS-25 and SD-N8 as above):
instances create: a seeded instance runs in this console’s region, the home region. To run new.example.com elsewhere, create it here and then run carlos move.
instances create: Ireland has high availability turned on. seeded instances are not available there yet
instances create: box-2 in the home region are below the seeds floor. Roll the platform there, then publish the seeds floor again.
instances create: this console has no data bucket set up, so it cannot create a seeded instance.

# Between slices 1 and 3 a fleet app keeps --from's answer:
instances create: shop places its instances in a pool or on a fleet, so it cannot take a seeded instance.

# 3. The upload or its check fails.
$ carlos instances create --app shop --host new.example.com --seed-file shop.db
using https://console.example.com as you@example.com
uploading shop.db (24.0MB)
checking shop.db. A large database can take several minutes.
instances create: the upload is not a database that passes an integrity check, so it was not kept.
  the hostname is free again once its box has cleaned up, unless other data is stored under it

# The file changed while it uploaded: the console aborts the seed as it answers.
$ carlos instances create --app shop --host new.example.com --seed-file shop.db
using https://console.example.com as you@example.com
uploading shop.db (24.0MB)
instances create: the upload does not match the file this create began with, so it was not kept.
  the hostname is free again once its box has cleaned up, unless other data is stored under it

# The other endings after "checking", each followed by the same indented line,
# on a region and a fleet alike:
instances create: checking the upload took longer than 30 minutes, so it was not kept.
instances create: could not store the upload. Try again.
instances create: the seed file was not kept, so new.example.com was not created. Try again.
  the hostname is free again once its box has cleaned up, unless other data is stored under it

# 4. The SEED column, one row per value (the columns between are left out).
$ carlos instances list --app shop
HOST            SEED
s1.example.com  seed file awaiting upload
s2.example.com  seed file awaiting first start
s3.example.com  seeded from a file 3f2a9c1e0b7d
s4.example.com  aborting
s5.example.com  not created: the seed file on the box did not match the upload
s6.example.com  not created: the seed file on the box failed its integrity check
s7.example.com  not created: a copy of data already exists for this hostname
s8.example.com  not created: a copy of its data is still in the fleet’s storage
s9.example.com  not created: the upload is not a database that passes an integrity check, so it was not kept.

# The box's log line for s7 (carlos logs):
new.example.com could not start from its seed: a copy of data already exists for this hostname.

# 5. Delete.
# Before the first start (seed file awaiting upload or first start), 202:
$ carlos instances delete --app shop --host new.example.com
using https://console.example.com as you@example.com
new.example.com is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it.

# Already deleted, or the seed failed (any reason but a copy in storage), 409:
instances delete: new.example.com was not created. Its hostname is free again once its box has cleaned up, unless other data is stored under it.

# A copy of its data is still in the fleet's storage (s8 above), 409. The box
# says which place holds it; the console builds the path.
instances delete: new.example.com keeps its hostname while a copy of its data is still in the fleet’s storage, under new.example.com/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set). Remove everything there, and the hostname is free again after the box’s next pass.
instances delete: new.example.com keeps its hostname while a copy of its data is still in the fleet’s storage, under moves/new.example.com/. Remove everything there, and the hostname is free again after the box’s next pass.
instances delete: new.example.com keeps its hostname while a copy of its data is still in the fleet’s storage, under new.example.com/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set) and moves/new.example.com/. Remove everything there, and the hostname is free again after the box’s next pass.

# Placed, or already cleaned up: the ordinary answer, unchanged.
deleted instance new.example.com — its route retires on the next reconcile pass; parked data stays

# Deleting the app permanently from the Trash (console, and the trash sweep's log):
shop can’t be deleted permanently until its fleet box has cleaned up new.example.com, old.example.com.
```

What the pass changed, and why:
- **Begin before the first line** (step 2). A refusal at begin now follows only the `using` line.
- **The success block.** The indented line is `seedCell`'s own value (FS-8), as `--from` prints, not a sentence of its own. The created line carries the place (`fleet main`), as `instanceCreatedLine` prints it today.
- **The SEED cells lead with the seed's state, in the siblings' words**: FS-7 and FS-8 read as `import awaiting upload` and `awaiting stop` do. The box's reasons (FS-27, FS-28) are cut to fit a cell. "so it was not used" repeated what `not created:` already says. The longest new cell is 63 characters. The reused upload sentences (s9) run past 80 in a cell, as an import's `refused:` cell does today; the list is wider than 80 columns anyway (13 columns before SEED).
- **One box, not several.** D8 means a fleet refusal almost always names one box, and "box-2 in fleet main are below" is wrong for one. FS-23, FS-24 and FS-26 are reworded so the verb agrees with one box or many, with the placeholders in the same order.
- **FS-12 is an indented continuation line**, like `the host comes live …` under a create, and says when the hostname is free, not that it is taken. FS-33 no longer says "already being deleted": most of its cases (FS-27, FS-28, an upload failure) are seeds that failed, not deletes. FS-35 is shown on the console's Trash page, where the button says "Delete now" and the words are "delete permanently", so "purged" goes.
- **Four sentences that read wrong for a seed file get rows**: FS-14 (`--restore` with `--seed-file`; the restore sentence names `--from` only), FS-15 (the import's region sentence says "import it here, commit it"), FS-16 (the HA sentence says "imports"), FS-17 (SD-N51 says "this import began with").

- [x] **Step 2:** The begin call goes before the `uploading` line. Today's import prints `uploading` first (`instances_import.go:203`), so a begin refusal would follow an upload line that never happened. The mocks above record that order: block 2 has no `uploading` line.
- [x] **Step 3:** Commit the plan edit: `docs: #1139 plan, UX pass on the CLI output`.

### Task 2: Copy review (all slices)

**Model:** the `copy-review` skill (Luna pass), then Paul. **Own review:** the review is the task. **Census:** none.

- [x] **Step 1:** Run the copy-review skill over the copy table, in the layouts from Task 1. Apply the edits verbatim to the table and mark each row reviewed, keeping the old text in the table's "was" column. Done 2026-11-20 by an Opus pass under the house rules of `copy-review/LUNA-BRIEF.md`; Paul's decisions on the four questions it left are listed under the copy table.
- [x] **Step 1a (Paul):** Approve the table, or edit it. Approved 2026-11-20, with four decisions applied (see under the copy table).
- [x] **Step 2:** Commit: `docs: #1139 plan, approved copy`. Landed as `docs: #1139 plan, Paul's copy decisions`.

Build tasks below use the approved table only.

### Task 3: The `file` kind and its lifecycle in `provision`

**Model:** Sonnet. **Own review:** no. **Census:** yes (`internal/seeds`, `internal/provision`).

**Files:**
- Modify: `internal/seeds/seeds.go`, `internal/seeds/floor.go`, `internal/provision/seed.go`
- Test: `internal/provision/seed_test.go` (table rows), `internal/seeds/seeds_test.go`, `internal/seeds/floor_test.go`

**Interfaces:**
```go
// internal/seeds
const KindFile = "file"            // an uploaded file, --from's states (fleet seeded create design §3.2)
const FileSeedProtocol = 3          // a box that places, and rolls back, a region file seed
const ProtocolVersion = 3           // was 2

// internal/provision
// SeedPublishFile is the upload's last step for a file seed: reserving to
// ready. The sha256 and length were set at begin and checked by the upload.
func SeedPublishFile(id string) func(*Record) error
// SeedAbortFileUploadBecause is SeedAbortUploadBecause for a file seed: only
// while it is still reserving.
func SeedAbortFileUploadBecause(id, reason string) func(*Record) error
// SeedFail is a box's terminal placement failure (design §3.6): a file seed
// from ready to aborted, with Reason. Never an import (SeedRefuse is
// unchanged). It also accepts an aborted file seed and sets only Reason and
// Held (Decision D6), so a rollback that finds a copy can say so. held is
// "", "replica", "staging" or "both" (Decision D12): which of the host's
// two storage locations still holds a copy. It is set, or cleared, on every
// call; only copy-in-storage passes a non-empty one.
func SeedFail(id, reason, held string) func(*Record) error
```
- `Unfinished` (`seed.go:72`): a `file` seed at `placed` is finished.
- `SeedPlace`, `SeedAbort`, `SeedAbortStale`, `SeedRolledBack` are kind-agnostic already (`seed.go:189-201`, `:236-255`, `:276-288`, `:292-294`). Each gets a `file` row anyway.
- The design calls the publish `provision.SeedReady` and the place `SeedPlaced`. The code's names are `SeedPublishReplica` (`seed.go:165`) and `SeedPlace` (`seed.go:189`). This task adds `SeedPublishFile` beside the replica one and leaves `SeedPublishReplica` replica-only.

- [ ] **Step 1: Failing tests**
  - `TestSeedLifecycleFileKind`: a table beside the replica and import rows. `SeedPublishFile` accepts `file` from `reserving` and refuses `replica` and `import`. `SeedPublishReplica` still refuses `file`. `SeedPlace` takes `file` from `ready`. `SeedAbort` takes it from `reserving` and from `ready`. `SeedRolledBack` takes it from `aborted`.
  - `TestUnfinishedFilePlacedIsFinished`: `file`+`placed` is finished. `file`+`ready`, `file`+`aborted` and `file`+`committed` are not.
  - `TestSeedFailFileOnly`: `ready` → `aborted` with `Reason`. An `aborted` file seed keeps its state and takes the new `Reason` and `Held`; a later call with `held` "" clears it. A `held` outside the four values is refused. `import` gets `ErrSeedConflict`, and so do `reserving`, `placed` and another id.
  - `TestSeedAbortFileUploadOnlyWhileReserving`.
  - `TestMoveBlockFileUnplaced`: `MoveBlock` answers `SeedMoveUnplaced` until `placed`.
  - `seeds`: `TestKindFileIsNotAKnownImport`, and the protocol constants (update any test that pins `ProtocolVersion == 2`).
- [ ] **Step 2:** `go test ./internal/provision -run 'TestSeedLifecycleFileKind|TestUnfinishedFile|TestSeedFailFile|TestSeedAbortFileUpload|TestMoveBlockFile' -count=1` and `go test ./internal/seeds -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run step 2 again: PASS. Run `go test ./internal/provision -run 'TestSeed' -count=1` to see no existing seed test moved.
- [ ] **Step 5:** Commit: `provision: the file seed kind and its transitions`.

### Task 4: Region boxes handle a `file` seed's abort as a `--from` seed's

**Model:** Sonnet. **Own review:** yes, Opus. It retires rows and deletes replicas, which is termination and production storage. **Census:** yes (`internal/provision`).

**Files:**
- Modify: `internal/provision/reconcile.go:1963`, `internal/provision/seedreconcile.go:240`
- Test: `internal/provision/seedreconcile_test.go`

The two kind checks that name `KindReplica` name `KindFile` too (design §3.2). On a region box nothing else changes.

- [ ] **Step 1: Failing tests**
  - `TestAbortedFileSeedRowRetiredFirst`: an aborted `file` seed with a provisioned row this box minted gets `retireAbortedSeedRow`. The seed stays aborted this pass.
  - `TestAbortedFileSeedPurgesItsMarkedLocal`: no row, and a marker that names the seed. `purgeAbortedFromLocal` runs, the snapshot goes, and the record goes `rolled-back`. With a marker naming another seed, the file is left and the seed still rolls back, as for `--from`.
- [ ] **Step 2:** `go test ./internal/provision -run 'TestAbortedFileSeed' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. In `reconcile.go:1963`, replace the condition with a helper (`abortRetiresRow(rec)`) so `Reconcile` does not grow.
- [ ] **Step 4:** Run step 2 again: PASS. Also run `go test ./internal/provision -run 'TestAborted|TestFinishAborted' -count=1`.
- [ ] **Step 5:** Commit: `provision: an aborted file seed rolls back as --from does`.
- [ ] **Step 6: Own review.** Opus, from `REVIEW-BRIEF-TEMPLATE.md`. Name: row retirement before rollback (task-4 review I1 of the seeds series), the marker rule in `purgeAbortedFromLocal`, and that nothing changed for `replica` and `import`.

### Task 5: The console's region door for a file seed

**Model:** Opus. **Own review:** yes, Opus. The door writes to the data bucket, which is production storage. **Census:** none (`internal/console` is out of scope). Record-write census: yes.

**Files:**
- Create: `internal/console/seedfile.go`, `internal/console/seedfile_copy.go`, `internal/console/seedfile_test.go`
- Modify: `internal/console/apiinstanceimport.go` (`seedImportReq`, `createImport`/`beginImport` dispatch, `importGate`, `staleUploadRefusal`, `runImportUpload`), `internal/console/seedfloor.go` (`seedRegionReadyForEdges` takes a protocol minimum), `internal/console/seedsweep.go` (`seedStale :104`), `internal/console/seedfinish.go:124`
- Create: `internal/provision/fleet_seeded_create_1_census_test.go`

**Interfaces:**
```go
type seedImportReq struct {
    // ...existing...
    Kind string `json:"kind,omitempty"` // "" = import; "file" = a file seed (Decision D2)
}
// beginFileSeed: seedOneDoorRefusal and seedCommonRefusal have already run
// in the create door. Then: file seeds refuse a pool (FS-20) and an HA
// region (refuseHAImport's check, FS-16's sentence). A region record must be
// in this console's region (the import's check, FS-15's sentence). Then seedFileReady, size and sha256
// (importShapeRefusal without replaces), private storage as the import
// does, then the record as reserving, kind file, SHA256 and Bytes set, no
// Replaces and no VerifyHash. Answers 201 with the record view. A fleet
// record is refused here until slice 3 (FS-20's fleet sentence stays
// seedPlacementRefusal's).
func (s *Server) beginFileSeed(w http.ResponseWriter, r *http.Request, c seedCreate, req seedImportReq)
// seedFileReady is seedRegionReady with the file protocol: the published
// floor's Min must be at least seeds.FileSeedProtocol (FS-25), and every
// region box must report at least max(FileSeedProtocol, floor.Min). The
// existing doors keep calling seedRegionReady unchanged (minimum
// RequiredProtocol). No one-box rule: a region file seed is --from-shaped.
func (s *Server) seedFileReady(ctx context.Context, region string) *doorRefusal
```
- `importGate` gains an `upload bool` argument. Only the PUT passes true, and only the PUT accepts a `file` seed. Stopped, commit and abort still answer SD-N59 for a file seed.
- `staleUploadRefusal`: a `file` seed waits for its upload while it is `reserving`.
- **A length or sha256 mismatch aborts a file seed at once** (Paul, 2026-11-20). The check is synchronous, in `spoolImport` (`apiinstanceimport.go:544-546`). For a `file` seed, before answering 422 with FS-17, the door moves the seed to `aborted` with `SeedAbortFileUploadBecause(id, FS-17)` through the record CAS (`provision.SetRecordSeed`), the same write `runImportUpload` makes for its own aborts (`apiinstanceimport.go:576`). The import door takes no record lock; the CAS, which acts only while the seed is still `reserving`, is what keeps a seed that moved on untouched. A CAS that fails is logged, and the answer is still FS-17. The door, not the CLI, aborts: it has the record and the seed id in hand, and a CLI that died after the 422 would leave the hostname held for the sweep's hour. Then the box's rollback and the console's finish free the hostname, so a retry works. An import keeps SD-N51 and stays waiting, as today.
- **Upload readiness dispatches on the kind (plan R1-3).** `handleAPIImportUpload` re-checks readiness at `apiinstanceimport.go:416` with `seedRegionReady(..., true)`, whose `true` refuses a region with more than one box (`seedfloor.go:97`). An import keeps exactly that call. A region `file` seed calls `seedFileReady` instead (no one-box rule), and a fleet `file` seed calls `seedFleetReady` (Task 16). Test: `TestFileSeedRegionTwoBoxesBeginThroughUpload`, a non-HA region with two ready boxes, begin then PUT, both succeed.
- `runImportUpload` dispatches on `seed.Kind`. The check, the deadlines and the sentences stay the same, except that a file seed's length or sha256 mismatch answers FS-17 in place of SD-N51. For a file seed: put to `s.cfg.SeedData` at `seeds.SnapshotKey`, then `SeedPublishFile`. On failure, `SeedAbortFileUploadBecause`.
- `seedStale`: a `file` seed `reserving` for more than `seedReserveTTL` is stale, as `--from` (design §3.3).
- `seedfinish.go:124`: `KindFile` joins `KindReplica` for the region replica delete. `deleteSeedReplica` already skips anything outside this console's data bucket (`:270`).
- **Deviation, recorded at the Task 5 review.** "`handleAPIInstanceCreate` does not change" did not hold. Its early HA block (`internal/console/apiinstances.go:2521-2529`) runs for every seeded create in an HA region before the seed door is reached, with `seedPlacementRefusal` and `refuseHAImport`, so FS-16 and FS-20 could never be answered there for a file seed (it got the import's HA sentence and the pool-or-fleet sentence). The two calls were swapped in place for the kind-aware `seedDoorPlacementRefusal(c, req.Import)` and `refuseHASeed(w, &rec, req.Import.Kind)` (`seedfile.go`); the function's line count is unchanged, so the ratchet holds. Import and `--from` answers are unchanged.
- **The reserving deadline (G7, resolved at the Task 5 review).** A `file` seed's reservation has its own TTL, `seedFileReserveTTL` (`seedfile.go`): `importUploadReadDeadline + importCheckBudget + seedUploadDeadline` plus a 20-minute margin, so it cannot drift from the upload's own deadlines. `--from` keeps `seedReserveTTL`. Test `TestSeedStaleFileReservingOutlivesUploadBudget`.

- [ ] **Step 1: Failing tests** (`seedfile_test.go`, using the import tests' fixtures in `apiinstanceimport_test.go`):
  - `TestFileSeedBeginRegionWritesReservingRecord`: 201. The record is `file`, `reserving`, with sha256 and bytes. No snapshot is written yet. No verify token appears in the answer.
  - `TestFileSeedUploadRegionPutsSnapshotAndPublishes`: the snapshot is at `seeds/<host>/<id>/snapshot.db` in the data bucket, and the seed goes `ready`.
  - `TestFileSeedUploadMismatchAborts`: 422 with FS-17, and the record is `aborted` with FS-17 as its reason. Table-driven: a region row here; Task 16 adds the fleet row. An import's mismatch still answers SD-N51 and stays waiting. `TestFileSeedUploadBadDatabaseAborts` (`aborted` with SD-N52's sentence).
  - `TestFileSeedRefusesPool`, `TestFileSeedRefusesFleetUntilSlice3`, `TestFromOnFleetStillRefuses` (the sentence is unchanged).
  - `TestFileSeedReadyRefusesFloorBelowFileProtocol` and `TestFileSeedReadyNamesBoxBelowFileProtocol`. `TestSeedRegionReadyUnchangedForImport` stays at protocol 1.
  - `TestImportGateRefusesFileOutsideUpload` (stopped, commit and abort).
  - `TestSeedsPassAbortsStuckFileReservation` and `TestFinishFileSeedDeletesRegionReplica`.
  - `TestOldConsoleShapeRefusesFileBegin`: a body with `import.kind=file` and no `replaces`, through `importShapeRefusal` alone, is a 400 with nothing written. That is what an old console does (Decision D2).
- [ ] **Step 2:** `go test ./internal/console -run 'TestFileSeed|TestFromOnFleet|TestImportGateRefusesFile|TestSeedsPassAbortsStuckFile|TestFinishFileSeed|TestOldConsoleShape|TestSeedRegionReady' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. `handleAPIInstanceCreate` does not change: `req.Import != nil` already routes to `createImport`, which dispatches on `Kind`.
- [ ] **Step 4:** Run step 2 again, then `go test ./internal/console -run 'TestImport|TestSeed|TestFrom' -count=1`: PASS.
- [ ] **Step 5:** Record-write census entries for `Server.beginFileSeed` (new, `key:SetRecordSeed` and the create), `Server.spoolImport` (new, `key:SetRecordSeed`, the mismatch abort), `Server.runImportUpload` (re-pinned), `Server.seedsPass`/`seedStale` (re-pinned) and `Server.finishSeedOnce` (re-pinned). Run `go test ./internal/provision -run 'Census' -count=1`.
- [ ] **Step 6:** Commit: `console: file seeds on a region, through the import door`.
- [ ] **Step 7: Own review.** Opus. Name: nothing a request supplies picks a key; the record is written before the snapshot; the abort runs only while the seed still waits; import and `--from` are unchanged.

### Task 6: The CLI flag, the wait, the list cell, docs and parity

**Model:** Sonnet. **Own review:** no. **Census:** yes (root package).

**Files:**
- Create: `instances_seedfile.go`, `instances_seedfile_test.go`
- Modify: `instances_cli.go` (`runInstancesCreate`: the flag, and one shared call for `--from` and `--seed-file` that keeps the existing `log.Fatalf`), `instances_seed.go` (`seedCell`), `apimode.go` (move `instanceDelete` to `instances_seedfile.go`, unchanged for now), `docs/site/cli.md` (`:1396-1400`, `:3620`), `parity/parity.tsv:67` (`--seed-file` in the `instances-create` row)

**Interfaces:**
```go
// runSeedFileCreate: stat and hash the file; refuse 0 bytes or over 4 GiB
// (FS-4); begin (POST .../instances with import{kind:"file",sha256,bytes});
// then print FS-5 and stream the PUT (importUpload, reused); print FS-6;
// poll until the seed leaves reserving: ready or placed is done, aborted or
// rolled-back returns its reason (FS-11), with FS-12 appended, on a region
// and a fleet alike (Paul, 2026-11-20). A PUT refused with 422 (FS-17, which
// aborted the seed in the door) also gets FS-12. No other PUT refusal does:
// those leave the seed reserving. Then the created line and seedCell.
func (s *apiSession) runSeedFileCreate(ctx context.Context, w io.Writer, a apiAcct, app, host, region, channel, environment, file, message string) error
```
- `--seed-file` with `--from` is refused (FS-2). With `--kind`, `--addr` or `--role` the existing SD-N36 answers. With `--restore`, FS-14 answers (the existing restore sentence names `--from` only). All of these come back through the one shared seeded-create call's `log.Fatalf`, so the ratchet count stays at 6.
- `seedCell` gains the `file` rows: FS-7 to FS-10.

- [ ] **Step 1: Failing tests** (an `httptest` console in the shape of `instances_import_test.go`):
  - `TestSeedFileCreateBeginsThenUploadsThenWaits`: the request order is POST, PUT, GET…; the output matches the Task 1 mock line for line; no `uploading` line appears before begin answers.
  - `TestSeedFileCreateRefusalBeforeUploadPrintsNoUploadLine`.
  - `TestSeedFileCreateAbortedPrintsReason`, and `TestSeedFileCreateAbortedAddsHoldLine` (a region record and a fleet record, each followed by FS-12; a 422 with FS-17 is followed by FS-12; a 503 from the PUT is not).
  - `TestSeedFileAndFromRefused`, `TestSeedFileEmptyOrTooLargeRefusedBeforeBegin`.
  - `TestSeedCellFileRows` (one row each for reserving, ready, placed, aborted with a reason, and aborted without one).
  - `go test . -run 'TestParity|TestCLIProjection' -count=1` and `go test ./internal/docsite -count=1` after `make parity-doc`.
- [ ] **Step 2:** Run the tests above with an anchored `-run '^Test(SeedFile|SeedCellFile)'`. Expect FAIL.
- [ ] **Step 3:** Implement. `docs/site/cli.md`: one paragraph and one example under the existing `instances create` heading, for the region case. Line 3620 names `--seed-file` beside `--from` and `import`.
- [ ] **Step 4:** Run step 2 again, `make parity-doc` (expect a clean diff after), and the docsite and parity tests: PASS.
- [ ] **Step 5:** Commit: `cli: carlos instances create --seed-file`.

### Task 7: Slice 1 finish: copy pin, census, ratchet, branch review

**Model:** Sonnet for steps 1 to 4. Fable for the branch review. Astra for the census verdict.

- [ ] **Step 1:** Create `approved_fleet_seeded_copy_test.go` in the shape of `approved_platform_accounts_copy_test.go`. Pin every row this slice wires (FS-1 to FS-12, FS-14 to FS-17, FS-20, FS-25 and the docs row). The table's status cell reads `approved (Paul, 2026-11-20)`, and its `was` column is history, not copy: the test reads the `text` column only. `go test . -run '^TestApprovedFleetSeededCopy' -count=1`: PASS.
- [ ] **Step 2: Census.** `make census-card`. Write CLAIMS: `internal/seeds/seeds.go` and `floor.go` (constants, no read); `internal/provision/seed.go` (new transitions and `Unfinished`, no read); `internal/provision/reconcile.go` and `seedreconcile.go` (the kind check, no new read); root package files (new flag and command path, no root read). Then `make census-propose NAME=fleet-seeded-create-1 CLAIMS=<file>`.
- [ ] **Step 3:** `make code-health` (PASS, then `make code-health-record` for the `apimode.go` move), `gofmt -l .` (empty), both cross-builds.
- [ ] **Step 4:** Push to amadan. Describe the branch (`amadan branch describe`).
- [ ] **Step 5: Whole-branch review.** Fable, briefed from the template with this slice's diff and the design. The census verdict goes to Astra and is recorded on #280. Budget: three rounds.
- [ ] **Step 6:** Merge with `amadan branch merge -squash -expect <tip>` once CI is green. Subject: `Seed files for region instances (#1139, slice 1)`.
- [ ] **Step 7 (dev, after merge):** dev boxes take the release (and carlos.prev is at it, or excluded). Then the dev console. Then `carlos system seeds-floor publish --min-release <release>` on dev, which writes `Min 3`. Then the visible witness: `--seed-file` on a dev region app, first wake, data present, snapshot gone. Record it on the branch discussion.
  - **The publish is deployment-wide (slice 1 review).** Any `seeds-floor publish` from the new console writes `Min 3`, for every region and every shared-pool edge at once. From then, `--from`, imports and demo claims refuse in any region or pool whose boxes report below 3. So every box rolls first, everywhere, not only where a file seed will be tried; `carlos system status` must show every box at the release before the publish.
  - **An old console refuses `--seed-file`** with the import's `replaces` sentence (Decision D2): nothing is written, but the sentence is confusing. A CLI that meets it is talking to a console from before this slice.

---

## Slice 2: the box release for fleet file seeds

Ships boxes only. Nothing a member can do changes until slice 3's console opens the door, so a slice-2 box never meets a fleet file seed before the floor carries its protocol. The hub routing (design: slice 3) moves here. The hub is the edge on a platform box, and boxes roll first.

### Task 8: Fleet keys and the fleet protocol

**Model:** Haiku (the code is below). **Own review:** no. **Census:** yes.

**Files:** `internal/seeds/seeds.go`, `internal/seeds/floor.go`, `internal/seeds/seeds_test.go`

```go
const FleetFileSeedProtocol = 4 // a box that places a file seed on a customer fleet (fleet seeded create design §3.4)
const ProtocolVersion = 4

// FleetSnapshotPrefix is one fleet file seed's prefix in the deployment
// bucket: apps/<sqid>/<app>/seeds/<host>/<id>/. Inputs that fail
// release.ValidAccount, release.ValidApp or Check yield seeds/!invalid/invalid/,
// as SnapshotPrefix does, so no key built here leaves the seed's own prefix.
func FleetSnapshotPrefix(sqid, app, host, id string) string
func FleetSnapshotKey(sqid, app, host, id string) string // + "snapshot.db"
// FleetSnapshotsPrefix is one app's: apps/<sqid>/<app>/seeds/ (the sweep's listing).
func FleetSnapshotsPrefix(sqid, app string) string
func ParseFleetSnapshotKey(key string) (sqid, app, host, id string, ok bool)
```

- [ ] **Step 1:** Failing tests: `TestFleetSnapshotKeyShape`, `TestFleetSnapshotKeyRefusesBadParts` (`../x`, `ABC`, a bad id, an empty app), and `TestParseFleetSnapshotKeyRoundTrip`. `go test ./internal/seeds -count=1`: FAIL.
- [ ] **Step 2:** Implement. Run the tests again: PASS.
- [ ] **Step 3:** Commit: `seeds: fleet snapshot keys and protocol 4`.

### Task 9: Per-instance seed temp files and purge

**Model:** Sonnet. **Own review:** no, Task 10's review covers it (same placement path). **Census:** yes (`internal/activator`).

**Files:** `internal/activator/seedplace.go` (`seedTempName :329`, `purgeSeedTarget :388-409`, `placeSeed :420`), `internal/activator/seedplace_test.go`

- `seedTempName(base, id)` = `".seed-" + base + "-" + id + ".tmp"`. `base` is the database's file name (`<host>.db`), so it is one clean path element.
- `purgeSeedTarget(dir, base)` removes `.seed-<base>-*` with `.tmp` in the name, for any seed id. It still removes legacy `.seed-sd_*.tmp*` names, but only when `dir` is a nested instance directory, which holds one instance. Add `legacyTemps bool` and have every caller pass `layout == LayoutNested`. `PurgeSeedLocal` and `reconcileSeedMarker` take the layout from their callers.

- [ ] **Step 1: Failing tests**
  - `TestPurgeSeedTargetRemovesOnlyOwnInstanceTemps`: a flat directory with `.seed-a.example.com.db-sd_x.tmp`, `.seed-b.example.com.db-sd_y.tmp` and a legacy `.seed-sd_z.tmp`. Purging `a.example.com.db` removes only the first. With the nested flag the legacy name goes too.
  - `TestPurgeSeedTargetRemovesEarlierSeedsLeftover`: an earlier aborted seed id's temp for the same base is removed.
  - ~~`TestFlatFleetTwoSeedsPlaceConcurrently`~~: removed by Decision D13 (a flat fleet box places no file seed). Its replacement is Task 10's `TestFlatFleetBoxRefusesFileSeed`.
- [ ] **Step 2:** `go test ./internal/activator -run 'TestPurgeSeedTarget' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. Then run step 2 and `go test ./internal/activator -run 'TestSeed|TestPlaceSeed|TestReconcileSeedMarker' -count=1`: PASS.
- [ ] **Step 4:** Commit: `activator: seed temp files carry their instance's database name`.

### Task 10: Placement and rollback on a fleet box

This is the task the design names for its own review (stopping rule 3; design §10). Placement (the activator) and rollback (the provision pass) are one task so that one review sees the whole invariant.

**Model:** Fable. Correctness rests on several invariants at once: the fence, the marker, two prefixes and staging, on root-run code with fleet-wide reach. **Own review:** yes, Astra (the other family; it also gives the census verdict on these units). The brief names **R3-1**: the rollback proves emptiness by an exhaustive, paginated listing of both prefixes and never by `lease.HasReplica` (`internal/lease/check.go:412`). It names **R3-2**: an unplaced fleet file seed never reads staging. Admission refuses any object under `moves/<host>/`, and the retry restore runs with staging promotion off. The brief also names R2-2: a replica without this seed's marker is never restored. **Census:** yes (`internal/activator`, `internal/provision`).

**Files:**
- Create: `internal/activator/seedfleet.go`, `internal/activator/seedfleet_test.go`, `internal/provision/seedfleet.go`, `internal/provision/seedfleet_test.go`
- Modify: `internal/activator/seedplace.go` (`SeedObjects`, `seededRestore`, `fetchSeed :493`), `internal/activator/backend_exec.go` (`restorePlain :1077`: a `noStaging` variant), `internal/provision/seedreconcile.go` (`seedAction :151`, `finishAbortedSeed`), `internal/provision/reconcile.go` (the dispatch at `:1955-1968`, through a helper)

**Interfaces:**
```go
// internal/activator
type SeedObjects interface {
    Open(ctx context.Context, acct, app, host, id string) (io.ReadCloser, error)
}
// On ExecBackend:
CustomerFleet bool // set by wireSeedPlacement when CARLOS_FLEET resolves (Task 12)
// OnSeedFailed reports a terminal file-seed failure (design §3.6) with a
// reason code: "mismatch", "not-a-database" or "copy-exists". Nil off a
// fleet: the wake fails and logs, as today.
OnSeedFailed func(ctx context.Context, acct, app, host, id, code string) error
// listEmpty is the staging probe, a seam over b.Mirror.List: true only for
// a listing that answered and found nothing.
func (b *ExecBackend) stagingEmpty(ctx context.Context, host string) (bool, error)

// internal/provision
type FleetSeedHooks struct {
    // Report sends placed|failed|rolledback to the console door. held is
    // "" except with code copy-in-storage (Decision D12).
    Report func(ctx context.Context, acct, app, host, id, op, code, held string) error
    // ListPrefix lists every key under prefix in the fleet's own bucket,
    // exhaustively (release.Store.List, which paginates). An error is
    // "not proven".
    ListPrefix func(ctx context.Context, prefix string) ([]string, error)
    // ReplicaPrefix is the box's replica key prefix (cfg.Prefix).
    ReplicaPrefix string
}
// On SeedHooks: Fleet *FleetSeedHooks (nil off a fleet).

// rollbackFleetFileSeed is design §3.6 steps 1 to 4, and the only code that
// may report rolledback. It runs on a pass that found no row for the host.
func rollbackFleetFileSeed(ctx context.Context, reg *registry.Registry, cfg ReconcileConfig, rec Record, layoutNested func() (bool, error))
```

The rules, each a numbered test below:

1. **Layout** (design §3.5 item 0, Decision D13). Nested only. `seedAction` (`seedreconcile.go:151`) and `seededRestore` (`seedplace.go:160`) refuse a flat box for a fleet file seed exactly as for every other seed: no row is minted (the pass logs "this box does not mint nested") and a wake fails with the existing sentence "… this box does not run instances nested." Neither is reported to the door, so the seed stays `ready`. A fleet box also mints a file seed only when it has the fleet hooks. Claim control still refuses, and `LayoutForeign` still refuses.
   **Threat model and accepted limit** (design §3.6, and the comment on `rollbackFleetFileSeed`; Paul, 2026-11-20, after review round 4): instances share one uid, nested ones too, and are separated by mount namespaces; the fence stops one host. So the cleanup proof trusts every process on the fleet's own boxes, all of them the fleet owner's, not to move seed data aside during cleanup. If one does, the hostname can be freed while the bytes stay orphaned on that box: never restored, never visible to another account.
2. **Reading.** `fetchSeed` calls `b.Seeds.Open(ctx, rt.Account, rt.App, host, id)`.
3. **Staging (R3-2).** For an unplaced fleet file seed (the kind is `file`, the state is not `placed`, and the box is on a customer fleet), `seededRestore` first lists `MovesPrefix(host)` through `b.Mirror`. If anything is there, it reports `copy-exists` through `OnSeedFailed` and fails the wake with FS-40. A listing error fails the wake and reports nothing (Decision D7). This runs before step 1's replica question.
4. **Admission (R2-2).** When `hasOwnReplica` is true for such a seed, `ReadSeedMarker(dbPath)` must name `src.ID`. If it does not, or it cannot be read, report `copy-exists`, fail the wake, and restore nothing. If it does, `restoreOwn` runs through `restorePlain` with staging promotion off.
5. **Terminal failures.** `seedMismatch` and `seedNotDB` from `placeSeed`, on a fleet file seed, call `OnSeedFailed` with `mismatch` or `not-a-database`, then fail the wake. Every other failure (an unreadable snapshot, the disk, the wake) fails the wake, reports nothing, and is retried (design §3.6).
6. **Placed.** On a fleet box `OnSeedPlaced` is the door client's `placed` (Task 12). `SeedPlaced` and `finishPlacement` are unchanged.
7. **Rollback.** `finishAbortedSeed` for a `file` seed on a fleet box calls `rollbackFleetFileSeed` and returns. It never deletes a snapshot or writes the record. In order:
   1. `cfg.ownsRecord(rec)` holds, `rollbackArmed(h)` holds, and `h.Fleet != nil`. Otherwise log and return.
   2. `NextFenceGen`, then `FenceForRollback(host, gen)`, with `defer LiftFence`. If it does not proceed, return.
   3. Under the fence, the host still has no row (`reg.Get`). If a row appeared, return.
   4. Purge **both** supported local locations, `NestedDBPath` and `DefaultDBPath`, whatever the layout reader says now (Decision D5, plan R2-1). The layout intent can change between retirement and rollback, and layout migration only moves rows that still exist (`internal/layout/pass.go:323`), so the current layout is not evidence of where the seed's data is. Each goes through `h.RemoveLocal` (`PurgeSeedLocal`, which also removes that location's own temps). Then, still under the fence, stat both locations: the database, `-wal`, `-shm`, the marker and any `.seed-<base>-` temp. Any error, or anything still there, means not proven: log and return. Unlike the region rule, the purge does not depend on the marker (design step 2). This is the single local half of the proof; nothing else on the box decides local cleanup for a fleet file seed.
   5. Still under the fence, `ListPrefix(HibernatePrefix(ReplicaPrefix, host)+"/")` and `ListPrefix(activator.MovesPrefix(host))`. Any error: log and return. Any key in either: report `failed` with `copy-in-storage` (Decision D6) and `held` naming which listing found keys, `replica`, `staging` or `both` (Decision D12), log, and return.
   6. Both locations proven empty in step 4 and both prefixes empty in step 5: `Report(rolledback)`. An error is logged, and the next pass tries again.
8. **Row retirement.** The dispatch at `reconcile.go:1963` already covers `KindFile` from Task 4. On a fleet box the row goes first, then a later pass with no row rolls back, the same order as `--from`.

- **Guard test for the local proof (plan R2-1):** `TestFleetFileSeedRollbackLayoutChangedHolds`, deterministic and table-driven: seed data left in the flat location with the layout reader now answering nested, and the reverse; a purge that fails in either location; a stat that errors. In every row no `rolledback` is reported while either location holds seed data, and it is reported once both are empty. It lives with Task 11's rollback tests.

- [ ] **Step 1: Failing tests** (activator, with the existing seed fixtures; a fake `SeedObjects`, a fake `Mirror`, `hasOwnReplica` and `OnSeedFailed`):
  - `TestFleetFileSeedPlacesThroughStoreDoorAndReportsPlaced`: `Open` is called with the account and app, and `OnSeedPlaced` is called once.
  - `TestFleetFileSeedCheckFailureReportsFailed`: a corrupt snapshot reports `not-a-database` once and fails the wake. No database is at the path, and the manifest's seed command never runs.
  - `TestFleetFileSeedMismatchReportsFailed`.
  - `TestFleetFileSeedUnreadReportsNothing`: an `Open` error reports nothing and leaves the seed retryable.
  - `TestFleetFileSeedReplicaWithoutMarkerReportsFailed`: `hasOwnReplica` is true with no marker. It reports `copy-exists`, nothing is restored, and `restorePlain` is never called.
  - `TestFleetFileSeedReplicaWithMarkerRestoresAndReportsPlaced`.
  - `TestFleetFileSeedRetryRefusesStaging`: a matching marker and objects under `moves/<host>/`. It reports `copy-exists`, and `promoteStagedReplica` and the restore are never called.
  - `TestFleetFileSeedRestoreOwnNeverPromotesStaging`: a matching marker, an empty staging listing that then changes under the restore. `restorePlain` runs with staging off, and the mirror's `List` is called only by admission.
  - `TestFleetFileSeedStagingListErrorReportsNothing`.
  - `TestFlatFleetBoxRefusesFileSeed` (a flat fleet box: the flat refusal, nothing fetched, listed or reported; a nested one places) and `TestFlatNonFleetBoxStillRefuses`. In provision, `TestFleetFileSeedMintLayout`: a flat fleet box mints nothing and leaves the record `ready`.
  - Review rounds 1 and 2: `TestFleetFileSeedCheckCouldNotRunReportsNothing`; `TestFleetFileSeedRollbackSwappedDirectoryHolds` and `TestFleetFileSeedRollbackHoldsItsDirectories` (provision), `TestPurgeProvenRefusesASymlinkedComponent` and `TestPurgeProvenHoldsItsDirectories` (instancefs). The swap tests stay as defence in depth.
- [ ] **Step 2: Failing tests** (provision, with fake hooks and a temp registry):
  - `TestFleetFileSeedRollbackReportsRolledBackWhenEmpty`: fence, purge, two listings, then one `rolledback` report. No record write and no snapshot delete.
  - `TestFleetFileSeedRollbackListingErrorReportsNothing`: an error on the replica prefix, then the same on staging. Each reports nothing.
  - `TestFleetFileSeedRollbackOrphanedGenerationHolds` (R3-1): the replica prefix lists `g-0001/0000/...` with no `head.json`. The report is `failed` with `copy-in-storage` and `held` `replica`, never `rolledback`.
  - `TestFleetFileSeedRollbackWithStagedObjectsHolds` (R3-2): `held` `staging`; with keys under both, `both`.
  - `TestFleetFileSeedRollbackFenceDeclinedDoesNothing`, and `TestFleetFileSeedRollbackRowAppearedUnderFence`.
  - `TestFleetFileSeedRollbackPurgesFlatPath`: a flat box purges `DefaultDBPath` and its instance's temps only.
  - `TestFleetFileSeedRollbackNotOwnerDoesNothing`: a record labelled for another box.
  - `TestFleetFileSeedInterruptedPlacementHoldsHostname` (R2-2, deterministic): run placement with a fake replica upload, a `placed` report that fails, then `SeedAbort`. The next pass retires the row. The pass after it purges, finds the replica, and holds. Empty the fake bucket's prefix, and the next pass reports `rolledback`. Then a second seed id at that host places its own snapshot. Assert the bytes placed are the second snapshot's.
  - `TestRegionFileSeedRollbackUnchanged`: off a fleet, Task 4's path.
- [ ] **Step 3:** `go test ./internal/activator -run 'TestFleetFileSeed|TestFlat' -count=1` and `go test ./internal/provision -run 'TestFleetFileSeed|TestRegionFileSeed' -count=1`. Expect FAIL.
- [ ] **Step 4:** Implement. Keep `seededRestore`'s new branches in `seedfleet.go` behind one call, so `seededRestore` gains a few lines, not a block.
- [ ] **Step 5:** Run step 3 again, plus `go test ./internal/activator -run 'TestSeed|TestRestore|TestStaging' -count=1` and `go test ./internal/provision -run 'TestSeed|TestAborted' -count=1`: PASS.
- [ ] **Step 6:** Commit: `activator, provision: place and roll back file seeds on a fleet box`.
- [ ] **Step 7: Own review.** Astra, from `REVIEW-BRIEF-TEMPLATE.md`, against this task's diff. The brief quotes design §3.6 whole and names R3-1, R3-2 and R2-2 with their tests. It asks for a verdict on each of the eight rules above, and states the census units this task changes. Three-round budget. Rule 2 applies to the abandonment family: a second round with a finding in it goes to Paul with the cut options, not a third fix.

### Task 11: The heartbeat carries the seeds floor

**Model:** Sonnet. **Own review:** no. **Census:** yes (`internal/host`, `internal/status`).

**Files:**
- Create: `internal/host/seedsfloorprobe.go`, `internal/host/seedsfloorprobe_test.go`
- Modify: `internal/host/seedsfloor.go` (`withSeedsFields :57-68`), `internal/host/rootseedsfloor.go` (`withRootSeedsFields :143`), `internal/status/snapshot.go` (`Probes`, `BoxMetrics`, `CollectBox`'s presence check `:1299` and literal `:1331`), and one existing helper that `statusLoop` already calls (`claimReport` or `fillUpdateProbes`) to set the probe. `agent.go` does not grow.

**Interfaces:**
```go
// internal/status
type SeedsFloorReport struct {
    Protocol             int    `json:"protocol"`                   // the build's seeds.ProtocolVersion
    MinRelease           string `json:"min_release,omitempty"`      // armed floor; "" = none armed
    PrevAllowedFor       string `json:"prev_allowed_for,omitempty"` // carlos.prev's verdict
    FloorState           string `json:"floor_state,omitempty"`      // root floor guard
    FloorGeneration      uint64 `json:"floor_generation,omitempty"`
    MovesFloorState      string `json:"moves_floor_state,omitempty"`
    MovesFloorGeneration uint64 `json:"moves_floor_generation,omitempty"`
}
// Probes.SeedsFloor and BoxMetrics.SeedsFloor *SeedsFloorReport `json:"seeds_floor,omitempty"`.
// PrevRelease is already in the heartbeat (snapshot.go:671).

// internal/host
// seedsFloorFields is withSeedsFields' (and withRootSeedsFields') logic as
// one value, so the edges file and the heartbeat are filled by the same code.
// It takes the inputs those writers depend on (plan R3-2): the expected box
// identity (withRootSeedsFields compares the projection's identity with
// f.Box, rootseedsfloor.go:151) and the moves-floor context, filled first
// exactly as edgesfile.go:1394 does today (withSeedsFields picks the root
// path from it, seedsfloor.go:58). Never derived from an empty edgesFile.
func seedsFloorFields(dataDir, optDir, box string, moves movesFloorContext) status.SeedsFloorReport
```
The design asks for three fields. The region rule the fleet check mirrors reads seven (`seedfloor.go:79-89`), so the heartbeat carries all seven (Decision D3).

- [ ] **Step 1: Failing tests:** `TestSeedsFloorFieldsSameForEdgesFileAndHeartbeat` (both writers, over the same temp dirs, agree field by field, root guard armed and not); `TestSeedsFloorFieldsBoxIdentity` (a projection naming this box is accepted, one naming another box is quarantined, as today); `TestSeedsFloorFieldsRootMovesGuardWithoutSeedsProjection` (the root moves guard present and the seeds projection absent: the root path is chosen and reads not-ready, never the legacy path); `TestCollectBoxCarriesSeedsFloor` (with and without the block, and the presence check unchanged); `TestStatusLoopSetsSeedsFloor` (a source check, in the style of the named-units plan's `TestAdoptRunsNamedUnitsStepBeforeConfigSync`).
- [ ] **Step 2:** `go test ./internal/host -run 'TestSeedsFloorFields|TestStatusLoopSetsSeedsFloor' -count=1` and `go test ./internal/status -run TestCollectBoxCarriesSeedsFloor -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. Run step 2 again and `go test ./internal/host -run 'TestSeedsFloor|TestEdgesFile' -count=1`: PASS.
- [ ] **Step 4:** Commit: `status: the heartbeat carries the seeds floor`.

### Task 12: Fleet wiring: the snapshot reader, the door client, the floor read

**Model:** Opus. **Own review:** yes, Opus, for the store-door grant (a security gate that root reads through). The wiring is covered by the branch review. **Census:** yes (`internal/host`, `internal/edge`).

**Files:**
- Create: `internal/host/seedfleetdoor.go`, `internal/host/seedfleetdoor_test.go`
- Modify: `internal/host/seedwiring.go` (`wireSeedPlacement`), `internal/edge/storedoor.go` (`aclRead :688-701` and its comment), `internal/edge/storedoor_test.go`

**Interfaces:**
```go
// fleetSeedObjects streams seeds.FleetSnapshotKey(acct, app, host, id)
// through the deployment store (the fleet door's release.Opener).
type fleetSeedObjects struct{ s release.Store }
// fleetSeedDoor posts {"id":..., "code":..., "held":...} to
// /api/fleet/seeds/<acct>/<app>/<host>/<op> with the replica client's
// headers (internal/host/replicacoordinator.go:104-111): Bearer token and
// Carlos-Tunnel-Name <fleet>/<box>. 200 is done. 409 is "the record says
// otherwise" (logged; the next pass decides from the record). Anything else
// is an error to retry.
type fleetSeedDoor struct{ base, fleet, box, token string; client *http.Client }
func (d fleetSeedDoor) report(ctx context.Context, acct, app, host, id, op, code, held string) error
```
- `wireSeedPlacement`: when `resolveFleetIdentity(os.Getenv)` succeeds, set `eb.CustomerFleet`. `eb.Seeds` becomes `fleetSeedObjects{deploy}`, and `eb.OnSeedPlaced` and `eb.OnSeedFailed` go to the door. `h.Fleet` becomes `&provision.FleetSeedHooks{Report, ListPrefix: data.List, ReplicaPrefix: box.Prefix}`. On a fleet `h.DeleteReplica` is nil-safe: `rollbackArmed` keeps requiring it, so it is set to a function that refuses. The fleet path never calls it. `storeSeedObjects.Open` takes and ignores the account and app.
- `aclRead`: grant exactly `seeds.FloorKey`. It is one more exact key in the `switch` at `:692`, never a prefix. The comment explains why: a deployment-wide floor, no account data, read by the agent and by root (`rootseedsfloor.go:102`). Write stays console-only.

- [ ] **Step 1: Failing tests:** `TestStoreDoorGrantsSeedsFloorReadOnly` (GET is allowed; PUT, DELETE and a listing of `control/` are refused; `control/seeds-protocol.jsonx` and `control/moves-protocol.json` are refused); `TestFleetSeedObjectsOpensFleetKey`; `TestFleetSeedDoorHeadersAndBody`; `TestFleetSeedDoor409IsNotRetried`; `TestWireSeedPlacementFleetUsesDoor` (fleet env set: the door-backed hooks, `CustomerFleet` true; unset: today's hooks).
- [ ] **Step 2:** `go test ./internal/edge -run TestStoreDoorGrantsSeedsFloor -count=1` and `go test ./internal/host -run 'TestFleetSeed|TestWireSeedPlacementFleet' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. Run step 2 again and `go test ./internal/edge -run 'TestStoreDoor|TestACL' -count=1`: PASS.
- [ ] **Step 4:** Commit: `host, edge: fleet boxes read seed snapshots and the seeds floor`.
- [ ] **Step 5: Own review.** Opus, on the `aclRead` change. Name AGENTS.md's "a rule stated as an absence cannot see a second door": the grant must be one exact key, and both listing paths (`aclListScope`, `aclDir`) must stay closed to `control/`.

### Task 13: The hub routes the seeds door to the console

**Model:** Haiku. **Own review:** no. **Census:** yes (`internal/edge`).

**Files:** `internal/edge/replicaconsole.go`, `internal/edge/edge.go:2412`, `internal/edge/replicaconsole_test.go`

```go
// boxConsolePath: the box doors the hub hands to the local console, POST
// only, with a clean path and no raw path: /api/fleet/replicas/ and
// /api/fleet/seeds/.
func boxConsolePath(r *http.Request) bool
```
`edge.go:2412`'s condition becomes `if boxConsolePath(r) {`, so `ServeHTTP` does not grow.

- [ ] **Step 1:** Failing test: `TestHubRoutesFleetSeedsToConsole` (POST is routed; GET, `..` paths and an encoded path are not). Run `go test ./internal/edge -run 'TestHubRoutesFleetSeeds|TestReplicaConsole' -count=1`: FAIL.
- [ ] **Step 2:** Implement. Run it again: PASS.
- [ ] **Step 3:** Commit: `edge: the hub routes /api/fleet/seeds/ to the console`.

### Task 14: Slice 2 finish: census, ratchet, branch review

**Model:** Sonnet for the mechanics. Fable for the branch review. Astra for the census verdict.

- [ ] **Step 1: Census.** `make census-card`. CLAIMS, one line per changed unit. Name the reads each unit adds:
  - `aclRead` grants a read of `control/seeds-protocol.json`;
  - the root floor refresh now gets an answer through the door on a fleet box, where before it read as absent;
  - `fleetSeedObjects.Open` reads the deployment bucket through the door;
  - `rollbackFleetFileSeed` lists two prefixes in the fleet's own bucket and reads the registry under the fence;
  - `seededRestore` reads the seed marker and lists `moves/<host>/`;
  - `purgeSeedTarget` reads the directory, with a narrower match.

  Then `make census-propose NAME=fleet-seeded-create-2 CLAIMS=<file>`.
- [ ] **Step 2:** Record-write census: `rollbackFleetFileSeed` and the door client write no record (they report). If the inventory carries `seedPlacedHook`, re-pin it.
- [ ] **Step 3:** `make code-health`, `gofmt -l .`, both cross-builds.
- [ ] **Step 4:** Push and describe the branch. **Whole-branch review:** Fable. The brief carries the design's round history and Task 10's review result. Astra gives the census verdict, recorded on #280.
- [ ] **Step 5:** Merge once CI is green. Subject: `Box release for seed files on customer fleets (#1139, slice 2)`.

---

## Slice 3: the console's fleet path

### Task 15: The fleet seeds door

**Model:** Opus. **Own review:** yes, Opus. This is a security gate: a box identity writes a record transition. **Census:** none (`internal/console`). Record-write census: yes.

**Files:**
- Create: `internal/console/apifleetseeds.go`, `internal/console/apifleetseeds_test.go`
- Modify: `internal/console/routedecls.go` (three declarations after `:438`), `internal/console/linkedpolicy.go` (three `linkedRefuse` rows after `:296`), `parity/parity.tsv:267` (the `box-doors` row gains the three patterns); then `make parity-doc`

**Interfaces:**
```go
// POST /api/fleet/seeds/{account}/{app}/{host}/placed|failed|rolledback
// fleetSeedRecord authenticates exactly as replicaFleetRecord
// (replicacoordinator.go:22-56): the tunnel name and token belong to the
// fleet, and the record is placed on "fleet/<fleet>", not retired. Then:
// the seed is kind file, and the caller owns the record: FleetBox names it,
// or there is no FleetBox and soleActiveFleetBox answers the caller. Any
// failure is the byte-identical http.NotFound, before anything about the
// record is revealed.
func (s *Server) fleetSeedRecord(r *http.Request) (*provision.Record, string, bool)
func (s *Server) handleFleetSeedPlaced(w http.ResponseWriter, r *http.Request)
func (s *Server) handleFleetSeedFailed(w http.ResponseWriter, r *http.Request)
func (s *Server) handleFleetSeedRolledBack(w http.ResponseWriter, r *http.Request)
// Body: {"id": "<seed id>", "code": "<code>", "held": "<where>"}. replicaPayload's rules
// (DisallowUnknownFields, one document, 8 KiB). code is only for failed:
// "mismatch" | "not-a-database" | "copy-exists" | "copy-in-storage",
// mapped to FS-27 to FS-30 here. held is "replica" | "staging" | "both",
// required with copy-in-storage and refused (400) with any other code or
// op. The box never supplies text (Decisions D4, D12).
```
Under `withRecordLock`, `fleetSeedRecord` runs again, and then:
- `placed`: `SeedPlace(id)`. A record already `placed` with this id is a no-op success. Then delete `seeds.FleetSnapshotKey` from `s.cfg.Releases` (absent is fine), and bump the serial.
- `failed`: `SeedFail(id, sentence, held)`, then bump the serial.
- `rolledback`: `SeedRolledBack(id)` (already `rolled-back` with this id is fine), and bump the serial. **Release the record lock, then call `finishSeed`** (plan R1-2). `withRecordLock` holds the app lock (`recordlock.go:20`), and with lifetimes on `finishSeedOnce` reaches `retireRecordWithLifetime` → `withAppHost`, which takes the same non-reentrant app mutex (`lifetimes_retire.go:89`, `lifetimes.go:206`, `applocks.go:41`). `finishSeed`'s own seed-id and state checks and its CAS protect the finish; a finish that fails is retried by the sweep's step 6 as today.
- `provision.ErrSeedConflict` answers 409 with nothing changed. Any other error answers 502.

- [ ] **Step 1: Failing tests:**
  - `TestFleetSeedDoorRefusals`: another fleet's token, another box, a labelled record naming another box, an unlabelled record on a fleet with two active boxes, a region record, an `import` or `replica` seed, a malformed host. Each answers the identical 404 body with the record unchanged. A stale seed id answers 409 with the record unchanged.
  - `TestFleetSeedDoorPlacedDeletesSnapshotOnce`: the first call moves to `placed` and deletes the snapshot. A repeat answers 200 and changes nothing.
  - `TestFleetSeedDoorFailedMapsCodes`: each code gets its sentence, and an unknown code is a 400. `copy-in-storage` without `held`, or with a value outside the three, is a 400; `held` with any other code, or on `placed` or `rolledback`, is a 400. The record's `held` is the body's.
  - `TestFleetSeedDoorRolledBackFinishes`: the record is gone, the snapshot is gone, and the hostname can be created again. Run it twice, with lifetimes off and on; the lifetimes-on run must complete (no recursive app lock) and a second app mutation afterwards must not block.
  - `TestFleetSeedDoorRolledBackOnlyFromAborted`: a `ready` seed answers 409.
  - The route and parity checks: `go test ./internal/console -run 'TestLinkedPolicyCoversEveryAppRoute|TestParityTableCoversConsoleRoutes' -count=1`, then `go test . -run '^TestParity' -count=1` after `make parity-doc`.
- [ ] **Step 2:** `go test ./internal/console -run 'TestFleetSeedDoor' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement. Run step 2 and the route checks: PASS.
- [ ] **Step 4:** Record-write census: the three handlers (`key:SetRecordSeed`), new.
- [ ] **Step 5:** Commit: `console: the fleet seeds door`.
- [ ] **Step 6: Own review.** Opus. Name AGENTS.md's ordered gates and the byte-identical 404. Name ownership, re-checked under the lock. The door acts only on the record's own seed id, and it is the only route to `rolled-back` for a fleet file seed.

### Task 16: Begin, upload, readiness, sweep, finish and delete on a fleet

**Model:** Opus. **Own review:** yes, Opus. The task changes admission, deletes in the deployment bucket, and changes the delete door, which releases hostnames. **Census:** yes for the root CLI change in step 3's delete output. Record-write census: yes.

**Files:**
- Modify: `internal/console/seedfile.go` (the fleet branch of `beginFileSeed`, `seedFleetReady`), `apiinstanceimport.go` (the fleet key in `runImportUpload`; the `file` rule in `importDeleteRule :1012`), `seedsweep.go` (`StartSeedsPass :66-78`, `seedsPass`, `snapshotDecision`), `seedfinish.go` (`finishSeedOnce :79-146`), `seedfile_copy.go`
- Modify (root): `instances_seedfile.go` (`instanceDelete` reads a 202 pending answer), `instances_cli.go` (`runInstancesDelete` prints the console's sentence for it, with no new `log.Fatal`)
- Test: `seedfile_test.go`, `seedsweep_test.go`, `seedfinish_test.go`, `apiinstanceimport_test.go`, `instances_seedfile_test.go`

**Interfaces and rules:**
```go
// seedFleetReady (design §3.4): the floor is published and usable, with
// Min >= seeds.FleetFileSeedProtocol (else FS-25). The fleet's registry
// boxes with status "active", and the fleet's heartbeats read whole
// (status.LoadBoxesComplete on the "fleets/<fleet>/" prefix store, as
// teamFloorCandidates does, teamfloor.go:66-110). For each active box: a
// fresh heartbeat with Metrics, Layout and SeedsFloor (else FS-22, 503,
// box logged); SeedsFloor.Protocol >= max(FleetFileSeedProtocol,
// floor.Min); MinRelease == floor.MinRelease; PrevRelease "none" or
// PrevAllowedFor == floor.MinRelease; the root rule of seedfloor.go:86
// (else FS-23, 409, boxes named); no HostClaimEnabled (FS-24); Layout.Mode
// nested (FS-26; a flat box is refused, Decision D13). Ownership: the record must be ownable by one box
// (design §3.4). The seed door runs before fleet labelling
// (apiinstances.go:2545 vs :2569), so a file seed's record is created
// unlabelled, and the fleet must have exactly one active box (FS-21;
// Decision D8). Zero active boxes is FS-22.
// First, before any fleet check (plan R3-1): a claim-enabled console
// (s.cfg.HostClaim) returns seedClaimConsoleRefusal(), as the region path
// does inside seedRegionReadyForEdges (seedfloor.go:43). Such a console
// cannot sweep (seedsweep.go:67) or finish (seedfinish.go:61) a seed, so it
// must never admit one. Begin and PUT both reach this through
// seedFleetReady, so they agree.
func (s *Server) seedFleetReady(ctx context.Context, fleet string) *doorRefusal
```
- **Begin.** A fleet-placed record (`registry.FleetPlacement(c.placed)`) skips the region and data-bucket checks and calls `seedFleetReady`. The rest is as Task 5. A pool is still FS-20.
- **Storage prerequisites in one place (plan R2-2).** Add `seedStorageRefusal(kind, placement) *doorRefusal`, the single answer to "can this console store this seed's snapshot": an import or a region `file` seed needs `SeedData != nil && HibernateBucket != ""` (today's `seedNoDataRefusal`); a fleet `file` seed needs `s.cfg.Releases` and nothing regional. Begin and upload both call it, and nothing else checks storage: the unconditional check at `apiinstanceimport.go:410` is replaced by the call, so imports keep their exact refusal. Guard test `TestSeedStoragePrereqBeginMatchesUpload`, table-driven over (import, region file, fleet file) × (with and without `SeedData`/`HibernateBucket`, with and without `Releases`): begin and upload agree in every row, and a fleet file seed goes begin through PUT to `ready` with `SeedData=nil` and `HibernateBucket=""`. The existing import refusal tests still pass.
- **Upload.** For a fleet record, the put goes to `s.cfg.Releases` at `seeds.FleetSnapshotKey`, create-only (`release.PutObjectFrom` with `""`, as `putSnapshot` does). The upload's readiness re-check calls `seedFleetReady`.
- **Sweep.** `StartSeedsPass` no longer returns when `SeedData` is nil. Only the region half needs it. A second listing, for each fleet-placed app **including trashed apps** (plan R1-4: `fleetPlacedApps` passes `includeTrash=false`, `fleetsecretskey.go:361` → `store.go:2077`, so add an `includeTrash` variant; the region half already covers trashed apps, `seedsweep.go:285`), over every account with a fleet, runs `ListMod(seeds.FleetSnapshotsPrefix(sqid, app))` on `s.cfg.Releases`. It must be a `release.ModLister`, or the fleet half deletes nothing and logs. `ParseFleetSnapshotKey` and the same `snapshotDecision` decide, so an aborted fleet file seed's snapshot is deleted while its record stays aborted (R3-3). Step 6 (finish `rolled-back`) is unchanged. It only ever meets a fleet file seed that the door moved to `rolled-back`, which is after proof. The sweep never moves a fleet file seed to `rolled-back`.
- **Finish.** `finishSeedOnce`: a fleet-placed record deletes its snapshot from `s.cfg.Releases` at the fleet key and does not need `SeedData`. The replica delete (`:124`) is skipped for a fleet record. `deleteSeedReplica` already refuses one (`:270`), and that is now explicit.
- **Delete (Decision D9).** `importDeleteRule :1012` today hands every non-import record to the ordinary delete. For a fleet-placed `file` seed:
  - not yet `placed` (`reserving`, `ready`): `SeedAbort(id)`, bump the serial, and answer 202 `{"state":"aborting","message":FS-13}`;
  - `aborted`, whatever its reason (plan R1-5): 409. FS-30 gets its specialised sentence FS-34, whose location the console builds from the record's host and `held` (FS-36, FS-37, FS-38; Decision D12). A record with FS-30 and no `held` (none is expected) gets FS-33. Every other reason (none, FS-27, FS-28, FS-29, or an upload failure's) gets FS-33. No reason ever reaches the ordinary delete;
  - `rolled-back`: `finishSeed`;
  - `placed`: the ordinary delete.

  A region `file` seed keeps `--from`'s ordinary delete.

- **Every other retirement entrance (plan R1-1).** Instance delete is not the only way a record goes. App purge goes to lifetime retirement or `release.PurgeApp` (`ownership.go:635`); the lifetime path retires each record (`lifetimes_purge.go:125`), and the legacy path deletes app keys (`release/trash.go:401`). Neither checks a seed. Add `unfinishedFleetFileSeeds(app) ([]string, error)`: the hosts of the app whose record is a fleet-placed `file` seed in any state but `placed` or `rolled-back`. Every entrance that retires records or deletes app keys calls it **before any destructive work**, and refuses (409 FS-35, naming the hosts) when it returns any, or when it errors (fail closed). The implementer enumerates the entrances by grepping callers of `retireRecordWithLifetime`, `release.PurgeApp`, the trash-expiry sweep and account closure, and lists them in the task report; at least manual purge (lifetimes on and off) and automatic trash expiry. Once the owning box reports `rolledback` and the record is finished, the purge proceeds. Tests: `TestPurgeAppRefusesHeldFleetFileSeed` (lifetimes on and off, owner offline, replica objects left), `TestTrashExpirySkipsAppWithHeldFleetFileSeed`, `TestPurgeAppProceedsAfterRolledBack`.

- [ ] **Step 1: Failing tests:**
  - `TestFileSeedBeginFleetWritesDeploymentKey`: begin and upload. The record is `ready`, and the snapshot is at `apps/<sqid>/<app>/seeds/<host>/<id>/snapshot.db` in the deployment bucket. Nothing is in the data bucket. A region app is unchanged (Task 5's test still passes).
  - `TestFileSeedFleetClaimConsoleRefuses` (plan R3-1): a claim-enabled console and an otherwise-ready, claims-disabled one-box fleet. Begin and PUT both refuse with the claim sentence, and no record or snapshot is written.
  - `TestSeedFleetReadyNamesBoxes`: one box missing `seeds_floor`, then one at protocol 3. Each is refused with the box named. A box whose `Layout.Mode` is flat, or anything but nested, is refused with FS-26 and named (Decision D13). `TestSeedFleetReadyStaleHeartbeat` is a 503. `TestSeedFleetReadyRefusesTwoActiveBoxes`, `TestSeedFleetReadyRefusesClaimControl`, `TestSeedFleetReadyAdmitsFlat`.
  - `TestFromOnFleetStillRefuses` (kept).
  - `TestSeedsPassDeletesAbortedFleetFileSnapshotKeepsRecord` (R3-3), `TestSeedsPassDeletesAbortedFleetFileSnapshotInTrashedApp` (plan R1-4), `TestSeedsPassAbortsStuckFleetFileReservation`, `TestSeedsPassDeletesOrphanFleetSnapshotAfterAnHour`, `TestSeedsPassFleetHalfRunsWithoutSeedData`.
  - `TestFleetFileSeedNoOwnerNeverFinished`: an aborted fleet file seed whose fleet has no active box. Sweeps and finishes leave the record alone, and the hostname stays held.
  - `TestDeleteFleetFileSeedBeforePlacementAborts` and `TestDeleteHeldFleetFileSeedRefuses`, table-driven over every terminal reason (none, FS-27, FS-28, FS-29, FS-30 with each `held`, an upload failure, FS-17): each is 409 and the record is unchanged, and FS-30's rows name `<host>/`, `moves/<host>/` or both.
  - `TestFileSeedUploadMismatchAborts`, its fleet row: a fleet file seed's mismatch aborts it with FS-17, and nothing is put in the deployment bucket. `TestDeleteRegionFileSeedIsOrdinary`.
  - `TestFinishFleetFileSeedUsesDeploymentKey`.
  - Root: `TestInstancesDeletePendingPrintsSentence`.
- [ ] **Step 2:** Run the console tests with `-run 'TestFileSeedBeginFleet|TestSeedFleetReady|TestSeedsPass|TestFleetFileSeedNoOwner|TestDelete.*FileSeed|TestFinishFleetFileSeed'` and the root test anchored. Expect FAIL.
- [ ] **Step 3:** Implement. Run step 2 again, then `go test ./internal/console -run 'TestSeed|TestImport|TestFrom|TestFinish' -count=1`: PASS.
- [ ] **Step 4:** Record-write census: `beginFileSeed`, `runImportUpload`, `seedsPass`, `finishSeedOnce` and `importDeleteRule`, re-pinned.
- [ ] **Step 5:** Commit: `console: seed files on a customer fleet`.
- [ ] **Step 6: Own review.** Opus. Name the invariant: nothing on the console moves a fleet file seed to `rolled-back` or deletes its record except after the door's `rolledback`, and name every retirement entrance the implementer listed (plan R1-1). Name R3-3: the snapshot goes on abandonment, the record stays. Name the readiness rule against design §3.4.

### Task 17: Slice 3 finish: docs, copy pin, census, branch review

**Model:** Haiku for docs and the copy pin. Fable for the branch review.

- [ ] **Step 1:** `docs/site/cli.md`: the fleet case under `instances create`: the one-box rule, the held hostname, and how a fleet owner frees it (remove the host's prefix in the fleet's bucket). `go test ./internal/docsite -count=1`.
- [ ] **Step 2:** Pin the rest of the copy table in `approved_fleet_seeded_copy_test.go` (FS-13, FS-20 to FS-38, FS-40). `go test . -run '^TestApprovedFleetSeededCopy' -count=1`.
- [ ] **Step 3:** Census for the root CLI change (`make census-card`, CLAIMS, `make census-propose NAME=fleet-seeded-create-3`). `make code-health`, `gofmt -l .`, `make parity-doc` (clean).
- [ ] **Step 4:** Push and describe. **Whole-branch review:** Fable, with Tasks 15 and 16's review results. Astra gives the census verdict.
- [ ] **Step 5:** Merge once CI is green. Subject: `Seed files on customer fleets (#1139, slice 3)`.

---

## Slice 4: rollout, then Eleven

Order (AGENTS.md "rollout order"; design §6): boxes, then the floor, then the console, dev before flagship. Each floor publish is deployment-wide: it shuts `--from`, imports and demo claims in any region or shared-pool edge whose boxes are below the new `Min` (3 after slice 1, 4 after slices 2 and 3), so boxes roll everywhere before any publish. A console older than slice 1 refuses `--seed-file` with the import's `replaces` sentence (D2); one older than slice 3 refuses it on a fleet with `seedPlacementRefusal`. The floor needs two publishes, because the publish door writes the console build's own protocol (`seedfloor.go:201`, Decision D10). Nothing opens before the second publish: the doors require `floor.Min >= 4`.

### Task 18: Dev

**Model:** Opus (operator, through `carlos`, never box commands). **Own review:** no.

- [ ] **Step 1:** Cut the dev release with slices 1 to 3. Dev boxes take it through their system channel. Confirm through `carlos system status` that every dev box, and every box of the dev test fleet, runs it. Confirm that carlos.prev is at it, or excluded, on each.
- [ ] **Step 2:** `carlos system seeds-floor publish --min-release <release>` on dev (raises `min_release`).
- [ ] **Step 3:** Roll the dev console. Publish again with the same `--min-release`. The new console writes `Min 4`.
- [ ] **Step 4: Witness (design §5, end to end).** On a fleet-placed dev app: `carlos instances create --seed-file`, then the first wake. Check that the replica is in the fleet's bucket and that the snapshot has left the deployment bucket (`instances list` shows placed). Then a deliberately corrupt file: the console refuses it at upload. Then a delete before the first wake: the hostname is freed after the box's pass. Record the commands and answers on the branch discussion.

### Task 19: Flagship

**Model:** Opus. Needs Paul's go (production; AGENTS.md scoped approval).

- [ ] **Step 1:** Write the scoped plan for Paul: the release tag, the carloku-infrastructure `?ref=` bump, the order of Task 18 steps 1 to 3, the verification and the rollback (the floor only rises; a console rollback leaves the doors shut). Wait for the go.
- [ ] **Step 2:** Run it in Task 18's order, with Task 18's checks.

### Task 20: Eleven seeds its four services

**Model:** Opus, with Paul. Eleven-side steps follow the messenger repo's own rules (`./deploy/ops`, no hand-run cookbooks).

- [ ] **Step 1:** Check fleet `eleven`: `carlos fleets` shows exactly one active box (FS-21), or Paul rules on Decision D8 first. A create attempt that is refused names any box that is below the floor or missing the heartbeat block.
- [ ] **Step 2:** For each of push, connect, home and cloud: take a consistent snapshot of its SQLite database on the old machine, with the service stopped or through SQLite's backup API, through the messenger repo's ops path. Then `carlos instances create --app <svc> --host <host> --seed-file <svc>.db [--environment <env>]`, and wake it once. `instances list` must show it placed.
- [ ] **Step 3:** Cut each service over (DNS and clients) on Eleven's side. That is outside this platform plan.

---

## Copy table (approved by Paul, 2026-11-20)

`%s` and `%d` are filled as named. Reused rows are listed so the copy review sees the whole flow, but they are not re-pinned. Every row passed the Task 1 UX pass and the Task 2 copy pass, in the layouts of Task 1's mocks, and Paul approved the table on 2026-11-20 with the four decisions below. Only approved text is built. **Was** is the row's text before those two passes, kept so the change can be read: `same` means unchanged, and `new` means the UX pass or Paul's decisions added the row. Text in parentheses before the copy says where it shows; it is not copy.

House rules applied: no em dashes; curly apostrophes; placeholders in their order; plain words, and no internal term that an approved sibling does not already use ("seeds floor", "box", "layout", "claim control" and "bucket" all have one). Case and stops follow the nearest sibling: a console sentence starts lower case unless its sibling does not, and ends with a full stop, as SD-N2 to SD-N8 do. A one-clause CLI check has no closing stop, as SD-N40 and SD-N48. An indented line under a create has none either, as `the host comes live …`.

**CLI** (`instances_seedfile.go`, constants `cliSeedFileCopy*`)

| id | text | was | status |
|---|---|---|---|
| FS-1 | (flag) start the new instance from this SQLite database file, at most 4 GiB. Not with --from | same | approved (Paul, 2026-11-20) |
| FS-2 | use --seed-file or --from, not both | --seed-file and --from can’t be used together | approved (Paul, 2026-11-20) |
| FS-3 | could not read %s. Check the path, then try again. | could not read %s. Check the path and try again | approved (Paul, 2026-11-20) |
| FS-4 | %s must be more than 0 bytes and at most 4 GiB | same | approved (Paul, 2026-11-20) |
| FS-5 | uploading %s (%s) | same | approved (Paul, 2026-11-20); reused (the import's line, `instances_import.go:203`) |
| FS-6 | checking %s. A large database can take several minutes. | checking %s. A large database can take a few minutes. | approved (Paul, 2026-11-20) |
| FS-7 | (SEED cell, reserving) seed file awaiting upload | uploading a seed file | approved (Paul, 2026-11-20) |
| FS-8 | (SEED cell, ready) seed file awaiting first start | seed file waiting for first start | approved (Paul, 2026-11-20) |
| FS-9 | (SEED cell, placed) seeded from a file %s | same | approved (Paul, 2026-11-20) |
| FS-10 | (SEED cell, aborted with a reason) not created: %s | same | approved (Paul, 2026-11-20) |
| FS-11 | the seed file was not kept, so %s was not created. Try again. | the seed file was not kept, so %s was not created. Try again | approved (Paul, 2026-11-20) |
| FS-12 | (indented line under FS-11, an upload's reason or FS-17, on a region and a fleet) the hostname is free again once its box has cleaned up, unless other data is stored under it | the hostname is free again once its box has cleaned up | approved (Paul, 2026-12-24) |
| FS-13 | %s is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it. | %s is being deleted. Its hostname is free again once its box has cleaned up. | approved (Paul, 2026-12-24) (console sends, CLI prints) |
| FS-14 | a restore is a plain instance. Drop --seed-file. | new | approved (Paul, 2026-11-20) (`--restore` with `--seed-file`) |
| — | a seeded instance is an ordinary instance. Drop --kind, --addr and --role. | same | approved (Paul, 2026-11-20); reused (SD-N36) |
| — | (create success line, and "the host comes live on the next reconcile pass on its box") | same | approved (Paul, 2026-11-20); reused |
| — | (SEED cell, aborted with no reason, or rolled-back) aborting | same | approved (Paul, 2026-11-20); reused (`seedCell`) |
| — | deleted instance %s — its route retires on the next reconcile pass; parked data stays | same | approved (Paul, 2026-11-20); reused (the ordinary delete, which this plan does not change) |

**Console, JSON errors the CLI prints** (`internal/console/seedfile_copy.go`)

| id | text | was | status |
|---|---|---|---|
| FS-15 | a seeded instance runs in this console’s region, %s. To run %s elsewhere, create it here and then run carlos move. | new | approved (Paul, 2026-11-20) (a region record outside this console's region; in place of SD-N118, which says "import it here, commit it") |
| FS-16 | %s has high availability turned on. seeded instances are not available there yet | new | approved (Paul, 2026-11-20) (in place of `haImportSentence` for a file seed; lower case after the stop and no closing stop, as that sibling) |
| FS-17 | the upload does not match the file this create began with, so it was not kept. | new | approved (Paul, 2026-11-20) (in place of SD-N51 for a file seed; the door aborts the seed as it answers) |
| FS-20 | %s places its instances in a pool, so it cannot take a seeded instance. | same | approved (Paul, 2026-11-20) |
| FS-21 | fleet %s has more than one active box. A seeded instance needs a fleet with one active box for now. | same | approved (Paul, 2026-11-20) |
| FS-22 | could not confirm every box in fleet %s. Try again in a minute. | same | approved (Paul, 2026-11-20) |
| FS-23 | the platform on %s in fleet %s is below the seeds floor. Update it, then try again. | %s in fleet %s are below the seeds floor. Update the platform on those boxes, then try again. | approved (Paul, 2026-11-20) |
| FS-24 | claim control is on for %s in fleet %s. Seeded instances are not supported there yet. | %s in fleet %s run with claim control on. Seeded instances are not supported there yet. | approved (Paul, 2026-11-20) |
| FS-25 | This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish. | This deployment’s seeds floor predates seed files. An operator publishes it again with carlos system seeds-floor publish. | approved (Paul, 2026-11-20) (capital T, as SD-N3) |
| FS-26 | %s in fleet %s keeps all its instances in one shared directory. A seed file needs a box that keeps each instance in its own. | the layout of %s in fleet %s is neither nested nor flat. Seed files need one of those. | approved (Paul, 2026-11-20) (redrafted for Decision D13, nested only; shown for any box whose layout is not nested) |
| FS-27 | the seed file on the box did not match the upload | the file on the box did not match its upload, so it was not used | approved (Paul, 2026-11-20) (Seed.Reason) |
| FS-28 | the seed file on the box failed its integrity check | the file is not a database that passes an integrity check, so it was not used | approved (Paul, 2026-11-20) (Seed.Reason) |
| FS-29 | a copy of data already exists for this hostname | same | approved (Paul, 2026-11-20) (Seed.Reason; design §3.6's words) |
| FS-30 | a copy of its data is still in the fleet’s storage | same | approved (Paul, 2026-11-20) (Seed.Reason; design §3.6's words) |
| FS-33 | %s was not created. Its hostname is free again once its box has cleaned up, unless other data is stored under it. | %s was not created. Its hostname is free again once its box has cleaned up. | approved (Paul, 2026-12-24) |
| FS-34 | %s keeps its hostname while a copy of its data is still in the fleet’s storage, under %s. Remove everything there, and the hostname is free again after the box’s next pass. | %s keeps its hostname because a copy of its data is still in the fleet’s storage. Remove the host’s copy from the fleet’s bucket, and the hostname is freed on the box’s next pass. | approved (Paul, 2026-11-20) |
| FS-36 | (FS-34's location, `held` replica) %s/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set) | new | approved (Paul, 2026-11-20) (Decision D12) |
| FS-37 | (FS-34's location, `held` staging) moves/%s/ | new | approved (Paul, 2026-11-20) (Decision D12) |
| FS-38 | (FS-34's location, `held` both: FS-36, then FS-37) %s and %s | new | approved (Paul, 2026-11-20) (Decision D12) |
| FS-35 | %s can’t be deleted permanently until its fleet box has cleaned up %s. | %s can’t be purged yet: %s still hold their hostnames until their fleet box has cleaned up. | approved (Paul, 2026-11-20) (the Trash page's "Delete now", and the trash sweep's log) |
| FS-39 | %s can’t be moved to the trash until its fleet box has cleaned up %s. Delete each with carlos instances delete, then try again. | new | approved (Paul, 2026-11-20) (slice 3 review P2-1: the trash doors' 409 and the expiry pass's log while an app holds an unfinished fleet file seed; %s is the app, then the hosts) |
| FS-41 | kind must be file, or left out for an import | new | approved (Paul, 2026-11-20) (an import object whose kind is neither absent nor `file`; 400, as the sibling shape sentences SD-N48 and the sha256 rule; only a hand-written API call reaches it) |
| FS-42 | began seeding %s from a file (%s, %d bytes) | new | approved (Paul, 2026-11-20) (the begin's `instance-seed` activity row: host, first 12 of the sha256, length; as the import's "began an import of …") |
| FS-43 | uploaded the seed file for %s | new | approved (Paul, 2026-11-20) (the upload's `seed-file-uploaded` activity row; as the import's "uploaded the snapshot for %s") |
| — | the upload is not a database that passes an integrity check, so it was not kept. (and the other upload sentences) | same | approved (Paul, 2026-11-20); reused (SD-N52, SD-N61, SD-N67) |
| — | %s places its instances in a pool or on a fleet, so it cannot take a seeded instance. | same | approved (Paul, 2026-11-20); reused, unchanged, for `--from` and import |
| — | (region begin refusals) SD-N2 to SD-N8 and SD-N38 | same | approved (Paul, 2026-11-20); reused |

**Member-facing wake sentence** (`internal/activator/seedfleet.go`, through `carlos logs`, as `SeedPlacementError` sentences are)

| id | text | was | status |
|---|---|---|---|
| FS-40 | %s could not start from its seed: a copy of data already exists for this hostname. | same | approved (Paul, 2026-11-20) |

**Docs** (`docs/site/cli.md`): the `--seed-file` paragraph and example (slice 1), the fleet paragraph (slice 3), and the seeds-floor line at `:3620`. None is written yet, so this pass could not review them. Each goes through the copy review as prose when its task writes it (Task 6 step 3, Task 17 step 1), before that task's commit.

**Paul's decisions** (2026-11-20, on the four questions the copy pass left):
1. **FS-12 shows on regions too**, as SD-N132 does for `--from` (Task 6).
2. **A length or sha256 mismatch aborts the seed** in the console door, with FS-17 as its reason, and FS-12 follows it (Tasks 5 and 16, `TestFileSeedUploadMismatchAborts`).
3. **FS-34 names the location**, built by the console from an enum the box reports (Decision D12; FS-36 to FS-38).
4. **FS-23, FS-24 and FS-26 keep the wording that fits one box.** The region siblings get the same fix in a follow-up (below).

## Decisions this plan makes that the design does not pin

- **D1. Two protocol numbers.** The design gives file seeds one protocol, "one above today's". The plan uses 3 for region file seeds (slice 1) and 4 for fleet file seeds (slice 2). One number shipped in slice 1 would let a slice-1 fleet box pass a fleet check it cannot serve, and holding the bump to slice 2 would make slice 1 invisible (stopping rule 6). Fleet doors therefore require two above today's.
- **D2. The begin rides the `import` object with `kind: "file"`.** It is the import door's begin, literally. Create bodies are decoded leniently (`authcli.go:656`), so a new top-level field sent to an old console would be dropped, and an empty ordinary instance created. An old console instead refuses the `import` body before writing anything: on a fleet with `seedPlacementRefusal`, on a region with `importShapeRefusal`'s `replaces` sentence. That sentence is confusing, but nothing is written.
- **D3. The heartbeat carries seven fields, not three** (Task 11). The fleet check is the region check's rule (`seedfloor.go:79-89`), which reads the floor's `min_release` match, carlos.prev's verdict, and the root and moves floor states.
- **D4. The box sends a reason code, not text.** The console maps each code to an approved sentence, so a box never writes text that a member reads.
- **D5. The fleet rollback purges and proves both local locations** (nested and flat), never just the one the layout reader names today (plan R2-1). The design says "the row's own database path", but the rollback runs only on a pass with no row (Gap G4).
- **D6. `SeedFail` also sets `Reason` (and `Held`, D12) on an already-aborted file seed** (code `copy-in-storage`, FS-30). This is how `instances list` can show design §3.6's sentence (Gap G5).
- **D7. A staging listing error on admission fails the wake and reports nothing.** It is retried. Objects under staging report `failed`. Both readings are fail-closed (Gap G6).
- **D8. A fleet file seed needs a fleet with exactly one active box.** This is the design's one-box rule, given that the seed door runs before labelling (Gap G1).
- **D9. The delete door aborts an unplaced fleet file seed** instead of deleting its record, and refuses a second delete while the record holds the hostname (Gap G3).
- **D10. The floor is published twice in the rollout** (Gap G2).
- **D11. File seeds refuse an HA region** (`refuseHAImport`), as the import does. The design does not mention HA.
- **D12. FS-34 names where the copy is, from an enum the box reports** (Paul, 2026-11-20: name the location, keep D4). The door's `failed` body carries `held`: `replica`, `staging` or `both`, sent only with `copy-in-storage`. The console keeps it on the seed (`SeedSource.Held`) and builds the location itself from the record's host, never from box text:
  - **Staging** is exact: `moves/<host>/` at the root of the box's data bucket (`activator.MovesPrefix`, `internal/activator/backend_exec.go:4266`). The console states it as it is (FS-37).
  - **Replica** is `<CARLOS_HIBERNATE_PREFIX>/<host>/` (`activator.HibernatePrefix`, `internal/activator/activator.go:166`). The prefix is the box's own optional env (read at `activator.go:141`, listed at `internal/hostenv/hostenv.go:102`), and the console never sees it. The fleet's registry row has no such field (`internal/registry/fleets.go:37-52`), and the heartbeat (Task 11) carries floor fields only. So the console states `<host>/` and says it sits after that prefix if the box sets one (FS-36).
  - **The bucket is not named.** The console knows the bucket the fleet was created against (`registry.Fleet.Bucket`, `internal/registry/fleets.go:41`, from `carlos fleets create --bucket`). But the box writes to its own `CARLOS_HIBERNATE_BUCKET` (`internal/host/agent.go:885`, `seedDataOpener(cfg.Bucket, …)`), and nothing checks the two match. The sentence says "the fleet’s storage", which is true either way.
  - Reporting the prefix itself through the heartbeat was the alternative. It would be box-supplied text a member reads, which D4 rules out.

- **D13. Fleet file seeds need a nested box** (Paul, 2026-11-20, after Task 10 review round 3; it replaces design ruling 3 as first accepted). Three review rounds found cleanup-identity failures that all need a same-uid writer during cleanup, which a flat box has by design. A nested instance is confined to its own directory by its mount namespace and is stopped under the fence, which narrows the exposure without removing it; what is left is the limit Paul accepted after round 4 (design §3.6). So the box never mints or places a fleet file seed flat, and the console refuses a fleet with a box that is not nested (Task 16, FS-26). The per-instance temp names (Task 9), `instancefs.PurgeProven` and the both-locations proof (D5) stay: harmless, and they guard a layout change. Eleven's fleet `eleven` must run nested before slice 4.

## Design gaps found while planning

- **G1. Fleet seed records are created unlabelled.** The create door hands every seed over before fleet labelling: `unlockFleet` and the handover at `internal/console/apiinstances.go:2545-2557` come before `fleetCreateLabel` at `:2569`. A box treats an unlabelled fleet record as its own (`internal/provision/reconcile.go:553`). On a fleet with two or more active boxes, every box would mint and place the seed, and no box would own it at the door. The plan refuses those fleets (D8). The alternative is to label at begin, which takes the fleet lock during begin; begin is quick for a file seed, because the upload is a separate call. Paul's call. Eleven's fleet must have one active box, or wait for that ruling.
- **G2. The floor cannot be advanced before the console.** `handleAPISystemSeedsFloor` publishes `Min: seeds.ProtocolVersion` of the console's own build (`internal/console/seedfloor.go:201`), so only the new console can write `Min 4`. Design §6's "floor, then console" becomes a publish of `min_release` before the console and a second publish after it (D10). It stays safe throughout: doors stay shut until `Min >= 4`.
- **G3. No delete path aborts a non-import seed.** `importDeleteRule` sends every non-import record to the ordinary delete (`internal/console/apiinstanceimport.go:1012`), which would release a fleet file seed's hostname with no proof. Design §3.6 lists "the member (`instances delete` before placement)" as an abort, so the plan adds that path (D9) and two sentences (FS-33, FS-34).
- **G4. "The row's own database path" is not available at rollback.** The rollback runs only on a pass that finds no row, because `retireAbortedSeedRow` removes it first (`internal/provision/reconcile.go:1963`, `seedreconcile.go:205`). See D5.
- **G5. Nothing carries "a copy of its data is still in the fleet’s storage" to the record.** When cleanup is unproven, design §3.6 has the box report nothing, but it also wants `instances list` to show that reason. The door's only reason-bearing op, `failed`, moves `ready` to `aborted`. D6 widens `SeedFail` to set the reason on an aborted seed. If Paul declines, the reason is not shown.
- **G6. "Refuses ... if any object is there or the listing fails"** (design §3.6, staging) can be read as "report `failed`" for a listing error, which would make a transient S3 error terminal. The plan fails the wake and retries (D7). That is fail-closed either way.
- **G7. A one-hour reserving deadline against the upload's own deadlines.** The sweep aborts a `file` seed reserving for over an hour (`seedReserveTTL`, `internal/console/seedsweep.go:36`). The upload door allows an hour of reading (`apiinstanceimport.go:299`), 30 minutes of checking (`:287`) and 20 minutes of putting (`apiinstanceseed.go:55`). A large upload can be aborted while still progressing, and its put then lands as an orphan the sweep deletes. Eleven's files are tens of MB. A larger file needs a longer TTL for `file`, or a re-stamp when the upload starts. Resolved in Task 5's review fixes: `file` has its own TTL, derived from the upload's deadlines (`seedFileReserveTTL`).
- **G8. The design's names differ from the code's.** `provision.SeedReady` is `SeedPublishReplica` (`internal/provision/seed.go:165`), and `SeedPlaced` is `SeedPlace` (`:189`). The floor fields' producer is `withSeedsFields` (`internal/host/seedsfloor.go:57`), not `edgesfile.go:478`, which only declares them.
- **G9. The floor read arms every customer fleet, not only Eleven's.** The `aclRead` grant is deployment-wide. Once a fleet box runs slice 2 it arms the published floor, and its recovery then refuses a carlos.prev below it (`carlos-system-recover`). That is a behaviour change for every fleet owner, and it should be in the slice 2 release note.
- **G10. `lock.json` sits under the replica prefix** (`internal/lease/lease.go:232`). It is deleted on release, but kept by `Abandon` (`lease.go:715,722`). An exhaustive listing counts it, so a seed whose lease was abandoned holds its hostname until the fleet owner clears the prefix, even if no data was ever uploaded. This is consistent with the invariant. It may surprise people.

- **G11. The floor publish does not bind `min_release` to the protocol** (`internal/console/seedfloor.go:218`, slice 1 review). `handleAPISystemSeedsFloor` writes `Min: seeds.ProtocolVersion` of the console's own build beside whatever `--min-release` the operator types; nothing checks that that release speaks the protocol. A publish naming a release older than the first one that speaks `Min` is accepted, and the per-box protocol check is then the only guard. Slices 2 and 3 must not read `min_release` as proof of a protocol: the fleet checks compare each box's reported `SeedsFloor.Protocol` against `Min`, as the region check does.

## Follow-ups (outside this branch)

- **P3:** SD-N2, SD-N6 and SD-N7 say "<boxes> in <region> are …", which is wrong for one box. Give them the singular-correct wording FS-23, FS-24 and FS-26 use (Paul, 2026-11-20). It changes approved seeds copy, so it goes through the copy review on its own branch.

- **P3 (slice 2 review, P3-2):** a held hostname is re-proved on every reconcile pass, with no backoff. While a copy stays in the fleet's storage the box fences the host, purges and lists both prefixes, and reports `failed` with `copy-in-storage` again each pass, until the fleet owner clears the prefix. It is correct and idempotent, and it costs two bucket listings and a door call per pass per held seed. Back it off (remember the last answer and re-ask on a longer interval), or have the door say "already known". Not fixed in slice 2.

## Out of scope

- `create --from <sibling>` on a fleet (ruling 5). It keeps refusing with its current sentence.
- Import onto a fleet or a pool, and file seeds in a pool.
- A fenced fleet-side delete of a leftover replica (design option (c)). The fleet owner clears their own bucket.
- Labelling a seeded record at create (G1), and multi-box fleets for seeds.
- Claim-control boxes and consoles (they keep refusing), and foreign layouts.
- Console UI for seeds (CLI only), and a console page for the held-hostname state.
- Eleven's DNS and client cutover for the four services, and the old machines' retirement.
- Changing the region `file` seed's failure handling: a mismatch on a region box fails the wake and is retried, as `--from` does today.
