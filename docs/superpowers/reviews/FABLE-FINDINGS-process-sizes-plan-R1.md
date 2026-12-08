**Verdict up front: NOT READY.** One P1 (a changed process size never reaches a copy that stays awake) and eight P2s. I ran no tests and edited nothing; everything below is from reading the code at 68af1da11.

## P1

**P1-1. Tasks 7, 8: a changed `process_sizes` column never reaches an awake copy.**
- **Problem:** Task 8 reads `rt.ProcessSize(name)` from the route `LaunchRootfsWorker` is handed. That route is the entry's wake-time snapshot, and nothing in the plan refreshes it.
- **Evidence:**
  - `internal/activator/rootfsworkers.go:779` passes `e.route` to every worker start.
  - `e.route` is written only at wake (`activator.go:2745`, `:2847`, `claimwake.go:374`, `replicaprobe.go:49`).
  - `size.go:150-158` and `:285-286` say "e.route is never written: see pendingSize"; web's size reaches a running entry only through `pendingSize`.
  - Task 7's converge calls `noteSizeChanged`, but `sizePass` compares only `Size`.
- **Failure:** set `--process sidekiq --size 12g` on a running app, then deploy by overlap swap, restart, change config or let the worker crash-restart. The worker starts uncapped and shows `shared` until the copy sleeps and wakes or the agent restarts. Clears, growth and shrink are stuck the same way. Task 18 step 1 fails on an awake dev app, while `TestWorkerRestartTakesTheNewSize` passes because it hands the backend the route directly.
- **Fix:** carry the column as `pendingSize` is carried (the size pass records the fresh row's `process_sizes`; the worker tick starts from a `sizedRouteLocked`-style copy), or read the row at worker start. Add a `Service`-level test: the column changes while awake, a handover follows, and the next start is sized.
- **Family:** desired state reaching a running entry.

## P2

**P2-1. Tasks 2, 5: revert on "every proven stop" can self-deadlock inside a capped start.**
- **Problem:** a capped start holds `LockCopy` by `defer` to the end of `startRootfs`. Its failure paths (`abandonUnit`, and `rootfsPlaced` → `endMisplaced` → `remove`) are proven stops of a worker unit, and `revertWorkerSlice` takes `LockCopy` again.
- **Evidence:** `lockSlice` is a plain `sync.Mutex` (`egress.go:816-829`). The plan does not say which function calls the revert.
- **Failure:** if the revert sits at the proof point, a failed or misplaced capped start hangs holding the copy's lock, and the single-threaded sweep then blocks on that host for every host. `TestCappedWorkerPlacementRefusedElsewhere` would hang once Task 5 lands.
- **Fix:** name the call sites (`stopRootfs` and the two leftover sweeps). A start's own failure paths either skip the revert (the next start rewrites or reverts) or call a variant that assumes the lock is held. Add a test that a misplaced capped start returns.
- **Family:** one lock per copy.

**P2-2. Tasks 3, 5, 9: a reverted worker slice is still "physically present".**
- **Problem:** a slice's cgroup outlives its units (`internal/host/metrics_nested.go:74-78`: "the slice keeps the charges of units that stopped"). So `HostSlices` keeps listing the worker slice after `systemctl revert`.
- **Failure:**
  - The next sweep's `Assert` over every present slice rewrites the allow, so the runtime drop-in is back within 30 seconds and Task 18 step 5 fails.
  - Every later uncapped start finds "residue" and reverts again, so the copy is never plain.
  - Task 9's cell table has no row for a present slice whose `memory.max` is `max`.
- **Fix:** either stop the empty worker slice after the revert, under the same locks, so its cgroup goes; or have `Assert`, the status cell and `SizeReadBack.Workers` skip a worker slice that is unpopulated and owes nothing. Add the test rows.
- **Family:** teardown and the byte-identical plain case.
- **Confidence:** I could not run systemd here; this rests on that code comment.

**P2-3. Task 14: a repair that loses its compare-and-swap is never confirmed.**
- **Problem:** Step 3 confirms only inside the "differ" branch. After a lost swap the recorded policy already matches the table, so the next pass takes today's path (`apipolicy.go:961-1046`) and never calls `ConfirmProcessSizeRepair`.
- **Failure:** the drop stays `pending` for good, and `TestRepairThatLosesItsCompareAndSwapStaysPending` ("the next pass confirms it") fails against the plan's own description.
- **Fix:** on the matching path, confirm a pending drop whose `repair_revision` equals the revision just published and synced.
- **Family:** drop report states.

**P2-4. Task 13, open point 3: unlabelled records are not covered by "judged as a destination".**
- **Problem:** `recordOnBox` (`fleetsize.go`, end of file) admits an unlabelled record on every box of its fleet, "as provisioning admits it". `DestRefused` only steers placement decisions.
- **Failure:** a joining box that is too small, below the floor, under claims or on gVisor could serve such a record with no gate, which is Astra P1-1 again.
- **Fix:** either the door refuses a process size unless every record of the app is labelled or assigned, or the plan states and tests why an unlabelled record cannot wake on a joining box.
- **Family:** destination admission.

**P2-5. Task 1: the guard's rule is ambiguous and misses one path.**
- **Problem:** "references `SliceName` … or `parentSlices` inside an `os.ReadDir` call" can be read as requiring the `ReadDir` for every name, which would catch almost nothing. It also cannot see `events(p.slice, p.unit)` (`activator/unitproc.go:433`), which reads a stored field.
- **Evidence:** the seed table omits files that have hits, so their disposition is left to the implementer: `internal/edgefence/edgefence.go`, `host/claimunit_template.go`, `host/rootgeneration_retired_linux.go:232`, `host/rootgeneration_services_linux.go:189`, `instancectl/demo_claim.go`, `gvisorprobe*.go`, `instanceexec/probe_hardening.go`, `managedboot/units.go`.
- **Fix:** state the rule as two independent triggers, add `unitProc.slice` reads, and give those files a disposition (the root-generation pair is termination).
- **Family:** enumeration completeness.

**P2-6. Task 10 consumes Task 11.**
- **Problem:** `processSizeAppsInUse` needs `Store.ProcessSizeApps` and the table, which Task 11 creates, so `TestPromotionBelowProcessFloorRefusedWhileInUse` cannot be written in Task 10. Separately, `replicaPolicyBarrier` "accepts `ProcessSizesFloor` as it accepts `FleetSizesFloor`" is not a design: `replicafloor.go:414-416` hands that case to a fleet-sizes-specific barrier.
- **Fix:** move the console half of Task 10 after Task 11, and say what the process-size barrier judges.
- **Family:** task interfaces.

**P2-7. Task 4: the fixtures it consumes do not give a rootfs web and worker.**
- **Evidence:** `ixrStageImage` returns a `StagedExe` (`interactive_rootrunner_linux_test.go:623`), and the rootfs witness installs only the rootfs cmd unit and the probe (`:108-109`).
- **Fix:** name the fixture work: the run and worker templates, an image whose manifest declares `sidekiq`, and a payload that can allocate past 4 GiB and dial an address.
- **Family:** evidence for Tasks 2 and 3.

**P2-8. Review gating (item 6).**
- **Problem:** Tasks 7 and 14 change the signed policy path with no own review. Task 7 touches `SetPolicy` and `policyColsFor`, which also write the egress column. Task 14 makes the re-sign change content and revision for the first time.
- **Fix:** rule 3 ("security gate") covers both, so give them one Astra review together. Fold Task 1 into the Tasks 2 to 5 review, since `HostSlices` is the base of every proof.
- **Family:** review sizing.

## P3

- **Task 2:** `TestCappedWorkerStartOrder` omits the read-back that precedes the write (`egress.go:257`).
- **Tasks 2, 3:** no test shows a capped start holding `LockCopy`. The lock test checks map keys, not the interleaving Astra P2-2 asked for.
- **Task 2:** `AssertWorkerStart` recording through `e.record(host, …)` would replace the host's report with the worker slice's alone.
- **Task 6:** summing `cgroup.HostProcs` per slice may count the flat exec cgroup once per slice; I did not read `hostProcs`, so check it.
- **Task 14:** `TestRenamedAppKeepsItsSizes` renames with bare SQL, but policy rows are keyed by name (`apppolicy_names.go:123`). Use the store's rename.
- **Task 14:** with an older and a newer console alternating the lease, each pass pair adds a revision and an audit row. Say whether that is acceptable.
- **Self-review:** `SetPolicy` has two callers (`reconcile.go:1181`, `remote_dispatch.go:394`), not one.
- **Proportion (item 7):** no section writes function bodies. Cut the 17 commit blocks and the draft copy table (it lives in the copy record), and key the allow-list by function, not line.

## Open points (item 5)

1. **`PROCESS-SIZES` column:** sound. `instances_cli.go:750-775` has no `SIZE` column. Say in the docs that it shows the wanted size, not the read-back.
2. **Console promotions:** sound as a deviation Paul must accept. The precedent guards platform publications only, and an older console cannot write the table.
3. **No join gate:** not sound as written; see P2-4.

## Item 1: the rev 6 findings

| Finding | Spec rev 7 | Plan |
|---|---|---|
| Astra P1-1 destination | resolved | partly (Task 13; P2-4) |
| Astra P1-2 lifetime | resolved | resolved (Tasks 11, 14) |
| Astra P2-1 drop evidence | resolved | partly (P2-3) |
| Astra P2-2 idle-debt lock | resolved | partly (Task 3; no interleaving test) |
| Astra P2-3 cleared setting | resolved | resolved (Tasks 1, 5, 6) |
| Astra P2-4 `instances list` | resolved | resolved, with open point 1 |
| Fable P2-1 over-commit | resolved (warning) | resolved (Task 13; figures check out) |
| Fable P2-2 unnamed slice | resolved | resolved (Task 3) |
| Fable P2-3 guard | resolved | partly (P2-5) |
| Fable P2-4 vacuous proof | resolved | resolved (Tasks 5, 6) |
| Fable P2-5 host lock | resolved | resolved (`LockCopy`), subject to P2-1 |
| Fable P2-6 teardown | resolved | partly (P2-1, P2-2) |
| Fable P2-7 absent parent | resolved | resolved (Tasks 1, 6) |

**NOT READY**
