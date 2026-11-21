Reviewed commit `eb27e35c93067fec5d1b0634eac74c86e1aa6e44`. No files changed or tests run. References to **plan** mean `docs/superpowers/plans/2026-11-19-path-routes-across-boxes.md`.

1. **P1 — Tasks 3, 6 and 8: the existing lookup can select another account’s alias before validation.**

   Task 3 derives a row whenever its target is absent from the registry’s routes. An attached alias satisfies that condition. However, aliases subsequently exist in the edge map, and `lookupUpstreamPath` returns `m[target]` without checking its account or entry shape ([edge.go:2039](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2039)). Task 8 runs this lookup first; Task 6’s rejection returns `pathNone`, whose documented meaning preserves today’s answer (plan:178, 200, 255).

   **Failure:** account A publishes a prefix targeting an attached alias of account B’s local route. Reconciliation now retains it; the first lookup selects B; rejecting the later selection does not restore A’s front upstream.

   **Fix:** make one validated selection before exposing an upstream to dispatch. Preserve the unselected front separately, and ensure rejection returns that front. Add an end-to-end test using a real reconciled claim and another account’s attached alias.

   **Fault family:** target eligibility and tenant isolation.

2. **P1 — Task 8: case 3 bypasses tenant admission.**

   The prescribed placement is after the admission branch (plan:255). That branch runs only when the original lookup succeeded ([edge.go:2503](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2503)). Case 3 changes a host miss into a local target afterward. `routeHAIngress` does not repair this for an ordinary target: when HA metadata is unknown, it returns before its admission check ([haingress.go:93](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:93)).

   **Failure:** a box with tenant admission closed still serves a non-HA local tenant through an unserved front’s remote map. Admission exemptions can also be evaluated against the wrong route.

   **Fix:** complete local selection before admission, while keeping actual forwarding after the required ingress checks. Test closed admission and route-specific exemptions against the selected target.

   **Fault family:** admission must authorize the upstream actually served.

3. **P1 — Task 8: front-mark revalidation omits the owner.**

   The mark contains account and app, but the prescribed ownership bypass compares only the host, stamp and incarnation (plan:190–193, 255). The spec requires the same front-owner row. Those counters are not sufficient: the writer constructs unstamped route entries and publishes incarnation only when lifetimes are enabled ([edgesfile.go:734](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/edgesfile.go:734)).

   **Failure:** between selection and ownership checking, a front changes from account A to B while both publications have zero stamp/incarnation. The stale mark still bypasses ownership checking, allowing A’s selected backend to answer B’s front.

   **Fix:** compare account and app as well as host, stamp and incarnation, and require current front eligibility. Add a refresh-between-checks test with changed ownership and unchanged counters.

   **Fault family:** front authority across re-resolution.

4. **P1 — Task 3: applying `PathTarget` during derivation removes existing same-box service routes.**

   Task 3 replaces the local readiness check with `PathTarget` (plan:80), while Task 2 explicitly excludes `Kind:"service"` (plan:64). Existing derivation accepts same-account ready service routes: its checks are account and readiness ([aliases.go:693](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:693)). The existing path-routing fixture also uses service routes ([path_test.go:30](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/path_test.go:30)).

   **Failure:** a working same-box prefix targeting a service loses its derived row on the next reconciliation and starts serving the front. This contradicts the spec’s preservation of existing local account/readiness checks and case 1 behavior.

   **Fix:** separate existing same-box eligibility from eligibility for the new cross-box cases. Add a reconciliation-through-dispatch regression test for a ready service target.

   **Fault family:** same-box compatibility.

5. **P2 — Tasks 6 and 8: linked-request pinning is missing from the new selection contract.**

   The new selector accepts `door` but no pin state, and Task 8 does not require a `!pinned` guard (plan:197, 255). Existing selection deliberately ignores host/path when pinned and removes the pinned upstream’s path map ([edge.go:2159](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2159), [edge.go:2190](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2190)).

   **Failure:** an implementation that follows Task 6’s instruction to inspect `v.hosts[host]` can rediscover the original prefix map after pinning and replace the pinned app or initiate a hop. The existing scanner does not recognize selection through the new `routingView`.

   **Fix:** explicitly exclude linked requests before any new selection, preferably by keeping selection inside `selectUpstream`. Test a pinned app whose own hostname has both local and remote prefix targets.

   **Fault family:** linked requests remain confined to their published app.

6. **P2 — Task 5: pointer matching prevents mixed generations but does not publish a complete snapshot atomically.**

   Reload is serialized ([edge.go:961](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:961)), so the proposed pointer check correctly rejects unrelated tables, including test-injected maps. However, between the remote-table store and upstream store, an ordinary reader gets old hosts with **no remote map** (plan:153).

   **Failure:** even an unchanged reload temporarily removes valid remote selections. A third-box request can backhaul to the front instead of the tenant, consuming its hop and receiving the front’s fallback response.

   **Fix:** publish hosts and remote paths through one atomic snapshot, retaining `current()` as an adapter if needed. Add a deterministic publication-interleaving test requiring a complete old or new view. Keep a separate test for deliberately injected unmatched maps.

   **Fault family:** routing snapshot completeness.

7. **P2 — Task 1: the benchmark sequence does not measure the completed feature.**

   Before Task 3, directly seeded non-local rows are not desired by reconciliation and are deleted ([aliases.go:972](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:972)). The required rerun after Task 3 still precedes Task 5’s remote-map construction. Existing Reload merely skips unserved hosts ([edge.go:1445](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:1445)). Plan:52 also says to rerun after Task 3 but “do not start Task 2” on failure.

   **Failure:** measurements can time deletion or omission of the workload, and the final remote-map allocation cost never faces the budget.

   **Fix:** define the timed path-section boundary and retained-row assertions; distinguish initial derivation from unchanged reconciliation; rerun all three benchmarks after Task 5 and before merge. Make the stopping dependency explicit and record the dev-box environment.

   **Fault family:** representative performance measurement.

8. **P2 — Tasks 8 and 9: the cited harness cannot address B and C as written.**

   `newBackhaulSceneWith` sets the global backhaul port to A’s listener port, while publishing each server’s IP without its distinct port ([backhaul_e2e_test.go:573](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_e2e_test.go:573)). Production transport dials that IP plus the global port ([edge.go:4958](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:4958)).

   **Failure:** the planned A→B test dials A’s listener, and holder/handover follows cannot reliably distinguish the intended boxes. Also, `e2eApp` exposes `X-Forwarded-Host`, not the app’s actual `r.Host`.

   **Fix:** assign distinct advertised box addresses and install per-destination transports, following the existing pattern in [backhaul_holder_export_test.go:47](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder_export_test.go:47). Refresh every participating edge explicitly. Record actual Host, path and version at the tenant backend, and count destination-specific attempts.

   **Fault family:** end-to-end tests must observe the claimed topology and request.

9. **P2 — Tasks 2, 4, 6, 8 and 9: required spec witnesses are missing.**

   Separate predicate tables and three publication tests (plan:64, 117) do not implement the spec’s guard comparing published marks with local predicates across every kind and flag. The named tests also omit the signed door-hop/map-disagreement case, an HA target from a third box, and several rejection combinations—particularly a remote map selecting another account’s local target.

   **Failure:** these requirements can regress while every named new test passes. The spec explicitly requires these witnesses at design:546–564.

   **Fix:** add a requirement-to-test matrix, the publication/predicate equivalence guard, and the missing negative and HA cases. Include actual Host and version-header assertions. Assign verification of the scaffold’s one-minute polling allowance and rollout-order documentation, required by §§6 and 8.

   **Fault family:** executable coverage of the approved contract.

10. **P2 — Tasks 5, 8 and 10: several proposed interfaces lack necessary inputs or outputs.**

    `buildRemotePaths` must reject forward hosts anywhere in the routes list but receives no routes or forward-name set (plan:143, 153). The free `purgeOwns(v, owner, host)` must call `exactPathRoute`, but `routingView` contains no home-map authority and the function has no receiver (plan:146, 289). Task 8 requires a context mark without specifying how the replacement request reaches its caller; the page-cache functions it names also receive no request context ([pagecache.go:229](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pagecache.go:229), [pagecache.go:272](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pagecache.go:272)).

    **Failure:** independently implemented tasks cannot satisfy these contracts without changing adjacent interfaces or silently omitting checks.

    **Fix:** supply the forward-name set, pass a captured authority view to purge checks or use an appropriate receiver, and return the marked request explicitly. Specify where the page-cache exclusion reads its mark.

    **Fault family:** task interface completeness.

11. **P2 — Task 13: the census proposal and approval steps are absent.**

    The plan changes root-binary packages but moves directly to green CI and whole-branch review (plan:329–332). The census rejects unrecorded source changes and explicitly requires the proposal workflow ([plan14_root_reads_test.go:700](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/provision/plan14_root_reads_test.go:700)).

    **Failure:** the prescribed branch gate cannot become green without additional, unplanned census work.

    **Fix:** add `census-card`, claims, proposal generation, independent per-unit/envelope review, and recording the approved tip on #280. Carry the review history and budget into that brief.

    **Fault family:** reviewed root-source changes.

12. **P3 — Task 12: orphan-path filtering already exists.**

    The proposed new behavior is implemented by the `routeFor[p.Host]` check ([apiroutes.go:221](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/console/apiroutes.go:221)).

    **Failure:** the expected initial test failure in plan:322 will not occur for the stated fixture.

    **Fix:** describe this as a regression test and reader audit; update the obsolete locality comment without inventing a functional change.

    **Fault family:** plan accuracy.

The one-branch, one-merge ordering is acceptable: its first merge delivers the observable feature with its measurement work. Task 7’s wire-host/route-host split covers the existing backhaul identity decisions; `frontForwardHA` and `moveGate` already use the route for identity. Extracting existing blocks can keep `ServeHTTP` within its current size allowance.

**NOT READY**