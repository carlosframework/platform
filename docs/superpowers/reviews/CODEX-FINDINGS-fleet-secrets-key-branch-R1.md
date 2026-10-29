## 1. Findings

- **P1 — I1: replacing a key releases its cross-account uniqueness reservation.** `internal/registry/fleets.go:158,304–306`; `internal/console/fleetsecretskey.go:118–147`. Fleet B registers K, then replaces it with K2 while holding no sealed values. B’s boxes can still hold K: registration never removes their private key. Account A can now register K, and `sealKeyFor` will seal A’s values to a key B’s boxes hold. The append-only bucket history does not prevent this: registration checks only the current registry index. Executing the branch’s index and UPDATE statements against an in-memory database confirmed that sequence is accepted. **Fix:** reserve each successfully registered fingerprint permanently to its original fleet, atomically with registration; add a cross-account replacement/reuse witness.

- **P1 — I1: direct mode’s negative lookup does not survive concurrent registration.** `appconfig_cli.go:1014–1028,1043–1073`; `internal/console/fleetsecretskey.go:134–139`. Direct mode targets account A with terminal key K. It reads B’s fleet record before K is appended and passes. B then registers K successfully; direct mode subsequently seals and stores A’s secret to K. This is a confidentiality failure, beyond the accepted I2 case where a concurrent fleet creation leaves a value sealed to the deployment key. **Fix:** permit direct sealing only after positively identifying an authoritative deployment key that fleet registration excludes, or refuse direct sealing until that identification exists. Add a deterministic registration-between-check-and-write witness.

- **P2 — I1 guard completeness: a new Sealer method can bypass constructor policing.** `internal/console/sealkey_guard_test.go:205–220,242–246`. `fieldsAllowed` permits field access in **every** method with a `Sealer` receiver. A new exported method can fill a zero sealer’s `pub`, `fp`, `binding` and `bound` fields from arbitrary arguments, return it, and allow a new sealing site without any guarded constructor call or populated composite literal. Existing negative fixtures exercise standalone constructors, leaving this route uncovered. **Fix:** allow field access only in explicitly named existing methods, restrict field mutation to `NewSealer`, and add a receiver-method constructor fixture.

- **P2 — lock lifetime: recovered seed-copy panics retain the account mutex.** `internal/console/apiinstanceseed.go:435–455`. If `instanceStoreProvisionFor` panics, `runFrom`’s existing recovery aborts the seed and keeps the console alive, but execution skips `unlockAcct()`. Subsequent account-locked operations wait indefinitely. **Fix:** wrap the provisioning call in a closure with deferred unlock; test recovery followed by another account-locked operation.

No new P3 findings.

The security witnesses inspected use production doors, sealers, store-door ACLs and config guards; the task reports document mutations that make them fail. I could not rerun Go tests: the targeted command stopped before compilation because Go could not create its work directory on the read-only filesystem. GOCACHE was left unset.

## 2. Census

These verdicts cover the recorded root-input authority and writer classifications. They do not clear the confidentiality findings above.

- **APPROVE** card unit `Registry.migrateFleets` — `internal/registry/fleets.go:145–159`: fixed migration SQL; no new caller-selected path or root read.
- **APPROVE** card unit `secretsKeyFingerprint` — `appconfig_cli.go:1211–1224`: explicitly invoked local file read under the caller’s privileges; errors and output omit private material.
- **APPROVE** card unit `readFleetPubKeyFile` — `fleets.go:419–460`: explicitly named local file, parsed as public material; no production root caller added.
- **APPROVE** card unit `Registry.SetFleetSecretsKey` — `internal/registry/fleets.go:292–321`: parameterized update or existing registry transport; accepted-legacy classification fits its accesses. Its I1 defect remains finding 1.
- **APPROVE** card unit `Registry.GetFleet` — `internal/registry/fleets.go:240–255`: additional columns from the same selected fleet row.
- **APPROVE** card unit `Registry.ListFleets` — `internal/registry/fleets.go:259–283`: additional columns from the existing fleet listing.
- **APPROVE** card unit `Registry.dispatchRemote` — `internal/registry/remote_dispatch.go:181–190`; `internal/registry/remote.go:233–235,277–286`: setter dispatch through the existing non-root worker; the read-only method gate still excludes it.
- **APPROVE** registry-schema closure — `internal/registry/fleets.go:43–51`; `internal/registry/remote_dispatch.go:30–38`: additive fleet/request fields; no unrelated schema closure.

- **APPROVE** envelope `.` — `appconfig_cli.go:315–320,864–918,924–1080,1211–1243`; `fleets.go:385–537`; `apimode.go:2905–2975,4934–4991`; `instances_cli.go:658–698`: CLI selection, metadata and presentation changes add no unattended root execution or privileged path following.
- **APPROVE** envelope `internal/appconfig` — `appconfig.go:160–167`; `crypto.go:237–247`; `sealer.go:17–67`; `store.go:240–251,347–354`: additive metadata and binding-checked sealing; existing opaque config storage.
- **APPROVE** envelope `internal/hostops` — `fleetowner_classifier.go:39–104`; `mutation_classifier.go:153–157`: appended fingerprints cannot alter owner identity, creation time or the existing fingerprint prefix; deletes remain refused.
- **APPROVE** envelope `internal/objstore` — `walk.go:140–151,228–399,448–519,882–975`: existing provisioning/write destinations and validation remain; sealing uses the supplied bound sealer.
- **APPROVE** envelope `internal/registry` — `fleets.go:145–159,240–321`; `remote.go:17,277–286`; `remote_dispatch.go:30–38,181–190`: no additional production root read or weakened read-only worker gate.
- **APPROVE** envelope `internal/release` — `release.go:174–191`: additive fingerprint history; fleet/account identity and owner-record key remain unchanged.

- **APPROVE** 9B8 re-pin `ClassifyMutation` — `internal/hostops/mutation_classifier.go:153–157`: comment change; same classifier dispatch.
- **APPROVE** 9B8 re-pin `classifyFleetOwner` — `internal/hostops/fleetowner_classifier.go:39–104`: narrowly admitted append; reference classification remains correct.
- **APPROVE** 9B8 re-pin `claimUnserializedEnable` — `internal/mail/walk.go:761–891,956–995`: supplied sealer replaces the public-key parameter; same credential/config writes.
- **APPROVE** 9B8 re-pin `claimUnserializedRotate` — `internal/mail/walk.go:1031–1104`: same rotation destinations, pause preservation and environment writes.
- **APPROVE** 9B8 re-pin `claimUnserializedEnableEnvironment` — `internal/mail/walk_environment.go:36–124`: ownership check remains before credential delivery; same writes.
- **APPROVE** 9B8 re-pin `Server.runFrom` — `internal/console/apiinstanceseed.go:421–455`: record-writer classification and seed-write authority unchanged; finding 4 requires the lock fix and re-pin.
- **APPROVE** 9B8 re-pin `Server.placeAppTarget` — `internal/console/fleets.go:732–837`: added lock and pre-write refusal; existing account/app filtering and placement-write authority remain.
- **APPROVE** 9B8 re-pin `Server.handleAPIInstanceList` — `internal/console/apiinstances.go:840–872,1117–1197`: read-only join over tenant-filtered records and own-account fleet reports.
- **APPROVE** 9B8 re-pin `Server.registerCLIRoutes` — `internal/console/authcli.go:940–946`: new door has zero service-role permissions; registration itself writes no record.
- **APPROVE** 9B8 new unit `Server.recordFleetKeyFP` — `internal/console/fleetowner.go:116–168`: nonrecord owner-record create/append with identity checks and CAS; no instance or sidecar write.

## 3. Deferred-minor triage

Fix before merge:

- **Guard coverage of packages wholly excluded on Linux.** The guard must inspect same-module packages omitted entirely by its Linux package listing. Carry this into the guard fix above; it is an existing deferred item, not a new finding.
- **Plan-storage keyless-fleet skip.** `internal/console/planstorage.go:100–103` leaves pre-existing stores outside storage-deny enforcement indefinitely. This concerns billing enforcement independently of I2. Require a sealer only when the regrant would mint, following the healthy-store handling already used by scan doors.
- **Request-budget accounting.** Correct the “no new bucket reads” claim to include direct mode’s account listing/record reads and fleet-list stale-report fan-out.

The remaining deferred items may stay on the follow-up list. In particular, body reading under the account lock is bounded by the production server’s five-minute `ReadTimeout`; it is undesirable contention, but not an unbounded network-body wait.

## 4. Verdict

NOT READY.