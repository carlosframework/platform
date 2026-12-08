Round 3 at `7cf65348e`: one P1 remains, in the guard. I read the plan and spec (rev 9) against the code, ran no tests and edited nothing.

## Round 2 findings

| Finding | Now |
|---|---|
| Astra P1-1 lock order | Resolved. Policy lock then fleet lock matches `apipolicy.go:516/550`, `fleets.go:1108-1127` and `copiespublication.go:246-250`. |
| Astra P1-2 / Fable P1-1 floor key | Resolved. Create-only, written after the commit, no delete; matches `consolefloor.go:41-64` and `main.tf:246-265`. |
| Astra P1-3 failed publication | Partly. `owed` and the absent object are right; the table has gaps (P2-1). |
| Astra P1-4 guard entries | Partly. The two root-generation sites now classify; the `consumer` class fails on real code (P1-1). |
| Astra P2-1 superseded repair | Resolved (rows 2 and 4). |
| Astra P2-2 view type order | Resolved. |
| Astra P2-3 `sizePass` return | Resolved; every worker start goes through `rootfsworkers.go:779`. |
| Fable P2-1 restored database | Resolved (row 13, PZ-38, PZ-39). |
| Fable P2-2 single-box, create doors | Partly (P2-2). |
| Fable P2-3 copy before code | Resolved (Task 10). |
| Fable P2-4 review gating | Resolved. |

## P1

**P1-1. Task 1 (also 2, 3, 5): the guard's `consumer` class cannot pass on the real tree.**
- **Problem:** a `consumer` is any function with a `slice` parameter used in a cgroup path, a `show` or a comparison. Its `validated-by` callers must each be `construct` with `wrapper`, or `copy-only`. Real chains do not have that shape.
- **Evidence:**
  - About 25 non-test functions take `slice`; the seed list names two of them.
  - `sliceRunningServices` (`egress_cgroup_linux.go:54`) is called by `dischargeIdle` (`egress.go:1000`), itself a consumer.
  - `dischargeIdle`, `hostOf` and `closeUnnamed` are fed by `Sweep` (`egress.go:957-990`), which is `parent` only.
  - `rootfsUnitProven` is reached through `removeRootfsUnitFilesWith` (`rootfs.go:937`, `:962`), another consumer.
  - `hostOf` is seeded as `construct` but also compares its `slice` parameter (`egress.go:1040`), so its observed classes differ from its entry.
- **Failure:** Task 1 Step 6 expects PASS. `TestSliceGuard` fails on unlisted functions, and no legal entry exists for the sweep-fed or chained ones.
- **Fix:** cut `consumer` to the sites it was written for: `rootfsView`, `rootfsPlaced`, `rootfsUnitProven` and the `unitProc` proof, listed explicitly. Their behaviour is already tested (`TestCappedWorkerPlacementRefusedElsewhere`, `TestUnitEventsReadsBothSlicePathsForAWorker`). The other three classes stand.
- **Family:** enumeration coverage.

## P2

**P2-1. Tasks 11, 13, 15: the transition table is not total, and the GET writes state without the app's lock.**
- **No way out on a matching observation:** row 14 leaves `owed`, `repair-pending`, `dropped` and unconfirmed `removed` unchanged. If the publish lands but the state write or `SyncedAppPolicyContext` fails, or the console dies between them, the app shows PZ-36 or "repair pending" until the next operator write.
- **Confirmed `removed` has no drop rows:** rows 9 and 10 leave it out, so a later drop by an older console is undefined.
- **`dropped` plus `psPublished` has no row:** Task 15 emits `psRepairStarted` only for `psRepublishNext`, yet the "bucket-only drop: 9, 11, 4" sequence needs it for `psRepublishRecorded` too.
- **"Published" is defined twice:** Task 13 step 10 feeds `psPublished` after `publishPolicy`; Task 15 feeds it after the sync mark as well.
- **The GET race:** `handleAPIPolicyGet` takes no policy lock (`apipolicy.go:418-440`). A GET that read the bucket before a door's publish can store `dropped` or overwrite `published` with `owed`, and row 14 keeps it there.
- **Fix:**
  - Add rows for a matching observation: `owed` to `published`, `repair-pending` and `dropped` to `repaired`, unconfirmed `removed` to confirmed.
  - Put `removed` in rows 9 and 10.
  - Emit `psRepairStarted` for both republish actions.
  - Use one definition of published.
  - Make the GET's state write conditional on the state it read.
  - Test every state against every event, not one case per row.
- **Family:** publication evidence.

**P2-2. Task 13: the create rule does not fit the seed and import doors, and can be raced.**
- **Seed and import:** these records are unlabelled on purpose and labelled later by the relabel pass (`apiinstances.go:2540-2549`). On a fleet of two or more boxes, a sized app's `--from` or import create is always PZ-32, whose remedy cannot apply to a record that does not exist. On one box the plan labels a seeded record at create, which that door avoids.
- **The label writer:** `sizedCreateLabel` returns a bare label. `fleetCreateLabel` also marks the box labelled, stamps `FleetBoxAt` and checks `movable`, sidecars and the label floor (`fleetcreate.go:92-158`). Without the mark, a box's detach skips the termination hold.
- **The race:** record writes hold the app lock (`hostsused.go:694`); the door holds only the name and fleet locks. A create that read "no size" can persist an unlabelled record after the door's records check.
- **Fix:**
  - Refuse seed and import creates for a sized app, with their own copy id.
  - Reuse `fleetCreateLabel`'s body with a one-box view.
  - Take `lockApp` in the door before the name lock (the order at `fleets.go:1108`), or run the create's check under the name lock.
- **Family:** destination admission.

**P2-3. Tasks 13, 15: the floor retry and first-use line.**
- **Problem:** `FirstProcessSize` is the put's `created`, so a failed put loses PZ-37 for good. The retry sits at the end of a pass that returns early with no candidates or no lease (`apipolicy.go:800-806`).
- **Fix:** decide "first" from whether any size was in use before the transaction, and call the ensure at the top of the pass.
- **Family:** version admission.

## P3

- The ensure sends a conditional PUT every pass while sizes are in use; remember the confirmed put so "no new polling" holds.
- Task 13's step list omits `policyWriter`, `policyBaseFor`, `policyAttempt` and `appMutation`, which `handleAPIPolicyPut` needs to sign and publish.
- The brief still says spec rev 7.
- Proportion: nothing writes function bodies; drop the round 2 table after this round.

## Open points

- **Success with a retried floor put:** sound. The gap only allows today's shape, and the drop report covers an older console. Apply P2-3.
- **Dev drill makes dev's floor permanent:** sound. The cost is that a dev console rollback can no longer pick a build before `v0.52.0`; say so in the request to Paul.
- **Two `instances list` columns and no join gate:** sound, given P2-2's race fix.
- **Termination sites:** I found none that grants release, retirement or a move left out of `HostSlices`.

## Item 1: rev 6 findings

| Finding | Spec rev 9 | Plan |
|---|---|---|
| Astra P1-1 destination fit | resolved | partly (P2-2) |
| Astra P1-2 lifetime on name reuse | resolved | resolved |
| Astra P2-1 drop evidence | resolved | partly (P2-1) |
| Astra P2-2 idle-debt lock | resolved | resolved |
| Astra P2-3 cleared setting | resolved | resolved |
| Astra P2-4 `instances list` | resolved | resolved |
| Fable P2-1 over-commit | resolved | resolved |
| Fable P2-2 unnamed slice | resolved | resolved |
| Fable P2-3 guard | resolved | partly (P1-1) |
| Fable P2-4 vacuous proof | resolved | resolved |
| Fable P2-5 one lock per copy | resolved | resolved |
| Fable P2-6 teardown | resolved | resolved |
| Fable P2-7 absent parent | resolved | resolved |

There is one P1, so no shared cause to name. Cutting the `consumer` class to its four named sites removes it. With that cut and the P2 edits I see no need for a round 4; Reviews A and D will check the code.

**NOT READY**
