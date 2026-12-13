Reviewed round 1 against `3791cfaf`. The checkout’s subsequent commit adds only the review brief. No files changed; no test suites run.

1. **P1 — Plan 1, Task 6: prepared creations can publish retired keys after rotation.**

   **Evidence:** [Plan 1:293](docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md#L293) places stamping around `PrepareInstance`. However, `apiinstances.go:2525–2535` prepares the claim record, then releases the app lock for private-storage provisioning. `copiespublication.go:333–357` reacquires the lock and publishes the already-prepared body without rebuilding it. Likewise, `lifetimes_create.go:151–157` persists a record body that `allocRecordLocked` later writes verbatim at line 489; recovery invokes that writer at `lifetimes_recovery.go:231,237`.

   **Failure scenario:** Creation saves keys K0, releases its lock, and a deletion or two rotations completes. The fan-out’s final listing cannot see the unpublished record. Creation then publishes K0, restoring acceptance of retired signatures.

   **Fix:** Extend Task 6 to cover the actual publication and recovery paths. Reconcile the current key state under the app lock at publication, including persisted creation bodies, through a mechanism compatible with claim-effect replay. Test rotation/deletion during the private-storage gap and before allocation recovery.

   **Invariant:** Spec §5: no record may be published from key state older than the latest completed change.

2. **P1 — Plan 1, Task 11: the local handler omits the upstream identity check.**

   **Evidence:** The processing order at `2026-11-10-edge-image-resize-plan-1-edge.md:425` uses `localAssetCatch`’s route checks and `For(host)`, but does not require `assetUpstreamMatches`. That check is separate from `localAssetCatch`: `internal/edge/assetcatch.go:246–249,257–278`. The existing local asset handler checks it before any cache lookup at lines 305–311. Task 12 explicitly includes it for source-fill hops at plan line 465.

   **Failure scenario:** An alias changes owners while the policy and edge snapshots disagree. The image handler authorises using the previous owner’s keys and generation, then serves that owner’s cached variant or fetches the new owner’s source into the previous owner’s cache namespace.

   **Fix:** Require `assetUpstreamMatches(a, up)` before local authorisation, lookup or acquisition. Refuse disagreement without forwarding the image URL. Add warm-cache and cold-source tests with deliberately mismatched snapshots.

   **Invariant:** Asset-cache ownership isolation: publication, cache identity and actual upstream must agree.

3. **P1 — Plan 1, Tasks 14–15: agent-writable state can remove the rollback fence.**

   **Evidence:** Plan line 515 makes the agent owner of `image-resize/state.json`. Line 534 permits rollback when that file is absent and `host.env` is unarmed, or when its supplied disarm time is old enough. `openBeneath` checks path and inode safety, not the authenticity of the timestamp (`internal/host/systemapply_unix.go:23–32`). The census description’s claim that this input “can only add a refusal” at plan line 96 is therefore false. This also conflicts with `AGENTS.md:370–374`.

   **Failure scenario:** Immediately after `host.env` is disarmed, the agent deletes the state file or writes an old disarm time. Root permits rollback while far edges can still hold fresh `img` publications.

   **Fix:** Keep arming history and the disarm timestamp in root-owned state, updated from a trusted observation of the switch transition. Agent input must not clear or backdate it. Test deletion, backdating and replacement attempts alongside the existing malformed-file tests.

   **Invariant:** Spec §6: rollback below protocol support remains refused throughout the complete drain window.

4. **P1 — Plan 1, Task 6: the retry procedure requires plaintext the console cannot recover.**

   **Evidence:** Plan lines 298–304 persist only sealed keys, then instruct every ensure/retry to obtain the current key’s `Value()` and seal it again for config. The console deliberately has no decryption key (`internal/console/apiconfig.go:8–18`). `appconfig.Apply` accepts an already-sealed `Var` (`internal/appconfig/appconfig.go:176–180`, `generation.go:129–134`).

   **Failure scenario:** The state write succeeds, the config write fails, and the console restarts. `carlos images key` cannot reconstruct the plaintext required by the specified retry mechanism. A normal repeated ensure has the same problem.

   **Fix:** Reapply the existing state envelope directly as the config secret, with the appropriate `SealedTo` fingerprint. Test failure immediately after the state write followed by a fresh console process. Also make deletion retries idempotent: plan line 124’s refusal for deletion with no key contradicts line 74’s retry promise once deletion has already removed the authoritative entries.

   **Invariant:** Authoritative key state must support recovery of every partial fan-out without rotating or recovering plaintext.

5. **P1 — Plan 1, Tasks 11–12: the backhaul scrubber removes image-source acknowledgements.**

   **Evidence:** Plan lines 411 and 461 add the new acknowledgement and expiry headers to `clientScrubVocabulary`; Task 12 consumes `backhaulProxy` at line 459. That proxy always calls `scrubBackhaulResponse` (`internal/edge/edge.go:4603–4605`). Its fill mode preserves only `assetAckHeader` and `assetExpiresHeader` (`internal/edge/assetcatch.go:997,1381–1387`). No task specifies an image-source preservation mode.

   **Failure scenario:** The home correctly sends an acknowledged 200 and meters nothing. The proxy removes the acknowledgement before verification. The far edge discards the source and returns an unmetered 503. Every cold far-edge resize fails, and neither edge counts the visitor request.

   **Fix:** Add a distinct internal image-source mode and keep set to the backhaul scrubber; retain only that mode’s acknowledgement and expiry. Update `scrub_guard_test.go`’s permitted sites and test the complete proxy path.

   **Invariant:** Spec §6: acknowledged internal fills reach verification, and visitor delivery is metered exactly once.

6. **P1 — Plan 1, Task 12: the source-fill hook runs after returns that bypass its mandatory 409.**

   **Evidence:** Plan line 456 inserts the hook at the existing asset-fill hook, `internal/edge/edge.go:2588`. A verified hop whose route has disappeared already returns at `edge.go:2215–2225`, before the meter is installed at lines 2492–2520. Import and disabled-plan refusals also precede the proposed hook at lines 2444–2450.

   **Failure scenario:** A far edge still has an `img` publication after the home removes the route. The home returns the ordinary stale-hop 503, with no acknowledgement and no metering. Task 12 then treats it as an unacknowledged fill and suppresses far-edge metering too.

   **Fix:** Recognise verified image-source requests before these ordinary-hop exits. Route every inability to serve them through the bodyless, unmetered 409 path. Add a two-real-edge test that removes the home route while retaining the far publication and asserts exactly one visitor request is counted.

   **Invariant:** Spec §6: an image-source request the home cannot serve never falls back to ordinary-hop handling.

7. **P1 — Plan 2, Tasks 2–4: the worker and engine dependencies form an import cycle.**

   **Evidence:** Plan 2 lines 127–131 put `Engine`, `Result`, `readOrientation` and `hasMetadata` in `internal/imageworker`. Lines 143–148 require the separate `internal/imageengine/wasm` package to consume those definitions, while `imageworker/worker_linux.go` imports that engine for `defaultEngine`. Lines 165–169 also require the separate engine package to use the unexported helpers.

   **Failure scenario:** Candidate 1 creates `imageworker → imageengine/wasm → imageworker`; Linux builds fail. The unexported helper calls cannot compile across the package boundary either.

   **Fix:** Put shared types and metadata helpers in an independent package, or inject the engine from the root command so the worker never imports its implementation. Export or relocate the shared helpers. Specify a compilable Task 2 implementation before the real engine exists.

   **Invariant:** Each task builds independently, and the finished dependency graph is acyclic.

8. **P1 — Plan 1, Task 11; Plan 2, Tasks 2 and 6: two seconds after socket close is not a worker-exit guarantee.**

   **Evidence:** Plan 1 line 425 releases admission two seconds after an aborted connection closes. Plan 2 lines 127–130 define a synchronous `Transform` with no cancellation context, disconnect monitor or forced-exit watchdog. The cited db-read precedent explicitly implements an EOF reader and forced exit after a grace period (`internal/dbreads/worker.go:52–56,81–92`), with a test for work that ignores cancellation (`worker_test.go:233–258`).

   **Failure scenario:** A request is cancelled while its helper is decoding. The edge closes the connection and releases its slot after two seconds, but the worker continues until completion or the ten-second unit limit. Admission now reports capacity that the live helper still occupies; other apps encounter socket refusals.

   **Fix:** Specify disconnect monitoring and bounded process termination, following the db-read precedent, and tie slot release to that proven exit bound. Test cancellation during a non-cooperative transform in a separate process.

   **Invariant:** Spec §6 step 5: admission remains held until the helper process exits.

9. **P1 — Plan 1, Task 11; Plan 2, Task 7 and R4: format tests contradict the approved negotiation rule.**

   **Evidence:** Plan 1 line 432 expects Chrome and curl to produce two format entries, although its stub advertises AVIF support at line 380. Plan 2 line 210 expects Chrome, Safari and curl to exercise AVIF, WebP and legacy; line 268 similarly expects `image/webp,*/*` and `*/*` to select WebP and JPEG. Spec lines 425–438 and Plan 1 lines 235–239 require acceptable AVIF to win, including through wildcards.

   **Failure scenario:** A compliant implementation selects AVIF for all those headers when AVIF is enabled, so the proposed assertions fail. Disabling AVIF still makes curl accept WebP rather than legacy.

   **Fix:** Keep browser tests expecting the engine’s best acceptable format. Exercise WebP with `image/avif;q=0,image/webp`, and legacy with `image/avif;q=0,image/webp;q=0,image/jpeg`. Apply those expectations consistently to unit, integration and rollout checks.

   **Invariant:** Lookup and output use the same spec-defined format class.

10. **P2 — Plan 2, Task 4: the target-size algorithm omits the output-side cap.**

    **Evidence:** Plan 2 line 167 clamps requested dimensions to the source and preserves aspect ratio, but does not constrain an inferred dimension. The worker’s checks at line 129 cover output bytes and media type only. Spec lines 509–510 cap each output side at 4096.

    **Failure scenario:** A valid 1000×10000 source requested with `w=800` produces 800×8000 under the stated algorithm.

    **Fix:** Include both output-side limits when calculating the scale, including one-dimension requests and dimensions after orientation. Add tall and wide fixtures proving neither output side exceeds 4096.

    **Invariant:** Every output satisfies both the byte cap and dimension caps.

11. **P2 — Plan 1, Tasks 1 and 11: the canonical-source interface cannot check `RawPath`.**

    **Evidence:** Plan line 198 defines `CanonicalSource(p string)` using the decoded path alone; line 201 tests literal percent characters. The existing asset rule explicitly checks `u.RawPath` (`internal/edge/assetcatch.go:47–55`).

    **Failure scenario:** Parsing a request containing `/media/%61.jpg` gives the source string `/media/a.jpg`. The planned helper accepts that string even though the request retained a non-empty `RawPath`.

    **Fix:** Explicitly reject non-empty request `RawPath` before splitting the image URL, or pass the original URL information into the canonicality check. Test an actual encoded HTTP request rather than only a literal string.

    **Invariant:** Spec §3: source canonicality matches the asset-cache rule.

12. **P2 — Plan 2, Task 0: the interference measurement does not maintain transform load for its measurement window.**

    **Evidence:** Plan 2 line 104 defines M3 as a 60-second run for each of two cases. Line 105 measures edge p99 for five minutes “while M3 runs”; line 107 uses that result as the selection gate.

    **Failure scenario:** Most of the five-minute sample can be taken after transform load stops. The resulting p99 does not establish the required behavior under sustained resizing load.

    **Fix:** Run the selected transform workload continuously for the full five-minute measurement, with explicit start/end synchronisation. Measure AVIF interference separately before enabling its automatic selection.

    **Invariant:** The spike establishes edge p99 under sustained helper load for each enabled automatic format.

NOT READY (P1s listed).