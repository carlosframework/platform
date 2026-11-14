Checked tip `39d3239d`. Packaged diff matches Git; `git diff --check` passes. Source review only; no tests run.

- **P1 / Fable P2-1 — NOT ADDRESSED in full.** Runtime correction is sound: [effectivePlacement, fleets.go:754](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/fleets.go:754) suppresses both stored placement and fallback for HA rows. The current effective-placement readers use it. The stale-route test asserts HA, pool `ha`, region `us` for both instance and sidecar, with legacy fleet controls at [apiinstances_haenable_test.go:566](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances_haenable_test.go:566) and [:590](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances_haenable_test.go:590).

  **The required guard remains incomplete.** [placement_census_test.go:95](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/placement_census_test.go:95) checks two fold-function names and SQL literals, but not raw-helper callers or consumers of an already-folded value. Restoring the previous `regionFactsFor` body would bypass the resolver again: `Store.AppPlacement` returns empty for HA, then `placed = routeFleet` restores the stale fleet. That body contains neither a monitored fold call nor placement SQL, so this guard would accept it. The corrected code is at [regionfacts.go:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/regionfacts.go:189). This leaves the controller’s “every placement reader” guard requirement unmet.

  The SQL exceptions are safe through current production call paths: conditional placement writes exclude HA at [store.go:2056](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/store.go:2056); create-with-place refuses HA; claim placement has the locked HA refusal; demo placement updates only its freshly inserted non-HA row. Some writers rely on those caller restrictions rather than their own SQL predicate.

- **P2 — ADDRESSED.** [apiinstances.go:2047](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances.go:2047) substitutes formatted requested and allowed region values without changing wording. [apiinstances_haenable_test.go:236](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances_haenable_test.go:236) asserts `allowed: ie`.

- **Fable P3-1 — ADDRESSED.** Both callers pass the app name; [hapool.go:151](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/hapool.go:151) includes it in the refusal log.

- **Fable P3-2 — ADDRESSED.** [cmd/console/main.go:69](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/cmd/console/main.go:69) names all four gated operations.

- **Fable P3-4 — ADDRESSED.** [server.go:5555](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/server.go:5555) refuses temporary-plus-HA before reads or writes, with refusal and legacy-control coverage.

New Critical/Important findings: none beyond the incomplete guard under P1 above.

NOT READY