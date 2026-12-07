**Verdict: READY AFTER FIXES.** No P1 at 370bbe983; seven P2s. Read-only review: nothing edited, no tests run.

## Round 1 status

**Astra**

| R1 | Status |
|---|---|
| P1-1 policy lock deadlock | Partly, now P2-1 |
| P1-2 last published revision unknown | Resolved (§6.1) |
| P1-3 doors bypass the stamp | Partly, now P2-2 |
| P1-4 attempt outlives its pointer | Resolved (per-row maximum written with `Version`) |
| P1-5 unsigned restart gains authority | Resolved (restarts carry no requirement); see P2-5 |
| P1-6 release acknowledges a newer restart | Resolved (moot) |
| P1-7 admitted size mutable | Resolved (`admittedSize`; the pin already honours a preset tier, `swaphold.go:539`) |
| P1-8 older reconcile undoes a refresh | Partly, now P2-3 |
| P1-9 older object suppresses the refresh | Resolved (behind retries; only closed settles) |
| P2-1 expiry on transient and fast paths | Partly, carried as P2-7 |
| P2-2 scope of "every swap" | Resolved |
| P2-3 shrink promise | Resolved |
| P2-4 meaning of a missing listing | Resolved |

**Fable**

| R1 | Status |
|---|---|
| P1-1 no path to the gate | Resolved |
| P1-2 pass reverts the hook | Partly, now P2-3 |
| P2-1 locking | Partly, P2-1 |
| P2-2 Synced revision not recorded | Resolved |
| P2-3 more doors | Partly, P2-2 |
| P2-4 unsigned restarts | Resolved |
| P2-5 hold forever | Partly, now P2-4 |
| P2-6 `NoteSize` | Resolved |
| P2-7 registry omitted | Resolved; version skew is P3 |

## P2

**P2-1 · §6.2: the lock paragraph is wrong about which doors hold the lock, and its helper would hang the demo door.**
- **Evidence:** canary create and both rollbacks already call `beginCopiesMutation` (`server.go:6610`, `:6104`, `apicli.go:1443`). The resign door holds no lock and is not listed (`apidigests.go:50-104`). Demo publication runs under `withDemoLocked`, which holds the app lock (`demo_store.go:531`), and that lock is a plain mutex (`applocks.go:41`).
- **Failure:** `beginCopiesMutation` takes the app lock again (`copiespublication.go:95`), so demo publication hangs at its promote stage (`demo_publish.go:140`). I did not confirm that claim transfer holds the app lock at `demo_claim_transfer.go:452`.
- **Fix:** drop the lock requirement. `published_revision` is by definition confirmed in the bucket, so an unlocked read can only stamp lower, which §6.1 already accepts. Otherwise, doors that hold the app lock take `lockAppNames` only, and resign takes both.
- **Family:** one acquisition per lock per publication.

**P2-2 · §6.2: "the console sets the stamp source" has no single place to happen.**
- **Evidence:** `signPointer` is the one funnel (`release.go:542`; callers `:1121`, `:1580`, `:1650`, `resign.go:142`), so the signer path is the right place. But the console builds a signer per call site.
  - Six sites pass a raw key to package functions that build `RootSigner` internally: `server.go:5947`, `:6432`, `:6663`, `pendinghandlers.go:589`, `:681` (`release.go:1271`).
  - The deploy-credential path uses a scoped signer (`apicli.go:1241`, `deployscope.go:159`).
  - The rest construct `RootSigner(s.cfg.Key)` inline.
- **Failure:** setting the source on one constructor leaves the others unstamped. The §8 door list omits demo rollback (`demo_publish.go:483`), pending fast-track and the scoped signer.
- **Fix:** one console helper returns the stamped signer, every listed site uses it, and a test fails on any console pointer write that bypasses it.
- **Family:** every console promotion binds the published policy.

**P2-3 · §6.4: the revision check orders writes that carry a revision, not clears.**
- **Evidence:** a clear leaves `policy_applied` alone, so it is exempt from the check. A pass reads its policies once (`reconcile.go:1744`) and writes later (`:1174-1181`).
- **Failure:** a pass that read "expired" clears a row the hook has just set to revision 12. `policy_applied` stays 12, so the gate's fast path admits the next swap with empty columns, and a successor starts with no egress allow until the next pass. The reverse also holds: a pass holding 12 writes it back after the hook's closed outcome.
- **Fix:** make `SetPolicy` conditional on the row still holding what the writer observed (columns and `policy_applied`), or skip the pass's write when the app's cache entry changed since the pass read it.
- **Family:** an older observation cannot overwrite a newer one.

**P2-4 · §6.5: "behind" has no bounded exit, and promoting again cannot end it.**
- **Evidence:** the requirement is a per-row maximum (§6.3), so a new stamp that is equal or lower changes nothing. `published_revision` can go down: adoption takes the bucket's lower revision while the counter keeps the maximum (`apppolicy_store.go:143-152`).
- **Failure:** a row that adopted a pointer stamped 12, on a bucket that now verifiably holds 9, waits forever. The only exit is an unrelated policy write that mints 13.
- **Fix:** after the 10-minute mark, a verified lower policy settles the requirement with an event line. Correct the "way out" paragraph.
- **Family:** anti-goal 4, a hold with no way out.

**P2-5 · §3 against §6.5: the gate is per row and "every cause", so restarts and config swaps wait too, and the back-off blocks the newer promotion.**
- **Evidence:** `deferHost` holds every attempt for the host (`queue.go:255-259`, `:401-411`).
- **Failure:** after 10 minutes the host is deferred for about 30. A new promotion, a restart and a config change all sit behind that deferral, and nothing wakes the queue when a pass raises `policy_applied`.
- **Fix:**
  - State in §3 that restarts carry no requirement but pass the row's gate.
  - Keep the back-off separate from `notBefore`, or reset it on a new build revision.
  - Poke the queue when a converge raises `policy_applied`.
- **Family:** a wait must not outlast its cause.

**P2-6 · §6.5: "one GET per retry" is not true on a fleet box.**
- **Evidence:** the hook needs each row's `Record` "from the provision store". Fleet boxes have no record view and read records by walking the bucket (`host/changeindex.go:56-71`).
- **Failure:** each 15-second retry costs the policy GET plus record reads. A failed record read has no outcome class.
- **Fix:** keep the last pass's records in memory (host, created-at, demo) and use those; a missing record is transient.
- **Family:** ruling 11.

**P2-7 · §6.5 and §6.6, carried from Astra P2-1: admission ignores the row's own expiry.**
- **Evidence:** the fast path takes `admittedSize` from the row whenever `policy_required <= policy_applied`. The row's `policy_expires_at` is only checked by a pass (`apppolicy_reconcile.go:213-221`).
- **Failure:** a swap between expiry and the next pass admits the expired size.
- **Fix:** the gate treats a row past `policy_expires_at` as unmet and refreshes.
- **Family:** revision equality cannot extend the signed lifetime.

## P3

- §6.2 cites `release.go:1630` and `:1672`; the builders are at `:1098`, `:1565`, `:1634` and `resign.go:142`.
- §6.1: rows with `pending = 0` and a non-empty `synced_etag` can be backfilled at migration, with no wait for the re-sign.
- §6.1: the policy door replies success when the Synced mark fails (`apipolicy.go:661-665`), so the next promotion stamps the old revision. Say so.
- §6.3: `SetVersions` has two other callers with a pointer in hand (`host/namedrecovery_active.go:141`, `:241`). State that they are out of scope.
- §6.3: adoption returns before `SetVersions` when the build is already live (`adopt.go:~1548`). Say that a same-version re-promotion raises nothing.
- §6.4: a mint should set `policy_applied` with the columns (`reconcile.go:2213`); a failed `SetPolicy` in the hook needs an outcome (transient).
- §6.4: "the same route incarnation" has no carrier in `SetPolicy` (`registry.go:2637`), which is keyed by host alone.
- §6.4: say what an old agent's write with no revision does during a roll.
- §6.5: the hook's converge should call `PolicyChanged` like a pass does (`reconcile.go:2284`).
- §6.5: show the waiting line once per run of waits, as `noRoomShown` does, not every 15 seconds.
- §6.5: `errPolicyBehind` must be exported for rollout to match it.
- §6.5: name how the activator knows it is on a fleet box.
- §6.6 and goal 3: say whether `admittedSize` replaces `pendingSize` on platform boxes too.
- §8: add the refresh-before-first-listing and after-refusal tests from Astra R1 P2-4.

## Brief items

| Item | Answer |
|---|---|
| 1. Signer-path stamp | Reaches every app pointer and nothing else (system pointers are a separate type). The construction sites and the lock paragraph fail: P2-1, P2-2. |
| 2. Monotonic requirement | Sound across channel advances, copies permits, agent restarts and forwarding. Its cost is P2-4. |
| 3. Never-lowered `policy_applied` | Stops stale writes that carry a revision; does not order clears: P2-3. |
| 4. Gate outcomes | No stale-size pass-through found beyond P2-7. Behind can hold forever (P2-4), the back-off blocks the exits (P2-5), and the read count is understated (P2-6). |
| 5. `admittedSize` | Closes the size-pass and hold-wake races. |
