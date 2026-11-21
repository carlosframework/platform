- **R1 P1-1 — Resolved:** separate route-owner fields preserve the existing mixed-owner door refusal.
- **R1 P1-2 — Resolved:** exact lookup, shared eligibility predicates, and local entry checks define eligible targets.
- **R1 P1-3 — Resolved:** aliases are excluded from cross-box selection.
- **R1 P1-4 — Resolved:** the ownership bypass requires evidence for the exact front name.
- **R1 P1-5 — Resolved:** §5.7 explicitly assigns HA dispatch to the selected route.
- **R1 P1-6 — Partly resolved:** every dial checks capability, but discovering an incompatible holder after the first attempt still breaks the rollout guarantee. Carried forward below.
- **R1 P1-7 — Resolved:** purge resolution and execution both gain the required ownership checks.
- **R1 P2-8 — Resolved:** login refusal retains the intended target independently of fallback.
- **R1 P2-9 — Resolved:** reconciliation, fingerprinting, and reload have explicit measurement requirements and budgets.
- **R2 P1-1 — Resolved:** shared predicates and the required agreement test address forward-route eligibility.
- **R2 P1-2 — Resolved:** the door cut covers both originating calls and received door-marked hops.

Reviewed commit `6f1284ef18adf9428f06920ce9925e25307d6861`, round 3 of 3, against the checked-out code and amadan’s `origin/main`. No files changed or tests run.

1. **P1 — §§5.4, 5.7, 8: an upgraded HA destination can discover an incompatible holder too late to preserve the fallback.**

   **Problem:** §5.4 explicitly returns 503 when a holder or handover follow lacks `path-hops-1` ([design:296](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md:296)). That contradicts the requirement that a mixed-version roll must not turn today’s 200 into an error ([design:87](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md:87)). Checking each actual dial prevents delivery to an old receiver, but does not establish that the selected HA route can finish serving the request.

   **Failure scenario:** H lives on upgraded box A. Its prefix names HA target T, whose pool contains upgraded box B and old box C. C holds T’s lease. A has no cached holder and selects B’s eligible exact publication. B re-resolves the request to local T, then returns a holder refusal naming C. A refuses the follow because C lacks `path-hops-1` and relays 503. Before this release, T was non-local to A, so the prefix fell through to healthy H and returned 200.

   **Verified evidence:** current derivation omits non-local targets ([aliases.go:698](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:698)). A forwarded HA request encountering another lease holder returns 503 with that holder’s reference ([haforward.go:322](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/activator/haforward.go:322)). The sender discovers and considers following that reference only after receiving the first response ([backhaul_holder.go:275](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:275)).

   **Concrete fix:** establish HA capability readiness before committing to path dispatch. A conservative rule is to require every eligible destination in T’s pool to support `path-hops-1`; incomplete or mixed evidence keeps today’s H fallback before any hop. Retain the per-destination checks. Require a witness with an upgraded first destination, an uncached old holder, and a healthy front route; assert the fallback response, not merely that the old holder was never dialled.

   **Fault family:** destination eligibility throughout mixed-version forwarding. This repeats **R1 P1-6**, which round 2 resolved by excluding HA and substitutions; revision 3 reintroduces the availability failure.

No additional P2 or P3 findings.

The sole blocking cause is capability discovery after committing to HA dispatch. Refusing that dispatch up front and preserving the existing fallback removes this failure. Cutting HA targets would also remove it, but conflicts with Paul’s explicit scope ruling; the readiness gate is the recommended approach. This completes round 3. A fourth review requires Paul’s approval under the stopping rules.

**NOT READY**