**Verdict: NOT READY.** Three P1s, all in §6.6. I read the brief, the spec and the code it names at b27e71ab5; nothing was run or edited, and I did not open the untracked `CODEX-FINDINGS-process-formation-R1.md`.

## P1

**P1-1. §6.5/§6.6: a worker step on a box outside the web record's assignment cannot be ordered, permitted, acked or observed.**
- **Problem:** the deploy lives on the web record, but every authority check on it uses the web record's own `ReplicaAssignment`. §6.5 places each process record independently, so a worker box outside the web assignment is the normal case.
- **Evidence:**
  - `internal/provision/replicadeploy.go:159` (ack fenced unless the box is assigned or retiring), `:169-175` (order and permit refused).
  - `internal/console/replicadeploy.go:173` (the order lists web-assigned boxes only).
  - `internal/host/replicadeploy.go:102` and `internal/rollout/replicas.go:79` (a box outside the assignment forgets the record, so no policy reaches its activator).
  - `internal/host/replicadeploy.go:171` (coordinator halts when the next box is not in the assignment).
  - `internal/provision/replicaassignment.go:160` (a retiring box resolves its permit only through the web assignment).
  - `internal/replicas/deploy.go:179-189` (`validOrder` wants strictly ascending box labels, which "types in name order, then web" is not).
- **Scenario:** the first user, with web on a, b, c and sidekiq on b, c, d. The step (sidekiq, d) is refused at order. If forced in, d never notes the deploy and never acks, so the permit stays open and web never moves.
- **Fix:** say that a (type, box) step's membership, ack authority, retirement resolution and box-side observation are judged against that type's process record assignment. Say how the web-record write reads it under the same app mutation. Extend `validOrder`.
- **Invariant:** only the permit's assigned box resolves a permit.

**P1-2. §6.6 release-less attempts: a same-build web step swaps nothing and still acks Switched.**
- **Problem:** `ReplicaSwap` treats "current build equals target" as "already switched" and only re-proves. In a release-less attempt every web copy already runs the target.
- **Evidence:** `internal/activator/replicadeploy.go:217-225` and the file comment at `:33-35`. `Allows` cannot tell before from after either, because baseline equals target (`internal/replicas/deploy.go:314-322`).
- **Scenario:** `apps set shop --process sidekiq`. The worker steps start the sidekiq copies, each web step acks Switched with its old generation and full worker set, and the attempt reaches done. Sidekiq then runs on web and on its own copies in steady state (anti-goal 1).
- **Second half:** build equality is the only switch evidence that survives an agent restart (`replicaSwitched` is in memory). If the step is taught to restart, a restarted permit holder cannot tell whether it already did, so it either swaps twice or acks falsely.
- **Fix:** define durable per-generation evidence of the attempt or formation revision, pinned with the generation. Make the step proof and the launch rule compare that, not the build. §6.7 needs the same.
- **Invariant:** an ack proves the copy runs what the attempt pinned.

**P1-3. §6.2/§6.6: a formation change after a halted deploy resumes the halted build without a retry.**
- **Problem:** the spec lets the change roll once the in-progress attempt "finishes or halts". A release-less attempt is allowed when `LastGood == Target`, which is true of a halted attempt.
- **Evidence:** `internal/replicas/deploy.go:53-58`, `:86-94` (a same-target new attempt exists today only by consuming an explicit retry). `LastGood` is set at released, in `internal/provision/replicadeploy.go:96-97`.
- **Scenario:** v2 halts with `WebFailed` on box a, with b and c still on v1. A queued `--process` change begins a release-less attempt on v2, whose web steps permit b and c onto the broken build. Any unconsumed `RetryOf` is also dropped.
- **Fix:** allow a release-less attempt only over a `done` attempt. While one is halted, failed or unknown, the change stays pending and says so.
- **Invariant:** a halted swap moves on only by explicit retry or a new target.

## P2

1. **§6.6 step 3, worker failure ack.** `NextDeploy` rejects `WorkersFailed` without `Switched` (`deploy.go:235`), so a failed worker step lands in `Completed` and the copy stays on the crash-looping target, carried by `CarryBaselines`. Say whether that is intended or whether the step restarts the old build and acks kept.
2. **§6.6 launch rule at done.** "T in `PreviousFormation` and it runs the baseline" stays true after done in a release-less attempt, because `Baseline` returns the target (`deploy.go:287`). State that a removed type's copies run nothing once the phase is done.
3. **§6.4, missed dependency.** A worker's environment comes from the web process and the launch refuses without it (`internal/activator/backend_rootfs.go:574-580`); the same call takes `web Proc`. The spec lists the lease, generation and registration, but not this.
4. **§6.3, one predicate is not enough.** About 85 sites ask `IsSidecar()`, but more grant by `Kind == "instance"`. A process row needs some of those and must fail others:
   - needs: `internal/registry/replicas.go:102`, `:130` (replica projection), plus the sites in `internal/host/sizestatus.go`, `internal/host/egress_source.go`, `internal/status/snapshot.go` and `internal/activator/wakeidentity.go`;
   - must fail: `internal/edge/edge.go:2152`.
   
   Add a per-site table and extend the guard test to `"instance"` literals.
5. **§11, web assignment at one copy.** This is required, not "likely": with no assignment, release marks the box completed and every swap op is fenced (`internal/provision/replicadeploy.go:98-106`, `:153-155`). It also puts one-copy formation apps under overlap-only rules (`errReplicaHold`). Decide it in the spec.
6. **§7, ruling 11.** The cause is stated correctly. The fix adds a third read trigger to "only when its generation moves, plus the backstop", and it scales with wakes and crash-loop restarts, not with changes. It also puts a console round trip on the wake path. Bound it to deploy, swap and operator-restart starts, with a short timeout. Better, carry the policy revision on the record that fleet boxes already walk, and read only when it is ahead of the cache.
7. **§6.6 step 4, overlap reservation.** The claim holds only at the instant of the reserve (`internal/activator/fleetreserve.go:78-95`). Worker copies have just restarted, so their use is at its lowest. For the first user, 12 + 12 + 10 GiB of caps exceeds a 32 GiB box during the overlap. Reserve the worker's unused cap as well, or state the risk.
8. **§6.8, the two stores.** Both decode leniently, so an old reader parses them. Every writer is a typed console read-modify-write (`internal/appconfig/copies.go:22`, `apppolicy.Sign`), so an old console drops both fields. The floor closes that only if a console artifact rollback goes through the same judged publication; I did not verify that.

## P3

- §7 citations are off by a few lines: `changeindex.go:56-71`, `apppolicy_cache.go:40-41`.
- `Swap.WorkersFailed`, `WebFailed` and the "switching <box>" message will name a step key, not a box.
- Not verified: root's worker start without a run unit beyond `internal/instancectl/rootfs.go:769` (a worker in an empty slice does set the tier), and the `managedconfig.go` claim.
