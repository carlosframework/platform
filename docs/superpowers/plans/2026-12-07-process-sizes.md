# Process Sizes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos apps set shop --process sidekiq --size 12g` runs that worker, in every copy, in its own sibling slice at its own size, so a worker spike never OOM-kills web.

**Architecture:** The console keeps the wanted sizes in a table keyed by app lifetime and publishes them as an additive `process_sizes` field of the signed app policy; one transition table decides what the console believes about that publication. Each box converges the field into a registry column; the agent carries the column to a running copy and sends the worker's size to root as `worker_memory_max`; root starts the worker in `carlos-instances-<iid>:<worker>.slice`, a sibling of the copy's slice, with the same isolation properties. One helper, `instancectl.HostSlices`, feeds every check that asks whether anything of a copy still runs, and one guard classifies every use of a slice name.

**Tech Stack:** Go (module root is the `carlos` root binary; `internal/console` is the console), systemd slices and cgroup v2, SQLite (console store, box registry), the signed app policy in the deployment bucket.

**Spec:** `docs/superpowers/specs/2026-12-06-process-formation-design.md` (rev 10). §5 holds Paul's rulings, ruling 7 among them; they are not reopened here.

**Review history:** spec rounds R1 to R5. Plan round 1: NOT READY (Astra 8 P1, 5 P2; Fable 1 P1, 8 P2). Round 2: NOT READY (Astra 4 P1, 3 P2; Fable 1 P1, 4 P2); stopping rule 2; Paul's ruling 7. Round 3: NOT READY (Astra 6 P1, 1 P2; Fable 1 P1, 3 P2). This revision answers round 3. Paul is being asked whether Reviews A to D and the whole-branch review stand in for a fourth plan round, so each round 3 fix below names the test and the review that checks it. Findings files: `docs/superpowers/reviews/*-FINDINGS-process-sizes-plan-R1.md`, `-R2.md`, `-R3.md`.

## Global Constraints

- **Plain case byte-identical** (spec §9, goal 5): for a copy with no process size set and no residual worker slice, no new request parameter, drop-in line, slice, systemctl call, policy byte, registry value or CLI output byte.
- **Owned fleets, rootfs apps only.** Refused under host claims and gVisor (spec §3).
- **Process sizes are fleet sizes only:** `4g 6g 8g 12g 16g 24g 32g 48g 96g 192g` (`cgroup.FleetSize`). No new size row.
- **Worker slice name:** always built by `WorkerSliceNameOf(iid, worker)` from a decoded instance ID.
- **Over-commit is a warning, never a refusal** (§5 ruling 6).
- **No silent fallback:** a worker that runs in the copy's slice while a size is published shows `shared`.
- **Floor:** `release.ProcessSizesFloor = "v0.56.0"` (the release that first carries this branch: `v0.52.0` to `v0.55.0` were cut without it; if another release is cut before this merges, re-pin to the one that carries it).
- **The console floor is permanent** (ruling 7): `control/console-floors/process-sizes.json` is create-only and never deleted. Nothing in this plan deletes under `control/console-floors/`.
- **Lock order in the console:** the app lock (`lockApp`), then the app's policy (name) lock, then the fleet lock (`lockFleetSizes`): the order of `fleets.go:1108` and `apipolicy.go:516`, `:550`. No path takes them another way round.
- **An audit row records a committed change:** it is inserted in the transaction that makes the change.
- **Wire changes are additive** (AGENTS.md).
- **Provider-neutral. No new polling.** The one new bucket read is a one-key listing at a console repoint; the one new bucket write is a single create of the floor key, never repeated once confirmed.
- **Names in tests, docs and examples:** app `shop`, workers `sidekiq` and `mail-jobs`, host `shop-a.example.com`.
- **Copy:** no em dashes; CLI lines lower case. Every new user-facing string has an id in Task 10 and is approved by Luna **before** any task writes it into code.
- **Go:** `go test ./internal/<pkg> -run TestX -count=1` while iterating. Leave `GOCACHE` at its default; never set it. Errors with `%w` and `errors.Is`; a function with a `ctx` passes it on; new tests wait on a channel or a seam, never `time.Sleep`; no function past 300 lines. New console store writers follow the claim wrapper pattern (`internal/console/apppolicy_store.go:189-216`).
- **The census is red until Task 17.** `TestPlan14RootReadCensus` (`internal/provision`) fails from the first change to root source until Task 17 proposes the overlay. No task before 17 runs an unrestricted `go test ./internal/provision`; each runs its named tests. The full gate runs once, in Task 17.
- **The guard runs on the production tree in every task that changes a slice use:** `go test ./internal/instancectl -run 'TestSliceGuard$|TestSliceGuardClassifiesRealSites' -count=1`.
- **Real-systemd tests** are the repo's root-runner harness: `//go:build linux && rootrunner` files in `internal/host`. Locally they are only compiled: `go vet -tags rootrunner ./internal/host/` and `GOOS=linux GOARCH=arm64 go test -c -tags rootrunner -o $TMPDIR/ps-root.test ./internal/host && rm $TMPDIR/ps-root.test`. They run as root on the designated root runner: `go test -tags rootrunner ./internal/host/ -run '<regex>' -count=1 -v`. Never `sudo` on the shared machine.
- **Commits:** one per task, subject under 80 characters, a blank line, then the body line `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Each task's last step gives the subject.

### Census scope and review gates

| Task | Census scope | Review |
|---|---|---|
| 1 names, `HostSlices`, guard | yes | A |
| 2 worker slice start | yes | A |
| 3 egress | yes | A |
| 4 parity test on real systemd | no (tagged `_test.go` evidence) | its run is posted on #1743 before A or B closes |
| 5 termination proofs, teardown | yes | A |
| 6 host-empty proofs | yes | B |
| 7 policy field, column | yes | C |
| 8 agent launch | yes | branch |
| 9 status, metrics | yes | branch |
| 10 copy review | no | Luna |
| 11 console table, publication states, first-use obligation | no | D |
| 12 floor, console floor | yes (`internal/release`) | D |
| 13 destination gate | no | D |
| 14 the setting door, create doors | no | D |
| 15 re-sign | no | C and D |
| 16 CLI, docs | yes (root files) | branch |
| 17 census, branch review | all | Astra census, Fable + Astra branch |

Reviews A to D are Astra, from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, each carrying this plan's review history and the rows of the round 3 table it owns. A: root and egress (Tasks 1, 2, 3, 5). B: host-empty proofs (Task 6). C: the signed policy path (Tasks 7 and 15). D: console authority and durability (Tasks 11 to 15). Each stops at its first round with no P1.

### Round 3 disposition

| Finding | Fix | Checked by |
|---|---|---|
| Astra P1-1, Fable P2-3: the first set is acknowledged and the floor lost; "first" came from the put | A deployment-wide first-use obligation is written in the setting transaction, independent of lifetime and of current sizes. The set reports success only once the key is confirmed; a retry of the committed setting is idempotent. The re-sign pass ensures the key at its top. "First" is the obligation's confirmation | Task 11 `TestFloorObligation*`; Task 14 `TestFirstSetWaitsForTheFloor`, `TestFailedPutThenClearThenRestart` (the failed put, then the clear); Task 15 `TestResignAfterAFailedFloorPutAndARestart` (the restart), `TestResignEnsuresTheFloorFirst`; Task 12 `TestDowngradeBeforeAndAfterConfirmation`. Review D |
| Astra P1-2, Fable P2-1: the table is not total; no `repaired` for a bucket-only drop; two meanings of published | A total matrix, every state against every event; `psRepairStarted` for both republish actions; one `confirmPublished` helper after the sync mark | Task 11 `TestNextProcessSizePublicationIsTotal`; Task 15 `TestResignRepairsABucketOnlyDrop`, `TestBucketOnlyRepairLosesItsSwap`. Reviews C, D |
| Astra P1-3, Fable P2-1: a GET overwrites newer evidence | Every state write is a compare-and-set on the stored state and revision; the GET recomputes from the newer state on conflict | Task 15 `TestGetDoesNotOverwriteAConfirmedRepair` (a real GET parked before its write). Review D |
| Astra P1-4, Fable P1-1: the guard fails on production code | `consumer` is cut to four listed functions; real constructors and callers pinned (`newUnitProcFor`, `startRootfsCmd`); wrapper-only proofs allowed; the scanner runs on the production tree in each owning task; the negative fixture runs apart | Tasks 1, 2, 5, 6, 9 guard steps. Reviews A, B |
| Astra P1-5: Task 13 needed Task 14's gate | The destination predicate is now Task 13 and the door and create doors Task 14 | Task 14 `TestSizedCreate*`, one per door. Review D |
| Astra P1-6: Task 7 ran the census | Task 7 runs named tests; the unrestricted provision suite runs in Task 17 after the overlay | Task 7 Step 4, Task 17 Step 5 |
| Astra P2: the audit outlives a failed write | The audit row is inserted in the setting and repair transactions | Task 14 `TestProcessSizeRecordFailureLeavesNothing` (no audit row); Task 15 `TestRepairRecordFailureLeavesNoAudit`. Review D |
| Fable P2-2: seed and import; the label writer; the create race | Seed and import creates for a sized app are refused (PZ-41); the one-box label goes through `fleetCreateLabel`'s body; the door takes `lockApp` first | Task 14 `TestSizedSeedAndImportRefused`, `TestSizedCreateMarksTheBox`, `TestCreateRacingTheDoor`. Review D |
| P3s taken | no repeated floor PUTs; `policyWriter`, `policyBaseFor`, `policyAttempt`, `appMutation` listed; schema and scanner key left to the implementer; round 2 table dropped | Tasks 11, 14, 1 |

## Calls made in this plan (check these)

Paul's ruling 7 (2026-12-07), recorded in spec §5:

1. **The console floor is a permanent first-use floor,** create-only, never deleted, written only after a successful set. Once a deployment has set a process size it can never again run a console below `ProcessSizesFloor`.
2. **Publication evidence has one transition table,** a pure function the door, the re-sign and the GET all consume (Task 11).
3. **The enumeration guard has one classification,** checked against the real production sites (Task 1).

The author's calls:

4. `HostSlices(cgroupRoot, host)` takes the cgroup root.
5. The capability is `worker_slices` on `GET /ready/rootfs`.
6. The door is its own route, so an older console answers 404.
7. A process size needs every process-capable instance record labelled or assigned. On a fleet with fewer than two active boxes a new record of a sized app is labelled to the one box by the ordinary create labeller. Seed and import creates are refused for a sized app. No box-side gate.
8. "Fleet-size requirement" means web's fleet size or any process size: one predicate.
9. The wanted row, the recorded revision, the publication state, the audit row and the first-use obligation commit together; publication follows the commit.
10. The first set answers success only when the floor key is confirmed. Until then it answers "saved, floor not confirmed, run it again" (PZ-40), and a box will still admit an older console: the bucket key is the only thing a box can see.
11. A capped worker start needs a successful egress read-back, with no exception.
12. An awake copy receives a changed column beside `pendingSize`; a column-only change makes no `/size` call.
13. Teardown reverts and then stops a proven-empty worker slice, from `stopRootfs`, the two leftover sweeps and an uncapped start that finds residue.
14. A failed first publication with no bucket object stays `owed`; the re-sign never creates the object.
15. The table is the authority: recorded sizes the table lacks are removed and recorded as removals.
16. `instances list` gains `PROCESS-SIZES` (wanted) and `PROCESS-IN-FORCE` (observed).
17. With an older and a newer console alternating the writer lease, each alternation adds one revision and one audit row.
18. The guard's `consumer` class is four listed functions, not a scanned class.

## Review Focus

Conditions the spec implies but its test list (§9) does not name. Each has a test in the task that owns the code.

1. **The agent restarts while a capped worker runs.** Task 6: `TestUnitEventsReadsBothSlicePathsForAWorker`.
2. **Several capped workers, one of whose slices fails its egress write.** Task 3: `TestAssertContinuesPastOneFailingSlice`.
3. **A later release drops the worker but its size entry stays.** Task 13: `TestDestinationRefusalNamesTheWorker`.
4. **A hashed instance ID after a control-service restart.** Task 3: `TestSweepNamesHashedWorkerSliceThroughNames`.
5. **Instances of one app serving different releases, one of which declares the worker.** Task 14: `TestProcessSizeDeclaredByAnyServingRelease`.

---

### Task 1: `WorkerSliceName`, `HostSlices` and the guard test (census; Review A)

**Files:**
- Modify: `internal/instancectl/names.go` (after `WorkerLogSocket`)
- Create: `internal/instancectl/hostslices.go`, `internal/instancectl/testdata/sliceguard/copyonly.go`
- Test: `internal/instancectl/hostslices_test.go`, `internal/instancectl/sliceguard_test.go`

**Interfaces:**
- Consumes: `Escape`, `Unescape`, `WorkerInstance`, `ParseWorkerInstance`, `ParseWorkerUnitName`, `SliceName`, `parentSlices`.
- Produces:
  - `func WorkerSliceName(host, worker string) string`
  - `func WorkerSliceNameOf(iid, worker string) string`
  - `func ParseWorkerSliceName(slice string) (iid, worker string, ok bool)` (canonical names only)
  - `func CopySliceOf(slice string) string` (a worker slice's copy slice; any other name unchanged)
  - `func HostSlices(cgroupRoot, host string) ([]string, error)` (the copy's slice first, then each worker slice of that host present under `<cgroupRoot>/carlos.slice/carlos-instances.slice`, sorted; an absent parent gives the copy's slice alone and nil; any other listing error is returned)
  - `func HostSlicesEmpty(cgroupRoot, host string) (bool, error)` (true only when every slice is absent or reads `populated 0`; an unreadable `cgroup.events` is an error)
  - `func workerUnitGroups(unit string) []string` (for a worker unit: `ParseWorkerUnitName`, `Unescape` the instance ID, then `"/" + parentSlices + "/" + WorkerSliceNameOf(iid, name) + "/" + unit`; nil for any other unit or an ID that does not decode)

- [ ] **Step 1: Write the failing tests.**
  - `TestWorkerSliceName`: `("shop-a.example.com", "sidekiq")` gives `carlos-instances-shop\x2da.example.com:sidekiq.slice`; `"mail-jobs"` gives `…:mail\x2djobs.slice`; neither has a raw `-` after the prefix; `ParseWorkerSliceName` round-trips both and refuses `SliceName(host)`; `CopySliceOf` maps both to `SliceName(host)`; the name is shorter than `WorkerUnitName` for the same pair.
  - `TestWorkerUnitGroupsIsCanonical`: for `WorkerUnitName(host, "mail-jobs")` the one path ends `/carlos-instances-shop\x2da.example.com:mail\x2djobs.slice/<unit>`; nil for a generation unit.
  - `TestHostSlices`, `TestHostSlicesAbsentParent`, `TestHostSlicesUnreadableParent`, `TestHostSlicesEmptyWorkerOnly` (a temp cgroup root): this host's two worker slices are listed and another host's and a non-canonical name are not; an absent parent gives `[SliceName(host)]`, nil and empty; a parent that is a regular file gives an error and `HostSlicesEmpty` returns `false, err`; copy `populated 0` with worker `populated 1` is `false, nil`.
  - The guard tests of Step 4.
- [ ] **Step 2: Run** `go test ./internal/instancectl -run 'TestWorkerSliceName|TestWorkerUnitGroups|TestHostSlices|TestSliceGuard' -count=1`. Expected: FAIL to build, `undefined: WorkerSliceName`.
- [ ] **Step 3: Implement the names and `HostSlices`.**
- [ ] **Step 4: Write the guard: one classification, in one function** (ruling 7). `classifySliceUse` parses every non-test `.go` file under the module root and `internal/` and gives each function the set of classes it shows. Three classes are scanned:

  | Class | A function is in it when it | Allowed dispositions |
  |---|---|---|
  | `construct` | references `SliceName`, `SliceControlGroup`, `RunUnitControlGroup`, `ClaimUnitControlGroup`, `BoundClaimUnitControlGroup` or `hostSlicePrefix`, or holds a string literal containing `carlos-instances-` | `copy-only: <reason>`, or it must also be `wrapper`; `pending: task N` until that task |
  | `wrapper` | calls a reviewed wrapper: `HostSlices`, `HostSlicesEmpty`, `CopySliceOf`, `WorkerSliceNameOf`, `workerUnitGroups`, `hostSlicesEvents`, `hostSliceCgroups` | none needed; a function that is `wrapper` alone needs no entry |
  | `parent` | references `InstancesSlice` or `parentSlices`, or holds a string literal containing `carlos-instances.slice`, in any expression | `walks-all`, `containment`, `parent-property` |

  The fourth class, **consumer of a validated slice parameter, is a fixed list, not a scan** (round 3: about 25 functions take a `slice` argument, most of them fed by the sweep). `sliceConsumers` names four functions, their callers and the test that covers each:

  | Consumer | Callers that supply the slice | Covered by |
  |---|---|---|
  | `(*Server).rootfsView` (from Task 2) | `startRootfs` | `TestCappedWorkerStartOrder` |
  | `(*Server).rootfsPlaced` (from Task 2) | `startRootfs`, `startRootfsCmd` | `TestCappedWorkerPlacementRefusedElsewhere` |
  | `(*Server).rootfsUnitProven` | `removeRootfsUnitFilesWith`, reached from `removeRootfsUnitFiles` and `removeRootfsUnitFilesOnce` | `TestStopCappedWorkerProvesTheWorkerSlicePath` |
  | the `unitProc` method that calls `events(p.slice, p.unit)` (`activator/unitproc.go:433`) | the constructors that store the field: `newUnitProcFor` (which `newUnitProc` delegates to) and `newRootfsWorkerProc` | `TestUnitEventsReadsBothSlicePathsForAWorker` |

  The guard checks only that each listed consumer and each listed caller exists by name. How the allow-list is keyed is the implementer's choice, so long as it names a package and a function.

  `TestSliceGuard` runs the scanner over the **production tree** and fails when a function's observed classes differ from its entry, when a `construct` or `parent` function has no entry, when an entry names no function, or when a disposition is not allowed for its class. `TestSliceGuardClassifiesRealSites` pins these, by function:

  | Site | Classes | Disposition |
  |---|---|---|
  | the function at `internal/host/rootgeneration_retired_linux.go:232` | `parent` | `walks-all` |
  | the function at `internal/host/rootgeneration_services_linux.go:189` | `parent` | `containment` |
  | `(*Server).rootfsView` | `construct`, `pending: task 2`; after Task 2 no scanned class, and in `sliceConsumers` | |
  | activator `hostSliceEmpty` (HA release) | `construct`, `pending: task 6`; after Task 6 `wrapper` alone | |
  | `ClaimUnits.Stop` | `construct`, `pending: task 6`; after Task 6 `construct` and `wrapper` | |

  `TestSliceGuardCatchesANewCopyOnlyProof` is a separate test: it runs the scanner over `testdata/sliceguard/` alone, with an empty allow-list, and requires `copyonly.go`'s proof to be reported as `construct` with no entry. It never touches the production census.
- [ ] **Step 5: Seed the list,** one entry per `construct` or `parent` function:

  | Functions | Classes | Disposition |
  |---|---|---|
  | the name helpers | `construct` | `copy-only: defines the names` |
  | `setTier`, `lockSliceWrites`, `sliceTierFor`, `hostMountLines`, `slicePopulated`, `genView`, `handleParent`, `handleSize` | `construct` | `copy-only: web's tier and placement (spec §6.3)` |
  | the functions of `gvisorunit.go`, `gvisordrain.go`, `gvisorprobe*.go`, `sandboxstop.go`, `demo_policy.go`, `demo_cleanup.go`, `demo_claim.go`, `claimunit_bound.go`, `instanceexec/probe_hardening.go`, `host/claimunit_placement.go`, `host/claimunit_effective.go`, `host/claimunit_template.go`, `host/claimjournal_containment.go`, `activator/rolelaunch_root_linux.go` | `construct` (some also `parent`) | `copy-only: gVisor, demo, probe and claim-unit paths refuse workers (spec §3)`; their `parent` uses are `parent-property` |
  | `allowResolvers`, `applyLocalDeny`, `edgeFenceDeny`, `fenceWithoutAddresses`, `reach`, the functions of `internal/edgefence/edgefence.go` and `managedboot/units.go` | `parent` | `parent-property` |
  | the two root-generation functions; `populatedHostSlices`; `cgroupEventsUnder` | `parent` | as pinned; `walks-all`; `parent-property` (it joins a caller's slice under the parent) |
  | `assert`, `hostOf`, `isHostSliceName` | `construct` | `pending: task 3` |
  | `rootfsView`, `rootfsPlaced` | `construct` | `pending: task 2` |
  | `removeRootfsUnitFiles`, `removeRootfsUnitFilesOnce`, `stopRootfs`, `handleSweep`, the leftover sweep in `gen.go` | `construct` | `pending: task 5` |
  | activator `hostSliceEmpty`, the replica retirement and pool withdrawal proofs, `unitEvents`, `newUnitProcFor`, `newRootfsWorkerProc`; host `hostSliceCgroup`, the claim-stop writers check; `ClaimUnits.cgroupEmpty`, `ClaimUnits.Stop` | `construct` | `pending: task 6` |
  | `writeSizeReadBack`, `readSizeInForce`, `nestedUnitReadings` | `construct` | `pending: task 9` |

  Any other function the scanner reports when it first runs gets an entry by the same rules in this task; the test, not this table, is the complete list.
- [ ] **Step 6: Run** the Step 2 command (it includes the production-tree guard and, separately, the negative fixture). Expected: PASS.
- [ ] **Step 7: Commit** `instancectl: worker slice names, HostSlices and the slice-use guard (#1743)`.

---

### Task 2: Root starts a capped worker in its own slice (census; Review A)

**Files:**
- Modify: `internal/instancectl/server.go` (`request`, `parseRequest`, `sliceTierFor`), `fleetsize.go` (`parseTierRequest`), `rootfs.go` (`rootfsView`, `startRootfs`, `rootfsPlaced`, `handleReadyRootfs`), `names.go` (`ProbeReport`, `StartResponse`), `client.go`, `egress.go` (`assert`)
- Create: `internal/instancectl/workerslice.go`
- Test: `internal/instancectl/workerslice_test.go` (with `newRootfsBox`, `rootfs_test.go:116`, and `fakeCtl`)

**Interfaces:**
- Consumes: Task 1 names.
- Produces:
  - `/start` query parameter `worker_memory_max=<bytes>`; `request.workerTier cgroup.Limit` (zero is the shared shape)
  - `ProbeReport.WorkerSlices bool` (JSON `worker_slices,omitempty`), true on every `GET /ready/rootfs` answer
  - `StartResponse.Slice string` (JSON `slice,omitempty`), set only for a capped start
  - `func (c *Client) RootfsWorkerSlices(ctx context.Context) (bool, error)`
  - `func (c *Client) StartRootfsWorkerSized(ctx context.Context, host, name string, memoryMax, workerMemoryMax int64, img StagedImage) (StartResponse, error)`
  - `func CappedWorkerDropIn(host, name string) string` (`WorkerDropIn`'s bytes with `Slice=` naming `WorkerSliceName(host, name)`; `WorkerDropIn` is untouched)
  - `func (s *Server) applyWorkerSliceProperties(ctx context.Context, host, worker string, tier cgroup.Limit) error`
  - `func (s *Server) workerSlicePopulated(host, worker string) bool` (absent is no, unreadable is yes)
  - `func (e *EgressAsserter) LockCopy(host string) (unlock func())` (the copy slice's lock; a nil asserter returns a no-op)
  - `type assertMode int` with `assertSweep`, `assertStart`, `assertStrict`
  - `func (e *EgressAsserter) assertSliceLocked(ctx context.Context, host, slice string, pol EgressPolicy, mode assertMode, rep *EgressReport) error` (today's `assert` from its first read-back on, for one physical slice)
  - `func (e *EgressAsserter) AssertWorkerStart(ctx context.Context, host, worker string) error` (caller holds `LockCopy`; `assertStrict`; it does not replace the host's recorded report)

- [ ] **Step 1: Write the failing tests.**
  - `TestWorkerMemoryMaxParses`: with `role=worker&worker=sidekiq&runtime=rootfs&memory_max=<4g>&worker_memory_max=<12g>`, `req.workerTier.MemoryMax == 12<<30`. 400 for: the parameter on `role=run`; on `/stop`; a value that is no size row; `2147483648` with the text `worker_memory_max 2147483648 is not a fleet size`; `12g` on a server whose `Fleet.Fleet` is false.
  - `TestCappedWorkerStartOrder`: the fake systemctl's calls are, in order: `set-property --runtime <worker slice> MemoryMax=12884901888 MemoryHigh=11596411692 MemorySwapMax=12884901888 CPUWeight=200 CPUQuota=2400% IOWeight=200`; a `show` of the worker slice's `IPAddressAllow`; `set-property --runtime <worker slice> IPAddressAllow= IPAddressAllow=10.0.5.20/32`; a second `show` of it; the `show` of the unit and the worker slice; `start <unit>`. No call writes `MemoryMax=` to `SliceName(host)`. The drop-in equals `CappedWorkerDropIn(host, "sidekiq")` and has exactly one `Slice=` line. The response's `Slice` is the worker slice.
  - `TestCappedWorkerStartRefusedWhenItsSliceIsPopulated`: 409; no `set-property`, no `start`.
  - `TestCappedWorkerStartRefusedWhenEgressReadBackDiffers`: the read-back returns another address: 502; `start` never called.
  - `TestCappedWorkerStartRefusedWhenAllowUnreadable` (Astra P1-6): the policy wants nothing, the slice owes nothing, no runtime drop-in is on disk, and `show IPAddressAllow` on the worker slice fails: 502; `start` never called. The same fixture through `AssertStart` on the copy's slice still starts (today's rule, unchanged).
  - `TestCappedStartHoldsTheCopyLock`: the fake blocks in `start <unit>` on a channel; while it is parked, `TryLock` on the copy's mutex (test helper `copyLockFree(host) bool`) is false; after release and the handler's return it is true.
  - `TestCappedWorkerPlacementRefusedElsewhere`: the post-start `show` reports a `ControlGroup` under the copy's slice: ended as a misplaced unit.
  - `TestWorkerStartLeavesTheHostReportAlone`: after a capped start `Reports()[host]` equals what it was before.
  - `TestUncappedWorkerStartIsByteIdentical`: with no `worker_memory_max`, the systemctl calls and drop-in bytes equal `testdata/worker_start_plain.golden`, captured from this test at the parent commit.
  - `TestReadyRootfsAdvertisesWorkerSlices`: the JSON holds `"worker_slices":true`; `RootfsWorkerSlices` is false against a body without the field.
- [ ] **Step 2: Run** `go test ./internal/instancectl -run 'TestWorkerMemoryMax|TestCappedWorker|TestCappedStart|TestWorkerStartLeaves|TestUncappedWorkerStartIsByteIdentical|TestReadyRootfsAdvertises' -count=1`. Expected: FAIL to build, `undefined: CappedWorkerDropIn`.
- [ ] **Step 3: Implement.** `parseRequest` admits `worker_memory_max` only when `v.worker && v.tier && req.role == RoleWorker && req.rootfs()`; the value must be a `cgroup.SizeOf` row whose name passes `cgroup.FleetSize`; `parseTierRequest` judges it with `s.tierAllowed`. Split `sliceTierFor`'s argument list into `sliceTierArgs(slice string, logical cgroup.Limit, family execsandbox.Family) []string`, used by `sliceTierFor` and `applyWorkerSliceProperties`, so both slices get their memory, CPU and IO rows from one writer. In `startRootfs`, for a capped worker, after `holdRootfsUnit`:
  1. `defer s.Egress.LockCopy(req.host)()`
  2. refuse (409) if `workerSlicePopulated`
  3. `applyWorkerSliceProperties` (502 on error)
  4. `AssertWorkerStart` (502 on error)
  5. write `CappedWorkerDropIn`; `rootfsView` and `rootfsPlaced` take the expected slice as a new `slice string` parameter (every other caller passes the copy's)
  6. skip the cold-slice `setTier` branch (`rootfs.go:764-769`): a capped worker never writes the copy's slice's tier.

  The copy's lock is held through `systemctl start` (short for these `Type=simple` units); the sweep and any other `AssertStart` of that host wait behind it, which the lock test shows.

  In `assertStrict` mode `assertSliceLocked` returns an error for any failed read-back, before or after the write, and never consults `startMayHold` (`egress.go:294-300` is the exception it must not inherit). `assert` becomes: lock, read the source, `assertSliceLocked` for `SliceName(host)` in its caller's mode.
- [ ] **Step 4: Update the guard and run it on the production tree.** `rootfsView` and `rootfsPlaced` no longer build a name: their `construct` entries go and both join `sliceConsumers` (callers `startRootfs`, and `startRootfsCmd` for `rootfsPlaced`, which passes the copy's slice). `startRootfs` is `construct` with `wrapper`; `startRootfsCmd` is `construct`, `copy-only: one-shot units stay in the copy's slice (spec §6.3)`. Change `TestSliceGuardClassifiesRealSites`'s row for `rootfsView` in this commit.
- [ ] **Step 5: Run** the Step 2 command plus `-run 'TestRootfsWorker|Egress|TestSliceGuard'`. Expected: PASS.
- [ ] **Step 6: Commit** `instancectl: start a capped worker in its own sibling slice (#1743)`.

---

### Task 3: Egress over every slice of a copy, under one lock (census; Review A)

**Files:**
- Modify: `internal/instancectl/egress.go` (`assert`, `Sweep`, `dischargeIdle`, `hostOf`, `closeUnnamed`)
- Test: `internal/instancectl/egress_workerslice_test.go`

**Interfaces:**
- Consumes: Task 1 names; `assertSliceLocked`, `LockCopy` (Task 2).
- Produces: `Assert` and `AssertStart` cover every slice of `HostSlices(e.CgroupRoot, host)` in one report; `hostOf` names a worker slice's host; every `lockSlice` call is `e.lockSlice(CopySliceOf(slice))`; `func (e *EgressAsserter) ForgetSlice(slice string)` (drops the slice's due file and held state; caller holds the copy lock); test seam `e.afterIdleObserved func()` (called in `dischargeIdle` between its populated read and `clearDue`).

- [ ] **Step 1: Write the failing tests.**
  - `TestAssertCoversEveryHostSlice`: copy and `sidekiq` slices present; both hold `IPAddressAllow=10.0.5.20/32` after `Assert`.
  - `TestAssertContinuesPastOneFailingSlice` (Review Focus 2): slices for `sidekiq` and `mail-jobs`; `set-property` fails on `sidekiq`'s. The other two are written, `Assert` errors, the report is failing.
  - `TestAssertListingErrorFails`: `HostSlices` errors: `Assert` errors and `AssertStart` refuses.
  - `TestSweepLeavesNamedWorkerSliceAlone`: only the worker slice is populated and it holds the host's allow. After `Sweep`: no call whose only assignment is `IPAddressAllow=`, no `restart`, one `Assert` of the host.
  - `TestSweepClosesUnnamedWorkerSlice`: a hashed ID not in `e.names`, holding an allow: `set-property --runtime <slice> IPAddressAllow=` and a restart of its unit.
  - `TestSweepNamesHashedWorkerSliceThroughNames` (Review Focus 4): the same slice with its host in `e.names` is asserted, not closed.
  - `TestDischargeHoldsTheCopyLockAcrossObservationAndClear` (Astra P2): the worker slice owes `dueRevoke` and reads `populated 0`. Park `dischargeIdle(workerSlice)` in `afterIdleObserved`. While parked: `copyLockFree(host)` is false, and a goroutine calling `LockCopy(host)` has not signalled its `acquired` channel (checked with a non-blocking receive). Release the seam: `acquired` fires and the due is cleared. Repeat with `closeUnnamed` parked in the fake's `set-property`.
  - `TestDischargeIdleKeepsDebtOfARunningWorkerSlice`: `populated 1` keeps `dueRevoke`; `DueDir/<worker slice>` stays one file per physical slice.
- [ ] **Step 2: Run** `go test ./internal/instancectl -run 'TestAssertCovers|TestAssertContinues|TestAssertListing|TestSweep.*WorkerSlice|TestDischarge' -count=1`. Expected: FAIL (the worker slice holds nothing).
- [ ] **Step 3: Implement.** `assert` loops `assertSliceLocked` over `HostSlices`; with `e.CgroupRoot == ""` it is the copy's slice alone. An error on one slice is kept and the loop goes on; the first error is returned. `hostOf` first tries `ParseWorkerSliceName`, resolves the ID through `e.names` as for a copy slice, and requires `WorkerSliceNameOf` to give the slice back. `Sweep` skips a host it has already asserted in this sweep. `closeUnnamed`'s body is unchanged: an unnamed worker slice is closed exactly as an unnamed copy slice.
- [ ] **Step 4: Run** `go test ./internal/instancectl -run 'Egress|TestAssert|TestSweep|TestDischarge|TestSliceGuard' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `egress: assert and sweep every slice of a copy under one lock (#1743)`.

---

### Task 4: The parity comparison test on real systemd (evidence for Reviews A and B)

**Files:**
- Create: `internal/host/process_sizes_rootrunner_linux_test.go`, `internal/host/process_sizes_fixtures_rootrunner_linux_test.go` (both `//go:build linux && rootrunner`)

**Interfaces:**
- Consumes: `ixrInstallTemplate` (`interactive_rootrunner_linux_test.go:273`), `egressTargetNetns`, `egressShow`, `egressMustCtl`, `egressReach`, `egressServe` (`egress_fixtures_rootrunner_linux_test.go`); `Client.StartRootfsWorkerSized`.
- Produces: `TestRootWorkerSliceParity`, `TestRootWorkerSliceOOMSparesWeb`, `TestRootWorkerSliceTeardown`.

- [ ] **Step 1: Build the fixtures** (the existing ones give neither a rootfs web nor a worker, Fable P2-7):
  - `psInstallTemplates(t)`: the rootfs generation and rootfs worker templates (`UnitPrefixRootfsGen`, `UnitPrefixRootfsWorker`) from `unitsFS`, with the test binary at `/opt/carlos/carlos`.
  - `psStageImage(t) instancectl.StagedImage`: a read-only image whose manifest declares `web` and the worker `sidekiq`, both running the test binary.
  - payload modes registered in `init`: `ps-web` (serves on its socket and answers `?dial=<addr>`), `ps-worker` (a unix socket in its data directory with two commands: `dial <addr>` and `alloc <bytes>`).
  - `psBox`: a real `instancectl.Server` with `Fleet: cgroup.FleetGate{Fleet: true, MemTotal: <the box's>}`, the real egress asserter, and cleanup that stops both units, runs `systemctl revert` and `stop` on both slices and removes the netns.
- [ ] **Step 2: Write `TestRootWorkerSliceParity`.** It fails rather than skips without root, systemd as PID 1 or cgroup v2. Start web at `xlarge` and `sidekiq` capped at `4g` with egress allow `10.0.5.20`; run one `Sweep`; then assert:
  - `IPAddressAllow`, `IPAddressDeny` and `TasksMax` are equal on the two slices;
  - every size row's effective value on each slice, from its `cgroup.Sizes` row. Worker slice: `MemoryMax=4294967296`, `MemoryHigh=3865470561`, `MemorySwapMax=4294967296`, `CPUWeight=200`, `CPUQuotaPerSecUSec=8s`, `IOWeight=200`. Copy's slice: `2147483648`, `1932735276`, `2147483648`, `200`, `4s`, `200`;
  - the file names under `/run/systemd/system.control/<slice>.d` are the same set for both slices (a property set on one and not the other fails);
  - the worker unit's `ControlGroup` is `/carlos.slice/carlos-instances.slice/<worker slice>/<unit>`, web's is under the copy's slice, and cgroupfs `memory.max` under the worker slice is `4294967296`;
  - the worker reaches `10.0.5.20` and does not reach the fixture's second address.
- [ ] **Step 3: Write `TestRootWorkerSliceOOMSparesWeb`:** `alloc` past 4 GiB ends the worker unit with result `oom-kill`; web stays `active` and answers.
- [ ] **Step 4: Write `TestRootWorkerSliceTeardown`** (Fable P2-2): stop the worker; its slice's cgroup directory is gone and `HostSlices` is the copy's slice alone; after another `Sweep`, `/run/systemd/system.control/<worker slice>.d` does not exist. Then an uncapped start of `sidekiq` runs under the copy's slice.
- [ ] **Step 5: Compile locally:** `go vet -tags rootrunner ./internal/host/ && GOOS=linux GOARCH=arm64 go test -c -tags rootrunner -o $TMPDIR/ps-root.test ./internal/host && rm $TMPDIR/ps-root.test`. Expected: builds.
- [ ] **Step 6: Run on the root runner** (a box with at least 6 GiB) after Task 5: `go test -tags rootrunner ./internal/host/ -run 'TestRootWorkerSlice' -count=1 -v`. Expected: PASS. Post the box, the tip and the output tail on #1743 as "Root-runner acceptance". Reviews A and B do not close without it.
- [ ] **Step 7: Commit** `host: root-runner parity tests for a capped worker's slice (#1743)`.

---

### Task 5: Termination proofs and teardown for a worker slice (census; Review A)

**Files:**
- Modify: `internal/instancectl/rootfs.go` (`removeRootfsUnitFiles`, `removeRootfsUnitFilesOnce`, `stopRootfs`, the uncapped branch of `startRootfs`), `server.go` (`handleSweep`, `:1402`), `gen.go` (the leftover sweep, `:753`), `workerslice.go`
- Test: `internal/instancectl/workerslice_stop_test.go`

**Interfaces:**
- Consumes: `rootfsUnitProven(query, wait, slice, unit, every, extra...)`, whose `extra` cgroup paths must each be empty; `workerUnitGroups`; `LockCopy`, `ForgetSlice`; `RuntimeControlDir`.
- Produces:
  - `Server.ControlDir string` (test seam; `""` means `RuntimeControlDir`)
  - `func (s *Server) workerSliceResidue(host, worker string) bool` (the slice's runtime drop-in directory or its cgroup directory exists; two `stat` calls, no systemctl)
  - `func (s *Server) revertWorkerSliceLocked(ctx context.Context, hold *rootfsUnitHold, host, worker string) error` (caller holds `LockCopy`)
  - `func (s *Server) revertWorkerSlice(ctx context.Context, hold *rootfsUnitHold, host, worker string) error` (takes `LockCopy`, then the locked form)

- [ ] **Step 1: Write the failing tests.**
  - `TestStopCappedWorkerProvesTheWorkerSlicePath`, for `sidekiq` and `mail-jobs`: the unit is `inactive`, systemd's `ControlGroup` answer is empty, the copy-slice path is absent and the canonical worker-slice path reads `populated 1`: `/stop` answers `statusGenUnproven` and the files remain. With `populated 0`: 200 and the files are gone.
  - `TestStopAfterClearStillProvesTheWorkerSlice`: the same on a server that never received `worker_memory_max`.
  - `TestLeftoverSweepSeesAWorkerInItsSlice`, for `mail-jobs`: `POST /sweep` and the `gen.go` leftover sweep keep the files of a worker whose canonical worker-slice path is populated.
  - `TestRevertThenStopAtProvenWorkerStop`: with residue, the calls after the proof are `revert <worker slice>` then `stop <worker slice>`, and `DueDir/<worker slice>` is gone. Neither is called when the slice is populated or unreadable.
  - `TestOrdinaryWorkerStopIsByteIdentical` (Astra P2): no residue; the calls and the answer equal `testdata/worker_stop_plain.golden` from the parent commit.
  - `TestMisplacedCappedStartReturns` (Fable P2-1): the Task 2 misplaced-start fixture answers within the test's context, `copyLockFree(host)` is true afterwards, and no `revert` was called.
  - `TestFailedCappedStartDoesNotRevert`: `systemctl start` fails; `abandonUnit` runs; no `revert`.
  - `TestUncappedStartRevertsAResidualSlice`: residue present: `revert` and `stop` of the slice precede `start`; 409 when the residual slice is populated. `TestUncappedStartWithNoResidueMakesNoRevert`.
  - `TestRevertNeedsTheUnitHold`: a hold on another unit returns `errRootfsUnitNotHeld`.
- [ ] **Step 2: Run** `go test ./internal/instancectl -run 'TestStopCappedWorker|TestStopAfterClear|TestLeftoverSweepSees|TestRevert|TestOrdinaryWorkerStop|TestMisplacedCappedStart|TestFailedCappedStart|TestUncappedStart' -count=1`. Expected: FAIL (200 where unproven was expected).
- [ ] **Step 3: Implement.** Every proof of a worker unit passes `workerUnitGroups(unit)...` as `extra`, whatever the setting says: both paths are read, so the kernel half is never vacuous and never depends on configuration. `revertWorkerSliceLocked` checks `s.holdsRootfsUnit(hold, unit)`; returns nil at once when `workerSliceResidue` is false; requires the slice proven empty (events readable or absent); runs `systemctl revert <slice>`, then `systemctl stop <slice>` so its cgroup goes, then `s.Egress.ForgetSlice(slice)`. Call sites, and no others:
  - `stopRootfs`, after the proof of a worker unit: `revertWorkerSlice`;
  - `handleSweep`'s leftover branch and the `gen.go` leftover sweep, after their proof of a worker unit: `revertWorkerSlice`;
  - an uncapped worker start, before its drop-in, only when `workerSliceResidue`: `revertWorkerSlice`.

  A start's own failure paths (`abandonUnit`, and `rootfsPlaced` through `endMisplaced` and `remove`) do not revert: the next start rewrites or reverts. Nothing writes under the control directory by hand.
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestRootfs|TestSliceGuard'`. Expected: PASS, the production-tree guard included (the Task 5 entries become `construct` with `wrapper`; `rootfsUnitProven` stays in `sliceConsumers`).
- [ ] **Step 5: Commit** `instancectl: prove, revert and stop a worker's slice at stop (#1743)`.
- [ ] **Step 6: Review A** (Astra): Tasks 1, 2, 3 and 5 in one brief, once Task 4's run is posted.

---

### Task 6: Host-empty proofs see every slice (census; Review B)

**Files:**
- Create: `internal/activator/hostslices.go`
- Modify: `internal/activator/harelease.go:68`, `replicaretirement.go:22`, `poolwithdrawal.go:251`, `rootfs.go:502` (`unitEvents`), `unitproc.go:247`; `internal/host/movesoffline.go:414`, `movespass.go:397`, `claimstop_writers_linux.go:411`; `internal/instancectl/claimunit.go` (`cgroupEmpty` `:102`, `Stop` `:277`); `internal/cgroup/hostprocs.go`
- Test: `internal/activator/hostslices_test.go`, `internal/host/movesoffline_workerslice_test.go`, `internal/host/rootgeneration_workerslice_test.go`, `internal/instancectl/claimunit_workerslice_test.go`

**Interfaces:**
- Consumes: `instancectl.HostSlices`, `WorkerSliceName`, `workerUnitGroups`' rule, `StartResponse.Slice`.
- Produces:
  - `ExecBackend.HostSlices func(host string) ([]string, error)` (test seam; nil means `instancectl.HostSlices(b.cgroupRoot(), host)`)
  - `func (b *ExecBackend) hostSlicesEvents(rt registry.Route) (exists, populated bool, err error)` (exists if any slice exists; populated if any is; the first error wins)
  - `func hostSliceCgroups(cgroupRoot, host string) ([]string, error)` in `internal/host`
  - `func SliceProcs(dir string) (int, error)` in `internal/cgroup` (the walk `hostProcs` already does for its slice argument)
  - a worker `unitProc`'s `slice` is `started.Slice` when root reported one, validated to be `SliceName(host)` or `WorkerSliceName(host, name)`.

- [ ] **Step 1: Write the failing tests.** One table drives `TestHAReleaseWaitsForAWorkerSlice`, `TestReplicaRetirementWaitsForAWorkerSlice` and `TestPoolWithdrawalWaitsForAWorkerSlice`:

  | Case | Copy slice | Worker slice | Column set | Empty | Error |
  |---|---|---|---|---|---|
  | only web | `populated 1` | absent | yes | no | no |
  | only a worker | `populated 0` | `populated 1` | yes | no | no |
  | only a worker, setting cleared | `populated 0` | `populated 1` | no | no | no |
  | nothing | `populated 0` | `populated 0` | yes | yes | no |
  | absent parent | absent | absent | no | yes | no |
  | unreadable worker slice | `populated 0` | a directory in place of `cgroup.events` | yes | no | yes |

  - `TestUnitEventsReadsBothSlicePathsForAWorker` (Review Focus 1), with `mail-jobs`: a worker `unitProc` whose `slice` is the copy's (re-adopted after an agent restart), systemd's `ControlGroup` answer empty, only the canonical worker-slice path populated: `exists, populated` are true.
  - `TestOfflineMoveCountsWorkerSliceProcs`: `cfg.Procs(host)` counts a process in the worker slice once, and the flat exec cgroup once; a listing error is an error, never zero.
  - `TestClaimStopWritersSeeAWorkerSlice`, `TestClaimUnitCgroupEmptySeesAWorkerSlice`, `TestClaimUnitStopSeesAWorkerSlice` (the direct `WaitCgroupEmpty` at `claimunit.go:277` runs before launch state is cleared, so it grants that): a populated worker slice makes each not empty.
  - `TestRetiredGenerationWalkSeesAWorkerSlice`: the walk in `rootgeneration_retired_linux.go` reports a unit under a worker slice.
- [ ] **Step 2: Run** `go test ./internal/activator -run 'WorkerSlice|TestUnitEventsReadsBoth' -count=1`. Expected: FAIL ("only a worker": empty).
- [ ] **Step 3: Implement.** The three proofs call `hostSlicesEvents`. `unitEvents` reads the proc's slice path and, for a rootfs worker unit, the other slice's path, built with `WorkerSliceNameOf`. The moves `Procs` is `cgroup.HostProcs` for the copy's slice plus `cgroup.SliceProcs` for each worker slice. The claim-stop writers check, `ClaimUnits.cgroupEmpty` and `ClaimUnits.Stop` each also require every worker slice of `HostSlices` empty.
- [ ] **Step 4: Finish the guard and run it on the production tree.** The HA release, replica retirement and pool withdrawal proofs no longer build a name: their entries go and they are `wrapper` alone. `unitEvents`, `newUnitProcFor`, `newRootfsWorkerProc`, the host checks, `ClaimUnits.cgroupEmpty` and `ClaimUnits.Stop` become `construct` with `wrapper`. Update those rows of `TestSliceGuardClassifiesRealSites`. Add `TestSliceGuardHasNoPendingTerminationSites` (only Task 9's three entries may still be `pending`).
- [ ] **Step 5: Run** `go test ./internal/activator -run 'WorkerSlice|TestUnitEvents|HARelease|ReplicaRetirement|PoolWithdrawal' -count=1 && go test ./internal/host -run 'TestOfflineMove|TestClaimStop|TestRetiredGeneration' -count=1 && go test ./internal/instancectl -run 'TestClaimUnit|TestHostSlice|TestSliceGuard' -count=1 && go test ./internal/cgroup -run Procs -count=1`. Expected: PASS.
- [ ] **Step 6: Commit** `proofs: a copy is empty only when every one of its slices is (#1743)`.
- [ ] **Step 7: Review B** (Astra): this task's diff, with Task 1 as context and Task 4's run posted.

---

### Task 7: The policy field, the registry column and the box's converge (census; Review C)

**Files:**
- Modify: `internal/apppolicy/apppolicy.go` (`Policy`, `Validate`); `internal/registry/registry.go` (`Route`, schema, scan, write, `SetPolicy`), `forward.go`, `remote_dispatch.go`; `internal/provision/apppolicy_reconcile.go` (`appPolicyCols`, `policyColsFor`), `reconcile.go:1174-1181`
- Modify, callers of `SetPolicy` (36 call sites): `internal/provision/reconcile.go`, `internal/registry/remote_dispatch.go`, `internal/registry/policycols_test.go`, `forward_writers_test.go`, `internal/host/egress_nudge_test.go`, `egress_source_test.go`, and the tagged `internal/host/egress_fixtures_`, `egress_interrupt_`, `egress_rail_`, `egress_size_`, `egress_startpaths_rootrunner_linux_test.go`
- Test: `internal/apppolicy/processsizes_test.go`, `internal/registry/processsizes_test.go`, `internal/provision/apppolicy_processsizes_test.go`

**Interfaces:**
- Produces:
  - `Policy.ProcessSizes map[string]string` (JSON `process_sizes,omitempty`)
  - `func (p *Policy) ProcessSizesColumn() string` (`name=size` pairs joined by `,`, sorted by name; `""` for none)
  - `Route.ProcessSizes string`, column `process_sizes TEXT`
  - `func ParseProcessSizes(col string) map[string]string` in `registry` (nil for `""` or malformed text)
  - `func (t Route) ProcessSize(worker string) (size string, ok bool)`
  - `func (r *Registry) SetPolicy(host, egressAllow, size, processSizes, expiresAt string) error`

- [ ] **Step 1: Write the failing tests.**
  - `TestPolicyProcessSizesValidate`: valid `{"sidekiq":"12g","mail-jobs":"8g"}`. `ErrInvalid` for a key that fails `release.ValidWorkerName`, for `web`, `release`, `console`, for the values `xlarge` and `10g`, and for more than `release.MaxWorkers` entries. `demo.ErrPolicy` for a demo policy carrying the field.
  - `TestPolicyWithoutProcessSizesIsByteIdentical`: the signed wire of a policy with a nil map does not contain `process_sizes`.
  - `TestProcessSizesColumnRoundTrip`: the map above gives `mail-jobs=8g,sidekiq=12g` and parses back; `ParseProcessSizes("sidekiq")` is nil.
  - `TestPolicyColsProcessSizes`: a verified policy gives the column; `policyTransient` leaves it unchanged; refused, unverifiable, expired and demo give `""`. The egress and size columns of each case equal today's.
  - `TestSetPolicyProcessSizes`: round trip locally and through the remote dispatch; a forward row refuses it.
  - `TestConvergeMovesOnProcessSizes`: a change of the column alone calls `SetPolicy` and `noteSizeChanged`.
- [ ] **Step 2: Run** `go test ./internal/apppolicy ./internal/registry ./internal/provision -run 'ProcessSizes' -count=1`. Expected: FAIL to build, `p.ProcessSizes undefined`.
- [ ] **Step 3: Implement,** and update every `SetPolicy` caller in the same commit (existing callers pass `""`). The fleet-size check uses the package's own `sizeNames[4:]`; add `TestFleetSizeNamesAreCgroupFleetSizes`.
- [ ] **Step 4: Run** `go build ./... && go vet -tags rootrunner ./internal/host/ ./internal/registry/ && go test ./internal/apppolicy ./internal/registry -count=1 && go test ./internal/provision -run 'ProcessSizes|PolicyCols|ConvergeMoves|AppPolicy' -count=1 && go test ./internal/host -run 'Egress' -count=1`. Expected: PASS, and the tagged fixtures compile. The unrestricted `internal/provision` suite is not run here: its census test is red until Task 17 proposes the overlay.
- [ ] **Step 5: Commit** `policy: process_sizes field and its registry column (#1743)`.

---

### Task 8: The agent launches a capped worker, awake copies included (census)

**Files:**
- Modify: `internal/activator/activator.go` (`actEntry`, beside `pendingSize` `:754-765`), `size.go` (`sizePass` `:249-293`), `rootfsworkers.go:779` (the worker start's route), `control.go` (`RootfsControl`), `backend_rootfs.go` (`LaunchRootfsWorker`), `rootfsenv.go` (`rootfsWorkerVars`)
- Test: `internal/activator/workersize_test.go`

**Interfaces:**
- Consumes: `Route.ProcessSize` (Task 7); `Client.RootfsWorkerSlices`, `StartRootfsWorkerSized` (Task 2).
- Produces: `actEntry.pendingProcessSizes string`, `pendingProcessSizesSet bool`, `processSizesSeen string`; `func (a *Service) workerRouteLocked(e *actEntry) registry.Route` (`e.route` with only `ProcessSizes` overlaid from the pending value; `sizedRouteLocked` and its `Size` swap are left alone, `activator.go:754-760`); `RootfsControl` gains the two client methods; `func (a *Service) WorkerShared(host, worker string) bool`.

- [ ] **Step 1: Write the failing tests.**
  - `TestAwakeCopyTakesAChangedProcessSize` (`Service`-level, `newTrackedService`): wake `shop-a.example.com` with an empty column; set the row's column to `sidekiq=12g`; `NoteSize`; run the size pass; hand the workers over: the next worker start is `StartRootfsWorkerSized(…, 12884901888, …)`. Column to `8g`, a crash restart sends `8589934592`. Column cleared: the next start is `StartRootfsWorker`. Across all three the fake control saw no `/size` call (`ResizeLive`) and the entry's resize-in-flight mark was never set.
  - `TestSizePassWithWebAndWorkerChange`: `Size` and the column change together: the web resize runs and retries exactly as today, and the column is recorded on the first pass even when the web write fails.
  - `TestLaunchWorkerSendsItsSize` (`CARLOS_MEMORY_MIB=12288`); `TestLaunchWorkerCapabilityFallback` (capability false: `StartRootfsWorker`, web's `CARLOS_MEMORY_MIB`, `WorkerShared` true, one log line); `TestLaunchWorkerPlainAsksNothingNew` (`RootfsWorkerSlices` never called); `TestLaunchWorkerUnknownSizeStartsShared` (column `sidekiq=10g`).
- [ ] **Step 2: Run** `go test ./internal/activator -run 'TestAwakeCopyTakes|TestSizePassWith|TestLaunchWorker' -count=1`. Expected: FAIL to build (the fake lacks `StartRootfsWorkerSized`).
- [ ] **Step 3: Implement `sizePass`.** Its unchanged-row early return compares `fresh.Size` with `sizeSeen` **and** `fresh.ProcessSizes` with `processSizesSeen`. Under the entry's mutex it records `processSizesSeen`, `pendingProcessSizes` and `pendingProcessSizesSet` first. Then, when `fresh.Size == e.sizeSeen` (a worker-only change, no web resize owed), it finishes the check and returns **before** the resize-in-flight mark and `ResizeLive` (`size.go:286-293`). When a web write is owed the existing path and its retry are unchanged. `e.route` is still never written.
- [ ] **Step 4: Implement the launch.** The worker start takes `rt := a.workerRouteLocked(e)` instead of `e.route`. In `LaunchRootfsWorker`, between `prepareWorker` and the launch file: `rt.ProcessSize(name)`, `cgroup.SizeByName`, and `rc.RootfsWorkerSlices(ctx)` only when a size is named.
- [ ] **Step 5: Run** `go test ./internal/activator -run 'TestAwakeCopyTakes|TestSizePass|TestLaunchWorker|RootfsWorker|Size' -count=1`. Expected: PASS.
- [ ] **Step 6: Commit** `activator: carry process sizes to running copies and to root (#1743)`.

---

### Task 9: Size read-back, the status cell, the committed figure and metrics (census)

After Tasks 7 and 8 (spec §8 step 4) because the cell compares against the column.

**Files:**
- Modify: `internal/instancectl/size.go` (`SizeReadBack`, `writeSizeReadBack`); `internal/host/sizestatus.go` (`rowSizeCell`, `sizeCommittedMiB`), `metrics_nested.go` (`nestedUnitReadings`)
- Test: `internal/instancectl/size_workerslice_test.go`, `internal/host/sizestatus_workers_test.go`, `internal/host/metrics_nested_workers_test.go`

**Interfaces:**
- Consumes: `HostSlices`, `ParseWorkerSliceName`, `registry.ParseProcessSizes`, `Service.WorkerShared`, `workerRouteLocked`'s column.
- Produces: `SizeReadBack.Workers map[string]SizeReadBack` (JSON `workers,omitempty`); `func workerSizeCells(cgroupRoot string, rt registry.Route, shared func(worker string) bool) string`; the heartbeat's `RowLayout.Size` carries web's cell followed by one ` <worker>:<cell>` per capped worker, sorted.

- [ ] **Step 1: Write the failing tests.**
  - `TestRowSizeCellWithWorkers`:

    | Web cell | Column | Worker slice `memory.max` | Cell |
    |---|---|---|---|
    | `12g` | `sidekiq=12g` | 12 GiB | `12g sidekiq:12g` |
    | `12g` | `sidekiq=12g` | 8 GiB | `12g sidekiq:8g>12g` |
    | `12g` | `sidekiq=12g` | no slice | `12g sidekiq:shared` |
    | `12g` | empty | 12 GiB, populated | `12g sidekiq:12g>shared` |
    | `12g` | empty | `max` (a reverted residue) | `12g` |
    | `12g` | `sidekiq=12g` | unreadable | `12g sidekiq:?` |
    | `12g` | empty | no slice | `12g` |

  - `TestSizeCommittedCountsWorkerSizes`: an awake host at `12g` with `sidekiq=12g` commits `24576`; asleep, 0.
  - `TestSizeReadBackListsWorkerSlices`: `GET /size` carries `workers.sidekiq.slice_memory_max == 12884901888` and omits a slice whose `MemoryMax` is infinity; `POST /size` writes only `SliceName(host)`.
  - `TestNestedUnitReadingsIncludeWorkerSlices`: a unit under the worker slice adds to the host's one reading; with no worker slice the reading equals today's.
- [ ] **Step 2: Run** `go test ./internal/host -run 'TestRowSizeCellWithWorkers|TestSizeCommittedCounts|TestNestedUnitReadingsInclude' -count=1 && go test ./internal/instancectl -run TestSizeReadBackLists -count=1`. Expected: FAIL (`12g` where `12g sidekiq:12g` was expected).
- [ ] **Step 3: Implement.** `nestedUnitReadings` walks the copy's slice directory and the host's worker slice directories found in one listing of `root` per call.
- [ ] **Step 4: Run** the Step 2 commands plus `go test ./internal/instancectl -run 'TestHostSlice|TestSliceGuard' -count=1`; `TestSliceGuardHasNoPending` replaces Task 6's narrower test. Expected: PASS.
- [ ] **Step 5: Commit** `status: show and count each capped worker's size (#1743)`.

---

### Task 10: UX pass and copy review with Luna (before any string reaches code)

**Files:**
- Create: `docs/superpowers/plans/2026-12-07-process-sizes-copy.md` (the copy record: one table of id, file, text, status, as `2026-12-04-edge-reserved-rules-copy.md`)

- [ ] **Step 1: UX pass** (AGENTS.md, before the copy review): lay out `apps show`, a `status --layout` row with its publication line, an `instances list` row, and the door's first-use output, with real values at 80 columns. The state leads each line.
- [ ] **Step 2: Draft every string in the copy record.** No em dashes; CLI lines lower case. The ids and where each is spoken:

  | id | Where |
  |---|---|
  | PZ-01, PZ-02 | `--process` flag help; `apps set` usage |
  | PZ-03, PZ-04 | set and cleared confirmations |
  | PZ-40 | the set is saved but the console floor is not confirmed yet: run the command again |
  | PZ-41 | create refusal at the seed and import doors for an app with a process size |
  | PZ-37 | printed once, when a set confirms the deployment's first use: from now on this deployment cannot run a console older than the floor release |
  | PZ-05 to PZ-10, PZ-12 | door refusals: not rootfs; not an owned fleet; a box under claims or gVisor; not a declared worker; `web`, `release` or `console`; a shared size; below the floor |
  | PZ-32 | door and create refusal: an instance with no label and no copy assignment; names `carlos instances label` |
  | PZ-13 to PZ-16 | CLI: `--process` without `--size`; `--process` with other settings; a bad size; a console without the door |
  | PZ-17 | the over-commit warning |
  | PZ-18, PZ-33 | platform promotion refused below the floor; console build refused by the console floor |
  | PZ-19 | destination refusal, naming the worker and its size |
  | PZ-20, PZ-21 | `apps show`: the `process sizes` line; not declared by the serving release |
  | PZ-36 | publication state `owed`: recorded, not published yet; with no bucket object, set it again to publish |
  | PZ-22, PZ-23, PZ-24 | states `dropped`, `repair-pending`, `repaired` (at revision N) |
  | PZ-35 | state `removed`: sizes the published policy carried and this console's settings did not, named, removed at revision N |
  | PZ-25, PZ-26 | the cell word `shared`; the status note that explains it |
  | PZ-27, PZ-34 | column headings `PROCESS-SIZES`, `PROCESS-IN-FORCE` |
  | PZ-28, PZ-38 | audit details: a republish; a removal, naming the entries |
  | PZ-29, PZ-30, PZ-31, PZ-39 | prose in `docs/site/rootfs.md`, `rails.md`, `cli.md`; the console restore note |

  PZ-11 is not used: a size that does not fit reuses PS-2-C01 (`fleetSizeRoomMsg`) unchanged.
- [ ] **Step 3: Luna copy review.** Send the record's table and the docs paragraphs to Luna (the `reroll.sh` route, from an empty working directory). Apply her edits verbatim, set each row to approved, note the review id in the record's header.
- [ ] **Step 4: Commit** `docs: process sizes copy record, approved (#1743)`.

---

### Task 11: The console table, the publication states and the first-use obligation (Review D)

**Files:**
- Create: `internal/console/processsizes_store.go`, `internal/console/processsizepub.go`
- Modify: `internal/console/store.go` (schema, beside the `apps.lifetime` migration), `interactivepolicy.go` (`forgetDeadLifetimesTx`, `:231`)
- Test: `internal/console/processsizes_store_test.go`, `internal/console/processsizepub_test.go`

**Interfaces:**
- Consumes: `Store.AppLifetime`, `AppLifetimeTx` (`interactivepolicy.go:131`, `:136`).
- Produces (exact DDL is the implementer's; these are the keys and columns that decide behaviour):
  - table `app_process_sizes`: primary key (lifetime, process); size, set time, set by.
  - table `app_process_size_publication`: primary key lifetime; state, revision, detection time, confirmation time, missing entries, removed entries, absent flag.
  - table `console_obligations`: primary key name; created and confirmed times. One row is used, `process-sizes-floor`. It has no lifetime and no app: it is the deployment's.
  - `func (s *Store) AppProcessSizes(ctx context.Context, accountID int64, app string) (lifetime string, sizes map[string]string, err error)` (a trashed or absent app gives `""`, nil)
  - `func setAppProcessSizeTx(ctx context.Context, tx *sql.Tx, lifetime, process, size, by string, now time.Time) error` (`size == ""` deletes)
  - `func (s *Store) ProcessSizeApps(ctx context.Context) ([]AppRef, error)`
  - `type psState string`: `""` (none), `owed`, `published`, `dropped`, `repair-pending`, `repaired`, `removed`
  - `type psPublication struct { State psState; Revision uint64; DetectedAt, ConfirmedAt time.Time; Missing, Removed []string; Absent bool }` (`removed` with a zero `ConfirmedAt` is the unconfirmed removal)
  - `type psEvent struct { Kind psEventKind; Revision uint64; Missing, Extra []string; WantedEmpty bool; Now time.Time }` with kinds `psRecorded`, `psPublished`, `psPublishFailed`, `psRepairStarted`, `psSeenMatch`, `psSeenBucketDiffers`, `psSeenRecordedMissing`, `psSeenRecordedExtra`, `psSeenAbsent`
  - `type psAction string`: `psRepublishRecorded` (publish the recorded revision again, no audit), `psRepublishNext` (sign the table's set at the next revision, with an audit row), `psMarkAbsent` (today's confirmed absence; never create the object)
  - `func nextProcessSizePublication(st psPublication, ev psEvent) (psPublication, []psAction)` (pure and total; the only place the rules live)
  - `func (s *Store) ProcessSizePublication(ctx context.Context, lifetime string) (psPublication, error)`
  - `func setProcessSizePublicationTx(ctx context.Context, tx *sql.Tx, lifetime string, p psPublication) error` (inside a transaction that also changes the record)
  - `func (s *Store) CompareAndSetProcessSizePublication(ctx context.Context, lifetime string, was, next psPublication) (swapped bool, err error)` (writes only when the stored state and revision equal `was`'s; every write outside a record transaction uses it)
  - `func ensureFloorObligationTx(ctx context.Context, tx *sql.Tx, now time.Time) error` (inserts the row if absent), `func (s *Store) FloorObligation(ctx context.Context) (exists, confirmed bool, err error)`, `func (s *Store) ConfirmFloorObligation(ctx context.Context, now time.Time) error`
  - the wire type `type processSizePublicationView struct { State string; Revision uint64; DetectedAt time.Time; Missing, Removed []string; Absent bool }` (JSON `state`, `revision,omitempty`, `detected_at,omitempty`, `missing,omitempty`, `removed,omitempty`, `absent,omitempty`) and `func (p psPublication) view() *processSizePublicationView` (nil for none and for `published`)

**The transition matrix** (spec §6.2). Every state against every event; a cell is the next state and, after `/`, the action. `RR` is `psRepublishRecorded`, `RN` is `psRepublishNext`, `MA` is `psMarkAbsent`; `=` is unchanged; `removed?` is the unconfirmed removal.

| State | Recorded(N) | Published(M) | PublishFailed | RepairStarted(R) | SeenMatch | SeenBucketDiffers | SeenRecordedMissing | SeenRecordedExtra | SeenAbsent |
|---|---|---|---|---|---|---|---|---|---|
| none | `owed(N)` | = | = | = | = | `dropped` / RR | `dropped` / RN | `removed?` / RN | `owed`, absent / MA |
| `owed` | `owed(N)` | `published(M)` | = | = | `published` | = / RR | `dropped` / RN | `removed?` / RN | `owed`, absent / MA |
| `published` | `owed(N)` | = | = | = | = | `dropped` / RR | `dropped` / RN | `removed?` / RN | `owed`, absent / MA |
| `dropped` | `repair-pending(N)` | `repaired(M)` | = | `repair-pending(R)` | `repaired` | = / RR | = / RN | `removed?` / RN | `owed`, absent / MA |
| `repair-pending` | `repair-pending(N)` | `repaired(M)` | = | `repair-pending(R)` | `repaired` | = / RR | = / RN | `removed?` / RN | `owed`, absent / MA |
| `repaired` | `owed(N)` | = | = | = | = | `dropped` / RR | `dropped` / RN | `removed?` / RN | `owed`, absent / MA |
| `removed?` | `removed?(N)` | `removed(M)` | = | `removed?(R)` | `removed` | = / RR | = / RN | = / RN | `owed`, absent / MA |
| `removed` | `owed(N)` | = | = | = | = | `dropped` / RR | `dropped` / RN | `removed?` / RN | `owed`, absent / MA |

Rules the matrix follows: `psRecorded` and `psPublished` always carry the table's set (a writer signs nothing else). `Published(M)` moves a state only when M is at least the state's revision. The detection time is set on entering `dropped` or `removed?` from a state that has none, and is kept through `repair-pending`, `repaired` and any `Recorded`. `SeenRecordedExtra` wins when an observation shows both extra and missing entries; the one republish carries the table's exact set and both lists are kept. `SeenAbsent` with an empty wanted set leaves the state unchanged with `MA` (today's behaviour). `SeenMatch` is what settles a state whose publication landed while its state write did not.

- [ ] **Step 1: Write the failing tests.**
  - `TestNextProcessSizePublicationIsTotal`: an expected-matrix literal with all 72 cells; the test walks every state and every event kind and compares state, revision, detection time and actions. It fails on a missing cell.
  - `TestProcessSizePublicationSequences`, each asserting every intermediate state and action:
    - an ordinary publish that fails, then the re-sign publishes it: Recorded, PublishFailed, SeenBucketDiffers (`owed` / RR), Published. Never `dropped`; no detection time.
    - a repair that loses its swap, then an ordinary PUT at N+1: SeenRecordedMissing, RepairStarted(N), PublishFailed, Recorded(N+1), Published(N+1): `repaired(N+1)` with the first detection time.
    - a bucket-only drop: SeenBucketDiffers (`dropped` / RR), RepairStarted(recorded revision), Published: `repaired` at the recorded revision. With PublishFailed instead: `repair-pending`, then SeenBucketDiffers again gives RR, then Published: `repaired`.
    - a publish that landed while the state write failed: `owed`, SeenMatch: `published`; `repair-pending`, SeenMatch: `repaired`.
    - a restored console database: SeenRecordedExtra, RepairStarted, Published: `removed` naming `sidekiq=12g`. A later drop from `removed`: SeenBucketDiffers gives `dropped`.
    - a failed first publication with no object: Recorded, PublishFailed, SeenAbsent: `owed`, absent, MA only; a later Recorded and Published end at `published`.
  - `TestCompareAndSetProcessSizePublication`: a write whose `was` no longer matches the stored state or revision returns `false` and changes nothing.
  - `TestFloorObligationIsDeploymentWide`: `ensureFloorObligationTx` inserts once; clearing every size, purging the app and reopening the store all leave the row; `ConfirmFloorObligation` is idempotent.
  - `TestProcessSizesFollowTheLifetime`, `TestProcessSizesDoNotSurviveAPurge`, `TestProcessSizesSurviveAnOlderWritersPurge` (the `apps` row deleted with plain SQL, create again: empty, and `SweepInteractive` removes the dead rows of both lifetime tables).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestNextProcessSizePublication|TestProcessSizePublicationSequences|TestCompareAndSet|TestFloorObligation|TestProcessSizes' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.** `forgetDeadLifetimesTx` deletes rows of the two lifetime tables whose lifetime no `apps` row names; it never touches `console_obligations`. The exported store methods are claim wrappers over raw functions.
- [ ] **Step 4: Run** `go test ./internal/console -run 'ProcessSize|FloorObligation|CompareAndSet|Interactive' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `console: process size table, publication states, floor obligation (#1743)`.

---

### Task 12: `ProcessSizesFloor`: boxes, publications and the permanent console floor (census: `internal/release`; Review D)

**Files:**
- Modify: `internal/release/layoutintent.go` (after `FleetSizesFloor`), `consolefloor.go` (`consoleFloorRefusal`, `consoleFloorExists`), `cmd/console` (log the capability at boot); `internal/console/appcopies.go`, `fleetbox.go` (`fleetBoxView`, `joinBeats`), `policysize.go` (`sizeBox`), `fleetsize.go` (`fleetBoxView.sizeBox`, `fleetSizesChannelBarrier`), `replicafloor.go` (`replicaFloorJudge`, `replicaPolicyBarrier`)
- Test: `internal/release/consolefloor_processsizes_test.go`, `internal/console/processfloor_test.go`

**Interfaces:**
- Consumes: `Store.ProcessSizeApps`, `FloorObligation`, `ConfirmFloorObligation` (Task 11); approved copy PZ-12, PZ-18, PZ-33.
- Produces:
  - `const ProcessSizesFloor = "v0.56.0"`
  - `const ConsoleProcessSizesCapability = "carlos-console-capability:process-sizes.v1"`, `const ConsoleProcessSizesFloorKey = "control/console-floors/process-sizes.json"`
  - `func PutConsoleProcessSizesFloor(ctx context.Context, s Store, now time.Time) error` (create-only; an existing key is success). **There is no delete function.**
  - `consoleFloorExists(ctx, s, key string)`; `consoleFloorRefusal` gains a second rule: the process-sizes key exists and the staged console build lacks the capability string (PZ-33)
  - `func (s *Server) ensureProcessSizesConsoleFloor(ctx context.Context) (confirmedNow bool, err error)`: reads the obligation; with none, or one already confirmed, it makes **no store call**; otherwise it puts the key and, on success, confirms the obligation and reports `true`. It never reads the current sizes.
  - `func atProcessSizesFloor(build string) bool`, `func (s *Server) processSizesConsoleAtFloor() bool`
  - `fleetBoxView.AtProcessSizesFloor, RollbackAtProcessSizesFloor, HostClaims, GVisor bool`; `sizeBox.atProcessFloor, hostClaims, gvisor bool`
  - `func (s *Server) fleetFloorChannelBarrier(ctx context.Context, boxes []sizeBox, floor string, refusal string) *doorRefusal` (`fleetSizesChannelBarrier`'s body with the floor as a parameter)
  - `func (s *Server) processSizeAppsInUse(ctx context.Context, fleets []registry.Fleet) ([]replicaInUse, error)`
  - `const consoleProcessSizesFloorRefusal` (PZ-18)

- [ ] **Step 1: Write the failing tests.**
  - `TestConsoleFloorProcessSizes`, through `admitConsoleFloor` and `CheckConsoleFloor`. Key absent: any console build is admitted. Key present: a build without the capability is `ErrConsoleFloor`; one that carries it is admitted. The listing errors: refused for this pass. A non-console program is never judged. The store-writers rule's tests pass unchanged.
  - `TestEnsureFloorFollowsTheObligation`: no obligation: no store call. Obligation, put fails: `false, err`, still unconfirmed. Obligation, put succeeds: `true`, confirmed. Called again: `false, nil` and **zero store calls** (no repeated PUT). An existing key (another console put it) counts as success. The current sizes are never read: with the table empty and an unconfirmed obligation, the put is still made.
  - `TestDowngradeBeforeAndAfterConfirmation`: with the obligation unconfirmed (the put has failed), `admitConsoleFloor` admits an older console build, because the key is absent; after `ensureProcessSizesConsoleFloor` succeeds the same build is `ErrConsoleFloor`, and stays so after every size is cleared and the app purged.
  - `TestConsoleFloorIsNeverDeleted`: the store fake fails any `Delete` under `control/console-floors/` (as `infra/modules/deployment-buckets/main.tf:259-264` does) and no call reaches it through set, clear, purge or a re-sign pass.
  - `TestProcessSizesBoxAtFloor`; `TestPromotionBelowProcessFloorRefusedWhileInUse`; `TestProcessFloorChannelBarrier` (a followed channel at `v0.51.0` refuses with PZ-12; an unreadable pointer is 503; `fleetSizesChannelBarrier`'s tests pass unchanged).
- [ ] **Step 2: Run** `go test ./internal/release -run 'TestConsoleFloorProcessSizes' -count=1 && go test ./internal/console -run 'TestEnsureFloor|TestDowngradeBeforeAndAfter|TestConsoleFloorIsNeverDeleted|TestProcessSizesBoxAtFloor|TestPromotionBelowProcessFloor|TestProcessFloorChannelBarrier' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.** `replicaFloorJudge` gains a third arm shaped like the fleet-sizes arm, and its early return also requires `atProcessSizesFloor(target)`. `replicaPolicyBarrier` hands `release.ProcessSizesFloor` to `fleetFloorChannelBarrier`.
- [ ] **Step 4: Run** `go test ./internal/release -run 'ConsoleFloor|Ladder|TestEveryRepointPassesTheConsoleFloor' -count=1 && go test ./internal/console -run 'ProcessFloor|ConsoleFloor|EnsureFloor|Downgrade|ProcessSizesBoxAtFloor|ReplicaFloor|FleetSizes|BoxView' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `floor: ProcessSizesFloor and the permanent console floor (#1743)`.

---

### Task 13: One requirement predicate, every destination, and the over-commit figure (Review D)

Before the door (round 3): the create doors of Task 14 need the worker-aware gate this task builds.

**Files:**
- Modify: `internal/console/fleetsize.go` (`appFleetSizeAnswer`, `appFleetSizeOf`, `recordedFleetSize`, `withAppPolicyPublished`, `appDestinationRefusal`, `appTargetRefusal`, `fleetSizesPolicyBarrier`, `copiesFleetSizesBarrier`, `appTargetFloorBarrier`, `fleetSizeWarnings`), `fleets.go:1118-1129` (the move's lock), `copiespublication.go:240-250` (the create's lock)
- Test: `internal/console/processsize_destination_test.go`; a case in the existing `replicaCandidates` tests

**Interfaces:**
- Consumes: Task 12 box facts and barrier; `Store.AppProcessSizes` (tests write table rows with `setAppProcessSizeTx`); approved PZ-17, PZ-19.
- Produces:
  - `appFleetSizeAnswer.workers map[string]cgroup.Size` (per worker, the largest of the table's, the bucket policy's and the recorded row's value) and `func (a appFleetSizeAnswer) required() bool` (`a.ok || len(a.workers) > 0`)
  - `func (s *Server) appFleetRequirement(ctx context.Context, acct *Account, app string) (appFleetSizeAnswer, *doorRefusal)`
  - every `sized`/`ok` test that decides an early return, a `lockFleetSizes` or a barrier uses `required()`: `fleets.go:1124-1127`, `copiespublication.go:246-250`, `appTargetRefusal`, `appDestinationRefusal`, `withAppPolicyPublished`, the three barrier helpers. Each already holds the app's name lock before the fleet lock; none is reordered.
  - `const processSizeMoveMsg` (PZ-19), `const processSizeWarnMsg` (PZ-17)
  - `appDestinationRefusal`, for an app with any worker need, refuses: a platform box (PZ-19); a console or box below `ProcessSizesFloor` (PZ-12); a box under claims or gVisor (PZ-19); a box where some worker's size alone fails `sizeFits` (PZ-19 naming it).

- [ ] **Step 1: Write the failing tests.**
  - `TestWorkerOnlyAppMoveIsGated`: web `standard`, `sidekiq=12g`; the real move handler to a fleet whose box has 8 GiB answers PZ-19, and the lock probe shows the fleet lock was taken after the name lock. `TestWorkerOnlyAppCreateIsGated`: the same through the copies publication path.
  - `TestWorkerOnlyMoveAndPromotionNeverBothPass`: with `replicaFloorHooks` parking the move between its barrier and its write, a publication of `v0.51.0` to the fleet's channel waits; once released exactly one succeeded. Both orders.
  - `TestMoveRefusedOntoABoxTooSmallForTheWorker`; `TestReplicaReplacementSkipsABoxTooSmallForTheWorker`.
  - `TestJoiningBoxWithLabelledRecords`: a box joins below the floor, under claims, on gVisor or too small; the app's records are labelled to other boxes: the new box is in `DestRefused` at relabel, drain and replica placement, and no record's label or assignment names it.
  - `TestDestinationUsesTheLargestOfWantedPublishedRecorded`; `TestDestinationRefusalNamesTheWorker` (Review Focus 3); `TestAppWithNoRequirementPassesAsBefore`.
  - `TestOverCommitFigures`: `fleetSizeWarnings` for one 32 GiB box (`TotalMiB` 32768, budget 28672), committed 0, one copy. Web `12g` and `sidekiq=12g`: one line with `36864` and `28672`. `sidekiq=8g`: `32768`. Web `4g`, `sidekiq=4g` (12288): none. With no process size it returns today's strings (golden).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestWorkerOnly|TestMoveRefusedOnto|TestReplicaReplacementSkips|TestJoiningBox|TestDestination|TestAppWithNoRequirement|TestOverCommitFigures' -count=1`. Expected: FAIL (nil refusal for the worker-only move).
- [ ] **Step 3: Implement.** In `fleetSizeWarnings`, for a record on the box whose `next.ProcessSizes` is not empty, the projected figure adds web's size twice (one overlap) and each worker size once and the line uses `processSizeWarnMsg`; otherwise unchanged. The barrier helpers ask `fleetFloorChannelBarrier` at `ProcessSizesFloor` when the answer has workers, and at `FleetSizesFloor` as today when it has only a web fleet size.
- [ ] **Step 4: Run** `go test ./internal/console -run 'Destination|ReplicaCandidates|FleetSize|OverCommit|WorkerOnly|TestMoveRefused|TestJoiningBox|Copies' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `console: one fleet requirement, checked at every destination (#1743)`.

---

### Task 14: The process-size door and the create doors (Review D)

**Files:**
- Create: `internal/console/apiprocesssize.go`
- Modify: `internal/console/routedecls.go` (beside the policy routes), `apipolicy.go` (`policyReply`, `handleAPIPolicyGet`, `handleAPIPolicyPut`, `writePolicy`), `processsizes_store.go`, `fleetcreate.go` (`fleetCreateLabel`, `:92-158`); the create doors: `apiinstances.go` (the instance create, `:2540-2580`), the seed and import doors (through `createRecordMarked`, `hostsused.go:684-708`), `lifetimes_create.go:91`; `parity/parity.tsv` (row `op-instance-policy`)
- Test: `internal/console/apiprocesssize_test.go`, `internal/console/processsize_create_test.go`

**Interfaces:**
- Consumes: Tasks 11 to 13; `policyAccountApp`, `lockApp`, `policyLock`, `lockFleetSizes`, `policyStillTheApp`, `policyWriter`, `policyBaseFor`, `policyAttempt`, `appMutation`, `publishPolicy`, `SyncedAppPolicyContext`, the store's audit insert (what `auditRequired` writes, `apipolicy.go:1180`), `sizeBoxes`, `sizeFits`, `fleetSizeRoomMsg`, `sizeUnreadMsg`, `replicaSelected`, `fleetCreateApplies`, `appDestinationRefusal`, `fleetSizeWarnings`.
- Produces:
  - route `PUT /api/cli/apps/{account}/{app}/policy/process-size`, `Kind: kindCLI`, handler `(*Server).handleAPIProcessSizePut`; body `{"type":"sidekiq","size":"12g"}`, `"size":""` clears. An older console answers 404.
  - `policyReply` gains `WantedProcessSizes map[string]string` (`wanted_process_sizes,omitempty`), `UndeclaredProcessSizes []string` (`undeclared_process_sizes,omitempty`), `ProcessSizePublication *processSizePublicationView` (`process_size_publication,omitempty`), `FirstProcessSize bool` (`first_process_size,omitempty`: this call confirmed the deployment's floor obligation)
  - `type policyAuditEvent struct{ … }` (the fields `auditRequired` persists) and `func insertAuditTx(ctx context.Context, tx *sql.Tx, ev policyAuditEvent) error`
  - `func (s *Store) RecordPolicyWithProcessSize(ctx context.Context, accountID int64, app string, rev uint64, wire []byte, lifetime, process, size, by string, pub psPublication, audit policyAuditEvent, now time.Time) error`: **one SQL transaction** holding the wanted row, the recorded revision (as `RecordAppPolicyContext` writes it), the publication state, the audit row and, when setting, `ensureFloorObligationTx`
  - `func (s *Store) RecordPolicyAndPublication(ctx context.Context, accountID int64, app string, rev uint64, wire []byte, lifetime string, pub psPublication, audit *policyAuditEvent) error` (the same without a table change; `writePolicy` uses it for an app whose table or publication row is not empty, and Task 15's repair uses it with its audit)
  - `func (s *Server) confirmPublished(ctx context.Context, acct *Account, app, lifetime string, rev uint64, newETag string, pubErr error) psPublication`: the one definition of published. It marks the row synced (`SyncedAppPolicyContext`) and only then applies `psPublished`; any failure of the publish or the mark applies `psPublishFailed`. It writes the state with `CompareAndSetProcessSizePublication`, re-reading and re-applying its event on a lost swap. The door, `writePolicy` and the re-sign all call it.
  - `func processCapable(rec provision.Record) bool` (false for a `static` record)
  - `func (s *Server) processSizeRefusal(ctx context.Context, acct *Account, app, typ string, size cgroup.Size, recs []provision.Record, boxes []sizeBox, complete, fleetOnly bool) *doorRefusal`
  - `fleetCreateLabel` split into its applicability test and `fleetCreateLabelIn(…, boxes []fleetBoxView)`, its body unchanged: it marks the box labelled, stamps `FleetBoxAt`, and runs the `movable`, sidecar and label-floor checks
  - `func (s *Server) sizedCreate(ctx context.Context, acct *Account, app string, rec *provision.Record, door string) *doorRefusal`, called by each create door on the final record it will persist, under the app lock it already holds:
    - no process size for the app, or a `static` record: nil at once, nothing read beyond the table;
    - door `seed` or `import`: refused with PZ-41 (those records are left unlabelled on purpose and labelled later, `apiinstances.go:2540-2549`);
    - a record already labelled or assigned: nil;
    - a fleet with exactly one active box: `appDestinationRefusal` for that box, then `fleetCreateLabelIn` with a view of that one box;
    - otherwise PZ-32.
  - every policy write sets `next.ProcessSizes` from the table (plus, in this door, the change in hand) before signing.

- [ ] **Step 1: Write the failing tests.** `TestProcessSizeRefusals`, in the door's order, each asserting the status and the approved message:

  | Case | Status | Message |
  |---|---|---|
  | type `web`, `release` or `console` | 400 | PZ-09 |
  | type not a worker name | 400 | PZ-08 |
  | size not a size, or `10g` | 400 | PZ-15 |
  | size `xlarge` | 409 | PZ-10 |
  | a process-capable instance is not rootfs | 409 | PZ-05 |
  | an instance on a platform box | 409 | PZ-06 |
  | a process-capable record with no label and no copy assignment (a `static` record beside it is ignored) | 409 | PZ-32 |
  | box read incomplete or no active box | 503 | `sizeUnreadMsg` |
  | console or a box below the floor; a followed channel below it | 409 | PZ-12 |
  | a box under host claims, or gVisor | 409 | PZ-07 naming the box |
  | type declared by no serving release | 409 | PZ-08 listing the declared workers |
  | size does not fit the smallest box | 409 | `fleetSizeRoomMsg` |

  - `TestProcessSizeDoorAndPolicyPutDoNotDeadlock`: the two real handlers on one app (`--size 12g` and `--process sidekiq --size 12g`). A seam parks the first after its policy lock; the second has not signalled `entered`; release: both complete. Each handler first. Then park the door after the fleet lock: another app's fleet-size PUT waits on the fleet lock only.
  - `TestCreateRacingTheDoor` (Fable P2-2): a create holding the app lock is parked after `sizedCreate` read "no size"; the door has not passed `lockApp`; release: the door's records check sees the new unlabelled record and answers PZ-32. The other order: the door commits first; the create then labels or refuses.
  - `TestProcessSizeSetIsOneTransaction`: success leaves the table row, the recorded revision (old plus one), state `published`, exactly one audit row, the obligation row, the published policy and the floor key; the reply's warnings are `fleetSizeWarnings`' lines.
  - `TestProcessSizeSignFailureLeavesNothing` and `TestProcessSizeRecordFailureLeavesNothing` (Astra P2): signing or the transaction fails: an error reply; no table row; the recorded revision unchanged; no publication row; **no audit row**; no obligation row; no floor key; a re-sign pass then publishes a policy without the entry.
  - `TestProcessSizePublishFailureIsOwed`: the publish fails after the commit with a verified object in the bucket: state `owed`; one re-sign pass publishes it; `published`; the GET never showed `dropped`. `TestSyncMarkFailureIsNotPublished`: the publish succeeds and `SyncedAppPolicyContext` fails: state `owed`; the next pass's `psSeenMatch` gives `published`.
  - `TestFirstPublicationFailsWithNoObject`: no bucket object: `owed` with `absent`; the re-sign creates nothing; the GET shows PZ-36; running the door again publishes. Purging the app removes its rows.
  - `TestFirstSetWaitsForTheFloor` (Astra P1-1): the floor put fails after the commit: the reply is 503 with PZ-40, the setting is committed and the obligation unconfirmed. The same command again: no new revision, no second audit row; the put succeeds: 200 with `first_process_size: true`. A third call: 200, not first.
  - `TestFailedPutThenClearThenRestart`: the put fails; the size is cleared (the reply is again PZ-40 while the put fails; the table is empty), and in a second variant the app is purged; a new `Server` is opened on the same database; its first re-sign pass, with no candidates and no lease, puts the key and confirms the obligation; the next pass makes no store PUT.
  - `TestProcessSizeClearWorksForAnUndeclaredType`; `TestProcessSizeDeclaredByAnyServingRelease` (Review Focus 5); `TestProcessSizeUndeclaredListed`; `TestEgressWriteKeepsProcessSizes`; `TestProcessSizeDoorIsOperatorOnly`.
  - `TestSizedCreateOnASingleBoxFleet`, for the instance create and for `lifetimes_create.go`: with `sidekiq=12g` and one active 32 GiB box the persisted record carries the box's label; `TestSizedCreateMarksTheBox`: the box is marked labelled and `FleetBoxAt` is stamped, as an ordinary labelled create does; with web `standard` and the one box at 8 GiB (it fails Task 13's worker gate) the create is refused with PZ-19; a sidecar or a box below the label floor is refused as `fleetCreateLabel` refuses it today.
  - `TestSizedSeedAndImportRefused`: the seed door and the import door answer PZ-41 for a sized app, on one box and on several, and behave as today for an unsized app.
  - `TestSizedCreateOnALargerFleet` (labelled as today; a record that would persist unlabelled and unassigned is PZ-32); `TestStaticCreateIsUnaffected`; `TestUnsizedCreateIsByteIdentical` (per door: the persisted record equals today's).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestProcessSize|TestCreateRacing|TestSyncMarkFailure|TestFirstPublication|TestFirstSetWaits|TestFailedPutThenClear|TestSizedCreate|TestSizedSeedAndImport|TestStaticCreate|TestUnsizedCreate' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement the door in this order:**
  1. the account and app gate (`policyAccountApp`);
  2. `lockApp` (the order of `fleets.go:1108`), then the app's policy lock (`apipolicy.go:516`), then `lockFleetSizes` (`:550`); all three are held until the reply;
  3. `policyStillTheApp`;
  4. the writer holding (`policyWriter`) and the base (`policyBaseFor`: the recorded policy, the ETag, the next revision), as `handleAPIPolicyPut` takes them;
  5. if the table already holds exactly what is asked, skip to step 10 (the idempotent retry: no revision, no audit);
  6. the refusals;
  7. inside `appMutation`: the next policy in memory, then `policyAttempt` and the signature;
  8. `RecordPolicyWithProcessSize`: the wanted row, the revision, the state from `psRecorded`, the audit row and the obligation, in one transaction;
  9. `policyAttempt`, `publishPolicy`, then `confirmPublished`;
  10. `ensureProcessSizesConsoleFloor`. While the obligation is unconfirmed after it, the reply is 503 with PZ-40. When this call confirmed it, `FirstProcessSize` is true.

  Nothing durable is written before step 8 commits, and step 8 writes everything or nothing. Step 10 runs for a set and for a clear. Each create door calls `sizedCreate` before its write.
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestParity|TestEgressWriteKeeps|APIPolicy|Create|FleetCreate'`, then `make parity-doc`. Expected: PASS.
- [ ] **Step 5: Commit** `console: the process-size door and sized creates (#1743)`.

---

### Task 15: Re-assert on re-sign, through the transition matrix (Reviews C and D)

**Files:**
- Modify: `internal/console/apipolicy.go` (`resignAppPolicies` `:790-830`, `resignAppPolicyLocked` `:961-1046`, `handleAPIPolicyGet` `:418`), `apistatuslayout.go` (publication states in the status reply)
- Test: `internal/console/processsize_resign_test.go`

**Interfaces:**
- Consumes: Task 11 (the matrix, the store, the view); Task 14 (`confirmPublished`, `RecordPolicyAndPublication`); `readPolicyBase`'s result (`r.bucket`, nil when the object is absent or does not verify; `r.row`; `r.etag`); `policyBaseFor`'s next revision; `policyAttempt`; `publishPolicy`; `ensureProcessSizesConsoleFloor`; approved PZ-28, PZ-38.
- Produces:
  - `func processSizeObservation(wanted map[string]string, recorded, bucket *apppolicy.Policy, objectPresent bool, now time.Time) psEvent` (one of the five `psSeen…` kinds, by the precedence absent, extra, recorded-missing, bucket-differs, match; nil and empty maps are equal)
  - test seam `s.psBeforePersist func()` (called by the GET between computing and writing its state)
  - the status layout reply gains `ProcessSizePublications []processSizePublicationRow` (account, app and the view; JSON `process_size_publications,omitempty`), one per app whose view is not nil.

- [ ] **Step 1: Write the failing tests** (each drives the real re-sign, door and GET against a store fake and asserts the persisted state after every step):
  - `TestResignEnsuresTheFloorFirst`: `resignAppPolicies` calls `ensureProcessSizesConsoleFloor` before its lease check and its candidate listing (`apipolicy.go:800-806`): with no lease and no candidates an unconfirmed obligation is still confirmed; once confirmed, ten passes make zero store PUTs.
  - `TestResignRepublishesDroppedProcessSizes`: an older console recorded and published a policy without the field; the table holds `sidekiq=12g`. One pass: the bucket carries the set at the old revision plus one, one audit row (PZ-28), state `repaired`.
  - `TestResignRepairsABucketOnlyDrop` (Astra P1-2): recorded carries the set, the bucket does not, state `published`. One pass: `psRepairStarted` at the recorded revision is persisted before the publish; the recorded revision is published; state `repaired` at it with the detection time; no new audit row.
  - `TestBucketOnlyRepairLosesItsSwap`: the same with `release.ErrCASConflict`: `repair-pending` at the recorded revision; the second pass ends `repaired` with the first detection time.
  - `TestOwedPublicationIsNotADrop`; `TestMatchingObservationSettlesAnOpenState` (the publish landed, the state write failed: the next pass ends `published`, or `repaired` from `repair-pending`).
  - `TestLostCompareAndSwapThenAnOrdinaryPut`: a repair records N and loses its swap: `repair-pending(N)`. An egress PUT records and publishes N+1: `repaired(N+1)` with the original detection time. One repair audit row in total.
  - `TestRepairRecordFailureLeavesNoAudit` (Astra P2): `RecordPolicyAndPublication` fails during a `psRepublishNext`: no audit row, the recorded revision unchanged, the state still `dropped`.
  - `TestRestoredConsoleDatabaseRecordsRemovals`: the table is empty and no publication row exists; the bucket holds revision N with `sidekiq=12g`, which `readPolicyBase` adopts (`apipolicy.go:288-294`). One pass: N+1 is published without the entry; one audit row naming `sidekiq 12g` (PZ-38); state `removed` naming it; the GET and the status reply carry it.
  - `TestGetDoesNotOverwriteAConfirmedRepair` (Astra P1-3): a real `handleAPIPolicyGet` observes a mismatch at N and is parked in `psBeforePersist`; a re-sign pass repairs and confirms at N+1; the GET is released: its compare-and-set loses, the stored state is `repaired(N+1)`, and the GET's reply shows `repaired`. `TestGetDoesNotTurnPublishedIntoOwed`: a GET that read the bucket before a door's publish is parked; the door ends `published`; the released GET changes nothing.
  - `TestResignWithMatchingSetsKeepsTheRevision`; `TestResignOfAnAppWithNoProcessSizesIsUntouched` (no store call beyond today's); `TestReadDetectsADrop` (a GET in `published` stores `dropped` and writes no policy); `TestRecreatedAppDoesNotInheritSizes`; `TestRenamedAppKeepsItsSizes` (the store's rename); `TestOlderWriterLeaseDefersRepair`.
  - `TestStatusReportsEachPublicationState`: the status layout reply carries the app's view in `owed`, `dropped`, `repair-pending`, `repaired` and `removed`, and nothing for `published`.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestResign|TestBucketOnlyRepair|TestOwedPublication|TestMatchingObservation|TestLostCompareAndSwap|TestRepairRecordFailure|TestRestoredConsoleDatabase|TestGetDoesNot|TestReadDetects|TestRecreatedApp|TestRenamedApp|TestOlderWriterLease|TestStatusReportsEachPublicationState' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `resignAppPolicies` begins with `ensureProcessSizesConsoleFloor`, before any early return.
  - `resignAppPolicyLocked`, for an app whose table, publication row or recorded policy carries any process size: read the state; build `processSizeObservation`; apply it through `nextProcessSizePublication`; persist with the compare-and-set. Then, for the action:
    - `psMarkAbsent`: today's absent branch (`:970-980`), unchanged;
    - `psRepublishRecorded`: when the state is `dropped` or `removed?`, first apply and persist `psRepairStarted(row.Revision)`; then today's same-revision path; then `confirmPublished`;
    - `psRepublishNext`: set the policy's set to the table's, take the next revision, sign; `RecordPolicyAndPublication` with the audit row and the state from `psRepairStarted(next)` (or `psRecorded(next)` from a state the matrix sends that way); publish; `confirmPublished`.
  - `handleAPIPolicyGet` builds the same observation from what it read, computes the next state, calls `psBeforePersist`, and writes with `CompareAndSetProcessSizePublication` against the state it read. On a lost swap it re-reads the stored state and replies with that; it never retries its own stale observation. It ignores actions.
  - No code outside `nextProcessSizePublication` decides a state, and no code outside `confirmPublished` applies `psPublished`.
- [ ] **Step 4: Run** `go test ./internal/console -run 'Resign|ProcessSize|APIPolicy|StatusLayout|GetDoesNot' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `console: re-assert process sizes through the publication states (#1743)`.
- [ ] **Step 6: Reviews C and D** (Astra). C: Tasks 7 and 15 (what is signed, converged and republished). D: Tasks 11 to 15, with the round 3 table's rows for each.

---

### Task 16: The CLI, its outputs and the docs (census: root files)

**Files:**
- Modify: `apps_swap.go` (`runAppsSet`), `apps_policy.go` (`apiAppPolicy`, `appsShowRun`, new `appsSetProcessSizeRun`), `status_instances.go`, `instances_cli.go` (`printInstancesList`), `instances_rootfs.go`, `commands.go`, `parity/cli.tsv`; `docs/site/cli.md` (`### carlos apps`, `### carlos instances`, `### carlos status`), `docs/site/rootfs.md` (`## Memory and CPU`), `docs/site/rails.md` (after the worker section); `internal/console/apistatuslayout.go` (the row's size cell), the console's instances list handler
- Create: `approved_process_sizes_copy_test.go` (on `approved_edge_rules_copy_test.go`'s pattern)
- Test: `apps_process_size_test.go`, `instances_cli_process_sizes_test.go`, `status_instances_test.go`, `internal/console/apistatuslayout_processsizes_test.go`

**Interfaces:**
- Consumes: the door (Task 14), the reply fields (Tasks 14, 15), the heartbeat cell (Task 9), the approved copy (Task 10).
- Produces: `carlos apps set <app> --process <type> --size <size>`; `func (s *apiSession) setProcessSize(ctx context.Context, a apiAcct, app, typ, size string) (apiAppPolicy, error)`; `apiInstanceRecord.ProcessSizes map[string]string` (`process_sizes,omitempty`) and `ProcessInForce string` (`process_in_force,omitempty`); the console adds ` <worker>:shared` to a layout row whose heartbeat cell has no entry for a wanted worker.

- [ ] **Step 1: Write the failing tests.**
  - `TestAppsSetProcessSize`: `apps set shop --process sidekiq --size 12g` sends `PUT …/policy/process-size` with `{"type":"sidekiq","size":"12g"}` and prints PZ-03, then any warnings; when the reply has `first_process_size`, PZ-37 follows; a 503 carrying PZ-40 prints it and exits non-zero; `--size ""` prints PZ-04; `--process` alone is PZ-13; with `--egress-allow`, `--copies` or `--swap` it is PZ-14; `--size 2g` is PZ-15; a 404 is PZ-16. Without `--process` the existing `apps_policy_test.go` cases pass unchanged.
  - `TestAppsShowProcessSizes`: PZ-20 after the size lines; PZ-21 on an undeclared entry; by publication state one of PZ-36, PZ-22, PZ-23, PZ-24, PZ-35 (the removal line names the entries); with no process size and no state the output equals the existing golden.
  - `TestLegacyHeartbeatShowsShared` (console): wanted `sidekiq=12g` and a heartbeat cell `12g`: the row's size is `12g sidekiq:shared`; a cell `12g sidekiq:12g` passes through; with no wanted size the cell is untouched.
  - `TestStatusLayoutShowsWorkerCells`; `TestStatusShowsEachPublicationState` (a line under the table for each of the five reported states, nothing otherwise).
  - `TestInstancesListProcessSizes`: `PROCESS-SIZES` (`sidekiq:12g`) and `PROCESS-IN-FORCE` (`sidekiq:12g`, `sidekiq:8g>12g` or `sidekiq:shared`) appear only when a listed record has process sizes; `-` for records without; `WORKERS` unchanged; otherwise today's golden.
  - `TestStatusInstancesIncludesWorkerSliceUse`.
  - `TestApprovedProcessSizesCopy`: every row of the copy record appears byte for byte in the file its row names, and no row holds an em dash.
- [ ] **Step 2: Run** `go test . -run 'TestAppsSetProcessSize|TestAppsShowProcessSizes|TestStatusLayoutShowsWorkerCells|TestStatusShowsEachPublicationState|TestInstancesListProcessSizes|TestStatusInstancesIncludesWorkerSliceUse|TestApprovedProcessSizesCopy' -count=1 && go test ./internal/console -run TestLegacyHeartbeatShowsShared -count=1`. Expected: FAIL (`flag provided but not defined: -process`).
- [ ] **Step 3: Implement.** `--process` is a flag of the existing `apps set` leaf (a value, so no new `clireg` node). Commands return errors.
- [ ] **Step 4: Document,** with the approved PZ-29 to PZ-31 and PZ-39:
  - `cli.md`: the `--process` and `--size` pair and its example, the clear form, when it takes effect, the refusals, that instances must be labelled first (`carlos instances label`), that a sized app's instances cannot be created from a seed or an import, the `apps show` lines and each publication state, the worker cells under `carlos status`, the two columns under `carlos instances`.
  - `cli.md` and `rootfs.md`: **setting the first process size is permanent for the deployment: no console older than the floor release can run on it again.** If the command answers that the floor is not confirmed, run it again.
  - `cli.md`: while an older console holds the policy writer lease, a drop is detected only when someone reads the policy, and repaired once a newer console holds the lease.
  - The console restore note (PZ-39).
  - `rootfs.md`, `rails.md`: the approved paragraphs.
- [ ] **Step 5: Run** the Step 2 commands plus `go test . -run 'TestParity' -count=1 && go test ./internal/docsite -count=1 && make parity-doc`. Expected: PASS.
- [ ] **Step 6: Commit** `cli: apps set --process --size, its outputs and docs (#1743)`.

---

### Task 17: The census proposal, the full gate and the whole-branch review

**Files:**
- Create: `docs/superpowers/notes/census-claims-process-formation-1743.tsv`
- Written by the tool: `internal/provision/testdata/plan14-root-reads-process-formation-1743.tsv`, a new line in `internal/provision/testdata/plan14-root-reads-chain.tsv`, `docs/superpowers/notes/census-proposal-process-formation-1743.md`

- [ ] **Step 1:** `make census-card` (prints the changed units; writes nothing).
- [ ] **Step 2: Write the CLAIMS file,** one line per changed unit: `<file>:<unit><TAB><what changed, and which read was added if any>`. State the new root reads plainly: the listing of `carlos.slice/carlos-instances.slice` in `HostSlices` (names accepted only through `ParseWorkerSliceName`); `cgroup.events` and `memory.max` under a worker slice; the two `stat` calls of `workerSliceResidue`; the `worker_memory_max` query value (judged by the size table and the fleet gate before any write); the registry's `process_sizes` column (`@fields`); the one-key listing of `ConsoleProcessSizesFloorKey` (existence only; any region host can create it, which can only refuse a console build; the bucket policy lets no one delete it).
- [ ] **Step 3: Propose first:** `make census-propose NAME=process-formation-1743 CLAIMS=docs/superpowers/notes/census-claims-process-formation-1743.tsv`.
- [ ] **Step 4: Stage the real files:** the overlay and the chain under `internal/provision/testdata`, the card and the claims. `git status --short internal/provision/testdata` shows nothing unstaged. If gitleaks reports digest findings in the overlay, add its exact path to `scripts/gitleaks-gate/notscanned.go`.
- [ ] **Step 5: Run the full gate on that tree,** each command on its own: `go build ./...`; `go test ./internal/provision -count=1` (the first unrestricted run of this package on the branch: the census is green from here); `make test`; `make tofu-test`; `make staticcheck`; `make code-health`; `GOOS=darwin go build ./...`; `GOOS=windows go build ./...`; `GOOS=linux GOARCH=arm64 go build ./...`. Expected: every one passes.
- [ ] **Step 6: Commit** `census: process-formation-1743 overlay, chain and card (#1743)`. Push to amadan, describe the branch, and read `amadan ci status carlos/platform -branch process-formation-1743` (exit 0). Note the full 40-character tip.
- [ ] **Step 7: Astra census review** against that tip; the verdict goes on #280 with the reviewer and the tip. A later commit that touches a file in scope repeats Steps 3 to 7.
- [ ] **Step 8: Whole-branch review:** Fable and Astra, one round each, with the review history. Each brief asks for the "Round 3 disposition" table to be checked row by row against the named tests. Stop at the first round with no P1.

---

### Task 18: Dev-fleet drill (needs Paul's go for the scope)

Not code. Ask Paul for the scoped approval first (dev fleet, which boxes, how long), **and say in the request that the drill sets the permanent console floor on the dev deployment: a dev console rollback can then never pick a build before `v0.56.0`**. Post the result on #1743 and PRO-6930.

- [ ] **Step 1:** on an **awake** dev app at the branch's build, with every instance labelled, `carlos apps set shop --process sidekiq --size 4g` with web at `4g`: the first-use line prints. Restart the worker without sleeping the copy; `carlos status --layout` shows `4g sidekiq:4g`.
- [ ] **Step 2:** the worker allocates past 4 GiB: it is OOM-killed and restarts while web keeps answering.
- [ ] **Step 3:** the worker reaches the allowed address and nothing else.
- [ ] **Step 4:** a deploy keeps both; an HA release and a replica retirement wait for the worker slice.
- [ ] **Step 5:** `--size ""`, restart the worker: the plain cell returns, and after a minute the box shows no runtime drop-in and no cgroup for the worker slice.
- [ ] **Step 6:** promote a console build from before this branch on the dev console: refused (PZ-33), and still refused after the size is cleared.
- [ ] **Step 7:** hand off the switch-on: the first user labels its instances (`carlos instances label`), sets the size on staging, deploys, checks `status --layout`, retires its second app; then production.

---

## Self-Review

**1. Spec coverage** (rev 10). §5 ruling 7: Tasks 1, 11, 12. §6.1 setting, refusals, sized creates, warning, destinations, lock order: Tasks 13, 14, 16. §6.2 table, one transaction with its audit, publication states, compare-and-set, field, column, awake copies: Tasks 7, 8, 11, 14, 15. §6.3: Tasks 1, 2, 8. §6.4: Tasks 2, 4. §6.5 `HostSlices`, the guard, locks, every table row: Tasks 1, 3, 5, 6, 9. §6.6: Tasks 4, 5. §6.7: Tasks 9, 15, 16. §6.8 floor, the first-use obligation and the permanent console floor: Tasks 8, 11, 12, 14, 15. §7: Task 17. §9 tests: each is named in a task.

**2. Step scan.** Every round 3 P1 and P2 has a row in the disposition table naming its test and its review. Seams are defined where first used: `copyLockFree` (Task 2), `afterIdleObserved` (Task 3), `Server.ControlDir` and `workerSliceResidue` (Task 5), the door's park seam (Task 14), `psBeforePersist` (Task 15).

**3. Type consistency.** `nextProcessSizePublication(psPublication, psEvent) (psPublication, []psAction)` has one signature in Tasks 11, 14 and 15; nothing else decides a state, and only `confirmPublished` (Task 14) applies `psPublished`. Every state write outside a record transaction is `CompareAndSetProcessSizePublication`. `ensureProcessSizesConsoleFloor` returns `(confirmedNow bool, err error)` in Tasks 12, 14 and 15 and reads the obligation, never the sizes; `PutConsoleProcessSizesFloor` returns `error`; no delete function exists. `RecordPolicyWithProcessSize` and `RecordPolicyAndPublication` carry the audit event in Tasks 14 and 15. `sizedCreate` replaces the earlier `sizedCreateLabel`. The guard has three scanned classes and one four-entry consumer list in Tasks 1, 2, 5, 6 and 9. `required()` (Task 13) is the only requirement predicate, and it exists before the create doors use the gate (Task 14).

**4. Review Focus.** Five lines, each with its test in the owning task (Tasks 6, 3, 13, 3, 14).

**5. Proportion.** The round 2 table is gone, the DDL and the scanner's key format are left to the implementer, and commit steps are one line. The transition matrix, the guard's tables, the refusal order and the door's step order stay: rulings 7.2 and 7.3 ask for them in one place, and round 3's findings were all in cells those tables now fill.

## Open points for Paul

1. **A fourth plan round, or Reviews A to D instead.** Every round 3 fix names its test and its review in the disposition table, so the per-task reviews can check them.
2. **Until the first set is confirmed, a box still admits an older console.** The set answers "not confirmed, run it again" rather than success, and the pass retries on its own, but nothing on a box can refuse a console build before the bucket key exists. Closing that window would mean writing the key before the setting commits, which ruling 7 rules out.
3. **Seed and import creates are refused for a sized app** (PZ-41). The first user's team would create the instance plain and restore into it. Say if that is not acceptable.
4. **The root runner.** Tasks 4 and 18 need its location and approval scope.
5. **The console restore runbook.** PZ-39 goes into `docs/site/cli.md`; if a runbook lives in a deployment repo, the line belongs there too.
6. **The dev drill makes the dev deployment's console floor permanent** (Task 18).
7. **`ProcessSizesFloor`** is `v0.56.0`, the release that first carries this branch.
