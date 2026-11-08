Reviewed commit `90da7cd5680c644676a9b47f852ddc7500bb17a1`, round 1. No files changed, subagents spawned, or test suites run.

1. **P1 — Task 2: A rejected render can replace a published page before its fence is checked.**

   **Evidence:** The [plan:208–221](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:208) gives concurrent fills the same store key and commits outside the scope lock. [Fill.Commit:432](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/fill.go:432) replaces the existing entry; [Store.Get:425](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/store.go:425) returns that replacement.

   **Failure:** Render A starts before a clear. After the clear, render B publishes fresh content. A then commits over B’s store key. Before A acquires the scope lock and refuses publication, Lookup finds B’s index record but returns A’s stale bytes. A’s subsequent `Delete` also deletes the replacement at that shared key.

   **Fix:** Give each pending publication a unique physical store key. Under the scope lock, publish the mapping from logical page key to that exact stored object and its cookie metadata. Refusal must delete only its own object. Add a deterministic test pausing A between Commit and the fence check.

   **Boundary:** I1; only successful index publication may make bytes servable.

2. **P1 — Task 1: The prescribed Delete implementation deadlocks.**

   **Evidence:** [Plan:150](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:150) says to wrap `drop` under the store lock. [Store.drop:391](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/store.go:391) calls `lockID`, which acquires `s.mu` at [store.go:365](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/store.go:365). Its contract explicitly requires calling without `s.mu` held.

   **Failure:** The first deletion hangs, including the proposed Task 1 test and every clear that deletes an entry.

   **Fix:** Find the entry under `s.mu`, release that mutex, then call `drop`, preserving its identity check and lock ordering.

   **Boundary:** Store locking and clear completion.

3. **P1 — Task 8: The Version tracker can miss releases and permit old content to refill after a clear.**

   **Evidence:** [Plan:589–597](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:589) examines existing index scopes and seeds unseen versions without clearing. Separately, [edge.go:1190](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:1190) states that registry Version identifies the installed build, not the serving generation. [assetpolicy.go:64](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:64) explicitly handles generation switches that change no registry row.

   **Failure:** A scope first caches v1, then its first reload observes v2. The hook seeds v2 and leaves v1 cached. Even with initialization fixed, an installed-version clear can occur while the old generation still serves; a subsequent render caches old content, and the eventual generation switch causes no further Version change.

   **Fix:** Initialize release identity when a scope becomes usable. Define invalidation against the actual serving transition as well as installation for sleeping instances, and prevent old-generation responses from publishing across that transition. Test the first release after opt-in and a delayed generation switch, while preserving same-build wakes.

   **Boundary:** Spec §8.6, automatic release invalidation.

4. **P1 — Task 9: Neither proposed config callback supplies the required complete signal.**

   **Evidence:** [Plan:643–648](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:643) leaves selection between two callbacks to implementation. [WithHostOutcome:840](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/syncexec.go:840) reports unchanged files too. `Delivered` is suppressed for unmanaged socket and TCP shapes at [syncexec.go:635](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/syncexec.go:635), and runs before restart at [syncexec.go:1490](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/syncexec.go:1490). Unit-backed delivery occurs separately in [unitsync.go:318](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/appconfig/unitsync.go:318).

   **Failure:** Using host outcomes clears on unchanged passes. Using `Delivered` misses eligible route shapes and root-side unit delivery. Clearing before a delayed restart also permits the old process to refill the cache under the new sequence.

   **Fix:** Specify the exact change notification, its wiring to the edge across both agent and root delivery, and its relationship to activation before implementation begins. Preserve existing rollout callbacks. Test writes, removals, unchanged passes, delayed/failed restart, and unit-backed delivery through the real wiring.

   **Boundary:** Spec §8.6, delivered-config invalidation without wake clears.

5. **P1 — Task 8: Temporary ineligibility removes the protection against the old LRU.**

   **Evidence:** [Plan:591–593](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:591) clears the opt-in mark for gates, HA and other ineligible states. [Spec:432](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:432) permits clearing it only for operator switch-off or route departure. The [LRU gate:2673](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:2673) does not exclude password-gated routes.

   **Failure:** Adding a gate re-enables LRU entries stored before opt-in. A request passing the gate can receive a previously stored visitor-specific response that the durable mark was meant to make unreachable.

   **Fix:** Separate resetting page contents from clearing opt-in. Preserve the mark through temporary predicate failures. Test a pre-opt-in LRU entry across gate addition/removal and HA changes.

   **Boundary:** I2; an opted-in instance never uses the LRU.

6. **P1 — Task 6: Checking only `up.paths` admits path-routed hosts whose clears cannot reach their entries.**

   **Evidence:** The predicate at [plan:64](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:64) checks `len(up.paths) == 0`. However, [lookupUpstreamPath:1761](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:1761) returns the target upstream wholesale. The original hostname’s path map is no longer necessarily present in `up`.

   **Failure:** Host A routes `/blog` to instance B, whose own path map is empty. The page is stored under B’s scope with host A. Task 7’s `clearPages(A, …)` resolves A’s scope, so even an authorized `Carlos-Purge-Host: A` fails to clear B’s stored page.

   **Fix:** Check path rows on the requested hostname and its primary before path dispatch, as the existing [asset predicate:314](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:314) does. Add a real path-routing test, including an alias of the front host.

   **Boundary:** I1 and the spec’s exclusion of path-routed hosts.

7. **P1 — Task 5: ModifyResponse alone does not strip the marker everywhere.**

   **Evidence:** [Plan:387–390](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:387) specifies header deletion through `responseModifier`. Informational responses bypass that hook, as documented and handled at [assetcatch.go:1372](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:1372). Trailer values arrive later and require separate removal at [assetcatch.go:986](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:986).

   **Failure:** An app sends the marker in a 103 response or an announced/unannounced trailer, and the visitor receives it on armed and unarmed boxes.

   **Fix:** Add the marker to informational and trailer stripping, without treating those occurrences as admission signals. Test final headers, 103s, and both trailer forms.

   **Boundary:** The unconditional marker-stripping contract.

8. **P1 — Task 6: A failed hit delivery returns an empty response.**

   **Evidence:** [Plan:447–448](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:447) calls `serveAssetEntry` and returns. Its [documented contract:33](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetserve.go:33) returns an error with the writer untouched when eviction or replacement prevents opening the body.

   **Failure:** The shared store evicts a page between Lookup and Open. Following the plan, the handler returns without reaching the app or writing a response body.

   **Fix:** Return only after successful delivery; otherwise continue through the ordinary miss path. Test eviction between lookup and body opening.

   **Boundary:** Store eviction must remain a cache miss, not a broken HTTP response.

9. **P2 — Task 6: `LocalAssets.For` cannot establish that a path has no declared asset prefix.**

   **Evidence:** [Plan:427–428](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:427) uses `For(host)` for this decision. [assetpolicy.go:302](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:302) refuses asset opt-outs and missing generations; [For:388](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:388) also returns false before initialization and after expiry.

   **Failure:** With assets switched off, a marked response under a release’s declared `/assets/` prefix can enter the page cache.

   **Fix:** Provide declaration knowledge independently of asset-catching eligibility, with an explicit decision for unknown declarations. Test assets-off and unavailable-policy cases.

   **Boundary:** Declared asset prefixes retain exclusive ownership.

10. **P2 — Task 6: The diagnostic header rules omit cookie-rejected lookups and marked unstorable responses.**

   **Evidence:** [Plan:449–466](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:449) installs the header-setting recorder only for storable requests. Its bypass branch requires the request to be neither readable nor storable, while cookie acceptance is decided inside Lookup. [Plan:491–493](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:491) nevertheless expects an unignored cookie to produce `bypass`.

   **Failure:** A cookie-bearing lookup rejected by the entry’s ignore list falls through without either header-setting path. A marked answer to a POST or cookie-bearing request has the same omission.

   **Fix:** Carry the lookup rejection reason and set diagnostics independently of body recording. Test marked POSTs, HEAD misses, and cookie-policy rejection.

   **Boundary:** The promised `Carlos-Cache` visibility.

11. **P2 — Tasks 3 and 6: The verification does not cover all required invariants.**

   **Evidence:** [Task 3:289–307](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:289) asserts clear ordering only. The spec requires I2/I3 assertions at [spec:743–751](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:743) and a publication-bypass guard at [spec:409–412](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:409).

   **Failure:** Cross-scope/host lookup defects or a page write outside the index can pass the prescribed checks. Random sleeps also do not guarantee exercising the Commit-to-index window in finding 1.

   **Fix:** Add explicit ownership assertions across account, app, instance and host; exercise cookie/Authorization provenance and opt-in transitions through the edge; add the publication guard and deterministic interleaving barriers. Give the concurrent model a defined ordering for observing clears and lookups.

   **Boundary:** Required evidence for I1, I2, I3 and sole publication authority.

12. **P2 — Global constraints: The test instructions contradict this machine’s scratch-space rules.**

   **Evidence:** [Plan:90–93](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:90) mandates `/tmp/g`, repeated throughout the tasks. The supplied AGENTS instructions prohibit task scratch directly under the shared RAM-backed `/tmp`.

   **Failure:** Following the plan puts test scratch on the shared tmpfs.

   **Fix:** Use the configured disk-backed `$TMPDIR` or task-owned disk scratch and remove it afterward; retain the default Go cache.

   **Boundary:** Shared-machine resource rules.

No P3 findings.

**NOT READY**