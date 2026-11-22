# #892 S2 drift report: Plan 4 Task 4 against the current tree

Tree: worktree `stateless-scale-1` (origin/main + S1 rootfs env change), read 2026-11-22.
Sources: plan `docs/superpowers/plans/2026-11-01-stateless-replicas-4-deploy-and-drill.md`
(D7 l.33-40, D11 l.67-75, R6 l.93-98, R11 l.118-121, R12 l.122, R16 l.138-148,
R17 l.150-162, Task 4 l.270-290); spec `origin/design-stateless-replicas-scale:
docs/superpowers/specs/2026-11-11-stateless-replicas-production-scale-design.md` §4 S2 (l.150-172), §6 (l.253-263).

Headline: **nothing of Task 4 exists on main.** No grep hit for `FleetSize`,
`FleetMemoryBudget`, `fleetSizeRefusal`, `fleetOverlapFits`, `fleetSizeAllowed`,
`replicasize.go`, or any `4g/6g/8g/12g/...` size name (non-test or test). Every D7 anchor
still holds in substance; line numbers moved. Main *did* gain (Plan 4 Task 5 / drill 1)
a replica floor barrier, a copies-door size-fit check, and a `fleetView` with per-box
`TotalMiB` and floor flags, which S2 should reuse.

---

## 1. Size table and root validation

### Where sizes live
- `internal/cgroup/sizes.go:6-10` `type Size struct{Name string; Limit Limit; Shares Shares}`.
  `Shares` = `CPUWeight, CPUQuotaPercent, IOWeight` (`internal/cgroup/cgroup.go:136-140`).
- `internal/cgroup/sizes.go:17-22` `var Sizes` literal table, 4 rows:
  small 256 MiB (50/50/50), standard 512 MiB (100/100/100), large 1 GiB (w100, quota 200, io100),
  xlarge 2 GiB (w200, quota 400, io200). Comment l.12-16: rows must stay literals (init cycle).
- `SizeByName` `sizes.go:25` exact match; `SizeOf(l Limit)` `sizes.go:35` exact MemoryMax match;
  `SizeNames()` `sizes.go:46` (no non-test caller found outside cgroup).
- Derived: `TierDefault=standard`, `TierChildren=large` (`cgroup.go:106-109`, `mustSize` l.112);
  `SharesOf` `cgroup.go:143` (non-row -> standard shares).
- Tests pinning the table: `internal/cgroup/sizes_test.go:11 TestSizesTable`, `:67 TestSizesTableIsLiteral`;
  `internal/cgroup/cgroup_test.go:479` asserts row count; `internal/apppolicy/sizenames_test.go:14
  TestSizeNamesAreCgroupSizes` (keeps apppolicy's copy equal).
- **Duplicate list**: `internal/apppolicy/apppolicy.go:36` `sizeNames = {"small","standard","large","xlarge"}`
  (own copy to avoid an import cycle); `validSize` l.39; used by `Policy.Validate` l.94, l.102.

### SizedLimit (agent)
- `internal/activator/size.go:26-41` `SizedLimit(rt, fallback)`: demo -> small; empty `rt.Size` -> fallback;
  known name -> row; unknown name -> log once (l.37-38) and **fallback** (the build's tier). R6's
  "silent fallback" anchor `size.go:21` is now the doc comment at l.21; logic l.34-40.
- `EffectiveSize` `size.go:48-56` = `SizeOf(GenTier)`, standard if no row.
- Callers: `genbackend.go:326` (ExecBackend.GenTier), `backend_exec.go:614-622` (rootfs/default tiers),
  `host/claimunit_inputs.go:74`, `size.go:90`.

### What root accepts today
| Gate | file:line | Accepts |
|---|---|---|
| `ValidParentLimit` | `internal/cgroup/gen.go:65-77` | exactly one row, or the sum of any two rows (any pair, incl. same) |
| `/parent` handler | `internal/instancectl/gen.go:764-790` (check at :772) | `ValidParentLimit`; DemoBox forces small; gVisor adds `execsandbox.Physical` overhead (:780-786) |
| request `memory_max` tier (start/gen verbs) | `internal/instancectl/server.go:797-804` | `SizeOf` row only |
| strict prepare | `internal/cgroup/strict_linux.go:217` | `SizeOf` row only |
| `PrepareGen` | `internal/cgroup/strict_gen_linux.go:162` | `SizeOf` row only |
| strict `SetParentLimit` | `internal/cgroup/strict_gen_linux.go:216` | `ValidParentLimit` |
| claim tier | `internal/instancectl/claimunit.go:70-75` (`claimTier`) | `SizeOf` row |
| claim launch root | `internal/host/claimlaunch_root.go:163-166`, `claimroleassembly.go:122` | `SizeOf` row |
| live `/size` | `internal/instancectl/size.go:61-89` | `SizeByName`; CPU/IO only, never memory |

So today the largest single limit root accepts is xlarge (2 GiB) and the largest parent is 4 GiB.
**What refuses >xlarge: nothing size-specific — it is simply absent from `Sizes`.** Root has no
notion of fleet vs shared (no fleet reference in `internal/instancectl` outside demo files); the agent
knows via `CARLOS_FLEET` (`internal/host/agent.go:52`). Adding rows to `Sizes` therefore makes them
valid at every root gate on every box, shared included — Task 4's "named-table sum validator alone
must not authorize fleet limits on shared boxes" needs a new root-side input (the "verified
record/launch binding"); none exists today.

- `parseSizeShow` `instancectl/size.go:118-132` maps CPUQuota back via `cgroup.Sizes` and
  `cpuQuotaShown` (`instancectl/gen.go:353-363`): 1200% -> "12s" etc. new rows map without change.

### gVisor refusal at instancectl/gen.go:86
- Still there: `gen.go:85-90` `writeGenDropIn` returns `execsandbox.ErrRole` when
  `effectiveSandbox()==EffectiveGVisor`. **It refuses all generation drop-ins for gVisor, not
  fleet tiers specifically.** The gVisor slice path (`server.go:857-866 setTier`,
  `:884-895 sliceTierFor`) and `/parent` (gen.go:780-786) accept any `SizeOf`/`ValidParentLimit`
  value plus `GVisorOverhead`. So a fleet tier on a gVisor-family unit would *not* be refused by
  :86 once rows exist. D7's claim needs an explicit gVisor check if it is to hold. (Unsure whether
  gVisor ever runs on owned fleets; gVisor is ON only on a dev demo box per memory.)

## 2. Console size doors

### policysize.go (`internal/console/policysize.go`, 483 lines)
- Copy consts l.38-42: `sizeQuarterMsg` (IP3-01), `sizeNoTotalMsg`, `sizeUnreadMsg`.
- `sizeBox` l.49-55: `Box, Region, TotalMiB, fleet, report *status.Box`.
- `sizeBoxes` **l.96-187**: splits records into fleet-placed (`registry.FleetPlacement(r.Region)`)
  and platform; with no records uses `appFleet`. **`fleetOnly` is computed at l.112 but is a local
  — not returned** (D7's "now also reports fleetOnly" is not built). When fleetOnly, only placed
  fleets' active roster rows (l.128); otherwise platform boxes (`sizePlatformBoxes` l.192) **plus
  every active box of every fleet the account owns** (l.128). Spare boxes = every `active` roster
  row, assigned or not: loop **l.155-165** (D7 said 154-166). Total: edges `box_mem_total_mib`,
  then region-HA `headroom.mem_total_mib` (l.255-258), then fresh status report
  `Metrics.MemTotalBytes>>20` (l.176-184). Unknown = 0.
- `sizeCapacityCheck` l.311-318 -> `sizeRefusal` **l.322-343**: above standard: incomplete -> 503,
  any TotalMiB 0 -> 409; then for any size, **quarter rule at l.339**
  (`size.MemoryMax>>20 > smallest.TotalMiB/4`). D7's "index anchor :339" is exactly right.
- `sizeAboveStandard` l.345; `sizeCommitted` l.355-369 (reply info from `SizeCommittedMiB`, never a gate).
- `policySizeCheck` l.378-452: runs only on a size change (default_size change -> all records;
  override set/replaced -> that host's record). Resolves app fleet placement / manifest pool for empty
  apps. **No copies awareness, no floor check, no replicaFloorMu.**

### Doors that check sizes today
| Door | file:line | Check |
|---|---|---|
| Policy PUT (default_size, per-host override) | `internal/console/apipolicy.go:468` handler; name check `applyPolicyChange` l.1053-1068 (`SizeByName`); capacity `policySizeCheck` at **l.534** | quarter rule via sizeBoxes; system-roller only (`apiSystemRoller` l.469) |
| Copies door | `internal/console/appcopies.go:73` `handleAPICopies`; `copiesRefusal` l.173; size fit `copiesSizeRefusal` **l.416-464** called at l.332 | per live instance, `replicaCandidates` must give >= n eligible boxes (SR-4-C85); raising keeps serving box (SR-4-C91) |
| Placement | `internal/console/replicaplacement.go:171-187` `replicaCandidates`; **n==1 branch l.180-182**; **`sizeRefusal` per box at l.183** (was 147/151) | quarter rule on `fleetView` box `TotalMiB`, `complete=true` |
| Create | `internal/console/apiinstances.go:1584` `handleAPIInstanceCreate`; request struct (l.~1625-1690) has **no size field**; `copiesCreateCheck` (`copiespublication.go:227`, called at `apiinstances.go:2637`, `lifetimes_create.go:87`, `hostsused.go:703`) | **no size check at all** (confirms D7: new work). A new instance inherits the app's default size unchecked. |

- `replicaSizeName` `replicaplacement.go:164` (empty -> standard), shared by copies door and placement.
- `internal/replicas/placement.go` has no size logic (`Place` l.130 consumes `Candidate.Eligible`).
- Owned-fleet distinction: `registry.FleetPlacement` (`internal/registry/fleets.go:736`) gives
  fleet-placed; `ownsFleet` (`internal/console/plancaps.go:565-575`, fleet.Account == acct.Sqid)
  is used by the copies door (`appcopies.go:240-246`). sizeBoxes uses `f.Account != acct.Sqid`
  (l.128). No separate "managed" flag is consulted for sizing. Demo fleet excluded at
  `appcopies.go:232`.
- Box memory total: heartbeat `status.Box.Metrics.MemTotalBytes` (json `mem_total_bytes`,
  `internal/status/snapshot.go:684`; struct l.123); `fleetView` copies it into `fleetBoxView.TotalMiB`
  only when fresh (`internal/console/fleetbox.go:118-120`). Also `SizeCommittedMiB`
  (`snapshot.go:234/871`) and `MemAvailBytes`.

## 3. replicaPolicyBarrier (R11 / Task 5)
- Exists: `internal/console/replicafloor.go:349`
  `func (s *Server) replicaPolicyBarrier(ctx context.Context, acct *Account, app string) *doorRefusal`
  (not the plan's `(ctx, need)`). Reads the app's fleet placement, the channels its active roster
  boxes follow (`replicaFleetChannels`), and for each channel the router system pointer; below
  `StatelessReplicasFloor` -> 409 SR-4-C62 `copiesChannelBelow`; unreadable -> 503 `copiesUnread`.
  Does **not** itself check box heartbeats or the console build.
- Mutex: `replicaFloorMu` (`internal/console/server.go:1659-1665`); `lockReplicaFloor`
  `replicafloor.go:328-334`; publication side `replicaFloorPublish` l.307-324 and
  `replicaFloorJudge` l.95-126. Lock order fleetFloorMu -> replicaFloorMu -> regionalMu (l.39-41).
- **Only caller: the copies door**, `appcopies.go:126-141` (lock l.132, `copiesRefusal` l.134,
  barrier l.136, `copiesBaselineRefusal` l.139), and only for copies > 1. Policy PUT, create and
  placement do not call it. R11's "size override, default size, create with a size, placement for a
  fleet tier" doors are all unbuilt.
- Floor value: `release.StatelessReplicasFloor = "v0.35.0"` (`internal/release/layoutintent.go:429`);
  `atReplicaFloor` `appcopies.go:46-50`.
- Box/console floor check lives in `copiesRefusal` via `fleetView.replicasActive`
  (`appcopies.go:56-66`, used l.308): console build at floor, view complete, every box fresh,
  `AtReplicaFloor` and `RollbackAtReplicaFloor`.
- prev_release rule (R16): `fleetbox.go:121-122`:
  `RollbackAtReplicaFloor = PrevRelease == "none" || atReplicaFloor(PrevRelease) || ApplyFinished`
  (note: the `ApplyFinished` escape is an amendment beyond R16's text). Heartbeat field
  `prev_release` `snapshot.go:689`.
- Placement's own floor: `replicaViewReady` `replicaplacement.go:77-94` (n>1 -> atReplicaFloor on
  console and every box; n==1 -> `atStatelessRuntimeFloor`). In `replicaCandidates` the n==1 branch
  (l.180-182) uses only `atStatelessRuntimeFloor` — R6's "n==1 adds the floor when the size is a
  fleet tier" is unbuilt.
- R6 bullet 2 (publication judge refuses below-floor while any record/default uses a fleet tier):
  `replicaFloorJudge` only considers `replicaAppsInUse` (copies) — unbuilt.

## 4. Agent side: overlap memory
- `internal/activator/swap.go:597 swapOverlap`: admission under `a.admit` (l.~628-677; busy refusal
  `errSwapBusy` l.661 when members/raised/resizing); tiers captured l.689-708 (successor =
  `MaxLimit(succTier, incumbent.Tier)` when an operator size applies); **raise at l.725-737**
  (`e.ops.raised=true` l.726, `gb.RaiseGenParent` l.728 -> `genbackend.go:339-341`
  `ParentLimit(OverlapLimit(inc,succ))`); then `publishBeforeExec` and spawn.
- **No memory headroom check or reservation anywhere before the raise/spawn.** Nothing reads
  MemAvailable/PSI in the activator for admission. Wake concurrency is a count semaphore only
  (`internal/activator/wakeslots.go:31,47`, 4 slots).
- `internal/host/headroom.go:13-21 headroomFor` is the **region-HA edges-file publication** of spare
  capacity (MemTotalMiB/DiskTotalMiB, `capacityMiB` l.27, `parseMemAvailableMiB` l.38;
  `readHeadroom` in `headroom_linux.go:13`), published only with the region-HA capability. It is not
  a lock or reservation. `internal/host/memwatch.go` publishes MemAvailablePercent / PSI to
  CloudWatch (alerting only).
- So `fleetOverlapFits` and the "one local reservation lock shared with ordinary overlap starts" are
  entirely new.

## 5. Copy deck rows
Plan copy deck `docs/superpowers/plans/2026-11-01-stateless-replicas-copy.md` (header: "copy deck
(pending)"), verbatim:

- l.93: `| SR-4-C19 | internal/console/replicasize.go | <size> leaves too little memory for the box on <box>. choose a smaller size | deferred (Task 4, #892), not shipped |`
- l.94: `| SR-4-C20 | internal/console/replicasize.go | this fleet size needs a complete memory report and a supported platform release on every possible destination. update the boxes and try again | deferred (Task 4, #892), not shipped |`
- l.103: `| SR-4-C29 | docs/site/stateless-replicas.md | Fleet sizes add 6g, 12g, 24g, 48g, 96g and 192g, measured in GiB. Each copy leaves at least 1 GiB or one eighth of its box's memory for the box, whichever is larger. An overlap also needs room for the new generation. | deferred (Task 4, #892), not shipped |`

Luna notes `docs/superpowers/notes/stateless-replicas-copy-luna.md:62,63,72` hold the same texts
with "unchanged", and open questions l.89-91 (C19: confirm memory rule; C20: confirm rule and
wording; C29: tiers and 1 GiB / one-eighth rule not approved). C29's tier list is now stale versus
the spec (adds 4g, 8g, 16g, 32g).

Related approved rows S2 will touch: SR-4-C85 (l.159, `copiesSize`), SR-4-C86 (l.160, placement
blocked), SR-4-C91 (l.165, `copiesServing`); IP3-01..03 in policysize.go l.38-42.

Scale copy deck: `docs/superpowers/plans/2026-11-11-stateless-replicas-scale-copy.md` exists **only
on this branch** (added by 1649f85c, S1), not on origin/main nor on
`origin/design-stateless-replicas-scale`. It has one row (PS-1-C01, S1) and no S2 section yet.

## 6. CLI and docs
- `apps_policy.go:37-43` help/error strings hard-code "small, standard, large or xlarge" (appsSetFlagSize,
  instancesSetFlagSize, appsSetBadSize, instancesSetBadSize). Client validation via
  `cgroup.SizeByName`: `appsPolicyChangeFrom` l.152-159, `instancesSizeFrom` l.170-178.
  `instances set --size` flag defined in `instances_updates.go:104` (not `instances_cli.go`, which has
  no size handling).
- Console strings: `apipolicy.go:66-67` `policyDefaultSizeMsg`, `policySizeMsg` list the four names.
- `internal/updatewords/words_surfaces.go:31` usage text `--size small|standard|large|xlarge|default`.
- Docs: `docs/site/cli.md:258` (example), **`:266`** (size list + quarter rule);
  `docs/site/one-instance-per-customer.md:121` (list); `docs/site/stateless-replicas.md:21`
  (quarter rule for copies); `docs/site/rootfs.md:48` (S1, xlarge example only).
- `internal/status/snapshot.go:353` mentions "standard>xlarge" as a display example only.

## 7. Partial implementations of Task 4 on main
None. Greps for `FleetSize`, `FleetMemoryBudget`, `fleetSizeRefusal`, `fleetOverlapFits`,
`fleetSizeAllowed`, `replicasize`, and `\b(4g|6g|8g|12g|16g|24g|32g|48g|96g|192g)\b` in Go
(incl. tests) return nothing. Reusable groundwork that did land: `fleetView` box `TotalMiB` and floor
flags (`fleetbox.go:75-123`), `copiesSizeRefusal` (`appcopies.go:416`), `replicaPolicyBarrier`
+ `replicaFloorMu`, `RollbackAtReplicaFloor`.

## 8. Region HA guard (spec §6, plan D11)
- Spec: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, now 1361 lines.
  §7.5 "A pool nobody serves any more (DR-5)" **l.350-377**; §25 "Held requests during a planned
  handover" **l.1061-1361**, with §25.15 (binding) at **l.1338**. D11's ranges (341-384, 1049-1340)
  are stale.
- Tests D11 names:
  - `go test ./internal/grouproll ./internal/grouprollaws -count=1` (both packages exist).
  - `go test . -run 'TestRegionHA' -count=1` (root package): 12 tests;
    `region_ha_boundary_test.go`: `TestRegionHACoreImportsNoAWS`, `TestRegionHAAdaptersAreNamedForAWS`,
    `TestRegionHAS3ClientsUseS3Compat`, `TestRegionHAS3CheckerCatchesABareClient`; plus copy-gate
    tests in `approved_region_ha_copy_test.go` and `approved_region_ha_2b_copy_test.go`.
- HA records stay refused for copies: `appcopies.go:292` (`rec.HA`).

## Drift risks to settle in the plan (flagged, not verified by running anything)
1. **Old agents and new size names**: `apppolicy.Validate` (apppolicy.go:94,102) rejects an unknown
   size; `open` wraps that as `ErrUnverifiable` (`signed.go:125-127`); the agent's reconcile then
   fails closed for the **whole app policy** (`provision/apppolicy_reconcile.go:87,137-138`:
   empty EgressAllow and Size). So a pre-S2 box seeing "12g" in a policy loses the app's egress
   allow and size on every instance of that app, not just "falls back to the build's tier" as R16
   assumes. The floor gate must cover every box that reads the policy, or apppolicy must tolerate
   unknown size names.
2. Root has no fleet signal; new rows widen every `SizeOf`/`ValidParentLimit` gate on shared boxes.
3. gen.go:86 is not a fleet-tier refusal for gVisor slices (see §1).
4. Policy PUT has no copies-count or floor awareness; create has no size check; placement's n==1
   path has no floor for big sizes.
5. `ValidParentLimit` pair sums grow from 16 to 196 combos with 14 rows; still a closed set.
