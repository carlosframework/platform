# Stateless replicas: single-copy runtime Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship a stateless app and run one copy with its workers, release hook and existing commands.

**Architecture:** Resolve storage mode from each chosen release identity. Keep coordination in an explicit lease that never owns serving processes, and retain all single-writer paths for stateful releases.

**Tech Stack:** Go, existing release.Store compare-and-swap, console API, reverse HTTP/2 tunnels, systemd and cgroups on Linux.

**Spec:** `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md` (rev 2, approved 2026-11-01).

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

1. An old manifest or re-ship must remain byte-compatible: Task 1 `TestStatelessManifestCompatibility`.
2. Coordinator loss during result publication must fence the old term: Task 2 `TestCoordinatorTermFencesLateResults`.
3. A stateless fallback must not inherit the failed target's mode: Task 3 `TestStatelessFallbackUsesOwnManifest`.
4. Escrow unavailable on a follower must not cause a fresh key mint: Task 3 `TestStatelessFollowerNeverMints`.
5. A binary resident must restart without requiring request traffic: Task 4 `TestStatelessBinaryResidentRestarts`.

---

### Task 1: Ship a storage declaration that survives every manifest reader

**Files:** Modify `internal/release/release.go`, `internal/release/rootfs.go`, `internal/release/rootfs_ship.go`, `internal/release/layoutintent.go`, `cli.go`, `ship_rootfs.go`, `ship_check.go`, `internal/console/apicli.go`, `internal/console/apiship_rootfs.go`, `docs/site/cli.md`; create `internal/release/stateless.go`, `ship_stateless.go`, `approved_stateless_replicas_copy_test.go`; test `internal/release/stateless_test.go`, `ship_stateless_test.go`, `internal/console/stateless_ship_test.go`.

**Interfaces:** Consumes `release.Manifest`, `release.StagedIdentity`, existing ship APIs. Produces `Manifest.Stateless`, the two floor constants from the index, `release.ValidateStateless(m *Manifest) error`, `release.CanonicalStateless(ctx context.Context, s Store, acct, app string, id StagedIdentity) (bool, error)`, and `shipStatelessRefusal(kind string, stateless bool) error`, and `release.CanonicalManifestDigest(ctx context.Context,s Store,acct,app,version string) (string,error)`.

- [ ] Write `TestStatelessManifestCompatibility`: `legacy.Stateless == false`; legacy marshal bytes unchanged; stateless survives Get/Ship/re-ship/stage/resign/rollback decoding; same-version re-ship with changed storage declaration conflicts. `TestShipStatelessKinds` asserts binary/rootfs accepted and static refused. `TestStatelessCheckEnvironment` asserts check's web, release and workers lack CARLOS_DB and its placeholder volume/file, including a user-supplied CARLOS_DB. Pin both floor strings in `TestStatelessFloorsArePinned`.
  Assertion contract over fixture outputs for `TestStatelessManifestCompatibility`:
  ```go
  // TestStatelessManifestCompatibility
  if legacy.Stateless || !bytes.Equal(oldJSON, legacyJSON) { t.Fatal("legacy manifest changed") }
  ```
- [ ] Run `go test ./internal/release ./internal/console . -run 'Test(StatelessManifestCompatibility|ShipStatelessKinds|StatelessCheckEnvironment|StatelessFloorsArePinned)$' -count=1`; expect FAIL for absent field/behavior.
- [ ] Implement the interfaces above. Pass `--stateless` through binary and rootfs direct/API ship, API echo, immutable manifest comparison and rootfs --check. Add `stateless bool` to rootfsShipOpts/builtRootfs and rootfsCheck's captured options. `CanonicalStateless` verifies the identity and canonical digest, as CanonicalDemand does; unreadable or mismatched bytes refuse, never default to stateful. Both hibernate combinations may ship at copies=1; multi-copy refusal belongs to Plan 2. Static releases cannot declare stateless.
- [ ] Add the copy gate using the existing rootfs deck parser pattern. `TestStatelessReplicaBuiltCopyIsApproved` requires every built SR id approved; `TestStatelessReplicaCopyIsApplied` checks exact file text; `TestStatelessReplicaCopyHasNoEmDash` covers the entire deck. Review SR-1 rows before adding any string; update CLI docs through that same review. Document that externally stored data and repeat-safe migrations are the app's responsibility.
- [ ] Re-run the targeted command; expect PASS.
- [ ] Run census-card/proposal for these root-scope edits and update any record-write census entries affected by the ship publication.
- [ ] Commit with subject `feat: declare stateless binary and rootfs releases` and a body. This commit is part of the Plan 1 branch, not a separately landed scaffold.

### Task 2: Give non-serving work its own fenced lease and durable release result

**Files:** Create `internal/replicas/types.go`, `internal/replicas/coordinator.go`, `internal/provision/replicacoordinator.go`, `internal/provision/replicadeploy.go`, `internal/console/replicacoordinator.go`, `internal/activator/coordinator.go`, `internal/host/replicacoordinator.go`; modify `internal/provision/provision.go`, `internal/console/authcli.go`, `internal/console/apiinteractivebox.go`, `internal/activator/rootfsrelease.go`, `internal/host/agent.go`, `internal/rollout/manager.go`, `internal/rollout/wakeplan.go`; test `internal/replicas/coordinator_test.go`, `internal/provision/replicacoordinator_test.go`, `internal/provision/replicadeploy_test.go`, `internal/console/replicacoordinator_test.go`, `internal/activator/coordinator_test.go`, `internal/host/replicacoordinator_test.go`, `internal/rollout/stateless_test.go`, and new `internal/provision/stateless_replicas_census_test.go`.

**Interfaces:** Produces index Identity, Build, Coordinator, CoordinatorReply, CoordinatorHeldError, Authority, CoordinatorChange, ReleaseChange and Deploy types; `provision.SetRecordCoordinator(ctx context.Context, s release.Store, id replicas.Identity, change replicas.CoordinatorChange, now time.Time) (*Record,error)`; `provision.SetRecordReplicaRelease(ctx context.Context, s release.Store, id replicas.Identity, expectedRevision uint64, next replicas.Deploy) (*Record,error)`; `(*Server).handleReplicaCoordinator(w http.ResponseWriter,r *http.Request)`; `activator.CoordinatorClient` with `Acquire(context.Context, replicas.Identity) (replicas.Authority,error)` and `ReleaseState(context.Context,replicas.Identity,replicas.ReleaseChange) (replicas.Deploy,error)`; `(*Server).handleReplicaRelease(w http.ResponseWriter,r *http.Request)` at `POST /api/fleet/replicas/{account}/{app}/{host}/release`; `(*Service).PrepareStatelessRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, deployID string) error`. Host's `newCoordinatorClient(store release.Store, consoleURL, fleet, box, token string) activator.CoordinatorClient` chooses trusted store or fleet API adapter.

- [ ] Write `TestCoordinatorTermFencesLateResults` with this assertion contract (test doubles supply the clock and two clients):
  ```go
  // A has expired; B acquired another term on the same lifetime.
  if oldTerm == newTerm || lateSuccessErr == nil || lateRenewErr == nil { t.Fatal("expired term remained authoritative") }
  if webStops != 0 || workerStops != 0 { t.Fatal("coordination stopped serving") }
  ```
  `TestCoordinatorCASRechecksLifetimeAndExpiry` asserts renew/release after recreate or boot change write nothing and a CAS retry cannot revive expiry. `TestReplicaReleaseUnknownStopsDeploy` asserts releasing persisted before exec; coordinator death leaves old build, zero automatic reruns; explicit new deploy ID runs again. `TestReplicaReleaseLostSuccessReply` asserts committed released is recovered without a second command. `TestReplicaCoordinatorFleetIsolation` rejects another fleet/account/box, an unassigned box, revoked tokens, malformed ids and payload identity spoofing with identical unauthorized responses. `TestReplicaReleaseFleetAPI` drives a complete one-copy release through the fleet API adapter and asserts zero direct fleet record-bucket writes.
- [ ] Run `go test ./internal/replicas ./internal/provision ./internal/console ./internal/activator ./internal/host -run 'Test(Coordinator.*|ReplicaRelease.*|ReplicaCoordinatorFleetIsolation)$' -count=1`; expect FAIL.
- [ ] Implement the exact index lease timing and API path. Use existing fleetIdentityOK, fleet credential headers and owner gates; register outside the human CLI routes. Keep typed writers under withRecordLock and the lifetime judge. Use `release.WithAppMutation` for trusted store writes. Validate every field preserved by unrelated writers; acquisition requires current assignment (legacy FleetBox for this plan). Authorize release transitions only for the current term and pinned target. Return remaining TTL, never accept client-supplied expiry. Renew only the coordinator; use returned expiry to suppress follower attempts on the existing agent tick. Close/release clients on shutdown. The release API uses this same fleet authentication/current-term gate and calls SetRecordReplicaRelease under the record lock; fleet clients never write the record bucket directly.
- [ ] Implement PrepareStatelessRelease through existing `runRelease` and its stop/proof machinery, replacing its serving-lease dependency with Authority. Persist pending/releasing before exec; publish released only after exit zero AND proof of termination while authority remains valid. Lost/failed/unknown never authorizes a target. Commandless binary/rootfs builds record released directly. The one-copy scheduler creates/reuses a durable deploy ID on a new selected build or explicit retry, including first wake; restarts reuse it. Wire this in `internal/rollout/manager.go` and `wakeplan.go` now, so this plan works without Plan 4. Existing released evidence returns before acquiring coordination; followers and serving requests never wait for that lease. Preserve stateful `releaseInWake` and `releaseBeforeSwap`. Bound a hook by existing process timeout and safety deadline; an unproven command retains its obligation and prevents a fresh release through expiry. Do not retry unknown automatically.
- [ ] Re-run the targeted tests; expect PASS.
- [ ] Mutation-check term comparison, lifetime comparison, releasing-before-exec, proof-before-success and the loss-stop gate (5 checks, each using its named test).
- [ ] Produce the census card/CLAIMS/proposal, add record-write census witnesses for both typed writers and API callsites, obtain the independent verdict on #280.
- [ ] Commit `feat: coordinate stateless release and secret work` with a body.

### Task 3: Run without SQLite and share the existing escrow safely

**Files:** Create `internal/activator/stateless.go`, `internal/activator/escrow_authority.go`; modify `internal/activator/activator.go`, `internal/activator/backend_exec.go`, `internal/activator/backend_rootfs.go`, `internal/activator/rootfs.go`, `internal/activator/rootfsenv.go`, `internal/activator/rootfs_service.go`, `internal/activator/rootfsworkers.go`, `internal/activator/startrule.go`, `internal/activator/escrow.go`, `internal/activator/generations.go`, `internal/registry/registry.go`, `internal/registry/remote.go`, `internal/registry/forward.go`, `internal/provision/reconcile.go`, `internal/host/fleetbind.go`, `internal/ops/litestream.go`; tests `internal/activator/stateless_test.go`, `internal/activator/stateless_escrow_test.go`, `internal/host/stateless_binding_test.go`, `internal/ops/stateless_test.go`.

**Interfaces:** Consumes Task 1 canonical declaration and Task 2 coordination. Produces `(*Service).doStatelessWake(ctx context.Context,e *actEntry,id release.StagedIdentity) (*wokenInstance,error)`; `(*ExecBackend).statelessLaunchEnv(ctx context.Context,rt registry.Route,id release.StagedIdentity) (map[string]string,instancekey.Layer,error)`; `(*ExecBackend).coordinationAuthority(host string) replicas.Authority`; `(*ExecBackend).statelessArgv(rt registry.Route,exe,sock string) []string`; `(*Service).statelessCurrent(ctx context.Context,rt registry.Route) error`; `Gen.Stateless` and the route projection in the index. Add the registry migration, scans, remote RPC encoding and forward-field classification for Stateless together.

- [ ] Write `TestStatelessWakeHasNoDatabaseWork` using the normal wake harness: `acquireCalls == 0`, `restoreCalls == 0`, `seedCalls == 0`, `replicateCalls == 0`, no placeholder, marker, assignment marker or DB file writes; web and every declared worker run. `TestStatelessFallbackUsesOwnManifest` covers both fallback directions and requires the fallback's own declaration, not the target's. `TestStatelessBinaryArguments` asserts socket retained and `--db` absent. `TestStatelessMovedBeforeSpawn` changes the record while coordination/release waits and asserts zero starts on the old box. `TestStatelessEveryEnvironment` checks web/release/worker/run/TTY and file-env overrides for absence of CARLOS_DB. `TestStatelessModeTransitionPreservesDatabase` snapshots DB/WAL/SHM/markers/replica bytes and asserts unchanged, with old mode stopped/proven before new start.
- [ ] Write `TestStatelessFollowerNeverMints`: absent secrets + absent escrow refuses cold start; existing escrow restores the identical trio and launch env; divergent local secret refuses; failed read refuses; failed publish holds first launch. `TestStatelessEscrowAuthorityLoss` asserts no publish/mint after Lost and no web/worker stop. `TestStatelessBindingOnlyCoordinator` asserts the single coordinator writes the existing binding key while OnWake/startup non-coordinators write nothing. `TestStatelessExcludedFromBoxLitestream` asserts no stateless DB enters generated box-wide replication config or database maintenance.
  Assertion contract over fixture outputs for `TestStatelessWakeHasNoDatabaseWork`:
  ```go
  // TestStatelessWakeHasNoDatabaseWork
  if acquireCalls != 0 || restoreCalls != 0 || seedCalls != 0 || replicateCalls != 0 { t.Fatal("stateless wake used database machinery") }
  ```
- [ ] Run `go test ./internal/activator ./internal/registry ./internal/provision ./internal/host ./internal/ops -run 'TestStateless.*' -count=1`; expect FAIL for SQLite calls/environment/lease ownership.
- [ ] Branch only after chosen identity, normal config/layout/fence/admission checks and staged verification, before serving Acquire. statelessCurrent reuses the current-record recheck from routeCurrentUnderLease immediately before launch, without taking a serving lease; a changed lifetime/label/config refuses. Carry storage mode on the actual generation and failed-wake cleanup, including fallback/pin/hold/respawn; no fake successful Lease or Rep. Separate local lifecycle watch from lease watch so workers, cmd/TTY ownership, swaps, stop obligations and cgroup proof remain enforced without a serving lease. Stateless skips replica-missing, placeholder, first-boot/assignment markers and restore/seed paths. Remove CARLOS_DB after all user env merges, not by assigning it empty. Binary argv omits --db. Find every reader of DBPath, replication status and the new route fields; prevent ops/maintenance from treating an unused old DB as active.
- [ ] Make escrow publish/mint consult the explicit authority only for stateless, with read-only follower restore. Keep all Durability 3a conflict, bucket-knowledge, keyless and first-launch protections. Coordinator binding publication reuses the existing key/read pass; startup and OnWake skip stateless rows. State changes signal existing reconcile, not another poll loop.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check only mode-source verification, no-database branching, escrow authority and stopped-before-transition (4 checks).
- [ ] Census-card/CLAIMS/proposal for all root-scope edits, record-write inventory if changed, independent #280 verdict.
- [ ] Commit `feat: run stateless instances without a serving lease` with a body.

### Task 4: Finish the single-copy slice on a dev box

**Files:** Modify `internal/activator/rootfs_service.go`, `internal/activator/cmd.go`, `internal/activator/cmdunit.go`, `internal/host/runs.go`, `internal/host/interactive.go`, `internal/console/rootfs.go`; test `internal/activator/stateless_resident_test.go`, `internal/host/stateless_singlecopy_test.go`; create `docs/superpowers/notes/stateless-replicas-runtime-dev.md` as reviewed operator evidence during execution.

**Interfaces:** Consumes Task 3 mode and lifecycle ownership. Produces `statelessResident(rt registry.Route) bool`, used by existing residency/admission paths; existing public `Service.HoldsAwake(host string) bool`, command/session and worker interfaces keep their signatures.

- [ ] Write `TestStatelessBinaryResidentRestarts`: managed always-on binary is started proactively, exits, backs off and restarts with no request and no serving lease; hibernating binary stays asleep. `TestStatelessRunAndInteractive` asserts one run and one session execute, stop on local retirement/shutdown and retain existing authorization; coordinator loss does not terminate them. `TestStatelessWorkersFollowSwap` asserts workers run after web readiness, switch once and old workers are proven stopped. `TestStatefulLeasePathsUnchanged` asserts stateful still acquires/restores/replicates and stops on lease loss.
  Assertion contract over fixture outputs for `TestStatelessBinaryResidentRestarts`:
  ```go
  // TestStatelessBinaryResidentRestarts
  if starts != 2 || acquireCalls != 0 || requests != 0 { t.Fatal("binary residency required traffic or a lease") }
  ```
- [ ] Run `go test ./internal/activator ./internal/host ./internal/console -run 'Test(StatelessBinaryResidentRestarts|StatelessRunAndInteractive|StatelessWorkersFollowSwap|StatefulLeasePathsUnchanged)$' -count=1`; expect FAIL.
- [ ] Integrate stateless binary residency and lifecycle checks into the exact existing methods above. Remove no root admission, credential, quota, shutdown or proof gate. Keep hibernate allowed only at one copy and never wake it through probes.
- [ ] Re-run targeted tests; expect PASS. Run one touched-package race gate for the whole Plan 1 diff: `go test -race ./internal/replicas ./internal/activator ./internal/provision ./internal/registry ./internal/release ./internal/host ./internal/console ./internal/ops . -run 'Test(Stateless.*|Coordinator.*|ReplicaRelease.*|ReplicaCoordinator.*|StatefulLeasePathsUnchanged)$' -count=1`.
- [ ] Cross-compile all three targets; expect clean builds. Complete census and independent review for this task. Full gate runs in amadan CI, once per final tip.
- [ ] On an existing authorized dev box at v0.34.0, build with this branch's binary, ship `shop --stateless`, deploy and verify its exact version via GET. Exercise one Rails worker, one run, an interactive session, restart and a failed release. Demonstrate no DB file/CARLOS_DB/Litestream or serving lock, plus preserved old stateful bytes on a one-copy transition. Record command/version/result evidence. If the dev scope is not already authorized, prepare its exact resource/traffic/cost/cleanup scope for approval before live work.
- [ ]
- [ ] Commit `feat: complete single-copy stateless lifecycle` with a body, describe and review the complete branch, then land through green amadan CI. Finish line: the one-copy stateless app works on dev. Keep copies above 1 refused until v0.35.0.
