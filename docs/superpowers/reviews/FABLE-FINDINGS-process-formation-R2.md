**Verdict: NOT READY.** One P1, in §6.6/§6.2. Reviewed at f0522bc4e against the code the spec names; nothing was run or edited.

## Round 1 status

**Astra**
- P1-1 worker-only box cannot resolve a permit: resolved (each record keeps its own deploy).
- P1-2 same-build ack: resolved (§6.7 cut; moves no longer swap).
- P1-3 failed worker switch outcome: resolved (`Switched` + `WorkersFailed`, per-record baselines).
- P1-4 floor and writers: partly (bundle writers and the retiring window are closed; console rollback is still left to the builder, carried as P2-7).
- P1-5 policy GET per start: resolved in principle; new gaps in P2-4 and P2-5.
- P2-1 kind guard coverage: resolved.
- P2-2 worker-only proof: resolved.
- P2-3 memory guarantee: resolved.

**Fable**
- P1-1: resolved.
- P1-2: resolved.
- P1-3 change after a halted deploy: resolved for the move; the reverse direction is new P1-1.
- P2-1 worker failure ack: resolved.
- P2-2 launch rule at done: resolved (records are retired).
- P2-3 worker environment: resolved.
- P2-4 per-site table: resolved.
- P2-5 assignment at one copy: resolved (call 9); sequencing gap in P2-6.
- P2-6 ruling 11: resolved in principle; see P2-4.
- P2-7 overlap reservation: resolved (risk stated).
- P2-8 console rollback: partly, carried as P2-7.

## P1

**P1-1. §6.6 "Moving a type" / §6.2: a process record has no defined attempt outside `active`, and a deploy is not refused during a move.**
- **Problem:** the spec defines only follower attempts, which begin during a deploy and only for `active` entries. A new process record has no `ReplicaDeploy`. The move is refused during a deploy, but a deploy is not refused during a move.
- **Evidence:**
  - `internal/replicas/deploy.go:315`: `Allows` on a nil deploy is false.
  - `internal/activator/stateless.go:333`: the exec gate asks `Allows` of the row's own record for every assigned copy.
  - Spec lines 341-345 ("a process copy asks `Allows` of its process record's attempt") against 363-365 ("starts on the web record's `Want`").
  - Spec lines 163-165 refuse only the move; lines 384-386 make `starting` a state that can persist.
- **Scenario A:** `apps set shop --process sidekiq`. The process copies are placed, the exec gate reads a record with no attempt, and nothing starts. Under the other reading the copy takes launch authority from a record whose assignment may not include its box, which is round 1's P1-1 again.
- **Scenario B:** the entry is `starting` on build W and a deploy of X begins (the first user's likely sequence). No follower begins because the entry is not `active`, so web moves to X. The entry then turns `active` and web stops sidekiq. Sidekiq now runs only W, with the deploy reported complete. If the entry is stuck `starting` with crash-looping copies, a fix build can never reach them.
- **Fix:**
  - The console writes the process record with a seeded attempt (the parent's target, `done`), judged against the parent in the same app mutation. Say this is a begin reason.
  - Either refuse a deploy begin while any entry is `starting` or `retiring`, or chain follower attempts for every process record that exists, whatever its state.
  - Keep the entry state the gate reads on the record, not only in the policy, so the gate and the begin see one view under the app mutation.
- **Invariant:** every process copy's build is authorised by an attempt that follows the parent's passed release, in every entry state.

## P2

1. **§6.6 step 5, retries.** "Today's retry rules" contradict "never running a release command".
   - **Evidence:** `internal/host/replicadeploy.go:210-213` (a requested retry is a "drive" duty), `internal/rollout/replicas.go:267-295` (the drive runs the release), `internal/provision/replicadeploy.go:30` (a `RetryOf` begin must be `pending`), `internal/console/replicadeploy.go:206-212` (`instances retry` reads only the named host's record).
   - **Scenario:** a halted follower is retried; its coordinator runs the release command on a worker-only copy, or the begin is refused. `carlos instances retry shop.example.com` finds nothing to retry because the web record is `released`, not halted.
   - **Fix:** a retry-consuming follower begin is its own judged reason (parent target equal, release passed, order unissued, not halted). Process rows get no drive duty. The host retry door includes the instance's process records. The deploy's status shows the follower's halt, not "copies are switching".
   - **Invariant:** one release per deploy; every halt has a retry handle.

2. **§6.6 chain, console loss.** Nothing re-drives "the console begins the next type's follower attempt" if the console restarts between a `done` write and the next begin.
   - **Fix:** begin missing followers idempotently on the web coordinator's refused `order` request, which it already repeats (`internal/host/replicadeploy.go:326-328`), and on each follower's `done`.
   - **Invariant:** the chain advances from durable records alone.

3. **§6.6 moving a type on a live generation.** The two named functions cannot do it as written.
   - **Evidence:** `internal/activator/rootfsworkers.go:1012` (`stopRootfsWorkersWhere` picks by generation), `:939` (a proven stop removes only a retiring worker), `:620-638` (the tick restarts a current-generation worker and counts a crash), `:288-295` (`registerRootfsWorkers` registers every declared name and makes each running one a stray), `internal/activator/replicadeploy.go:336` (a restart count reads as workers failed).
   - **Scenario:** on a split, the stopped sidekiq is restarted by the tick and a later proof reports `WorkersFailed`. On a fold-back, every other worker of the web copy is strayed and restarted.
   - **Fix:** a per-entry set of moved-out names that registration, the supervisor, the proof and the pins all honour; name-scoped stop and registration. The stray rule and the pins then hold unchanged.
   - **Invariant:** a worker set change touches only the named worker.

4. **§6.2/§6.6/§7, the worker set under policy failure classes and agent restart.** The spec does not say where a box holds the set or what each class does.
   - **Evidence:** `internal/provision/apppolicy_reconcile.go:123-138` (refused, unverifiable and expired clear the columns; the cache is in memory).
   - **Scenario:** the console is unreachable for 72 hours, or a fleet door refuses the read. The policy fails closed, each web copy's next generation registers sidekiq at web's size beside the process copies, and nothing reports it. A wake after an agent restart, before the first pass, does the same.
   - **Fix:** converge the moved-out set into a row column with the policy expiry, as size is. State the behaviour per class (I'd keep the last verified set while process rows exist) and show a mismatch in `status`.
   - **Invariant:** a signed-policy failure never silently doubles a type.

5. **§7 hint.**
   - (a) A cached refused, unverifiable, expired or absent read has no revision, so the hint is always ahead and the box GETs on every record walk. Today that costs one LIST per backstop (`internal/provision/apppolicy_cache.go:256-265`). Fix: remember the hint value last read for, and add that test.
   - (b) The policy write and the record stamps are not atomic; a console crash between them falls back silently to the 30-minute backstop. Fix: make the stamp part of the idempotent request, or repair it on re-sign.
   - (c) "A deploy's swap step always has" the new size is false on a transient read, which keeps the cached policy. Fix: the step stays open, bounded, while the hint is ahead and unread.
   - **Invariant:** ruling 11, and the size promise.

6. **§6.2/§10 call 9, first entry on a one-copy app.** Its attempt stays `released` and never reaches `done` (`internal/provision/replicadeploy.go:98-105`), so "refused unless every attempt is done" refuses forever unless the assignment is written first and its attempt closed. State the sequence. **Invariant:** the first entry is reachable.

7. **§6.8 console rollback (carried).** Console artifacts ride the judged system pointer (`internal/release/systempointer.go:89`, `internal/console/hostactivation.go:104`), which covers a promotion. A console restarted on an older binary outside a pointer move can still re-sign and drop the field at the same revision (`internal/console/apipolicy.go:1003-1011`). Decide it in the spec rather than leaving it to the builder. **Invariant:** every policy writer preserves the formation.

## P3

- §7: the fresh record read before a start is the activator's exec gate (`stateless.go:333`). The swap worker uses records the reconcile pass noted (`host/replicadeploy.go:50-52`); it is not a "deploy loop read".
- Goal 5 is unconditional; §7's result is "on a box that has read the record since".
- §6.6: "for the seconds between" contradicts "within one record walk" (five minutes).
- Say a worker step always restarts, with no "already on target" shortcut.
- A follower whose assigned boxes are all gone has no halt and no retry handle, and `--remove` is refused; name the escape.

**NOT READY**: P1-1.
