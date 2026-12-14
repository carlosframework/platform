# Edge image resize plan 1, Task 6 — Astra R2

Reviewed `03ce5c10d..811ee9289` and the deploy version resolution at `0753a8473` against design revision 5 §5 and the updated Task 6 plan. Read-only review. No builds or tests run.

## P1

None. All five round-one P1 scenarios are closed by the current implementation.

## P2

### 1. Delete cannot remove an undecodable key state

**Fault family — Integrity and recovery of authoritative key state.**

`internal/console/apiimages.go:108-114` discards the object's etag and returns an ordinary error when `json.Unmarshal` fails. Only a successfully decoded state that fails `valid()` returns `imageKeyStateInvalid` with its etag. The delete exception at `apiimages.go:396-405` handles only the latter.

**Failure scenario.** A truncated JSON object, an incorrectly typed field or an invalid `created_at` timestamp makes all three doors return 502. Delete cannot remove the object or clear the existing config and record entries. `TestInvalidKeyStateIsNeverSpread` (`internal/console/apiimages_test.go:835-858`) exercises only a decodable object with an invalid envelope.

**Fix.** Return the observed etag and `imageKeyStateInvalid` for decoding failures after a successful store read too. Preserve genuine store errors. Exercise malformed JSON and an invalid timestamp, requiring ensure and rotation to refuse and delete to remove the exact observed object and clear downstream entries.

### 2. State validation still accepts malformed fingerprints

**Fault family — Integrity of authoritative key state.**

`internal/console/apiimages.go:143-153` requires only a nonempty `sealed_to`. The canonical representation is `sha256:` followed by 64 lowercase hexadecimal characters (`internal/appconfig/fingerprint.go:9-19`). The malformed-state fixture at `internal/console/apiimages_test.go:838` supplies `"x"` alongside an independently invalid envelope.

**Failure scenario.** An otherwise valid entry with `sealed_to:"x"` passes the state reader. A publication or ship can distribute its envelope, and rotation can preserve the malformed entry as the previous key. Ensure's fingerprint comparison protects its own config write but does not validate the state for those other callers.

**Fix.** Validate the canonical fingerprint shape for every entry in `valid()`, independently of the current deployment fingerprint. Add a case with a structurally valid envelope and malformed fingerprint as its only defect.

### 3. The interleaving test still misses the final listing and can hang on failure

**Fault family — Executable concurrency witnesses.**

`internal/console/apiimages_test.go:589-605` measures the operation count of a rotation over the original three records. Each iteration then creates another record (`:634-640`), adding another record write before the final listing in the next rotation. The target ordinal advances by one each iteration, so the final listing moves away at the same rate. The test discards the operation name at `:615`, accepts an early finish at `:628-630`, and checks convergence only after the loop at `:665-666`.

There is also no cancellation path for the paused handler at `:563-565`. The waiter failure at `:643-645` exits before sending `resume`. The fixture closes its HTTP server in cleanup (`internal/console/server_test.go:132`), which waits for active handlers.

**Failure scenario.** Removing the second listing from `imageKeysFanOut` still leaves enough counted operations to pass. A regression preventing the create from reaching the account lock instead strands the rotation handler and can hang fixture cleanup.

**Fix.** Use a fresh fixture per named step or keep the record population constant. Select the second listing of `provision.RecordsPrefix` explicitly, require every target to be reached, and check convergence after each iteration. Give both pause operations a cancellation path and release and join both requests on every failure exit.

### 4. A later fan-out can still conceal a skipped publication apply

**Fault family — Completeness of the record-publication witness.**

`internal/console/image_keys_witness_test.go:137-139,152-156,178-200` records the latest create and latest apply for each record key. It checks their ordering only at fixture cleanup. The same completion hook is called by publication and ordinary fan-out (`internal/console/apiimages.go:187-208,218-222,264`).

The negative control at `internal/console/image_keys_witness_test.go:290-300` covers a skipped apply with no subsequent repair. It does not cover a skipped publication apply followed by a successful later fan-out.

**Failure scenario.** Remove a creation hook, create an instance, then rotate its app's keys. The rotation supplies an apply with a later sequence number and restores the expected record contents. Both witness checks pass even though the creation request returned without applying the app's state.

This also leaves the new distinction between fresh and previously landed records insufficiently exercised. `TestRotationBeforeAllocationRecovery` (`internal/console/apiimages_test.go:751-767`) fails the original record write, so it covers replay creation only. It never exercises the already-landed branch at `internal/console/lifetimes_recovery.go:222-229`.

**Fix.** Require the publication apply before the creating request or app-lock hold ends. Add a negative control where a subsequent rotation repairs the record. Use the existing commit-failure fixture (`internal/console/lifetimes_create_test.go:885-886`) to verify that a keyed record receives its keys before the failed allocation commit and that recovery clears previously landed keys when authoritative state has disappeared.

### 5. The replacement-app test misses the original admission race

**Fault family — App lifetime and linked-app authorization.**

The production fix correctly captures admission before `instanceGate` and passes it through the account-lock wait (`internal/console/apiimages.go:334-352`).

However, `TestImageKeyDoorOnAReplacedAppIs404` replaces the app through `appSettingHook` (`internal/console/apiimages_test.go:806-829`). That hook runs inside `appSettingMutationAs` (`internal/console/claim_route_writes.go:106-112`), after the old `appSettingMutation` would already have obtained its fresh admission (`:93-98`).

**Failure scenario.** Restoring the round-one implementation that admits the app again after acquiring the account lock still passes this test. The replacement occurs after either implementation has captured the identity it will compare.

**Fix.** Hold the account lock, start the request, establish that it has passed the gate and is waiting for that lock, replace the app, then release the lock. Require 404 and unchanged replacement state. Bound and join the request on failure.

## P3

### 6. The landed-record retry log promises a ship repair that cannot happen after deletion

**Fault family — Operator recovery guidance.**

`internal/console/apiimages.go:231-234` promises that the next key change or ship retries a failed landed-record convergence. `internal/console/apiship_assets.go:165-172` deliberately skips convergence when authoritative state is absent.

**Failure scenario.** Recovery fails to clear a previously landed key after deletion. An operator following the log ships again, and the stale record remains unchanged.

**Fix.** Name the delete door as the retry when clearing keys, or use wording that does not promise a ship will finish every recovery.

## Verified closures

- The three host-claim doors refuse before entering key mutation, and ship skips convergence. The removed claim completion hook is no longer needed under the stated exclusion.
- Delete skips an absent config variable, including an absent default bundle. `appconfig.Get` supplies an empty manifest in that case.
- The production admission fix preserves the gate's lifetime and link through mutation.
- Fresh creates skip the record read only when state is absent. Previously landed allocations take the full apply, and publication precedes allocation commit.
- The deployment sealer checks binding and the deployment fingerprint. Fleet registration rejects the deployment's own fingerprint. Ensure refuses an existing key after placement on a fleet with its own key.
- The fresh-console retry now reaches the new listener. The fleet rotation, ship convergence, signer and recreated-app tests establish the relevant preconditions.
- The deploy resolution includes the resolved image sizes in the content-derived version and sorts them before hashing, preserving order independence.

**READY AFTER FIXES**