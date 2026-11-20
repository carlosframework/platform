Found **3 P1s and 2 P2s**. Reviewed the requested revision; HEAD only adds the review brief. No files changed or tests run.

1. **P1 — Task 16 protects instance deletion, but app purge bypasses the cleanup invariant.**

   **Evidence:** The plan guards `importDeleteRule` at `docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:609`. However, `internal/console/ownership.go:635` sends app purge directly to either lifetime retirement or `release.PurgeApp`. The lifetime path retires each present record at `internal/console/lifetimes_purge.go:125`; the legacy sweep deletes app keys at `internal/release/trash.go:401`. Neither requires a fleet seed’s `rolled-back` state.

   **Failure scenario:** An aborted fleet file seed holds its hostname because its box is offline or replica objects remain. Trashing and purging the app removes that record without any owning-box cleanup proof. This bypasses `rollbackFleetFileSeed` entirely.

   **Fix:** Add an explicit task guarding app purge and other record-retirement entrances against unfinished fleet file seeds, including lifetime-enabled and legacy paths. Refuse before destructive work begins; only permit cleanup after the existing rollback proof. Test manual purge and automatic expiry with an offline owner and remaining replica objects.

   **Fault family:** Abandonment — hostname release requires owning-box cleanup proof.

2. **P1 — Task 15 calls `finishSeed` while holding a lock it reacquires.**

   **Evidence:** The plan places the `rolledback` transition and `finishSeed` under `withRecordLock` at `docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:558`. That helper acquires the app lock (`internal/console/recordlock.go:20`). With lifetimes enabled, `finishSeedOnce` calls `retireRecordWithLifetime` (`internal/console/seedfinish.go:134`), which enters `withAppHost` (`internal/console/lifetimes_retire.go:89`) and acquires the same app lock (`internal/console/lifetimes.go:206`). The lock is a non-reentrant mutex (`internal/console/applocks.go:41`).

   **Failure scenario:** A valid `rolledback` report changes the state, then hangs during finish. It holds the app lock indefinitely, blocking subsequent app mutations and sweep completion.

   **Fix:** Authenticate again and perform the transition under `withRecordLock`, then release it before calling `finishSeed`. Its existing seed-ID/state checks and CAS protect finishing. Exercise the complete handler with lifetimes enabled.

   **Fault family:** Lock ownership — no recursive acquisition of the app mutex.

3. **P1 — Task 5 leaves region file uploads subject to the import-only one-box restriction.**

   **Evidence:** The plan explicitly allows region file seeds without a one-box restriction at `docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:215`, but its upload changes at lines 222–224 do not replace the readiness call in `handleAPIImportUpload`. That call is `seedRegionReady(..., true)` at `internal/console/apiinstanceimport.go:416`; `true` rejects multiple region boxes at `internal/console/seedfloor.go:97`. Task 16 explicitly changes the fleet upload re-check, but no equivalent region-file dispatch is specified.

   **Failure scenario:** On a supported, non-HA region with two ready boxes, begin succeeds and reserves the hostname, but PUT refuses because “An import needs a region with one box.”

   **Fix:** Specify upload readiness dispatch explicitly: imports retain `seedRegionReady(..., true)`; region file seeds use `seedFileReady`; fleet file seeds use `seedFleetReady`. Add a two-box region begin-through-upload test.

   **Fault family:** Admission consistency — an accepted file-seed placement must remain uploadable.

4. **P2 — Task 16’s snapshot sweep excludes trashed apps.**

   **Evidence:** The planned fleet enumeration uses `fleetPlacedApps` at `docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:607`. That helper passes `includeTrash=false` (`internal/console/fleetsecretskey.go:361`), ultimately selecting only `deleted_at = 0` apps (`internal/console/store.go:2077`). Existing snapshot cleanup explicitly covers aborted seeds in trashed apps (`internal/console/seedsweep.go:285`).

   **Failure scenario:** Trash an app with an abandoned fleet seed whose hostname remains held. Its deployment-bucket snapshot is excluded from subsequent sweeps, contrary to R3-3’s requirement that abandonment releases the snapshot independently of the record.

   **Fix:** Enumerate retained fleet apps including trash, with a test proving that the snapshot disappears while the aborted record remains.

   **Fault family:** Snapshot retention — held hostnames must not retain abandoned upload data.

5. **P2 — Task 16 does not define deletion responses for most terminal failure reasons.**

   **Evidence:** The delete table only covers `aborted` with no reason or FS-30 (`docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:611`). Task 15 also writes FS-27, FS-28 and FS-29 through `failed` (lines 553–560); Task 5 writes upload-failure reasons (line 224).

   **Failure scenario:** Deleting a seed aborted for a mismatch, invalid database or pre-existing copy reaches an unspecified branch. The current import fallback cannot supply the intended fleet-specific response.

   **Fix:** Define refusal for **every** aborted fleet file seed, regardless of reason. FS-30 may select its specialized explanation; all other reasons must still preserve the hostname. Add table coverage for each terminal reason.

   **Fault family:** Abandonment — error reporting must never bypass the hostname hold.

**NOT READY**