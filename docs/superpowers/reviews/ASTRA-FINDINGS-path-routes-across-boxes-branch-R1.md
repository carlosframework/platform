Reviewed `40d86b44..96d20217`, whole-branch round 1. **Two P1 findings and one P2 finding.** Evidence below is verified by source inspection; targeted tests could not run.

1. **P1 — Cross-box selection bypasses the front’s import gate.** Tasks 6/8; front admission.

   **Evidence:** [PathFront](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/pathroute.go:14) permits an import-gated instance. [ServeHTTP](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2361) dispatches a remote selection before reaching `importGateAdmit`. On the receiving box, [importGateAdmit](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/importgate.go:38) substitutes the target for the front when no local front exists.

   **Failure scenario:** H is an uncommitted import on box A; `/acme` selects an ungated instance T on B. A forwards before checking H’s import gate. B sees no H row, checks T twice, and serves the request without a verify token. Direct ingress on B also serves it. This violates the existing invariant tested by `TestImportGateCoversPathRoutes`: a gated front’s prefixes must remain closed.

   **Fix:** Preserve and enforce the front’s import refusal across placement. Publish enough front admission state for non-home ingress to refuse it, and check the locally known gate before remote dispatch. Extend the import-gate witness to front-box, target-box, and third-box ingress, including rollback’s closed gate.

   **Fault family:** front admission must survive path selection and relocation. This promotes Task 8’s parked import-gate concern to a merge blocker.

2. **P1 — Target HA handling runs before the front’s exact-name ownership check.** Tasks 8/9; selection versus dispatch.

   **Evidence:** [haRouteName](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:99) changes the HA lookup to T after local path selection. [ServeHTTP](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2364) runs that lookup before `serveNameOwner`. [routeHAIngress](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:118) can return a terminal refusal before ownership is checked.

   **Failure scenario:** Account A’s local catch-all inherits a prefix selecting local HA target T. Account B owns the requested hostname H exactly on another box. If T is import-blocked, its HA handling returns 503 immediately; B’s healthy exact route never receives the request. H itself needs no path map. The existing wildcard-precedence test uses a non-HA target and misses this interaction.

   **Fix:** For a locally selected path target, settle front-name ownership before running target-specific HA handling. Preserve the existing miss-path HA behavior. Extend the wildcard and attached-alias precedence tests with an HA target that refuses and one that requires forwarding; neither may intercept the foreign exact name.

   **Fault family:** exact front-name authority must precede dispatch under a selected target. Related history: Task 8 R1 A-P1-1.

3. **P2 — Remote ownership changes do not trigger upgrade revalidation.** Task 8; upgrade lifecycle.

   **Evidence:** [upgradeSelection](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathhop.go:256) now depends on remote name authority, but the only production caller of `sweepUpgrades` is [Reload](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:1584). [Home-map publication](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:673) does not trigger it. The [ownership-change test](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/path_across_e2e_test.go:893) explicitly changes the local registry and reloads afterward.

   **Failure scenario:** A case 3 tunnel upgrade is admitted for H and T in account A. A later home-map refresh assigns H to account B while the target box’s registry remains unchanged. New requests and reservations reject A’s selection, but the existing stream survives until an unrelated reload.

   **Fix:** Trigger revalidation after publication of home-map authority changes, outside the home-map lock. Cover mesh-key changes that alter the shared ownership verdict too. Add a witness that changes only remote state and observes cancellation without calling `Reload` or `sweepUpgrades` explicitly.

   **Fault family:** request/upgrade ownership consistency—the Task 8 R1/R2 family. Retain that round history; the shared predicate also needs its invalidation events connected.

**Deferred-item triage**

- **Fix before merge:** Task 8’s parked import-gate concern and home-map-triggered upgrade sweeping, as findings 1 and 3.
- **Already addressed:** missing generation triggers disable reuse; newly created replacement databases receive distinct epochs; unread claims retain rows; the task-level ownership and cache fixes remain present.
- **Keep deferred:** memo lifetime, duplicated SQL, mutable eligibility fixtures, guard/test-strength improvements, logging and comment cleanup, certificate serial generation, mixed-case Host coverage, and benchmark default placement. None established another blocker.
- **Keep as operational follow-ups:** same-file restore epoch handling, intermediate-schema concurrent migration, and the rollout checker’s eligibility/authority limitations. The checker must not be treated as proof across subsequent placement, ownership, or admission changes.
- **Keep the accepted rulings:** cold Reload cost, platform-alias canonicalization, regional fallback behavior, cross-box response-cache removal, and login refusal semantics. The broader HA upgrade-model concern remains separate from finding 3.

The topology tests use distinct destination transports and backend observations. I found no new `time.Sleep` calls in the reviewed tests. Go-file whitespace checks passed; the complete diff reports trailing whitespace in historical review documents.

The targeted test command stopped before compilation because Go attempted to update `go.mod` on the read-only filesystem. No files were changed, no full suites ran, and `GOCACHE` remained unset.

NOT READY