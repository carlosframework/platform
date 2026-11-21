Reviewed commit `6f8f2467af3094f848e37d544d86c5e676e88044`, round 1 of 3. This was a static design review against the checked-out code. I made no edits and ran no tests.

1. **P1 — §5.3: `homes.Owner` does not provide the primary-route ownership this design requires.**

   `servedOwners` combines the front route’s owner with every local path target’s owner. Different apps—even within one account—produce empty account/app fields. `Owner` then returns false. Evidence: [edgesfile.go:149](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/edgesfile.go:149), [edgesfile.go:186](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/edgesfile.go:186), [homemap.go:1293](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:1293). The existing [mixed-owner test](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/edgesfile_test.go:1195) explicitly requires this behavior.

   **Failure:** hub H has one local prefix serving another app and another prefix targeting remote T. Every non-home ingress rejects H’s remote map because `Owner(H)` fails. It backhauls to H, which cannot hop again and serves the hub instead of T. Direct ingress on H can select T, making placement determine the answer.

   **Fix:** publish primary-route authority separately from the existing whole-host door owner. Preserve the door’s mixed-owner refusal. Retain claim account/app alongside each live path map so selection can validate it against that authority.

   **Fault family:** primary-route authority versus whole-host door authorization.

2. **P1 — §5.3: remote target resolution admits wildcard matches that the receiver cannot select.**

   `Owner(T)` uses wildcard fallback, while path targets resolve through the exact key `m[T]`. Evidence: [homemap.go:1270](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:1270), [edge.go:2030](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2030). Today derivation requires an actual ready route at T: [aliases.go:685](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:685).

   **Failure:** a map names `missing.example.com`, with no such route, but another upgraded box publishes a same-account `*.example.com`. The proposed sender accepts its owner and capability and spends the hop. The receiver has no exact target entry; it cannot serve the selection or hop onward, so today’s front-route 200 becomes 503.

   **Fix:** require remote target evidence for the exact eligible route named by the map. Reject wildcard-only resolution and explicitly define eligibility for alias, regional and forward entries. Apply the same target rule locally and remotely.

   **Fault family:** agreement between sender and receiver about target identity.

3. **P1 — §§5.1–5.4: aliases do not receive their primary’s remote path map.**

   Local aliases inherit the primary’s entire upstream, including its paths. This is deliberate and tested: [edge.go:1510](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:1510), [path_test.go:92](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/path_test.go:92). The proposed remote map is built only from `route_paths` rows keyed by their own host; no equivalent alias inheritance is specified.

   **Failure:** alias A points to hub H; H’s `/tenant` targets T on another box. On H’s box, A inherits the map and sends a signed request with `Host: A` to T’s box. That box has remote rows for H, but none for A, so re-resolution returns none and rejects the hop. Entering through another box instead sends the request to H and falls back to the hub.

   **Fix:** resolve the authorized front-name-to-primary relationship before selecting its map on every box. Preserve ordinary alias inheritance and platform aliases’ distinct rules. Add an end-to-end alias witness with H and T on different boxes.

   **Fault family:** equivalent routing through primary and attached hostnames.

4. **P1 — §5.5: the blanket ownership-check bypass can let a wildcard override another account’s exact hostname.**

   The proposal says path-selected upstreams carry a mark and skip the ownership block. Today that block checks whether an exact remote hostname outranks the local wildcard answer: [edge.go:2547](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2547). Exact claims outrank wildcard claims in [nameauthority.go:80](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edgesfile/nameauthority.go:80).

   **Failure:** account A’s local wildcard inherits a prefix map selecting A’s backend. Account B owns an exact hostname covered by that wildcard on another box. A request for B’s hostname hits A’s local wildcard prefix. Marking every path selection and skipping the ownership block sends B’s traffic to A’s backend. Case 1 does not perform case 3’s ownership check.

   **Fix:** retain front-host authority resolution before applying any map. Only bypass the later block when the selection carries evidence that this specific front name already passed that resolution; a generic “path selected” flag is insufficient.

   **Fault family:** exact-name precedence and cross-account traffic isolation.

5. **P1 — §§5.5, 7.5: unchanged HA ingress routing overrides the selected path target.**

   `routeHAIngress` runs **after** `selectUpstream`, before miss handling. It resolves HA metadata using the request Host and requires the local upstream to match that primary. Otherwise it forwards or refuses. Evidence: [edge.go:2485](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2485), [edge.go:2538](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2538), [haingress.go:117](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:117).

   **Failure:** an HA front host H selects remote target T. On T’s box, re-resolution produces local T, but HA ingress still resolves H. T cannot satisfy the H identity comparison. `frontForwardHAIngress` rejects the already-hopped request: [haingress.go:136](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:136).

   **Fix:** explicitly separate front-name authority from selected-route HA handling. Once an authorized prefix selects T, HA admission, holder selection and handover must operate on T while preserving H for HTTP Host and hop authentication. Cover HA fronts and HA targets separately.

   **Fault family:** selected-route identity through HA dispatch.

6. **P1 — §§5.4, 8: the capability check does not cover the box ultimately dialled.**

   After selection checks a box, `backhaulTarget` can replace it with a cached holder or alternative. Response handling can subsequently follow another holder or handover destination. Evidence: [backhaul_holder.go:156](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:156), [backhaul_holder.go:260](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:260), [backhaul_holder.go:279](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:279).

   **Failure:** `Owner(T)` selects an upgraded box advertising `path-hops-1`, but T’s holder is an old box. The sender follows that holder with the front Host. The old receiver has no remote path map and rejects the request, turning the previous front-route 200 into 503.

   **Fix:** enforce capability eligibility on every actual destination, including cached holders, alternatives and retries. Define the compatibility fallback when the required holder lacks the capability; checking only the initial owner cannot establish rollout safety.

   **Fault family:** destination eligibility throughout mixed-version forwarding.

7. **P1 — §7.2: accepting the purge header does not permit the cache eviction.**

   `applyPurgeTargets` independently filters every response-cache purge through `purgeOwns`. That function immediately rejects a front host absent from the local upstream map. Evidence: [purge_header.go:745](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/purge_header.go:745), [purge_header.go:866](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/purge_header.go:866). The control-side `ownsHost` uses the same guard: [pagecache.go:167](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pagecache.go:167).

   **Failure:** T’s response declares `Carlos-Purge-Host: H`. The proposed resolver change accepts H through `remotePaths`, but `purgeOwns` returns false because H is absent from `m`. Cached tenant pages remain stale.

   **Fix:** extend the final purge-ownership guard as well as header resolution, using one coherent snapshot. Preserve account validation and the current-instance check. Test actual eviction for path, URL and whole-host purges, plus refusal after ownership changes.

   **Fault family:** purge authorization surviving through execution.

8. **P2 — §7.3: define login refusal before availability fallback erases the selected target.**

   §5.3 returns the front route when remote ownership or capability checks fail. §7.3 only specifies refusal when `next` selects a remote result. Existing login handling replaces `up` with the lookup result and later passes that route’s Host and gate hash to `Admit`: [edge.go:2784](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2784), [edge.go:3011](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:3011).

   **Failure scenario:** T renders a gate form, then its remote eligibility disappears before the POST reaches H. Ordinary selection falls back to H, concealing that the login belongs to unsupported cross-box routing.

   **Fix:** retain the matched prefix and intended target independently of the serving fallback. Refuse an unsupported cross-box login before choosing a password hash or issuing a cookie, including capability-loss and unavailable-owner cases.

   **Fault family:** login credentials bound to the route that requested them.

9. **P2 — §§5.1, 6, 9: the unchanged convergence-time claim lacks a fleet-wide cost check.**

   Reconciliation unconditionally upserts every desired path row, and `Fingerprint` scans all path rows every two seconds: [aliases.go:966](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:966), [registry.go:4314](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/registry.go:4314), [edge.go:3963](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:3963).

   **Failure scenario:** multiple hosts each publish 10,000 prefixes. Every box now performs work for their combined maps, including unrelated boxes. A per-claim cap does not bound that total, so the claimed unchanged five-second convergence is unproven.

   **Fix:** require measurements for reconciliation, fingerprinting and reload at several capped hosts. Specify an acceptable budget and address unnecessary writes or batching if measurements exceed it. This is a missing validation requirement, not a measured performance failure.

   **Fault family:** bounded control-plane work and convergence latency.

**NOT READY**