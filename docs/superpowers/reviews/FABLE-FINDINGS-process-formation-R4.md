**Verdict: NOT READY.** One P1, five P2s, four P3s. I read the spec against the code at 9f82053d5, edited nothing and ran no tests.

## P1

**1. §1/§6.4: the first user's own numbers cannot deploy.**
- **Problem:** the overlap parent is incumbent composite plus successor web, and root requires that whole sum inside the box's budget. For web `12g` + Sidekiq `10g` that is 22 + 12 = 34 GiB. A 32 GiB box's budget is 28 GiB at most.
- **Evidence:** `cgroup/fleetgate.go:17-26` (budget), `:52-60,76` (parent must fit), `instancectl/gen.go:803` (`handleParent` applies it). §6.4 keeps "within the box's budget" for `ValidCompositeParent`.
- **Failure:** the console accepts the setting, because the copy's total of 22 fits and cold starts work. Every overlap swap is then refused at the raise (`swap.go:753-762`), abandoned and retried (`rollout/scheduler.go:364-399`). No deploy lands and the old build serves indefinitely. The refusal is not `ErrFleetOverlapRefused`, so no PS-2-C05 event appears (`scheduler.go:376`).
- **Why the drill misses it:** §8 uses `4g` + `4g`, a 12 GiB parent.
- **Fix (Paul's call):** either stop the capped workers before the successor web starts when the overlap does not fit (parent 24 GiB, at the cost of a worker gap per deploy), or refuse at the door on the overlap sum rather than the copy total. The second means 12g + 10g needs bigger boxes or smaller sizes.
- **Fault family:** root's budget invariant against the design's own sizing.

## P2

**2. §6.4/§6.5: "incumbent composite + successor web" is not always enough, and the restore can lower the slice under running workers.**
- **Evidence:** the restore runs inside `dropMember` at `swap.go:924` (`opset.go:543-547`), before the handover at `swap.go:935`. `workerGateLocked` (`rootfsworkers.go:355-373`) does not check for a retiring member.
- **Failure (a):** the retiring web is not proven stopped, so the parent stays raised. The handover still runs and the tick starts new workers. If caps were newly set or raised, old web + new web + new caps exceeds the parent.
- **Failure (b):** the new release drops a capped worker, or the cap was cleared. The restore sets the slice to the successor's composite while the old capped worker is still running, and it stays that way if the worker becomes a stray.
- **Fix:** root builds the raise as old web + new web + the per-name maximum of old and new caps, and the restore waits until old workers are proven gone. `ValidCompositeParent` then needs up to 8 worker rows, not 4.
- **Undefined:** §6.5's no-lowering rule does not say what a cleared cap does on a swap. That conflicts with §9 and goal 5.
- **Fault family:** slice smaller than its parts (anti-goal 2).

**3. §6.4 cold slice: not every slice writer is covered.**
- **Evidence:** one-shot starts set a cold slice to their own tier (`instancectl/cmd.go:107-112`, `rootfs.go:1111-1116`). A generation start skips the write when the slice is populated or `tierSet` is true (`rootfs.go:769`), and `tierSet` compares against web's tier (`gen.go:341`).
- **Failure:** a release command or a run leaves the slice at web's `12g`. The next generation start sees `tierSet` and keeps 12 GiB over web plus a capped worker.
- **Fix:** name every setter in the spec, send `slice_parts` on `/cmd` and one-shot starts, and compare `tierSet` against the composite.
- **Related gap:** `setTier` → `GenAllowed` refuses a non-row (`fleetgate.go:42`), and `sliceTierFor` derives shares from the limit (`server.go:919`). The composite needs its own setter that takes web's size for shares.
- **Fault family:** a slice limit root did not build from the parts.

**4. §6.1/§6.7: the `10g` row has no floor of its own.**
- **Evidence:** `--size 10g` passes the door (`console/apipolicy.go:1077`), gated only by `FleetSizesFloor`. An older box's `Validate` rejects the name (`apppolicy/apppolicy.go:96`, `signed.go:121-128`) and the reconcile fails closed (`provision/apppolicy_reconcile.go:137`).
- **Failure:** on a box below the new release, a policy with `default_size: 10g` is unverifiable, so the app's size and its egress allow are both cleared. An older serving console cannot open the recorded policy to re-sign it (`apipolicy.go:992`), so it expires everywhere.
- **Consequence:** this is a loss of service, not the "loss of isolation" §6.7 accepts.
- **Fix:** gate any `10g` in a policy behind `ProcessSizesFloor`, both when setting it and when promoting below the floor.
- **Fault family:** mixed-version policy validity.

**5. §6.2/§6.7: "status says `shared`" is false for a dropped field.**
- **Evidence:** the re-sign is a typed round-trip as claimed (`apipolicy.go:992-1017`), so an older console does drop the field. It also records the stripped policy in the console database (`:1017`).
- **Failure:** after the drop, nothing anywhere holds the wanted cap. Status shows `12g+sidekiq:10g>12g` until the next start, then plain `12g`. That is the silent fall back anti-goal 4 forbids.
- **Fix:** keep the wanted process sizes outside the policy (a console row or audit record) and compare against it, or state the residual risk as silent and get Paul's acceptance.
- **Fault family:** silent degradation.

**6. §7: the census scope list is incomplete.**
- **Evidence:** scope is every file in the root binary's dependencies (AGENTS.md "What is in scope").
- **Missing:** `internal/registry` (the column), `internal/host` (`sizestatus.go`), `internal/release` (the floor), `internal/rollout` if touched, and the root-module CLI files (`apps.go`, `apps_policy.go`).
- **Fix:** list them. `internal/console` is correctly out.

## P3

- **§6.5 persistence:** `Gen.Tier` is in memory only, and `generations.json` holds versions and paths (`release/pins.go:266-272`). Say where the composite is persisted, or that recovery recomputes it from the route as the tier does (`swap.go:697`). I did not confirm what an agent restart does to running rootfs units.
- **§6.3 against §9:** "composite" is defined as a non-empty `process_sizes` in one place and as naming a declared worker in the other. Pick one; an unused entry must stay plain for goal 5.
- **§6.2 validation:** `apppolicy` cannot import `cgroup` (`apppolicy.go:31-36`), so "each value a fleet size" needs its own shared/fleet split and a pinning test.
- **§6.1 refusals:** "the copy's total not fitting (§6.5)" points at a section with no fit rule.

## Checks that hold

- **Check 1 (worker-first start):** safe as designed. Root takes parts and the cold slice gets the composite, subject to finding 3.
- **Check 3 (restart parts):** a worker restart uses the generation's recorded value today (`backend_rootfs.go:623`), so the same pattern works for caps.
- **Check 5 (capability gate):** the right gate. Root has no capability report today, so it is new work as §11 says. The plain fallback holds, and the floor covers a root rollback.
- **Check 6 (byte identity):** holds for requests and drop-ins. The `10g` row does widen the set of parent sums root accepts for every app.

The P1 has a single cause. Refusing the case at the door makes the design honest but leaves the first user unserved on 32 GiB boxes; cutting the feature is not needed. Per the brief, the P1 goes to Paul.
