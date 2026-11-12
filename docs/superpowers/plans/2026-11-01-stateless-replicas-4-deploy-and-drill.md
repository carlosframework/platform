# Stateless replicas: deploys, visibility and dev drill Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Release once per instance/build attempt, swap copies in order, and prove two-box availability on dev.

**Architecture:** Extend the one-copy durable release result with a single outstanding box permit. Join the hub live table into copy views, target commands to one copy, and activate replicas only in the final floor release.

**Tech Stack:** Go, existing release.Store compare-and-swap, console API, reverse HTTP/2 tunnels, systemd and cgroups on Linux.

**Spec:** `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md` (rev 2, approved 2026-11-01).

## Refresh 2026-11-11 (binding; overrides the task text below where they differ)

Plan 4 was written against main of 2026-11-01. It is refreshed here against main 5c9fc1c2. Region HA has moved since then: hadrain, harelease, hacache, §25 held requests, DR-5, the group roll verb and W6 ingress drain. So has 225c41d0 (#875). The full drift check is in the controller's `.superpowers/sdd/2026-11-01-stateless-replicas-4-deploy-and-drill/drift-report.md`. The rulings, numbered D1-D12:

- **D1, deploy IDs stay box-minted.** The coordinator box selects the ID with `FailureBook.ReplicaDeployID` (`internal/rollout/failures.go:1331`), as Plan 1 built it. There is no console `beginReplicaDeploy` allocator, so there is only one ID authority. A retry stays the existing explicit deploy or instances-retry action, which clears the book's selection.
- **D2, Task 1 extends the existing release record and does not add a second one.**
  - The new transitions are order, permit, ACK, done and halt. They go through a typed `provision.SetRecordReplicaDeploy(ctx, s, id, expectedRevision uint64, change replicas.DeployChange, now time.Time, proof ...SoleFleetBox)`.
  - That function keeps F8's `SoleFleetBox` re-check and the expected revision, matching `SetRecordReplicaRelease` (`internal/provision/replicadeploy.go:14`).
  - `ReplicaSwapActive` and `HaltRecordReplicaDeploy` (`internal/provision/replicaassignment.go:268-295`) stay the source of truth for an active step.
  - `POST .../release` (`internal/console/routedecls.go:422`) stays unchanged, for v0.34.x boxes at copies=1. A sibling `POST .../deploy` carries the swap transitions; only boxes at StatelessReplicasFloor call it.
  - Files added: `internal/console/replicacoordinator.go`, `internal/console/routedecls.go`, `internal/host/replicacoordinator.go`, `internal/activator/statelessrelease.go` and `internal/provision/replicaassignment.go`.
  - The worker's `Note(rec)` is fed from `RecordFactsOf`/`WithReplicaReleaseObservation` and the existing `CoordinationClient` tick. There is no new poller.
- **D3, Task 1 shrinks.** Plan 1 already built these, so they are not rebuilt:
  - the one-copy phases (pending, releasing, released, failed, unknown) and their replay and retake rules;
  - closing a dead term's releasing phase as unknown (`statelessrelease.go:91-99`);
  - commandless releases;
  - a retry getting a new ID.

  The task is the multi-box part: order, a single outstanding permit, ACK authentication by ActiveBox, and one path for promotion, rollback and first deploy.
- **D4, Task 2: a returning box's target.** For a record with `ReplicaAssignment`, a returning box takes its target from the record's `ReplicaDeploy`: the last released or done target. F10's local `committedGood` recovery (`internal/activator/rootfsrelease.go:1014`, `internal/activator/stateless.go:389`) applies only to records with no assignment. `TestReplicaReturnsAfterDeploy` covers both.
- **D5, Task 2: the HA start gates still apply.**
  - `ReplicaSwap` and the cold join go through `tenantStartRefusal`: W6 `TenantStartsClosed` (`internal/activator/group_admission.go:15`) and the §25 start fence. A refused start sends no ACK and grants no next permit, and a test case covers it.
  - The old generation's stop respects outstanding admission tickets (`handover.go:167`).
  - In the path list, "held" means hold-swap, not §25 held requests, and F10 recovery is added to that list.
  - Files added: `internal/activator/stateless.go`, `statelessrelease.go` and `group_admission.go`.
- **D6, Task 3.**
  - It also fixes F2: `carlos restart` refuses fleet instances.
  - `carlos console` lives in `interactive_cli.go:613`, which is added to Files.
  - The console reads Plan 3's snapshot socket `/run/carlos/.replicas/health.sock` (0700, agent uid). An explicit step decides that access: a group-readable mode, or a console-uid check per Plan 3's Q7.
  - `doorRefusal` literals are keyed, and every 503 carries `Retry-After`.
  - The docs say the edge page cache and purges are per copy.
  - The `docs/site/cli.md` edits must pass `go test ./internal/docsite`.
- **D7, Task 4 builds on 225c41d0.**
  - `sizeBoxes` already narrows to the placed fleets (`internal/console/policysize.go:96-186`). It now also reports `fleetOnly`, and only then is `fleetSizeRefusal` (the budget `max(0, total - max(1 GiB, total/8))`) chosen over the quarter rule.
  - The same predicate replaces `sizeRefusal` at `internal/console/replicaplacement.go:151`.
  - "Spare boxes" means every active roster row of the placed fleet, assigned or not (`policysize.go:154-166`).
  - Fleet tiers are refused for gVisor-family units (`internal/instancectl/gen.go:86`).
  - The create door has no size check today, so adding one there is new work in its create handler.
  - Index anchor `policysize.go:262` becomes `:339`.
  - First-user check: a t4g.xlarge fleet box (about 15.6 GiB reported) has a budget of about 13.6 GiB, so the 12g tier fits.
- **D8, follow-ups ride this branch.** They are the 11-04 smoke findings that matter for a first real user:
  - F11: about 4 s of 503s and a false "deploy stopped" log on the stateful-to-stateless switch;
  - F1b: no reason is shown for a stuck rollout;
  - F4: a region line appears on fleet creates;
  - F7: a premature "wake failed" line.

  Each is a small commit with a witness. They land after Task 3 and before Task 5.
- **D9, Task 5 publication judge.**
  - The judge is `replicaFloorJudge(ctx, channel string, cur *release.SystemPointer, target string) error`. It is called from both branches of `systemFloorSnapshot` (`internal/console/rootfsfloor.go:63-82`) and re-judged under the floor mutex, as `fleetFloorPublish` is. There is no override flag.
  - The copies door (`internal/console/appcopies.go:84`) takes the same mutex. The lock order is fleet, then replica, then regional.
  - Count admission already refuses copies above 1 below the floor (`appcopies.go:31-46,251-252`). The new work is the publication side and the root backstop.
  - Files added: `internal/console/hostactivation.go`, `apisystemupdate.go`, `fleetfloor.go` and `regionalfloor.go`.
  - The group roll verb joins the publication audit, with its exclusion reason written down.
- **D10, Task 5 root backstop.** `replicaFloorAllows` sits inside `activationRule` (`internal/host/systemapply.go:1336`), modelled on `errExecSandboxFloor`. W6's `refusalsBeforeDrain` (`:351`) therefore refuses before any load-balancer drain.
- **D11, region HA guards (8a3d302, 2026-11-11).**
  - Read region HA spec §25 and §7.5 first (`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, lines 1049-1340 and 341-384). §25.15 is binding where it differs.
  - The replica coordinator stays a record field and never becomes an HA `lock.json`.
  - Copies stay refused for HA records.
  - Any new S3 client in activator, console, edge or host uses `s3compat`.
  - Every task touching activator, edge or placement runs these locally, targeted, and CI runs them on the tip:
    - `go test ./internal/grouproll ./internal/grouprollaws -count=1`
    - `go test . -run 'TestRegionHA' -count=1`
- **D12, the drill.**
  - It is a live window booked with 8a3d302 on #421, one window at a time.
  - It hard-stops only a drill fleet box: the pre-approved 2x t4g.small fleet (P21), never an HA group member or a fixed HA box.
  - The candidate build may use v0.35.0 only as an untagged dev candidate. The public v0.35.0 is cut by 8a3d302 after v0.34.46 and follows the normal dev-first roll.
  - 8a3d302 also fixes `docs/region-ha-runbook.md:68`, whose `ha_floor` example reads v0.35.0.
### Refresh round 2: Astra plan review, round 1 (R1-R8; these amend D1-D12)

- **R1 (D1), one attempt per instance and build, across coordinators.**
  - `ReplicaDeployID` runs only after the box holds the coordinator term. Today it runs before acquisition (`internal/activator/stateless.go:405`, `statelessrelease.go:63`); that call moves.
  - It reconciles against the record before using its local book. If the record holds an attempt for the same incarnation and target that is not terminal, the box adopts that ID and overwrites its local selection. A local selection never wins over a durable attempt (today the local entry wins: `internal/rollout/failures.go:1341`).
  - An explicit retry becomes durable, console-side: the retry action writes `RetryOf: <failed ID>` on the record. The coordinator consumes it exactly once by writing a new pending attempt that carries `RetryOf`. A successor that sees `RetryOf` already consumed mints nothing.
  - Tests: two boxes with populated books; a coordinator change mid-attempt; a lost reply to the retry.
- **R2 (D2), the permit lives apart from the release phase.**
  - `ReplicaDeploy` gains a `Swap` sub-object: `Order`, `Completed`, `ActiveBox` and a permit revision. A permit stays unresolved from grant until a matching ACK, or until a halt that has proof the old generation stopped. A terminal release phase does not resolve it.
  - `ReplicaSwapActive` is redefined as "an unresolved permit exists", which now covers the halted case. `HaltRecordReplicaDeploy` keeps the permit unresolved.
  - Both writers (`/release` through `SetRecordReplicaRelease`, and `/deploy`) refuse a new ID while an unresolved permit exists.
  - `done` is terminal and allows a new attempt: `replicadeploy.go:51` gains `done`.
  - Tests: halt, then a new request, then the old box returns; two completed deploys in a row.
- **R3 (D4), last good survives repeated failures.**
  - The record keeps `LastGood`, the target of the last attempt whose release passed. It is written at the released transition and carried forward on every begin. Failed and unknown never clear it.
  - The adapters at `internal/console/replicacoordinator.go:188` and `internal/host/replicacoordinator.go:54` copy `LastGood` on a new ID. Today they drop `Previous` on a new ID.
  - A returning assigned box takes the attempt's target only when that release passed and the box is in `Completed`, or the deploy is `done`. Otherwise it takes `LastGood`. It never reruns a release, and never guesses from its own local state.
  - A halted swap after a passed release is a different state from an unknown release result: the release phase stays released and the swap is halted.
  - Tests: success, then failure, then failure, with stale local good state; a rollout halted partway.
- **R4 (D9), the copies door checks published pointers.** Under the floor mutex, the copies door checks the published system pointers, as the fleet-create barrier does (`internal/console/fleetfloor.go:139,179`), not only the console build and box heartbeats (`appcopies.go:243`). An unreadable pointer refuses. Tests: both serialized orders, with the heartbeats unchanged.
- **R5 (D10), the predicate runs at every activation step.**
  - `replicaFloorAllows` is checked early in `activationRule`, before any drain.
  - It is checked again at the commit step in `activationGuard` (`internal/host/systemapply.go:1231`), under its exclusion, and in forward recovery (`:2333`), whether or not a moves floor is armed.
  - The evidence it reads is this box's records with copies or retiring assignments. That evidence is read inside the same exclusion.
  - Tests: evidence changes after the early check; journal recovery.
- **R6 (D7, D9, D10), large sizes are floor-gated at copies=1 too.**
  - A fleet tier, or the relaxed budget, needs StatelessReplicasFloor on every possible destination whatever the copy count. The n==1 branch at `internal/console/replicaplacement.go:147` adds that floor when the size is a fleet tier.
  - The publication judge also refuses a below-floor target while any record, or any app's default size, uses a fleet tier.
  - Size-policy admission takes the same floor mutex.
  - The root backstop also refuses a candidate that does not know a size used on this box, because `SizedLimit` would silently fall back (`internal/activator/size.go:21`).
  - Tests: a single 12g copy; a default size set before any instance exists; scale-down from two copies.
- **R7 (D2), how committed transitions reach the worker.**
  - `Note(rec)` is fed by fanning out `ReconcileConfig.ReplicaObserved` (`internal/host/agent.go:3994`), keeping the placement worker's own observation, and by the existing fast tick (`:3234`).
  - `WithReplicaReleaseObservation` is per attempt only.
  - Test, through production wiring: a permit arrives while no launch attempt is running.
- **R8 (D5), admission tickets across an overlap.**
  - A ticket is tagged with the generation it selected at backend selection.
  - Retiring the old generation waits only for tickets that selected the old one. Successor traffic is never awaited, and there is no HA `BeginMove` barrier for replicas.
  - The retirement stop still goes through `swap.go:834`. The ACK follows the stop proof.
  - Test: one request is paused between admission and selection while successor requests keep arriving; retirement stays bounded, and the ACK comes only after the stop proof.

### Refresh round 3: Astra plan review, round 2 (R9-R13; refuse up front and enforce in one place)

Round 2 found the same fault families again. Under stopping rule 2, these rulings refuse up front or centralise the enforcement; they do not add more per-path cases.

- **R9 (R1), the durable attempt always wins.** The coordinator adopts the record's attempt ID in every phase: pending, releasing, released, failed, unknown or done. It mints a new ID only for a changed target or incarnation, or for an unconsumed durable `RetryOf`. The writer at `replicadeploy.go:51` enforces the same rule. Tests: takeover by a box with a populated book, after failed, after unknown and after done, with zero extra release commands.
- **R10 (R5), the root floor is armed and only ever moves forward.** The box does not judge live registry evidence at activation.
  - A durable root marker, "replica floor armed", is written once, before this box first projects anything that needs the floor: an assignment with copies above 1, a retiring assignment, or a fleet tier. It is written by the same root path that owns the existing moves floor (`rootMoves`, `readEffectiveMovesFloor`), and it is never cleared automatically.
  - `activationRule`, `activationGuard` and forward recovery refuse a candidate below StatelessReplicasFloor whenever the marker is armed. That marker is the only evidence the guards read, so a projection writer racing the guards cannot invalidate the check.
  - Tests: arm, then race a projection write after the final predicate, then attempt a downgrade, which is refused; journal recovery with the marker armed.
- **R11 (R4, R6), one console barrier for all replica policy.**
  - A single `replicaPolicyBarrier(ctx, need)` runs under the floor mutex. It checks the published system pointers (the `fleetfloor.go:139,179` pattern; an unreadable pointer refuses), the console build and the destination boxes.
  - Every door whose result needs StatelessReplicasFloor calls it: copies, size override, default size, create with a size, and placement when the size is a fleet tier. The publication judge takes the same mutex.
  - Tests: both orders, for copies 2 and for a 12g default, with the heartbeats unchanged.
- **R12 (R6), the relaxed budget is only for fleet tiers.** Existing named sizes (small to xlarge) keep the quarter rule everywhere, so an old binary still applies an existing name exactly as before. Only the new fleet tiers (6g and up) use `FleetMemoryBudget`, and only they need the floor. The first user is unaffected: xlarge, 2 GiB, already fits a t4g.xlarge under the quarter rule. Test: xlarge on a 7990 MiB fleet box is still refused by the quarter rule; 6g on a 16 GiB fleet box is allowed.
- **R13 (R3), copies above 1 need a durable baseline.**
  - The first begin after the upgrade turns a legacy same-incarnation `released` record into `LastGood`.
  - Raising copies above 1 is refused until the record holds `LastGood`, so a legacy record whose history is only failed or unknown must deploy successfully once first. That refusal uses a new SR-4 copy row: "deploy once, then set copies".
  - Tests: legacy released, then upgrade, then failure, then failure, then a returning box joins A; a legacy failed record refuses copies 2.
- **R14 (D2), parity.** `/deploy` is added to the coordinator row at `parity/parity.tsv:249`, and the parity docs and `internal/console/parity_test.go` stay green.

- **R15 (Paul, 2026-11-11, option A; replaces R10's separate marker): the replica floor is the third root protocol floor.**
  - It lives on the framework the moves and seeds floors already use (`internal/host/rootmovesfloor*.go`, `readRootProtocolBound`). Its exclusion, crash ordering, boot selector (`rootFloorBootCandidate`, `guardexec.go`) and recovery unit (`units/carlos-system-recover.service`) therefore enforce it, and nothing new is invented.
  - Arming is a single transaction under that exclusion. It checks that the installed executable is at or above StatelessReplicasFloor, writes the bound durably, and only then authorises the first projection that needs the floor: copies above 1, a retiring assignment or a fleet tier.
  - Tests:
    - starting unarmed, concurrent activation and arming, in both orders;
    - an armed bound, an unfinished journal and a below-floor `carlos.prev`, run through executable selection; that `.prev` is refused;
    - the existing `testRootProtocolFloorCrashes` extended to the third floor.
  - This closes Astra round 3's two P1s. Task 5 runs a root-scope census and a Fable review.

- **R16 (Paul, 2026-11-11, option B+ after a Fable 5.2 steer; supersedes R15, R10, D10, R5 and R6's root bullet): no box-side replica floor backstop.**
  - The root protocol floor framework engages only with a claims census (`internal/rootparticipation/production.go:78-82`). Claims are shelved, so real boxes take the legacy `/data/.moves` path and the recovery unit's shell clause, and A would have meant building that legacy path as well.
  - An old v0.34.x binary on a box with copies costs availability, not correctness:
    - an unpermitted swap;
    - a returning box using its local `committedGood`;
    - a 12g copy falling back to the build's tier.

    It cannot run a second release, because R9's writer rule binds old boxes too.
  - The console publication judge (D9, R4) and the single `replicaPolicyBarrier` (R11) remain.
  - R11 additionally counts a box as at StatelessReplicasFloor only when its heartbeat `prev_release` is at the floor too (or prev is "none"). That closes the one automatic path back to an old binary: a failed first apply restoring `carlos.prev`.
  - A manual root downgrade on a box with copies is not prevented. The Task 5 docs page says so.

- **R17 (Paul, 2026-11-11, after Fable 5.2's scope steer; the first user confirmed one instance per app, two copies, and xlarge as enough): v0.35.0 scope.**
  - **Kept:**
    - Task 2 in full.
    - Task 3's view only: `replicaViews`, the live "1 of 2" count and per-copy rows, plus one test that a run and a TTY start exactly once with two assigned boxes. Run pickup is already a single CAS (`internal/host/runs.go:224`), and attach is already single (`internal/console/apiinteractivebox.go:75`).
    - F11.
    - Task 5's publication judge and the copies-door barrier, with R4 and R16's `prev_release` rule, the docs page and `TestReplicaDrillAccounting`.
  - **The drill is trimmed to the spec's four items:**
    - the even spread;
    - a hard-stop with zero failed reads, "1 of 2", worker heartbeats and websocket reconnect;
    - the box returns and the spread evens again;
    - one good deploy under load (release once, swaps in order) and one failing release.

    Scale-down to 1 stays. The timing numbers (the 3 s view and the 5 s reconnect) are recorded as observations, because the spec says "within seconds". The drill reuses an existing rootfs Rails fixture if one fits.
  - **Deferred to a later release:**
    - Task 4 in full. R6, R11's size doors and R12 go with it; the barrier serves the copies door only.
    - Task 3's `--box` flag, signed target grants, and per-box logs and metrics.
    - F1b, F4 and F7.
    - F2, unless restart cycles both copies at once; that gets checked in Task 3.
  - The docs say to deploy apps one at a time.
  - Production scale (separate worker instances, copy counts well above 2, per-process sizes) is #892.

**Round limit.** This is the third and final plan round. If Astra's round 3 still finds a P1, the next step is to cut scope or ask Paul, not a fourth round.

- **Test patterns.** Each task's red run names only its new tests, because `TestReplica(Release.*|Deploy.*|OnlyOne.*)$` already matches about 20 passing Plan 1 tests.
- **Execution.** Opus implements; Astra reviews every task, and Fable is added for root, termination and the whole branch (Paul, 2026-11-08). Review rounds are capped at three.

## Global Constraints

- Copy: use the series copy deck, ids `SR-<plan>-C<nn>`, pending until Paul's copy review; apply edits verbatim before building strings. No em dashes; neutral shop/example.com names.
- Census in every root-scope task: `make census-card`, CLAIMS, `make census-propose NAME=<branch> CLAIMS=<file>`, independent reviewer on amadan #280. Maintain the separate record-write census.
- Verification: at most 10 mutations per task, only refusal/security/termination/lifecycle paths, each with targeted `-run`. Local tests once with `-count=1`, one touched-package `-race` run per plan; CI runs the full suite. Smoke real dev as soon as end-to-end behavior works.
- Cross-compile: `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`, `GOOS=linux GOARCH=arm64 go build ./...`. Linux code in `_linux.go`; default Go cache, disk scratch, cleanup.
- Requests: no new per-box/per-copy bucket polling. Use the index's existing reads/reports; one coordinator renewal per instance, zero bucket calls on requests/probes.
- Provider-neutral core: no AWS assumptions outside adapters.
- Floors: copies default 1; above 1 requires every fleet box and console at StatelessReplicasFloor. Unreadable evidence refuses. Do not release that floor before Plan 4 passes. Stateless launches require StatelessRuntimeFloor.
- Dev first: two-box dev fleet; the first user's fleet is outside scope. AGENTS.md scoped approval precedes shared-account infrastructure/machine changes, including the drill and cleanup.
- Read the index/spec rev 2. Additive wire fields; one host record, one copy per box; web/workers independent of coordination. Carry review history and stopping rules from AGENTS.md; land each plan only through reviewed, green amadan CI. This session commits plans without pushing.

## Review Focus

1. A coordinator can die after migrations commit but before success records: Task 1 `TestReplicaReleaseCoordinatorDiesBeforeCommit`.
2. A box absent during deploy can return on an obsolete build: Task 2 `TestReplicaReturnsAfterDeploy`.
3. A command or terminal must not start on every assigned box: Task 3 `TestReplicaRunAndTTYTargetOneBox`.
4. A live health answer and an old five-minute status report can disagree: Task 3 `TestReplicaVisibilityPrefersLiveHealth`.
5. A larger copy can make overlap exceed physical memory: Task 4 `TestFleetLargeSwapReservesHeadroom`.

---

### Task 1: Persist one release run and one outstanding swap permission

**Files:** Create `internal/replicas/deploy.go`, `internal/console/replicadeploy.go`, `internal/host/replicadeploy.go`; modify `internal/provision/replicadeploy.go`, `internal/console/authcli.go`, `internal/console/apicli.go`, `internal/console/confirm.go`, `internal/console/ladder.go`, `internal/console/deployments.go`, `internal/activator/coordinator.go`, `deploywatch.go`, `instances_cli.go`; test `internal/replicas/deploy_test.go`, `internal/provision/replicadeploy_test.go`, `internal/console/replicadeploy_test.go`, `internal/host/replicadeploy_test.go`.

**Interfaces:** Consumes Plans 1-3's release record, coordinator and current health. Produces index DeployChange and `replicas.NextDeploy(cur Deploy,change DeployChange,coordinator Coordinator,now time.Time) (Deploy,error)`; `provision.SetRecordReplicaDeploy(ctx context.Context,s release.Store,id replicas.Identity,change replicas.DeployChange,now time.Time) (*Record,error)`; `(*Server).handleReplicaDeploy(w http.ResponseWriter,r *http.Request)` at `POST /api/fleet/replicas/{account}/{app}/{host}/deploy`; `(*Server).beginReplicaDeploy(ctx context.Context,rec provision.Record,target replicas.Build,retry bool) (*provision.Record,error)`. Host defines `replicaDeployClient` with `Transition(context.Context,replicas.Identity,replicas.DeployChange) (provision.Record,error)` and `newReplicaDeployWorker(client replicaDeployClient,box string,svc *activator.Service) *replicaDeployWorker`. Its `(*replicaDeployWorker).Note(rec provision.Record)` and `.Pass(ctx context.Context)` use the existing record observation/tick, not their own poller.

- [ ] Write `TestReplicaReleaseCoordinatorDiesBeforeCommit`: persist releasing, execute migration side effect, lose term before success CAS; old copies keep old build, phase unknown is terminal, command does not restart on another box; explicit retry creates another ID and may repeat. `TestReplicaReleaseOncePerInstanceBuild` asserts two instances have two independent runs, two copies of one instance have one run, duplicate notification has zero extra runs, release-free binary has zero commands. `TestReplicaDeployTransitionCAS` rejects wrong id, target digest, term, lifetime, box, revision, illegal edge and late success; retry rereads all guards. `TestReplicaOnlyOneOutstandingPermit` randomizes duplicate/reordered/lost messages and crashes: `len(activePermits)<=1`, release not released implies `targetStarts==0`; only matching ACK clears ActiveBox. `TestReplicaDeployFailedRelease` asserts every copy remains old on nonzero exit, timeout, unreadable result or unproven stop.
  Assertion contract over fixture outputs for `TestReplicaReleaseCoordinatorDiesBeforeCommit`:
  ```go
  // TestReplicaReleaseCoordinatorDiesBeforeCommit
  if phase != "unknown" || automaticRuns != 1 || targetStarts != 0 { t.Fatal("unknown release was treated as success or retried") }
  ```
- [ ] Run `go test ./internal/replicas ./internal/provision ./internal/console ./internal/host -run 'TestReplica(Release.*|Deploy.*|OnlyOne.*)$' -count=1`; expect FAIL.
- [ ] Implement the typed transition table in the listed files. Use Coordinator's existing owner/auth/lifetime gate for releasing/released/failure/permit/done. A box ACK is authenticated as ActiveBox and matches the deploy revision; it cannot grant itself another permit or success. Store writes remain console-side under app/record locking, through typed provision methods; fleet workers report events through existing authenticated console transport. No new fleet bucket write permission is needed. Failed CAS responses are reconciled by idempotent reads of that same event, not by launching the command twice.
- [ ] Join promotion, rollback, first deployment, retry, web UI and direct-bucket observation to beginReplicaDeploy. New pointer/build creates a new ID once per host/lifetime; a duplicate pointer and ordinary restart do not. A retry of failed/unknown needs the existing explicit deploy/instances-retry action, which allocates a new ID even for the same build. Persist intent before serial notification and resume a committed intent whose notification failed. Pin target to canonical manifest digest; never derive success from GoodVersion or HTTP version alone. The coordinator uses current healthy assigned copies for sorted Order, omits already-down boxes and includes itself in normal label order. An attempt with no healthy copy may bootstrap its first copy only after the release passed; it is never reported as an availability-preserving rollout.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check phase-before-command, term/lifetime, digest, ACK ownership and active-permit exclusivity (5 checks).
- [ ] Census-card/CLAIMS/proposal, extend the record-write census and API lock witnesses, get independent #280 verdict.
- [ ] Commit `feat: coordinate fleet release and ordered copy swaps` with a body. All new status/retry/refusal text uses SR-4 rows.

### Task 2: Make every launch honor the release result and its box permission

**Files:** Create `internal/rollout/replicas.go`, `internal/activator/replicadeploy.go`; modify `internal/replicas/deploy.go`, `internal/rollout/manager.go`, `internal/rollout/scheduler.go`, `internal/rollout/wakeplan.go`, `internal/activator/swap.go`, `internal/activator/activator.go`, `internal/activator/rootfsrelease.go`, `internal/activator/rootfsworkers.go`, `internal/host/agent.go`, `internal/host/replicadeploy.go`; test `internal/rollout/replicas_test.go`, `internal/activator/replicadeploy_test.go`, `internal/host/replica_deploy_e2e_test.go`.

**Interfaces:** Consumes Task 1 committed Deploy and coordinator. Produces `(*replicas.Deploy).Allows(box,incarnation,manifestDigest string) bool`; `(*rollout.Manager).NoteReplicaDeploy(rec provision.Record)`; `(*activator.Service).SetReplicaDeploy(host string,deploy replicas.Deploy,box string)`; `(*activator.Service).ReplicaSwap(ctx context.Context,at activator.Attempt,deploy replicas.Deploy,box string,newest func(string) uint64) activator.SwapResult` (inside activator the types are unqualified). SetReplicaDeploy is an observed policy update, not a grant that substitutes for the root's existing launch gates.

- [ ] Write `TestReplicaOrderedOverlap`: A swaps, remains healthy on target through existing settle window, completes worker handover and proves old stopped, then B begins; no second release command. `TestReplicaReturnsAfterDeploy` crashes B before scheduling, deploys on A, returns B with stale installed/good state and asserts B cold-starts the committed target, zero extra migrations, no old+new local generation left running. `TestReplicaReturnDuringFailedRelease` keeps B on Previous and never target. `TestReplicaSwapUnknownHalts` drops an ACK or loses the active box during swap; no next permit until that exact success is recovered, otherwise halt and leave other serving copies. `TestReplicaOneSurvivorDeploy` switches that survivor alone; `TestReplicaWakeAndAdoptCannotBypassRelease` exercises planned/fallback/pinned/restart/held/recovery/ConvergeAdopted and cold-wake paths against absent, failed and unknown release state.
  Assertion contract over fixture outputs for `TestReplicaReturnsAfterDeploy`:
  ```go
  // TestReplicaReturnsAfterDeploy
  if returnedVersion != targetVersion || extraReleaseRuns != 0 || staleProcesses != 0 { t.Fatal("returning copy did not join committed target") }
  ```
- [ ] Run `go test ./internal/rollout ./internal/activator ./internal/host -run 'TestReplica(Ordered.*|Returns.*|ReturnDuring.*|Swap.*|OneSurvivor.*|WakeAndAdopt.*)$' -count=1`; expect FAIL.
- [ ] Implement the exact methods. Every path onto the target checks the committed release/deploy/lifetime and this box's permit; installing a pointer or repointing a symlink alone does not cycle the process. Suppress the local scheduler's ordinary parallel canary/cohort execution for set assignments, while preserving its generation gates, staged verification, first-wake outcome/failure book and stop proofs. ReplicaSwap uses existing overlap, never stop-then-start to force progress; incompatible release hold demand or app hold policy is refused before a replicated rollout. For a permitted target, suppress per-copy releaseInWake/releaseBeforeSwap only after matching the durable release success, not on Stateless alone.
- [ ] Only acknowledge after new web GET / health, normal settle window, worker handover and old generation proof. Failed successor keeps its incumbent and halts further permits. If a holder disappears during an active swap, preserve its outstanding step; do not infer termination from tunnel loss. A returning copy with a successful target but no scheduled active step must prove stale local generations stopped, then join that target; it cannot trigger another overlap/release. A deploy interrupted after some successful swaps resumes from durable Completed or halts, without rolling healthy targets back automatically. Existing copies keep serving through coordinator loss. A new deploy request waits for the previous active step to settle; superseding a pointer never creates two active steps.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check target gate at wake and swap, no per-copy release, ACK-after-proof, and uncertain-step retention (5 checks).
- [ ] Finish census-card/CLAIMS/proposal and independent root/termination review on #280.
- [ ] Commit `feat: enforce replica rollout permissions at launch` with a body. Smoke an authorized dev one-copy release success/failure with the exact binary now, before adding visibility.

### Task 3: Show each copy and target commands to one of them

**Files:** Create `internal/console/replicaview.go`, `instances_copies.go`; modify `internal/console/apiinstances.go`, `internal/console/apiinteractive.go`, `internal/console/apiinteractivebox.go`, `internal/console/apiruns.go`, `internal/console/templates/app_overview.html`, `internal/console/instances.go`, `internal/host/runs.go`, `internal/host/interactive.go`, `internal/host/runrelay.go`, `internal/host/logship.go`, `internal/host/metrics_probes.go`, `internal/interactive/interactive.go`, `internal/interactive/grant.go`, `internal/runs/runs.go`, `internal/provision/run.go`, `internal/provision/interactive.go`, `apimode.go`, `instances_cli.go`, `instances_rootfs.go`, `run.go`, `logs.go`, `docs/site/cli.md`; test `internal/console/replicaview_test.go`, `internal/host/replica_target_test.go`, `internal/interactive/replica_target_test.go`, `instances_copies_test.go`.

**Interfaces:** Produces `(*Server).replicaViews(ctx context.Context,recs []provision.Record) (map[string]replicas.Snapshot,error)`; `(*Server).chooseReplicaBox(ctx context.Context,rec provision.Record,want string) (string,*doorRefusal)`; `copyRows(rec apiInstanceRecord) []apiInstanceRecord` for printing only; add client `Box string` with `json:"-"` for rendered rows and `Copies []replicas.Copy` with `json:"copies,omitempty"` on the decoded host object. TargetBox on runs, Box on Open/Grant and record run/session target are added together. Existing run/session idempotency, permissions and audit interfaces retain their signatures; their typed transition payloads gain the target.

- [ ] Write `TestReplicaVisibilityPrefersLiveHealth`: status says two running, live hub says B down, both API and app show one of two; no hub reading gives unknown, never two healthy. Absent assignment slots appear as missing copy rows, not invented box labels; copies=1 legacy output keeps RUNTIME/WORKERS. `TestReplicaCopyListHasOneRowPerBox` asserts A and B rows have their own build/state/health/workers, API still has one host object and filters do not duplicate mutations. `TestReplicaRunAndTTYTargetOneBox` asserts automatic healthy selection executes once, --box selects that healthy assigned box, wrong fleet/nonmember/down target refuses, a move between selection and pickup refuses or expires rather than running elsewhere. `TestReplicaSignedTargetCannotChange` rejects altered grant targets and attach from another box; empty old grants remain single-copy-compatible. `TestReplicaLogsAndMetricsCarryBox` distinguishes matching process names on A/B and excludes another account's copies.
  Assertion contract over fixture outputs for `TestReplicaRunAndTTYTargetOneBox`:
  ```go
  // TestReplicaRunAndTTYTargetOneBox
  if runStarts != 1 || ttyStarts != 1 || executorBox != selectedBox { t.Fatal("command targeting was not exclusive") }
  ```
- [ ] Run `go test ./internal/console ./internal/host ./internal/interactive ./internal/runs ./internal/provision . -run 'TestReplica(Visibility.*|CopyList.*|RunAndTTY.*|SignedTarget.*|LogsAndMetrics.*)$' -count=1`; expect FAIL.
- [ ] Implement these interfaces on API reads using Plan 3's private Unix snapshot socket. Join by account/app/host/lifetime and assignment revision; no new bucket cadence. CLI expands Copies only for rendering, preserving host-based set/delete semantics and existing RUNTIME/WORKERS columns. App running count uses Desired minus the missing/unhealthy entries, not `len(Boxes)`. Logs/metrics use authenticated physical box label plus lifetime, never tenant-supplied process metadata. Keep normal historical batch/status paths.
- [ ] Add --box to carlos run, carlos run -it and carlos console. Pick a healthy copy when omitted (first sorted healthy label), persist the target before pickup and include it in signed session/run grants. Every assigned box sees the same record, but only the selected one can pick up/attach; RunState.Box still records the actual executor. Do not retry an accepted command on another box after ambiguous execution. Preserve CSRF/owner/fresh-auth ordering for UI, team/service scope, interactive opt-in, run key dedupe, quotas and pickup/expiry cleanup. New fields must survive ordinary record writers and participate in grant validation. Review SR-4 labels/help/status/docs before insertion.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check target signature/attach, pickup membership and account join (3 checks).
- [ ] Complete census-card/CLAIMS/proposal plus record-write inventory/lock witnesses for changed run/session transitions and independent #280 verdict.
- [ ] Commit `feat: expose replica health and command targeting` with a body. Dev smoke exact CLI/API binary for copy=1 list/run/-it/console/logs, before full two-copy activation.

### Task 4: Let a fleet copy use most of a box without weakening root limits

**Files:** Create `internal/console/replicasize.go`; modify `internal/replicas/placement.go`, `internal/console/replicaplacement.go`, `internal/cgroup/sizes.go`, `internal/cgroup/gen.go`, `internal/cgroup/strict_gen_linux.go`, `internal/apppolicy/apppolicy.go`, `internal/console/policysize.go`, `internal/console/apipolicy.go`, `internal/activator/size.go`, `internal/activator/swap.go`, `internal/host/headroom.go`, `internal/instancectl/gen.go`, `internal/instancectl/size.go`, `apps_policy.go`, `instances_cli.go`, `docs/site/cli.md`; test `internal/cgroup/sizes_test.go`, `internal/console/replicasize_test.go`, `internal/activator/replicasize_test.go`, `internal/host/replicasize_test.go`.

**Interfaces:** Produces `cgroup.FleetSize(name string) bool`; `fleetSizeRefusal(boxes []sizeBox,complete bool,size cgroup.Size) *doorRefusal`; `replicas.FleetMemoryBudget(totalBytes int64) int64`; `(*Service).fleetOverlapFits(ctx context.Context,rt registry.Route,next cgroup.Limit) error`; `(*instancectl.Server).fleetSizeAllowed(ctx context.Context,host string,size cgroup.Size) error` in `internal/instancectl/size.go`. Existing Sizes, SizeByName, SizedLimit, apppolicy validation and root named-limit contracts retain their signatures.

- [ ] Write `TestFleetSizeBounds`: add literal named sizes 6g=6 GiB, 12g=12 GiB, 24g=24 GiB, 48g=48 GiB, 96g=96 GiB and 192g=192 GiB; reserve max(1 GiB,total/8). An 8 GiB owned fleet box accepts 6g, refuses a limit above 7 GiB; exact boundary is allowed, one byte over refused, unknown/incomplete total fails closed. Mixed-size fleet checks the smallest eligible destination including spare boxes. New tiers and the relaxed bound require StatelessReplicasFloor on every destination and the console; v0.34.0 does not know these tiers. `TestSharedSizeQuarterUnchanged` keeps the existing quarter rule and refuses new fleet-only tiers on shared/platform/external routes. `TestFleetSizeRootValidator` accepts only named rows or sums for an authorized fleet instance, rejects arbitrary/overflowed agent memory numbers and fleet tiers on shared rows.
- [ ] Write `TestFleetLargeSwapReservesHeadroom`: two apps race an overlap on one box; atomically reserve additional physical headroom before spawning, at most one succeeds, refusal leaves incumbent serving and releases no else's reservation. A failed/new candidate OOM is contained to its generation. Test worker/release memory counted, total reserve retained, and reservations released only after termination proof; no live memory growth is attempted. `TestFleetLargePlacementFit` rejects a smaller spare for which this app's configured size does not fit and reports shortfall rather than shrinking the copy.
  Assertion contract over fixture outputs for `TestFleetLargeSwapReservesHeadroom`:
  ```go
  // TestFleetLargeSwapReservesHeadroom
  if admittedOverlaps != 1 || incumbentStops != 0 || reservedBytesAfterProof != 0 { t.Fatal("memory reservation escaped overlap lifecycle") }
  ```
- [ ] Run `go test ./internal/cgroup ./internal/apppolicy ./internal/console ./internal/activator ./internal/host -run 'Test(Fleet(Size.*|Large.*)|SharedSizeQuarterUnchanged)$' -count=1`; expect FAIL.
- [ ] Implement named rows only: CPUQuotaPercent is 1200, 2400, 4800, 9600, 19200 and 38400 respectively (xlarge's existing 200 percent per GiB); CPUWeight=200 and IOWeight=200 for each; memory is the literal tier value. Keep the table ordered and existing names/numbers unchanged. FleetMemoryBudget returns max(0,total-max(1GiB,total/8)); apply this instead of quarter only when every possible record placement is a known owned managed fleet. No records, mixed destinations or unresolved scope use the existing conservative rule and reject fleet-only names. Size increases remain next-start/next-swap memory changes, as today; CPU/IO behavior remains existing behavior.
- [ ] Carry the same size-fit predicate into Plan 2 placement and create/size/default-size doors, including every existing instance of an app. At root, derive fleet eligibility from the existing verified record/launch binding, not a request boolean. The named-table sum validator alone must not authorize fleet limits on shared boxes. Use existing box memory-pressure samples and one local reservation lock shared with ordinary overlap starts; reserve the successor's configured memory plus required release/worker budget before raising the parent. If insufficient physical headroom, leave the old build and report blocked, never force a hold swap. Keep reservations through unproven stops. No new bucket reads or unbounded root inputs.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check fleet eligibility, budget boundary, reservation-before-spawn and root named-limit gate (4 checks).
- [ ] Census-card/CLAIMS/proposal and independent root/resource review on #280.
- [ ] Commit `feat: add larger sizes for owned fleet copies` with a body. On authorized dev hardware with sufficient spare memory, smoke a next-swap size change and read back applied memory through API; a capacity refusal is evidence of the gate, not a successful large-size smoke.

### Task 5: Activate the release floor and run the two-box dev drill

**Files:** Modify `internal/console/rootfsfloor.go`, `internal/host/systemapply.go`, `internal/release/layoutintent.go`, `internal/console/appcopies.go`; test `internal/console/replicafloor_test.go`, `internal/host/replica_floor_test.go`; modify `docs/site/nav.json`; create `scripts/stateless-replicas-drill/main.go`, `scripts/stateless-replicas-drill/accounting_test.go`, `docs/superpowers/notes/stateless-replicas-dev-drill.md` during execution, plus reviewed `docs/site/stateless-replicas.md` and its navigation entry.

**Interfaces:** Consumes the complete series. Produces `(*Server).replicaFloorJudge(ctx context.Context,channel,target string) error`, invoked at final system publication under existing floor locking; root backstop `replicaFloorAllows(installed,candidate string,active bool) bool`. Drill `runDrill(ctx context.Context,cfg drillConfig) (drillReport,error)` is isolated tooling, never imported by root. Define `drillConfig{Console, Account, App, Host, Fleet, BoxA, BoxB, OutputDir string; Duration time.Duration; Rate int}` and `drillReport{Tip string; Samples, PreHeaderFailures, StreamCuts, ReleaseRuns int; ByBox map[string]int; MaxReconnect time.Duration; Ordered, Passed bool}` in its main.go. It reads authenticated CLI/API state and request records, and accepts an explicit operator action at hard-stop/return points rather than embedding provider credentials.

- [ ] Write `TestReplicaFloorCannotDowngradeActiveCopies`: copies>1 anywhere refuses a system target below v0.35.0, including first publish/downgrade race, copies=1 with multiple assigned or retiring boxes, and unreadable inventory; root refuses the same crossing. No generic override silently permits it. `TestReplicaFloorEnablesOnlyCompleteFleet` asserts old/missing/stale box or console refuses, every complete v0.35.0 box allows 2; count=1 changes no existing app. `TestReplicaDrillAccounting` checks deterministic sample data: pre-header failure is a failure, truncated stream is a separately reported cut, probe/warm-up traffic excluded and per-box/hub counts reconcile. Table errors cannot turn a missing sample into a pass.
  Assertion contract over fixture outputs for `TestReplicaDrillAccounting`:
  ```go
  // TestReplicaDrillAccounting
  if preHeaderFailures != 1 || streamCuts != 1 || probeRequests != 0 { t.Fatal("drill hid failures or counted probe traffic") }
  ```
- [ ] Run `go test ./internal/console ./internal/host ./scripts/stateless-replicas-drill -run 'TestReplica(Floor.*|DrillAccounting)$' -count=1`; expect FAIL.
- [ ] Implement floor enforcement and the drill contract. Audit system promote/rollback/update publication and root application, not only apps set. Preserve existing floor locks and ordering; under the same lock, active-copy creation and a below-floor publication cannot both pass. Add the docs page and CLI cross-links through copy review, covering external data, repeated migrations after unknown release result, per-instance release scope, no hub HA, one-copy hibernate, websocket reconnects, size headroom, and streamed-response cuts. Never tell the user to use a box command to complete a CLI operation.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Run `go test -race ./internal/replicas ./internal/provision ./internal/console ./internal/host ./internal/activator ./internal/rollout ./internal/interactive ./internal/runs ./internal/apppolicy ./internal/cgroup ./internal/instancectl ./internal/release . ./scripts/stateless-replicas-drill -run 'Test(Replica.*|Fleet.*|SharedSizeQuarterUnchanged)$' -count=1`; expect PASS, including the root size validator. Run `go test ./internal/docsite -count=1` for the changed page/navigation; expect PASS.
- [ ] Cross-compile all three targets; expect clean builds. Complete this task's census proposal, record #280 review and the complete branch review under the same round budget. Use amadan's full build/vet/test/gofmt gate on the final tip; no repeated local full suite.
- [ ] Commit `feat: gate replica activation and add the dev drill` with a body. Keep the Plan 4 branch open through the dev drill; no production infra changes are authorized.
- [ ] Prepare a concrete dev scope before live work: existing two dev boxes in separate availability zones, hub, account/region/domain, app/database/Redis and egress, exact hard-stop/start operations, expected traffic/cost/duration, credentials/permissions, restoration and cleanup. If no such sandbox scope was already authorized, get Paul's approval now. Use neutral shop/example.com fixture names; no tenant workloads. Stage a small Rails fixture with external Postgres/Redis, a worker that records heartbeats, repeat-safe release counter and Redis-backed websocket client. Do not create IAM/DNS/machines or databases without that explicit scope. Build an untagged dev candidate of the complete branch using reserved version v0.35.0, with its full git tip and artifact hash recorded separately. Install only within the approved dev scope using the existing deployment workflow; verify that exact candidate on hub/console and every dev fleet box, then set `carlos apps set shop --copies 2`.
- [ ] Run the actual drill for 10 minutes at 20 GET/s after readiness, bypassing cache with unique request ids. Spread must be 45%-55% to each box over at least 2,000 successes, corroborated by hub selected-box and box request records. Hard-stop one machine outright through the approved operator action; among requests with no response started, require zero failed reads after bounded retry, independently count every truncated stream. Live view must show 1 of 2 within 3 seconds, survivor worker heartbeats continue, websockets reconnect within 5 seconds, and no duplicate local copy appears. Restore the machine; require automatic readiness/traffic recovery within 180 seconds of its agent/tunnel becoming available and repeat the 45%-55% window. Also exercise one distinct spare box locally in integration tests; the live drill itself stays two boxes.
- [ ] Deploy a successful new build under load: release counter increments once per instance, per-box generation events prove strictly ordered overlap and no failed pre-header reads. Deploy a failing release: all copies keep old builds and target web never runs. Kill the coordinator during a release once: terminal unknown/failure, old builds serve, ordinary redeploy repeats safely with a new ID. Check run/TTY --box and automatic choice, per-copy list/build/workers and logs, plus scale-down to 1 and refusal of stateful/hibernate at 2. Save timestamped measurements, exact binary/build ids, API responses and all failures in the drill report. A failed assertion leaves activation acceptance incomplete; do not call the drill passed.
- [ ] Restore every stopped dev machine, return requested copy counts/settings to the approved scope's baseline, remove only this drill's fixture/data/scratch and stop load clients/watchers. Record any intentionally retained dev app per the approved scope. Commit reviewed evidence on this same branch with subject `test: record the two-box stateless replica drill` and a body. Describe the complete branch, include the census/independent verdict and drill, push to amadan, check green CI on its full tip, and squash-merge once with -expect. Read main CI. Only then cut the public v0.35.0 release through the existing workflow. Finish line: this plan merged with a passing drill and cleanup complete; the first user's production fleet stays outside scope.
