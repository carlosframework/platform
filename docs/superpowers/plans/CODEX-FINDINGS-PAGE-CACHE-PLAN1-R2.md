- **R1 P1-1 — Resolved:** unique physical keys prevent a rejected render from replacing a published object.
- **R1 P1-2 — Resolved:** `Delete` releases `s.mu` before calling `drop`.
- **R1 P1-3 — Partly resolved:** serving identity replaces Version tracking, but sleeping updates and staged starts remain unsafe.
- **R1 P1-4 — Partly resolved:** exec starts gain identity tracking; sleeping config changes and unit-backed delivery remain uncovered.
- **R1 P1-5 — Resolved:** temporary ineligibility preserves the opt-in mark.
- **R1 P1-6 — Resolved:** eligibility checks the requested host and rejects path dispatch.
- **R1 P1-7 — Partly resolved:** local headers, informational responses and trailers are covered; final backhaul headers are not.
- **R1 P1-8 — Resolved:** failed body opening falls through to the app.
- **R1 P2-9 — Partly resolved:** independent declaration lookup is proposed, but its data source and build input remain incomplete.
- **R1 P2-10 — Partly resolved:** cookie rejection is represented; marked POSTs and unknown-identity responses still lack the required wiring.
- **R1 P2-11 — Partly resolved:** I1/I3 simulation and a publication guard are added; randomized I2 coverage and several mutation checks remain absent.
- **R1 P2-12 — Resolved:** scratch uses disk-backed storage and the default Go cache.

Reviewed `design-edge-page-cache` at `c006cd41ed172977b4edafda271dadda38eff299`. No files changed, subagents spawned, or tests run.

1. **P1 — Tasks 6, 7 and 9: Sleeping instances can serve old pages indefinitely after a release or config change.**

   **Evidence:** [Plan:489](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:489) updates identity at starts and switches; [plan:729](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:729) explicitly removes release/config handling from reload. However, [agent.go:3027](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/agent.go:3027) leaves sleeping instances to adopt the new build on their next wake. Config delivery likewise records delivery-on-wake without starting anything at [syncexec.go:1518](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/syncexec.go:1518).

   **Failure:** Cache a page under identity A, let the instance sleep, then install build B or deliver changed configuration. The identity table still contains A. Requests for that page hit before the activator, preventing the wake that would update the identity. Old pages remain servable until expiry, potentially 365 days.

   **Fix:** Define both the active process identity and the effective inputs for the next start. Changed inputs on a sleeping instance must invalidate its old pages without requiring a wake. Add real-wiring tests for build changes, config changes and config removal while asleep, followed exclusively by requests for an already-cached URL. Retain the same-build, same-config wake test.

   **Boundary:** Spec §8.6; release/config invalidation must work independently of cache misses.

2. **P1 — Task 6: Two prescribed identity hooks publish a successor’s identity before it serves.**

   **Evidence:** [Plan:489–494](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:489) adds `NoteServing` at every listed purge site. Nested staged successors call `spawnUnitFrom` at [genbackend.go:300](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/genbackend.go:300), which unconditionally reaches the purge at [backend_exec.go:2849](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_exec.go:2849). Rootfs staged successors similarly reach `spawnRootfs` at [rootfs.go:271](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/rootfs.go:271) and its purge at [rootfs.go:426](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/rootfs.go:426). The actual serving switch happens later at [swap.go:787–796](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/swap.go:787).

   **Failure:** Successor B starts while A remains current. The new hook publishes identity B. A request then receives A’s page but stores it under B. After the switch, that old page passes B’s identity check. The prescribed “staged successor doesn't change the identity until the switch” test fails for these backends.

   **Fix:** Capture the identity with the process, but publish it only when that process becomes current. Use the exact configuration snapshot consumed by the launch, carrying it to `GenSwitched`; do not reread mutable config files there. Extend the staged-successor test to nested native and rootfs backends, including an old-process render between staging and switching.

   **Boundary:** Spec §8.6; the cache identity must name the process that actually serves.

3. **P1 — Task 6: Unit-backed instances never receive a usable identity.**

   **Evidence:** [Plan:519](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:519) explicitly bypasses starts without an existing `PurgeHost` call. [UnitBackend.Start:146–162](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_unit.go:146) has no such call. `SplitBackend` dispatches unit-backed starts to that backend at [backend_unit.go:489–499](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_unit.go:489). Unit config delivery also runs separately at [unitsync.go:318](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/unitsync.go:318).

   **Failure:** A unit-backed instance sends a valid marker on every response but always fails the known-identity predicate. It never stores or serves pages. This excludes a supported home-box case; the spec explicitly describes unit-backed apps using response-header clears.

   **Fix:** Specify an identity signal covering unit-backed starts, adoption of already-running units, and root-side release/config restarts. Capture the actual launched inputs through an appropriate root-to-agent interface. Add unit-backed fill/hit, release-change, config-change and same-build-wake tests through that wiring.

   **Boundary:** Slice-1 coverage and spec §8.6; safe bypass does not deliver the required unit-backed feature.

4. **P1 — Task 5: Final backhaul responses can still leak the marker.**

   **Evidence:** [Plan:434–442](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:434) extends `assetVocabulary` and the local response hook. But [scrubBackhaulResponse:1362](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:1362) deletes an explicit list of final headers rather than iterating that vocabulary. `assetInformationalScrub` leaves final responses untouched at [assetcatch.go:1379](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:1379).

   **Failure:** During a mixed-version rollout, an older home forwards an app’s `Carlos-Page-Cache` header. A newly updated receiving box still forwards that final header to the visitor.

   **Fix:** Add unconditional marker removal to the final backhaul response scrub. Test a mock older home returning the marker through ordinary backhaul, with page caching both armed and unarmed.

   **Boundary:** Unconditional marker stripping on every box. This concerns existing backhaul handling, not implementing far-box page caching.

5. **P2 — Tasks 6 and 7: Declaration lookup lacks a complete source contract.**

   **Evidence:** [Plan:577–580](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:577) says to call `p.manifests.paths` while returning unknown when the manifest has not been read. In fact, [assetmanifests.go:42–50](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetmanifests.go:42) fetches an uncached manifest from storage; `cached` is the read-only lookup. The existing loader refuses `AssetsOff` before loading manifests at [assetpolicy.go:302](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:302). Task 6 also exposes only an opaque digest, while `DeclaresPrefix` requires the serving build.

   **Failure:** Following `paths` adds storage reads to request eligibility. Following the stated unknown-until-loaded rule can leave assets-off instances bypassing permanently. A sleeping instance’s retained digest does not supply the build needed for the declaration lookup.

   **Fix:** Retain the build alongside the fingerprint. Specify background declaration loading independent of asset-catching eligibility, then use `cached` on requests. Test an assets-off instance progressing from unknown declarations to cacheable pages without a request-time storage read.

   **Boundary:** Declared asset-prefix ownership and workable identity/declaration interfaces.

6. **P2 — Tasks 5 and 7: The diagnostic writer cannot produce all prescribed results.**

   **Evidence:** [Plan:460](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:460) attaches the marker holder only to GET and HEAD. [Plan:604–609](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:604) requires that holder to identify marked POSTs and installs the writer only for eligible routes. Known identity is itself an eligibility condition at [plan:91](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:91).

   **Failure:** A marked POST on an instance not yet opted in has no holder, so it gets no diagnostic. An unknown-identity response gets no diagnostic writer, contradicting `TestPageUnknownIdentityBypasses`.

   **Fix:** Attach marker observation to every applicable proxied method. Install diagnostics independently of cache admission and known identity. Test a first marked POST, an unknown-identity marked GET, and an opted-in instance that becomes temporarily ineligible.

   **Boundary:** The promised `Carlos-Cache` visibility.

7. **P2 — Tasks 3 and 7: Required I2 verification remains missing.**

   **Evidence:** The simulation operations and assertions at [plan:348–367](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:348) contain no cookie/Authorization provenance or LRU operations. The mutation list at [plan:380](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:380) covers publication fencing and the key guard. [Spec:743–771](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:743) additionally requires I2 assertions and independently demonstrated cache-separation fences.

   **Failure:** The simulation can pass if the edge re-enables a personalized pre-opt-in LRU entry during an opt-in transition. The added index ownership assertions cannot detect that defect.

   **Fix:** Add randomized edge operations with cookie/Authorization provenance, pre-opt-in LRU entries and opt-in/predicate transitions. Assert that neither cache serves forbidden provenance. Watch the marked-response and opted-in-LRU guards fail under their own mutations.

   **Boundary:** Required evidence for I2 and spec §12.

8. **P2 — Task 2: Eviction leaves unbounded index metadata.**

   **Evidence:** [Plan:250](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:250) retains a record for each logical key. Evicted records are removed only when that same key is looked up at [plan:287](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:287). Store eviction calls `drop` independently at [evict.go:25](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/evict.go:25), without notifying the page index.

   **Failure:** Repeated requests with distinct queries publish distinct records. The disk store remains within budget, but records for evicted objects accumulate in memory because those queries are never requested again.

   **Fix:** Specify bounded index retention or eviction reconciliation owned by the index. Test many distinct keys against a small store budget and assert that metadata remains bounded without a final Reset.

   **Boundary:** Shared-cache resource bounds and store/index lifecycle.

No P3 findings.

The release/config and marker-stripping fault families recur from round 1, triggering stopping rule 2. Before another repair cycle, choose an upfront gate, a feature cut, or one centrally enforced invariant with guard tests or simulation. I recommend the centrally enforced invariant for both families.

**NOT READY**