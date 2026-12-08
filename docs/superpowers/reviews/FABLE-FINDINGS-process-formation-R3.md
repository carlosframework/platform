**Verdict: NOT READY.** One P1 (worker set on a same-build step), six P2s. Reviewed at aafae1584 against the code the spec names. Nothing was edited and no tests were run.

## Round 2 status

**Astra**
- P1-1 follower authority: resolved by `NextFollower`; two gaps remain as P2-2.
- P1-2 web passes an incomplete chain: resolved (pin at begin, gate bound to the attempt ID).
- P1-3 live move proof: partly. Live moves are cut, but a web step can still be acknowledged with the wrong worker set (P1-1).
- P1-4 swap at the old size: partly (P2-4, P2-5).
- P1-5 older signer: resolved for the formation (own key). The older-console deploy remains (P2-7).
- P1-6 split has no child authority: resolved (nothing starts before a follower; empty baseline).
- P2-1 worker-only recovery evidence: resolved.
- P2-2 slice 0 wire promise: resolved.

**Fable**
- P1-1 no attempt outside `active`, deploy during a move: resolved.
- P2-1 retries: resolved, except retry consumption after a console restart (P2-2).
- P2-2 chain after console loss: resolved.
- P2-3 live move functions: resolved by the cut.
- P2-4 worker set under policy failure and agent restart: resolved (the set comes from the attempt, not the policy).
- P2-5 hint: (a) resolved, (b) resolved, (c) partly (P2-4).
- P2-6 first entry on a one-copy app: resolved.
- P2-7 console rollback: partly, carried as P2-7.

## P1

**P1-1. §6.6 pin / §6.4: a web box already on the target build keeps its old worker set, and its step is acknowledged as switched.**
- **Problem:** the pin is taken fresh at every web begin, so one build can carry different sets in successive attempts. The web step swaps nothing when the box already runs the target build.
- **Evidence:**
  - `internal/activator/replicadeploy.go:218-224`: current build and digest equal to the target is "proof only", answered `Switched`.
  - `internal/rollout/replicas.go:165`: `want == serving` schedules nothing.
  - `internal/provision/replicadeploy.go:58-83`: a retry and a rollback are both begins.
  - Spec lines 303-310 (pin at begin) and 275-281 (nothing changes a running generation's set).
- **Scenario A, rollback with mixed boxes:**
  - W ran with no entry. Sidekiq entry added. Deploy X pins {sidekiq}; followers finish; web box-a switches; box-b fails; halt.
  - Roll back to W. The new attempt pins {sidekiq}. Box-a swaps to W without sidekiq. Box-b and box-c already run W, so they ack `Switched` and keep their W generations with sidekiq inside.
  - The deploy is done, and sidekiq runs on two web copies and on its own copies in steady state (anti-goal 1, ruling 2).
- **Scenario B, retry after an edit, web at one copy:**
  - X pinned {sidekiq}; box-a switches and reports workers failed; halt.
  - The operator runs `--remove`, then `instances retry`. The retry pins {}. Box-a is already on X, so it acks.
  - The attempt is done, the console retires the sidekiq records, and sidekiq runs nowhere.
- **Fix:** make a build's pin fixed while any box may still run it. A begin inherits the pin the replaced attempt carries for that digest (target or any box's `Want`), and re-pins only for a digest no box holds. State it as a `NextFollower`/begin rule and add both scenarios to the simulation's invariants.
- **Invariant:** a `Switched` ack proves the box runs the worker set pinned for its build.

## P2

1. **§6.6/§11: the suggested pin encoding cannot work.**
   - **Problem:** a revision on `replicas.Build` breaks every `Build` equality, and a revision cannot name the set for `Previous` or `Baselines`.
   - **Evidence:** `internal/activator/stateless.go:370` and `:381` fence every target launch if `Target` gains a field. Also `internal/replicas/deploy.go:64`, `:92`, `:196` and `internal/provision/replicadeploy.go:85`. The formation object keeps no history.
   - **Fix:** leave `Build` alone; carry type names per digest on the attempt, for every build it can name.

2. **§6.6 `NextFollower`: two transitions are missing.**
   - **Problem:** the "no eligible boxes" halt cannot be written, and nothing consumes a requested follower retry after a console restart.
   - **Evidence:** `internal/replicas/deploy.go:253-256` refuses a halt with no order, and `internal/console/replicadeploy.go:193` refuses an empty order. The spec's order-request handler does only `begin` and `replay` (lines 374-378), while process rows have no drive duty.
   - **Fix:** add a judged halt-before-order for followers; have the order-request handler also consume a requested retry.

3. **§6.2/§6.3: process records with no lifecycle.**
   - **Problem:** an entry removed before any attempt pinned it is not a fold-back, so its records are never retired. They hold placement and block the floor. Creating a new instance in a formation app is also undefined.
   - **Evidence:** spec lines 398-402 retire only types in the previous pin. `internal/console/replicafloor.go:68-74` shows the copies door's existing refusals for a new instance.
   - **Fix:** at web `done`, retire every record whose type is not in the done pin; delete unpinned records at `--remove`; refuse instance create on a formation app, as `copiesCreateAtCopies` does.

4. **§7: the gate under refused, unverifiable, expired or absent policy.**
   - **Problem:** these classes clear the columns and have no revision, so "applied is at least the hint" never becomes true. The swap holds with an open permit, which blocks retry and any new target. That contradicts "failure classes behave exactly as today".
   - **Evidence:** `internal/provision/apppolicy_reconcile.go:137-138`; `internal/replicas/deploy.go:80-81`. The row has no revision column today (`apppolicy_reconcile.go:97-101`).
   - **Fix:** a fail-closed read counts as applied for the hint it was read for; the copy starts at the build's tier and `status` says so. Name the new column.
   - **Builder trap:** `PolicyCache.read` forgets every app not in the call (`apppolicy_cache.go:165-169`), so the gate's single-app read needs its own entry point to keep ruling 11.

5. **§7: the gate does not see every swap on a fleet box.**
   - **Problem:** `stateless.go:333` runs only for stateless launches. In a hold swap the incumbent is already stopped when it runs, so the gate can only take the cold-start exception.
   - **Evidence:** `internal/activator/swap.go:546-549` and `swaphold.go:560-562` (stateless only); `stateless.go:432-435` (the hold's wake re-reads after the stop).
   - **Scenario:** a stateful app, or a one-copy hold app, on a fleet has its size set and is deployed at once; it starts at the old size, against goal 5.
   - **Fix:** scope goal 5 to overlap swaps of stateless rows, or check the hint at the fleet record read every wake already makes (`wakeidentity.go:264`) and before a hold stops its incumbent.

6. **§6.2: the formation object can be replayed or deleted.**
   - **Problem:** a signature check does not stop an older signed revision, or an absent object, from being read as the formation. The next begin would pin it and retire the records.
   - **Evidence:** the policy guards this with a console-side recorded revision (`internal/console/apipolicy.go:996-1003`, `store_gate.go:247`); the spec gives the formation none.
   - **Fix:** record the revision in the console store; a bucket copy behind it is republished, and an absent object with records present holds the begin.

7. **§6.8 (carried): an older console running a deploy is still left to the builder.** Make it a named plan task that gates switch-on, with a test.

## P3

- §6.6: `fleetreserve.go:78-95` is `internal/activator/fleetreserve.go`.
- A web retry begins new followers, so every worker restarts again on the same build; say so.
- After the last follower's `done`, web's order waits up to a minute for the coordinator's backoff (`internal/host/replicadeploy.go:327`).
- §7: say whether `apps set --size` returns only after the stamps land.
- Fold-back deletes records; `internal/console/server.go:5587-5590` notes some deployments deny `s3:DeleteObject`.

**NOT READY: P1-1.** Its cause is single: the pin is per attempt while the step's proof is per build. An inherit-the-pin rule at begin removes it without a new mechanism. It is the worker-set proof family for the third round, so it goes to Paul, not another fix pass.
