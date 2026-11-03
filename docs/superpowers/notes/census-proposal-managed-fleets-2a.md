# Census approval: managed-fleets-2a

Ruling `census-ruling-managed-fleets-2a`. The independent reviewer approves or rejects every change below, 12 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/registry/fleets.go` `Registry.migrateFleets` | body | unchanged (16) | Add managed INTEGER NOT NULL DEFAULT 0; old fleets remain BYO; no new input reads. |
| `system.go` `runSystem` | body | unchanged (0) | Adds managed-fleets operator CLI dispatch; no direct read added; existing root command branches unchanged. |
| `system.go` `systemVerb` | body | unchanged (0) | Recognizes managed-fleets as a CLI family; no read added. |

Envelopes re-pinned: `.`, `internal/hostops`, `internal/registry`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/registry/fleets.go` `Registry.migrateFleets`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-fleet-secrets-key;basis=fleet secrets key (#366): four more idempotent migration statements: ALTER TABLE fleets ADD COLUMN for secrets_pubkey, secrets_key_fp, secrets_key_set_at, secrets_key_set_by (duplicate column ignored) and CREATE UNIQUE INDEX IF NOT EXISTS fleets_secrets_key_fp ON fleets (secrets_key_fp) WHERE secrets_key_fp != ''; CREATE TABLE IF NOT EXISTS fleet_secrets_key_fps (fp primary key, fleet, account, at), the permanent reservation of every registered fingerprint to its fleet, and an idempotent backfill INSERT ... SELECT of the fleets rows' current non-empty fingerprints ON CONFLICT(fp) DO NOTHING; fixed SQL, no new read of any input;rev3=census-ruling-managed-fleets-1b;basis=managed fleets 1b (Task 6b): two more idempotent statements, ALTER TABLE fleet_boxes ADD COLUMN draining_since INTEGER and labelled_at INTEGER (duplicate column ignored), the +file:Exec and +registry:sql sites. Fixed SQL, no input. Registry side, not root.
- `system.go` `runSystem`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops the claims case (host.RunSystemClaims, deleted); every other branch unchanged; no read added;rev3=census-ruling-nearest-region-a;basis=adds the hosts-used family to the system dispatch (carlos system hosts-used status, one GET of a console door as the operator); every existing command branch unchanged; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops the "join" case (host.RunSystemJoin, deleted with internal/host/joinroot.go, its only caller) and its line in the usage text; every other branch unchanged; no read added;rev3=census-ruling-named-unit-delivery-114;basis=the system verb dispatch gains named-units, routed to host.RunSystemNamedUnits; no read of its own;rev3=census-ruling-design-pdf-service;basis=add dispatch for carlos system pdf; no new reads
- `system.go` `systemVerb`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops "claims" from the verb list, so it now falls to the unknown-verb message; no read added;rev3=census-ruling-nearest-region-a;basis=adds "hosts-used" to the verb list, routed to runSystemHostsUsedVerb; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops "join" from the verb list, so `carlos system join` now falls to the unknown-verb message; no read added;rev3=census-ruling-named-unit-delivery-114;basis=the known-verb list gains named-units; no read of its own;rev3=census-ruling-design-pdf-service;basis=add recognition for carlos system pdf; no new reads

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `fleets_managed.go:runManagedFleetCommand`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/registry/fleets.go:Registry.AddManagedFleetBox`: reads +file:Exec, +file:QueryRow, +registry:AddedAt ×3, +registry:Fleet ×3, +registry:Label ×2, +registry:Status ×2, +registry:TokenHash ×2, +registry:remote ×2, +registry:sql, +whole:FleetBox ×2, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/fleets.go:Registry.ClearFleetBoxDraining`: reads +file:Exec, +registry:Changed, +registry:remote ×2, +registry:sql, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/fleets.go:Registry.DeleteEmptyManagedFleet`: reads +file:Exec, +registry:Changed, +registry:remote ×2, +registry:sql, +whole:Fleet, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/fleets.go:Registry.SetManagedFleetBucket`: reads +file:Exec, +registry:Changed, +registry:remote ×2, +registry:sql, +whole:Fleet, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `system_managedfleets.go:runSystemManagedFleets`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- other `changed registry schema`: closed only if it is the registry schema (re-pinned)
- reads `internal/registry/fleets.go:Registry.CreateFleet`: +registry:Managed; keeps legacy, task accepted-legacy
- reads `internal/registry/fleets.go:Registry.GetFleet`: +registry:Managed; keeps legacy, task accepted-legacy
- reads `internal/registry/fleets.go:Registry.ListFleets`: +registry:Managed; keeps legacy, task accepted-legacy
- reads `internal/registry/fleets.go:Registry.UpsertFleet`: +registry:Managed; keeps legacy, task accepted-legacy
- reads `internal/registry/remote_dispatch.go:Registry.dispatchRemote`: +registry:Account ×2, +registry:At ×2, +registry:B, +registry:Bucket, +registry:Changed ×3, +registry:F ×5, +registry:Fleet, +registry:Label, +registry:Name ×2, +whole:Fleet ×5, +whole:FleetBox; keeps hint, task E2

Seal: `951f33500fdf9e47408fd2b8fe8cab419eaf1f6b1803b6ccd169ff19fe7882c6` → `f85f8dabebc725fa75b88853af634fa9ca08323721f879e220da44c1e3fdbc38`.

Overlay: `internal/provision/testdata/plan14-root-reads-managed-fleets-2a.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

## Branch-wide review scope

Approval is pending. This proposal supersedes the eight task proposals on this branch. The controller owns independent review, discussion #280, push, CI and landing. Plan rounds 1–3 are closed; Tasks 4–7 each had one fix round; final whole-branch review found four Important issues and two must-fix minors, addressed in this one fix wave. No new review round was started here.

The root census above is against the pre-branch chain, not the last task overlay. Its four envelopes cover the CLI (`.`), managed history boundary (`internal/hostops`), additive registry fields and conditional managed methods (`internal/registry`), and managed configuration change-index classification (`internal/release`). Console and fleetstore are outside the root binary scope; their authority and record-write entries follow.

## Record-write inventory

`internal/provision/managed_fleets_2a_task5_census_test.go` supplies these four branch entries to `TestPlan9B8RecordWriteCensus`:

| Unit | Classification and sites | Review basis |
|---|---|---|
| `internal/console/authcli.go:Server.registerCLIRoutes` | key-site; `lit:instances,lit:sidecars` | Adds managed configuration, fleet show, preview and add routes. The final two routes use zero service-role sets and member account gates. Preview writes no records; add reserves console SQL. No new app record write. Final digest re-pinned after reading both Task 9 routes. |
| `internal/console/server.go:NewServer` | key-site; `lit:instances` | Supplies managed reservation registry access and public enrolment registration. Enrolment refuses host-claim mode. |
| `internal/console/system_managedfleets.go:Server.handleAPISystemManagedSet` | nonrecord; `sel:Put` | Operator-gated conditional write of `system/managed-fleets.json`; no app record. |
| `internal/console/managedworker.go:Server.verifyManagedPublication` | nonrecord; `sel:Put` | Create-only `ready.json` authorization after six checks. Gate uses immutable persisted readiness time. GET verifies identity; only proven absence after the deadline fails into cleanup. Uncertain or mismatched publication never revokes or terminates. Final digest re-pinned for the time gate. |

Preparation's existing `WriteHostsState` and `writeFleetOwner` calls remain covered by their existing inventory entries. The preparation success transaction clears only `managed_preparation_failed` on this account/fleet's open operation, alongside `prepared=1`. It does not clear terminal errors.

## Claim route and authority entries

The following are every branch addition to `claim-routes.txt` and `claim-authority-sites.txt`:

- `route GET /api/cli/fleets/{account}/{fleet}`
- `route GET /api/cli/system/managed-fleets`
- `route POST /api/cli/fleets/{account}/managed-plan`
- `route POST /api/cli/fleets/{account}/{fleet}/managed-boxes`
- `route POST /api/fleet/enrol`
- `route PUT /api/cli/system/managed-fleets`
- `worker ManagedFleets`
- `managedhistory.go|managedCredentialsHeld|seal.Open(sealed)`
- `managedhistory.go|openManagedEnrolCredentials|seal.Open(sealed)`

Fleet show and configuration GET have read-only fixtures; configuration PUT has a non-app write probe. Preview, add and public enrolment have explicit host-claim refusal fixtures. `ManagedFleets` has a disabled-worker probe and startup witness. Both seal opens read only account/fleet-scoped sealed credentials; tests cover shared credentials, lost seal writes and enrolment replay.

Covering gates: `TestClaim.*Census`, `TestClaimConsoleMutationInvariant`, `TestManagedWorkerStartup`, `TestPlan9B8RecordWriteCensus`, `TestPlan14RootReadCensus`, and `TestCensusScopeIsTheRootBinary`. Final-fix tests also cover exhausted-budget and changed-plan replay, preparation retry success, near-deadline publication and restart, indexed enrolment lookup, and snake_case credential keys.
