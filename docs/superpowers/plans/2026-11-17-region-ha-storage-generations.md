# Region HA storage generations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every take of an HA instance's lease writes its Litestream replica into its own generation prefix, so a late write from an earlier holder can never replace the successor's history; then the rev 6.7 wait and N-HA9's expiry wait go.

**Architecture:** A take reads `<loc>/head.json`, copies the predecessor's restore plan (by exact version, ending at its newest L0 TXID) into `<loc>/g-<N>/`, restores locally from it, and switches head.json by `If-Match`. Writers are confined to their generation; every reader resolves the generation through one resolver and binds to it for the whole read. A box env switch turns migration on per group; slice 0 makes every binary at the floor refuse a generations lock outright.

**Tech Stack:** Go, Litestream v0.5.14 (`CalcRestorePlan`, `ReplicaClient`), S3 (`CopyObject` by version id, conditional PUT), `internal/leasetest` fake S3, MinIO contract job, `internal/sim/regionha`.

**Spec:** `docs/superpowers/specs/2026-11-12-region-ha-storage-generations-design.md` (rev 4, approved 2026-11-15, §10). Line numbers in the spec are at 08aed1c1; this plan's are at 74121668.

## Global Constraints

- Branches: **`ha-generations-floor`** (Task 0, slice 0) merges first and rides the next release. **`ha-generations`** (Tasks 1-12, slices 1-4) is cut from main after Task 0 merges.
- Generation name: `g-%020d` of the lock generation N the take wrote (`g-00000000000000000042`). The root generation is `hostclaim.RootGeneration` (`"@root"`).
- head.json: `<loc>/head.json`, fields exactly as spec §3.1 (`v`=1, `generation`, `created_by{lock_generation,box,iid,lifetime,at}`, `start_txid`, `predecessor`, `history[]{generation,start_txid,created_at,ended_at}`). No version ids anywhere in it.
- Lock fields: held generations lock carries `carlos_generation` (the holder's generation name); a generations release marker is owner `released/v1;ref=<box>;iid=<iid>;gen=1` with record field `carlos_release_g` (never `carlos_release`).
- Capability: `replica-generations-1` (published by every box at this release). Switch: box env `CARLOS_HA_GENERATIONS` = unset/`0` (off), `on` (generations; acquire table unchanged), `fast` (generations plus the slice-4 table change). Set per group by the release manager (8a3d302); never set by this branch on any live pool.
- The gate (spec §9), corrected after Astra plan R1 finding 3 (ruling A, 8a3d302 for Paul, 2026-11-17: enforced, refuse up front): `ha_floor` is **not** a hard gate (`grouproll.Floor` reports a below-floor release as DR-4, floor.go:164,186, and a lock-free member rolls on, dr4.go:76). Task 13 adds an enforced generations floor: group config `generations_floor` (a release); while it is set, `Floor` and the roll's candidate check **refuse** (never DR-4) a roll or replacement to a release below it, and any present edges file without `replica-generations-1`. Slice 0 still makes any box at or above Task 0's release refuse a generations lock.
- Restore window and history: 7 days (`SnapshotRetention`, lease.go:96). Abandoned prefixes are retired after 1 day.
- Copies: `VersionedStore.CopyVersion(..., createOnly=true)` (versioned.go:219), at most 8 in parallel. A planned file over 5 GiB refuses the take (single-part copy limit; multipart is a follow-up).
- Request budget (state it in the branch description and test it): **steady state adds zero requests per box per day** (no poll, no timer). Per take: 1 GET head.json, 1+ ListObjectVersions pages of G, one CopyObject per planned file, 1 PUT head.json, 1 PUT manifest (files fence), 1 ListDirs for retirement plus the deletes of retired generations. Per reader: 1 GET head.json per resolution (a bound GET carrying a generation reads no head).
- Local tests: targeted `go test ./internal/<pkg>/ -run <Test> -count=1` only; never `go test ./...` or `make test` on docs-t1. CI on amadan is the gate. Socket-binding packages (activator, host, edge) run with the sandbox off and `TMPDIR=$(mktemp -d /tmp/g/hagen.XXXX)`; delete only that exact directory afterwards, never by glob.
- Commit subjects under 80 characters; no em dashes in any human-facing text; no tenant names in fixtures (`shop.example.com`).
- No user-facing copy in this branch: log lines and page bodies only. The runbook and `/docs/high-availability` changes are owed at switch-on, through copy review.

## Review Focus

1. **A lock renewal drops `carlos_generation`.** `renewLease` (createlease.go:68) and `putLock` (legacytake.go:152) marshal a bare `litestream.Lease`; after the first renewal an old binary would see an ordinary HA lock. Task 1 pins it: a renewed generations lock still carries the field.
2. **The switch turned off, or a mixed pool, after a host has head.json.** Generations mode is sticky in the lock (Task 1), so a later take stays in it whatever the switch says; a non-generations lock over a host with head.json refuses the wake (Task 5); a slice-0-only box refuses a generations lock; Task 13 keeps below-floor binaries out of the group.
3. **A wake that dies between copy and switch.** `g-N` is left unreferenced; the next take starts again from G (head unchanged), and retirement deletes `g-N` only after a day and only if `N` is below the current holder's generation. Tasks 4 and 9 test it.
4. **An old CLI's door read across a head switch.** Refused for generations hosts (409), never resolved per request (Astra plan R1 finding 6). Task 8 tests the old request sequence.
5. **A take whose copy outlives the lease.** Large plans copy for seconds to minutes. Task 4 test: `Held.Err()` non-nil before the switch makes the switch refuse and write nothing.

---

## Task 0: Slice 0, unknown-field refusal (branch `ha-generations-floor`)

**Files:**
- Modify: `internal/hafresh/lock.go` (`View`, `DecodeLock` :117), `internal/hafresh/acquire.go` (`DecideAcquire` :87, reasons :55-65)
- Modify: `internal/lease/legacytake.go` (decide func at :61-67)
- Modify: `internal/sim/regionha/rules_test.go` only if the table wrapper needs the new reason
- Test: `internal/hafresh/acquire_test.go`, `internal/hafresh/lock_test.go` (create if absent), `internal/lease/ha_test.go`

**Interfaces:**
- Produces: `View.Unknown []string` (sorted lock-body keys starting `carlos_` that this binary does not know); `ReasonUnknownField = "unknown lock field"`; known set in this slice: `generation`, `expires_at`, `owner`, `carlos_release`. Non-`carlos_` unknown keys are ignored (Litestream may add fields).

- [ ] **Step 1: Write the failing tests**
  - `TestDecodeLockListsUnknownCarlosFields`: body `{"generation":3,"expires_at":"2026-11-17T00:00:00Z","owner":"box/v1;ref=a;iid=i-1;pid=1;ha=1","carlos_generation":"g-00000000000000000003","x_other":1}` → `View.Unknown == []string{"carlos_generation"}`.
  - `TestDecideAcquireRefusesUnknownField`: for each of a held HA lock, a clean marker, an expired other-box lock and a same-box lock, adding `carlos_release_g` (or `carlos_generation`) gives `ActRefuse` with `ReasonUnknownField`; the row sits before the marker row.
  - `TestLegacyAcquireRefusesUnknownField` (lease, beside `TestLegacyAcquireRefusesHALock` ha_test.go:286): a non-HA owner plus `carlos_generation` is refused with `*HALockError` and nothing is written (lock ETag unchanged).
- [ ] **Step 2: Run** `go test ./internal/hafresh/ ./internal/lease/ -run 'UnknownField|UnknownCarlos' -count=1` → FAIL.
- [ ] **Step 3: Implement.** `DecodeLock` decodes the body a second time into `map[string]json.RawMessage` and fills `Unknown`. `DecideAcquire` adds the refusal as the first row after pool eligibility. The legacy decide refuses when `v.HAOn() || len(v.Unknown) > 0`.
- [ ] **Step 4: Run** the same tests plus `go test ./internal/hafresh/ -count=1` and `go test ./internal/sim/regionha/ -count=1` → PASS.
- [ ] **Step 5: Census, review, merge.** `make census-card`; CLAIMS for the changed units; `make census-propose NAME=ha-generations-floor`; Astra task review (the round budget applies); census verdict on #280; CI green; squash-merge with `-expect`. Report to 8a3d302: the floor release is the next release that carries this.

---

## Task 1: Lock and marker formats for generations hosts

> **Corrections (Astra plan R1, findings 4 and 5; replace the Interfaces below where they differ):**
> - Do not add a second marker field to `Lock`. `DecodeLock` maps `carlos_release_g` into the existing `Lock.Release` and sets `Marker.Gen bool \`json:"-"\``; `MarkerOwner(m)` appends `;gen=1` when `m.Gen`; `MarkerBody` writes `carlos_release_g` and the gen owner when `m.Gen`. Every consumer of `Lock.Release` and `MarkerOwner` then works unchanged. Inventory them anyway and test each with both formats: `activator/haduties.go:66,315,326`, `handover.go:460`, `haadopt.go:66,196,245,269,274`, `poolwithdrawal.go:190,196`, `host/hadepartures_scan.go:46,59,305`, `haplacement.go:66`, `hacache.go:421`, `haleaseloss.go:250`, `hasuspectholder.go:54`, `haforward.go:248`, `hawake.go:547` (grep `Lock.Release` repo-wide again before starting).
> - Generations mode is **sticky and derived inside each CAS round** of `classifyAndTake`: the next lock carries `carlos_generation = replicagen.Name(next generation)` when the classified view is a generations lock (`GenName != ""` or `Release.Gen`) **or** the switch is on; never from an optional caller argument. Renewal, transfer, release and late-acquire cleanup preserve it. Adoption (`haadopt.go:322,368`) gets it for free; test adoption and a crash right after acquire, before any head read.
> - Drop `StampGenerations`. A lock without generations mode over a host whose head.json exists is refused (Task 5), never stamped.


**Files:**
- Modify: `internal/hafresh/lock.go` (`Lock` :67, `MarkerOwner` :95, `MarkerBody` :107, `HAOn` :132), `internal/hafresh/acquire.go`, `internal/hafresh/keep.go`
- Modify: `internal/lease/legacytake.go` (`putLock` :152, `classifyAndTake` :93), `internal/lease/createlease.go` (`renewLease` :68), `internal/lease/release.go` (`releaseWithMarker` :58, `putMarker` :88), `internal/lease/lease.go` (`Held` :142), `internal/lease/ha.go` (`acquireHARestricted` :75)
- Test: `internal/hafresh/lock_test.go`, `internal/lease/generations_lock_test.go`

**Interfaces:**
- Produces in hafresh: `Lock.GenName string \`json:"carlos_generation,omitempty"\``; `Lock.ReleaseG *Marker \`json:"carlos_release_g,omitempty"\``; `func (l Lock) Marker() *Marker` (ReleaseG if set, else Release); `func (v View) Generations() bool` (GenName != "" or ReleaseG != nil); `func GenMarkerBody(generation int64, m Marker) ([]byte, error)` (owner `MarkerOwner(m)+";gen=1"`, record in `carlos_release_g`). The known-field set gains `carlos_generation` and `carlos_release_g`.
- Produces in lease: `func (h *Held) LockGeneration() int64` (the generation the take wrote); an HA acquire option `GenName string` on the acquire path (`AcquireHAForDuty` gains a variadic or options field; keep the existing callers compiling) that writes `carlos_generation` at the take; `func (h *Held) StampGenerations(ctx context.Context) error` (an immediate If-Match renewal that adds the field to a lock written without it). Every lock write (`putLock`, `renewLease`) marshals one struct `lockBody{Generation, ExpiresAt, Owner, GenName omitempty}` so a renewal keeps the field. A Held whose lock carries `GenName` releases with `GenMarkerBody`.

- [ ] **Step 1: Write the failing tests**
  - `TestRenewKeepsCarlosGeneration`: acquire HA with `GenName "g-…07"`, force one renewal, decode the stored body: `GenName` still set, owner unchanged.
  - `TestGenerationsReleaseUsesGenMarker`: release (clean, unclean, settled) of a generations Held writes owner suffix `;gen=1`, `ReleaseG` set, `Release` nil.
  - `TestOldBinaryRefusesGenMarker` (hafresh): decode a gen marker body into a View with `ReleaseG` and `Unknown` stripped (what a pre-slice-0 binary sees); `HAOn()` is true and `DecideAcquire` returns `ReasonBadMarker`; a legacy take returns `*HALockError`.
  - `TestStampGenerationsAddsFieldBeforeAnyCopy`: Held without the field, `StampGenerations`, body now carries it; a lost If-Match returns an error and writes nothing.
  - `TestDecideKeepReadsGenMarker`: `DecideKeep` treats `ReleaseG` like `Release`.
- [ ] **Step 2: Run** `go test ./internal/hafresh/ ./internal/lease/ -run 'CarlosGeneration|GenMarker|StampGenerations|KeepReadsGen' -count=1` → FAIL.
- [ ] **Step 3: Implement.** Replace every read of `Lock.Release` in hafresh and lease with `Lock.Marker()` (grep `\.Release\b` in both packages; `MarkerOpensAt` callers included).
- [ ] **Step 4: Run** the tests plus `go test ./internal/hafresh/ -count=1`, `go test ./internal/lease/ -run 'HA|Marker|Renew|Legacy' -count=1` → PASS.
- [ ] **Step 5: Commit** `lease: generations lock and marker formats`.

---

## Task 2: Generation names, the shared prefix helper and head.json

> **Corrections (Astra plan R1, findings 2 and 7):** `Valid(name)` is strict (`@root` or `^g-[0-9]{20}$`) and is what head.json, the resolver and the door use. Claim compatibility is a separate `ValidClaim(gen string)` that keeps today's component checks (`hostbox/writer.go:82`, `genselect/select.go:109`), so claim generation `"42"` still works. `Prefix` returns the slash-terminated **object** prefix; add `ClientPath(loc, name string) string` returning the slashless path a Litestream client's `Path` takes (`loc` for `@root`, `loc+"/"+name` otherwise), because Litestream joins with `/` itself (`s3/replica_client.go:655,703`).


**Files:**
- Create: `internal/replicagen/replicagen.go`, `internal/replicagen/replicagen_test.go`
- Create: `internal/lease/head.go`, `internal/lease/head_test.go`
- Modify: `internal/hostbox/writer.go:80`, `internal/moves/source.go:30`, `internal/genselect/select.go:120` (fold onto the helper; behaviour unchanged)

**Interfaces:**
- Produces in replicagen: `func Name(lockGen int64) string` (`g-%020d`); `func Valid(name string) bool` (`@root` or `^g-[0-9]{20}$`, or the claim form `g-<claim gen>` the three twins accept today, which `ClaimName(gen string) string` builds); `func Prefix(loc, name string) string` (`@root` → `loc+"/"`, else `loc+"/"+name+"/"`; `loc` without trailing slash; callers that hold a slash-terminated location trim it).
- Produces in lease: `type Head struct` exactly per spec §3.1 (`HeadCreator`, `HeadHistory` named types); `func ReadHead(ctx context.Context, st release.Store, loc string) (h Head, etag string, found bool, err error)` (not-found via `errors.Is(err, os.ErrNotExist)`; a body with `v != 1` or an invalid generation name is an error, never "absent"); `func PutHead(ctx context.Context, st release.Store, loc string, h Head, ifMatch string) (string, error)` (`ifMatch ""` = create-only; conflict is `release.ErrCASConflict`); `func TrimHistory(h []HeadHistory, now time.Time, window time.Duration) []HeadHistory`.

- [ ] **Step 1: Write the failing tests**
  - `TestNameSortsAndRoundTrips`: `Name(42) == "g-00000000000000000042"`, `Name(9) < Name(10)` lexically, `Valid` refuses `g-42`, `g-0000…42/`, `../x`.
  - `TestPrefixMatchesTheThreeTwins`: for `@root` and a claim generation, `Prefix` equals what `hostbox.GenerationPrefix`, `moves.ReplicaSource` and `genselect.prefix` returned before the fold (table of literal expected strings).
  - `TestHeadRoundTripAndCAS`: PutHead create-only, second create-only conflicts, If-Match with a stale ETag conflicts; ReadHead of a `v:2` body errors.
  - `TestTrimHistoryDropsEndedOutsideWindow`: entries with `ended_at` older than 7 days are dropped; order newest first is kept.
- [ ] **Step 2: Run** `go test ./internal/replicagen/ ./internal/lease/ -run 'Name|Prefix|Head|TrimHistory' -count=1` → FAIL.
- [ ] **Step 3: Implement**; the twins delegate to `replicagen.Prefix`. `go test ./internal/hostbox/ ./internal/moves/ ./internal/genselect/ -count=1` stays green.
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `replicagen: one generation prefix helper; lease: head.json`.

---

## Task 3: The start plan and the copy (spec §4 steps 3-4)

> **Corrections (Astra plan R1, findings 7 and 10):** the snapshot-above-L0 fixture is L9 `[1..9]`, L9 `[1..12]`, L0 `[10..10]` (a base is needed; without one the plan correctly fails with `ErrTxNotAvailable`). The immunity test overwrites the source **between the listing and the copy** and asserts the copied bytes are the listed version's; a request log asserts every CopyObject carries `?versionId=` (the fake falls back to the current version without one, `leasetest/s3server.go:435`). Add `TestPlanStartRefusesFileOver5GiB` (size from the listing, zero copies) and `TestPlanStartFailsOnAFailedPage` (`FailListAfterPages`: an error, not a refusal, zero copies).


**Files:**
- Create: `internal/lease/genstart.go`, `internal/lease/genstart_test.go`

**Interfaces:**
- Consumes: `VersionedStore.ListVersions` / `CopyVersion` (versioned.go), `litestream.CalcRestorePlan(ctx, client, txID, time.Time{}, logger)` (replica.go:1441), `replicagen.Prefix`.
- Produces: `type StartPlan struct{ From string; T uint64; Files []PlannedFile; Empty bool }`, `type PlannedFile struct{ Level int; Min, Max uint64; Key, VersionID string; Size int64 }`; `func PlanStart(ctx context.Context, vs VersionedStore, bucket, loc string, head Head, headFound bool, cleanTXID uint64) (StartPlan, error)`; `func CopyStart(ctx context.Context, vs VersionedStore, bucket, loc string, p StartPlan, to string) error`; `type StartRefusal struct{ Reason string }` (an `error`) with reasons `"no_l0"`, `"no_plan_to_l0"`, `"clean_marker_above_l0"`, `"empty_plan_with_data"`, `"file_over_5gib"`.

Rules (spec §4, written once here): list G's current versions (`IsLatest && !DeleteMarker`) of LTX keys only (parse `<level>/<min>-<max>.ltx` under G's prefix with `ltx.ParseFilename`; skip anything else, `head.json`, `lock.json`, `files/`, other `g-*/`). T is the highest MaxTXID at level 0. Plan with `CalcRestorePlan` over an in-memory pinned `ReplicaClient` whose `LTXFiles` returns only files with MaxTXID ≤ T (CreatedAt = LastModified), target T. The copy set is the plan plus the L0 file ending at T if the plan did not end with it. `Empty` is true only when `headFound`, `head.StartTXID == 0`, `head.Predecessor == ""` and G holds no LTX file (an empty first generation whose box died before its first upload). An absent head over an empty root is never reached here: the acquire's emptiness proof sends it to step 0. Refusals: no L0 and not Empty; `ErrTxNotAvailable` or a plan ending below T; `cleanTXID > T`; no plan files while G holds any LTX file; any file over 5 GiB. A failed or truncated listing is an error, not a refusal.

- [ ] **Step 1: Write the failing tests** (all against `leasetest.NewVersionedBucket`):
  - `TestPlanStartSkipsSnapshotAboveL0`: G holds L9 [1..12], L0 [10..10]; T=10, the L9 is not in the plan, the plan ends at 10 and includes L0 [10..10].
  - `TestPlanStartDrainRelease`: L9 [1..20] and L0 [20..20]: both copied, T=20.
  - `TestPlanStartRefusesNoL0` / `…NoPlanToL0` (gap at L0 below T with no covering snapshot) / `…CleanMarkerAboveL0` (cleanTXID 21, T 20): each returns `*StartRefusal` with its reason and makes zero CopyObject calls.
  - `TestPlanStartEmptyFirstGeneration`: head `{start_txid:0, predecessor:""}`, G empty → `Empty`, no refusal.
  - `TestCopyStartIsImmuneToALaterOverwrite`: copy, then overwrite the source key with other bytes; reading `g-N`'s object returns the copied version's bytes.
  - `TestCopyStartCountsRequests`: a plan of k files makes exactly 1 list page and k copies (counting store wrapper).
- [ ] **Step 2: Run** `go test ./internal/lease/ -run 'PlanStart|CopyStart' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `lease: plan a generation start at the newest L0 and copy it`.

---

## Task 4: The take on Held, the confined writer and the witness (spec §4, §5.1)

> **Corrections (Astra plan R1, findings 1, 2 and 10):**
> - `Replicate` spends the Held (`lease.go:423,450`; `Held.Err()` then returns `ErrSpent`). The writer's health check is the transferred renewer's (`rn.Err()`), the same one the Replicator carries, not `Held.Err()`. Test a write, a compaction and the final sync **after** `Replicate` returns, then refusal after the lease is lost.
> - The inner client's `Path` is `replicagen.ClientPath(loc, gen)` (slashless). Test exact S3 keys through the real `lss3` client against the fake: copies at `g-N/0000/…`, writes at `g-N/0000/…`, never `g-N//`.
> - Retention: Litestream deletes with `DeleteObjects` (`s3/replica_client.go:1083`), which the fake lacks. Add a `POST ?delete` handler to `leasetest/s3server.go` (bare-key deletes per object, delete markers as S3 does) and assert in `TestGenerationWriterRunsRetention` that the objects are gone.
> - `Switch` checks the renewer's health before the PUT (Review Focus 5).


**Files:**
- Create: `internal/lease/gentake.go`, `internal/lease/gentake_test.go`
- Modify: `internal/lease/claimgeneration.go` (`generationClient` :90), `internal/lease/lease.go` (`newStore` :460-495)
- Create: `internal/lease/stale_holder_witness_test.go` (cherry-pick 8e8a00a0's file, then adapt)

**Interfaces:**
- Consumes: Tasks 1-3.
- Produces: `type Take struct` with `Generation, Predecessor string; StartTXID uint64; Empty bool`; `func (h *Held) StartGeneration(ctx context.Context, st release.Store, vs VersionedStore, opt TakeOptions) (*Take, error)` (steps 0-4; `TakeOptions{First bool; CleanTXID uint64; Self hafresh.Self; Lifetime string}`); `func (t *Take) Reader() litestream.ReplicaClient` (read-only, bound to `g-N`, for the local restore); `func (t *Take) Switch(ctx context.Context) error` (step 5); `var ErrHeadMoved = errors.New("lease: head moved during the take")`; `func RestoreTake(ctx context.Context, dbPath string, t *Take) (bool, error)`. After `Switch`, `Held.Replicate` writes only to `g-N`.

Behaviour: step 0 (`First`) puts head.json for an empty `g-N` create-only and returns `Empty`. Otherwise read head (absent → G=`@root`, switch create-only), `PlanStart`, `CopyStart` to `g-N`. `Switch` checks `h.Err() == nil`, writes head (`predecessor` G, `history` = G's entry prepended with `ended_at` now, trimmed), If-Match E; a conflict returns `ErrHeadMoved` and deletes nothing. The generation writer is `generationClient` in a writer mode: inner client built at `replicagen.Prefix(loc, gen)`, every request checks `h.Err()`, `DeleteLTXFiles` allowed (retention on: `newStore` only disables retention for claim bindings), and a constructor check that the inner client's `Path` equals the generation prefix. The HA fence gate wrapper (lease.go:436-439) still wraps it.

- [ ] **Step 1: Write the failing tests**
  - Witness: adapt `TestWitnessLateWriteFromAnEarlierHolderKeepsTheSuccessorsHistory` (8e8a00a0) so A and B both acquire HA with `GenName` and go through `StartGeneration`/`RestoreTake`/`Switch`/`Replicate`; the final restore uses `ResolveReplica` (Task 6; until then a test helper reading head.json). Assertions unchanged: no B object replaced; restore holds `b-only` 1, `a-only` 0, `row-%` 10. Add: every key A sent is under A's generation.
  - `TestTakeHeadRaceSecondSwitchGets412`: two takes from the same E; the second `Switch` returns `ErrHeadMoved`; head names the first; the loser's `g-M` objects remain (unreferenced).
  - `TestTakeLateSwitchBeforeSuccessorRead`: a late switch PUT lands before B's step 1; B copies from that generation.
  - `TestSwitchRefusesUnhealthyLease`: poison the Held before `Switch`: error, head unchanged.
  - `TestGenerationWriterRefusesForeignPath` and `TestGenerationWriterRunsRetention`: a constructed client at another path refuses; L0 retention deletes inside `g-N` succeed.
  - `TestFirstWakeCreatesEmptyGeneration` and `TestEmptyGenerationNextTakeStartsAfresh` (spec §12).
- [ ] **Step 2: Run** `go test ./internal/lease/ -run 'Witness|Take|GenerationWriter|FirstWake|EmptyGeneration' -count=1` → FAIL (the witness fails as on 8e8a00a0).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS, then `go test ./internal/lease/ -run 'Replicate|Claim|Generation|Release' -count=1` → PASS.
- [ ] **Step 5: Commit** `lease: take a generation, switch head.json, write only there`.

---

## Task 5: Wake wiring, the switch, the files fence and refusals (spec §4, §7, §9)

> **Corrections (Astra plan R1, findings 5 and 7):** step (a) becomes: if the lock is not in generations mode (Task 1), GET head.json once; absent → today's path; present → refuse the wake (`ha_generation_refused reason=lock_not_generations`, page): a host with head.json is only ever taken in generations mode. That GET is the one added request for a switch-off HA wake; `TestHAWakeSwitchOffNoHeadUnchanged` asserts exactly one added GET, and `StartGeneration` reuses the head (body and ETag) read here rather than reading it again. Rename `TestHAWakeSwitchOffHeadPresentStampsFirst` to `TestHAWakeNonGenerationsLockWithHeadRefuses` (zero copies, head unchanged, one page).


**Files:**
- Modify: `internal/activator/hawake.go` (`haWake` :181, `acquireClassified` :334-432, `restoreHA` :510-575, `restoreFilesClean` :732), `internal/activator/activator.go` (`doWake` :2611), `internal/activator/hasuspectholder.go`, `internal/activator/hafiles.go` (`stageWakeFiles` :212)
- Modify: `internal/hostfiles/manifest.go` (`Manifest` :64), `internal/hostfiles/publisher.go` (`OpenBaseline` :168)
- Modify: `internal/host/edgesfile.go` (`edgesFileCapabilities` :225)
- Test: `internal/activator/hagenerations_test.go`, `internal/hostfiles/fence_test.go`, `internal/host/edgesfile_test.go`

**Interfaces:**
- Consumes: Task 4's `StartGeneration`, `RestoreTake`, `Switch`, `ErrHeadMoved`; Task 1's `StampGenerations`, `LockGeneration`.
- Produces: `haWake.held *lease.Held`; `func generationsSwitch(getenv func(string) string) (on, fast bool)`; `Manifest.LockGeneration int64 \`json:"lock_generation,omitempty"\``; `func FenceManifest(ctx context.Context, s release.Store, prefix string, b Baseline, lockGen int64) (Baseline, error)` (exists: rewrite unchanged plus `lock_generation`, If-Match `b.ETag`; absent: create an empty v2 manifest stamped, If-None-Match); capability `replica-generations-1` always published.

Wake order inside `restoreHA`: (a) if the switch is off and the lock has no `GenName`, read head.json; absent → today's path, unchanged; present → `StampGenerations` first. (b) `StartGeneration` (`First` = `v.Absent`; `CleanTXID` = the marker's TXID when clean). (c) keep rule: `DecideKeep` and `T == marker.TXID`, else `RestoreTake`, `lease.CheckDB`. (d) files restore as today, then `FenceManifest`, and its result is the publisher baseline. (e) `Switch`. All before spawn (activator.go:3228). `*StartRefusal` fails the wake, logs `ha_generation_refused reason=<r>` and pages through the suspect-holder pager (warning, hourly per host). `ErrHeadMoved` or a fence conflict: the wake gives back (settled marker: nothing replicated) and `doWake` retries `doWakeOnce` once.

- [ ] **Step 1: Write the failing tests**
  - `TestHAWakeTakesAGeneration` (fake bucket, HA route): after the wake, head names `g-<LockGeneration>`, the restored DB has the predecessor's rows, the replicator writes only under that prefix.
  - `TestHAWakeSwitchOffHeadPresentStampsFirst`: switch unset, head present: lock re-stamped before the first CopyObject (ordered request log), take proceeds.
  - `TestHAWakeSwitchOffNoHeadUnchanged`: switch unset, no head: zero new requests beyond today's (request-count assertion) and the root restore.
  - `TestHAWakeRefusalPages`: G without L0 → wake fails, one page, zero copies, head unchanged.
  - `TestHAWakeHeadMovedRetriesOnce`: inject one 412 on head PUT: two acquires, one success; a second 412 fails the wake.
  - `TestFenceManifestStampsAndBlocksALateWrite` (hostfiles): with a manifest, a late CAS with the pre-fence ETag gets `ErrCASConflict`; without one, a late create-only PUT conflicts; the publisher's first `Commit` after `OpenBaseline(fenced)` succeeds.
  - `TestEdgesFilePublishesGenerationsCapability`.
- [ ] **Step 2: Run** (sandbox off, own TMPDIR) `go test ./internal/activator/ -run 'HAWake.*Generation|SwitchOff|HAWakeRefusal|HeadMoved' -count=1`, `go test ./internal/hostfiles/ -run Fence -count=1`, `go test ./internal/host/ -run GenerationsCapability -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same plus `go test ./internal/activator/ -run 'HA|Restore|Keep' -count=1` → PASS.
- [ ] **Step 5: Commit** `activator: HA wakes take a generation before serving`.

---

## Task 6: The resolver and the box-side readers (spec §6.1, §6.2)

> **Corrections (Astra plan R1, findings 9 and 11):** the G4 guard resolves imports by package path (any alias of `litestream/s3`), fails on `lss3.NewReplicaClient`, on a composite literal of `lss3.ReplicaClient`, and on `newReplicaClientForUID` or `newReplicaClient` outside the allowlist; it ships with negative fixtures (testdata Go files, one per prohibited form) that the guard must flag. `HasReplica` answers true whenever `HeadFound`, whatever the generation holds; false only when head is absent and the root holds no LTX file. Tests: empty first generation → true; unexpectedly empty non-first generation → true.


**Files:**
- Create: `internal/lease/resolve.go`, `internal/lease/resolve_test.go`, `internal/lease/readers_guard_test.go`
- Modify: `internal/lease/endpoint.go` (remove `ReadReplicaClient` :165), `internal/lease/lease.go` (`Restore` :989), `internal/lease/check.go` (`HasReplica` :405, `VerifyReplicaAt` :248)
- Modify: `internal/host/dbreads.go:155`, `internal/dbreads/read.go` (`attempt` :145-171), `internal/ops/hibernate_verify.go` (:139-145, `Drill.plan` :740)

**Interfaces:**
- Produces: `type Resolved struct{ Generation string; Client litestream.ReplicaClient; Head Head; HeadFound bool }` (Client read-only: `WriteLTXFile`, `DeleteLTXFiles`, `DeleteAll` return `ErrReadOnlyReplica`); `func ResolveReplica(ctx context.Context, bucket, loc, region string) (Resolved, error)`; `func ResolveReplicaAt(ctx context.Context, bucket, loc, region string, at time.Time) (Resolved, error)` (spec §6.2: at ≥ current `created_by.at` → current; else the `history` entry with `created_at ≤ at < ended_at`; older than every entry → `ErrBeforeHistory`; no head → root); `func BindReplica(ctx context.Context, bucket, loc, region, generation string) (Resolved, error)` (validates with `replicagen.Valid`, reads no head). `lease.Restore`, `HasReplica` and `VerifyReplicaAt` resolve first (no head → root, as today). `dbreads.Config.OpenReplica` takes `at time.Time` and returns `Resolved`.

- [ ] **Step 1: Write the failing tests**
  - `TestResolveReplicaNoHeadIsRoot`, `TestResolveReplicaFollowsHead`, `TestResolveReplicaIsReadOnly`.
  - `TestResolveReplicaAtAcrossABoundary`: generations g-1 (history) and g-2; `at` inside g-1's tenure reads g-1, including a late file g-1's holder wrote after g-2's copy; `at` after g-2's `created_by.at` reads g-2; `at` before every entry → `ErrBeforeHistory`.
  - `TestNoReaderBuildsAClientAtTheLocation` (G4 guard): parses every non-test Go file under `internal/` and the root package; fails on a reference to `lease.ReadReplicaClient` or `lss3.NewReplicaClient` outside `internal/lease/endpoint.go`, and on any call of `newReplicaClient` inside lease outside an allowlist (`Held.newStore`, `BindGeneration`, `BindRoot`, resolve.go, gentake.go).
  - `TestHasReplicaSeesAGenerationsHost` and `TestRestoreFollowsHead` (lease).
  - `TestDBReadsAtResolvesHistory` (dbreads, fake opener) and `TestDrillResolvesHead` (ops).
- [ ] **Step 2: Run** `go test ./internal/lease/ -run 'Resolve|NoReaderBuilds|HasReplicaSees|RestoreFollows' -count=1`, `go test ./internal/dbreads/ -run AtResolves -count=1`, `go test ./internal/ops/ -run DrillResolves -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS, plus `go test ./internal/dbreads/ ./internal/ops/ -count=1`.
- [ ] **Step 5: Commit** `lease: one resolver for every replica reader`.

---

## Task 7: Moves of a generations host are refused (spec §6.3)

**Files:**
- Modify: `internal/host/movespass.go` (`legacyMoveRound` :1503-1504), `internal/host/movesoffline_stage.go` (`offlineStageRound`, before :174), `internal/host/movesoffline_seal.go` (`offlineTakeSeal`, before :390 and before the tombstone at :420), `internal/activator/backend_exec.go` (`promoteStagedReplica` :4257, before :4270)
- Test: `internal/host/moves_generations_test.go`, `internal/activator/promote_generations_test.go`

**Interfaces:**
- Produces: `func lease.HasHead(ctx context.Context, bucket, loc, region string) (bool, error)` (one GET); `var ErrGenerationsMove = errors.New("moves of a storage-generations host are not supported yet (region HA storage generations, spec §6.3)")`.

- [ ] **Step 1: Write the failing tests**: for each of the four entry points, a host with head.json is refused with `ErrGenerationsMove` and the fake bucket records zero list, copy and delete requests under `instances/<host>/` and `moves/<host>/` beyond the one head GET; the seal writes no tombstone. A host without head.json takes today's path (existing tests stay green).
- [ ] **Step 2: Run** (sandbox off, own TMPDIR) `go test ./internal/host/ -run GenerationsMove -count=1`, `go test ./internal/activator/ -run PromoteGenerations -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `moves: refuse a storage-generations host before copying`.

---

## Task 8: Console readers and the bound door (spec §6.1, §6.2)

> **Corrections (Astra plan R1, findings 6 and 7; ruling B, 2026-11-17: refuse with 409; string via a Luna copy pass):**
> - A list or GET for a host with head.json that carries **no** `gen` (an old CLI) is refused with 409 and a short reason; a root-layout host keeps today's unbound protocol. Test the old CLI's exact request sequence (`dbdoor/client.go:101,143`) across a head switch: refused, never mixed.
> - Bound listings and GETs stay on the bound generation even after head moves (that is the point). Replace `TestDoorListAfterSwitchRestartsTheRead` with `TestDoorBoundListStaysOnG1AfterSwitch`. The one restart condition is a bound generation that is gone (retired: list empty or GET 404 on a generation not in head or history) → `ErrGenerationGone` → `restoreAt` restarts once unbound-then-bound.
> - The 409 reason is user-facing: its string goes through copy review before this task lands.


**Files:**
- Modify: `internal/console/apidb.go` (`dbGate` :112-171, `handleAPIDBList` :301, `handleAPIDBGet` :343, `cachedReadReplica` :496-503), `internal/console/server.go:2103`, `internal/console/backups.go` (`readBackups` :279-301), `internal/console/apiinstanceseed.go` (`beginFrom` :257-286), `internal/console/createleftovers.go` (`replicaPrefixesHoldData` :79-81)
- Modify: `internal/dbdoor/` (the `Client` list/get requests; `restoreAt` :151 restart on a generation change)
- Test: `internal/console/apidb_generations_test.go`, `internal/dbdoor/generation_test.go`

**Interfaces:**
- Produces: `s.dbReplica(ctx, prefix, gen string, at time.Time) (lease.Resolved, error)` (gen set → `BindReplica`; else `ResolveReplicaAt` when at is set, else `ResolveReplica`); the client cache keys on `prefix+"\x00"+generation`; the list response gains `"generation"`; GET accepts `gen=<name>`; the list accepts `at=<RFC 3339>`. The CLI `dbdoor.Client` sends the first listing's generation on every later request and returns `ErrGenerationChanged` when a later listing names another; `restoreAt` restarts once on it (its existing single retry).
- Leftovers: `replicaPrefixesHoldData` also reports data when head.json exists or `ListDirs(<loc>/)` holds a `g-*/` entry.

- [ ] **Step 1: Write the failing tests**
  - `TestDoorGetStaysOnTheBoundGeneration`: list (g-1), switch head to g-2 with a same-named L0 holding other bytes, GET with `gen=g-1` returns g-1's bytes.
  - `TestDoorListAfterSwitchRestartsTheRead` (dbdoor): second listing names g-2 → `ErrGenerationChanged` → one restart → the restore is all g-2.
  - `TestDoorListAtPicksHistoryGeneration`, `TestDoorRejectsInvalidGenName` (`gen=../x` → 400).
  - `TestBackupsResolveHead`, `TestSeedFromResolvesHead`, `TestCreateLeftoversSeesGenerations`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'Door.*Generation|DoorListAt|InvalidGenName|BackupsResolve|SeedFromResolves|LeftoversSeesGen' -count=1`, `go test ./internal/dbdoor/ -run Generation -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS, plus `go test ./internal/dbdoor/ -count=1` and `go test ./internal/console/ -run 'APIDB|Backups|Seed|Leftover' -count=1`.
- [ ] **Step 5: Commit** `console: replica readers resolve and bind a generation`.

---

## Task 9: Retirement (spec §8)

> **Corrections (Astra plan R1, finding 8):** retire with **bare-key deletes** (a delete marker, so every version becomes noncurrent and the bucket's 7-day noncurrent rule expires it), not `DeleteVersion` of the current version (which resurrects an older version). The pre-trim history is an explicit parameter `left []HeadHistory`. Tests add: a key with three versions is gone from a current listing after retirement; a partial failure leaves the rest for the next take, which finishes it.


**Files:**
- Create: `internal/lease/genretire.go`, `internal/lease/genretire_test.go`
- Modify: `internal/activator/hawake.go` (start retirement after the replicator is running)

**Interfaces:**
- Produces: `func RetireGenerations(ctx context.Context, st release.Store, vs VersionedStore, bucket, loc string, head Head, mine int64, healthy func() error, now time.Time) (RetireStats, error)`.

Rules: `ListDirs(<loc>/)`; for each `g-<M>/`: keep if it is the current generation or in `history`; skip if `M >= mine`; if it was in history and left it (the caller passes the pre-trim history), delete; if never named (abandoned), delete only when every current object's LastModified is older than 24 h. `@root` is retired once it has left history: delete only root keys that parse as LTX files (`<loc>/<level>/<min>-<max>.ltx`), never `lock.json`, `head.json` or `files/`. Deletes are `DeleteVersion` of each current version; `healthy()` is checked before each generation. Runs once per take, in the background after the replicator starts, with its own 2-minute bound; failures log `ha_generation_retire_failed` and never fail the wake.

- [ ] **Step 1: Write the failing tests**: `TestRetireKeepsCurrentAndHistory`, `TestRetireDeletesLeftHistory`, `TestRetireAbandonedOnlyAfterADay`, `TestRetireNeverTouchesNewerGeneration`, `TestRetireRootLeavesLockHeadFiles`, `TestRetireStopsOnUnhealthyLease`, `TestRetireRequestCount` (one ListDirs plus one list per candidate).
- [ ] **Step 2: Run** `go test ./internal/lease/ -run Retire -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `lease: retire generations that left history`.

---

## Task 10: The acquire table change, behind `fast` (spec §5.3, slice 4)

**Files:**
- Modify: `internal/hafresh/acquire.go` (`Proofs` :45, marker row :97-102, expiry clause :108-110, same-box :117-127), `internal/activator/hawake.go` (Proofs at :409-414)
- Modify: `internal/lease/unclean_marker_test.go`
- Test: `internal/hafresh/acquire_test.go`, `internal/lease/gentakeover_test.go`

**Interfaces:**
- Produces: `Proofs.GenerationsFast bool`. Only when it is set and `v.Generations()`: a gen marker opens at once whatever `MarkerOpensAt` says; an unexpired other-box owner is taken when `OwnerTerminated` proves termination (`ReasonTerminated`); an unexpired same-box owner is taken when `SameBoxEmpty` proves emptiness (`ReasonSameBox`). Everything else is unchanged; a non-generations lock follows today's table whatever the flag.

- [ ] **Step 1: Write the failing tests**
  - `TestDecideAcquireFastRows` (table): the three new rows for a generations lock with the flag; the same views without the flag, and non-generations views with it, give today's decisions.
  - `TestUnsettledGenMarkerTakenAtOnce` (lease, adapting `TestUnsettledMarkerKeepsALateWriteOutOfTheSuccessorsHistory` :215): B takes at once into a new generation; A's held upload lands afterwards in A's generation; B's restore, a `ResolveReplicaAt` inside B's tenure and B's compaction never see `a-only`.
  - `TestTerminatedHolderTakenOnProofAlone`: an unexpired held generations lock with termination proof; B takes at once; an upload from A landing a minute later (held at the proxy) lands in A's generation.
- [ ] **Step 2: Run** `go test ./internal/hafresh/ -run FastRows -count=1`, `go test ./internal/lease/ -run 'GenMarkerTakenAtOnce|TakenOnProofAlone' -count=1` → FAIL.
- [ ] **Step 3: Implement**; wire `GenerationsFast` from `generationsSwitch` (`fast`).
- [ ] **Step 4: Run** → PASS, plus `go test ./internal/hafresh/ -count=1`.
- [ ] **Step 5: Commit** `hafresh: generations locks open at once on proof (fast)`.

---

## Task 11: The model and the live contract (spec §12)

**Files:**
- Modify: `internal/sim/regionha/` (`invariants_test.go`, `rules_test.go`, `actions_test.go`, `witness_test.go`)
- Create: `internal/lease/gentake_minio_test.go`
- Modify: `.amadan/ci.d/30-minio-contract` (run and require `TestGenerationTakeMinio`)

**Interfaces:**
- Produces: model state per host `head`, generations `map[name][]object`, and a late-write queue tagged by generation; rules for take steps 2-5 (`list+copy`, `switch`, `switch 412`, `abandon`), release, a late write landing, retirement; invariant **I1g**: no late write ever lands in the generation head names, and no restore reads two generations. Each new rule gets a deterministic witness in `TestWitnesses`; `mutate.sh` lists them (`RHASIM_LIST=1`).
- `TestGenerationTakeMinio` (skips without `CARLOS_MINIO_TEST`): a take against real MinIO, proving `CopyObject` with `?versionId=` and `If-None-Match: *` on the destination, head.json `If-Match` 412 on a stale ETag, and the witness's held-late-write shape.

- [ ] **Step 1: Write the model and witnesses**; mutate each new rule out and confirm its witness or the sweep fails (`RHASIM_SEEDS=20000`, once, sandbox off).
- [ ] **Step 2: Write the MinIO test**; run it locally only if a MinIO binary is already present, otherwise CI runs it.
- [ ] **Step 3: Run** `go test ./internal/sim/regionha/ -count=1` → PASS.
- [ ] **Step 4: Commit** `sim: model storage generations; minio: a live take`.

---

## Task 13: Enforced generations floor (Astra plan R1 finding 3; ruling A)

**Files:** Modify `internal/grouproll/floor.go` (`Floor` :57), `internal/grouproll/roll.go` (candidate check :780, :943), the group config type that holds `HAFloor`. Test `internal/grouproll/floor_test.go`.

**Interfaces:** `GenerationsFloor *string \`json:"generations_floor,omitempty"\`` on the group config. While set: a candidate release below it, or any present edges file whose `capabilities` lacks `replica-generations-1`, makes `Floor` return `refuse("floor_generations")` (journaled `floor-error`), never `dr4`.

- [ ] **Step 1: Write the failing tests**: `TestFloorRefusesBelowGenerationsFloor` (a lock-free member, candidate below the floor: refused, not DR-4); `TestFloorRefusesMemberWithoutGenerationsCapability`; unset → today's behaviour (existing tests green).
- [ ] **Step 2: Run** `go test ./internal/grouproll/ -run 'GenerationsFloor|GenerationsCapability' -count=1` → FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** → PASS, plus `go test ./internal/grouproll/ -count=1`.
- [ ] **Step 5: Commit** `grouproll: an enforced generations floor`.

## Task 14: `carlos ops ha-generations` (list, verify, point): the by-hand restore

Approved by 8a3d302 for Paul on 2026-11-19. It is the one operator path that accepts data loss.

**Why:** a refused wake (`ha_generation_refused`, reasons `no_l0`, `no_plan_to_l0`, `clean_marker_above_l0`, `empty_plan_with_data`, `file_over_5gib`, `head_missing`, `lock_not_generations`) leaves the host down, and the page says an operator restores it by hand. No tool does that today. `carlos ops` help says to extend ops rather than hand-run sequences (internal/ops/ops.go ~94).

**Files:**
- Create: `internal/ops/hagenerations.go`, `internal/ops/hagenerations_test.go`
- Modify: `internal/ops/ops.go` (register the verb and its help)
- Modify: `internal/lease/` only for small exported helpers the verb needs. Candidates: listing a host's generations with their newest L0 TXID, or a point operation that does the two conditional writes. Prefer one lease function that owns all head and lock writes over raw writes from ops.

**Verb (runs on a box, as the same user `ops hibernate-verify` runs as; refuse root like it does, ops.go ~430):**
- `carlos ops ha-generations list <host>` is read-only.
  - It prints head.json's current generation, its `start_txid` and `created_by`, and each history entry with its `created_at`/`ended_at`.
  - It prints every `g-*` prefix under the host's location, with its newest L0 TXID and whether head names it.
  - It prints the lock's state: held by whom, or released, plus the marker's clean flag, TXID and bound (TakeBound).
- `carlos ops ha-generations verify <host> --gen g-<N>` is read-only.
  - It restores that generation into a temp file through `lease.BindReplica` and runs the integrity check (`lease.CheckDB` / `VerifyClientAt`).
  - It prints the restored TXID and the result, then removes the temp file.
- `carlos ops ha-generations point <host> --gen g-<N> --accept-loss-after <txid> [--yes]` is a dry run unless `--yes`.
  - **Refusals:**
    - The lock is held by any box and not expired.
    - g-N does not exist, or its newest L0 TXID differs from `<txid>`.
    - g-N fails verify; point runs the same check first.
    - `<txid>` is above the generation's newest L0.
    - head.json or the lock changed between read and write (412).
  - **Writes, with `--yes` only, both conditional:**
    - head.json (If-Match) is rewritten so it names g-N. The previous head becomes a history entry, and times come from the store clock like the take's.
    - The lock's released marker (If-Match on the lock) is rewritten so its take bound (TXID of a clean marker, `min_txid`, and any held-lock `carlos_min_txid`) is at most `<txid>`. Everything else stays: the generations format, `carlos_release_g`, and the owner.
  - **Without `--yes`:** it prints exactly the two documents it would write and one plain sentence naming the loss. The draft sentence is: "Pointing <host> at g-<N> keeps its data up to transaction <txid> and permanently gives up every transaction after it (the old head reached <T_old>; the marker recorded <bound>)." That sentence goes through a Luna pass.
  - It always prints what it changed, or would change.
- Request budget: per invocation only, with no polling.

**Tests (TDD):**
- list and verify against the leasetest fake S3 with two generations and a history.
- A point dry run writes nothing; assert the mutation request count is zero and the output is exact.
- `point --yes` rewrites head and the marker, and the next take on that host then succeeds from g-N. This is an end-to-end witness through `StartGeneration`.
- Refusals: lock held and live, txid mismatch, verify failure, a 412 on either write. Each one writes nothing.
- Refuses root.

**Environment:** the plan's Global Constraints apply.

**Review:** Astra and Fable, both. The census runs at Task 12.

## Task 12: Whole-branch review, census, CI, merge

- [ ] Astra and Fable whole-branch review from `REVIEW-BRIEF-TEMPLATE.md` (round budget three, stopping rules apply); findings committed under `docs/superpowers/reviews/`.
- [ ] `make census-card`, CLAIMS, `make census-propose NAME=ha-generations`, Astra census verdict recorded on #280.
- [ ] Merge main in if it moved; CI green on the tip (`amadan ci status carlos/platform -branch ha-generations`), including `30-minio-contract` with `TestGenerationTakeMinio` PASS.
- [ ] Squash-merge with `-expect <tip>` and a message under 80 characters; read main's CI.
- [ ] Report to 8a3d302: merged, inert until `CARLOS_HA_GENERATIONS` is set; the switch-on order (floor release rolled everywhere → group `ha_floor` at this release → dev `on` → dev `fast` with RHA §21's drills rerun and timed → flagship); copy owed for the runbook and `/docs/high-availability` at switch-on.

## Switch-on (not this branch's to run)

Who asks: Paul (#421, generations approved 2026-11-15). What a user gets: an HA host recovers from a crash or an unclean release in 1 to 5 minutes, not 15, with no silent history divergence. When: dev the first window after the release that carries Task 12, flagship after the dev drills pass. The release manager (8a3d302) owns releases, the group env, and every drill window.

**Option A (8a3d302 for Paul, 2026-11-19): only group members serve generations hosts.** A box takes a generations lock only when it is a group member (`CARLOS_BOX_REFERENCE=group`) with the switch `on` or `fast`; a fixed box, or a member with the switch off, refuses the host's lock (`hafresh.ReasonGenerationsIneligible`) and answers the request as unavailable. Requests are served only when they reach an eligible member through the region's ingress or placement; the dev drill confirms this for `hapair`. The group's `generations_floor` is not known on the box, so it is not part of the test; the runbook requires it before the switch. Set the switch on the region's fixed boxes too, to arm their activation floor. On dev, the fixed boxes in pool `hapair` (sophie, leo) will never serve generations hosts: they refuse those hosts; the drill checks the requests reach a member.

## As built (2026-11-19)

The ledger is `.superpowers/sdd/2026-11-17-region-ha-storage-generations/progress.md`; spec rev 5 records the same decisions.

**Tasks added during the build:**
- **Task 11b, the held lock carries the take bound** (1deae8f8, 060d13ac). The model found that a crash in the middle of a take dropped the `min_txid` bound. A held generations lock now carries `carlos_min_txid`, the higher of the marker's bound and its own, written by every CAS round, kept by renewals and dropped by the switch. A null or non-integer value makes the lock malformed. Slice-0 binaries refuse the field as unknown.
- **Task 11c, retirement reads only store time** (a4690552). head.json's times and the history trim come from the holder's store clock (the Date of its latest lock write plus monotonic elapsed time); retirement's "now" is the switch PUT's own Date; a switch with no Date retires nothing, and a take with no store time fails its switch.
- **Task 14** above (003e44ec, d64da458, 1ab3b731). As built, point accepts only head.json's generation or one in its history (an abandoned prefix is cut), sets the take bound exactly to `<txid>`, writes head.json before lock.json, and refuses a host with no head.json.

**Decisions by 8a3d302 for Paul:**
- Ruling A: `generations_floor` is enforced in the group roll and refuses outright (`floor_generations`), never DR-4 (Task 13).
- Ruling B: an unbound console door read of a head.json host gets a 409 carrying the generation to bind (Task 8).
- The floor is the slice-0 release, v0.39.0 (tag e1974e6c at 8c861346), not `ha_floor` at this branch's release as Task 12's switch-on order said. **Superseded by the branch review fix wave (2026-11-19):** set `generations_floor` to this branch's release (vG: the first release whose `carlos version --json` and edges file report `replica-generations-1`). With the floor at v0.39.0, a roll to exactly v0.39.0 passed prepare and the floor step and was refused only at admission, after the member was rolled (Fable P3); at vG it is refused at prepare. The box's own activation floor (below) also refuses anything without the feature, v0.39.0 included.
- The clock family: every retirement time is store time (option 1); the clock-skew check was cut before that.
- Task 14 approved on conditions: point is a dry run unless `--yes`; Astra and Fable both review it; the dev drill exercises list, verify and point on a deliberately refused host (owed at switch-on); its CLI text goes through a copy pass.

**Branch review fix wave (2026-11-19):**
- Astra P1: the box's activation floor. A box whose `CARLOS_HA_GENERATIONS` is anything but empty, `0` or `off`, or that has ever had it set (`/etc/carlos/ha-generations-floor`, root 0600, written by the adopt pass's unit repair and by any activation guard that sees the switch on), refuses to activate a binary that does not report `replica-generations-1` in `carlos version --json`, on every path the PPv2 floor covers; the recovery unit gates carlos.prev with `carlos system generations-allows-prev`.
- Fable P2-3: while `generations_floor` is set, a declared fixed box with no edges file is a generations refusal, not DR-4 only.
- Option A (round 2): only a group member with the switch on or fast takes a generations lock (`hafresh.Proofs.GenerationsEligible`, decided first in `DecideAcquire`); an ineligible box's take also writes none. The activator computes it once per wake from `CARLOS_BOX_REFERENCE` and the switch, for wakes and adoption. The activation guard stays as defence in depth.
- `CARLOS_HA_GENERATIONS` is on the host.env allowlist (internal/hostenv), so the release manager sets it per region through SSM; write, seed and group assembly refuse any value but "", `0`, `off`, `on` or `fast`.
- Runbook: console at vG before the first switch-on and never rolled back below it; history-generation point loss; `lock_not_generations` means a binary below the floor (check the root for LTX files after head's `created_by.at`); the activation refusal.

**Follow-ups (for the branch description):**
- Retirement deletes one key at a time (no DeleteObjects).
- Old CLI root-layout door reads cost one head GET per request until CLIs update.
- Duty/always-on and due wakes still wait out the lease under `fast`; live-holder proof requests cost to measure on dev.
- Moves of generations hosts: #1253.
- No ops recovery for `head_missing` (point refuses no-head hosts).
- The sweep never reaches the take-side switch 412 (witness only); the retirement guards are caught only together.
- The replication-failure activator test skips as root.
- A refused legacy move repeats one `head.json` GET per moves pass, each through a new store (`movespass.go`, `lease.HasHead`), until it is aborted. Reusing one store across passes needs a memo in `armMovesPass` (a census unit) and saves only the store's construction, not the GET; left as is (Fable P3).
- The console door binds any valid generation name without checking that head.json names it (`apidb.go`, `parseDBBinding`): a caller can read `@root` or an abandoned partial `g-N` of its own host. The CLI binds only what the door names (Fable P3).
- A root holding only Litestream v0.3 backups starts empty under generations (`genstart.go` PlanStart returns Empty) while the root reader still restores v0.3; the platform has pinned 0.5.x since 2026-08-01. A refusal when `<loc>/generations/` exists would close it (Fable P3).
- The console's release is not gated: nothing refuses a console rollback below vG while hosts have head.json; the runbook and README say so, and the console roll recipe in carloku-infrastructure needs the same line (Fable P2-2).
