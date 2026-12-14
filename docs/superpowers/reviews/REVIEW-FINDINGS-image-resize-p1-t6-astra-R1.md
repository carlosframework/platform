# Edge image resize plan 1, Task 6 — R1

Reviewed `5aadf742a..03ce5c10d` against revision 5 of the design and the updated Task 6 plan. Read-only review. No builds or tests run.

## P1

### 1. Claim creates cannot apply the keys with the authority they hold

**Fault family — Claim mutation authority and publication completeness.**

`internal/console/claim_create.go:107-115,118-130` passes the registration's lifecycle context to `publishedImageKeysLocked` after completing the claim. The record effect's mutation permit exists inside its callback (`internal/hostops/create_effects.go:102-116`, `internal/hostops/effect_runner.go:199-205`). It does not survive in `q.Context`.

The production store installed at `internal/console/claim_runtime.go:38-46,94` requires an app mutation permit for writes under `apps/` (`internal/hostops/mutation_classifier.go:110-111,372-380`, `internal/hostops/mutation_permit.go:82-112`). The lifecycle grant alone does not supply one.

There is a second failure path. When `Complete` returns pending, `finishClaimCreate` skips the apply entirely. Recovery completes the claim without applying keys (`internal/hostops/operations.go:146-177`). The claim fixture does the same at `internal/console/claim_invariant_fixtures_test.go:3035-3063`.

**Failure scenario.** Create an instance of an app with existing keys under HostClaim. The record is published keyless. An immediate completion attempts a write without the required permit, whose failure is only logged. A pending completion never attempts it. The resulting serving instance cannot verify the app's signed URLs.

**Fix.** Give the post-publication update a properly issued, registered mutation effect under the app lock. Cover both immediate completion and recovery of a pending create. Preserve the conditional record store's serving-state restriction (`internal/hostops/record_writes.go:149-156`). Test both outcomes through the production claim boundary.

### 2. The claim first-route path bypasses the apply completely

**Fault family — Every instance publication uses current app state.**

`internal/console/domainattach.go:292-300` dispatches directly to `attachClaimFirstRoute`. That function prepares an instance record, calls `RecordEffects`, completes the claim and bumps the serial (`internal/console/claim_first_route.go:31-45,58-59`). It neither takes the app lock around publication nor calls the new apply function. `internal/hostops/record.go:159-175` confirms that this is an ordinary instance record.

**Failure scenario.** An app already has an image key when its first static domain route is attached through HostClaim. Even a completely successful attachment leaves the new record without keys.

**Fix.** Route this publication through the same locked, authorized completion mechanism as finding 1. Add a first-route fixture with an existing key and assert the stored record's entries before any subsequent convergence.

### 3. Delete cannot complete when the default config bundle is absent

**Fault family — Idempotent deletion and recovery from partial writes.**

`internal/console/apiimages.go:331-333,353-365` unconditionally calls `appconfig.Apply` with an unset when deleting. `internal/appconfig/store.go:226-228` explicitly returns an error for an unset-only operation against an absent bundle. That error propagates through `internal/appconfig/store.go:150-153`.

**Failure scenario.** Mint the first key on an otherwise unconfigured app and fail the config write. Delete the key. State and records can be cleared successfully, but the reply reports `config.ok:false` and `complete:false`. Every subsequent delete returns the same incomplete result. A delete on a never-configured, never-minted app has the same problem.

**Fix.** Treat a confirmed absent bundle or absent variable as an already completed unset. Use the existing bundle read and conditional write interfaces to preserve concurrent config changes. Retain genuine read and write failures. Test both scenarios above.

### 4. Both private-storage gap tests block on the account lock

**Fault family — Executable concurrency witnesses.**

The instance create defers release of `lockAccountTimed` until the handler returns (`internal/console/apiinstances.go:2589-2593`, `internal/console/instancestoretrace.go:50-54`). The private-storage path releases the copies/app hold at `internal/console/apiinstances.go:2768-2773` while retaining the account lock.

The test provisioner waits for `resume` or context expiry (`internal/console/copies_upload_test.go:195-203`). `imgClaimPrivateGap` calls `during(cx)` synchronously before closing `resume` (`internal/console/apiimages_test.go:702-711`). Both callbacks issue image-key requests, which must acquire that same account lock (`internal/console/apiimages.go:251-258`).

Even if that contention were removed, the outstanding create registration prevents an exclusive app mutation (`internal/hostops/control_writer.go:274-279`).

**Failure scenario.** Both CI-only tests wait for a key change that cannot run until the paused create proceeds. The storage deadline eventually breaks the wait, outside the intended interleaving and after the key request's deadline.

**Fix.** Preserve production lock order and registration rules. Exercise the delayed publication through a controlled fixture that changes authoritative state while the record is prepared but unpublished, then resumes the real completion path. Separately test that actual competing doors serialize or refuse during a live registration. Require bounded waits and a joined create goroutine.

### 5. The image doors can mutate a replacement app after admission

**Fault family — App lifetime and linked-app authorization.**

`internal/console/apiimages.go:246-260` calls `instanceGate`, waits for the account lock, then calls `appSettingMutation`. The ordinary gate checks the link and app existence without retaining their identity (`internal/console/apicli.go:111-127`). `appSettingMutation` takes its own fresh admission at `internal/console/claim_route_writes.go:93-98`.

The existing identity-preserving gate explicitly addresses this race (`internal/console/apicli.go:130-152`).

**Failure scenario.** A request passes authorization for a local app and blocks on the account lock. The app is removed and recreated under the same name before the request obtains the lock. The fresh admission accepts the replacement, allowing the old request to mint, rotate or delete its keys. A changed link can similarly escape the original linked-policy decision.

**Fix.** Install `withAppAdmission` before `instanceGate` and pass the captured admission to `appSettingMutationAs`, following `internal/console/apiedgerules.go:208`. Add a test replacing the app between gate admission and account-lock acquisition. Require 404 and unchanged replacement state.

## P2

### 6. State validation accepts structurally invalid envelopes and missing fingerprints

**Fault family — Integrity of authoritative key state.**

`internal/console/apiimages.go:96-106` validates the version and `recordKeys()` projection only. The projection discards `sealed_to` and `created_at` (`internal/console/apiimages.go:63-71`). `internal/provision/imagekeys.go:56-68` checks decoded envelope prefixes only.

**Failure scenario.** A stored entry whose decoded envelope consists solely of `CSB2` passes the state reader. So does an otherwise valid entry with an empty fingerprint. Ensure can copy those values into config and records. The config writer explicitly leaves structural envelope validation to its callers (`internal/appconfig/store.go:251-255`).

**Fix.** Validate every stored entry with `appconfig.CheckEnvelope`, require the supported bound envelope version, validate fingerprint shape and required metadata, and reject an empty persisted state. Validate the complete candidate before writing it too, including duplicate kids after rotation. Add malformed-state tests asserting no downstream writes.

### 7. The fresh-console retry test sends its request to the original console

**Fault family — Recovery without process-local state.**

`internal/console/apiimages_test.go:191-205` constructs a fresh server and assigns `fx.srv = fresh`. The HTTP listener closes over the separate local `srv` variable in `internal/console/server_test.go:124-131`. `imgDo` continues to use that listener (`internal/console/apiimages_test.go:50-58`).

**Failure scenario.** An implementation relying on the original server's in-memory mint result could pass the test. The fresh server never handles the retry.

**Fix.** Serve `fresh` through a new test listener or dispatch the authenticated request directly to it. Assert that the retry uses the previously stored envelope and fingerprint.

### 8. The image-key witness misses skipped applies and entire fixture families

**Fault family — Completeness of the record-publication witness.**

- `internal/console/image_keys_witness_test.go:31-34` silently returns for other store shapes.
- `internal/console/claim_invariant_world_test.go:570-610` constructs the claim fixture independently and never installs the witness.
- `internal/console/replicadeploy_test.go:313-314` replaces and then clears `putWitness`.
- `internal/console/image_keys_witness_test.go:60-89` checks only changed key values and final test state. It cannot detect a skipped apply repaired by a later request, or an apply that temporarily installs stale keys and subsequently corrects them.
- `internal/console/image_keys_witness_test.go:107-110` treats every read failure as a disappeared record.
- `internal/console/image_keys_witness_test.go:81-82,97-100` skips final checks on failed tests, and the lax exemption's later-registered cleanup removes it before the witness cleanup runs.

**Failure scenario.** The missed claim first-route publication in finding 2 is invisible to this witness. A later rotation can also conceal a broken ordinary creation path.

**Fix.** Install a composable observer at the underlying store in ordinary and claim fixtures. Track publications and successful applies per request or lock hold, compare applied keys to authoritative state at the write, and distinguish confirmed absence from read faults. Make exemptions specific to declared failures and preserve them through verification. Add negative controls proving that skipped and stale applies fail the witness.

### 9. The interleaving test accepts an interleaving that never happened

**Fault family — Executable concurrency witnesses.**

`internal/console/apiimages_test.go:477-487,526-564` pauses only `Put` operations. It cannot pause the final listing. `imgAwaitLockWaiter` silently returns after five seconds without observing a waiter (`internal/console/apiimages_test.go:757-773`). The rotation holds the account lock, which the ordinary create must acquire before its publication lock.

**Failure scenario.** The test can serialize all creates behind the account lock, spend five seconds per step polling the wrong lock, and still pass. It never demonstrates the required re-list interleaving.

**Fix.** Use explicit signals for each named operation, including the second `List`. Observe the actual blocking boundary and fail if it is never reached. Assert convergence after each iteration, with bounded cleanup for paused requests.

### 10. Ship convergence skips releases without asset declarations and partial deletions

**Fault family — Recovery of incomplete record fan-out.**

`internal/console/apiship_assets.go:122-127` returns before image convergence when the release declares no asset folders. `internal/console/apiship_assets.go:151-159` returns again when authoritative state is absent. `TestShipConvergesImageKeys` covers only a release declaring assets and an existing state (`internal/console/apiimages_test.go:414-426`).

**Failure scenario.** A failed key write remains unrepaired on a subsequent ship without asset folders. A failed record clear after deletion remains unrepaired even on an asset-bearing ship.

**Fix.** Separate image-key convergence from asset-generation eligibility. Cover absent state when records still carry keys, without minting anything. Exercise both cases and ensure the ship's record writes have app mutation authority in claim mode.

### 11. Several tests accept success without proving the intended transition

**Fault family — Behavioural test coverage.**

- `internal/console/apiimages_test.go:291-305` tests fleet rotation without an existing key. It accepts any non-200 response, so IMG-16 alone satisfies the test.
- `internal/console/apiimages_test.go:416-426` discards the initial mint result and never establishes that the targeted record missed its keys.
- `internal/console/apiimages_test.go:432-450` discards the rotation result and does not require distinct old and new signers.
- `internal/console/apiimages_test.go:590-635` creates the replacement record directly through `provision.CreateRecord`, bypassing the console creation path the test is intended to verify.

**Failure scenario.** A broken fleet rotation gate, ineffective failure injection, failed rotation or broken replacement-app creation hook can pass its corresponding test.

**Fix.** Establish each precondition explicitly, check response status and completeness, verify distinct signers, and create the replacement instance through the console.

## P3

### 12. The retry comment incorrectly includes rotation

**Fault family — Operator recovery guidance.**

`internal/console/apiimages.go:294-297` says retrying the same door finishes partial work. Rotation always draws another key at lines 309-317. The plan's gap 4 specifies `images key` as the recovery command.

**Failure scenario.** Following the comment after a partial rotation retires the oldest key one rotation earlier than intended.

**Fix.** Document ensure as the recovery operation for partial mint and rotation, and delete as the recovery operation for partial deletion. Pin the distinction in the later CLI guidance test.

**NOT READY**