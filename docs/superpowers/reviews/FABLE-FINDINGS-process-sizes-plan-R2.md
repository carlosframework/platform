**Verdict: NOT READY**, on one narrow P1: the plan deletes a console-floor key that the bucket policy forbids anyone to delete. Everything else from round 1 is resolved or partly resolved. I ran no tests and edited nothing; all of this is from reading the code at `ec53f0eec`.

## Round 1 findings

| Round 1 finding | Now |
|---|---|
| Astra P1-1 joining box takes an unlabelled record | partly (new P2-2) |
| Astra P1-2 worker-only requirement skips locks | resolved (Task 13, `required()`) |
| Astra P1-3 refused setting becomes durable | resolved (Task 12 order) |
| Astra P1-4 repair never confirmed, bucket-only drop | resolved (Task 14 table); see new P2-1 for the opposite direction |
| Astra P1-5 hyphenated worker path | resolved (`workerUnitGroups`) |
| Astra P1-6 capped start inherits the read-back exception | resolved (`assertStrict`) |
| Astra P1-7 task gates out of order | resolved |
| Astra P1-8 census overlay not staged | resolved |
| Astra P2 console downgrade | not resolved: becomes new P1-1 |
| Astra P2 guard and proof paths | resolved |
| Astra P2 lock and parity witnesses | resolved |
| Astra P2 ordinary worker stop | resolved |
| Astra P2 both status paths | resolved |
| Astra P2 review matrix | resolved; see new P2-4 |
| Fable P1-1 awake copy never sees a change | resolved, with a P3 |
| Fable P2-1 revert self-deadlock | resolved |
| Fable P2-2 reverted slice still present | resolved (stop after revert, Task 4 teardown test) |
| Fable P2-3 lost compare-and-swap | resolved |
| Fable P2-4 unlabelled records | partly (new P2-2) |
| Fable P2-5 guard rule | resolved |
| Fable P2-6 Task 10 consumes Task 11 | resolved |
| Fable P2-7 fixtures | resolved |
| Fable P2-8 review gating | resolved |

## P1

**P1-1. Task 11 (also Tasks 12, 14, 17, 18): the console-floor key cannot be deleted.**
- **Problem:** `DeleteConsoleProcessSizesFloor` and `syncProcessSizesConsoleFloor` delete `control/console-floors/process-sizes.json` when the last size is cleared. The deployment bucket denies that to every principal.
- **Evidence:** `infra/modules/deployment-buckets/main.tf:259-264` (`ConsoleFloorsAreNeverDeleted`, Principal `*`, on `control/console-floors/*`), pinned by `infra/modules/deployment-buckets/tests/console_floors.tftest.hcl:38-46`. `internal/release/consolefloor.go:41-43` says the existing key "is never deleted".
- **Failure:**
  - The delete fails on every clear and every re-sign pass, forever.
  - Task 18 step 6 ("Clear the size: admitted") fails on dev.
  - `TestSyncProcessSizesConsoleFloor` passes, because the fake store has no bucket policy.
  - Open point 2 and Task 17's claims text ("deleted by any region host") describe something storage does not allow.
- **Fix:** make the key create-only and never deleted, like the store-writers floor.
  - Drop the delete function; `sync` becomes "put if in use".
  - Change spec §6.8 and §10 call 8, and drop the second half of Task 18 step 6.
  - The alternative is a new prefix with its own bucket-policy statement, a tofu apply and a census entry, which buys little.
- **Family:** version admission.

## P2

**P2-1. Task 14: a restored or second console strips published sizes with no trace.**
- **Problem:** the re-sign's "recorded differs from wanted" row sets the policy to the table's set. `readPolicyBase` adopts the bucket's record when it is ahead of the row or a new holding finds foreign bytes, so "recorded" can be a set this console's table never held.
- **Evidence:** `internal/console/apipolicy.go:266-294` ("A database restored from backup…", "another console may have written it").
- **Failure:** `console.db` is restored from before the size was set. The next pass adopts revision N with `sidekiq=12g`, finds the table empty, republishes N+1 without it and records a "drop" with nothing missing. Workers go back to the shared slice at their next start. `apps show` shows no sizes and no `shared` cell, and the drop line reads `republished`.
- **Fix:** keep the table as authority (ruling 5), but record removals separately from drops: name the removed entries in the audit detail and show them in `apps show` and `status`. Add a restore test and a line in the console restore runbook.
- **Family:** durable intent across failures.

**P2-2. Tasks 12, 13: the labelled-or-assigned rule strands single-box fleets and leaves create doors unnamed.**
- **Problem:** a create on a fleet with fewer than two active boxes is unlabelled by design, and the plan's create rule refuses it.
- **Evidence:**
  - `internal/console/fleetcreate.go:65-73`: `fleetCreateApplies` needs two or more boxes.
  - `internal/console/apiinstances.go:2580`: the only caller of `fleetCreateLabel`.
  - `internal/console/hostsused.go:684-708`: `createRecordMarked` serves "the instance, seed and import doors".
  - `internal/console/lifetimes_create.go:91`: a third create door.
- **Failure:** on a one-box fleet the size cannot be set until every record is labelled through `carlos instances label`. After that every create for the app is refused with PZ-32, and there is no way to label a record that does not exist yet. The switch-on starts on staging, whose box count the plan does not state.
- **Fix:**
  - For a sized app on a one-box fleet, label the new record to that box (it has passed the destination gate) instead of refusing.
  - Name each create door in Task 12 and test each.
  - Apply the check to process records only: a `static` record (`domainattach.go:312-314`) can never be labelled.
  - Make PZ-32 name `carlos instances label`.
- **Confirmed sound:** there is no unlabel path for a rootfs record. `SetRecordRegion` clears the label at `internal/provision/provision.go:1104` only after `rootfsMoveRefusal` at `:1096`. This answers open point 1's question for Review D.
- **Family:** destination admission.

**P2-3. Tasks 11-14: strings go into code before the copy review.**
- **Problem:** the global constraint says every string goes through Luna before it is written into code. Tasks 11 to 14 define and test PZ-05 to PZ-12, PZ-17 to PZ-19, PZ-28, PZ-32 and PZ-33, but only Task 15 says "do Task 16's steps 1 to 3 first".
- **Fix:** move Task 16 steps 1 to 3 ahead of Task 11.
- **Family:** task ordering.

**P2-4. Review gating: Tasks 11 and 13 are "branch" only.**
- **Problem:** Task 11 adds a second rule to root's console admission (`consoleFloorRefusal`), where a mistake blocks every console repoint or admits a downgrade. Task 13 carries two round 1 P1 fixes and changes lock acquisition.
- **Fix:** add both to Review D.
- **Family:** review scope.

## P3

- **Task 8:** `TestAwakeCopyTakesAChangedProcessSize` requires no `/size` call for a column-only change, but step 3 does not say `sizePass` must return before `ResizeLive` (`internal/activator/size.go:291-293`). It also needs a "seen" value for the column.
- **Task 8:** overlay only `ProcessSizes` on the worker's route instead of using `sizedRouteLocked`, which also swaps `Size`. This is harmless today (the worker's limit comes from `g.Tier`) but contradicts `activator.go:754-760`.
- **Tasks 10, 12:** new store writers must follow the claim wrapper pattern (`internal/console/apppolicy_store.go:189-216`).
- **Task 14:** while an older console holds the writer lease the pass never starts (`apipolicy.go:803-807`), so `detected` only comes from a GET. Say so in the docs.
- **Task 2:** the copy lock is held through `systemctl start`. That is short (`Type=simple`), but note that the single-threaded sweep and any other `AssertStart` for that host wait behind it.
- **Proportion:** no section writes function bodies. The "Round 1 disposition" table can go once this round closes.

## Open points

- **Deletable floor key:** not sound; see P1-1. Make it create-only.
- **Labelled or on the copies path before a size:** sound as the safety rule, with P2-2's gaps.
- **`PROCESS-SIZES` and `PROCESS-IN-FORCE` columns, and no join gate:** sound.

## Item 1: rev 6 findings

| Finding | Spec rev 8 | Plan |
|---|---|---|
| Astra P1-1 destination fit | resolved | partly (P2-2) |
| Astra P1-2 lifetime on name reuse | resolved | resolved |
| Astra P2-1 drop evidence | resolved | resolved; removals in P2-1 |
| Astra P2-2 idle-debt lock | resolved | resolved |
| Astra P2-3 cleared setting | resolved | resolved |
| Astra P2-4 `instances list` | resolved | resolved |
| Fable P2-1 over-commit | resolved | resolved |
| Fable P2-2 unnamed slice | resolved | resolved |
| Fable P2-3 guard | resolved | resolved |
| Fable P2-4 vacuous proof | resolved | resolved |
| Fable P2-5 one lock per copy | resolved | resolved |
| Fable P2-6 teardown | resolved | resolved |
| Fable P2-7 absent parent | resolved | resolved |

**NOT READY**
