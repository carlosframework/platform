# Managed fleets 2a: provider-neutral core Implementation Plan

> **For agentic workers:** Follow the controller's execution contract task-by-task; implementers do not spawn subagents. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let an account member create, inspect and add managed fleet capacity through durable console operations, proven against fakes, with the production launch switch off until 2b.

**Architecture:** The console persists each operation before provider calls and reserves each box before launch; an add retry after failed preparation first persists a zero-box op, then prepares storage before reservation. A restartable worker advances each reservation using its frozen launch identity. Compute and fleet storage have separate provider-neutral interfaces; enrolment admits a fresh box into hostname history before activating its ordinary fleet token. Readiness reads enrolled-box heartbeats every 60 seconds and persists six named checks; production storage and router checks remain pending until 2b.

**Tech Stack:** Go, SQLite through the existing console store, registry migrations, conditional release-store writes, console API, `carlos` CLI, deterministic compute/storage fakes.

**Spec:** `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` §4 Phase 2, §§5–6 and §§8–9. Controller decisions: `/home/paulca/.cache/managed-fleets-2-notes/decisions.md`; recon: `/home/paulca/.cache/managed-fleets-2-notes/recon.md`. Source checked at `b7802fd840cb3485e104d00a9a3e614b62bd15a2`. The controller’s split, Phase 2 addendum, fix1-brief.md round-1 rulings, fix2-brief.md round-2 rulings and fix3-brief.md (Paul’s joining invariant) govern this plan; the later brief supersedes conflicting earlier decisions. The 1b ledger governs inherited placement and drain behavior.

## Global Constraints

- Commit subjects under 80 characters; body after a blank line.
- No tenant names; neutral examples (shop, example.com, production).
- Implementers mark/list draft member-facing strings as COPY and do not run copy review; the controller completes copy review before merge.
- Provider-neutral core: no AWS SDK import outside adapters; an import test enforces it.
- Request budget (spec §6): no new steady-state per-box store polling; worker idle = zero calls.
- A managed box runs no workloads until the console writes its ready.json after all six checks pass; 2a supplies the signal and fake proof, 2b must enforce the box-side joining marker before switch-on.
- Verification budget: mutation checks only on refusal, security, termination and lifecycle paths, at most ~10 per
  task, targeted -run; local runs once with -count=1 plus one -race; touched packages only (CI runs the full suite);
  activator/socket tests need TMPDIR=/tmp/k.XXXX (short path).
- Go: GOFLAGS=-buildvcs=false; leave GOCACHE default.
- Census: changes to authority/record-write inventories need make census-card / census-propose with an independent
  reviewer approval recorded on discussion #280 (see AGENTS.md); name which tasks touch census in each task.
- These are execution instructions. Drafting this plan runs no tests and makes no implementation changes.
- The short `/tmp/k.XXXX` exception is only for socket fixtures, tiny and removed by their owner. Everything else uses `$TMPDIR` or an owned disk cache directory.
- Existing fleets decode as BYO. Preserve wire compatibility, secrets-key fields, drain marks, ownership and revision semantics.
- Any account member may use managed create/add/show. Membership in another account grants no inspection or mutation authority.
- No live resources, AWS adapter, IAM edits, cloud-init script, key distribution or billing are implemented here.
- `enabled` defaults false. Missing providers also refuse new reservations. Production never substitutes a fake when a provider is missing.
- Disabling admission does not abandon already reserved work or its cleanup. Frozen reservations survive config removal and ceiling reductions.
- One branch (`managed-fleets-2a`), tasks committed in order, one squash merge at the end on Paul's go. Task 1 (BYO `show`) is first because it is useful on its own; it is not merged separately.
- The controller explicitly assigns switch-on to 2b's approved dev drill. Keep the fake launch feature off through 2a; do not claim the draft supplies a calendar date or authorization for that drill.
- Mark CLI help, errors, progress and docs strings COPY during implementation. This implementation plan contains contracts and COPY markers, not approved member copy. Implementers do not spawn subagents, post to #280, push, run CI or merge; the controller owns review, #280, push, CI and landing, with landing only on Paul's go.
- Each task's failing run and passing run are the TDD pair. Run the touched-package race check once after integration; do not repeat full suites locally between tasks.
- Review only security, cache, termination, storage and authority tasks individually; other tasks receive the whole-branch review. Follow the existing three-round budget and stop at the first round without P1.
- Rounds 1–3 findings and controller dispositions are recorded below. Carry that round history into subsequent review briefs; a filename change or a later task does not reset it.

## Review Focus

1. Enrolment replay and two simultaneous trades must yield at most one successful response and one active token; a lost response never authorizes a second trade. Task 7: `TestManagedEnrolReplayAndRace`.
2. Two accounts creating at the deployment ceiling must share one reservation transaction; neither a fleet mutex nor an account mutex is sufficient. Task 4: `TestManagedQuotaAcrossAccounts`.
3. A console crash after Launch succeeds but before `cloud_id` is persisted must recover by the frozen identity, without purchasing another box. Task 6: `TestManagedRestartAfterLaunchBeforeCloudID`.
4. An operator changes image, subnet, size mapping or ceiling during an operation; retries keep the original launch parameters and new reservations use the new config; existing request IDs always return their original op. Tasks 3–4 and 6: `TestManagedFrozenLaunchAcrossConfigChange`, `TestManagedFrozenLaunchRetryAcrossConfigChange`.
5. A fresh heartbeat still names the old release during a stable rollout; version stays pending until it equals the current verified stable pointer. Task 8: `TestManagedReadinessTracksStableRoll`.

6. A joining box owns no records and starts no instances until console-written ready.json; the drain blocks labelled placements only. Tasks 6–8 and 10: `TestManagedJoiningPlacement`, `TestManagedFailedEnrolledCleanup`.
7. Restart before dispatch reconstructs identical UserData; request retries after completion return the original batch. Tasks 4, 6, 9: `TestManagedRequestID`, `TestManagedRestartBeforeDispatch`.
8. Preparation deadlines, identity-mismatch hourly cleanup and closed-op add admission are durable. Tasks 5–6: `TestManagedPreparationDeadline`, `TestManagedIdentityCleanup`, `TestManagedPartialFailure`.
9. Atomic name claim precedes reservation; show stays SQL-only during open work. Tasks 5, 9–10: `TestManagedPrepareNameRace`, `TestManagedFollowStoreBudget`.
10. Publication may authorize work before console verification. Task 8: `TestManagedPublishDeadline` covers consumed publication with failed GET past the deadline and proven absence at the deadline; uncertain publication never revokes or terminates.
11. Fleet credentials are sealed, shared across enrolments and limited to two live keys. Tasks 2, 5, 7: `TestFleetStorageFakeRotation`, `TestManagedFleetCredentials`.

## File map and execution boundaries

| Area | Files | Responsibility |
|---|---|---|
| Read-only fleet view | `internal/console/managedview.go`, `fleets_managed.go` | Shared BYO/managed show contract; no provider calls |
| Compute | `internal/compute/provisioner.go`, `fake.go` | Identity, idempotent launch, discovery and checked termination |
| Fleet storage | `internal/fleetstore/provisioner.go`, `fake.go` | Fleet bucket and opaque credentials |
| Operator settings | `internal/console/managedconfig.go`, `system_managedfleets.go` | Validation, generation cache, system-only doors |
| Durable state | `internal/console/managedstore.go`, `internal/registry/fleets.go` | Operations, reservations, quota, managed discriminator |
| Preparation/history | `internal/console/managedhistory.go` | Storage preparation, examined targets, registry publication |
| Worker | `internal/console/managedworker.go` | Launch recovery, deadlines, cleanup, persisted progress |
| Enrolment | `internal/console/managedenrol.go` | One-time token, empty-directory evidence, ordinary token trade |
| Readiness | `internal/console/managedready.go` | Existing-signal observations, six checks, no added polling |
| Public operations | `internal/console/managedapi.go`, `apimode_managedfleets.go` | Create/add/show and CLI follow |
| Integration | `internal/console/managed_e2e_test.go`, `managedbudget_test.go` | Failure matrix and call counts |

Names below marked **new** are proposed interfaces, not claims that symbols already exist.
Existing signatures were rechecked in the checkout; source citations identify the baseline.
Storage belongs in `internal/fleetstore` (planner's choice): it keeps bucket credentials out of the reusable compute contract.
Use subnet choice by allocated box number from the configured list, frozen per reservation (round-1 ruling): a retry cannot drift to another subnet.
Use one serial worker per serving console (planner's choice), retaining conditional SQL transitions and the existing worker/lifetime admission gate.
There is no multi-console cloud lease protocol in this slice; deployment wiring must not start a second active managed worker against a different console DB.

### Task 1: Ship a useful BYO fleet show command

**Files:**
- Create: `internal/console/managedview.go`, `internal/console/managedview_test.go`.
- Create: `fleets_managed.go`, `fleets_managed_test.go`, `apimode_managedfleets.go`.
- Modify: `fleets.go`, `internal/console/authcli.go`, `docs/site/cli.md`.
- Existing seams: `internal/console/fleets.go:89,105,322`; `apimode.go:5064`; `fleets.go:120`.

**Interfaces:**
- Consumes existing `func (s *Server) apiFleet(w http.ResponseWriter, r *http.Request) (addr string, acct *Account, fleet *registry.Fleet, reg consoleRegistry, ok bool)`.
- Consumes existing `func fleetPath(a apiAcct, tail string) string`.
- New `func (s *Server) handleAPIFleetShow(w http.ResponseWriter, r *http.Request)`.
- New `type managedCheck struct { State, Reason string }`; state is `pending`, `pass` or `fail`.
- New `type fleetShowBox struct { Label, State, Version, LastError string; Checks map[string]managedCheck }`.
- New `type fleetShowOperation struct { ID, Kind, State, Outcome, Error string; Requested int }`.
- New `type fleetShowReply struct { Name string; Managed bool; Boxes []fleetShowBox; Operation *fleetShowOperation }`.
- New CLI mirror `apiFleetShowReply`, with matching JSON fields; CLI-local check/box/op types mirror the console contract without importing console.
- New `func (s *apiSession) showFleet(ctx context.Context, a apiAcct, name string) (apiFleetShowReply, error)`.
- New `func runFleetsShow(args []string)` and `func printFleetShow(w io.Writer, out apiFleetShowReply)`.

JSON keys are lower snake case, arrays are empty rather than null, and optional operation is omitted for BYO.
The route is `GET /api/cli/fleets/{account}/{fleet}`.
The view must not disclose buckets, tokens, credential bytes, launch blobs or provider output.
BYO reports the actual active/detached status and observed version; checks are empty, not six invented passes.
Task 1 implements BYO only, with today's request-local heartbeat reads and Managed=false; it does not depend on Task 4's registry discriminator or SQL schema. Task 9 adds managed progress, preparation failures and joining projection.

**Census/review:** Root CLI source changes require a root-read census card and independent envelope review. Console-only view changes do not create a root package; account access still belongs in security review.

- [ ] **Step 1: Write failing tests.**

```text
TestFleetShowBYO: GET owned production => 200; managed=false; operation absent;
  active and detached labels preserved; no token_hash in serialized JSON.
TestFleetShowMembership: owner and ordinary member => 200;
  another account and absent fleet => identical 404 body.
TestFleetsShowCLI: account selectors retained; output contains labels and versions;
  malformed response => error; no local registry or bucket fallback.
```

- [ ] **Step 2: Run the failing tests.**

Run `GOFLAGS=-buildvcs=false go test ./internal/console . -run 'TestFleetShow|TestFleetsShowCLI' -count=1`.
Expected: missing route/command/type fails these tests.
Use the CLI test environment helper and scratch working directory for subprocess cases.

- [ ] **Step 3: Implement the view and CLI renderer.**

Use the established account-membership and exact-account selector path.
Add `show` to `RunFleets`; add the API route through `cliRoute` with the existing user-only fleet role set.
Read registry identity and use request-local heartbeat data for BYO views.
Keep machine codes separate from COPY display labels.
Add a `fleets show` documentation heading and neutral BYO example.
Mark and list newly written member copy as COPY for the controller; do not run copy review.

- [ ] **Step 4: Run the same targeted command; expect PASS.**

Retain the cross-account response comparison, not merely status-code assertions.
Check CLI documentation coverage through the existing docsite gate when this task is integrated.

- [ ] **Step 5: Commit with subject `feat: show fleet boxes through the console API`.**

### Task 2: Establish compute/storage fakes and enforce the provider boundary

**Files:**
- Create: `internal/compute/provisioner.go`, `fake.go`, `fake_test.go`, `imports_test.go`.
- Create: `internal/fleetstore/provisioner.go`, `fake.go`, `fake_test.go`.
- No existing console file moves. The console package already imports the AWS SDK for unrelated features (Cost Explorer, CloudWatch, perf); extracting those is out of scope (controller ruling).

**Interfaces (new, exact controller contract):**

```go
type Identity struct{ Deployment, Fleet, Label, Operation string }
type LaunchSpec struct {
    Identity
    Region, InstanceType, Image, Subnet string
    SecurityGroups []string
    RootGB int
    UserData string
    ClientToken string
}
type State string
type Instance struct {
    CloudID, Region string
    Identity Identity
    State State
    Reason string
    LaunchedAt time.Time
}
type Provisioner interface {
    Launch(ctx context.Context, s LaunchSpec) (Instance, error)
    Find(ctx context.Context, region string, id Identity) ([]Instance, error)
    Terminate(ctx context.Context, region, cloudID string, want Identity) error
    ListDeployment(ctx context.Context, region, deployment string) ([]Instance, error)
    ConsoleOutput(ctx context.Context, region, cloudID string) (string, error)
}
```

`State` values: `pending`, `running`, `stopping`, `stopped`, `shutting-down`, `terminated`.
In `fleetstore`: `type Credentials struct { ID string; Secret []byte }`, `type FleetStorage struct { Bucket, Region string }`.
`type Provisioner interface { EnsureFleetStorage(ctx context.Context, fleet, region string) (FleetStorage, error); FleetCredentials(ctx context.Context, fleet string) (Credentials, error); RotateFleetCredentials(ctx context.Context, fleet, keep string) (Credentials, error) }`.
FleetCredentials does not promise recoverable secret bytes; console delivery uses its sealed copy.
RotateFleetCredentials mints a new key (secret revealed once), never reaps `keep`, and reaps other keys down to at most two live keys including `keep`. If the two live keys are `keep` and an unsealed orphan, reap the orphan before minting. ID is non-secret; Secret contains the opaque secret bytes.
If no sealed copy exists, the console passes the persisted delivered_key_id as `keep` to RotateFleetCredentials, seals Secret and persists ID, then uses it; `keep` is empty before any delivery.
A zero-value Credentials with empty ID and Secret is valid for a future profile adapter; no profile or IAM type enters either interface.
Both fake constructors are `NewFake() *Fake`; methods implement the respective interface.
Compute fake faults are configured before a test starts; all runtime state/counters use its mutex.
Expose `SetState(cloudID string, state State)` and `Calls() map[string]int` on the compute fake.
Fault fields: `LoseLaunchResponse bool`, `FailLaunch error`, `FailLaunchNumber int`, `InitialState State`, `TerminateIdentityMismatch bool`.
Use `ErrLaunchRejected` for a definite no-side-effect launch refusal; every unclassified error is ambiguous.
Use `ErrIdentityMismatch` for termination refusal; no matching effect is performed.

**Census/review:** New packages only; no authority change. No census delta expected unless a root envelope imports them.

- [ ] **Step 1: Write failing contract and boundary tests.**

```text
TestFakeClientToken: same token + identical spec => same CloudID;
  same fleet/label + different token => TWO instances; changed spec + same token => error.
TestFakeLostLaunchResponse: first call creates one instance and errors;
  Find with exact identity returns it, including after it becomes terminated.
TestFakeIdentityTerminate: change any Identity field => ErrIdentityMismatch, state unchanged.
TestFakeNthCapacityFailure: third launch rejected, first two retained, no third instance.
TestFleetStorageFake: same fleet/region => same bucket; distinct fleets isolated;
  opaque credentials not present in storage metadata; empty credentials supported.
TestFleetStorageFakeRotation: each minted secret is revealed once; FleetCredentials cannot recover it;
  rotations retain at most two live keys per fleet, always preserve keep, reap an unsealed orphan first, and never affect another fleet.
  Console-sealed multi-enrolment behavior is tested in Tasks 5/7 and integrated in Task 10.
TestFleetCredentialsDoubleLostRotation: deliver one key, then lose two consecutive rotations before sealing;
  pass delivered_key_id as keep both times; the delivered key remains live and at most two keys are live.
TestManagedCoreImports: direct imports in compute and fleetstore (all files, tests included) and in
  internal/console/managed*.go contain no AWS SDK (github.com/aws/...); a new managed*.go file is covered automatically.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/compute ./internal/fleetstore ./internal/console -run 'TestFake|TestFleetStorageFake|TestFleetCredentialsDoubleLostRotation|TestManagedCoreImports' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement contracts, fakes and the narrow adapter extraction.**

Keep identity matching exact; a different deployment never matches discovery.
The test parses files (go/parser) for direct imports; existing release/registry dependencies transitively use AWS and are not being rewritten here.
Port only small helpers from #183 after adapting them; never copy its fleet/label deduplication.

- [ ] **Step 4: Repeat the targeted command; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: compute and fleet storage interfaces with fakes`.**

### Task 3: Operator-only managed settings, refreshed by generation

**Files:**
- Create: `internal/console/managedconfig.go`, `managedconfig_test.go`, `system_managedfleets.go`, `system_managedfleets_test.go`.
- Modify: `internal/release/changeindex.go`, `changeindex_test.go`.
- Modify: `internal/console/{authcli.go,server.go}`, `cmd/console/main.go`, `system.go`, `docs/site/cli.md`.
- Create root `system_managedfleets.go`, `system_managedfleets_test.go`.
- Checked seams: `apisystemupdate.go:144,168`; `changeindex.go:54`; `changewatch.go:150`; `system.go:42,61`.

**Interfaces:**
- New `type managedConfig struct { Enabled bool; Ceiling, AccountLimit int; Regions map[string]managedRegion }` with the controller's snake-case JSON keys.
- New `type managedRegion struct { Image string; Subnets, SecurityGroups []string; RootGB int; Sizes map[string]string }`.
- New `type managedResolved struct { Generation uint64; Region, Size string; Launch compute.LaunchSpec }`.
- New `func validateManagedConfig(c managedConfig) error`.
- New `func (s *Server) refreshManagedConfig(ctx context.Context, generation uint64) error`.
- New `type managedConfigSnapshot struct { Config managedConfig; Generation uint64 }`; immutable deep copy.
- New pure package function `func resolveManagedConfig(snapshot managedConfigSnapshot, region, size string, boxNumber int) (managedResolved, error)`; resolves inside the reservation transaction after label allocation and carries the snapshot generation into the result.
- New handlers `handleAPISystemManagedGet` and `handleAPISystemManagedSet`, both `(w http.ResponseWriter, r *http.Request)`.
- Existing `func (s *Server) systemOperator(addr string) bool` is the exact normalized-address matcher.
- Existing `func (w *ChangeWatch) Gen(scope string) (gen uint64, ok bool)` supplies observed generations.
- Compare `watch.Gen(scope)` with the held generation on admission and each active worker pass; refresh once per generation. No callback or additional watch Poll. An unusable watch refuses new admission.

Document key and scope are both `system/managed-fleets.json`; scope equality applies only to that exact key.
GET/PUT `/api/cli/system/managed-fleets`; CLI `carlos system managed-fleets show` / `set --file f.json`.
Use a user principal plus `systemOperator`, not an account operator flag.
Do not accidentally inherit `apiSystemRoller`'s additional ops-owner exception: this door follows the controller's configured-system-operator requirement.
Missing object means disabled and zero capacity; malformed/unreadable config refuses admission.
Reject negative limits, nonpositive root size, empty region/image/subnet/SG/size entries and non-ARM size mappings.
Validate the complete instance type against an explicit ARM family allowlist, with letters + generation + g/gd/gn/gen suffix and a valid size after the dot. Include m7g, c7gd, c7gn, is4gen and r8g; reject unlisted families even if their spelling matches.
`account_limit=0` resolves to ceiling; otherwise both limits apply independently.
The cache stores a deep copy, generation and validity; never hand mutable maps/slices to a reservation.

**Census/review:** Configuration is an authority gate and cache. Change-index and root CLI envelopes need census; console's config cache needs security review even where outside root scope.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedConfigOperatorsOnly: listed system operator => GET/PUT allowed;
  ordinary member, account owner and unlisted ops owner => identical 404.
TestManagedConfigValidation: negative ceiling/account limit and x86 size => refusal;
  allowlisted m7g/c7gd/c7gn/is4gen/r8g examples accepted; unlisted lookalikes refused; unknown JSON fields refused; no write on failure.
TestManagedConfigGeneration: 1 or 100 boxes with same generation => one config GET;
  changed generation => one additional GET; same-generation calls => zero GETs.
TestManagedConfigUnavailable: absent => disabled; corrupt/unreadable => no admission;
  last good enabled value cannot authorize after a failed invalidation refresh.
TestManagedConfigWriteVisibility: successful PUT updates held config immediately;
  attempted stale If-Match cannot replace a newer operator setting.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console ./internal/release . -run 'TestManagedConfig|TestSystemManaged' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement validation, CAS write, generation observation and CLI.**

Integrate with the existing observed ChangeWatch stream; do not introduce a managed worker polling the config object or its own change-index timer.
If the existing watch is unavailable, refuse managed admission until initialized; never silently authorize from stale config.
At startup load once; after a local write refresh immediately even if the release store's best-effort generation bump fails.
For remotely observed generations, collapse concurrent refreshes into one read, and discard completion from an older generation.
Admission and active passes compare Gen to the held generation; no new callback, Poll or timer.
Require change-index support before enabling this feature through the operator door.
COPY: help, validation errors, enabled/disabled display and config conflict explanation.
Document both system subcommands in this task's merge.

- [ ] **Step 4: Repeat the targeted command; expect PASS, including exact GET counts.**
- [ ] **Step 5: Commit with subject `feat: configure managed fleets through the system API`.**

### Task 4: Reserve durable operations and enforce quotas atomically

**Files:**
- Create: `internal/console/managedstore.go`, `managedstore_test.go`.
- Modify: `internal/console/{store.go,alertseal.go}`, `internal/registry/fleets.go`, `internal/registry/fleets_test.go`.
- Inspect/update registry remote serialization consumers and schema census rows for the added field.
- Checked patterns: `billingstore.go:218`, `billingops.go:201`; console store connection setup at `store.go:99`.

**Interfaces (new):**
- `type managedOp struct { ID, RequestID, Account, Fleet, Kind, State, CreatedBy, Error, Region, Size string; Requested int; PreparationStartedAt, CreatedAt, UpdatedAt time.Time }`.
- `type managedBox struct { Fleet, Label, OpID, Account, Region, Size, ClientToken, CloudID, State, LastError, EnrolHash, ObservedVersion string; Launch compute.LaunchSpec; Checks map[string]managedCheck; EnrolExpires, ReadyAt, CreatedAt, UpdatedAt time.Time; DrainClearCompleted bool; LaunchStartedAt, TerminateAttemptedAt, TerminateSentAt, NextCleanupAt, LastHeartbeatAt time.Time; EnrolDrainStart int64; ConfigGeneration uint64; Storage fleetstore.FleetStorage }`.
- `type managedRequest struct { RequestID, Account, Fleet, Kind, Region, Size, CreatedBy string; Boxes int }`.
- `func (s *Store) ReserveManaged(ctx context.Context, req managedRequest, snapshot managedConfigSnapshot, deployment string, now time.Time, enrolHash func(clientToken string) (string, error)) (managedOp, []managedBox, bool, error)`; bool means returned existing op. Check request ID and open op before validating/resolving the snapshot; resolve per allocated label inside this transaction, freezing snapshot.Generation and the explicit stable deployment in ConfigGeneration and Identity.Deployment.
- `func deriveManagedEnrolToken(enrolKey []byte, clientToken string) (plaintext, hash string)`; HMAC derivation defined here and consumed in Task 7.
- `func (s *Store) ManagedWork(ctx context.Context) ([]managedOp, []managedBox, error)`.
- `func (s *Store) ManagedFleet(ctx context.Context, account, fleet string) ([]managedOp, []managedBox, error)`.
- `func (s *Store) AdvanceManagedBox(ctx context.Context, before, after managedBox) (bool, error)`; conditional old state/op/token/cloud ID, never blind last-writer-wins.
- `func (s *Store) FinishManagedOp(ctx context.Context, id string, now time.Time) error`.
- Add `Managed bool` to `registry.Fleet`; existing `CreateFleet(f Fleet) (created bool, err error)`, `GetFleet(name string) (*Fleet, error)` and `ListFleets() ([]Fleet, error)` keep their signatures.

Create the controller's tables plus `managed_ops.request_id TEXT NOT NULL` with UNIQUE(account, request_id), persisted requested region/size and `preparation_started_at`; add `managed_request_aliases` with UNIQUE(account, request_id), op ID and validated payload for every original or joined invocation, written in the same reservation transaction. Consult aliases before config/name/preparation checks, including after closure; include the partial unique index on `managed_ops(fleet) WHERE state='open'`.
`launch` contains the frozen LaunchSpec with `UserData` empty; no enrolment plaintext or unsealed credentials enter SQL. Store the current fleet credential in a fleet-scoped sealed BLOB (Task 5), never in launch metadata.
Persist additional immutable launch timing metadata in that JSON envelope: `launch_started_at` and `config_generation`; persist the `publishing` state for ready-object recovery, immutable `ready_at`, and `drain_clear_completed` for conditional drain-clear recovery, plus `enrol_drain_start` (Unix nanoseconds), `terminate_attempted_at` and `terminate_sent_at` bound to the exact cloud ID, `next_cleanup_at` and `last_heartbeat_at` as well; leave the public compute type unchanged.
Scan/write Region, Size and PreparationStartedAt on operations, and ReadyAt and ObservedVersion on boxes through every load/CAS path. ReadyAt is immutable once publishing starts; persist ObservedVersion with readiness observations for SQL-only show.
For an add after failed preparation, persist an open op with zero boxes, payload/alias and PreparationStartedAt. The worker prepares it, then quota-checks and allocates its complete batch in one SQL transaction; persist preparation/allocation failure on the op. Preparing zero-box ops are excluded from the all-boxes-finished rule.
`managed_ops.state` stays `open|done|failed`; `done-with-failures` is the response's derived outcome, not a fourth SQL state.
`managed_boxes` states are exactly `reserved|launching|booting|enrolled|publishing|ready|failed|terminating|terminated`.
Keep first error separately from subsequent cleanup detail in the structured checks/error rendering so cleanup does not erase cause.

Reserve under one pinned SQL connection using `BEGIN IMMEDIATE`, count and insert, then commit.
Count every row except `terminated`, including ready, failed and terminating, across the deployment and per account.
A count overflow or invalid request rolls back the entire batch; never reserve a prefix of N.
Select new `box-N` labels monotonically from all retained reservations and existing registry labels; never recycle a terminated label in 2a.
Client token is `hex(sha256(op_id+"/"+label))[:32]`, persisted with identity before Launch.
Require non-empty request_id matching `^[A-Za-z0-9_-]{22,64}$` on managed create/add; otherwise return 400 before any claim or reservation.
After authentication and request validation, first look up the (account, request_id) alias, before name claim or name-taken checks: identical parameters return that original op in any state; changed parameters conflict. Then compare an open operation's account/kind/count/region/size before resolving new config: identical request joins its frozen rows and atomically adds its request-ID/payload alias; different parameters return 409 and the owned open op ID.
Never return another account's operation ID on a global fleet-name collision.
A new invocation uses a new request ID: after completion create refuses an existing nonempty fleet; add starts a new batch.
Resolve each newly allocated box-N with subnet = subnets[N % len(subnets)]; freeze the result in its row. Joins work with a removed size or disabled feature.

**Census/review:** Registry schema, fleet writers, remote envelopes and authority inventories require census approval. Global quota concurrency and preserved ownership need independent review.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedMigration: reopen old DB twice; old fleets managed=false; secrets/drain fields unchanged.
TestManagedQuotaAcrossAccounts: two DB handles, ceiling=3, concurrent requests of 2;
  exactly one op and two reservations committed; other refused; provider calls=0.
TestManagedAccountQuota: global=10, account_limit=2; account cannot reserve third;
  another account can reserve; terminating/failed/ready rows still count.
TestManagedJoin: concurrent identical requests => same op, same N rows;
  different count/size/kind => 409; foreign account gets no op details.
TestManagedFrozenLaunchAcrossConfigChange: mutate original config slices/maps;
  persisted launch bytes, deployment identity and config generation unchanged; ClientToken stable across DB reopen.
TestManagedRequestID: empty, malformed, short or overlong ID => 400, no claim/reservation;
  create and add repeat after done/failed => original op, no new reservation;
  two different request IDs joining one op both replay it after closure/reopen;
  changed payload with either alias conflicts; another account cannot read it.
TestManagedJoinRemovedConfig: open op joins after size removal/disable; new request is refused.
TestManagedSubnetAllocation: allocated box numbers choose subnets[N % len(subnets)]; retries preserve bytes.
TestManagedTransitionCAS: stale prior state cannot overwrite ready/cloud identity;
  op region/size/preparation start and box ready_at/observed version survive scan/write and reopen.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console ./internal/registry -run 'TestManaged(Migration|Quota|AccountQuota|Join|RequestID|Subnet|Frozen|Transition)' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement migration and repository methods.**

Use the billing migration style, not its subscription lock as the quota lock.
Validate `Boxes > 0` before arithmetic; compare against remaining capacity without overflowing an int.
Within the transaction, generate random op IDs and stable client tokens, then persist only SHA-256 of the derived enrolment token.
Derive a 32-byte enrolment HMAC key with HKDF-SHA256, input keying material = the external 0600 connector seal key, nil salt, info/label = "managed-enrol".
Reuse the key file loaded by `openConnectorSeal` (`internal/console/alertseal.go:39,76` at b7802fd8); factor its validated load/create path to supply the same bytes to HKDF and AES-GCM without storing them in SQL. Do not use dbHandleSecret or keymail-sign.
Derive token = hex(HMAC-SHA256(enrolKey, "managed-enrol/"+client_token)). Before every launch/relaunch, require sha256(derived token) == enrol_hash; mismatch fails the box with reason "enrolment key changed" and makes no Launch call.
Do not keep a pending-delivery map or remint on restart. With the same external key and frozen client token, reconstruct identical UserData; key loss/replacement instead fails safely.
Make `UpsertFleet` preserve the managed discriminator on conflict; ordinary BYO writes cannot convert ownership or managed status.

- [ ] **Step 4: Repeat the targeted command; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: reserve managed boxes under deployment and account quotas`.**

### Task 5: Prepare fleet storage and admit managed history before publication

**Files:**
- Create: `internal/console/managedhistory.go`, `managedhistory_test.go`.
- Modify: `internal/console/{hostsused.go,fleets.go,managedstore.go,server.go,view.go}`.
- Modify: `internal/registry/{fleets.go,remote_dispatch.go}` and registry/interface/remote tests for conditional deletion and owned bucket updates.
- Checked seams: `hostsused.go:104,132,227,307`; `provision/hostsused.go:152,172`; `fleetowner.go:44,93`; `fleetfloor.go:240`.

**Interfaces:**
- Existing `provision.ReadHostsState(ctx context.Context, s release.Store) (provision.HostsState, string, error)`.
- Existing `provision.WriteHostsState(ctx context.Context, s release.Store, st provision.HostsState, ifMatch string) (string, error)`.
- Existing `func (s *Server) lockFleet(fleet string) (unlock func())` (`fleetbox.go:189`).
- Existing `func (s *Server) writeFleetOwner(ctx context.Context, f registry.Fleet) error`.
- New `func (s *Server) prepareManagedFleet(ctx context.Context, op managedOp, boxes []managedBox) error`.
- New `func (s *Server) admitManagedHistory(ctx context.Context, f registry.Fleet, label string) error`; caller holds fleet lock; empty label means fleet/bucket admission only.
- New server config fields `ManagedCompute compute.Provisioner`, `ManagedStorage fleetstore.Provisioner`, `ManagedDeployment string`.

For create, authenticate/validate and look up request_id first (Task 4), returning the original op even when closed; only a new request may atomically claim the name with `CreateFleet(registry.Fleet{Name: name, Managed: true, Account: account})`, then ReserveManaged.
BYO create uses the atomic insert (`registry/fleets.go:253`), not lockFleet; do not claim a shared BYO mutex.
An existing empty managed row owned by the same account with no boxes/ops permits an identical create to resume after a crash. A foreign or BYO row gets normal name-taken refusal.
Serialize managed admission/empty-row cleanup under lockFleet. If quota/disabled admission refuses, delete only the just-created empty managed row after checking no ops and no boxes.
Add a conditional registry deletion method `DeleteEmptyManagedFleet(name, account string) (bool, error)`; preserve account/managed identity and refuse nonempty rows. Keep the console no-ops check under the same managed admission lock.
Expose conditional deletion and an owned bucket-update method through consoleRegistry and remote dispatch in this task; preserve owner, Managed and secrets-key fields, and test local/remote parity and foreign/nonempty refusal.
Prepare storage idempotently, persist its bucket/region, admit history, update the owned registry bucket and write/verify owner. No launch precedes successful preparation.
`hostsTargetRefusal` (`hostsused.go:197`) keeps an unexamined fleet from taking data while history is active.
Add on a fleet whose preparation failed persists an open zero-box op with request payload/alias and PreparationStartedAt, then returns 202 without cloud calls. The worker discovers it and re-runs preparation with the same 30-minute deadline; retries/restarts never reset that start. After success, quota-check and allocate the op's boxes in one SQL transaction. No reservation or launch precedes preparation success; preparing zero-box ops cannot close as all-boxes-finished, and failure stays visible.
Add uses the existing bucket when one was persisted; otherwise recover preparation to establish it. Recheck provider output against the persisted bucket/region; refuse drift, never overwrite another owner.
Persist preparation_started_at before the first provider call; at 30 minutes fail the op and its unlaunched reservations without launching. Proven never-dispatched reservations become terminated and release quota.
Persist fleet-scoped non-secret `delivered_key_id` independently of the sealed credential, so losing the seal key cannot lose the key ID boxes use. Persist it before sending any enrolment response; never advance it for a rotation lost before sealing or delivery. If no sealed credential exists, call RotateFleetCredentials(ctx, fleet, delivered_key_id), seal Secret and persist ID before use. Reuse the persisted copy on ordinary retries and enrolments.
Reuse `openConnectorSeal`, `connectorSeal.Seal/Open` (`internal/console/alertseal.go:39,104,114`): AES-GCM, external 0600 key, only ciphertext for Secret in SQL, with non-secret ID alongside it. If created=true or Open fails for a fleet credential, call RotateFleetCredentials(ctx, fleet, delivered_key_id) and reseal/persist before use; unreadable/invalid key files still refuse safely.
A lost seal key also changes Task 4’s HKDF enrolment key: outstanding launches fail its hash comparison, never relaunch with changed UserData.
A crash before sealing may require another rotation; every retry preserves delivered_key_id and reaps an unsealed orphan first, retaining at most two live keys including the delivered key. No per-enrolment mint or bucket deletion in 2a.

On active history, CAS-union `fleet:<name>` into Examined and `bucket:<bucket>` into its FleetTargets.
For a nonempty label, also union `box:fleet/<fleet>/<label>` before its registry row becomes active.
Read fresh state on each CAS retry; preserve RegionTargets, unrelated fleets, Closed, reason and timestamps except the updated admission time.
A closed fleet is refused, never silently reopened.
Mode off skips admission with no error; incomplete/invalidated/unreadable history preserves the existing refusal behavior.
Do not set the cached `verified` flag true merely because this write succeeded; keep existing startup verification/latch semantics.
After successful CAS refresh the held history under its mutex; a concurrent invalidation must still win.
Lock order: fleet lock, then history mutex; never acquire a fleet lock while holding the history mutex.

**Census/review:** Registry deletion/bucket-update methods, remote envelopes and preserved fields need census changes and independent review. New history/owner-record writers are authority and record-write inventory changes. Include their production call sites and witness tests in the census review; console exclusion from root scope does not exempt the writer inventories.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedBornExamined: active history + prepared fleet => examined fleet and bucket;
  data-kind target/coverage gates pass once owner/storage preparation succeeds.
TestManagedHistoryBeforeRegistry: name claim survives crash before CAS but data admission refuses;
  CAS before bucket update/box insertion => retry idempotent, no active unexamined box.
TestManagedHistoryCASRace: another fleet/region admission wins first;
  retry preserves both admissions and Closed; no lost targets.
TestManagedHistoryModes: off => no write; closed/invalidated/unreadable => refusal;
  local latched invalidation cannot be cleared by admission.
TestManagedBYOBoundary: BYO still hits fleetGrowthRefusal;
  BYO add/rotate/detach API and page doors refuse a managed fleet; tag remains allowed; member drain of a joining box returns 409 (COPY), ready-box drain remains allowed.
TestManagedPrepareNameRace: BYO and managed race same name => one owner;
  no provider bucket prepared for a known foreign name; no owner overwrite;
  crash after claim before reservation resumes for same owner; foreign owner refused;
  rejected reservation deletes only its just-created empty row, never a row with boxes/ops.
TestManagedPreparationDeadline: persisted start +30m => failed op, zero launches, failure retained in SQL;
  restart does not reset deadline; owned/foreign show assertions are in Task 9.
TestManagedFleetCredentials: preparation retries mint once; SQL contains only sealed secret bytes and non-secret key IDs;
  restart opens same credential; repeated credential reads reuse it without minting; real enrolment assertions follow in Tasks 7/10.
TestManagedSealKeyLost: created=true or fleet credential Open failure => rotate, reseal, persist before use;
  at most two live keys; replacement seal key changes HKDF output, outstanding launch hash mismatch => no Launch.
TestManagedAddAfterPreparationFailure: persist open zero-box add op and alias before cloud calls (HTTP 202 tested in Task 9);
  restart discovers preparation with unchanged deadline; zero boxes do not finish the preparing op;
  timeout => visible failure, no new boxes/launches; success => atomic quota check and complete allocation against recovered bucket/owner.
TestManagedRegistryPreparationMethods: local/remote conditional deletion refuses foreign/nonempty rows;
  owned bucket update preserves owner, Managed and secrets-key fields through consoleRegistry.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManaged(Born|History|BYO|Prepare|Preparation|FleetCredentials|SealKeyLost|AddAfterPreparationFailure|RegistryPreparationMethods)' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement preparation and history admission.**

Keep existing fleet floor checks on managed creation; being born examined is not a release-floor bypass.
Use the provider only through `fleetstore.Provisioner`, and reapply history before a retry publishes missing registry state.
Guard BYO add-box, rotate-token and detach-box at API and HTML actions with `Fleet.Managed`; keep tags and ready-box drains allowed; under lockFleet refuse member drain of joining boxes with 409 (COPY), before any registry mutation. Apply the same guard at API and HTML doors.
The managed path does not call `fleetGrowthRefusal`; it supplies the stronger first-contact admission in Task 7.
COPY: preparation/refusal errors, with safe machine codes and no raw provider response.

- [ ] **Step 4: Repeat the targeted command; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: admit fresh managed fleets into hostname history`.**

### Task 6: Drive launch recovery and failure cleanup from durable state

**Files:**
- Create: `internal/console/managedworker.go`, `managedworker_test.go`.
- Modify: `internal/console/{server.go,managedstore.go,jobs.go,jobs_test.go}` and the existing claim-worker registration table.
- Modify: `cmd/console/main.go` beside the FleetRelabel startup at line 788.
- Checked pattern: `fleetrelabel.go:70,91` and `lifetimes_cutover.go:430`.

**Interfaces (new):**
- `func (s *Server) StartManagedFleets(ctx context.Context)`.
- `func (s *Server) RunManagedFleetsPass(ctx context.Context, now time.Time) error`.
- `func (s *Server) stepManagedBox(ctx context.Context, b managedBox, now time.Time) error`.
- `func (s *Server) wakeManagedFleets()`; coalesced in-memory notification after durable work commits.
- `func (s *Server) failManagedBox(ctx context.Context, b managedBox, reason string, now time.Time) error`.
- Temporary readiness is pending; Task 8 supplies the concrete checker. No task may mark ready from `running` alone.

Discover durable work once on startup, including zero-box preparing ops, failed ops with cleanup rows and closed ops with uncertain publishing rows. Prepare zero-box adds before atomically quota-checking and allocating their boxes (Tasks 4–5).
Use a 10-second tick for open launch work; when only cleanup or post-deadline uncertain publication remains, wake at its persisted hourly next_cleanup_at. Enrolled heartbeat checks run at most every 60 seconds.
When idle, a pass returns before SQL, release-store, registry, job bookkeeping or provider access.
Track work in memory after startup, with wake synchronization that cannot lose a commit racing the transition to sleep.
Read the DB again on an explicit wake; the list of work survives restart, not the timer.
Honor lifetime/claim mode admission as FleetRelabel does; do not bypass cutover by starting a bare unregistered goroutine.
Cancel the worker and outstanding calls with its parent context.

Before Launch, commit `launching`, the frozen identity/ClientToken and first-attempt time.
Set `enrol_expires=launch_started_at+30m`; use the same anchor for the 20-minute readiness deadline, never `updated_at`.
Call Launch with the frozen spec and deterministically reconstructed enrolment token in transient UserData.
Any ambiguous error or restart in launching first calls Find with all four identity fields and frozen region.
One matching instance is adopted; multiple matches are an invariant failure with no extra Launch and no arbitrary termination choice.
Retry Launch when Find returned a complete empty result; reconstruct the original complete request from durable state and the external HKDF key, checking the persisted enrol_hash before each launch/relaunch; keep ClientToken and bytes unchanged.
A definitively rejected launch records failed/terminated without a cloud instance; unclassified network errors do not establish absence.
Pending stays launching; running becomes booting; stopped/stopping/shutting-down are not successful or terminal observations.
A found cloud instance with mismatched identity/region is never adopted or terminated.

A restart before dispatch rebuilds byte-identical UserData, including the derived token, and retries with the same ClientToken; no remint or lost-transient uncertainty state.
Every provisioning state has a persisted deadline: reserved/zero-box preparation uses 30 minutes; launching/booting/enrolled use 20 minutes from launch_started_at. Publishing verifies at that 20-minute deadline; only proven unpublished fails into cleanup, while uncertain publication continues hourly. Retries never reset either anchor.
On failure persist cause before Terminate. Under lockFleet, revoke any enrolled box’s tunnel token with SetFleetBoxToken using a valid 64-lowercase-hex hash of a fresh discarded random token; keep its registry row for cleanup. Retry revocation after a crash/error before cleanup proceeds. Checked seam: `internal/registry/fleets.go:509,524` at b7802fd8 validates the hash and bumps rev. Automatic termination requires proof that the box was never authorized: without console-written ready.json it owns no records and runs no instances. LabelledAt is not a termination proof. Publishing uses create-only PUT then GET: absent means proven unpublished; present and matching means published, even if found late, so persist ready and clear the conditional drain, never terminate. Proven unpublished at the 20-minute deadline fails into normal cleanup. Failed GET or a mismatched object keeps publishing with durable `uncertain` reason visible in show, quota held, no revoke and no terminate; verify hourly after the deadline. An operator resolves a mismatched object (2d removal drains first). Ready rows, including drain-clear recovery, never enter failed-provisioning cleanup.
Transition to terminating and persist terminate_attempted_at bound to the exact cloud ID before calling `Terminate(..., want Identity)`. Persist terminate_sent_at only after acceptance.
Confirm termination by Find reporting terminated, or NotFound/complete Find absence for that exact cloud ID after its persisted attempt, including a lost Terminate response. A successful Terminate response alone never frees quota.
Identity mismatch records a safe error, stops fast retries and schedules hourly retry with persisted next_cleanup_at; quota stays held and show reports the reason.
Failed/terminating cleanup uses hourly back-off after the op closes; each attempt is bounded and retains quota until termination is established. Cleanup has no forced quota-release deadline.
Ready boxes are never cleanup targets merely because a sibling failed.
One finishing rule: exclude preparing zero-box ops; otherwise close an op when every box is ready with drain_clear_completed recorded, terminated, in cleanup (failed/terminating), or publishing with post-deadline uncertain verification scheduled hourly. All ready => done; some ready => done with failures; none ready => failed.
A closed op no longer blocks add; unresolved cleanup and uncertain publication still count against quota and are discovered on restart. Detach only after established termination.
Failure and cleanup never write ready.json. Only proven-unpublished publishing can fail into normal cleanup; uncertain or mismatched publication is never revoked, deleted or terminated automatically. For other cleanup, delete any ready object idempotently after established termination and before detach (also required of 2d removal); retry deletion failures before detach. This avoids leaving an obsolete authorization object; deleting it does not stop an already-ready box.

**Census/review:** Launch and termination authority, worker registration, registry detach and timing need independent review. Include newly changed root command envelopes and record-write witnesses in the census proposal.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedRestartAfterLaunchBeforeCloudID: persist launching, fake Launch succeeds,
  discard Server, reopen DB => Find adopts original CloudID; physical instances=1.
TestManagedAmbiguousLaunch: lost response => Find before any second Launch;
  every Launch uses byte-identical ClientToken and frozen parameters.
TestManagedFrozenLaunchRetryAcrossConfigChange: change image/subnet/type/SG/root/ceiling;
  old retry unchanged; new reservations use new config or refuse its limit.
TestManagedDeadline: unpublished launching/booting/enrolled at 19m59s pending, 20m failed cleanup; token expiry not extended;
  stopped and shutting-down never free quota; terminated observation does.
TestManagedIdentityCleanup: mismatched tags => no termination/detach, quota retained, visible error;
  no fast retry; retry at one hour, including after restart.
TestManagedAcceptedTerminateAbsent: persisted attempt for exact ID, lost Terminate response, then NotFound => terminated;
  crash before dispatch resumes cleanup; absence without an attempt or for a different ID never releases quota.
TestManagedFailedEnrolledCleanup: failed joining box never gets ready.json and runs no instances;
  old tunnel token refuses new connections after failure/restart; an existing tunnel lasts until termination;
  registry row retained with unusable hash;
  cleanup uses the joining invariant, not LabelledAt; ready siblings, including drain-clear recovery, never terminate;
  termination precedes idempotent ready-object deletion and detach; deletion failure retries without detach.
TestManagedPartialFailure: ready siblings untouched; failed Nth launch reported;
  op closes with ready/cleanup or post-deadline uncertain-publishing siblings; new add allowed subject to held quota;
  cleanup/verification continues hourly after closure and restart; preparing zero-box op stays open.
TestManagedEnrolKeyChanged: replace external key before first launch or relaunch => failed,
  reason="enrolment key changed", no Launch call; unchanged key preserves UserData.
TestManagedRestartBeforeDispatch: crash after launching commit, before dispatch; reopen and relaunch
  with identical UserData/ClientToken; exactly one physical instance, no lost token state.
TestManagedWorkerWakeAndStop: commit racing idle wakes; canceled worker exits;
  registered worker covered by startup wiring test.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console ./cmd/console -run 'TestManaged(Restart|Ambiguous|Frozen|Deadline|Identity|Partial|AcceptedTerminate|FailedEnrolled|EnrolKeyChanged|Worker)' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement the state machine and safe error projection.**

Use bounded per-call contexts and a fake clock; never sleep twenty minutes in tests.
Provider raw errors/UserData/ConsoleOutput must not enter logs or API text; persist a safe code and bounded redacted detail.
Routine 2a diagnostics are state/check/error evidence; raw bootstrap diagnostics are deferred to 2b/2c.
Do not call ListDeployment on this timer; the orphan sweep is 2d.
COPY: states, deadline and recovery messages; all logs remain secret-free.

- [ ] **Step 4: Repeat the targeted command; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: reconcile managed launches and identity-checked cleanup`.**

### Task 7: Trade a one-time enrolment token for a fleet identity

**Files:**
- Create: `internal/console/managedenrol.go`, `managedenrol_test.go`.
- Modify: `internal/console/{server.go,authcli.go,managedstore.go,managedhistory.go}`, `internal/registry/{fleets.go,remote_dispatch.go}`, their interface/remote tests and `consoleRegistry`.
- Checked seams: `fleets.go:154,133`; `registry/fleets.go:441,574`; `authcli.go:216,229,1177`.

**Interfaces (new unless marked existing):**
- `type managedEnrolRequest struct { Token string; DataDirEmpty bool; DataDirEntries int }` with `token`, `data_dir_empty`, `data_dir_entries` JSON keys.
- `type managedEnrolReply struct { Fleet, Label, TunnelURL, TunnelToken string; Credentials fleetstore.Credentials; Joining bool }` with snake-case JSON keys; `joining` is always true for managed enrolment in 2a.
- `func (s *Server) handleManagedEnrol(w http.ResponseWriter, r *http.Request)` at `POST /api/fleet/enrol`.
- `func (s *Server) enrolManagedBox(ctx context.Context, in managedEnrolRequest, now time.Time) (managedEnrolReply, error)`.
- Existing from Task 4: `func deriveManagedEnrolToken(enrolKey []byte, clientToken string) (plaintext, hash string)`; HMAC derivation, lowercase hex, SHA-256 of plaintext string.
- Existing `func mintFleetToken() (plaintext, hash string, err error)` is the ordinary tunnel-token issuer.
- Add durable `enrol_used_at INTEGER NOT NULL DEFAULT 0` to managed_boxes for single-use claim/recovery; no plaintext response column.
- Extend `managedBox` with `EnrolUsedAt time.Time`; include it in scan/CAS predicates, exclude from public views.
- Existing `SetFleetBoxDraining(fleet, label string, since int64) (int64, error)` (`registry/fleets.go:609`); no equivalent clear method exists.
- New `AddManagedFleetBox(b FleetBox, drainingSince int64) error`: registry transaction inserts the active row already drained, sharing SetFleetBoxDraining validation/revision semantics; add remote dispatch.
- New `ClearFleetBoxDraining(fleet, label string, expectedStart int64) (bool, error)`, including remote dispatch and console registry interface; require positive expectedStart and clear only where draining_since equals that persisted enrolment start, preserving LabelledAt and bumping rev only when changed. Existing SetFleetBoxDraining retains the first start (`registry/fleets.go:609–641`, checked at b7802fd8).

Register outside CLI-user auth, inside the normal request-size, recovery and lifetime-admission protections.
Authenticate solely by the presented one-time token, never by requested fleet/label/account fields.
Bound JSON to 4 KiB, require both attestation fields to be present, reject negative counts and extra fields.
Use `newRateLimiter` with 60 requests/minute per trusted `clientIP`, plus one deployment-wide 600/minute bucket; bound limiter key growth using the existing limiter behavior.
Unknown, expired and consumed tokens share one generic 403 COPY response; rate-limit denial is 429 with Retry-After.
Unknown tokens cannot select a reservation; compare only a hash, without logging body/token.
Expired means `now >= enrol_expires`; only launching/booting rows with an authorized Launch timestamp are eligible.

Within fleet lock: recheck token and box state, verify the empty-directory assertion, admit history, prepare the ordinary token hash, claim token durably, open sealed fleet credentials, insert active registry row and set its drain mark before releasing lockFleet, then persist enrolled before writing the response. Labelled placement takes the same lock, so it cannot observe the insertion without the mark. The drain does not prevent unlabelled work; the 2b joining marker does.
`data_dir_empty` must be true AND `data_dir_entries` zero. Otherwise persist failed with reason `data directory not empty`, invalidate the token and wake cleanup.
Do not admit a bucket/box history target for rejected nonempty data.
The SQL token claim is conditional on unused/hash/state and ensures only one process can win; a process mutex alone is not the replay guard.
A credential-fetch failure after the claim keeps the token consumed and fails the box into cleanup.
Credentials come from the current sealed fleet record after the claim wins; each successful response delivers the same current fleet credential, with non-secret ID and opaque Secret. Under the fleet lock, persist delivered_key_id = Credentials.ID before sending the response, so later rotations preserve that key even if the response is lost. No per-enrolment mint; secret bytes never enter SQL unsealed, logs or views.
The fleet history write precedes any active registry insertion.
Because console DB and registry are separate stores, this is a recoverable sequence, not a fictional cross-DB transaction.
On restart, claimed-but-not-enrolled fails into cleanup; never complete a trade or replay its response. A crash after enrolled but before response eventually hits the readiness deadline.
Never rotate or overwrite an existing unrelated registry row; no tunnel hash is saved in managed_boxes for crash completion.
Persist enrol_drain_start before AddManagedFleetBox and pass that exact start to insertion and every readiness clear, including after restart. Use AddManagedFleetBox for atomic insertion plus drain, so no partially inserted undrained row can survive a crash; ordinary SetFleetBoxDraining remains the drain-mark contract.
A failed response write does not unconsume the enrolment token.

**Census/review:** Public authentication, one-use CAS, history admission and active fleet-token writes are security/authority changes; require independent review and applicable writer/census records before merge.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedEnrolReplayAndRace: 20 parallel trades => exactly one 200;
  one tunnel hash installed; all other results generic 403; replay after restart => 403.
TestManagedEnrolInvalidTokens: unknown/expired/used have identical 403 body;
  exact expiry fails; neither SQL nor registry gains active authority.
TestManagedEnrolAttestation: missing flag/count, negative count => refused;
  false or positive count => failed, reason=data directory not empty, termination queued.
TestManagedEnrolHistoryOrdering: CAS conflict/error => no active row;
  successful trade records bucket and box coverage before active insertion; reply includes joining:true.
TestManagedEnrolCrash: crash after claim/before registry, after drained registry insert/before enrolled, and after enrolled/before response;
  restart never returns secret twice, never replaces another row, eventually cleans lost trade.
TestManagedEnrolSecrets: captured logs/progress/pages/SQL lack both plaintext tokens
  and credential bytes; only winning response contains ordinary token/credentials.
TestManagedEnrolLimiter: 61st same-IP request => 429; spoofed forwarding header cannot evade.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedEnrol' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement the door and claimed-trade cleanup.**

Use a unique index for nonempty enrolment hashes and conditional updates for claims.
Return `Cache-Control: no-store`; never put tokens in redirects or query strings.
Do not grant the ordinary fleet token system-operator rights or secrets-key replacement rights.
2b supplies box-side attestation and bootstrap; this slice tests the exact provider-neutral first-contact contract.
COPY: the generic refusal, invalid report and retry/cleanup explanations; preserve the controller's recorded nonempty-data reason.

- [ ] **Step 4: Repeat the targeted command; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: enrol managed boxes with single-use tokens`.**

### Task 8: Persist six readiness checks using existing observations

**Files:**
- Create: `internal/console/managedready.go`, `managedready_test.go`.
- Modify: `internal/console/{managedworker.go,managedstore.go,managedview.go}`; store scans/CAS persist observed version, immutable ReadyAt and uncertain publication reason/schedule.
- Modify the existing system-pointer observation path in `internal/console/apisystemupdate.go`.
- Checked source: `rootfs.go:281`, `fleetowner.go:93`, `reqmemo.go:197`, `remoteinstances.go:60`, `release/systempointer.go:259`.

**Interfaces:**
- New `func (s *Server) managedHeartbeat(ctx context.Context, fleet, label string) (*status.Box, error)`: one GET of `fleets/<fleet>/status/boxes/<label>.json` through the console's store (controller ruling: read directly while the box is enrolled-not-ready).
- New `func (s *Server) managedReadiness(ctx context.Context, b managedBox, now time.Time) (map[string]managedCheck, error)`.
- New test-injectable `type managedExtraChecks interface { Checks(context.Context, managedBox) (storage, router managedCheck, err error) }`.
- Existing `func boxRootfsReady(b status.Box) bool` checks the heartbeat metric.
- Existing `func fleetOwnerRecorded(ctx context.Context, st release.Store, key string, f registry.Fleet) (bool, error)` verifies owner identity.
- Existing `release.GetSystemPointer(ctx context.Context, s release.Store, pub ed25519.PublicKey, component, channel string) (*release.SystemPointer, string, error)` verifies the expected release pointer.

Persist exactly `registered`, `version`, `rootfs_ready`, `owner_record`, `storage`, `router_probe` in checks JSON.
Registered means active registry row for this reservation's label; heartbeat presence alone is insufficient.
Persist Metrics.Release as ObservedVersion with the checks for SQL-only show; Version compares Metrics.Release exactly with the deployment's current verified `router/stable` pointer's Current.Version.
Require a fresh matching fleet/label heartbeat and a complete observation; a missing/stale report or unreadable pointer yields pending.
Use `status.BoxStale` with the configured SnapshotPeriod for age; separately require GeneratedAt nonzero and no more than 2 minutes in the future, otherwise pending. The existing helper does not enforce that clock-skew guard; never substitute a rootfs version floor for equality.
Rootfs uses `boxRootfsReady` on that same fresh report.
Owner check uses FleetOwnerKey and `fleetOwnerRecorded`; it proves the owner record, not that the box consumed it.
Make one owner GET per box at the moment the other five checks would permit readiness; never memoize owner evidence.
Storage/router default to pending in production. Test fakes may pass them independently; a connected heartbeat is not a router probe or bucket proof.
Only all six current passes transition enrolled to publishing. Under lockFleet persist publishing and immutable ready_at. Write `fleets/<fleet>/boxes/<label>/ready.json` to the deployment store with exactly `{"fleet","label","ready_at","op"}` (reservation identity, persisted ready timestamp and operation ID). Write and verify the exact object before persisting ready; only then call ClearFleetBoxDraining with the persisted enrol_drain_start and record drain_clear_completed after the conditional attempt completes.
Use release.Store.Put with create-only semantics, then GET to verify the exact persisted object, including after conflict or an ambiguous write. Restart in publishing re-verifies; never regenerate ready_at. At any verification: absent = proven unpublished; present and matching this box/op and persisted ready_at = published. Published, even if found late, means persist ready and clear the conditional drain; never terminate.
At the 20-minute launch deadline, proven unpublished becomes failed into normal cleanup (token revoked, terminate). Uncertain verification (GET keeps failing) or a mismatched object stays publishing with a durable `uncertain` reason visible in show, quota held, no revoke and no terminate. After the deadline, persist hourly verification scheduling; the op may close around it as for hourly cleanup. An operator resolves a mismatched object; 2d removal drains first. Never overwrite or delete that object automatically.
Restart in ready with its enrolment drain still set re-clears it conditionally; ready never returns to failed provisioning.
Announce successful publication through s.bumpSerial; recovery may repeat the announcement. A lost bump is covered by 2b's joining-only 60-second backstop. The ready object is the authorization; the serial is only a wakeup.
Checked at b7802fd8: `internal/release/store.go:44–55` defines create-only Put and idempotent Delete; `internal/console/serialbump.go:32` announces writes. `internal/edge/storedoor.go:530–543` already grants aclRead for the authenticated box's own fleet prefix, including this key; no read-ACL expansion is needed.
A mismatched drain start is preserved, never cleared; a zero/already-cleared mark is an idempotent completion. Record completion of the conditional attempt so recovery cannot clear a later member drain.
ManagedWork includes publishing rows and ready rows whose drain_clear_completed is false; recover only these, never clear arbitrary ready-row drains. Before accepting a member drain under lockFleet, finish and record the ready row’s conditional drain clear so crash recovery cannot undo that member drain. Publishing rows retain the console joining projection and refuse member drains; that projection is not proof that the box has not consumed ready.json.
Include the registry clear method in Tasks 7–8 file changes, remote dispatch/interface and census review.

Controller ruling: while an operation is open, the worker reads each enrolled-not-ready box's own heartbeat object directly
(one GET per such box every 60 seconds, using persisted last_heartbeat_at) and the verified stable pointer at most once per due readiness pass. This is bounded by open
operations, not steady state, so §6 holds: once a box is ready or terminal the worker stops heartbeat reads; publishing recovery verifies until ready or proven-unpublished failure, hourly after the deadline while uncertain, including after op closure. An idle
worker reads nothing. No observation cache, no publication from page views or the relabel worker.
Labels are fleet-scoped by the key path, so identical labels in different fleets cannot match.
After a box reaches ready and its op settles, the worker stops describing it; ordinary existing health paths continue.

**Census/review:** Readiness-object publication and drain-clear authority require security review. If no root package changes, record no root-read delta; check authority/write inventories for transition writers.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedReadinessSixChecks: five passes plus one pending => enrolled;
  all six pass => publishing; verified ready.json => ready; persisted JSON contains all six keys.
TestManagedReadinessTracksStableRoll: heartbeat=v0.33.0, stable=v0.34.0 => pending;
  fresh heartbeat=v0.34.0 => pass; bad signature/missing stable => pending.
TestManagedReadinessStaleOrPartial: stale/missing/partial/wrong-fleet report => not ready;
  Metrics=nil or GeneratedAt=zero => pending; GeneratedAt=now+2m accepted if otherwise fresh;
  GeneratedAt>now+2m => pending, including the first instant past the boundary; test the separate age guard too.
TestManagedReadinessOwner: wrong account or fleet => fail; no replacement of owner record.
TestManagedReadinessDefaults: production extras absent => storage/router_probe pending;
  EC2 running plus Tunnel=connected cannot pass those checks.
TestManagedReadinessBudget: at most one heartbeat GET per enrolled box per 60s, including restart;
  at most one stable pointer GET per due pass; zero LISTs; one owner GET per box about to turn ready;
  ready/terminal boxes => zero heartbeat/owner reads; count publishing recovery GETs separately; no owner memo.
TestManagedJoiningPlacement: no ready.json until all six checks pass, even with a fresh heartbeat;
  joining drain excludes labelled placements only; failed boxes never receive ready.json;
  all six pass => exact ready.json written before drain clear, then labelled placement succeeds.
TestManagedReadinessDrainRecovery: crash in publishing before PUT, after PUT before ready is persisted,
  and after ready before drain clear => restart re-verifies publishing or re-clears ready conditionally;
  PUT failure stays publishing until the deadline; ready_at/op stay stable across retries;
  a different draining_since survives conditional clear; no cleanup of ready box;
  joining member drain => 409 without mutation; later member drain survives recovery and repeated readiness passes.
TestManagedPublishDeadline/published_window: PUT succeeds; fake box consumes ready.json and starts work;
  console GET fails through the 20-minute deadline => publishing, durable uncertain reason visible in show;
  no revoke/terminate/delete, quota held, op may close; restart retains hourly verification;
  next successful matching GET => ready and conditional drain clear, never terminate.
TestManagedPublishDeadline/unpublished_window: PUT fails; GET proves absent at the deadline =>
  failed normal cleanup, token revoked and termination attempted; quota held until terminated.
TestManagedPublishDeadline/mismatch: present mismatched object => publishing with uncertain reason;
  never overwrite, revoke or terminate; hourly verification after deadline survives closure/restart.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedReadiness|TestManagedJoiningPlacement|TestManagedPublishDeadline' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement readiness evaluation and the ready/drain transition.**

Persist ObservedVersion alongside checks when either changes; persist publication reason/schedule through the store CAS. Otherwise persist changes only when the check result changes, avoiding repeated SQLite progress writes with identical content.
COPY: check descriptions and stale/version/owner explanations, including "waiting for version X (running Y)"; keep exact current-stable equality and the 20-minute launch deadline.

- [ ] **Step 4: Repeat the targeted command; expect PASS with exact call counts.**
- [ ] **Step 5: Commit with subject `feat: gate managed readiness on six persisted checks`.**

### Task 9: Expose managed create/add and follow durable progress from the CLI

**Files:**
- Create: `internal/console/managedapi.go`, `managedapi_test.go`.
- Modify: `internal/console/{authcli.go,fleets.go,managedview.go}`.
- Modify: `fleets.go`, `fleets_managed.go`, `fleets_managed_test.go`, `apimode_managedfleets.go`, `docs/site/cli.md`.
- Existing CLI seams: `runFleetsCreate(args []string)` at `fleets.go:187`; `createFleet` at `apimode.go:5152`; existing BYO add at `apimode.go:5195` remains distinct.

**Interfaces (new):**
- `func (s *Server) handleAPIManagedFleetCreate(w http.ResponseWriter, r *http.Request)`.
- `func (s *Server) handleAPIManagedFleetAdd(w http.ResponseWriter, r *http.Request)`.
- `func (s *apiSession) createManagedFleet(ctx context.Context, a apiAcct, name, region, size, requestID string, boxes int) (apiFleetShowReply, error)`.
- `func (s *apiSession) addManagedFleetBoxes(ctx context.Context, a apiAcct, name, requestID string, boxes int) (apiFleetShowReply, error)`.
- `func (s *apiSession) followManagedFleet(ctx context.Context, a apiAcct, name string, w io.Writer) error`.
- Extend fleetShowOperation and its CLI mirror with `Plan *fleetShowPlan`, JSON `plan`; `type fleetShowPlan struct { Region, Size, InstanceType string; Boxes int }`, lower snake case. Derive the frozen region/size/type/count from retained reservations and requested metadata, never current config; no network/image/credential fields. A preparing zero-box op retains region/size/count and omits instance_type until allocation freezes it.
- New preview handler `handleAPIManagedFleetPlan(w http.ResponseWriter, r *http.Request)`; request has name/kind/region/size/boxes and request_id where available, reply has region/size/instance_type/boxes.

Keep POST `/api/cli/fleets/{account}/new`: discriminate `managed:true` and dispatch to the managed handler; BYO request shape remains valid.
Managed request is `{name,managed:true,region,size,boxes,request_id}`; reject a bucket field or member-selected image/network/type.
Preview is POST `/api/cli/fleets/{account}/managed-plan`, read-only after member authentication.
Before current-config resolution, preview checks the authenticated account/request-ID alias where supplied, then a matching owned open op, and returns its frozen summary. Payload conflicts are refused; disabled config or removed size cannot block a matching join/replay.
It exposes only member plan details, not image IDs/subnets/SGs or full operator config.
CLI prints the preview before the mutating POST, and the create reply carries the frozen plan actually reserved; the CLI prints it if it differs from the preview. No generation handshake (controller ruling).
An identical already-open request joins its frozen op even if config has since changed; CLI prints that existing operation's plan.
Add is POST `/api/cli/fleets/{account}/{fleet}/managed-boxes` with `{boxes,request_id}`. CLI generates a random request ID per invocation and reuses it on every POST retry, even after the op closes.
For 2a add inherits the fleet's creation region and named size from retained reservations, then resolves that size in current config; no implicit new region/size flag.
If the old size/region is removed, refuse new capacity while existing operations keep their snapshots.
Managed doors refuse BYO fleets; add-box/rotate-token/detach-box refuse managed fleets at API and page surfaces; tags and ready-box drains stay allowed; joining-box member drains return 409 (COPY) at API/page doors.

Authorization precedes existence details; preserve write/create budgets, fleet plan entitlement and normal account access rules.
No monthly charge or hourly compute billing is introduced in 2a; self-hosted without plan catalog is the acceptance environment.
Create/add persist synchronously and return 202 with a durable operation; neither waits for cloud calls. Add after failed preparation returns the zero-box open op (Tasks 4–5); its worker prepares, then quota-checks/allocates atomically.
Add the managed view deferred from Task 1 using Fleet.Managed and ManagedFleet: render ObservedVersion from SQL and enrolled-not-ready as joining despite its drain mark. Open-op show renders SQL reservations/checks only, including joining, failed/terminating rows and preparation failures; it performs no heartbeat/store reads. Authorization uses the early registry claim. Settled/BYO heartbeat columns retain request-local reads.
Uncertain publishing remains visible in SQL-only show even after op closure; it retains quota and hourly verification. Show returns latest op with open op preferred; never infer operation completion from missing heartbeat data.
Follow polls GET every two seconds while the op is open; its context is not the worker's context.
Ctrl-C stops only following and prints COPY guidance naming `carlos fleets show <name>`.
`show` follows an open op by default, printing changes; a settled fleet prints once.
A failed outcome returns nonzero while still reporting ready siblings and failed labels.

**Census/review:** Root CLI envelopes need census; account authorization and operation creation need independent security review. No direct AWS or box-local fallback is permitted.

- [ ] **Step 1: Write failing tests.**

```text
TestManagedAPIAnyMember: ordinary member create/add/show works; cross-account and absent => same 404.
TestManagedAPIIsolation: injected image/subnet/bucket/client token rejected;
  disabled/missing-provider => no op/reservations; BYO/managed wrong doors refused.
TestManagedAPIPreview: rendered region/size/type/N precedes POST; preview never reserves;
  a config change between preview and create => reply shows the reserved plan and the CLI prints the difference.
TestManagedAPIJoin: rerun open create/add => same op; changed N => 409 naming owned op;
  add after completion => fresh op and fresh labels, no recycled tokens.
TestManagedAPIRetryClosed: lost create/add response then completion before retry => same request ID returns original op, no second batch;
  create bypasses name-taken/claim and add bypasses fresh preparation/config checks on this lookup;
  a second invocation joined with a new ID also replays the same op after closure.
TestManagedAPIGuards: managed detach/add-box/rotate-token refused at API/page; tags and ready drains permitted;
  joining-box member drain => 409 (COPY), no mutation; invalid request_id => 400 before claim/reservation.
TestManagedCLIFollow: polls every 2s; interrupted CLI => operation continues;
  show reattaches after client restart; done-with-failures preserves successful boxes.
TestManagedCLIJoinRemovedConfig: preview joins owned open create/add after disable or size removal;
  lost POST retries directly with the same ID, without preview, even after completion.
TestManagedAPIAddPreparation: failed fleet preparation => 202 with durable zero-box op and no cloud calls;
  worker prepares then atomically allocates; failure remains visible to the owner.
TestManagedAPIShow: SQL-only managed states/checks/ObservedVersion, joining drain projection and preparation failure;
  foreign and absent responses identical; uncertain publishing visible after closure.
TestManagedCLISelectors: account/console selectors and exact sqid survive every poll;
  subprocess uses carlosTestEnv and scratch cwd, never real credentials/config.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console . -run 'TestManagedAPI|TestManagedCLI' -count=1`; expect FAIL.**
- [ ] **Step 3: Implement API and CLI orchestration.**

Do not expose compute.Find/ConsoleOutput through show; the worker persists the evidence the view needs.
On interrupted POST response, retry POST directly with the same request_id without repeating preview; return the original op even if it has already completed. A retry must reach this lookup before name claim/name-taken checks or preview/config/preparation failure can block it.
Include documentation headings for managed create, show and boxes add, with COPY-marked examples for controller review and partial-failure behavior.
Explain that the real adapter and complete readiness ship in 2b; do not publish commands for removal before 2d.
2a code stays neutral on credentials (opaque bytes); docs do not describe P1/P2 until 2b/2c ship them.

- [ ] **Step 4: Repeat the targeted command and the touched CLI documentation check; expect PASS.**
- [ ] **Step 5: Commit with subject `feat: create and follow managed fleet operations from the CLI`.**

### Task 10: Prove the failure matrix, request budget and merge gates

**Files:**
- Create: `internal/console/managed_e2e_test.go`, `managedbudget_test.go`.
- Modify only the task-owned tests/helpers needed to inject clocks, DB-close crash points and fake observations.
- Implementation-time artifacts: census claims/card/overlay and review brief following `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`; no such artifact is created by this draft.

**Interfaces:**
- Consume Tasks 1–9's real HTTP handlers, SQL persistence, registry and worker; fake only compute/storage, time, extra checks, published heartbeat observations and the deferred box joining behavior.
- Reconstruct Server from a reopened on-disk SQLite database for restart tests; do not reuse its in-memory work state.
- The fake box consumes joining:true into a persistent local marker; while marked, it owns neither labelled nor unlabelled records (statics included) and starts no instances. It removes the marker only after reading valid ready.json for its own fleet/label, then reconciles normally; console handlers and readiness persistence remain real.
- Preserve the fake provider's cloud resources across that reconstruction, as real cloud resources survive a console restart.
- Count all release.Store operations plus SQL entry calls and all five compute methods; reset only after explicit startup discovery/warming.
- Use the existing `countStore` pattern in `internal/console/fleetbox_test.go:325`, extending coverage to every method used by these tasks.

**Census/review:** Whole-branch review includes each changed root envelope, authority writer, cache and termination path. Apply P2 fixes without restarting review; review newly changed authority behavior within the same budget.

- [ ] **Step 1: Write failing end-to-end and budget tests.**

```text
TestManagedFleetFakeEndToEnd: member previews/creates three; worker prepares and launches;
  three one-time enrolments with joining:true; offer labelled, unlabelled and static records;
  fake boxes run nothing while marked, including across restart and missing/malformed/wrong-identity ready objects;
  publish fresh version/rootfs signals, pass fake storage/router; read console-written ready.json, remove markers, reconcile;
  all six checks persisted per box; GET and CLI agree; op done; no untracked resources.
TestManagedFailureMatrix/interrupted_create: disconnect after reservation commit;
  server worker finishes independently; retry joins; physical launches=requested count.
TestManagedFailureMatrix/restart: crash after launch before cloud ID save;
  reopen, Find original, enrol, ready; one cloud resource for each ClientToken.
TestManagedFailureMatrix/ambiguous: provider accepts and loses response;
  discovery precedes retry, no duplicate, original identity maintained.
TestManagedFailureMatrix/retry: concurrent identical API requests => one operation/batch.
TestManagedFailureMatrix/partial_capacity: Nth failure, others ready;
  failed instance cleaned if it exists, successful ones retained, outcome lists failure.
TestManagedFailureMatrix/quota: separate accounts and SQL handles race at ceiling;
  committed reservations never exceed global/account limits, including cleanup rows.
TestManagedIdleBudget: after startup with no work, 100 passes => SQL=0, store=0, compute=0.
TestManagedOpenBudget: calls concern only active reservations; ready/terminated => no Find and no heartbeat GET;
  no ListDeployment, no ConsoleOutput; config GET once/generation.
TestManagedFollowStoreBudget: 100 show/follow polls during an open op => zero store calls,
  even with enrolled boxes; preparation failure visible to owner, foreign account gets identical 404.
TestManagedSteadyBudget: 1, 10 and 100 ready managed boxes, no open op => worker adds zero store and compute calls.
TestFleetShowNoProviderCalls: real show/render => all five compute method counts zero.
TestManagedFleetCredentialsIntegration: multiple real one-time enrolments reuse the sealed current key with no provider minting.
TestManagedSecretSurfaces: unique sentinel secrets absent from API progress, logs, pages,
  DB files and serialized launch metadata; winning enrolment response is the only trade output.
```

- [ ] **Step 2: Run `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedFleetFakeEndToEnd|TestManagedFailureMatrix|TestManagedIdleBudget|TestManagedOpenBudget|TestManagedSteadyBudget|TestManagedFollowStoreBudget|TestManagedSecretSurfaces|TestFleetShowNoProviderCalls|TestManagedFleetCredentialsIntegration' -count=1`; expect FAIL for uncovered integration gaps.**
- [ ] **Step 3: Close integration gaps within the owning interfaces.**

Add at most about ten mutation checks per risky task, targeting only its refusal/security/termination/lifecycle assertions.
Examples: remove one identity check, omit a quota state, consume token after response, or accept five readiness passes; the corresponding targeted test must fail.
Do not mutation-test renderers or struct mirrors.
Keep real bootstrap, credential isolation and live serving claims out of this fake-only acceptance report.
Assert hourly cleanup and uncertain publication remain visible and counted after op closure; no pre-dispatch crash uncertainty remains with deterministic enrolment tokens.

- [ ] **Step 4: Run the targeted integration command once to PASS, then one touched-package race run.**

Run `GOFLAGS=-buildvcs=false go test -race . ./cmd/console ./internal/compute ./internal/fleetstore ./internal/console ./internal/registry ./internal/release -run 'TestManaged|TestFake|TestFleetStorageFake|TestFleetCredentialsDoubleLostRotation|TestSystem|TestFleetShow|TestFleetsShowCLI|TestChange|TestBumpChangeIndex|TestReadChangeIndex|Test.*Startup|Test.*Worker|Test.*Fleet|Test.*Jobs' -count=1` once after the final implementation changes.
Run touched CLI/adapter checks and build/vet/gofmt checks appropriate to their changes; full repository tests and cross-builds run in CI.
Run `make census-card`; write per-unit CLAIMS, then `make census-propose NAME=<branch> CLAIMS=<owned-file>` and report the proposal to the controller for independent approval and recording on #280; implementers do not post there.
The reviewer must inspect every changed registry field/writer, not just newly named managed files.
The controller obtains the opposite-family reviewer required by AGENTS at implementation time; this draft does not spawn reviewers or consume a review round.
Carry the review history and fault-family names; stop at the first round with no P1, apply P2, list P3 follow-ups.
Implementers list all introduced COPY strings and docs paragraphs; the controller finishes copy review before merge. Implementers do not run copy review.

- [ ] **Step 5: Commit and report the completed local work to the controller.**

Subject: `test: prove managed fleet recovery and request budgets`.
Implementers stop at green local checks, commit, census proposal and report; no subagents, #280 posts, push, CI or merge. The controller owns the following landing steps.
Use `amadan branch describe carlos/platform <branch> -body -` with exact multiline context.
Check `amadan ci status carlos/platform -branch <branch>` on the full tip SHA.
Merge with `amadan branch merge carlos/platform <branch> -squash -expect <full-tip> -message <short-subject-and-body>` only after green CI, required review and Paul's go.
Read main CI, update the GitHub mirror only from amadan main if needed, and remove owned scratch/processes.
Controller finish line: reviewed 2a core merged, fake acceptance green, production switch false, 2b readiness/adapter gaps explicitly recorded.

## Self-review

| Phase 2 requirement / acceptance item | Coverage |
|---|---|
| Managed create prints region, size, instance type and count | Task 9 preview and CLI |
| Durable operation, CLI disconnect and show reattachment | Tasks 4, 6, 9–10 |
| Identical open command joins; changed parameters conflict; closed retry deduplicates by request ID | Tasks 4, 9–10 |
| Operator-approved ARM sizes, images, subnet/SG and ceiling | Task 3; frozen in Task 4 |
| Any account member; deployment and account quota under one lock | Tasks 4, 9–10 |
| Identity and ClientToken persisted before launch | Tasks 2, 4, 6 |
| Restart, interrupted and ambiguous launch recovery | Tasks 4, 6, 10; deterministic token and byte-identical restart before dispatch |
| Autonomous console worker | Task 6 with startup discovery and wake/idle rules |
| Tagged-resource orphan sweep | 2d: hourly by region, 24-hour grace |
| Identity-checked termination of failed provisioning | Tasks 2, 6–7; real provider enforcement 2b |
| Keep ready siblings after partial failure | Tasks 6, 10 core proof; real many-box operation 2c |
| Provider interface and fake, AWS loaded through rootaws | Task 2 boundary/fakes; AWS compute/storage implementation 2b |
| Fleet data bucket and sealed fleet-scoped credentials, two-key rotation cap | Tasks 2, 5, 7 contract; real access policy and isolation drill 2b |
| One-time enrolment and no long-lived secret in user data/logs | Task 7; real user-data production/scrub 2b |
| Binary verification, allowlists and IMDS gate before work | 2b |
| First-box secrets key, same public registration door | 2b; no substitute console-minted key |
| Later-box private key delivery without console plaintext | 2c: via the fleet bucket (Paul P2) |
| Born-examined fleet and first-report empty-data requirement | Tasks 5, 7; real box attestation 2b |
| BYO history/growth remains unchanged | Tasks 1, 5, 7, 9 |
| Registered, exact current stable, rootfs, per-box owner GET | Task 8 |
| Joining box runs nothing before console-written ready.json; drain excludes labelled placement | Tasks 6–8, 10 fake contract; box enforcement required in 2b |
| Preparation deadline, hourly cleanup, add after op closure | Tasks 5–6, 9 |
| Atomic name claim and same-owner empty-row resume | Tasks 4–5 |
| SQL-only open follow; 60-second enrolled heartbeat reads | Tasks 1, 8–10 |
| Managed detach refused; tags/ready drains allowed; joining drain refused | Tasks 5, 9 |
| Bucket read/write and router tunnel probe | Task 8 pending contract/fakes; real checks 2b |
| Each check and safe failure visible via API/CLI | Tasks 1, 6, 8–9 |
| Bootstrap breadcrumbs/provider console diagnostics | 2b/2c; no raw provider-output exposure in 2a |
| Boxes add and retry missing capacity | Tasks 4, 9–10 fake proof; key-bearing real multi-box use 2c |
| Box removal stops placements, drains/waits then terminates | 2d: bounded 15-minute running-instance wait |
| Fleet removal refuses placed apps | 2d |
| Identity-checked removal, observed terminal then detach | Task 6 failed-provisioning cleanup; user removal 2d |
| Bucket kept while used, 30-day retention and revival by add | 2d |
| Lost box keeps instances on survivors, no auto replacement | Existing merged 1b; real multi-box proof 2c/2d |
| Self-hosted immediate removal after drain | 2d |
| Paid-month removal and monthly charges | Phase 3, outside 2a–2d billing implementation |
| No AWS deployment retains BYO, managed off | Tasks 1–3, 9 |
| No added steady-state per-box polling; idle zero calls | Tasks 3, 6, 8, 10 |
| Three requested boxes all six checks pass (§8.1) | Task 10 fake proof; real proof 2b/2c |
| Rails/native/custom-domain public serving (§8.2) | 2b/2c approved dev drill |
| Six fake failure cases (§8.3) | Task 10 matrix, with Task 6 crash boundaries |
| Cross-account refusal and bucket credential isolation (§8.4) | Tasks 1, 7, 9; real credential policy proof 2b |
| No secret leakage (§8.5) | Tasks 7, 10; cloud-init copies 2b |
| Reboot, active removal, survivors, retained bucket (§8.6) | Existing 1c; 2c/2d drills |
| Phase 3 charging acceptance (§8.7) | Phase 3 |
| CLI documentation and copy review (§8.8) | Tasks 1, 3, 9–10 |

Checked dependency order: Task 1 stands alone; Tasks 2–5 define the provider, config, persistence and preparation seams before Task 6 uses them.
Task 6 can launch and clean up with readiness pending; Task 7 adds the trade; Task 8 adds concrete readiness; Task 9 exposes mutations only after those paths exist.
Task 10 uses real handlers and persisted state rather than a parallel test-only state machine.
All Review Focus cases have named owning tests.
The exact compute/storage signatures follow the controller decisions; existing source signatures cited above were checked at the stated base.
No implementation bodies are prescribed; test blocks specify observable assertions and commands.
Real storage/router readiness remains pending without 2b. The core follows Paul's credential/key decisions; fake acceptance does not prove real cloud isolation.

## Deferred to 2b-2d

- **2b:** AWS compute adapter with ClientToken/tags, identity-checked termination, regional discovery and safe console output; fleet bucket/credentials adapter through rootaws; scoped IAM module changes.
- **2b:** Bucket credentials: per-fleet IAM user with a permissions boundary (objstore.EnsureUser/MintKey pattern), access key delivered once in the enrolment response as `fleetstore.Credentials` (Paul, 2026-11-01, P1).
- **2b hard requirement:** Install the verified binary named by the current stable pointer, never stale bootstrap/carlos; exact version equality remains mandatory in 2a.
- **2b hard requirement:** Consume enrolment joining:true and durably write a local joining marker before any workload reconcile/start; retain it across reboot. While present, ownsRecord returns false for labelled AND unlabelled records, statics included, and every instance-start path refuses work. Bootstrap, heartbeats and readiness probes must still run. Current `internal/provision/reconcile.go:525–539` at b7802fd8 admits unlabelled records; the drain alone is insufficient.
- **2b hard requirement:** Read ready.json only while joining, piggybacked on the existing control/serial change pass (`internal/host/agent.go:2875–2933`, b7802fd8): at most one GET per serial change or per 60 seconds while joining, no new steady polling. Missing, unreadable, malformed or wrong-fleet/label objects retain the marker. A valid object for this fleet/label removes it durably and triggers normal reconcile. Test restart and lost serial announcements; after marker removal, zero ready-object reads.
- **2b hard requirement before switch-on:** Keep ready.json console-written. At b7802fd8 `internal/edge/storedoor.go:644–651` grants boxes writes/deletes across their own fleet prefix; exclude ready-object keys from both operations and prove box credentials cannot forge/delete them, including sibling labels. Preserve the existing read grant and check any direct-store credential route too. The 2a fake proof does not establish this production boundary.
- **2b:** Cloud-init allowlists, pinned binary digest verification before exec, IMDS gate before work, secret scrubbing, enrolment client and real empty-data attestation.
- **2b:** Fleet bucket read/write and router-to-specific-box probes; first-box secrets-key mint and public registration; first real box and approved self-hosted dev drill/switch-on.
- **2c:** Later-box key delivery: the first box writes the fleet private key into the fleet's own bucket; later boxes read it with their fleet credentials (Paul, 2026-11-01, P2), many real boxes, add/rejoin, partial failure drill and complete bootstrap diagnostics. The fake core already reserves N and preserves ready siblings.
- **2d:** Member box removal: drain, wait for no running instances up to 15 minutes, identity-check terminate, observe terminated, detach; no revival of rejected 1b drain-evidence fields.
- **2d:** Fleet removal refusal while apps remain placed; bucket retention for 30 days, add-box revival on the same bucket and cancellation of deletion.
- **2d:** Hourly regional orphan discovery with 24-hour grace and identity checks, including resources whose fleet record no longer exists.
- Monthly billing, carloku VPC/peering and platform-box self-provisioning remain outside this phase's core.

## Review history

Round 1: independent review supplied by the controller; this edit applies its rulings without opening another round.
- P1-a — Placement-before-readiness: originally enrol drained and require LabelledAt==0 for cleanup; superseded by Paul’s round-2 ruling below. Retain the drain for labelled placements, replace the cleanup proof with the joining invariant.
- P1-b — Pre-dispatch recovery: deterministic HMAC token replaces transient map/remint; identical-restart test added.
- P2-a — Unbounded lifecycle: persisted preparation/launch deadlines, accepted-ID absence proof, hourly quota-held cleanup and one op finishing rule.
- P2-b — Pre-registry show: superseded by P2-d; owned preparation failure remains visible, foreign 404 unchanged.
- P2-c — Follow request budget: SQL-only open-op views and 100-poll zero-store test.
- P2-d — Name ownership: atomic registry claim before reservation; conditional empty cleanup and same-owner resume.
- P2-e — Lost POST: unique account/request ID returns original create/add op in any state.
- P2-f — Join/config ordering: lookup before resolution; resolve allocated box numbers inside reservation transaction.
- P2-g — Version readiness: keep exact current stable and 20-minute deadline; stable-binary installation required in 2b.
- P2-h — Fleet credentials: shared current credential sealed at rest; rotation retains newest two; no enrolment mint.
- P2-i — Managed guards: detach/add-box/rotate-token refused in API/page; drain/tag allowed.
- P3 watch — Compare Gen on admission/worker passes; no observer callback.
- P3 owner — One owner GET per box at readiness, no memo.
- P3 trade — No saved tunnel hash/crash completion; persist enrolled before response, claimed incomplete trade cleans up.
- P3 heartbeat — Enrolled checks every 60 seconds; launch tick stays 10 seconds.
- P3 sizes — Explicit ARM family allowlist covers g/gd/gn/gen families.

Round 2: controller-supplied review; apply Paul’s P1 ruling and the P2/P3 dispositions without opening another review round.
- P1 (joining box runs unlabelled records) — Paul: refuse up front; box runs nothing until console-written ready.json (2a console side, 2b box side). Same placement-before-readiness fault family as round 1; stopping rule 2 resolved by this gate, not another drain/LabelledAt fix.
- P2-1 — Enrolment secret storage: external seal key feeds HKDF with label "managed-enrol"; every launch/relaunch checks enrol_hash, failing safely on key change.
- P2-2 — Lost seal key: created=true or credential Open failure rotates and reseals; TestManagedSealKeyLost covers credential recovery and outstanding-token failure.
- P2-3 — Credential disclosure: RotateFleetCredentials reveals each minted secret once and retains at most two keys; console persists sealed bytes before use.
- P2-4 — Drain ownership: persist enrolment drain start, condition readiness clear on equality, refuse joining-box member drains with 409 (COPY).
- P2-5 — Request identity: require 22–64 characters from [A-Za-z0-9_-]; invalid/empty IDs return 400.
- P2-6 — Retry ordering: account/request_id lookup precedes name claim/name-taken checks; closed create/add retries return their original operation.
- P2-7 — Failed-box authority: revoke tunnel hash under lockFleet while retaining the row for cleanup; test old-token refusal after restart.
- P3-1 — Termination evidence: persist exact-ID attempt before dispatch; subsequent exact-ID NotFound establishes termination.
- P3-2 — Preparation recovery: add re-runs failed preparation before reserving, with the same persisted deadline rules.
Newly cited ready-object store, store-door read/write ACL, serial announcement/pass and ownsRecord seams rechecked at main b7802fd8. This edit applies fix3-brief.md; no tests run or review round reopened.

Round 3: controller-supplied findings and fix4-brief.md rulings applied locally; no further review round.
- P2-1 — Delivered-key preservation: persist non-secret delivered_key_id, carry ID and Secret in Credentials, and pass keep to every rotation; reap unsealed orphans without reaping the delivered key. TestFleetCredentialsDoubleLostRotation covers two consecutive losses before sealing.
- P2-2 — Bounded publication: enrolled → publishing → ready; write and verify before ready and conditional drain clear. The deadline/mismatch cleanup ruling is superseded by pre-flight C08 below; TestManagedPublishDeadline covers authorization uncertainty and proven-unpublished cleanup.
- P3 — Token revocation refuses new connections; an existing tunnel lasts until termination.

Review closed after round 3 (three-round limit); remaining P3s none open.

### Pre-flight (build) rulings

Controller rulings applied without a new review round; rounds 1–3 remain closed.

- C01 — Keep Task 1 BYO-only; move managed views to Task 9 and provider integration to Task 10; define token derivation in Task 4.
- C02 — Resolve immutable config/generation snapshots with a pure function after label allocation; pass deployment explicitly.
- C03 — Persist op region/size/preparation start and box ready time/observed version with scan/write contracts.
- C04 — Persist every joined request ID and validated payload in account-scoped aliases.
- C05 — Return 202 for a durable zero-box add op; worker prepares then atomically quota-checks/allocates; exclude preparing ops from completion.
- C06 — Assign conditional deletion, owned bucket updates, consoleRegistry, remote tests and census to Task 5.
- C07 — Name the Task 6 case TestManagedFrozenLaunchRetryAcrossConfigChange.
- C08 — Create-only PUT then GET; absent is proven unpublished, matching present is published and becomes ready without termination; only proven unpublished at 20 minutes fails into cleanup; uncertainty/mismatch stays publishing with durable uncertain reason in show, quota held, no revoke/terminate, hourly verification after deadline and op closure allowed; test both publication windows.
- C09 — Add a safe frozen region/size/type/count projection to operation replies and CLI; compare actual reply with preview.
- C10 — Preview looks up request aliases and matching owned open ops before config; ambiguous POST retries directly with the same ID.
- C11 — GeneratedAt zero or more than two minutes ahead is pending; retain BoxStale for age and test boundaries.
- C12 — Expand the one final race run to all touched packages and explicit rotation/system/show/change-index/startup patterns.
- C13 — Implementers mark/list COPY strings without running copy review; controller reviews before merge.
- C14 — Implementers end at local checks, commit, census proposal and report; controller owns review/#280/push/CI/landing on Paul's go.
