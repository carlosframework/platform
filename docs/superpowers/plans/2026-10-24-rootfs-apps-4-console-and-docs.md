# Rootfs apps, Plan 4: Console placement, docs and the sample app Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The console refuses to create or place a rootfs app or instance where it may not run, mints rootfs instance records with `Runtime "rootfs-v1"` and an explicit `Hibernate` from the creating release, the CLI shows an instance's runtime and workers, the docs explain rootfs apps (contract, Rails guide, Laravel and Django notes), and a sample Rails 8 app proves spec §6.1 end to end on a dev fleet box.

**Architecture:** One new console file, `internal/console/rootfs.go`, holds the three questions every door asks: what the creating release says (`rootfsHeadFor`), whether this placement is the account's own boxes (`rootfsPlacementRefusal`, `rootfsOnOwnBoxes`), and whether a box there has passed its rootfs check (`rootfsReadyRefusal`). The instance-create door, `placeAppTarget` and the ship door call them; nothing else in those doors changes. A console-wide operator setting, `CARLOS_DEPLOYMENT_SINGLE_TENANT`, joins `console.Config`. The CLI gains two columns on `carlos instances list` and one line on `create`. The docs are three new pages under `docs/site/` plus two paragraphs of `cli.md`, and the sample app lives at `examples/rails-shop/`, with a docsite test that keeps the guide's quoted files equal to the sample's.

**Tech Stack:** Go 1.26; `internal/console` (`doorRefusal`, `appPlacement`, `appInstanceCount`, `instanceFixture`, `rawReq`, `postJSON`), `internal/release` (`Channel`, `GetManifest`, Plan 1's app-kind reader), `internal/provision` (`Record`, Plan 3's `Runtime`), `internal/status` (`LoadBoxes`, `BoxStale`, `WriteBox`, Plan 2's `rootfs_ready`), `internal/registry` (`FleetPlacement`, `GetFleet`), `internal/docsite`; Rails 8, Puma, Solid Queue/Cache/Cable, Active Storage with `aws-sdk-s3`, Docker buildx.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5: §2.1 R1, R4, R5, R6, R11; §5.0; §5.6 (the plans-caps paragraph and the version floor); §5.7 (the console half); §5.9 (the docs half: today's reach); §6 step 1, §6.1; §8 (the sample end to end); §9; §5.11 (the docs half of the JIT opt-in). Index and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`. Copy deck: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (Plan 1 Task 1).

**Build target:** `main` with Plans 1 to 3 merged. Task 11 needs Plans 1 to 4 rolled to dev and Paul's approvals listed there.

## Review dispositions (Astra R1)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the code first.

- **Finding 13: accepted.** Checked: `handleAPIFleetNew` answers 409 "that name is taken" whenever `CreateFleet` reports no insert (`internal/console/fleets.go:217-219`), whoever owns the row, so after a failed owner-record write the retry the 500 asks for can never reach `writeFleetOwner`, and only the next console start's backfill repairs it. Fixed with the first of the two remedies offered: on no insert, the door reads the row (`GetFleet`), and when it belongs to the caller's account it writes the owner record (idempotent, create-only) before answering; an exact retry (same bucket) then answers 200 with the fleet, a same-owner request with another bucket still gets today's 409 after the repair, and another account's request gets today's 409 with no read of the record and no write. No periodic reconciler: that would be a new console worker with its claim census, and the retry is the path the door's own 500 sentence names. New tests: one failed record write followed by recovery on the retry, without a console restart; the other-account and other-bucket cases. Task 5a.
- **R11 (Paul's ruling, spec rev 5 §5.11): taken in.** The contract page's "No JIT" section becomes "JIT compilers": `carlos ship --jit`, what it turns off and for which processes, that it is per release, and a short Node note (Node stops at start without it; `node --jitless` runs only as an interpreter, without WebAssembly). The Rails guide's YJIT row offers `--jit` as the other way to keep YJIT; the Laravel and Django intro drops "without a JIT". The sample keeps `config.yjit = false` and ships without `--jit`, so the dev-fleet checklist is unchanged. Task 7. Rows RFS-4-C54, C55, C81 and C112 changed; RFS-4-C136, C137 and C138 added.

String IDs added: RFS-4-C136, C137, C138. Changed: RFS-4-C54, C55, C81, C112. No string is added for finding 13 (the door reuses its existing sentences). The series deck needs the same rows.

### Cross-plan changes

- **Plan 1** (R11): `carlos ship --rootfs --jit` and `Manifest.JIT` (\`json:"jit,omitempty"\`) are Plan 1's; rows C55, C136 to C138 and C81 are marked "fact" and are re-checked against Plan 1's merged flag and Plan 2's box behaviour before Task 7 and Task 9 write them.
- **Plan 2** (R11): C136 says every process of a `--jit` release runs without the protection, interactive sessions and `carlos run` included; Plan 2's per-start rendering must cover every rootfs role for that to be true.
- None for finding 13: `writeFleetOwner`, `backfillFleetOwners` and the record's key and body keep their names.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, each checked against the plans and the code first.

- **Finding 2: accepted.** Checked: `rootfsHeadFor` fell back to `AppKind`, which reads manifests only, so a create during a first rootfs ship's publication minted a binary record (`apiinstances.go:1421`); and with a create that read nothing before the ship's marker and wrote after it, no check saw the other. `release.WithAppMutation` is a plain call with host claims off (`app_mutation.go:12-17`), so it is not a boundary by itself; the console's per-app lock `lockApp` (`applocks.go:59`, already the lifecycle lock) is. Both doors take it while the app has no kind (`rootfsHead.Unfixed`) and recheck under it: the ship counts binary records and writes the marker (`EstablishFirstKind`) inside it, the create rereads the head and writes its record inside it, and every door reads `EstablishedKind`, so a marker whose manifest is unpublished already decides. Instance records are written only through the console and one console serves a bucket, so the in-process lock covers both doors; the direct-bucket ship never ran the refusal. Tasks 2, 3, 4 and 5; tests `TestRootfsHeadReadsAnUnpublishedFirstShip`, `TestCreateHonoursTheMarkerOfAnUnpublishedFirstShip`, `TestCreateDuringAnUnpublishedFirstRootfsShipMintsRootfs`, `TestFirstRootfsShipWaitsForAnInFlightCreate`.
- **Finding 3: accepted.** Checked: Plan 1 Task 8 step 8 returns from `shipRootfsParts` before `release.Ship` (`apicli.go:2264`), where Task 5 had wired the refusal. Task 5 now fills Plan 1's slot in `shipRootfsParts`, after the re-ship short circuit and before `ShipSpooled`; `apicli.go` is untouched. `TestShipFirstRootfsReleaseOverBinaryInstances` stays a real-door test and now also checks that no marker is left and that shipping after deleting the instance works.

String IDs added or changed: none (C08 and C11 are reused; a conflict at the marker is Plan 1's C80 to C83 through `Error()`).

---

## Contract deviations

The shared contract fixes most names this plan uses. The items below were proposals in this plan's first draft; the consistency pass settled each against Plans 1 to 3 (index, "Where the code differs from the spec"). None changes a contract name.

- **D1. The app-kind reader is Plan 1's `release.AppKind`** (index decision 9). `AppKind(ctx, s, acct, app) (AppKindInfo, error)`, `AppKindInfo{Kind, Version string; Hibernate bool}`, in `internal/release/rootfs_ship.go`: the newest readable, valid release among the 20 newest; `Kind == ""` means no release; store errors fail closed. Plan 1's `CheckShipKind` is built on it, so the ship door, instance create and placement can never disagree. This plan's doors read Plan 1's `release.EstablishedKind`, which is `AppKind` falling back to the app's kind marker when no release is readable (Astra R2 finding 2), so an app whose first ship has written its marker and not yet its manifest is already that kind here. This plan writes no `kind.go`.
- **D2. `rootfs_ready` sits directly on `status.BoxMetrics`** (Plan 2 Task 8): `BoxMetrics.RootfsReady bool \`json:"rootfs_ready,omitempty"\`` beside `Layout`, not inside `LayoutReport`. It is true only when every box-local rule of the box's placement predicate holds (`host.RootfsBoxReady`: claim control off, nested-ready, the rootfs probe passed this boot, overlap swaps configured). `boxRootfsReady(b status.Box) bool` is the one function that reads it.
- **D3. Worker and release reports are Plan 3 Task 14's, confirmed.** Workers: `status.HostRollout.Workers []status.WorkerState`, `WorkerState{Name string \`json:"name"\`; State string \`json:"state"\`; Restarts int \`json:"restarts,omitempty"\`}`, `State` one of `"running"`, `"restarting"`, `"crash-loop"`, `"stopped"`; the rollout report carries account and app, so the console's tenant check (`boxJoin.rollout`, `internal/console/apiinstances.go:447`) covers it, and fleet boxes' reports are folded in (`joinFleetRollouts`, `:724`). A failed or timed-out `release` is a rollout failure with Plan 3's reason words `status.ReasonRelease = "release"` and `status.ReasonReleaseTimeout = "release-timeout"`, rendered by `rolloutwords.Reason` as RFS-3-C01 and C02 in the REASON column: this plan adds no code for it.
- **D4. Processes are declared in a file passed to `carlos ship --processes`** (Plan 1, index decision 8). The file holds the processes object itself (`{"web": {...}, "worker": {...}}`, decoded strictly by `release.DecodeProcesses`), and hibernation is the `--hibernate` flag. The sample keeps it as `examples/rails-shop/processes.json`; there is no `carlos.json`. Rows RFS-4-C35, C37, C87, C89, C93 say so.
- **D5. The copy gate's Go names are Plan 1 Task 1's:** `rootfsCopyIDs` and `rootfsCopyBuilt` in `approved_rootfs_copy_test.go`.
- **D6. The single-tenant parse rule is the box's, exactly.** The box (Plan 2, `singleTenant`) reads `"1"` as on and `""` or `"0"` as off, and treats anything else as off. The console accepts exactly `""`, `"0"` and `"1"`, with no trimming, and stops at boot on anything else, so every value the console runs with is read the same way by every box.
- **D7. The console writes the fleet owner record** (Plan 2 deviation 2, index decision 2). A fleet box cannot learn its fleet's owning account from the platform registry, so it reads `release.FleetOwnerKey(acct, fleet)` (`accounts/<acct>/fleets/<fleet>.json`, body `release.FleetOwner{Fleet, Account, CreatedAt}`) and refuses every rootfs start until that record names the row's account. Task 5a writes it at fleet create, deletes it at fleet removal, backfills it once for existing fleets, and gives the key a `hostops` classifier family. The console's own ownership check (`rootfsPlacementRefusal`, `rootfsOnOwnBoxes`) reads the same fleet row the record is written from, so the two answers agree once the record exists.
- **D8. Nothing here depends on `carlos run` on a fleet box** (Paul's ruling R7; Plan 3 D4). `carlos run` is refused on fleet boxes until Plan 6 Task 16 carries it over the box-dials-the-console door. The guide says so where it shows `carlos run`, and the dev-fleet checklist (Task 11) proves spec §6.1 from the app's own pages and `carlos logs`, never from `carlos run`.
- **D9. Pools refuse on every deployment.** Plan 3 D6 refuses `Pool` on a rootfs record in `ValidateShape`, whatever the deployment. So `rootfsPlacementRefusal` refuses a pooled rootfs instance (RFS-4-C02) before the single-tenant allowance, not after: on a single-tenant deployment too.
- **D10. The default memory tier for a rootfs instance is 1 GB** (`cgroup.TierChildren`, Paul's ruling R9; Plan 2 deviation 9). Row RFS-4-C53 says so.

## First-slice amendments (preflight 2026-10-27)

The first merge builds Tasks 1, 2, 3, 5 and 5a on `rootfs-apps-3-lifecycle`, before Plan 3 merges, and ships with Plan 3 Group A as v0.29.0 (Paul, 2026-10-26). These tasks depend on Group A only: nothing from Plan 3 Task 12 (cut), Group R or Group W. The preflight below checked every name and line against the code as built. Where a row and the task text disagree, the row's disposition wins:

- **Adopted as proposed:** every row's "proposed amendment" not named below. In particular:
  - 1.2: no trimming (D6); `" 1 "` must error.
  - 2.3: call `ownsFleet`.
  - 2.4: 500, matching the place door.
  - 2.5: no `rootfsOnOwnBoxes`; the plans-caps 3b section is history.
  - 2.6: count only the boxes `ListFleetBoxes` reports active.
  - 3.2: re-check the first kind inside the writers' own `lockApp`, never a handler-wide lock; refuse with the existing try-again sentence.
  - 3.3: `shouldStampHA` is false for a record with a runtime.
  - 3.4: keep the direct stamp and cite `RuntimeFromManifest`.
  - 5.1: 503 RFS-1-C79.
  - 5.2: `placeRecords`, fail closed.
  - 5a.3: Put only.
  - 5a.4: the backfill runs as a bounded goroutine after `NewServer`.
  - 5a.5: build the view from `ListFleetBoxes`.
  - New fixtures take names that collide with nothing, and their manifest has no Pool.
- **Task 4 is cut.** Paul's Plan 3 Task 13 ruling already refuses `apps place` for any app whose established kind is rootfs (RFS-3-C24). RFS-4-C03 and C04 are struck, and Review Focus 2 is dropped.
- **Copy back to review:** RFS-4-C01 (its remedy becomes `carlos apps create --place fleet/<name>` before the first ship), and C05 and C06 (they name overlap deploys; C06 uses the region-name helper of row 2.8). They go through the copy-review gate with Plan 3's RFS-3-C30 to C32 before gate A.
- **Accepted and noted, no code:**
  - 3.6: claim consoles. Claims are shelved, and armed boxes publish `rootfs_ready` false.
  - 3.7: nearest-region history.
  - 5.3: the check after the spool stays where it is.
  - X.3: Plan 3's record guards need nothing new.
- **Per-task security review (Astra, under the AGENTS.md stopping rules):** Tasks 3, 5 and 5a; Task 2 is reviewed with Task 3. Tasks 1 and 2 otherwise rely on the whole-branch review.

### Plan 4 Tasks 1-5a preflight against the branch as built

Read-only check of `docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md` Tasks 1, 2, 3, 4, 5, 5a against `rootfs-apps-3-lifecycle` at 4a23d27b (Plans 1 and 2 merged, Plan 3 Group A built, Task 12 cut) and origin/main 81db4870 (6 commits ahead of the branch).

#### Summary

1. **Blocker, Task 3:** the door's `defer s.lockApp(...)` deadlocks. Since Plan 3 Task 13 and main's #407, every console record writer takes `lockApp` itself (`createRecordMarked` hostsused.go:561, `createRecordWithLifetime` via `withAppHost`), and Go's mutex does not re-enter. It also breaks the lock order (`planLock` takes the account lock later, at apiinstances.go:1817). Fix: do the first-kind recheck inside the writers' own lock and refuse with "try again" (row 3.2).
2. **Task 4 is superseded.** Paul's Task 13 round-3 ruling already refuses `apps place` for any app whose established kind is rootfs, using RFS-3-C24, on every deployment and for the same target too. Cut Task 4's code, strike C03 and C04, and drop Review Focus 2.
3. **C01's remedy is now wrong.** It says "place it with carlos apps place", but the only way left is `carlos apps create --place fleet/<f>` before the first ship. C05 and C06 also leave out two readiness conditions: overlap deploys must be on and claim control off. All three rows go back to Paul.
4. **Task 1:** the test and the interface trim whitespace (`" 1 "` reads as true). D6 and the box's `singleTenant` read it exactly, so the console and the boxes would disagree. Drop the trim.
5. **Task 3, born HA:** `shouldStampHA` would mark a rootfs record HA on a single-tenant deployment whose region is in CONSOLE_HA_REGIONS. Exclude records with a runtime (console only).
6. **Task 5:** count records with the strict, judged listing that Task 13 already uses, not `ListRecords`, which skips unreadable records. Answer errors with the door's existing RFS-1-C79 at 503, not C08 at 502.
7. **Task 5a:** `fleetOwnerCheck` now takes a ctx and is unexported, so the console witness cannot call it. Layer the census on the current head (`operatorPagesWriteCensusInventory` after merging main). Under C2, `internal/hostops` is in the root binary, so the classifier needs a gate-A census card; the console code needs none. Classify Put only.
8. **Stale assumptions:** plans-caps 3b and 4c are merged. They leave always-on rootfs instances alone, so `rootfsOnOwnBoxes` has no caller; use the existing `ownsFleet`. Many test fixtures collide with existing helpers: `shopManifest`, `fixtureAccount`, `createInstance`, `deleteInstance`. The tito-based manifest also carries Pool "tito".
9. **No dependency** on Task 12, Group R or Group W in Tasks 1-5a. `runtimeFixed`, `checkKindUnchanged` and the registry guards need no change: the slice only creates records.
10. **(a) Yes, with conditions.** Order: `apps create --place fleet/home`, enable instances, `carlos ship --rootfs`, then `carlos promote` (ship does not move a channel), then `instances create`. The box needs v0.29.0, nested layout, CARLOS_SWAP=overlap and a passed probe. #416 still looks open. There is no sample or guide yet, so the operator binds Puma to `unix://$CARLOS_SOCKET` by hand, runs db:prepare in `web`, and runs no workers.
11. **(b) Yes by design (N1 overlap), unproven on a real box.** Migrations in the new `web` run while the old one serves, so they must be backward compatible. A failed boot keeps the old generation serving. Workers are not handed over; Group W is not built. Add a continuous-request probe to the dev re-run.
12. **(c) Security review needed for Tasks 3, 5 and 5a.** Task 3 mints permanent tenancy facts and holds the lock boundary. Task 5 is a concurrency boundary over production storage. Task 5a adds the box's ownership proof and a root-binary classifier. Task 2 is reviewed with Task 3. Tasks 1 and 4 need only the whole-branch review.

#### Mismatch table

| # | task | plan says | code has | consequence | proposed amendment |
|---|---|---|---|---|---|
| X.1 | all | Build target "main with Plans 1 to 3 merged" | Paul 2026-10-26: the slice is built on `rootfs-apps-3-lifecycle` before Plan 3 merges, released as v0.29.0 (ledger ruling). origin/main is 6 commits ahead (operator-pages, analytics-onramp, alias-wake-338, rollup-tenant-tags, HA P1a follow-up #433, usage-attribution-390), touching `internal/console/server.go`, `view.go`, `fleets.go`, `internal/registry`, the census chain | Line refs and the census head shift again after the merge | Merge origin/main before Task 1; re-read the line refs below after the merge |
| X.2 | all | Plan 3 D8: "Plan 4 depends on Group W" | Tasks 1-5a use no worker, release or `carlos run` code; Task 12 cut does not touch them | None | State in Plan 4's header that Tasks 1-5a depend on Group A only; W stays a dependency of Task 6 (D3) and the sample |
| X.3 | all | (implicit) creates must pass Plan 3's record guards | `runtimeFixed` admits any create (`len(prior)==0`, provision/runtime.go:130); lifetime write-backs keep runtime and region; `checkKindUnchanged` (hostsused.go:236) only judges rewrites; `UpsertUnlessRootfs`/`SetPlacement`/`Upsert` region rule are registry-side and reached only by reconcile and place | No change needed | None; note it so the implementer does not add guards |
| 1.1 | 1 | `Config` at server.go:476, `ReservePlatformDomains` :625-634; `applyMovesSwitch` call :463, def :1525 | `Config` :483, `ReservePlatformDomains` :652-661; call :569, def :1769 | Line drift only | Update refs |
| 1.2 | 1 | Interfaces: anything else "after `strings.TrimSpace`" errors; test table has `" 1 ": true` | D6 and the box's `singleTenant` (internal/host/rootfsplacement.go:304) accept exactly `""`, `"0"`, `"1"`, no trim; `" 1 "` is off on the box | A console with `" 1 "` allows unplaced rootfs creates every box refuses: the exact split Review Focus 5 exists to prevent | No trim. Move `" 1 "` (and `"1 "`) to the must-error list |
| 1.3 | 1 | (none) | Boxes get the variable via `internal/hostenv` (hostenv.go:78); the console reads its own environment | An operator can set one side only | Task 11 / roll note: set it in the console's env and every box's host.env together |
| 2.1 | 2 | D1: `AppKind` reads "the newest readable, valid release among the 20 newest" | `AppKind` lists every version (`VersionCandidates(..., math.MaxInt)`, release/rootfs_ship.go:58) | One full release listing per create of a rootfs or unfixed app; correct, slightly costlier | Fix the text; no code change |
| 2.2 | 2 | `release.Channel` :1238, `GetManifest` :710, `staticHeadRefusal` :1838, `consoleRegistry.GetFleet` view.go:518, `LoadBoxes` :150, `BoxStale` :137, `homeRegionIn/Out` :306/:322 | :1343, :815, apiinstances.go:2101, view.go:533, fleet.go:151, :138, apiinstancemove.go:319/:335 | Drift only | Update refs |
| 2.3 | 2 | `rootfsPlacementRefusal` reads `FleetPlacement`, `GetFleet`, compares `Account` | plans-caps 3b already has `ownsFleet(reg, acct, placement)` (plancaps.go:508), the same predicate | Two copies of the ownership rule | Call `ownsFleet` after the pool and single-tenant arms |
| 2.4 | 2 | `GetFleet` error: "502 with the existing text could not check the fleet (fleets.go:606)" | That sentence is at fleets.go:620 and answers 500 | Status mismatch with the existing door | Say 500 (match the place door) or keep 502 on purpose and say so |
| 2.5 | 2 | `rootfsOnOwnBoxes` for plans-caps 3b, "not built"; section "What Plan 3b of plans-caps must honour" | 3b is merged: `checkAlwaysOnCreate`/`checkAlwaysOn`/`onOwnBoxes` (plancaps.go:402-506) refuse never-sleep sidecars only, never an instance create; 4c's awake ceiling applies only when the entry hibernates (activator.go:5132), so residents skip it | `rootfsOnOwnBoxes` and `TestRootfsOnOwnBoxes` have no caller; the section is stale | Drop `rootfsOnOwnBoxes` from this slice; rewrite the section as "checked: 3b and 4c leave always-on rootfs instances alone" with these refs; keep `TestRootfsCreateUnderPlansMintsAlwaysOn` |
| 2.6 | 2 | `rootfsReadyRefusal` counts any fresh heartbeat under `fleets/<f>/status/boxes/` (single tenant: any platform box in the region) | Detached fleet boxes keep a fresh heartbeat for up to 15 min; `loadFleetPage` joins heartbeats with `ListFleetBoxes`; single-tenant region boxes may be dedicated-pool only (`CARLOS_POOLS`, now with `@shared`) | An advisory pass for a box that never takes the row (the box still refuses with RFS-2) | Count only labels `ListFleetBoxes` reports active; on single tenant, only boxes that serve the shared pool if the snapshot says so; otherwise accept and note |
| 2.7 | 2 | C05/C06 ("fact"): a box can "once it runs a platform release with rootfs support, on the nested layout, and has passed its rootfs check" | `rootfs_ready` = `host.RootfsBoxReady`: claim control off, nested, probe passed, **overlap swaps on** (rootfsplacement.go:95-127) | A box without `CARLOS_SWAP=overlap` stays refused after the user does what the sentence says | Revised C05/C06 to Paul naming overlap deploys (and claim control if Paul wants it); a fact row whose fact changed goes back per the plan's own rule |
| 2.8 | 2 | C06 `<region>` = `s.homeRegionOut(region)` "the home region's name" | `homeRegionOut` returns a code (apiinstancemove.go:335); main's region sentences use `offlineName`/`placeOf` for names | The sentence shows a code where its siblings show a name | Use the same name helper the other region refusals use |
| 2.9 | 2-5 | New fixtures: `shopManifest()` = `titoManifest()` renamed; `fixtureAccount(t, fx, "bab")`; `createFleet`, `createFleetAs`, `refStatus`, `shipRootfsRelease`, `writeFleetBox` | `shopManifest(app, domain)` exists (remoteinstances_test.go:57, Pool "shop"); `titoManifest()` has Pool "tito" and Seed; `fixtureAccount(fx)` exists (accountfleet_test.go:61); `instanceFixture` creates only app `titogo` in the store | Redeclaration compile errors; every rootfs create on the fixture refuses C02, and `validateRuntime` refuses the pool; `shop` fails `instanceGate` without a store row | Name it `rootfsShopManifest()` with Pool "", no Seed, Domain `example.com`; use `fixtureAccount(fx)`; `fx.st.CreateAppIn(OpsAccountID, "shop", ...)` before `enableInstances`; reuse `placeKindWorld`, `placeRootfsWorld`, `putKindMarker`, `failGetStore` (rootfs_move_test.go, seedmove_test.go) and `rootfsShipFixture` (apiship_rootfs_test.go:36) |
| 3.1 | 3 | `handleAPIInstanceCreate` :987; `seeded` :1073; `placed` :1205; `region` :1238-1331; `probeRec` :1305; `staticHeadRefusal` :1417-1420; literal :1421; `ValidateShape` :1523; `PrepareInstance` :1612 | :1192; :1285; :1417; :1440-1540; :1517; :1629-1632; :1633; :1743; :1851 | Drift only | Update refs |
| 3.2 | 3 | Step 1: when `head.Unfixed`, `defer s.lockApp(acct.Sqid, app)()` at the rootfs block, held to the handler's return; "if something along the create path takes it, stop and report" | Every record writer takes `lockApp` itself: `createRecordMarked` (hostsused.go:561), `createRecordWithLifetime` via `withAppHost` (lifetimes_create.go:45), the seed and import doors through the same two (recordlock.go, #407; Task 13 01f06913). `keyedLocks` is a plain `sync.Mutex` (applocks.go). `planLock` takes the account lock at apiinstances.go:1817, after the block, against the "account before app" order (applocks.go:56) | The create blocks forever on its own lock (every create of an app with no release); lock-order inversion with `/new-temporary` and `restoreApp`. The plan's stop condition is met | No lock at the door. Pass the door's `head.Unfixed` to the writer; inside its existing `lockApp`, before the create-only put, re-read `release.EstablishedKind`; if it now says rootfs, refuse with the existing 502 "could not create the instance — try again" and write nothing (the retry reads the marker and mints rootfs). The same check runs for seed and import, which share the writers. The record-write witness (record_write_lock_test.go) already proves every console record write holds the lock. Both interleaving tests keep their outcomes; `TestCreateDuringAnUnpublishedFirstRootfsShipMintsRootfs` reads the marker before any lock |
| 3.3 | 3 | Stamp `Runtime`/`Hibernate` after the literal; nothing about HA | After the seed hand-offs the door sets `rec.HA = s.shouldStampHA(rec)` (apiinstances.go:1841; seedmove.go:44: instance kind, no role, region in `CONSOLE_HA_REGIONS`, "" = home); `validateRuntime` does not refuse HA | On a single-tenant deployment with an HA home or explicit region, a rootfs record is born HA, against C7 (one box per instance). Fleet placements are never HA | `shouldStampHA` returns false when `rec.Runtime != ""` (console only, no census card), with a test on a single-tenant HA region |
| 3.4 | 3 | Stamp by hand: `rec.Runtime = provision.RuntimeRootfsV1; rec.Hibernate = &h` | Plan 3 built `provision.RuntimeFromManifest(m)` (provision/runtime.go:24) as the mint helper; a marker-only head has no manifest | Two mint spellings | Keep the direct stamp (the marker path needs it) and cite `RuntimeFromManifest` as the rule it mirrors, or add `RuntimeFromKind(release.AppKindInfo)` beside it (provision is in the root binary: census card) |
| 3.5 | 3 | `TestRootfsCreateRefusals` "replica" case on `readyApp` (fleet placed): 422 C10 | A fleet-placed app's replica is refused first by the existing 400 (apiinstances.go:1530) | Test fails; C10 is reachable only on an unplaced app | Run the C10 case on an unplaced app (single tenant, ready platform box), or on the shared deployment unplaced, where C10 precedes C01 by the block's order |
| 3.6 | 3 | "This plan adds no launch path, so it says nothing new about a box with armed claim control" | With `cfg.HostClaim`, `chooseCreateFirst` (nocapacity.go:247) picks a box from `PlaceableBoxes` (no rootfs readiness), and `beginClaimCreate`/`finishClaimCreate` (claim_create.go) write the record without `lockApp` | The first-kind boundary does not hold on a claim console; claim-armed boxes publish `rootfs_ready` false (RFS-2-C06), so C05/C06 refuses rootfs creates there anyway | Accept and state it (claims shelved); or refuse an unfixed create under `HostClaim` while a rootfs first ship can race. Recommend accept + note |
| 3.7 | 3 | (none) | Nearest-region: once the hostname history is active, a data create must name an examined fleet (`hostsTargetRefusal`, hostsused.go:197; also `apps create --place`) | A fleet created after activation refuses every create until the history is completed | Ops/Task 11 note only; the dev switch is off today |
| 4.1 | 4 | `rootfsPlaceRefusal`: same target is a no-op (200), clearing refuses C03, a move with instances refuses C04, single tenant clears with 200; Review Focus 2 | Paul's Task 13 round-3 ruling (5ed99f60): `placeAppTarget` refuses any app whose `EstablishedKind` is rootfs with RFS-3-C24 (`rootfsPlaceWords`, seedmove.go:171), under `lockApp`, before the claim branch, on every deployment, same target included (fleets.go:632-654); `SetPlacement` refuses runtime rows (`ErrRuntimePlacement`); `TestPlaceRefusesARootfsKindApp` (rootfs_move_test.go:444) pins it | Task 4 as written contradicts a ruling; 5 of its 7 tests would fail | Cut Task 4's code and `rootfsPlaceRefusal`. Keep only door witnesses not yet covered: the browser flash (`handleAppPlace`, C24) and C24 before `claimResponseUnavailable` with `HostClaim` on. Strike RFS-4-C03 and C04 (`rootfsCopyStruck`). Delete Review Focus 2 |
| 4.2 | 3/4 | C01: "... place it on one of your fleets first with carlos apps place" | C01 fires only when the head is rootfs, which is exactly when `apps place` refuses (C24, whose words talk about instances even when there are none). `apps place` is also cut once the hostname history is active (fleets.go:584-595) | A user who shipped before placing follows C01 into C24; the only remedy is a new app made with `carlos apps create <name> --place fleet/<f>` before its first ship | Revised C01 to Paul, e.g. "<app> is a rootfs app, and a rootfs app runs only on boxes your account owns. a rootfs app is placed when it is made: create a new app with carlos apps create --place fleet/<name> and ship to it". Optionally a C24 variant for the no-instance case (Paul's call) |
| 5.1 | 5 | Slot error mapping: `EstablishedKind` error 502 C08; `EstablishFirstKind` conflict 409, "another error is the existing 502" | The rootfs door already answers a kind check it could not make as 503 RFS-1-C79 `shipKindUnchecked` ("could not check this app's releases. nothing was shipped. try again", apicli.go:1742) via `shipKindRefusedAtPublication` (apiship_rootfs.go:144), which also maps both conflicts | Two sentences and statuses for one failure at one door; C08 does not say nothing was shipped | In the slot, route every `EstablishedKind`/`EstablishFirstKind`/record-list error through `shipKindRefusedAtPublication` (C79, 503). C08 stays a create-door row |
| 5.2 | 5 | Count with `provision.ListRecords` (`instanceListMax`) | `ListRecords` skips unreadable records and truncates at max (provision.go:3043); Task 13's `placeRecords` uses `ListRecordsStrictJudged` with no cap (seedmove.go:96) | An unreadable or 501st binary record goes uncounted, the marker is written, and that record can never serve (permanent, §5.0) | Use `placeRecords`; any unreadable record refuses (C79), fail closed |
| 5.3 | 5 | The check sits in the slot after the image is spooled | The slot runs after up to 2 GiB is uploaded and spooled (`apiShipRootfsReadDeadline`) | The user uploads for minutes, then is told to delete instances | Optional: an advisory, lock-free copy of the rule beside the pre-body `CheckShipKind` in `handleAPIShip`; the slot's check stays authoritative |
| 5.4 | 5 | `createInstance(t, fx, token, host)`, `deleteInstance(...)`, `shipRootfsThroughTheDoor` | `createInstance(t, fx, token, body)` (apiinstancesprivatestore_test.go:59, app `titogo`), `deleteInstance(t, fromFixture, host)` (apiinstanceimport_test.go:1556) exist; `rootfsShipFixture` exists | Redeclaration errors | New names (`createShopInstance`, `deleteShopInstance`); build the ship helper on `rootfsShipFixture` |
| 5a.1 | 5a | Witness: `fleetOwnerCheck(store, "home", time.Now)("bab")`; "if importing internal/host cycles, decode by hand" | Signature is `func(ctx, acct)` since Plan 3 Task 7 (rootfsplacement.go:225), and it is unexported; `internal/host` does not import `internal/console` (no cycle), but a console test cannot call an unexported host function at all | The witness does not compile as written | Take the plan's fallback: read with `release.GetQualified`/`Get` and decode exactly as `fleetOwnerCheck` does, with a comment naming it. Exporting a shared reader touches `internal/host`, which another implementer is editing: coordinate first |
| 5a.2 | 5a | Census entries layered on `rootfsApps1WriteCensusInventory`, `PROPOSED-rootfs-apps-4`, added to Task 10's #280 proposal | `TestPlan9B8RecordWriteCensus` (plan9_b8_census_test.go:360) still walks every package, console included; its head is `nearestRegionBWriteCensusInventory` on the branch and `operatorPagesWriteCensusInventory` on main. Census C2 (7c9e9d6a): cards only for packages the root binary compiles; `internal/hostops` is one (`go list -deps .`), `internal/console` is not | Wrong base function; a needless #280 proposal for console sites; the classifier change would miss its card | Layer the B8 entries on whatever head exists after merging main; no #280 rows for console sites; put the `hostops` classifier into gate A's `census-propose NAME=rootfs-apps-3` |
| 5a.3 | 5a | `classifyFleetOwner` admits Put and Delete; `deleteFleetOwner` written, no caller | No fleet delete door exists | A reviewed delete path in a root-binary classifier with nothing using it | Put only; leave `deleteFleetOwner` and the Delete arm to the fleet-removal change (refuse up front) |
| 5a.4 | 5a | "beside the other one-shot backfills `cmd/console/main.go` runs after the registry opens" | No such group: the console opens the registry per request (`openRegistry`); the only nearby backfill is the mail user boundary (main.go:617) | The implementer has no place to copy | Start `backfillFleetOwners` in a goroutine after `console.NewServer` (main.go:574) with a bounded context; a no-op when `Releases` is nil or `Registry` is "" |
| 5a.5 | 5a | Repaired retry answers "exactly as a fresh create does (200, `fleetView` of the stored row)" | A fresh create renders `Boxes: []`; a repaired row may have boxes added since | The repair answer can under-report boxes | Build the view from `ListFleetBoxes`, or say the repair answer shows no boxes |

Line refs checked and unchanged: `handleAPIFleetNew` fleets.go:156, `CreateFleet` :211, the 500 sentence :214, the 409 :217; `registry.CreateFleet`/`GetFleet`/`ListFleets` fleets.go:183/211/230; `release.FleetOwnerKey`/`FleetOwner` release.go:176-185; `release.EstablishedKind`, `EstablishFirstKind`, `AppKindMarkerKey`, `KindConflictError`, `HibernateConflictError` in rootfs_ship.go; `BoxMetrics.RootfsReady` (snapshot.go:643); the slot comment in `shipRootfsParts` (apiship_rootfs.go:291); `doorRefusal{Status, Msg}` (domainattach.go:74); all RFS-4-C01 to C11 are approved in the deck and listed in `rootfsCopyIDs`.

#### (a) Rootfs app end to end on a dev fleet box after Tasks 1-5a

No code is missing for a rootfs instance to be served on a fleet box. Group A runs it: the N1 start and swap, Task 7's admission, Task 8's residency and the D7 placeholder database. Task 3 mints the record, and Task 5a writes the owner record the box checks. What the operator still needs:

1. Order. `carlos fleets new home` (5a writes the owner record; existing fleets need a console restart for the backfill). Then `carlos apps create shop --place fleet/home` **before** the first ship: once the app's kind is rootfs, `apps place` refuses (Task 13). Then the operator enables instances with a manifest that has no pool.
2. `carlos ship --rootfs --processes processes.json` (Plan 1), then `carlos promote`. Ship does not move a channel (ship_rootfs.go:254-297), and the create reads the channel head.
3. `carlos instances create shop --host ...` mints `rootfs-v1`, always on, after the readiness check passes.
4. The box needs v0.29.0 (Group A plus this slice), the nested layout, `CARLOS_SWAP=overlap` with generations, claim control off and a passed rootfs probe. Bootstrap issue #416 (`/run/carlos-control` owned by root:root after a fresh offcloud bootstrap) shows no fix in the git log; expect a hand fix on a fresh box. Paul's go also requires Plan 2 Task 10's instance checks (4.x, 5.x) on dev.
5. The Rails 8 image is the operator's own until Tasks 8-9: arm64, Puma bound to `unix://$CARLOS_SOCKET` (no Thruster on TCP), `db:prepare` inside the `web` command (no Group R), the primary database at `CARLOS_DB` with Solid Cache, Queue and Cable in it or under the writable instance directory, and Solid Queue inside Puma (Group W is not built: a declared worker is logged and not run).
6. Not blockers: `carlos instances list` shows no runtime yet (Task 6); `carlos run` is refused (Task 12 cut, R7). Prove it from the app's pages and `carlos logs`.
7. Merge path: Task 15's console floor (in progress), gate A, the whole-branch review, the census, release v0.29.0, then roll dev boxes before the dev console.

#### (b) Second ship: N1 overlap swap with no downtime

By design, yes. A second rootfs ship with the same hibernation, plus a promote, makes the box's rollout scheduler start the new generation's `web` on its own socket and wait up to 120 s for health. It then moves the canonical link and drains the old generation (N1, `TestOverlapSwapStartsTheRootfsGeneration` in internal/activator/rootfs_staged_test.go). `rootfs_ready` already requires overlap swaps, so a ready box always overlaps. Caveats:

- Without Group R, migrations run in the new `web`'s boot while the old one still serves the same SQLite file, so they must be backward compatible (spec §5.2). A `db:prepare` that fails stops the new generation becoming healthy, and the old one keeps serving.
- Workers are not handed over until Group W is built.
- The swap has been proven only through `fakeControl` and the control-handler harness, never on a real box.

Add a timed second ship under continuous requests to the dev re-run (Plan 2 Task 10 / Plan 4 Task 11) before calling it zero downtime.

#### (c) Tasks that need a per-task security review (AGENTS.md rule 3)

- **Task 3:** a tenancy gate at the instance door. It mints a permanent runtime and hibernation (§5.0) and decides own-boxes placement, and it is where the first-kind lock boundary must hold without deadlocking (row 3.2). The born-HA interaction (row 3.3) belongs to it too. Review Task 2's pure functions in the same pass.
- **Task 5:** a concurrency boundary over production storage. The kind marker and the record count decide permanently whether a record can ever serve, and the race tests run under `-race`.
- **Task 5a:** a new bucket key that is the fleet box's only ownership proof for rootfs starts, and a classifier family in a root-binary package (census card). The retry repair path must not become a cross-account oracle or writer.
- **No per-task review:** Task 1 (a parse and a field; fix row 1.2) and Task 4 (tests only after row 4.1). The whole-branch review covers both.

## What Plan 3b of plans-caps must honour (spec §5.6, last paragraph)

Plans-caps Plan 3b (never-sleep refusals, `docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md` §5.2) is not built. When it is:

1. Its refusal of "any member-reachable path that yields an always-on route" must not refuse a rootfs instance on its own boxes. The test is `(s *Server) rootfsOnOwnBoxes(reg consoleRegistry, rec provision.Record) (bool, error)` from Task 2: true means exempt. The `daemon` capability and `SidecarManifest.Hibernate = false` refusals are unaffected.
2. Plans-caps Plan 4's continuous-awake ceiling and awake-hours throttle must skip the same rows. A customer's own box costs Carloku nothing idle.
3. The box's plans idle hook (`planIdleFor`, `internal/host/plans_pass.go:136`, installed through `SetIdleFor`, `internal/activator/activator.go:5464`) never reaches an always-on row, because an always-on row has no idle clock (Plan 3). Nothing changes there.
4. The running-things cap (`checkRunningThings`, `internal/console/plancaps.go:82`) counts rootfs instances like any instance. That is a count, not a never-sleep refusal, and stays.
5. Task 3's `TestRootfsCreateUnderPlansMintsAlwaysOn` pins today's door. Plan 3b must keep it green.

## Global Constraints

- R1: rootfs apps run only on boxes the customer owns. On a shared deployment that is a fleet box of the owning account (`CARLOS_REGION=fleet/<name>`); on a single-tenant deployment any box. Dedicated pools never qualify in v1 (spec §5.7, B1-1).
- The console check is for a clear message; the box check (Plan 2) is the one that counts. A console refusal never replaces a box refusal, and no box-side behaviour changes here.
- Kind and hibernation are fixed at creation (spec §5.0, B1-2): a record is minted with `Runtime "rootfs-v1"` and an explicit `Hibernate` (`*bool`) only when the creating release is a rootfs release, and nothing in this plan writes either field afterwards.
- R5: always-on unless the creating release's manifest says `"hibernate": true`.
- Moves refuse rootfs rows in v1 (spec §5.5), so re-placing a rootfs app that has instances is refused.
- Every `carlos` command is designed for a user with no access to the underlying infra (AGENTS.md:49-53). Every refusal says what the user can do with `carlos` commands alone.
- Test names: new tests use the app `shop`, hosts under `example.com` and the fleets `home` and `away`. Where an existing fixture seeds a tenant-named app (`instanceFixture` seeds `titogo` with `titoManifest()`), a new test enables its own `shop` app on that fixture (`enableInstances(t, fx, "shop", shopManifest())`, `shopManifest()` being `titoManifest()` with the name changed, added to `rootfs_test.go`) and never names the tenant's app or hosts.
- Copy: every user-facing string is a row of the series deck (`docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`) approved by Paul before a task writes it. A task that writes a row adds its id to `rootfsCopyBuilt` (D5) in the same commit. In Go a row is one string literal or one `fmt.Sprintf`/`fmt.Errorf` format with `%s`/`%d` where the row has `<placeholder>`. In docs a row is one line of the page. No em dashes. Console and CLI sentences are lower case after a full stop, as the run deck's are. Neutral names only: `shop`, `home`, `k3x`, `example.com`.
- Rows whose facts depend on Plans 1 to 3 (marked "fact" in the string table) are re-checked against the merged code before the task that writes them. A row whose fact changed goes back to Paul as a revised row.
- New docs pages are listed in `docs/site/nav.json`; fenced `carlos` verbs must be real (`internal/docsite` `TestFencedCarlosCommandsAreReal`); `/docs` links must resolve. The corpus reaches carloku.com only after `carlosframework/website` re-syncs.
- CI cross-compiles darwin, windows and linux-arm64. This plan adds no syscalls.
- Tests run locally only for touched packages, with `-run`; CI runs the full suite. Leave `GOCACHE` at its default. Socket tests need `TMPDIR=/tmp/g`; the local gate may need `GOFLAGS=-buildvcs=false`.
- Production-wired witnesses: console refusals are tested through the real HTTP fixture (`instanceFixture`, `rawReq`), not by calling helpers with hand-built inputs.
- No new console table, worker, route or operator door. One new bucket key, the fleet owner record (`release.FleetOwnerKey`, D7), with its `hostops` classifier family and record-write census entries (Task 5a). A change under `internal/console` or `cmd/console` may re-pin the plan14 root-read overlay (Task 10).
- New infra, even on dev, needs Paul's scoped approval first (AGENTS.md:55-82). Roll order: dev boxes, then the dev console, then the check.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. An app whose channel pointer cannot be read (a stale signature, a bucket error) but whose history holds rootfs releases must still be minted rootfs, never binary: a binary record for a rootfs app is permanent (§5.0) and never serves. Test in Task 2, `TestRootfsHeadFallsBackToHistory`.
2. Re-placing a rootfs app onto the fleet it is already on must succeed as a no-op even with instances, while clearing its placement on a shared deployment must refuse before the claim branch starts an operation. Tests in Task 4, `TestPlaceRootfsSameTargetIsANoOp` and `TestPlaceRootfsRefusesBeforeTheClaim`.
3. A ready box that is stale, or ready on another fleet of the same account, or on another account's fleet, must not satisfy the readiness check for this placement. Test in Task 2, `TestRootfsReadyCountsOnlyFreshBoxesOfThePlacement`.
4. A worker report from a fleet box naming a host of another account or app must never appear in this app's list. Test in Task 6, `TestInstanceListWorkersStayInTheirTenant`.
5. `CARLOS_DEPLOYMENT_SINGLE_TENANT=true` (or any typo) must stop the console at boot, not run it as a shared deployment the box disagrees with. Test in Task 1, `TestParseSingleTenant`.

---

## File structure

| path | responsibility |
|---|---|
| `internal/console/server.go` | `Config.DeploymentSingleTenant` |
| `cmd/console/main.go` | `parseSingleTenant`, `applySingleTenant`, wiring |
| `cmd/console/singletenant_test.go` | the parse table and the wiring check |
| `internal/console/rootfs.go` | `rootfsHead`, `rootfsHeadFor`, `rootfsPlacementRefusal`, `rootfsOnOwnBoxes`, `rootfsReadyRefusal`, `boxRootfsReady`, `rootfsPlaceRefusal`, `firstRootfsShipRefusal`, the refusal strings |
| `internal/console/rootfs_test.go` | fixtures (`shipRootfsRelease`, `writeFleetBox`) and the door tests of Tasks 2 to 5 |
| `internal/console/fleetowner.go`, `fleetowner_test.go` | `writeFleetOwner`, `deleteFleetOwner`, `backfillFleetOwners` (D7, Task 5a) |
| `internal/hostops/` (classifier), `internal/provision/rootfs_apps_4_census_test.go` | the fleet owner key's classifier family and record-write census entries (Task 5a) |
| `internal/console/apiinstances.go` | create-door wiring; `rolloutView.Workers` |
| `internal/console/fleets.go` | `placeAppTarget` wiring |
| `internal/console/apiship_rootfs.go` | the first-rootfs-ship refusal and the first-kind boundary, in Plan 1's `shipRootfsParts` slot (Task 5) |
| `apimode.go`, `instances_cli.go` | `Runtime`, `Hibernate`, `Workers` decoding; `runtimeCell`, `workersCell`, `instanceRuntimeLine`; the columns |
| `instances_rootfs_test.go`, `rootfs_instances_e2e_test.go` | the CLI cells and the through-the-console witness |
| `docs/site/rootfs.md`, `rails.md`, `laravel-and-django.md`, `nav.json`, `cli.md` | the docs |
| `internal/docsite/fences_test.go`, `internal/docsite/rails_sample_test.go` | fence languages; the guide-equals-sample check |
| `examples/rails-shop/` | the sample app |

### Where the sample app lives, and why

`examples/rails-shop/` in this repository, outside every Go package (it holds no `.go` file, so `go build ./...`, `go vet` and `gofmt -l .` never see it).

- The guide quotes the sample's files. In the same repository a docsite test (Task 9) fails the gate when the two drift, which is the drift `internal/docsite` already exists to catch. A separate repository could only be checked by hand.
- The guide links to it from the corpus the website vendors, and the platform release that teaches rootfs apps is the one the sample is proven against.
- The cost: a `Gemfile.lock` in the platform repo. Aikido scans the repository (`security-review-aikido`), so Ruby advisories against the sample will appear in the platform's feed. They are the sample's, not the platform's, and are ignored there by path. If Paul prefers a separate repository, only Task 9's drift test is lost; Tasks 8 and 11 are unchanged apart from the path.

---

### Task 1: The single-tenant deployment setting

**Files:**
- Modify: `internal/console/server.go:476` (`type Config struct`), beside `ReservePlatformDomains` (`:625-634`)
- Modify: `cmd/console/main.go`: after `applyMovesSwitch(&cfg, os.Getenv)` (`:463`); new functions after `applyMovesSwitch` (`:1525`)
- Create: `cmd/console/singletenant_test.go`

**Interfaces:**
- Consumes: the `TestServeAppliesTheMovesSwitchFromTheEnvironment` AST pattern (`cmd/console/movesswitch_test.go:41`).
- Produces:
  - `console.Config.DeploymentSingleTenant bool`: true means every box of this deployment belongs to one customer (spec §5.7). Operator-only: no door reads or writes it except through `rootfsPlacementRefusal` and `rootfsOnOwnBoxes`.
  - `const singleTenantEnv = "CARLOS_DEPLOYMENT_SINGLE_TENANT"` in `cmd/console`.
  - `func parseSingleTenant(v string) (bool, error)`: `""`, `"0"` false; `"1"` true; anything else (after `strings.TrimSpace`) an error.
  - `func applySingleTenant(cfg *console.Config, getenv func(string) string) error`.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseSingleTenant(t *testing.T) {
	for v, want := range map[string]bool{"": false, "0": false, "1": true, " 1 ": true} {
		got, err := parseSingleTenant(v)
		if err != nil || got != want {
			t.Errorf("parseSingleTenant(%q) = %v, %v; want %v", v, got, err, want)
		}
	}
	// The box reads only 1 (D6). A console that took "true" as on would
	// allow creates every box refuses.
	for _, v := range []string{"true", "yes", "on", "2", "false"} {
		if _, err := parseSingleTenant(v); err == nil {
			t.Errorf("parseSingleTenant(%q) accepted", v)
		}
	}
}

func TestApplySingleTenantReadsOnlyItsVariable(t *testing.T) {
	var cfg console.Config
	err := applySingleTenant(&cfg, func(k string) string {
		if k != singleTenantEnv {
			t.Fatalf("read %q", k)
		}
		return "1"
	})
	if err != nil || !cfg.DeploymentSingleTenant {
		t.Fatalf("DeploymentSingleTenant = %v, %v", cfg.DeploymentSingleTenant, err)
	}
}
```

Plus `TestServeAppliesTheSingleTenantSetting`: the moves-switch AST test's shape, asserting `serve()` calls `applySingleTenant(&X, os.Getenv)` before `console.NewServer(X, ...)` and that a non-nil error reaches `log.Fatal`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./cmd/console/ -run 'TestParseSingleTenant|TestApplySingleTenant|TestServeAppliesTheSingleTenant' -count=1`
Expected: FAIL, `undefined: parseSingleTenant`.

- [ ] **Step 3: Implement**

Add the field with a doc comment naming the spec section and saying the box reads the same variable from host.env. In `serve()`, `if err := applySingleTenant(&cfg, os.Getenv); err != nil { log.Fatal(err) }` right after `applyMovesSwitch`. The error text is a boot diagnostic (`console: CARLOS_DEPLOYMENT_SINGLE_TENANT %q: want 0 or 1`), not a deck row (copy review covers human text only).

- [ ] **Step 4: Run to verify they pass**

Run: the Step 2 command. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/server.go cmd/console/main.go cmd/console/singletenant_test.go
git commit -m "console: CARLOS_DEPLOYMENT_SINGLE_TENANT, the operator's one-customer declaration (rootfs spec §5.7)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: What the creating release says, and where a rootfs row may run

**Files:**
- Create: `internal/console/rootfs.go`, `internal/console/rootfs_test.go`

**Interfaces:**
- Consumes: `release.Channel` (`internal/release/release.go:1238`), `release.GetManifest` (`:710`), Plan 1's `release.EstablishedKind` (D1), Plan 1's `Manifest.Kind == "rootfs"` and `Manifest.Hibernate`; `registry.FleetPlacement`, `consoleRegistry.GetFleet` (`internal/console/view.go:518`); `status.LoadBoxes` (`internal/status/fleet.go:150`), `status.BoxStale` (`:137`), `status.SnapshotPeriod`, `release.NewPrefixStore`; `(s *Server).homeRegionIn` / `homeRegionOut` (`internal/console/apiinstancemove.go:306,322`); `doorRefusal` (`internal/console/domainattach.go:74`); Plan 3's `provision.Record.Runtime` and the constant for `"rootfs-v1"` (written here as `provision.RuntimeRootfsV1`).
- Produces (all in `rootfs.go`):
  ```go
  type rootfsHead struct {
  	Rootfs    bool   // the creating release is a rootfs release
  	Hibernate bool   // its manifest's opt-in (spec §5.0, R5)
  	Version   string // the release it was read from
  	Unfixed   bool   // no release and no kind marker: no first ship has fixed the app's kind yet (Astra R2 finding 2); Rootfs is false
  }
  func (s *Server) rootfsHeadFor(ctx context.Context, sqid, app, channel string) (rootfsHead, *doorRefusal)
  func (s *Server) rootfsPlacementRefusal(reg consoleRegistry, acct *Account, app, placed, pool string) *doorRefusal
  func (s *Server) rootfsOnOwnBoxes(reg consoleRegistry, rec provision.Record) (bool, error)
  func (s *Server) rootfsReadyRefusal(ctx context.Context, placed, region string) *doorRefusal
  func boxRootfsReady(b status.Box) bool
  ```
  and the refusal formats, one `const` per row: `rootfsNotOwnBoxesMsg` (C01), `rootfsPoolMsg` (C02), `rootfsFleetNotReadyMsg` (C05), `rootfsRegionNotReadyMsg` (C06), `rootfsReadyUnreadableMsg` (C07), `rootfsReleasesUnreadableMsg` (C08). Tasks 3 to 5 add their own.

`rootfsHeadFor`'s order (the algorithm the tests pin):

1. Read the channel pointer and, when it names a version, that manifest. Kind is per app (§5.0), so a readable head answers alone: `{Rootfs: m.Kind == "rootfs", Hibernate: m.Hibernate, Version: v}`. Two reads, the same as `staticHeadRefusal` (`apiinstances.go:1838`).
2. On no pointer, an empty version, or ANY pointer or manifest read error, fall back to `release.EstablishedKind` (the release history, then the kind marker). A failed head read never decides "binary" by itself (Review Focus 1).
3. `EstablishedKind` error: `&doorRefusal{http.StatusBadGateway, rootfsReleasesUnreadableMsg}` (C08). `Kind == ""`: `rootfsHead{Unfixed: true}` (no first ship yet: Task 3 rechecks under the first-kind boundary). `Kind` binary or static: `rootfsHead{}` (binary, today). `Kind == "rootfs"`: `{true, info.Hibernate, info.Version}`, whether it came from a manifest or from the marker of a first ship still publishing.

`rootfsPlacementRefusal` (spec §5.7, the ownership half of the box predicate, `host.OwnBoxAllowed`, mirrored; Plan 3 D6's no-pool rule first, D9): `pool != ""` → 409 C02; `DeploymentSingleTenant` → nil; `placed == ""` → 409 C01; `registry.FleetPlacement(placed)` not ok, or `GetFleet` nil or `Account != acct.Sqid` → 409 C01; `GetFleet` error → 502 with the existing text `"could not check the fleet"` (`fleets.go:606`, already shipped, not a new row). Otherwise nil.

`rootfsOnOwnBoxes`: false unless `rec.Runtime == provision.RuntimeRootfsV1`; then true when `DeploymentSingleTenant`, or when `rec.Region` is `fleet/<f>` and `GetFleet(f).Account == rec.Account`.

`rootfsReadyRefusal`: the candidate boxes are the fleet's (`status.LoadBoxes(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+f+"/"))`) when `placed` is a fleet, else the platform's (`status.LoadBoxes(ctx, s.cfg.Releases)`) whose `s.homeRegionIn(b.Region) == region`. One fresh (`!status.BoxStale(b, now, status.SnapshotPeriod)`) box with `boxRootfsReady(b)` is enough. None: 409 C05 with the fleet name, or C06 with `s.homeRegionOut(region)` (the home region's name when `region == ""`). A load error: 503 C07.

`boxRootfsReady`: `b.Metrics != nil && b.Metrics.RootfsReady` (D2: the box already folds nested-readiness, the probe, claim control and overlap swaps into it). The console's two checks together are the box's predicate: `rootfsReadyRefusal` is the box-local half (`host.RootfsBoxReady`, as published), `rootfsPlacementRefusal` the ownership half (`host.OwnBoxAllowed`) read from the fleet row the owner record is written from (D7).

- [ ] **Step 1: Write the fixtures and the failing tests** in `rootfs_test.go`

```go
// shipRootfsRelease ships a rootfs release of app (Plan 1's shape).
func shipRootfsRelease(t *testing.T, fx *consoleFixture, app, version string, hibernate bool) {
	t.Helper()
	m := release.Manifest{
		Schema: 1, App: app, Version: version, Kind: "rootfs", BuiltAt: "2026-10-24T10:00:00Z",
		Artifacts: map[string]release.Artifact{"rootfs-linux-arm64": {File: "rootfs.squashfs"}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}},
		Hibernate: hibernate,
	}
	if err := release.Ship(context.Background(), fx.rel, release.OpsAccount, m,
		map[string][]byte{"rootfs-linux-arm64": []byte("hsqs" + version)}); err != nil {
		t.Fatal(err)
	}
}

// writeFleetBox writes one heartbeat for a box of fleet (fleet == "" is a
// platform box in region).
func writeFleetBox(t *testing.T, fx *consoleFixture, fleet, label, region string, ready bool, at time.Time)
```

`writeFleetBox` builds a `status.Box{GeneratedAt: at, Label: label, Region: region, Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: ready}}` and writes it with `status.WriteBox` into `release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/")`, or `fx.rel` when `fleet == ""`.

Tests (each through a real fixture and real store objects):

```go
func TestRootfsHeadReadsTheChannelHead(t *testing.T) {
	fx, _ := instanceFixture(t, "code-rfs-head")
	shipRootfsRelease(t, fx, "shop", "r1", true)
	seedChannel(t, fx, "shop", "edge", "r1")
	head, ref := fx.srv.rootfsHeadFor(context.Background(), "bab", "shop", "edge")
	if ref != nil || head != (rootfsHead{Rootfs: true, Hibernate: true, Version: "r1"}) {
		t.Fatalf("head %+v, %v", head, ref)
	}
}

func TestRootfsHeadFallsBackToHistory(t *testing.T) {
	fx, _ := instanceFixture(t, "code-rfs-history")
	shipRootfsRelease(t, fx, "shop", "r1", false)
	// No pointer at all, then a pointer the console cannot verify.
	for _, ch := range []string{"edge", "broken"} {
		if ch == "broken" {
			fx.rel.Put(context.Background(), release.ChannelKey("bab", "shop", "broken"), []byte(`{"payload":"x","sig":"y"}`), "")
		}
		head, ref := fx.srv.rootfsHeadFor(context.Background(), "bab", "shop", ch)
		if ref != nil || !head.Rootfs || head.Hibernate || head.Version != "r1" {
			t.Fatalf("%s: head %+v, %v; want rootfs from history", ch, head, ref)
		}
	}
}

func TestRootfsHeadIsBinaryForBinaryAndNewApps(t *testing.T)   // kass (binary, buildFixtures): rootfsHead{}, nil; an app with no release and no marker: rootfsHead{Unfixed: true}, nil
func TestRootfsHeadReadsAnUnpublishedFirstShip(t *testing.T)   // Astra R2 finding 2: release.EstablishFirstKind of a hibernating rootfs r1 for shop, no artifact, no manifest, no pointer: {Rootfs: true, Hibernate: true, Version: "r1"}, nil
func TestRootfsHeadRefusesWhenHistoryIsUnreadable(t *testing.T) // fx.srv.cfg.Releases = listFailStore{fx.rel}: 502, ref.Msg == rootfsReleasesUnreadableMsg
```

```go
func TestRootfsPlacementRefusal(t *testing.T) {
	fx, token := instanceFixture(t, "code-rfs-place")
	createFleet(t, fx, token, "home") // POST /api/cli/fleets/bab/new
	createFleetAs(t, fx, "other@example.com", "theirs")
	reg, _ := registry.Open(fx.regPath)
	acct := fixtureAccount(t, fx, "bab")
	for _, tc := range []struct {
		single         bool
		placed, pool   string
		status         int
	}{
		{false, "fleet/home", "", 0},
		{false, "", "", http.StatusConflict},             // C01
		{false, "fleet/theirs", "", http.StatusConflict}, // C01: another account's fleet
		{false, "fleet/home", "gold", http.StatusConflict}, // C02: pools never in v1
		{true, "", "", 0},
		{true, "", "gold", http.StatusConflict}, // C02: Plan 3 D6 refuses a pooled rootfs record on every deployment (D9)
	} {
		fx.srv.cfg.DeploymentSingleTenant = tc.single
		ref := fx.srv.rootfsPlacementRefusal(reg, acct, "shop", tc.placed, tc.pool)
		if got := refStatus(ref); got != tc.status {
			t.Errorf("%+v: status %d, want %d (%v)", tc, got, tc.status, ref)
		}
	}
}

func TestRootfsReadyCountsOnlyFreshBoxesOfThePlacement(t *testing.T) {
	fx, token := instanceFixture(t, "code-rfs-ready")
	createFleet(t, fx, token, "home")
	createFleet(t, fx, token, "away")
	now := time.Now()
	writeFleetBox(t, fx, "home", "pi-1", "", false, now)                 // fresh, not ready
	writeFleetBox(t, fx, "home", "pi-2", "", true, now.Add(-2*time.Hour)) // ready, stale
	writeFleetBox(t, fx, "away", "pi-3", "", true, now)                   // ready, wrong fleet
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), "fleet/home", ""); refStatus(ref) != http.StatusConflict ||
		ref.Msg != fmt.Sprintf(rootfsFleetNotReadyMsg, "home") {
		t.Fatalf("not ready: %v", ref)
	}
	writeFleetBox(t, fx, "home", "pi-1", "", true, now)
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), "fleet/home", ""); ref != nil {
		t.Fatalf("ready: %v", ref)
	}
}

func TestRootfsReadyOnASingleTenantRegion(t *testing.T) // platform boxes: region "uk" ready, home not; "" refuses C06 naming the home region, "uk" passes
func TestRootfsOnOwnBoxes(t *testing.T)               // binary record false; rootfs on own fleet true; rootfs on another account's fleet false; any rootfs record true when single-tenant
```

`refStatus(ref *doorRefusal) int` returns 0 for nil. `createFleet`, `createFleetAs` and `fixtureAccount` are small helpers over the existing doors and store (`postJSON` to `/api/cli/fleets/<sqid>/new`; `cliToken` for a second person; `fx.srv.store` account lookup).

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/console/ -run 'TestRootfsHead|TestRootfsPlacementRefusal|TestRootfsReady|TestRootfsOnOwnBoxes' -count=1`
Expected: FAIL, `undefined: rootfsHeadFor`.

- [ ] **Step 3: Implement** `rootfs.go` with the functions and order above. The six refusal formats are rows C01, C02, C05, C06, C07, C08; add their ids to `rootfsCopyBuilt`.

- [ ] **Step 4: Run to verify they pass**

Run: the Step 2 commands. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/rootfs.go internal/console/rootfs_test.go approved_rootfs_copy_test.go
git commit -m "console: what the creating release says, and whether a placement is the account's own boxes (rootfs spec §5.0, §5.7)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: Instance create mints rootfs records, and refuses where they may not run

**Files:**
- Modify: `internal/console/apiinstances.go`, `handleAPIInstanceCreate` (`:987`): a rootfs block between `staticHeadRefusal` (`:1417-1420`) and the record literal (`:1421`); the record stamp before `provision.ValidateShape` (`:1523`)
- Modify: `internal/console/rootfs.go` (rows C09, C10)
- Test: `internal/console/rootfs_test.go`

**Interfaces:**
- Consumes: Task 2's functions; `placed` (`:1205`), `region` (`:1238-1331`), `m.Pool`, `seeded` (`:1073`), `probeRec.Role` (`:1305`), `provision.Record.DerivesPaths` (`internal/provision/provision.go:404`); `(s *Server).lockApp` (`internal/console/applocks.go:59`), the first-kind boundary (index, App kind marker).
- Produces: a record created through this door for an app whose creating release is rootfs carries `Runtime: provision.RuntimeRootfsV1` and `Hibernate: &head.Hibernate`; constants `rootfsSeededMsg` (C09), `rootfsReplicaMsg` (C10).

The block, in this order (each a refusal through `jsonError(w, ref.Status, ref.Msg)`):

1. `head, ref := s.rootfsHeadFor(ctx, acct.Sqid, app, channel)`. **The first-kind boundary** (Astra R2 finding 2): when `head.Unfixed` and the record is socket-backed, `defer s.lockApp(acct.Sqid, app)()` and read `rootfsHeadFor` again under it. The lock is held to the handler's return, so until the door has written the record (`CreateRecord`, or the claim path's `PrepareInstance` has answered) or refused; the seed and import hand-offs the create door makes (`apiinstanceseed.go:341`, `apiinstanceimport.go:172`, the console's only other writers of a socket-backed record) are inside it too. Under it, a first ship that has fixed the kind (its marker, Plan 1's `EstablishFirstKind`, taken under the same lock in Task 5) answers rootfs here even while its manifest is unpublished, and a first rootfs ship that has not reached the boundary waits for this record and then counts it (Task 5). An app whose kind is already fixed never takes the lock: its kind cannot change. Before implementing, `grep -n lockApp` along the create path below this point (the claim branch included): nothing there may take it, or the door deadlocks; if something does, stop and report rather than nest.
2. Only when `head.Rootfs` and the request is a socket-backed instance (`provision.Record{Kind: kind, Addrs: req.Addrs}.DerivesPaths()`): a static or addr-backed record of a rootfs app is not a process the platform starts, so it is minted as today.
3. `seeded` → 422 C09 (copying a database into a new rootfs instance is not in v1; the seed doors write their own records from `rec` and are not reached).
4. `probeRec.Role == "replica"` → 422 C10 (spec §2 non-goal: one box per instance).
5. `s.rootfsPlacementRefusal(reg, acct, app, placed, m.Pool)`.
6. `s.rootfsReadyRefusal(ctx, placed, region)`.

After the literal: `if head.Rootfs && rec.DerivesPaths() { h := head.Hibernate; rec.Runtime = provision.RuntimeRootfsV1; rec.Hibernate = &h }`, so `ValidateShape` (Plan 3's rules), `buildClaim` and `CreateRecord` all see it. The claim path (`hostops.PrepareInstance`, `:1612`) copies the record as it is. This plan adds no launch path, so it says nothing new about a box with armed claim control.

- [ ] **Step 1: Write the failing tests**

```go
func TestRootfsCreateMintsRuntimeAndAlwaysOn(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-rfs-create", false) // fleet home, placed, ready box, rootfs r1 on edge
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), token, `{"host":"shop.example.com","channel":"edge"}`)
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "shop", "shop.example.com")
	if err != nil || rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate {
		t.Fatalf("stored record %+v, %v; want rootfs-v1 with an explicit hibernate false", rec, err)
	}
	if rec.Region != "fleet/home" {
		t.Fatalf("region %q", rec.Region)
	}
}

func TestRootfsCreateTakesHibernateFromTheRelease(t *testing.T) // rootfsReadyFleetApp(..., true): *rec.Hibernate == true

func TestRootfsCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T) (*consoleFixture, string)
		body   string
		status int
		want   string // the deck row, formatted
	}{
		{"unplaced on a shared deployment", unplacedRootfsApp, `{"host":"shop.example.com"}`, 409, fmt.Sprintf(rootfsNotOwnBoxesMsg, "shop")},
		{"pooled manifest", pooledRootfsApp, `{"host":"shop.example.com"}`, 409, fmt.Sprintf(rootfsPoolMsg, "shop")},
		{"no ready box on the fleet", notReadyFleetApp, `{"host":"shop.example.com"}`, 409, fmt.Sprintf(rootfsFleetNotReadyMsg, "home")},
		{"seeded from a sibling", readyApp, `{"host":"shop.example.com","from":{"host":"www.shop.example.com"}}`, 422, fmt.Sprintf(rootfsSeededMsg, "shop")},
		{"replica", readyApp, `{"host":"shop.example.com","role":"replica","region":"uk"}`, 422, fmt.Sprintf(rootfsReplicaMsg, "shop")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := tc.setup(t)
			status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), token, tc.body)
			if status != tc.status || !strings.Contains(out, tc.want) {
				t.Fatalf("create = %d %s; want %d %q", status, out, tc.status, tc.want)
			}
			if _, err := provision.GetRecord(context.Background(), fx.rel, "bab", "shop", "shop.example.com"); err == nil {
				t.Fatal("a refused create wrote a record")
			}
		})
	}
}

func TestRootfsCreateOnASingleTenantDeployment(t *testing.T) // DeploymentSingleTenant true, unplaced, unpooled manifest, platform box in the home region ready: 201, rootfs-v1; the same with a pooled manifest: 409 C02 (D9)
func TestBinaryCreateIsUnchanged(t *testing.T)               // a binary head on a placed and an unplaced app: 201, Runtime "", Hibernate nil, byte-identical record keys to before (no "runtime" key in the stored JSON)
func TestRootfsCreateStaticRecordStaysPlain(t *testing.T)    // kind static on a rootfs app: no Runtime, no readiness read
func TestRootfsCreateUnderPlansMintsAlwaysOn(t *testing.T)   // a plan catalog on (fx.srv.cfg.PlanCatalog with a paid plan whose limits include fleets): 201 and *Hibernate == false; pins today's door for plans-caps 3b
func TestCreateHonoursTheMarkerOfAnUnpublishedFirstShip(t *testing.T) // Astra R2 finding 2, door half: fleet home placed with a ready box, release.EstablishFirstKind of rootfs r1 for shop and nothing else: create answers 201 and the record is rootfs-v1 with *Hibernate false; the same app unplaced answers 409 C01 and writes no record (never a binary record)
```

The setup helpers are compositions of Task 2's fixtures plus `enableInstances`, the `/place` door and `seedChannel`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/console/ -run 'TestRootfsCreate|TestBinaryCreateIsUnchanged|TestCreateHonoursTheMarker' -count=1`
Expected: FAIL, the record has no runtime and the refusals are 201s.

- [ ] **Step 3: Implement** the block and the stamp as above; rows C09, C10 into `rootfsCopyBuilt`.

- [ ] **Step 4: Run to verify they pass**, then the door's existing tests: `go test ./internal/console/ -run 'TestAPIInstanceCreate|TestRootfs' -count=1`. Expected: PASS (`TestAPIInstanceCreateRefusalOrder` unchanged: the rootfs block sits after every check it pins).

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiinstances.go internal/console/rootfs.go internal/console/rootfs_test.go approved_rootfs_copy_test.go
git commit -m "console: instance create mints rootfs records from the creating release and refuses off the account's own boxes (rootfs spec §5.0, §5.6, §5.7)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: Placement keeps a rootfs app on its own boxes

**Files:**
- Modify: `internal/console/fleets.go`, `placeAppTarget` (`:578`): one call after the target-ownership check (`:598-616`), before `placeSeedBlock` (`:622`) and so before the claim branch (`:637`)
- Modify: `internal/console/rootfs.go` (rows C03, C04)
- Test: `internal/console/rootfs_test.go`

**Interfaces:**
- Consumes: `release.EstablishedKind` (D1), `(s *Server).appPlacement` (`fleets.go:490`), `(s *Server).appInstanceCount` (`plancaps.go:264`).
- Produces: `func (s *Server) rootfsPlaceRefusal(ctx context.Context, acct *Account, reg consoleRegistry, app, target string) *doorRefusal`; constants `rootfsPlaceSharedMsg` (C03), `rootfsPlaceMoveMsg` (C04).

Order: `EstablishedKind` error → 502 C08; kind not rootfs → nil (binary and release-less apps unchanged; an app whose rootfs first ship is still publishing is rootfs here). `target == current placement` → nil (a no-op, with or without instances). `appInstanceCount > 0` → 409 C04 (moves refuse rootfs rows, spec §5.5; on every deployment). `!DeploymentSingleTenant && target == ""` → 409 C03. Otherwise nil: the target fleet's ownership was proven by the code above the call. Never `(404, "")`: that pair means the cross-account refusal to every caller.

The three doors (`handleAPIPlace` `:729`, `handleAppPlace` `:791`, `handleFleetPlacePage` `:834`) render the message unchanged: JSON for the CLI, a flash for the browser.

- [ ] **Step 1: Write the failing tests**

```go
func TestPlaceRootfsRefusesTheSharedBoxes(t *testing.T) {
	fx, token := placedRootfsAppWithoutInstances(t, "code-rfs-unplace") // rootfs r1 shipped, placed on fleet/home
	status, body := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/shop/place", map[string]string{"target": ""}, token)
	if status != http.StatusConflict || body["error"] != fmt.Sprintf(rootfsPlaceSharedMsg, "shop") {
		t.Fatalf("clear = %d %v", status, body)
	}
	if got, _ := fx.srv.store.AppPlacement(fixtureAccount(t, fx, "bab").ID, "shop"); got != "fleet/home" {
		t.Fatalf("placement moved to %q", got)
	}
}

func TestPlaceRootfsRefusesAMoveWithInstances(t *testing.T)  // instance created, place onto fleet/away: 409 C04, records still fleet/home
func TestPlaceRootfsSameTargetIsANoOp(t *testing.T)          // with an instance, place onto fleet/home again: 200
func TestPlaceRootfsRefusesBeforeTheClaim(t *testing.T)      // fx.srv.cfg.HostClaim = true, ClaimPlacement nil: clearing answers C03, not claimResponseUnavailable
func TestPlaceRootfsOnASingleTenantDeployment(t *testing.T)  // DeploymentSingleTenant, no instances: clearing is 200
func TestPlaceRootfsBrowserFlash(t *testing.T)               // the Instances tab form (handleAppPlace) with target "": redirect, flash carries C03
func TestPlaceBinaryAppIsUnchanged(t *testing.T)             // kass: clear and re-place both 200, as before
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/console/ -run 'TestPlaceRootfs|TestPlaceBinaryAppIsUnchanged' -count=1`
Expected: FAIL, the clear answers 200.

- [ ] **Step 3: Implement** `rootfsPlaceRefusal` and the call (`if ref := ...; ref != nil { return ref.Status, ref.Msg }`); rows C03, C04 into `rootfsCopyBuilt`.

- [ ] **Step 4: Run to verify they pass**, then `go test ./internal/console/ -run 'TestPlace|TestFleet|TestPlaceRootfs' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/fleets.go internal/console/rootfs.go internal/console/rootfs_test.go approved_rootfs_copy_test.go
git commit -m "console: a rootfs app stays on its own boxes and its instances do not move (rootfs spec §5.5, §5.7)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: The first rootfs release of an app with binary instances

An instance created before an app's first release is minted binary (Task 3: no release says otherwise), and its record never changes (§5.0). If the first release is then rootfs, the instance can never serve it: a box looks for a `linux-arm64` artifact and finds none. The ship door says so instead of letting the deploy look stuck.

**Files:**
- Modify: `internal/console/apiship_rootfs.go`, Plan 1's `shipRootfsParts`, at its first-ship slot (Plan 1 Task 8): after the identical-reship short circuit, so a re-ship stays idempotent, and before `release.ShipSpooled` (Astra R2 finding 3: `handleAPIShip` hands every rootfs ship to `shipRootfsParts` and returns, so the binary path's `release.Ship` at `apicli.go:2264` never sees one). `apicli.go` is not changed by this task.
- Modify: `internal/console/rootfs.go` (row C11)
- Test: `internal/console/rootfs_test.go`

**Interfaces:**
- Consumes: `release.EstablishedKind` and `release.EstablishFirstKind` (D1, Plan 1 Task 3), `provision.ListRecords` (`instanceListMax`), `s.lockApp`, Plan 1 Task 8's step-9 mapping of `KindConflictError`/`HibernateConflictError` to 409.
- Produces: `func (s *Server) firstRootfsShipRefusal(ctx context.Context, acct *Account, app string) *doorRefusal`; constant `rootfsFirstShipMsg` (C11, `%s` app, `%d` count, `%s` the first host in sort order).

Rule, in the slot (every ship reaching it is rootfs):
1. `EstablishedKind` answers a kind (a release, or a first ship's marker): nothing here; `ShipSpooled`'s own publication check decides (Plan 1's rule). An error: 502 C08.
2. No kind yet: **the first-kind boundary** (Astra R2 finding 2). `unlock := s.lockApp(acct.Sqid, app)`, then `EstablishedKind` again (another ship may have fixed it while this one waited: unlock and go to 1's answer).
3. Still none: `firstRootfsShipRefusal` counts the app's records with `DerivesPaths()` and `Runtime == ""`. Any: unlock, 409 C11, and nothing is written, the kind marker included, so the remedy C11 names (delete them, ship again) works. A list error: unlock, 502 C08.
4. None: `release.EstablishFirstKind(ctx, s.cfg.Releases, acct.Sqid, &m)` writes the marker; then unlock. A kind or hibernation conflict is 409 with `err.Error()` (Plan 1 Task 8 step 9); another error is the existing 502. The lock covers only the recheck, the record list and the marker put, never the image upload.
5. `ShipSpooled` follows, finds the marker of its own kind and publishes.

An instance create of the same app takes the same lock while the app has no kind (Task 3), so the two doors are ordered: a create first leaves a binary record the ship counts; a ship first leaves a marker the create reads. The direct-bucket `carlos ship` (operator, no console) is not changed: it never ran this refusal. Instance records are written only through the console, and one console serves a deployment bucket (`applocks.go`'s rule), so the in-process lock is the boundary both doors share.

- [ ] **Step 1: Write the failing tests**

```go
func TestShipFirstRootfsReleaseOverBinaryInstances(t *testing.T) {
	fx, token := instanceFixture(t, "code-rfs-firstship")
	enableInstances(t, fx, "shop", shopManifest())
	createInstance(t, fx, token, "shop.example.com") // no release yet: minted binary
	status, body := shipRootfsThroughTheDoor(t, fx, token, "shop", "r1") // multipart POST to the ship door, Plan 1's request shape
	if status != http.StatusConflict || body["error"] != fmt.Sprintf(rootfsFirstShipMsg, "shop", 1, "shop.example.com") {
		t.Fatalf("ship = %d %v", status, body)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, "bab", "shop", "r1"); err == nil {
		t.Fatal("the refused release was stored")
	}
	if _, _, err := fx.rel.Get(context.Background(), release.AppKindMarkerKey("bab", "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused first ship fixed the app's kind: %v", err)
	}
	deleteInstance(t, fx, token, "shop.example.com")
	if status, body := shipRootfsThroughTheDoor(t, fx, token, "shop", "r1"); status != http.StatusCreated {
		t.Fatalf("ship after deleting the instance = %d %v", status, body)
	}
}

func TestShipFirstRootfsReleaseWithStaticRecordsOnly(t *testing.T) // a static record only: 201
func TestShipLaterRootfsReleaseIsPlanOnesRule(t *testing.T)        // r1 shipped and an instance made from it: r2 ships (201)
// Astra R2 finding 2, both interleavings, through the real doors. Each runs 20 times (fresh fixture) and under -race in the gate.
func TestCreateDuringAnUnpublishedFirstRootfsShipMintsRootfs(t *testing.T) // fleet home placed, ready box; fx.srv.cfg.Releases wrapped so the PutFrom of
	// ArtifactKey("bab","shop","r1",RootfsArtifactFile) blocks until the test releases it (the ship is past its marker, its manifest unwritten);
	// a create of shop.example.com meanwhile: 201, the stored record rootfs-v1 with *Hibernate from the ship; released, the ship answers 201
func TestFirstRootfsShipWaitsForAnInFlightCreate(t *testing.T) // the wrapper blocks the Put of shop.example.com's record key (the create is
	// inside the boundary, past its recheck); a rootfs ship of r1 meanwhile reaches the slot and waits: no Put of AppKindMarkerKey while the
	// create is blocked (the wrapper's ordered log); released: the create answers 201 with a binary record (no kind was fixed), then the ship
	// answers 409 C11 naming shop.example.com, with no marker, no artifact and no manifest written
```

`deleteInstance` is the instance delete door through `rawReq`. The blocking wrapper is one `release.Store` that holds a named key's `Put` or `PutFrom` on a channel and logs every write in order; both interleaving tests use it.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/console/ -run 'TestShipFirstRootfs|TestShipLaterRootfs|TestCreateDuringAnUnpublishedFirstRootfsShip|TestFirstRootfsShipWaitsForAnInFlightCreate|TestCreateHonoursTheMarker' -count=1`
Expected: FAIL, the first test's ship answers 201.

- [ ] **Step 3: Implement**; row C11 into `rootfsCopyBuilt`.

- [ ] **Step 4: Run to verify they pass**, then `go test ./internal/console/ -run 'TestAPIShip|TestShip|TestRootfsCreate' -count=1` and `go test -race ./internal/console/ -run 'TestCreateDuringAnUnpublishedFirstRootfsShip|TestFirstRootfsShipWaitsForAnInFlightCreate' -count=1`. Expected: PASS. Mutation checks: read `AppKind` instead of `EstablishedKind` in `rootfsHeadFor`: the first interleaving test fails (a binary record); drop the lock from either door: the second fails (a binary record beside a published rootfs release). Revert.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiship_rootfs.go internal/console/rootfs.go internal/console/rootfs_test.go approved_rootfs_copy_test.go
git commit -m "console: refuse an app's first rootfs release while it has instances made for a binary app, ordered with instance create (rootfs spec §5.0)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5a: The fleet owner record (D7; Plan 2 deviation 2)

A fleet box refuses every rootfs start (RFS-2-C04) until it can read a record, written by the console, naming its fleet's owning account. This task writes it. It must merge before Task 11.

**Files:**
- Create: `internal/console/fleetowner.go`, `internal/console/fleetowner_test.go`
- Modify: `internal/console/fleets.go`, `handleAPIFleetNew` (`:156`): after `reg.CreateFleet` answers `created` (`:211`)
- Modify: the console's startup, beside the other one-shot backfills `cmd/console/main.go` runs after the registry opens: `backfillFleetOwners`
- Modify: `internal/hostops/mutation_classifier.go` (route the key to the new family), create `internal/hostops/fleetowner_classifier.go`, `fleetowner_classifier_test.go` (the `geoip_classifier.go` shape)
- Create: `internal/provision/rootfs_apps_4_census_test.go` (record-write census entries for the two new Put/Delete sites, layered on Plan 1's `rootfsApps1WriteCensusInventory`, `PROPOSED-rootfs-apps-4`)

**Interfaces:**
- Consumes: Plan 2's `release.FleetOwnerKey(acct, fleet string) string` and `release.FleetOwner{Fleet, Account string; CreatedAt int64}`; `registry.(*Registry).CreateFleet`, `GetFleet`, `ListFleets` (`internal/registry/fleets.go:183, 211, 230`); the console's release store (`s.cfg.Releases`).
- Produces:
  ```go
  // writeFleetOwner puts the record create-only (If-None-Match "*"); an existing record that names the same fleet and account is success; one that names another account is an error and is never overwritten.
  func (s *Server) writeFleetOwner(ctx context.Context, f registry.Fleet) error
  // deleteFleetOwner removes it. No door removes a fleet today (the registry has no fleet delete), so nothing calls it yet; the fleet-removal change that lands later calls it in the same transaction's after-commit step.
  func (s *Server) deleteFleetOwner(ctx context.Context, f registry.Fleet) error
  // backfillFleetOwners writes the record for every fleet ListFleets returns, once per console start; idempotent; logs and continues past one fleet's error; never blocks serving.
  func (s *Server) backfillFleetOwners(ctx context.Context) error
  // hostops: classifyFleetOwner admits Put and Delete of exactly accounts/<acct>/fleets/<fleet>.json, family "fleet-owner", NonApp "the console's record of which account owns a fleet; holds no app record"; a Put body must decode as release.FleetOwner whose Account and Fleet equal the key's.
  func classifyFleetOwner(t MutationTarget) (Classification, error)
  ```

The fleet create door writes the record after the registry insert and before it answers. A record write that fails answers 500 with the sentence the door already uses for a failed insert (`fleets.go:214`, reused unchanged, not a new row); the fleet row stays. The retry that sentence asks for repairs it (Astra R1 finding 13), because the door's no-insert branch (`fleets.go:217`) becomes:

1. `CreateFleet` answered `created == false`: read the row with `reg.GetFleet(name)`. A read error is the existing 500 sentence.
2. The row's `Account` is not `acct.Sqid` (or the row vanished): today's 409 `that name is taken`, unchanged. Nothing reads or writes the owner record, so a stranger learns nothing new and cannot touch another account's record.
3. The row is the caller's: `writeFleetOwner(ctx, *row)` first (idempotent: an existing record naming this fleet and account is success). A failure is the existing 500 sentence again, so every retry tries again.
4. Then, when the request's bucket equals the row's, the door answers exactly as a fresh create does (200, `fleetView` of the stored row, the `fleet-create` audit row with detail `created fleet <name> (cli)`, because the create the person asked for has now completed); with another bucket, today's 409 `that name is taken` (`TestFleetCreateDuplicateName409` stays green).

The repair spends the create budget like any create call (`allowCreate` runs first, unchanged); the next console start's backfill remains the backstop for a person who never retries. No periodic reconciler is added: it would be a new console worker with its own claim census, for a case the retry already covers.

- [ ] **Step 1: Write the failing tests**

```go
func TestFleetCreateWritesTheOwnerRecord(t *testing.T)   // POST /api/cli/fleets/bab/new "home": GetObject(FleetOwnerKey("bab","home")) decodes to {Fleet: "home", Account: "bab"}
func TestFleetOwnerRecordIsNeverOverwritten(t *testing.T) // a record naming another account at the key: writeFleetOwner errors, the stored bytes are unchanged
func TestBackfillWritesEveryFleetOnce(t *testing.T)      // two fleets in the registry, one with a record: both have one after; a second run writes nothing (a Put counter)
func TestFleetOwnerClassifier(t *testing.T)              // the key with a matching body: family "fleet-owner"; a body naming another account or fleet, a key with a subdirectory, or apps/<acct>/...: ErrUnclassified
func TestFleetCreateRetryRepairsAFailedOwnerRecord(t *testing.T) // finding 13: s.cfg.Releases wrapped so the first Put of FleetOwnerKey("bab","home") fails; POST new "home" -> 500, the registry row exists, no record; the same POST again, same Server (no restart, no backfill call) -> 200 with the fleet view, the record decodes to {Fleet: "home", Account: "bab"}, Plan 2's fleetOwnerCheck answers (true, nil); a third identical POST -> 200 and no second Put (the counter)
func TestFleetCreateRetryWithAnotherBucketRepairsAndStillRefuses(t *testing.T) // the failed first write, then POST new "home" with another bucket: 409 "that name is taken", and the record now exists
func TestFleetCreateByAnotherAccountTouchesNoRecord(t *testing.T) // bab's create of "home" failed its record write; account cdef POSTs "home": 409 "that name is taken", no Get or Put of any accounts/*/fleets/ key (a recording store), bab's record still absent
```

and the cross-plan witness, in `internal/console/fleetowner_test.go`: `TestTheBoxReadsWhatTheConsoleWrote`: after the create door, Plan 2's `fleetOwnerCheck(store, "home", time.Now)("bab")` answers `(true, nil)` over the same store, and `("other")` answers `(false, nil)`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/console/ -run 'TestFleetCreateWritesTheOwnerRecord|TestFleetOwnerRecordIsNeverOverwritten|TestBackfillWritesEveryFleetOnce|TestTheBoxReadsWhatTheConsoleWrote|TestFleetCreateRetry|TestFleetCreateByAnotherAccount' -count=1 && go test ./internal/hostops/ -run TestFleetOwnerClassifier -count=1`
Expected: FAIL, `undefined: writeFleetOwner`.

- [ ] **Step 3: Implement** as in Interfaces. `fleetOwnerCheck` lives in `internal/host`, which `internal/console` may import in a test only if no cycle results; if one does, the witness test reads the record with `release.GetQualified` and decodes it exactly as `fleetOwnerCheck` does, and says so in a comment.

- [ ] **Step 4: The record-write census**

Run: `go test ./internal/provision/ -run 'TestPlan9B8RecordWriteCensus' -count=1`. Expected: FAIL naming `writeFleetOwner` and `deleteFleetOwner`. Read each unit, copy the digests into `rootfs_apps_4_census_test.go` as `nonrecord` entries, point the census at the new inventory, and add both to Task 10's proposal for #280.

- [ ] **Step 5: Run everything this task touched**, then commit.

Run: the Step 2 commands and `go test ./internal/console/ -run 'TestFleet|TestAPIFleet' -count=1`. Expected: PASS, `TestFleetCreateDuplicateName409` included.

```bash
git add internal/console/fleetowner.go internal/console/fleetowner_test.go internal/console/fleets.go cmd/console/main.go internal/hostops internal/provision/rootfs_apps_4_census_test.go
git commit -m "console: write the fleet owner record a fleet box proves rootfs ownership with (rootfs spec §5.7, Plan 2 D2)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 6: The CLI shows runtime and workers

**Files:**
- Modify: `internal/console/apiinstances.go`: `rolloutView` (`:403`) gains `Workers`; `foldRollout` (`:664`) copies them in both of its `put` calls
- Modify: `apimode.go`: `apiInstanceRecord` (`:3260`) gains `Runtime`, `Hibernate`; `apiRollout` (`:3371`) gains `Workers`
- Modify: `instances_cli.go`: the list header and row (`:576-583`), `runInstancesCreate` (`:357-364`)
- Create: `instances_rootfs.go` (the cells), `instances_rootfs_test.go`, `rootfs_instances_e2e_test.go`
- Test: `internal/console/rootfs_test.go`

**Interfaces:**
- Consumes: D3's `status.HostRollout.Workers`; the list record already embeds `provision.Record`, so `runtime` and `hibernate` reach the wire with no console change.
- Produces:
  - console: `type workerView struct { Name string \`json:"name"\`; State string \`json:"state"\`; Restarts int \`json:"restarts,omitempty"\` }`; `rolloutView.Workers []workerView \`json:"workers,omitempty"\``.
  - CLI: `apiInstanceRecord.Runtime string \`json:"runtime"\``, `.Hibernate *bool \`json:"hibernate"\``; `type apiWorker struct{ Name, State string; Restarts int }` (same tags); `apiRollout.Workers []apiWorker \`json:"workers,omitempty"\``.
  - `func runtimeCell(r apiInstanceRecord) string`: `Runtime == "rootfs-v1"` → C16 when `Hibernate` is true, else C15; `Kind` `static` or `service` → `-`; else C14.
  - `func workersCell(r apiInstanceRecord) string`: `-` with no rollout or no workers; else `running/total` (`fmt.Sprintf("%d/%d", ...)`, not copy); when any worker is `"crash-loop"`, C17 with the first such name in name order.
  - `func instanceRuntimeLine(rec apiInstanceRecord) string`: C18 or C19 for a rootfs record, `""` otherwise.
  - `const instancesColRuntime = "RUNTIME"` (C12), `const instancesColWorkers = "WORKERS"` (C13). The header prints `instancesListHeader + "\tSEED\t" + instancesColRuntime + "\t" + instancesColWorkers`; the row appends the two cells after `seedCell(r)`. Appending keeps every existing column where scripts expect it.

- [ ] **Step 1: Write the failing tests**

```go
func TestRuntimeAndWorkersCells(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		r                 apiInstanceRecord
		runtime, workers  string
	}{
		{apiInstanceRecord{}, "binary", "-"},
		{apiInstanceRecord{Kind: "static"}, "-", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no}, "rootfs", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &yes}, "rootfs, hibernates", "-"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "running"}, {Name: "mailer", State: "running"}}}}, "rootfs", "2/2"},
		{apiInstanceRecord{Runtime: "rootfs-v1", Hibernate: &no, Rollout: &apiRollout{Workers: []apiWorker{
			{Name: "worker", State: "running"}, {Name: "mailer", State: "crash-loop", Restarts: 7}}}}, "rootfs", "1/2, mailer restarting"},
	} {
		if got := runtimeCell(tc.r); got != tc.runtime {
			t.Errorf("runtimeCell(%+v) = %q, want %q", tc.r, got, tc.runtime)
		}
		if got := workersCell(tc.r); got != tc.workers {
			t.Errorf("workersCell(%+v) = %q, want %q", tc.r, got, tc.workers)
		}
	}
}

func TestInstanceRuntimeLine(t *testing.T) // rootfs always on: C18; rootfs hibernates: C19; binary: ""
```

Console (`rootfs_test.go`):

```go
func TestInstanceListCarriesRuntimeAndWorkers(t *testing.T)   // a fresh fleet box whose Rollout.Hosts[host] names the record's account and app and two workers: the list JSON has "runtime":"rootfs-v1", "hibernate":false and rollout.workers with both
func TestInstanceListWorkersStayInTheirTenant(t *testing.T)   // the same box report naming another app's account/app for this host: no rollout, no workers on this app's row
```

Root e2e (`rootfs_instances_e2e_test.go`, `TestE2EInstancesThroughConsole`'s shape, `instances_e2e_test.go:32`): a real `console.Server` over a `DirStore`, a device-flow login, a fleet `home` created and the app placed through the API, a ready fleet heartbeat, a rootfs release promoted with `release.Promote`; then `runInstancesCreate` prints `created instance` and C18; `runInstancesList` prints a row whose RUNTIME cell is `rootfs` and WORKERS cell `1/1` from a heartbeat reporting one running worker. Build the env through `carlosTestEnv` if any part shells out, and leave cwd at a scratch dir (AGENTS.md:299-318).

- [ ] **Step 2: Run to verify they fail**

Run: `go test . -run 'TestRuntimeAndWorkersCells|TestInstanceRuntimeLine|TestE2ERootfsInstance' -count=1 && go test ./internal/console/ -run 'TestInstanceListCarriesRuntime|TestInstanceListWorkersStay' -count=1`
Expected: FAIL, `undefined: runtimeCell`.

- [ ] **Step 3: Implement** as in Interfaces. In `runInstancesCreate`, after the `created instance` line, `if line := instanceRuntimeLine(rec); line != "" { mutedf(stdout, "  %s", line) }`. Rows C12 to C19 into `rootfsCopyBuilt`.

- [ ] **Step 4: Run to verify they pass**, then the list's existing tests: `go test . -run 'TestInstances|TestE2EInstances' -count=1`. A test that pins the header line gains the two columns. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiinstances.go internal/console/rootfs_test.go apimode.go instances_cli.go instances_rootfs.go instances_rootfs_test.go rootfs_instances_e2e_test.go approved_rootfs_copy_test.go
git commit -m "instances: RUNTIME and WORKERS columns, and the rootfs line on create (rootfs spec §5.4, §5.6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: The contract reference, and the CLI page

**Files:**
- Create: `docs/site/rootfs.md`
- Modify: `docs/site/nav.json` (a new section `Guides` before `Reference`; `rootfs` joins `Reference` after `cli`)
- Modify: `docs/site/cli.md`: one paragraph after "`carlos instances list` shows two builds…" (`:796-799`), one after the `--place fleet/<name>` paragraph of `### carlos apps` (`:149-153`)
- Modify: `internal/docsite/fences_test.go:12` (`knownFenceLangs` gains `"dockerfile"`, `"ruby"`, `"php"`, each with the one-line reason the existing `python` entry gives)

**Interfaces:**
- Consumes: the docsite gates (`TestNavAndFilesAgreeBothWays`, `TestInternalLinksResolve`, `TestFenceLanguagesAreDeclared`, `TestFencedCarlosCommandsAreReal`).
- Produces: the page `/docs/rootfs`, with headings whose anchors Task 9 links to: `#processes`, `#what-every-process-gets`, `#deployments-run-for-one-customer`.

- [ ] **Step 1: Write the page** from rows C30 to C62 in order, with C136 to C138 after C55 (R11): C30 as the `# ` title, each heading row as `## `, each other row one line, the C38 to C41 rows and C45 to C47 rows as bullet lists. One fence after C37:

```json
{
  "web":     {"command": ["bundle", "exec", "puma", "-C", "config/puma.rb"]},
  "worker":  {"command": ["bin/jobs"]},
  "release": {"command": ["bin/rails", "db:migrate"]},
  "console": {"command": ["bin/rails", "console"]}
}
```

(the spec §5.2 example as the file `carlos ship --processes` reads, D4; `json` fences are not parsed by the gate). One fence after C59:

```ini
CARLOS_DEPLOYMENT_SINGLE_TENANT=1
```

- [ ] **Step 2: Write the nav entries** (C129, C130, C135; the `Guides` section's pages come in Task 9) and the two `cli.md` paragraphs (C127, C128).

- [ ] **Step 3: Run the docs gates**

Run: `go test ./internal/docsite/ -count=1 && go test . -run 'TestRootfsCopy|TestRootfsBuilt' -count=1`
Expected: PASS. Add C30 to C62, C127 to C130, C135 and C136 to C138 to `rootfsCopyBuilt`.

- [ ] **Step 4: Commit**

```bash
git add docs/site/rootfs.md docs/site/nav.json docs/site/cli.md internal/docsite/fences_test.go approved_rootfs_copy_test.go
git commit -m "docs: the rootfs contract, and where rootfs apps may run (rootfs spec §5.2, §5.6, §5.7, §9)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8: The sample Rails app

**Files:**
- Create: `examples/rails-shop/` (contents below)

**Interfaces:**
- Consumes: Plan 1's `carlos ship --rootfs <image> --processes <file.json>` and `--check`, and D4's `processes.json`.
- Produces: the files Task 9's guide quotes and Task 11 deploys, at the paths listed.

Generate the skeleton once, inside a container so nothing is installed on the machine (the `ruby:3.4-slim` image is about 200 MB; scratch under `$TMPDIR`):

```sh
docker run --rm -v "$PWD/examples":/w -w /w docker.io/library/ruby:3.4-slim sh -c '
  apt-get update -qq && apt-get install -y -qq build-essential git libyaml-dev >/dev/null &&
  gem install rails -v "~> 8.0" && rails new rails-shop --database=sqlite3 --skip-docker --skip-kamal \
    --skip-thruster --skip-ci --skip-rubocop --skip-brakeman --skip-test --skip-system-test \
    --skip-action-mailbox --skip-action-text --skip-jbuilder --skip-javascript --skip-hotwire --skip-git'
```

then make these changes. Everything `rails new` wrote and this list does not name stays as generated.

| path | content |
|---|---|
| `README.md` | rows C28, C29 |
| `Dockerfile` | below |
| `processes.json` | below |
| `Gemfile`, `Gemfile.lock` | `gem "aws-sdk-s3", require: false` added; `bundle lock --add-platform aarch64-linux` run in the same container |
| `config/puma.rb` | below |
| `config/database.yml` | below |
| `config/storage.yml` | below, beside the generated `local` and `test` services |
| `config/cache.yml` | `database: cache` removed from `production` |
| `config/cable.yml` | `production:` is `adapter: solid_cable`, `polling_interval: 0.1.seconds`, `message_retention: 1.day`, no `connects_to` |
| `config/recurring.yml` | `production: { heartbeat: { class: HeartbeatJob, schedule: every minute } }` |
| `config/environments/production.rb` | `config.solid_queue.connects_to` removed; `config.active_storage.service = :carlos`; `config.yjit = false` |
| `config/routes.rb` | `root "pages#show"`; `resources :pings, only: :create`; `resources :uploads, only: [:create, :show]`; `post "crash/:what", to: "crashes#create"`; the generated `/up` kept |
| `app/models/ping.rb`, `heartbeat.rb`, `upload.rb` | `Ping(done_at:datetime)`; `Heartbeat()`; `Upload` with `has_one_attached :file` |
| `app/jobs/ping_job.rb` | `perform(id)`: `Ping.find(id).update!(done_at: Time.current)`, then `ActionCable.server.broadcast("pings", {id: id})` (a Solid Cable write) |
| `app/jobs/heartbeat_job.rb` | `perform`: `Heartbeat.create!` |
| `app/jobs/crash_worker_job.rb` | `perform`: `Process.kill("KILL", Process.ppid)`: the job runs in a worker forked by `bin/jobs`, so this kills the process the platform started |
| `app/controllers/pages_controller.rb` | `show`: done and total pings, heartbeats in the last hour, uploads, `Rails.cache.fetch("cached_at", expires_in: 30.seconds) { Time.current }` (a Solid Cache read and write), `ActiveRecord::Base.connection.tables.sort` and `SolidCable::Message.count` (row C20, the dev checklist's evidence of one database without `carlos run`) |
| `app/controllers/pings_controller.rb` | `create`: `PingJob.perform_later(Ping.create!.id)`, redirect to root |
| `app/controllers/uploads_controller.rb` | `create`: `Upload.create!(file: params.require(:file))`; `show`: `redirect_to rails_blob_path(Upload.find(params[:id]).file)` |
| `app/controllers/crashes_controller.rb` | 404 unless `ENV["SHOP_CRASH_TOKEN"].present?` and `ActiveSupport::SecurityUtils.secure_compare(request.headers["X-Crash-Token"].to_s, ENV["SHOP_CRASH_TOKEN"])`; `what == "web"`: `Process.kill("KILL", Process.pid)`; `what == "worker"`: `CrashWorkerJob.perform_later`, 202 |
| `app/views/pages/show.html.erb`, `app/views/layouts/application.html.erb` | rows C20 to C26: title, the counts, the two forms (`button_to` for pings, `form_with` multipart for uploads), each upload linked to `upload_path` |
| `db/migrate/20261024000001_create_solid_queue_tables.rb` | the `create_table` blocks of the generated `db/queue_schema.rb`, inside `def change` |
| `db/migrate/20261024000002_create_solid_cache_tables.rb` | the same from `db/cache_schema.rb` |
| `db/migrate/20261024000003_create_solid_cable_tables.rb` | the same from `db/cable_schema.rb` |
| `db/migrate/20261024000004_create_active_storage_tables.active_storage.rb` | from `bin/rails active_storage:install` |
| `db/migrate/20261024000005_create_pings.rb`, `..06_create_heartbeats.rb`, `..07_create_uploads.rb` | the three models |
| `db/schema.rb` | from `bin/rails db:migrate` in the container |
| `db/queue_schema.rb`, `db/cache_schema.rb`, `db/cable_schema.rb` | deleted |
| `bin/docker-entrypoint` | deleted (the platform runs the declared commands; nothing else) |
| `.dockerignore` | generated, plus `/tmp`, `/storage/*`, `/log/*` |

Version 2, for Task 11, is a branch of the same directory state kept as a patch, `examples/rails-shop/v2.patch`: `db/migrate/20261024000008_add_note_to_pings.rb` (`add_column :pings, :note, :string`, backward-compatible), `PingsController#create` setting `note: "v2"`, and the page showing row C27.

`config/puma.rb`:

```ruby
# config/puma.rb
threads_count = ENV.fetch("RAILS_MAX_THREADS", 3)
threads threads_count, threads_count

if ENV["CARLOS_SOCKET"]
  bind "unix://#{ENV["CARLOS_SOCKET"]}"
else
  port ENV.fetch("PORT", 3000)
end

plugin :tmp_restart
```

`config/database.yml` (the generated `default`, `development` and `test` stay):

```yaml
production:
  primary:
    <<: *default
    database: <%= ENV["CARLOS_DB"] %>
```

`config/storage.yml`, the service the app uses in production:

```yaml
carlos:
  service: S3
  bucket: <%= ENV["CARLOS_STORE_BUCKET"] %>
  region: <%= ENV["CARLOS_STORE_REGION"] %>
  access_key_id: <%= ENV["CARLOS_STORE_ACCESS_KEY"] %>
  secret_access_key: <%= ENV["CARLOS_STORE_SECRET_KEY"] %>
<% if ENV["CARLOS_STORE_ENDPOINT"].present? %>
  endpoint: <%= ENV["CARLOS_STORE_ENDPOINT"] %>
  force_path_style: true
<% end %>
```

(the names `objstore.EnvNames` delivers with the default prefix, `internal/objstore/objstore.go:225`).

`Dockerfile`:

```dockerfile
# Dockerfile
FROM docker.io/library/ruby:3.4-slim AS base
WORKDIR /rails
ENV RAILS_ENV=production BUNDLE_DEPLOYMENT=1 BUNDLE_PATH=/usr/local/bundle \
    BUNDLE_WITHOUT=development:test BOOTSNAP_CACHE_DIR=/rails/.bootsnap
RUN apt-get update -qq && apt-get install --no-install-recommends -y libjemalloc2 libsqlite3-0 && \
    ln -s /usr/lib/$(uname -m)-linux-gnu/libjemalloc.so.2 /usr/local/lib/libjemalloc.so && \
    rm -rf /var/lib/apt/lists/*
ENV LD_PRELOAD=/usr/local/lib/libjemalloc.so

FROM base AS build
RUN apt-get update -qq && apt-get install --no-install-recommends -y build-essential git libyaml-dev pkg-config && \
    rm -rf /var/lib/apt/lists/*
COPY Gemfile Gemfile.lock ./
RUN bundle install && rm -rf ~/.bundle "${BUNDLE_PATH}"/ruby/*/cache
COPY . .
RUN bundle exec bootsnap precompile --gemfile app/ lib/ && SECRET_KEY_BASE_DUMMY=1 bin/rails assets:precompile

FROM base
COPY --from=build /usr/local/bundle /usr/local/bundle
COPY --from=build /rails /rails
RUN rm -rf /rails/tmp && ln -s /tmp /rails/tmp && chmod -R a+rX /rails /usr/local/bundle
ENV BOOTSNAP_READONLY=1
```

`processes.json` (D4: the processes object itself, as `release.DecodeProcesses` reads it; always on, so `carlos ship` runs without `--hibernate`):

```json
{
  "web": {"command": ["bundle", "exec", "puma", "-C", "config/puma.rb"], "working_dir": "/rails"},
  "worker": {"command": ["/rails/bin/jobs"], "working_dir": "/rails"},
  "release": {"command": ["/rails/bin/rails", "db:migrate"], "working_dir": "/rails"},
  "console": {"command": ["/rails/bin/rails", "console"], "working_dir": "/rails"}
}
```

- [ ] **Step 1: Generate and edit** the files above. Rows C20 to C29 into `rootfsCopyBuilt`.

- [ ] **Step 2: Build and check it locally** (needs Docker with buildx; QEMU emulation on an amd64 machine is slow but works):

```sh
cd examples/rails-shop
docker buildx build --platform linux/arm64 --load -t shop:1 .
docker save -o "$TMPDIR/shop.tar" shop:1
carlos ship --rootfs "$TMPDIR/shop.tar" --processes processes.json --check
```

Expected: `--check` reports `web` answering `GET /` within the bound and `worker` alive (Plan 1's report). A failure here is a fact the guide gets wrong; fix the sample and, if a quoted file changed, the guide's row too. Delete `$TMPDIR/shop.tar` by name afterwards.

- [ ] **Step 3: Commit**

```bash
git add examples/rails-shop approved_rootfs_copy_test.go
git commit -m "examples: rails-shop, the sample rootfs app (rootfs spec §6.1)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 9: The Rails guide, the Laravel and Django notes, and the drift check

**Files:**
- Create: `docs/site/rails.md`, `docs/site/laravel-and-django.md`
- Modify: `docs/site/nav.json` (the `Guides` section: `rails`, `laravel-and-django`)
- Create: `internal/docsite/rails_sample_test.go`

**Interfaces:**
- Consumes: Task 8's files; Task 7's anchors.
- Produces: `TestRailsGuideQuotesTheSample`: every fence on `rails.md` whose first line is `# <path>` has a body (the lines after it) that is a substring of `examples/rails-shop/<path>`; the page's one `json` fence decodes equal (`reflect.DeepEqual` over `map[string]any`) to `examples/rails-shop/processes.json`. `TestRailsSampleHasItsFiles`: every path in Task 8's table that is not "deleted" exists, and the deleted ones do not.

- [ ] **Step 1: Write the failing drift tests**

```go
const sampleRoot = "../../examples/rails-shop"

func TestRailsGuideQuotesTheSample(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var page *Page
	for _, p := range site.Pages() {
		if p.Slug == "rails" {
			page = p
		}
	}
	if page == nil {
		t.Fatal("no rails page")
	}
	quoted := 0
	for _, f := range page.Fences {
		first, body, _ := strings.Cut(f.Body, "\n")
		path, ok := strings.CutPrefix(first, "# ")
		if !ok || strings.Contains(path, " ") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sampleRoot, path))
		if err != nil {
			t.Errorf("rails.md:%d quotes %s: %v", f.Line, path, err)
			continue
		}
		if !strings.Contains(string(raw), body) {
			t.Errorf("rails.md:%d: the quoted %s is not what examples/rails-shop has", f.Line, path)
		}
		quoted++
	}
	if quoted < 4 {
		t.Fatalf("rails.md quotes %d sample files, want puma.rb, database.yml, storage.yml and the Dockerfile at least", quoted)
	}
	// and the json fence against processes.json, decoded
}
```

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/docsite/ -run 'TestRailsGuide|TestRailsSample' -count=1`
Expected: FAIL, `no rails page`.

- [ ] **Step 3: Write the guide** from rows C63 to C110 in order (`#` title, `##`/`###` heading rows, one line per other row). Fences, each quoting Task 8's file with its path as the first line:
  - after C70: `ruby`, `config/puma.rb` (whole file);
  - after C73: `yaml`, `config/database.yml` (the `production` block);
  - after C75: `ruby`, the first `create_table` of `db/migrate/20261024000001_create_solid_queue_tables.rb`;
  - after C78: `yaml`, `config/storage.yml` (the `carlos` service);
  - after C83: `dockerfile`, `Dockerfile` (whole file);
  - after C89: `json`, `processes.json` (whole file, no path line);
  - after C95, C97, C100, C103 and C104: `sh` fences:

```sh
docker buildx build --platform linux/arm64 --load -t shop:1 .
docker save -o shop.tar shop:1
carlos ship --rootfs shop.tar --processes processes.json --check
```

```sh
carlos apps create --app shop --place fleet/home
carlos instances enable --app shop
carlos store create --app shop
carlos secrets set --app shop SECRET_KEY_BASE=$(openssl rand -hex 64)
carlos ship --app shop --version v1 --rootfs shop.tar --processes processes.json
carlos promote --app shop v1
carlos instances create --app shop --host shop.k3x.example.com
```

```sh
carlos instances list --app shop
carlos logs --app shop -f
carlos run --app shop --instance shop.k3x.example.com -- /rails/bin/rails db:migrate:status
```

```sh
carlos ship --app shop --version v7 --swap hold --rootfs shop.tar --processes processes.json
carlos rollback --app shop
```

Then `laravel-and-django.md` from rows C111 to C126, with one `text` fence after C114 (the Caddyfile), one `php` fence after C115, one `json` fence after C116, and one `python` fence after C121:

```text
{
	frankenphp
	admin off
}

http:// {
	bind unix/{$CARLOS_SOCKET}
	root * /app/public
	php_server
}
```

```php
'database' => env('CARLOS_DB'),
```

```json
{
  "web": {"command": ["frankenphp", "run", "--config", "/app/Caddyfile"],
          "env": {"XDG_DATA_HOME": "/tmp", "XDG_CONFIG_HOME": "/tmp"}},
  "worker": {"command": ["php", "artisan", "queue:work"]},
  "release": {"command": ["php", "artisan", "migrate", "--force"]},
  "console": {"command": ["php", "artisan", "tinker"]}
}
```

```python
import os

bind = "unix:" + os.environ["CARLOS_SOCKET"]
workers = 2
```

Nav rows C131 to C134.

- [ ] **Step 4: Run the docs gates and the drift tests**

Run: `go test ./internal/docsite/ -count=1 && go test . -run 'TestRootfsCopy|TestRootfsBuilt' -count=1`
Expected: PASS. Add C63 to C126 and C131 to C134 to `rootfsCopyBuilt`.

- [ ] **Step 5: Commit**

```bash
git add docs/site/rails.md docs/site/laravel-and-django.md docs/site/nav.json internal/docsite/rails_sample_test.go approved_rootfs_copy_test.go
git commit -m "docs: run a Rails app on your own boxes, with Laravel and Django notes (rootfs spec §9)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 10: Every row built, and the gate

**Files:**
- Modify: `approved_rootfs_copy_test.go` (D5), only if Plans 1 to 3 have not already closed the series with a fully-built check
- Possibly create: `internal/provision/testdata/plan14-root-reads-rootfs-apps-4.tsv`, `docs/superpowers/notes/census-proposal-rootfs-apps-4.md`

**Interfaces:**
- Produces: `rootfsCopyBuilt` names RFS-4-C01 to RFS-4-C138 (138 ids). When this is the series' last plan to merge, `TestRootfsCopyIsFullyBuilt` (the `TestRunCopyIsFullyBuilt` shape, `docs/superpowers/plans/2026-10-08-carlos-run-4-cli-and-docs.md` Task 5) joins the gate.

- [ ] **Step 1: Check the deck rows** with `go test . -run 'TestRootfsCopy|TestRootfsBuilt' -count=1`. Expected: PASS. A row Paul struck is removed from the deck and the plan's string table; a row a task missed is added by that task's files.

- [ ] **Step 2: Run the gate**

```bash
export GOFLAGS=-buildvcs=false
go build ./... && go vet ./... && test -z "$(gofmt -l .)"
TMPDIR=/tmp/g nice -n 10 make test
GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...
```

Expected: every command exits 0. If `TestPlan14RootReadCensus` names a changed unit under `internal/console` or `cmd/console`, follow the census overlay recipe (overlay `PROPOSED-rootfs-apps-4`, a proposal note, a reply on amadan #280) and leave the merge waiting on the ruling.

- [ ] **Step 3: Commit**

```bash
git add approved_rootfs_copy_test.go internal/provision/testdata docs/superpowers/notes
git commit -m "rootfs apps plan 4: every deck row built, and the gate

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 11: The sample on a dev fleet box (spec §6 step 1, §6.1, §8)

Every step here is a live action on dev. Approvals B and C are given (Paul's ruling R10, 2026-10-24) for exactly the scope written below; A, the roll, is still asked for before Step 1. Any change of account, region, resource type, cost or duration needs a fresh approval from Paul before it is made.

**Approvals needed (AGENTS.md:55-82):**

- **A. The roll.** Plans 1 to 4 built into one platform release and rolled dev first: dev boxes, then the dev console, then this check (the README's "Releasing the platform" recipe). Routine for dev, but it is a rollout, so Paul's go.
- **B. The dev fleet box (approved, R10).** One new `t4g.small` (arm64) EC2 instance in the dev account (AWS profile `kass`), region eu-west-1, with its IAM principal and data bucket through `infra/modules/region-remote-host`, as a fleet box: the fleet and its box token from `carlos fleets create home` and `carlos fleets add-box home pi-1` on the dev console (no AWS change); outbound 443 only, no inbound rule; about USD 0.02 an hour; deleted after the checks (Step 11). The same box serves Plan 2 Task 10's witness. Cleanup `carlos fleets detach-box`, `tofu destroy` of the module, bucket emptied first; verified by the instance terminated and the bucket and IAM user gone.
- **C. The app's object store (approved, R10).** `carlos store create --app shop` provisions one S3 bucket and one IAM user in the same dev account through the console's store backend (the account may first need `carlos store apply` and an operator `approve`), deleted after the checks; cleanup by destroying the store from the app's settings page in the console, then `carlos apps delete --app shop`; verified by `carlos store status --app shop`.

No DNS change: the instance host sits under the dev apps domain's existing wildcard.

**Files:** none (results go on amadan carlos/platform #366).

- [ ] **Step 1: Roll and confirm the box** (A, B). `carlos fleets ls` lists `home` with the box `active`; the console's fleet page shows its heartbeat fresh; the fleet owner record exists at `accounts/<acct>/fleets/home.json` (Task 5a, written at `carlos fleets create`); a rootfs create on a fleet with no ready box answers C05 (proves the console reads `rootfs_ready`).
- [ ] **Step 2: Deploy v1 by the guide** (C). Run Task 9's `sh` fences in order with the dev console's names, plus `carlos secrets set --app shop SHOP_CRASH_TOKEN=<random>`. Expected: `carlos instances create` prints C18; within a minute `carlos instances list --app shop` shows RUNTIME `rootfs`, WORKERS `1/1`, HEALTH running; `carlos logs --app shop --since 10m` shows `release` output (the migrations), then `web`, then `worker`.
- [ ] **Step 3: One database for everything** (§6.1 item 1). No `carlos run` here: it is refused on a fleet box until Plan 6 Task 16 (D8, R7). `curl -s https://<host>/` shows row C20 listing `active_storage_blobs`, `heartbeats`, `pings`, `solid_cable_messages`, `solid_cache_entries` and `solid_queue_jobs` among the tables of the one database the app's primary connection opens (`CARLOS_DB`); `carlos instances list` DB column is non-zero.
- [ ] **Step 4: Puma on the socket** (§6.1 item 2). `curl -sI https://<host>/up` answers 200 with `X-Carlos-Version: v1`.
- [ ] **Step 5: A job from a request, run by the worker** (§6.1 item 3). `curl -s -X POST https://<host>/pings` (follow the redirect); within ten seconds the page reads "Jobs done: 1 of 1" (C23), and its cable count (C20) is at least 1 (the job's Solid Cable broadcast).
- [ ] **Step 6: An upload in the app's bucket** (§6.1 item 4). `curl -s -F file=@<a small file> https://<host>/uploads`; `curl -sL https://<host>/uploads/1` returns the same bytes, through a redirect whose host is the bucket named by `carlos store status --app shop`.
- [ ] **Step 7: Always on, no visitor** (R5, §5.6). Send no request for 20 minutes (longer than the deployment's idle window). Then the page's "Heartbeats in the last hour" (C24) is at least 19, and `carlos logs --since 25m` shows no stop or wake of the instance.
- [ ] **Step 8: v2 with v1's data intact** (§6.1 item 5, §5.2.1). Apply `v2.patch`, build, `carlos ship --app shop --version v2 --rootfs shop.tar --processes processes.json`, `carlos promote --app shop v2`. Expected: `carlos logs` shows `release` running the new migration while v1 still answers (overlap); `X-Carlos-Version: v2` on `/up`; the page still counts v1's ping and upload, and a new ping shows "Latest note: v2" (C27). Then `carlos rollback --app shop`: v1 serves against the v2 schema (the guide's C105) and v1's page works.
- [ ] **Step 9: Crashes recover without a visitor** (§6.1 item 6, §5.4). `curl -s -X POST -H "X-Crash-Token: <token>" https://<host>/crash/worker`; send nothing for two minutes; `carlos logs --since 5m` shows the worker exit and its restart, and the heartbeat count kept rising across the gap (read the page only after). Then `/crash/web` the same way: the logs show `web` exit and start before the next request, and the next request is served. Then a release whose `release` exits 1 (`processes.json`'s `release` set to `["/bin/false"]`, shipped as v3): `carlos instances list` REASON names the failed release (D3), and v2 keeps serving.
- [ ] **Step 10: Record the results** on amadan carlos/platform #366: the commands, the versions, what each step printed, and anything that differed from the guide (a guide row that was wrong goes back to Paul as a revised row).
- [ ] **Step 11: Clean up** by the approved cleanup of B and C once Paul has read the results (R10: the box, its fleet token, the store bucket and its IAM user are deleted after the checks), and delete every scratch file by name.

---

## String table (RFS-4)

Placeholders: `<app>` an app; `<fleet>` a fleet name; `<region>` a region's name; `<n>`, `<done>`, `<total>`, `<running>` numbers; `<host>` an instance host; `<name>` a worker's name; `<time>` a time; `<note>` a text. "fact" marks a row that depends on Plans 1 to 3 (Global Constraints). Status of every row: pending.

### Console refusals (internal/console/rootfs.go)

| id | text |
|---|---|
| RFS-4-C01 | `<app> is a rootfs app, and a rootfs app runs only on boxes your account owns. a rootfs app is placed when it is made: create a new app with carlos apps create <name> --place fleet/<fleet> and ship to it` |
| RFS-4-C02 | `<app> is a rootfs app, and a rootfs app does not run in a dedicated pool yet. create the instance without a pool` |
| RFS-4-C03 | `<app> is a rootfs app, so it cannot move to the shared boxes. a rootfs app runs only on boxes your account owns` |
| RFS-4-C04 | `<app> is a rootfs app with instances, and a rootfs app's instances cannot move to other boxes yet. delete its instances first, or create a new app where you want it to run` |
| RFS-4-C05 | `none of fleet <fleet>'s boxes can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check` |
| RFS-4-C06 | `no box in <region> can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check` |
| RFS-4-C07 | `could not check which boxes can run a rootfs app. try again` |
| RFS-4-C08 | `could not read this app's releases. try again` |
| RFS-4-C09 | `<app> is a rootfs app, and a new rootfs instance cannot start from a copy of another database yet. create it empty, then load the data from your app` |
| RFS-4-C10 | `<app> is a rootfs app, and a rootfs app has no replicas yet` |
| RFS-4-C11 | `<app> already has <n> instances made before its first release, such as <host>. an app's first release decides its kind, and those instances were made for a binary app. delete them, ship again, then create them again` |

### CLI (instances_rootfs.go, instances_cli.go)

| id | text |
|---|---|
| RFS-4-C12 | `RUNTIME` |
| RFS-4-C13 | `WORKERS` |
| RFS-4-C14 | `binary` |
| RFS-4-C15 | `rootfs` |
| RFS-4-C16 | `rootfs, hibernates` |
| RFS-4-C17 | `<running>/<total>, <name> restarting` |
| RFS-4-C18 | `rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request` |
| RFS-4-C19 | `rootfs, hibernates when idle` |

### The sample app (examples/rails-shop)

| id | file | text |
|---|---|---|
| RFS-4-C20 | `app/views/pages/show.html.erb` | `Tables in its database: <tables>. Cable messages: <n>.` |
| RFS-4-C21 | `app/views/layouts/application.html.erb`, `app/views/pages/show.html.erb` | `shop` |
| RFS-4-C22 | `app/views/pages/show.html.erb` | `Enqueue a job` |
| RFS-4-C23 | `app/views/pages/show.html.erb` | `Jobs done: <done> of <total>` |
| RFS-4-C24 | `app/views/pages/show.html.erb` | `Heartbeats in the last hour: <n>` |
| RFS-4-C25 | `app/views/pages/show.html.erb` | `Upload a file` |
| RFS-4-C26 | `app/views/pages/show.html.erb` | `This page was cached at <time>.` |
| RFS-4-C27 | `v2.patch` | `Latest note: <note>` |
| RFS-4-C28 | `README.md` | `A small Rails 8 app that runs on CARLOS as a rootfs app. The guide Run a Rails app on your own boxes is built from it.` |
| RFS-4-C29 | `README.md` | `Build it with docker buildx for linux/arm64, check it with carlos ship --check, and ship it with carlos ship --rootfs. The guide has every step.` |

### docs/site/rootfs.md

| id | text |
|---|---|
| RFS-4-C30 | `Rootfs apps` |
| RFS-4-C31 | `A rootfs app is an app shipped as a read-only Linux image instead of a single binary. You build the image on your own machine, from a Dockerfile or anything else that makes an OCI image or a directory, and carlos ship --rootfs uploads it. The platform never builds anything and never pulls from a registry.` (fact) |
| RFS-4-C32 | `A rootfs app runs only on boxes your account owns: a fleet of yours on a deployment that runs apps for other people, or any box of a deployment run for one customer. The box must be on the nested layout and must have passed its rootfs check. The console refuses anywhere else, and so does the box.` |
| RFS-4-C33 | `What fixes an app's kind` |
| RFS-4-C34 | `An app's first release makes it a binary app or a rootfs app, and it stays that kind. A release of the other kind is refused when you ship it. To change kinds, create a new app.` |
| RFS-4-C35 | `Each instance takes its hibernation setting from the release it is created with, and keeps it. A rootfs app is always on unless that release was shipped with carlos ship --hibernate. A later release that asks for the other setting is refused when you ship it.` (fact, D4) |
| RFS-4-C36 | `Processes` |
| RFS-4-C37 | `The JSON file you pass to carlos ship --processes names the commands the image runs. Each is an argv array, either an absolute path or a name found on the image's PATH, with an optional env of plain values (never secrets) and an optional working_dir.` (fact) |
| RFS-4-C38 | `web is required, exactly one. It serves HTTP on CARLOS_SOCKET.` |
| RFS-4-C39 | `release is optional, at most one. It runs on every deploy, the first included, before the new web starts. It may run for ten minutes unless it sets timeout_sec.` (fact) |
| RFS-4-C40 | `console is optional, at most one. It is the command an interactive session starts. The platform never starts it on its own.` |
| RFS-4-C41 | `Any other name is a worker, up to four of them. A name is lowercase letters, digits and hyphens, starts with a letter, and is at most 16 characters long.` |
| RFS-4-C42 | `Commands are not run through a shell, so a $CARLOS_SOCKET written in a command is passed as it is. Read the variable in your server's config file instead, or run the command with sh -c if your image has a shell.` |
| RFS-4-C43 | `What every process gets` |
| RFS-4-C44 | `Every process of the instance gets the same environment: web, the workers, release and carlos run alike. That is the app's config bundle, the instance's own variables and secrets, its store's coordinates, and these:` (fact) |
| RFS-4-C45 | `CARLOS_SOCKET is the unix socket web serves HTTP on.` |
| RFS-4-C46 | `CARLOS_DB is the instance's SQLite database, the one file the platform replicates. An app that keeps its data somewhere else can ignore it.` |
| RFS-4-C47 | `CARLOS_HOST, CARLOS_REGION, CARLOS_CONTROL_SOCKET and CARLOS_PURGE mean what they mean for a binary instance, as [What an instance is started with](/docs/cli#what-an-instance-is-started-with) says.` (fact) |
| RFS-4-C48 | `Health` |
| RFS-4-C49 | `web must answer GET / on CARLOS_SOCKET with a status below 500 within 120 seconds of starting. Until it does, the instance does not serve and its workers do not start.` |
| RFS-4-C50 | `What it can write` |
| RFS-4-C51 | `The image is the instance's root filesystem, and it is read-only. An instance writes in two places: the directory CARLOS_DB is in, which is kept across restarts and deploys, and /tmp, which is empty at every start. /tmp is held in memory, so what is in it counts against the instance's memory.` |
| RFS-4-C52 | `Memory and CPU` |
| RFS-4-C53 | `All of an instance's processes share one memory and CPU limit, the same tiers a binary instance gets, 1 GB by default. A process that goes over it is stopped and started again.` (fact, D10) |
| RFS-4-C54 | `JIT compilers` |
| RFS-4-C55 | `Memory is never writable and executable at once, unless the release is shipped with carlos ship --jit. A JIT compiler needs that: Node, Bun and Deno, the JVM, Ruby's YJIT and PHP's opcache JIT. Ruby, PHP and Python run well without one.` (fact, R11) |
| RFS-4-C136 | `A release shipped with --jit has jit set in its manifest, and every process of its instances runs with that protection off: web, the workers, release, console, carlos run and interactive sessions. Nothing else about the instance changes. The setting belongs to the release, so a later release can turn it on or off.` (fact, R11) |
| RFS-4-C137 | `Node stops at start without --jit. node --jitless does run, but only as an interpreter and without WebAssembly, which makes most apps much slower. Ship a Node app with --jit instead.` (fact, R11) |
| RFS-4-C138 | `carlos ship --check warns when a process runs Node, Bun or Deno and the release is not shipped with --jit, because the check passes on your machine and the box then stops the process at start.` (fact, R11) |
| RFS-4-C56 | `Network` |
| RFS-4-C57 | `An instance can reach public addresses, such as an object store or a managed database's public endpoint. It cannot reach private addresses, the box it runs on, or the cloud's metadata service.` |
| RFS-4-C58 | `Deployments run for one customer` |
| RFS-4-C59 | `A deployment whose boxes all belong to one customer says so with CARLOS_DEPLOYMENT_SINGLE_TENANT=1, in the console's environment and in every box's host.env. A rootfs app can then run on any of its boxes, not only on a fleet. Leave it unset on a deployment that runs apps for other people. The console does not start if the value is anything but 0 or 1.` |
| RFS-4-C60 | `Dedicated pools do not count as a customer's own boxes yet, because nothing ties a pool to one account. On a deployment that runs apps for other people, a rootfs app cannot run in one.` |
| RFS-4-C61 | `Not in this version` |
| RFS-4-C62 | `More than one copy of an app across boxes, more than one SQLite database per instance, moving a rootfs instance to another fleet or region, and starting a new rootfs instance from a copy of another database.` |

### docs/site/rails.md

| id | text |
|---|---|
| RFS-4-C63 | `Run a Rails app on your own boxes` |
| RFS-4-C64 | `This guide takes a Rails 8 app from a Dockerfile to a running instance on boxes your account owns. The app runs from a read-only image you build on your own machine. Its web process and its job worker share one SQLite database, which the platform replicates, and uploads go to the app's own bucket.` |
| RFS-4-C65 | `You need Docker with buildx, the carlos CLI signed in to your console, and a fleet with at least one box. On a deployment that runs apps for other people, a rootfs app runs only on a fleet your account owns. [carlos fleets](/docs/cli#carlos-fleets) sets one up, and [Rootfs apps](/docs/rootfs) has the full contract.` |
| RFS-4-C66 | `The finished app is in the platform repository under examples/rails-shop. Every file this guide shows is taken from it.` |
| RFS-4-C67 | `The app` |
| RFS-4-C68 | `Start from rails new with SQLite. Rails 8 gives you Solid Queue, Solid Cache and Solid Cable, each with a database of its own. On CARLOS an instance has one database, so all three share it.` |
| RFS-4-C69 | `Puma` |
| RFS-4-C70 | `The platform gives the web process a unix socket to serve on, in CARLOS_SOCKET. Bind Puma to it and to nothing else. A process that listens on a TCP port instead never answers its health check.` |
| RFS-4-C71 | `puma.rb reads the socket from the environment because commands are not run through a shell. Without CARLOS_SOCKET, on your laptop, it listens on port 3000 as usual.` |
| RFS-4-C72 | `One database` |
| RFS-4-C73 | `CARLOS_DB is the path of the instance's database. It is the one file the platform replicates, and it is kept across restarts and deploys.` |
| RFS-4-C74 | `Point Solid Queue, Solid Cache and Solid Cable at the same database. Remove config.solid_queue.connects_to from config/environments/production.rb, remove database: from the production section of config/cache.yml, and remove connects_to from the production section of config/cable.yml. Each then uses the primary connection.` |
| RFS-4-C75 | `Their tables then need migrations of their own. Copy the table definitions from db/queue_schema.rb, db/cache_schema.rb and db/cable_schema.rb into three migrations, and delete the three schema files.` |
| RFS-4-C76 | `SQLite runs in WAL mode, so the web process and the worker can both write to the file.` |
| RFS-4-C77 | `Uploads` |
| RFS-4-C78 | `Keep uploads out of the image and out of the database. carlos store create gives the app a bucket and puts its coordinates in the app's environment. Point Active Storage at them:` |
| RFS-4-C79 | `Then set config.active_storage.service = :carlos in production.rb, and add the aws-sdk-s3 gem.` |
| RFS-4-C80 | `YJIT` |
| RFS-4-C81 | `Instances run with memory that cannot be written and executed at once, unless the release is shipped with carlos ship --jit, so YJIT cannot start without it. Rails 7.2 and later turn YJIT on by default. This app turns it off in production.rb with config.yjit = false. To keep YJIT, ship with --jit instead.` (fact, R11) |
| RFS-4-C82 | `The image` |
| RFS-4-C83 | `Build the image for arm64, which is what the boxes run. buildx does that on any machine, an Intel laptop included. When the image runs, its root filesystem is read-only, and only /tmp and the directory CARLOS_DB is in can be written.` |
| RFS-4-C84 | `tmp is a link to /tmp, because Rails writes pid and cache files there.` |
| RFS-4-C85 | `Bootsnap's cache is built into the image, and BOOTSNAP_READONLY keeps it from writing at run time.` |
| RFS-4-C86 | `Every file is readable by any user, because an instance does not run as root.` |
| RFS-4-C87 | `There is no ENTRYPOINT or CMD. The platform runs the commands processes.json names, and nothing else.` (fact, D4) |
| RFS-4-C88 | `The processes` |
| RFS-4-C89 | `processes.json, beside the Dockerfile, names the processes. carlos ship --processes reads it when it makes the release:` (fact, D4) |
| RFS-4-C90 | `web serves requests. worker runs beside it, from the same image, with the same environment and the same database.` |
| RFS-4-C91 | `release runs on every deploy, before the new web starts. Here it runs the migrations.` |
| RFS-4-C92 | `console is the command an interactive session starts. The platform never starts it on its own.` |
| RFS-4-C93 | `A rootfs app is always on. To let an instance sleep when nobody uses it, ship the app's first release with carlos ship --hibernate. An instance keeps the setting it was created with.` (fact, D4) |
| RFS-4-C94 | `Check it on your machine` |
| RFS-4-C95 | `carlos ship --check runs the image the way a box would: a read-only root, a private /tmp, a socket, a database, and the default memory limit. It needs Docker or Podman, and says what went wrong, such as a process that listened on a port, a write outside the instance's directory, or an image built for amd64.` (fact) |
| RFS-4-C96 | `Ship it` |
| RFS-4-C97 | `Create the app on your fleet, give it instances, a bucket and a secret key base. Then ship the image, promote it, and create the instance.` |
| RFS-4-C98 | `Ship before you create the instance. An app's first release makes it a rootfs app, and an instance takes that, and whether it hibernates, from the release when it is created.` |
| RFS-4-C99 | `The first start runs release, which migrates the empty database, then starts web, then the worker once web answers. carlos instances list shows the instance's runtime and its workers, and carlos logs shows all three processes.` |
| RFS-4-C100 | `carlos run runs a one-off command in the instance, from its current image. It does not reach instances on a fleet yet. On a deployment run for one customer it works like this:` (fact, D8) |
| RFS-4-C101 | `Deploys and migrations` |
| RFS-4-C102 | `A deploy starts the new web beside the old one and moves traffic once the new one answers. release runs first, from the new image, while the old version is still serving. So a migration has to work with the code that is already running: add a column, deploy, use it, and remove the old one in a later deploy.` |
| RFS-4-C103 | `When a migration cannot work that way, ship that release with --swap hold. The old version stops, release runs, and the new version starts. Requests wait for a few seconds while that happens.` |
| RFS-4-C104 | `If release fails or runs past its time limit, the old version keeps serving and the deploy stops for that instance. carlos instances list says so, and the next deploy tries again.` (fact) |
| RFS-4-C105 | `Rolling back a release does not roll back the database. carlos rollback brings the previous image back, and it runs against the schema the newer release left. This is the other reason a migration should work with the code before it.` |
| RFS-4-C106 | `During a deploy the old worker stops once the new web is healthy, and then the new worker starts. Two workers never run at once.` |
| RFS-4-C107 | `When something crashes` |
| RFS-4-C108 | `The platform starts the app when its box starts, starts web or a worker again when it crashes, and never waits for a visitor to do it. A worker that keeps crashing is started again with a growing delay, and never takes web down with it.` (fact) |
| RFS-4-C109 | `Limits` |
| RFS-4-C110 | `[Rootfs apps](/docs/rootfs) lists the limits. The ones a Rails app meets first: one memory limit for all its processes together, 120 seconds for web to answer after it starts, and at most four workers.` |

### docs/site/laravel-and-django.md

| id | text |
|---|---|
| RFS-4-C111 | `Laravel and Django` |
| RFS-4-C112 | `The Rails guide's shape works for any framework that runs on Linux. These notes cover what is different for Laravel and for Django. Read [the Rails guide](/docs/rails) first.` |
| RFS-4-C113 | `Laravel` |
| RFS-4-C114 | `Serve Laravel with FrankenPHP, which is one HTTP server process. php-fpm speaks FastCGI, not HTTP, so it cannot be web on its own. Bind FrankenPHP to the socket in its Caddyfile:` |
| RFS-4-C115 | `Point the sqlite connection at the instance's database in config/database.php, and set DB_CONNECTION=sqlite with carlos env set:` |
| RFS-4-C116 | `The processes: web runs FrankenPHP, a worker runs the queue, release runs the migrations, and console runs tinker. With the database queue driver the jobs live in the same database.` |
| RFS-4-C117 | `Caddy keeps state in its data and config directories. Point them at /tmp with XDG_DATA_HOME and XDG_CONFIG_HOME in web's env, and turn Caddy's admin endpoint off.` |
| RFS-4-C118 | `For uploads, Laravel's s3 disk takes the bucket, region and keys from CARLOS_STORE_BUCKET, CARLOS_STORE_REGION, CARLOS_STORE_ACCESS_KEY and CARLOS_STORE_SECRET_KEY in config/filesystems.php.` |
| RFS-4-C119 | `Leave the opcache JIT off, as it is by default. opcache itself is fine.` |
| RFS-4-C120 | `Django` |
| RFS-4-C121 | `Serve Django with Gunicorn, which binds a unix socket itself. Give it the path in gunicorn.conf.py, since commands are not run through a shell:` |
| RFS-4-C122 | `In settings.py, use the sqlite3 engine with NAME set to os.environ["CARLOS_DB"].` |
| RFS-4-C123 | `The processes: web runs gunicorn -c gunicorn.conf.py with your WSGI module, release runs python manage.py migrate --noinput, and console runs python manage.py shell. A worker is whatever your task queue runs. Pick one that keeps its jobs in the database, so it shares the instance's database.` |
| RFS-4-C124 | `Collect static files when you build the image, and serve them with WhiteNoise. They only need to be read, so the read-only image is fine.` |
| RFS-4-C125 | `For uploads, django-storages' S3 backend takes the bucket, region and keys from CARLOS_STORE_BUCKET, CARLOS_STORE_REGION, CARLOS_STORE_ACCESS_KEY and CARLOS_STORE_SECRET_KEY in settings.py.` |
| RFS-4-C126 | `Python's own JIT is off unless you build Python with it. Leave it off.` |

### docs/site/cli.md and docs/site/nav.json

| id | file | text |
|---|---|---|
| RFS-4-C127 | `cli.md` (carlos instances) | For a rootfs app, RUNTIME says `rootfs`, or `rootfs, hibernates` for an instance that sleeps when idle. WORKERS counts the instance's running workers out of the ones it declares, and names a worker that keeps crashing. A binary instance shows `binary` and a dash. |
| RFS-4-C128 | `cli.md` (carlos apps) | `A rootfs app stays on boxes your account owns. On a deployment that runs apps for other people, --target "" is refused for it, and so is moving it to another fleet while it has instances. [Rootfs apps](/docs/rootfs) says why.` |
| RFS-4-C129 | `nav.json` label | `Rootfs apps` |
| RFS-4-C130 | `nav.json` blurb | `What a rootfs app's image is started with, what it can write, and where it may run.` |
| RFS-4-C131 | `nav.json` label | `Run a Rails app` |
| RFS-4-C132 | `nav.json` blurb | `Build a Rails 8 app into an image, ship it, and run it with a worker on your own boxes.` |
| RFS-4-C133 | `nav.json` label | `Laravel and Django` |
| RFS-4-C134 | `nav.json` blurb | `What changes from the Rails guide for a Laravel or a Django app.` |
| RFS-4-C135 | `nav.json` section | `Guides` |

(The WORKERS count `<running>/<total>` alone is a number, not copy, so it has no row. RFS-4-C20, unused in the first draft, is the sample page's database line.)

---

## Self-review notes

- Spec coverage. §5.7 console half: Tasks 2 to 4 and 5a (the fleet owner record the box proves ownership with; shared → own fleet only, single-tenant → anywhere, pools never, readiness from `rootfs_ready`). §5.0: Task 2 (`rootfsHeadFor`), Task 3 (mint), Task 5 (the first-release gap the mint rule leaves). §5.6 version floor: Task 2's readiness check; the plans-caps paragraph: the "What Plan 3b must honour" section and `TestRootfsCreateUnderPlansMintsAlwaysOn`. §5.5 moves refuse: Task 4. §5.9 today's reach: row C57 (Plan 5 rewrites it when the egress grant lands). §6 step 1 and §6.1: Tasks 8 and 11, each §6.1 item a Task 11 step. §8 "sample end to end on a dev fleet box, production-wired": Task 11, and the through-the-console witness in Task 6. §9: Tasks 7 and 9, all prose as deck rows. §5.11's docs half (R11): Task 7's JIT section (C54, C55, C136 to C138) and the Rails guide's YJIT row (C81). Finding 13's retry repair: Task 5a.
- Not here, by design: the box refusal and probe (Plan 2), the record field, its validation and its other writers (Plan 3), `carlos console` and `run -it` docs (Plan 6), the egress grant (Plan 5), the `carlos status --layout` flat-neighbour warning on fleet boxes (spec §5.7 last bullet: no plan of the series owns it; the warning is box-side and exists for every box today, so nothing is expected to change, and the index lists it for Paul to confirm).
- A thing found while reading, for Plan 3: the domains pass mints a platform apex by copying another route's `Kind`, `Socket` and `Region` (`mintedRoute`, `internal/domains/reconcile.go:881`) and copies no `Runtime`. A rootfs app whose instance is not at its own apex label gets an apex row with `Runtime ""`. Plan 3 should say what that row does; the guide avoids the case by creating the instance at the apex (`shop.k3x.example.com`).
- Type consistency: `rootfsHead`, `rootfsHeadFor`, `rootfsPlacementRefusal`, `rootfsOnOwnBoxes`, `rootfsReadyRefusal`, `boxRootfsReady`, `rootfsPlaceRefusal`, `firstRootfsShipRefusal`, `workerView`/`apiWorker`, `runtimeCell`, `workersCell`, `instanceRuntimeLine` are each defined once and used with the same signature.
- Proportion: code blocks are tests and the sample's quoted files; the door changes are signatures, orders and placements.
