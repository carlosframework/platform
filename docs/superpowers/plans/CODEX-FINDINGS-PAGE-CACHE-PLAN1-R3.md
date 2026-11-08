- **R2-1 — Partly resolved:** lookup-time inputs cover sleeping releases, but the prescribed file list misses delivered config.
- **R2-2 — Partly resolved:** publication moves to the switch, but launch fingerprints can still describe inputs the process never consumed.
- **R2-3 — Resolved:** unit-backed instances are explicitly refused.
- **R2-4 — Resolved:** final backhaul stripping now includes the marker.
- **R2-5 — Resolved:** declaration loading is independent of asset eligibility and runs in the background.
- **R2-6 — Partly resolved:** diagnostics cover more requests, but still omit unarmed boxes.
- **R2-7 — Partly resolved:** randomized I2 coverage is specified, but its assertion also rejects intentionally unchanged pre-opt-in behavior.
- **R2-8 — Resolved:** index records are reconciled against store eviction.

Reviewed `design-edge-page-cache` at `4c5c988fca7e8a2b1c672894ba9901c1325facdb`. No files changed, subagents spawned, or tests run.

1. **P1 — Task 6: The prescribed config-file list omits the delivered configuration.**

   **Evidence:** [Plan:570](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:570) identifies `backend_exec.go:2421` and `:3355` as the spawn’s environment reads. Those read the admin-token file and sidecar environment. The web process consumes both `paths.configEnv` and `paths.envFile` through [instanceEnvParts:3064](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_exec.go:3064).

   **Failure:** Following the named file list leaves `<host>.config.env` outside the fingerprint. Editing or removing delivered configuration while the instance sleeps leaves cached pages reachable.

   **Fix:** Explicitly name both web environment layers, resolved through `pathsFor`. Test real config delivery and removal against an already-cached URL, rather than only editing a synthetic file supplied by the test.

   **Boundary:** Current-inputs invariant; carries forward R2-1.

2. **P1 — Task 6: Calling `CurrentInputs` at launch does not identify the inputs actually consumed.**

   **Evidence:** [Plan:566](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:566) hashes `rt.Version` and rereads files. The spawn captures its environment earlier at [backend_exec.go:2392](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_exec.go:2392), then supplies that captured environment at [2545](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/backend_exec.go:2545). Staged processes execute `g.StagedPath`, independently of the route’s installed version, at [genbackend.go:274](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/genbackend.go:274).

   **Failure:** Config A is captured for execution; delivery writes B before the fingerprint read. The process runs A but publishes B’s fingerprint. Both store checks then accept A’s response under B. Likewise, a retained or staged build can differ from `rt.Version`.

   **Fix:** Derive launch inputs from the exact captured config bytes and actual executable identity. Carry that immutable value to `noteCurrent`. Share the fingerprint encoding with current-input computation, rather than independently rereading launch files. Test config replacement between capture and exec, plus `g.Build != rt.Version`.

   **Boundary:** The answering process must have consumed the inputs attached to its page; carries forward R2-2.

3. **P1 — Task 9: The serving map cannot distinguish departure from temporary ineligibility.**

   **Evidence:** [Plan:848](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:848) decides whether to clear marks using `e.current()`. Reload excludes sidecars and non-ready rows entirely at [edge.go:956](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:956). Their absence therefore looks identical to deletion.

   **Failure:** Seed a personalized LRU entry, opt the instance in, then change its status away from ready and back. The first reload incorrectly clears its mark. On return, the old LRU entry is reachable before any wake or new opt-in response.

   **Fix:** Determine departure from the complete registry route snapshot, including ownership, rather than absence from the serving map. Preserve marks for existing but ineligible rows. Add a ready → non-ready → ready test with a pre-opt-in personalized LRU entry.

   **Boundary:** I2 and durable opt-in lifetime; the R1-5 mechanism remains incomplete.

4. **P1 — Tasks 6 and 10: The specified host wiring cannot compile.**

   **Evidence:** [Plan:896](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:896) calls `e.cache.SetCurrentInputs` from package `host` and supplies `ExecBackend.configFilesFor`. `Edge.cache` is unexported at [edge.go:284](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:284), and the proposed method is also unexported at [plan:570](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:570).

   **Failure:** Package `host` cannot access either member.

   **Fix:** Use the existing host-local `cache` variable and expose an exported backend method or callback that computes current inputs. State the callable interface explicitly.

   **Boundary:** Cross-package API and buildability.

5. **P2 — Task 5: One client-boundary scrub still retains its private vocabulary.**

   **Evidence:** The scrub inventory at [plan:475](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:475) omits [stripAssetFillVocabulary:1349](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:1349), which explicitly deletes three headers before client delivery.

   **Failure:** The proposed guard passes while an existing client-boundary scrub still uses its own list. Upstream backhaul stripping closes the reported marker leak, but the chosen “one list, every scrub” mechanism is not fully enforced.

   **Fix:** Make this scrub iterate the shared vocabulary with an explicit keep exception for the edge’s `Carlos-Cache`, and include it in the guard.

   **Boundary:** Paul’s fixed marker-stripping mechanism.

6. **P2 — Task 7: Direct manifest-cache access needs a publication contract.**

   **Evidence:** [Plan:654](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:654) reads `p.manifests` on requests. That pointer starts nil at [agent.go:926](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/agent.go:926) and is assigned without synchronization by [bindManifests:179](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:179). Its existing contract explicitly relies on request handlers never touching it.

   **Failure:** Request-time reads can race initialization; calling `cached` before initialization dereferences nil.

   **Fix:** Specify synchronized publication and an unknown result before initialization, or expose declaration data through an immutable published snapshot. Test requests concurrent with delayed manifest binding under `-race`.

   **Boundary:** Declaration-source initialization and concurrency.

7. **P2 — Task 7: Diagnostics still omit unarmed boxes.**

   **Evidence:** [Plan:148](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:148) requires diagnostics on every marked response, but [plan:691](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:691) installs the diagnostic writer only on armed boxes.

   **Failure:** An unarmed home receives a marked GET or POST, strips the marker, and returns no `Carlos-Cache`.

   **Fix:** Install marker-based diagnostics independently of page-cache arming; these responses report `bypass`. Add unarmed GET and POST cases.

   **Boundary:** Promised visibility; carries forward R2-6.

8. **P2 — Task 7: The simulation asserts I2 before I2 applies.**

   **Evidence:** [Plan:759](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:759) mixes pre-opt-in LRU traffic, while [plan:768](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:768) requires anonymous provenance for every cache hit. The approved [spec:155](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:155) deliberately preserves the LRU’s existing cookie behavior for instances that never opt in.

   **Failure:** Before opt-in, a cookie-bearing unmarked response enters the ordinary LRU and is replayed. The prescribed assertion rejects behavior this slice intentionally preserves.

   **Fix:** Track opt-in state in the oracle. Require anonymous provenance for page hits always and LRU exclusion while opted in. Retain personalized pre-opt-in entries as adversarial fixtures. Run reload-dependent simulation cases after Task 9, when that behavior exists.

   **Boundary:** Correct I2 verification and task ordering; carries forward R2-7.

9. **P2 — Task 7: Page eligibility omits the account-throttle refusal.**

   **Evidence:** The predicate at [plan:114](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/plans/2026-11-08-edge-page-cache-plan-1-home.md:114) has no throttle condition. The required asset-policy predicate refuses throttled accounts at [assetpolicy.go:311](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:311). Passing `planThrottleAdmit` is different: it allows requests when a token is available at [planthrottle.go:75](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/planthrottle.go:75).

   **Failure:** A throttled account’s admitted request can still serve or populate the page cache, contrary to spec §5.1.

   **Fix:** Add the explicit account-throttle predicate and test a throttled request that successfully passes admission but bypasses page caching.

   **Boundary:** Approved host-eligibility policy.

No P3 findings. Round 3 exhausts the review budget; a fourth requires Paul’s approval.

**NOT READY**