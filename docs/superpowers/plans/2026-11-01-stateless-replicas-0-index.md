# Stateless replicas: series and shared contract Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run explicitly stateless fleet apps on distinct boxes and survive losing one fleet box.

**Architecture:** Keep one instance record and a set of assigned boxes. Separate serving from coordination, probe copies through existing tunnels, and authorize one box swap at a time.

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

1. Old readers and absent fields retain copies=1 and local database behavior: Plan 1 Task 1 `TestStatelessManifestCompatibility`.
2. A stale coordinator cannot publish success or stop serving copies: Plan 1 Task 2 `TestCoordinatorTermFencesLateResults`.
3. Two independently edited instance records receive the same app-level count without sharing a coordinator: Plan 2 Task 1 `TestCopiesApplyToEveryInstance`.
4. A tunnel can remain connected after its app dies: Plan 3 Task 1 `TestReplicaProbeFailureWithoutTunnelLoss`.
5. An offline copy returns after release success and must not run migrations again: Plan 4 Task 2 `TestReplicaReturnsAfterDeploy`.

---

## Build order and finish lines

| Order | Plan | Tasks | Working result at its merge |
|---|---|---:|---|
| 1 | `2026-11-01-stateless-replicas-1-runtime.md` | 4 | Ship and run a stateless rootfs or binary app with one copy, including workers, release, secrets and commands; no dummy SQLite or serving lease. Smoke it on dev immediately. |
| 2 | `2026-11-01-stateless-replicas-2-placement.md` | 3 | Set/read copies=1, deterministic set placement and shortfall convergence, with multi-copy admission tested behind the unreleased floor. |
| 3 | `2026-11-01-stateless-replicas-3-routing.md` | 3 | Live copy health and tunnel selection work for one assigned copy; local two-copy tunnel tests prove spread and safe retry. |
| 4 | `2026-11-01-stateless-replicas-4-deploy-and-drill.md` | 5 | Release once, ordered overlap swaps, per-copy visibility and targeting, fleet sizes, then the two-box dev drill; only now cut the replicas floor release and set copies=2. |

Do not implement a later plan against an unmerged predecessor. The first user's delivery is the final plan's dev completion, followed by a separately authorized operator rollout. The brief explicitly permits the intermediate merges to remain at copies=1. Do not merge unused scaffolding ahead of Plan 1's visible stateless slice.

These documents define no new HA, claim, machine-provisioning or managed-fleets-phase-2 interface. This series owns the stateless extension of `fleetView`, the replica health table, and replica forwarding. Existing 1b owns fleet roster, readiness and draining; existing region HA remains single-writer and cannot combine with copies. Before implementation, compare the current amadan descriptions for those two areas and record their owners' agreement on these boundaries. This planning session has not obtained that agreement. If another design is still changing the same interface, execution waits for its merge under AGENTS.md rule 4; do not adapt to an unmerged API.

## Ground truth checked in this worktree

| Anchor | Consequence |
|---|---|
| `internal/release/release.go:47` | Manifest is schema 1 with additive optional fields. Add `stateless`, independent of rootfs processes. |
| `internal/activator/activator.go:2588` | Acquire precedes Restore and spawning. A stateless branch must split before it, after normal admission and build verification. |
| `internal/activator/activator.go:2701` | Rootfs first boot otherwise writes a placeholder and a first-boot marker. Skip both only for a verified stateless build. |
| `internal/activator/backend_exec.go:2489` | Binary launch passes `--db`; removing CARLOS_DB alone is insufficient. |
| `internal/activator/escrow.go:261` | Mint/publication authority is a concrete execLease today. Replace that dependency with an explicit coordination authority for stateless builds. |
| `internal/activator/rootfsrelease.go:842` | Existing releasePass is in memory and scoped to one attempt. It is not a durable fleet-wide success record. |
| `internal/activator/rootfs_service.go:591` | Proactive residency currently requires a runtime, so binary stateless always-on instances need inclusion. |
| `internal/console/fleetbox.go:157` | `movable` excludes always-on binaries. Extend it only for verified stateless managed binaries. |
| `internal/provision/reconcile.go:535` | Ownership currently compares one FleetBox. Both admission and removal must use set membership. |
| `internal/edge/edge.go:3519` | Labelled fleet forwarding has no fallback. Add a distinct replica arm; preserve existing single-writer semantics. |
| `internal/edge/prober.go:207` | Fixed-address probes start live and require an exact status. Reuse the approach, not that initial state or predicate. |
| `internal/status/fleet.go:120` | Bucket heartbeats are five minutes apart. They cannot establish live copy health or drive fast swaps. |
| `internal/console/policysize.go:262` | The quarter-memory comparison currently applies to every known size, including small and standard; the spec's above-standard wording describes the extra unknown-total refusal, not the full comparison. |
| `internal/cgroup/gen.go:65` | Parent overlap limits are sums of named sizes; extend the named table and keep this validator, rather than accepting arbitrary limits from agents. |
| `internal/host/runs.go:169` | All assigned boxes will see a queued run. Target selection must precede pickup. |

## Shared types and wire fields

New package `internal/replicas` contains provider-neutral values and pure decisions. It imports neither activator nor edge nor provision. Release types stay in release. Plan numbers below identify the producer; later plans consume these exact names. Lower-case snake-case JSON keys are the field names shown here; all additions are `omitempty`. Omitted fields mean legacy operation.

| Producer | Owner and addition | Contract |
|---|---|---|
| 1.1 | `release.Manifest.Stateless bool` / `stateless`; ship metadata and rootfs check options likewise | `--stateless` on binary and rootfs only. False/absent means current SQLite behavior. No process-file key. |
| 1.1 | `release.StatelessRuntimeFloor = "v0.34.0"`; `release.StatelessReplicasFloor = "v0.35.0"` | Reserved first releases, pinned in tests. Do not use an intermediate version to enable replicas. |
| 1.2 | `replicas.Identity{Account, App, Host, Incarnation string}` | Incarnation is `provision.Incarnation`, derived from CreatedAt, never just host or PID. |
| 1.2 | `replicas.Coordinator{Term, Box, BootID string; ExpiresAt time.Time}` | Record field `Coordinator *replicas.Coordinator` / `coordinator`; random 128-bit term, one per instance lifetime, unrelated to the serving lease. |
| 1.2 | `replicas.Authority` | Methods `Err() error`, `Lost() <-chan struct{}`, `SafeUntil() (time.Time,error)`, `Release(context.Context) error`. No Replicate method. |
| 1.2 | `replicas.CoordinatorChange{Op, Term, Box, BootID string}` | Ops acquire, renew, release. Caller identity is authenticated; not taken from the payload. |
| 1.2 | `replicas.CoordinatorReply{Lease Coordinator; RemainingMS int64}` and `replicas.CoordinatorHeldError{RetryAt time.Time}` | API reply and bounded contention error; client never guesses the retry cadence. |
| 1.2 | `replicas.Build{Version, Digest string}`; `replicas.Deploy{ID, Incarnation string; Target, Previous Build; Phase, Term string; Order, Completed []string; ActiveBox string; Revision uint64}` | Record field `ReplicaDeploy *replicas.Deploy` / `replica_deploy`. Phases pending, releasing, released, swapping, done, failed, unknown. Build.Digest is SHA-256 of canonical manifest bytes, shared across architectures. Each launch separately verifies its platform artifact digest against StagedIdentity. |
| 1.2 | `replicas.ReleaseChange{Op, ID, Term string; Revision uint64; Target Build}` | One-copy release API operations begin, releasing, released, failed, unknown. Plan 4 extends these transitions for box permits. |
| 1.3 | `activator.Gen.Stateless bool`, entry launch mode; `registry.Route.Stateless bool` / `stateless` | Generation mode comes from its own verified release; the route is a projection, never sufficient authority to skip a database. |
| 2.1 | `appconfig.Manifest.Copies int` / `copies` | Default bundle only; 0/absent resolves to 1, explicit values below 1 refused. No named-environment override. |
| 2.1 | `replicas.Assignment{Revision uint64; Desired int; Boxes, Retiring []string}` | Record `ReplicaAssignment *replicas.Assignment` / `replica_assignment`. Boxes sorted, distinct, at most Desired; empty allowed while short. Retiring keeps removed boxes until local termination proof; revision increases on each change. |
| 2.1 | `replicas.Expect{Incarnation, Region string; Revision, RecordSeq uint64}` | Assignment CAS validates lifetime, region, RecordSeq and assignment revision inside the retry; deploy CAS validates its own revision and lifetime. Ordinary writers preserve all replica fields. |
| 2.2 | `registry.Route.FleetBoxes string` / `fleet_boxes`, `.Copies int` / `copies`, `.ReplicaRevision uint64` / `replica_revision`, `.ReplicaIncarnation string` / `replica_incarnation` | JSON array of labels in SQLite string column, canonical sorted encoding; empty means legacy. Forward rows explicitly classify these declarative fields and Stateless; the same lifetime/revision must reach probes. |
| 3.1 | `replicas.Copy{Box, BootID, Incarnation, Version, Digest, State string; AssignmentRevision uint64; Healthy bool; ObservedAt time.Time; WorkersRunning, WorkersDeclared int}` | Live tunnel probe result. State is starting, running, down, failed, or unknown. Identity/build come from platform launch state, never app headers. |
| 3.1 | `replicas.Snapshot{Host, Incarnation string; Revision uint64; Desired int; Copies []Copy}` | Hub-owned in-memory snapshot, joined only to the current account/host/lifetime/assignment. |
| 4.1 | `replicas.DeployChange{Op, ID, Term, Box string; Revision uint64; Target Build; Order []string}` | Ops begin, releasing, released, failed, unknown, permit, ack, done. Console validates the legal edge and authenticates the reporting box. |
| 4.3 | `instanceListRecord.Copies []replicas.Copy` / `copies`; `.DesiredCopies int` / `desired_copies` | Additive API join; underlying list still has one record per host. CLI expands it into copy rows. Never substitute stale metrics for live health. |
| 4.3 | `runs.Request.TargetBox string` / `target_box`; `interactive.Open.Box string` / `box`; `interactive.Grant.Box string` / `box`; corresponding record run/session target | Optional `--box <label>` on run, run -it, console. Target is picked before admission, signed into grants, checked at pickup and attach. |

## Coordination and rollout invariants

The coordinator lease is a conditional record field, renewed through the console by the single coordinator, not a SQLite serving lease. This avoids new fleet IAM and a second bucket read loop. Console adapter `POST /api/fleet/replicas/{account}/{app}/{host}/coordinator` uses existing `fleetIdentityOK` authentication and `withRecordLock`, then the typed provision writer. Non-fleet single-copy adapters use the same typed writer with their existing trusted store access; they do not enable replicas.

Lease TTL is 15 minutes, renew at 5 minutes, safety margin 30 seconds. Console time determines expiry. Client safety deadline is local monotonic request-start + returned remaining duration - 30 seconds; reject replies received beyond that deadline. A term is never renewed after expiry; renew and release compare term, boot, box and lifetime. CAS retries rejudge expiry. Never early-take based on a box restart. Renewals do not bump `control/serial`; changed authority, assignment and deploy phases do. Releasing/expired authority stops and proves only its release/escrow work, never web or workers. A follower reads/restores published secrets but cannot mint or publish; a cold launch with no published trio waits for initialization. An already-serving follower keeps serving through coordinator loss.

Plan 1 persists release phase before invoking a command. `releasing` left by a dead term becomes `unknown`, then terminal failure for that deploy ID. It must never be automatically executed again. An explicit deploy retry creates a new ID, reuses the build if requested, and may run its idempotent release again. A response lost after committed `released` is reread and accepted for the same ID, target, lifetime and term. Existing good-build inference is insufficient for replicas. A release-free build records released without launching a command. Plan 1 uses this with one copy; Plan 4 extends it to a fleet sequence.

A successful release authorizes the target only for that instance lifetime and deploy ID. Target build is fixed during the attempt. Console grants at most one `ActiveBox` and never grants the next while it is outstanding. The active box ACKs only after new web health, worker handover and proof that the old generation stopped. If an active swap loses contact, halt that deploy rather than issue another permit into uncertainty. A box already down before scheduling is omitted from Order; a deploy with one survivor swaps that survivor. A returning box not in Retiring, with no active permit, may cold-start the last committed successful target, with no release rerun, after older local processes are proven stopped. A failed/unknown release permits no target start, including on a returning box.

For stateful/stateless changes at copies=1, do a proven stop followed by a fresh start, never overlap modes. Leave old local DB, markers and replica bytes untouched while stateless. Above 1, every ship/promote/deploy/rollback/channel or hold change that could select a stateful or hibernating build is refused; setting copies above 1 checks every instance's serving and selected build. Back-to-stateful requires copies=1 and completed removal/proof of the other copies before publication. Removed boxes ACK termination against lifetime/assignment revision; a missing ACK keeps a retirement obligation even after detach. A down box is not termination proof. No silent conversion or database deletion.

## Request and visibility budget

| State | Existing carrier | Additional work allowed |
|---|---|---|
| Declaration and launch mode | canonical release read during staging/planning; staged identity verification before exec | Parse the added field; never GET a manifest on each request. |
| App desired count | default config read already used by the app's policy/reconcile pass | Parse Copies; preserve the other fields on every writer. |
| Assignment, release phase and swap ACK | instance Record reads in serial-triggered reconcile; fleetInventory's ETag-based record inventory | Transition writes and serial bumps, no new per-copy record scan/timer. |
| Coordinator authority | same record, API requests only from the chosen coordinator | One renew per instance per five minutes. Failed acquisition uses the returned expiry as retry time on the existing agent tick; followers do not contend every tick. |
| Live readiness/build/workers | private probe over the already-connected tunnel | Per-copy HTTP probes, zero bucket reads. A new private Unix snapshot endpoint supplies console views, with no new bucket cadence. |
| Box capacity/readiness/floor | loadFleetView and sizeBoxes' existing roster, status and edges reads | Reuse one complete view for each mutation/pass. |
| Historical copy logs/metrics | existing per-box log batches and status snapshots | Add box/lifetime tags and a per-copy metrics map; no faster status bucket interval. |
| Binding | existing per-host fleet binding object and existing bindings pass | Coordinator writes one set on assignment/deploy changes; old binding writers skip replica rows. No object per copy and no extra binding listing. |

## Self-review record

Completed 2026-11-01 against spec rev 2 and this worktree's source.

| Check | Result |
|---|---|
| Spec coverage | Sections 1-9 map to the four plans; Plan 4 ends in the two-box dev drill and excludes the first user's production fleet. |
| Step scan | Each task names files, interfaces, test names/assertions, red/green commands, census and commit. No implementation function bodies. |
| Type consistency | Shared names, manifest versus artifact digest, assignment lifetime/revision, release API and command targets checked across producer/consumer tasks. |
| Review Focus | Five lines per document; every named test occurs in its owning task. |
| Proportion | Four independently mergeable plans, 15 tasks; decisions and assertion contracts replace implementation bodies. Shared wire types have one home; only mandatory constraints repeat. |

This was author self-review, not an independent review. Ownership agreement for placement/health/forwarding remains the explicit execution preflight above; it has not been claimed as obtained. No earlier independent plan-review findings were supplied, so this series does not invent a review-round number.
