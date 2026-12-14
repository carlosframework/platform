# Review findings: edge image resize plan 1, Task 6, round 1 (Fable)

Reviewed `git diff 5aadf742a..03ce5c10d` at 03ce5c10d against spec revision 5 §5 and plan 1 Task 6. Read only: nothing was built or run, so every claim below rests on reading the code. The claim-world tests were not run here (CI only).

**Verdict: READY AFTER FIXES.** No P1. Four P2, then a P3 follow-up list.

## P1

None.

## P2

### P2-1. Delete is not idempotent on an app with no default config bundle

- **Problem.** `applyImageKeyConfig` unsets `CARLOS_IMAGE_KEY` with an unset-only `appconfig.Apply` whenever there is no current entry. `appconfig` refuses an unset-only write when the bundle object does not exist, so the door reports the config part as failed and `complete:false`, every time.
- **Evidence.** `internal/console/apiimages.go:355-356` (unset-only `Apply`), `:361-364` (any error becomes `Config{OK:false}`), `:333` (`complete` needs `Config.OK`). `internal/appconfig/store.go:226-228`: `if !found && len(sets) == 0 { return ... "has no %s bundle — nothing to unset" }`. The console's own precedent guards this: `internal/console/inference_ops.go:575-579` reads the bundle and unsets only when the var is present.
- **Failure scenario.** An app that never had a config value and never had an image key: `DELETE .../images/key` answers 200 with `config.ok:false`, `complete:false`, and a retry never completes. Spec §5: "Delete is idempotent: with no key left it still clears the config value and every record." No test covers it: both delete tests mint first, which creates the bundle (`apiimages_test.go:238`, `:259`).
- **Fix.** Before the unset, `appconfig.Get` the default bundle and skip the write when the var is absent (as `inferenceApplyVar` does). This also stops a repeated delete from rewriting the bundle and touching the config generation for nothing. Add a test: delete on an app with no bundle answers `complete:true`.
- **Fault family.** Idempotent retry / failure semantics.

### P2-2. Two claim-world publication paths publish a record without the apply

- **Problem.** The plan lists `claim_first_route.go` among the sites to hook; it is untouched. And `finishClaimCreate` applies keys only when both the record effects and the claim completion succeeded.
- **Evidence.**
  - `internal/console/claim_first_route.go:41`: `request.Authority.RecordEffects(...)` publishes the first-route instance record. No `publishedImageKeysLocked` call follows, and the path holds no app lock at all (`domainattach.go:270` takes only `planLock`; `grep lockApp claim_first_route.go claim_create.go` is empty), so it is not serialised with a key door either.
  - `internal/console/claim_create.go:119-131`: the apply sits inside `if err == nil` after `Complete`. When `RecordEffects` succeeds and `Complete` fails, the record is published, the handler answers 202 (`:135-143`), and nothing gives the record keys.
- **Failure scenario.** Host-claim console, app with key state. (a) A domain attach creates the app's first route: the record is published with no keys, and a rotation running at the same moment can list before it exists. (b) A create whose completion write fails. In both, signed URLs answer 403 on that host until the next key door or the next ship that declares asset folders. Fail closed, and host claims are shelved (`domainattach.go:293-296`), which is why this is P2 and not P1.
- **Fix.** In `attachClaimFirstRoute`, take the app lock around the record effects and call `publishedImageKeysLocked` after them. In `finishClaimCreate`, call it whenever `RecordEffects` returned nil, before looking at `Complete`'s error.
- **Fault family.** Spec §5 invariant: no record published outside the lock-and-apply.

### P2-3. Ensure spreads a deployment-sealed key onto an app that has since moved to a fleet with its own key

- **Problem.** The sealer check (IMG-17) and the owned-environment check (IMG-28) run only inside `mintImageKey`. An ensure that finds existing state skips both and writes the state's envelope into the default bundle and every record.
- **Evidence.** `internal/console/apiimages.go:304-318`: `mintImageKey` is reached only when rotating or when there is no current entry; otherwise `next = st` and `:331-332` apply config and fan out unconditionally. The place door refuses exactly this state: `internal/console/fleets.go:1043-1052` refuses a move while any sealed value cannot be opened by the new boxes, and its message (`fleets.go:820-826`) tells the user to `carlos secrets unset` each one and run place again.
- **Failure scenario.** App has an image key. The user places it on a fleet with its own secrets key; place refuses, naming `CARLOS_IMAGE_KEY`; the user unsets it as told and place succeeds. Key state and record entries remain. Any later `carlos images key` answers 200, `complete:true`, and writes the deployment-sealed envelope back into the fleet app's default bundle, the value the place door exists to keep out, on boxes that may not hold the key to open it. I did not trace what a box does with a secret it cannot open at render time.
- **Fix.** On ensure with existing state, run `chooseSealKey` and refuse with IMG-17 when `c.fleet != ""` or the current entry's `sealed_to` is not the deployment key's fingerprint; delete stays allowed. Add `imageKeyEnv` to `mintedVarNames` (`fleetsecretskey.go:669`) so the stale report classes it as console-minted, and to `platformManagedKeys` (`teamenv.go:36`) so a team's `PUT /config` cannot set it and adopt and fork do not copy it. The place guidance ("set each again") does not fit this var; that is a copy row for a follow-up.
- **Fault family.** Trust boundary: which key an envelope is sealed to versus which boxes serve the app.

### P2-4. The witness cannot catch a creation path that skips the apply, and nothing shows it fires

- **Problem.** The end-of-test rule compares each created record with the app's key state. With no key state, a record with no keys passes, so a path that never calls the apply passes in every test that does not mint first. P2-2's unhooked site is the proof: the witness is installed and green.
- **Evidence.** `internal/console/image_keys_witness_test.go:115-121` (the comparison; `want` is `""` without state). Creation paths exercised with key state: the plain create door (`apiimages_test.go:456`, `:494`), one recovery replay (`:663`), the copies claim create (`:736`, CI only). Not exercised with key state, so removing their hook fails no test: `domainattach.go:339`, `lifetimes_recovery.go:224`, the `committedElsewhere` branch at `lifetimes_create.go:553`, the plain claim create, seed, import, seed file, demo publish, demo claim seed. The plan's `TestEveryCreatedRecordIsKeyless` does not exist as a test, and no test makes a console-attributed write that should trip either rule.
- **Smaller holes in the same file.** `:31-34` returns silently when the store is not a `*deletableStore`. `replicadeploy_test.go:313-314` replaces the chained witness without calling it, then stores nil; `inference_budget_test.go:141` stores nil. The plan names `replicadeploy.go` as a writer the witness must see unchanged. The `t.Failed()` skip at `:81` is fine: the violations are still reported.
- **Fix.** Make the second rule independent of whether a test minted: record, per created key, that `applyImageKeysLocked` ran for that app after the create (the store's `getHook` sees its read of `image-keys.json`; `stackHasConsoleFunc` identifies the caller), and fail a created record with no apply after it. Or seed key state in the fixture for the fixture apps. Add a self-test that makes a console-attributed write carrying keys and one create with no apply, and asserts the witness reports both. Chain rather than replace in `replicadeploy_test.go`.
- **Fault family.** Test that passes with a broken implementation.

## P3 (follow-up list)

1. **`TestKeyRetryAfterConfigFailureInAFreshConsole` never uses the fresh server.** The fixture's handler closes over the local `srv` (`server_test.go:124-127`); assigning `fx.srv = fresh` (`apiimages_test.go:199`) does not reroute requests. The retry runs on the old server. The "no new kid" assertion still holds; the "fresh console" claim is untested. Serve `fresh` from its own `httptest.NewServer`, as `apidbforward_test.go:963-968` does.
2. **`TestDeletionDuringThePrivateStorageGap` passes with the hook removed** (`apiimages_test.go:748-755`): a created body never carries keys, so "holds none" is true either way. Delete then mint again inside the gap to make it bite.
3. **`TestFleetAppWithOwnKeyIsRefused` does not test rotation's IMG-17** (`apiimages_test.go:295-305`): the app has no key, so `rotate-key` answers IMG-16, and the test only requires "not 200".
4. **`imgAwaitLockWaiter` gives up silently after 5 s** (`apiimages_test.go:760-773`), turning an interleaving step into a sequential one that still passes. Fail or log when it times out.
5. **"A retry of the same door finishes them" is wrong for rotate** (`apiimages.go:294-297`). Retrying a rotation whose config or fan-out failed mints a third key and retires the previous one, breaking "URLs keep working through one rotation". The retry must be the ensure door; say so in the comment and hold Task 14's CLI to it.
6. **`shipConvergesImageKeys` returns true whenever state exists** (`apiship_assets.go:151-167`), so every ship of a keyed app bumps the serial (`:127`) even when no record changed. Its doc says "true when it applied anything". It also compares only `held.app` (`:160`) where its sibling compares account and app (`apiship_rootfs.go:385`), and it never runs for a ship that declares no asset folders (`:123-125`) although the log lines promise "the next ship".
7. **`publishedImageKeysLocked` drops `os.ErrNotExist` without a log** (`apiimages.go:150`) for a record the caller has just published. That case deserves the log line most.
8. **The state is not validated before it is written, and a bad state blocks delete too.** `imageKeyChangeLocked` writes `next` without `ValidImageKeys` (`apiimages.go:314-322`); any state the read refuses makes all three doors answer 502, delete included (`:299-302`), with no way out but editing the bucket.
9. **One 15 s deadline covers the whole door** (`apiimages.go:251`, `apiinstances.go:60`): state, config, two listings and a read plus write per record. A large app reports `complete:false`, and a retry still reads every record.
10. **The keys are applied only after the allocation commit** (`lifetimes_create.go:520-563`). If the commit fails after the record write, the record stands keyless until recovery's landed branch (`lifetimes_recovery.go:224`), which no test runs with key state.
11. **The plan note says `CheckEnvelope` refuses v1; it accepts v1** (`appconfig/crypto.go:537`). Harmless: the mint always seals bound, and `ValidImageKeys` and `checkUnboundSets` refuse v1.

## Checked and found sound

- **Locks on the hooked sites.** `createRecordMarked` (`hostsused.go:775-779`), `withRecordLock` (`recordlock.go:20-26`), `allocRecordLocked` and recovery, `finishCopiesClaimCreate` re-taking the lock through `beginCopiesMutation` (`copiespublication.go:441-446`; the empty `copiesHeld{}` marker at `apiinstances.go:2771` does not match, so the lock is taken). Seed, import, seed file, demo publish, demo claim seed and the lifetimes first route all go through the hooked funnels. Sidecar records live under another prefix and carry no keys.
- **Lock order.** The doors take account then app (`apiimages.go:255-258`, `claim_route_writes.go:112`), as `applocks.go` requires. Both ship handlers hold no app or account lock at their four `mintShippedAssets` calls, so `shipConvergesImageKeys` cannot self-deadlock or invert. Two doors cannot race: both hold the app lock from the state read through the fan-out.
- **Key handling.** `crypto/rand` key, sealed with a bound sealer on the deployment key only (`apiimages.go:385`, `:399-400`; `sealkey.go` returns `fleet == ""` only with the deployment key), CSB2 asserted by the mint test, `sealed_to` from the sealer, plaintext neither logged nor returned. The state read refuses a wrong version, an undecodable body or keys `ValidImageKeys` refuses. A retry copies envelopes and needs no private key.
- **CAS.** `Put` with `""` is create-only (`release/store.go:46-50`); delete is `DeleteIfMatch`, never an unconditional fallback, and every production store implements it.
- **Gates.** Three routes, `kindCLI`, Operate only, `linkedRefuse`, claim route list and invariant fixtures present; a gone or replaced app answers 404 through `errSettingAppGone`.
- **Tests that do bite.** Mint, twice-converges, rotate, rotate twice, partial fan-out, ship converge, owned environment, rendered config, signer round trip, rotation in the private-storage gap, rotation before recovery, and the interleaving test (when its waiter is reached) would each fail with the corresponding code removed.
