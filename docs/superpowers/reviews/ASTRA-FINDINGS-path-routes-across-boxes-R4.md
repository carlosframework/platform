**R3 P1-1 — Partly resolved:** the readiness gate addresses a fully identified pool, but the specified evidence cannot identify every target’s pool or every possible holder.

Reviewed commit `1f01197e23ec8d0834f82d6aad4c595458b59663`. Review limited to the R4 changes and their dependencies. No files changed or tests run.

1. **P1 — §§5.1, 5.4, 5.7, 8: the readiness gate lacks the route metadata and complete destination set it requires.**

   **Problem and evidence:** §5.4 conditions the gate on T being HA or having multiple serving boxes, then describes pool members as “the same set” used by the alternatives. Neither assumption holds with the specified data:

   - §5.1 adds only `route_account`, `route_app`, `path_front` and `path_target`; it publishes neither T’s HA status nor its pool. Both predicates deliberately ignore HA. See [design:166](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md:166).
   - The existing HA ingress projection cannot supply this information for cross-region targets: it filters live records by the reader’s region. See [haingress.go:40](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/provision/haingress.go:40).
   - `backhaulAlternative` and `handoverAlternative` require published claims for T. Holder following instead uses `boxInRegionView`, which checks region, placement, storage identity, admission, freshness and dialability—but requires neither a T claim nor membership in T’s pool. These are different destination sets. See [backhaul_retry.go:64](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_retry.go:64), [backhaul_retry.go:109](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_retry.go:109), and [holderview.go:90](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/holderview.go:90).

   **Failure scenario:** H is healthy in one region. In another region, upgraded B publishes T; old C holds T’s lease, but the sender’s current publication for C does not yet contain T. C’s box file is otherwise readable and in B’s region view. The sender sees one T publisher and has no published HA marker to trigger the pool gate. It sends to B, learns C only from B’s refusal, and rejects the follow for missing `path-hops-1`, returning 503 instead of today’s H fallback. Holder discovery follows exactly this path at [backhaul_holder.go:275](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:275). C need not have joined after the check.

   **Concrete fix:** specify authoritative HA and pool metadata for remote targets, including unknown-value handling, or conservatively gate every remote target. Define readiness over a set covering **all possible holder and retry destinations**, including holders without a current T claim. Unknown or incomplete evidence must preserve the pre-hop fallback. Add a witness with one published T claim and an old, already-present holder whose file lacks that claim.

   **Fault family:** destination eligibility throughout mixed-version forwarding. This repeats **R1 P1-6 and R3 P1-1**; the existing stopping-rule history continues.

No additional P2 or P3 findings. The unchanged earlier resolutions were not reopened.

**NOT READY**