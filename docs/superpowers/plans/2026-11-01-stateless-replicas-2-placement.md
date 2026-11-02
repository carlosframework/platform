# Stateless replicas: fleet placement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Set an app-wide copy count and assign each instance to distinct eligible fleet boxes.

**Architecture:** Extend the existing fleet inventory and relabel pass with a set assignment. Default to the existing single box; compile and test multi-copy placement while its release floor remains unreleased.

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

1. App instances can use different channels/builds: Task 1 `TestCopiesApplyToEveryInstance`.
2. Concurrent create, channel change and copies edits must not evade validation: Task 1 `TestCopiesAdmissionSerializesAppMutations`.
3. A recreated host must reject an old assignment CAS: Task 2 `TestReplicaAssignmentRejectsOldLifetime`.
4. Removing a copy must not give another reconciliation pass deletion authority: Task 2 `TestReplicaRemovalOnlyOwnsItsKindAndLifetime`.
5. A drained or detached fleet can become smaller than its desired count: Task 3 `TestReplicaDetachPreservesDesiredShortfall`.

---

### Task 1: Expose copies with one validation gate for every instance

**Files:** Create `internal/appconfig/copies.go`, `internal/console/appcopies.go`, `apps_copies.go`; modify `internal/appconfig/appconfig.go`, `internal/console/authcli.go`, `internal/console/apiinstances.go`, `internal/console/apicli.go`, `internal/console/apiship_rootfs.go`, `internal/console/rootfs.go`, `apps_swap.go`, `apimode.go`, `docs/site/cli.md`; test `internal/appconfig/copies_test.go`, `internal/console/appcopies_test.go`, `apps_copies_test.go`.

**Interfaces:** Consumes Plan 1 canonical storage mode and floors. Produces `appconfig.CopiesOf(m *Manifest) int`, `appconfig.SetCopies(ctx context.Context,s release.Store,acct,app string,n int) (int,error)`; `(*Server).handleAPICopies(w http.ResponseWriter,r *http.Request)` at `PUT /api/cli/apps/{account}/{app}/copies`, body `{copies: N}`, reply `{copies: N}`; `(*Server).copiesRefusal(ctx context.Context,acct *Account,app string,n int,target *release.Manifest) *doorRefusal`; `(*fleetView).replicasActive(consoleRelease string) bool`. Add AtReplicaFloor to fleetBoxView, derived from the same heartbeat join.

- [ ] Write `TestCopiesApplyToEveryInstance`: two host records on two channels both resolve `CopiesOf(default)==2`; each needs a verified stateless always-on serving/selected release, and one stateful host refuses the entire edit with zero config writes. A hold-policy or hold-demand build also refuses copies above 1 before any assignment changes. `TestCopiesDefaultsAndBounds`: no manifest/zero means 1; -1, 0, fractional JSON and overflow refused; 3 with two eligible boxes refused; a shared-region, HA, static, sidecar, service, external Addr/Addrs, in-flight import or move refuses copies>1. `TestCopiesReleaseFloorComplete` asserts an old, missing, unparseable, stale or unreadable box/console floor refuses, including a draining box still in the fleet roster. `TestCopiesAdmissionSerializesAppMutations` races create, channel/hold/rollback/ship and count edits; no committed count>1 may select a stateful or hibernating build. Concurrent app trash/recreate must reject the old admission.
  Assertion contract over fixture outputs for `TestCopiesApplyToEveryInstance`:
  ```go
  // TestCopiesApplyToEveryInstance
  if hostACopies != 2 || hostBCopies != 2 || statefulAdmissionWrites != 0 { t.Fatal("app count or admission was not applied to every host") }
  ```
- [ ] Run `go test ./internal/appconfig ./internal/console . -run 'TestCopies.*' -count=1`; expect FAIL.
- [ ] Implement the exact interfaces in their listed files. `carlos apps set shop --copies 2` uses API mode, supports its existing mutation-message flags, checks the echoed count, and never falls back to box/AWS access. Register with the same account/role permissions as apps set. Store only the count in the DEFAULT config bundle through the existing CAS path, preserving vars/secrets/swap/interactive. Serialize validation and publication with existing app locks/app mutation boundaries; use complete inventory, canonical manifests and one loadFleetView. Do not hold a new mutex while calling a helper that reacquires the same app lock.
- [ ] Put the same copiesRefusal at every actual publication door: ship a hibernating build while count>1 refuses; stateful ship may be retained as an artifact but cannot be selected by promote/deploy/rollback/hold/channel changes. Fresh instances inherit and validate the app count before record creation. Count increase checks eligible destinations, all fleet box versions and console version. Count decrease reports requested state while excess copies retire. Stateful/hibernate publication also checks each stored assignment: more than one Box or any Retiring entry blocks it even if app Copies is already 1. Switching storage modes requires count=1 and removal completion. SR-2 rows and the amended apps-set usage/help/doc examples pass copy review before writing.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check fleet floor, canonical manifest check and app serialization (3 checks).
- [ ] Make census-card/CLAIMS/proposal for appconfig/CLI/release/provision callers in root scope, update the record-write census where applicable, get #280 approval.
- [ ] Commit `feat: set app copy counts with fleet release gates` and a body. Real dev smoke: `--copies 1` succeeds and `--copies 2` refuses the unreleased floor, with no assignment change.

### Task 2: Store and reconcile one set assignment per instance

**Files:** Create `internal/replicas/placement.go`, `internal/provision/replicaassignment.go`, `internal/registry/replicas.go`; modify `internal/provision/provision.go`, `internal/provision/reconcile.go`, `internal/provision/forward.go`, `internal/provision/fleetbox.go`, `internal/registry/registry.go`, `internal/registry/forward.go`, `internal/registry/remote.go`, `internal/registry/remote_dispatch.go`, `internal/activator/wakeidentity.go`, `internal/activator/startrule.go`, `internal/host/fleetidentity.go`; tests `internal/replicas/placement_test.go`, `internal/provision/replicaassignment_test.go`, `internal/provision/replicas_test.go`, `internal/registry/replicas_test.go`, `internal/activator/stateless_assignment_test.go`.

**Interfaces:** Produces index Assignment and Expect; `provision.SetRecordReplicaAssignment(ctx context.Context,s release.Store,id replicas.Identity,want replicas.Expect,next replicas.Assignment) (*Record,error)`; `(*replicas.Assignment).Contains(box string) bool`; `replicas.ValidateAssignment(a Assignment) error`; `(*registry.Registry).SetReplicaAssignment(host,incarnation string,assignment replicas.Assignment,stateless bool) error`; `provision.RecordReplicaRetired(ctx context.Context,s release.Store,id replicas.Identity,revision uint64,box string) (*Record,error)`. Uses existing RouteFor/Reconcile signatures and lifetime judging. Add `replicas.Candidate{Label string; Load int; Eligible bool}` and `replicas.Place(current Assignment,candidates []Candidate) (Assignment,error)`.

- [ ] Write `TestReplicaAssignmentCASAndShape`: sorted unique labels accepted; duplicates, too many labels, bad names, nonpositive Desired, unknown schema/state or revision rollback refused; same payload is a no-op. `TestReplicaAssignmentRejectsOldLifetime` races region movement, RecordSeq changes and delete/recreate; old expectation writes nothing after each CAS retry; Expect includes Region and RecordSeq, so an unchanged assignment revision cannot hide a region/channel edit. `TestReplicaReconcileMembership` asserts boxes A/B each mint one route from one record, C mints none; removed B retires only B's copy; a short assignment never duplicates A. `TestReplicaRemovalOnlyOwnsItsKindAndLifetime` retains sidecars, platform/canary rows and unrelated/recreated records. `TestReplicaScaleDownRequiresStopProof` keeps Retiring after lost/down reports, rejects stale proof and blocks a stateful publication until every removed box ACKs root termination proof. `TestReplicaForwardRemainsInert` exercises SQL migration, remote RPC roundtrip, PutForward, ForwardColumns/forbidden schema, inert checks and SetFleetBoxIf: replica set fields survive but no socket/DB/exec authority appears; binding stamps cannot collapse a set to one box.
  Assertion contract over fixture outputs for `TestReplicaAssignmentRejectsOldLifetime`:
  ```go
  // TestReplicaAssignmentRejectsOldLifetime
  if err == nil || !bytes.Equal(beforeRecord, afterRecord) { t.Fatal("stale assignment changed the recreated host") }
  ```
- [ ] Run `go test ./internal/replicas ./internal/provision ./internal/registry ./internal/activator ./internal/host -run 'TestReplica(Assignment.*|Reconcile.*|Removal.*|Forward.*)$' -count=1`; expect FAIL.
- [ ] Implement set membership on BOTH admission and removal in Reconcile. Assignment nil keeps the old FleetBox branch. Non-nil assignment is valid only for verified stateless managed fleet instances; protect malformed/unreadable observations rather than treating them as deletion evidence. SetRecordFleetBox and SetRecordRegion refuse incompatible single-label mutation of an active set; app placement changes must first converge copies to 1. Carry desired count/set/mode through SQL migrations, all row scanners, registry remote requests, RouteFor, convergeOwned and forwardRowFor/forwardCurrent. Classified declarative forward fields must be explicit, with all unrelated forbidden columns still zero.
- [ ] Recheck current set membership and lifetime immediately before local spawn/command pickup using the existing wake record recheck. Stateless generations bypass only the SQLite assignment/set-aside rule; a stale nonmember starts nothing. Preserve local DBs, workers' stop proofs, account/owner/refusal/sidecar gates and legacy empty-start protections. Do not make another box's route deletion authoritative.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check membership on admission/removal, lifetime CAS, current-row recheck and inert-forward validation (5 checks).
- [ ] Run census-card/CLAIMS/proposal and root review, extend record-write census for the typed writer and changed region/label writers, record #280 verdict.
- [ ] Commit `feat: reconcile stateless instance box sets` with a body.

### Task 3: Place, drain and replace copies without changing the requested count

**Files:** Create `internal/console/replicaplacement.go`; modify `internal/console/replicacoordinator.go`, `internal/provision/replicaassignment.go`, `internal/console/fleetbox.go`, `internal/console/fleetrelabel.go`, `internal/console/fleets.go`, `internal/host/fleetbind.go`; test `internal/console/replicaplacement_test.go`, `internal/host/replica_request_budget_test.go`.

**Interfaces:** Consumes Task 2 Place/SetRecordReplicaAssignment and Task 1 CopiesOf/gates. Produces `(*Server).placeReplicaRecord(ctx context.Context,rec provision.Record,v fleetView,n int) error` and `(*Server).reconcileReplicaFleet(ctx context.Context,fleet string,v fleetView,now time.Time) error`. Extend the coordinator API with the authenticated retired operation, validating Retiring membership and forwarding the proof to RecordReplicaRetired. Extend `host.FleetBinding` additively with `Boxes []string` / `boxes`, `Incarnation string` / `incarnation`, `AssignmentRevision uint64` / `assignment_revision`; one object per host. Legacy Box/BoundAt remain readable.

- [ ] Write `TestReplicaPlacementStableAndDistinct`: retain eligible assignments, add lowest-load eligible boxes with label tie-break, count load per copy, no rebalance while members remain eligible; reversed map/list ordering gives identical output. `TestReplicaPlacementLostAndReturning`: a failed/draining box is replaced by a distinct spare, otherwise removed from the live assignment and Desired stays 2; on return fill shortfall without intervention; no duplicate placement. `TestReplicaDetachPreservesDesiredShortfall` asserts explicit detach is allowed to leave desired=2 with one box, with a warning and truthful shortfall; no clamping. A new request to set copies=2 with only one eligible box still refuses. `TestReplicaIncompleteViewWritesNothing` covers missing pages, failed record GET, unknown floor and sidecar gate. `TestReplicaRequestBudget` compares first/steady/changed pass call traces to 1b: no extra periodic List/Get per copy, no binding object per copy and no noncoordinator write.
  Assertion contract over fixture outputs for `TestReplicaDetachPreservesDesiredShortfall`:
  ```go
  // TestReplicaDetachPreservesDesiredShortfall
  if desired != 2 || available != 1 || duplicateBoxes != 0 { t.Fatal("detach clamped or duplicated copies") }
  ```
- [ ] Run `go test ./internal/replicas ./internal/console ./internal/host -run 'TestReplica(Placement.*|Detach.*|IncompleteView.*|RequestBudget)$' -count=1`; expect FAIL.
- [ ] Implement the exact place/reconcile interfaces under the existing fleet lock, using fleetInventory's cached records and the current heartbeat/roster read. Reuse destinationFor's freshness, non-draining, label and rootfs floor/readiness checks, plus the existing named-size capacity check. Use StatelessRuntimeFloor for one copy and StatelessReplicasFloor for more than one; do not take the one-copy app down waiting for the future floor. Plan 4 replaces the fleet size bound. Count assigned copies in Load. Make movable accept stateless always-on binary managed instances; never unverified binaries, external processes, stateful always-on binaries or HA. Replica records bypass the single-label relabel loop. Reconcile only changed config/assignment records and retry incomplete writes on the existing pass; app count can commit before every record converges, and no new copy may start above the latest desired count. Existing excess copies are reported as stopping until proof completes.
- [ ] During scale-down, remove selected boxes from assignment first, retain them in Retiring, report existing removal/proof through the coordinator API, call RecordReplicaRetired only after proof, then mark convergence complete; retain the coordinator's box where eligible, otherwise transfer after its old authority ends. Freeze membership changes during an active swap; a loss halts that deploy and placement repairs afterward. The coordinator publishes the single set binding on membership change; hub reader validates key/lifetime/revision/current fleet ownership and ignores legacy single-box stamps for a set. Existing startup/OnWake paths still skip replica writes. Show shortfall/warning only through SR-2 reviewed rows.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Run `go test -race ./internal/appconfig ./internal/console ./internal/provision ./internal/registry ./internal/replicas ./internal/activator ./internal/host . -run 'Test(Copies.*|Replica.*)$' -count=1`; expect PASS.
- [ ] Cross-compile all three targets; expect clean builds.
- [ ] Census-card/CLAIMS/proposal plus record-write inventory and independent #280 verdict.
- [ ] Commit `feat: converge replica placement and fleet drains` with a body; describe/review/land the branch only on green CI. Dev smoke remains copies=1, including drain/replacement and API readback. Do not cut v0.35.0 or bypass the floor for the smoke.
