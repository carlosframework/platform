Reviewed `ba96f50b1920b7118c4eec190588a179f6a68118`. Findings are against the plan and code at that commit.

1. **P1 — Task 1: removing a region from `CONSOLE_HA_REGIONS` opens its scoped pools.**

   The predicate prescribed at [plan:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:59) requires the region to be HA-enabled. But capacity configuration can retain that region’s `ha_pools`: parsing checks that every enabled region has coordinates, without requiring the reverse ([hacapacity.go:175](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/hacapacity.go:175)).

   **Failure:** Keep US scoped to `ha`, omit US from `CONSOLE_HA_REGIONS`, and give an unlisted account a store-mode manifest with `Pool:"ha"`. Its explicit US create passes the proposed allowlist gate. Existing HA capacity checks also disappear because `haCreate` returns false ([seedmove.go:40](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/seedmove.go:40), [nocapacity.go:49](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/nocapacity.go:49)).

   **Fix:** Determine pool authorization from configured scope independently of the HA activation switch. Add instance and sidecar refusal tests with a scoped region omitted from `HARegions`, asserting no writes.

   **Fault family:** Pool authorization must fail closed across configuration changes.

2. **P1 — Task 1: checking only the declared region misses routes served across regions.**

   The proposed instance gate receives only `region` and `rec.Pool` ([plan:148](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:148)). Static records qualify for service everywhere ([reconcile.go:412](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/provision/reconcile.go:412)); reconciliation accepts them across platform regions whenever the box serves their pool ([reconcile.go:524](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/provision/reconcile.go:524)).

   **Failure:** With US/`ha` scoped and home IE unscoped, an unlisted account’s store-mode manifest names `ha`. Creating a static record in home IE passes the proposed gate, but US boxes serving `ha` also materialize its route. No region misconfiguration is needed.

   **Fix:** Make admission account for every region that can serve the record’s shape. Gate an everywhere-class record against relevant scoped pools, and cover placement transitions that introduce such service. Test both refusal before writes and downstream reconciliation scope.

   **Fault family:** Authorization must cover actual serving destinations, not just the stored region.

3. **P1 — Task 4: the placement refusal can become stale before the write.**

   The plan puts the row check near the start of `placeAppTarget` ([plan:290](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:290)). The account/app locks are acquired later ([fleets.go:894](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/fleets.go:894)), and the placement setter updates by account/name without an incarnation or HA condition ([store.go:2040](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/store.go:2040)).

   **Failure:** On a home-scoped HA deployment with hostname history inactive, a placement request passes the check for a plain app, then pauses. That app is purged and its name recreated as HA. The request resumes and places the new HA row on a fleet. Subsequent instance creation substitutes that fleet for the region and skips the manifest’s region restriction ([apiinstances.go:2030](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances.go:2030)).

   **Fix:** Recheck HA intent and the admitted incarnation under the mutation locks; make the store update conditional on the same incarnation and `ha_pool = ''`. Add a deterministic paused-placement/recreation test.

   **Fault family:** G6-2.5 — born-HA placement must remain bound to the app incarnation.

4. **P1 — Task 3: the specified enable fixture cannot reach the binding code.**

   [Plan:262](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:262) specifies `haPoolWorldNew(..., nil)` for the enable tests. Neither that helper’s configuration ([ha_pool_scope_test.go:130](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/ha_pool_scope_test.go:130)) nor its base fixture supplies `AppsDomain` ([server_test.go:131](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/server_test.go:131)).

   **Failure:** The positive enable test receives 503 before reading the manifest or HA row, because enable requires `AppsDomain` ([apiinstances.go:3562](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances.go:3562)).

   **Fix:** Configure a valid platform apps domain in the enable fixture and use instance hostnames beneath the resulting account domain.

   **Fault family:** Test prerequisites must reach the behavior being tested.

5. **P2 — Task 4: the race simulation can pass without exercising the race.**

   [Plan:304](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:304) asserts state only *if* the row or manifest exists and does not require successful creation or enable.

   **Failure:** Region and enable requests can both finish with 404 before creation in every iteration. A broken manifest binding then goes untested; even a failed create can leave all assertions satisfied.

   **Fix:** Require successful creation, use barriers to force competing operations past app resolution, and require a final successful enable with matching pool/regions. Verify that removing the binding makes this test fail.

   **Fault family:** Concurrency tests must demonstrate that the disputed interleaving occurred.

6. **P2 — Task 5: the older-console test does not test the CLI’s failure behavior.**

   The tests at [plan:341](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:341) call `createAppHA` and `haMismatchErr` separately.

   **Failure:** Omitting the `haMismatchErr` call from `runAppsCreate` leaves both tests green while `--ha` against an older console exits successfully.

   **Fix:** Run the CLI against a mock older console that returns a successful plain-create response. Assert nonzero exit and an error identifying the created app. Use `carlosTestEnv` and a scratch working directory.

   **Fault family:** Compatibility checks must be enforced by the command users execute.

The rollout instruction explicitly requires installing the allowlist before restarting the console; that is sufficient ordering for the canary hazard. A permissive fallback would violate the required empty-list behavior.

No files were changed or test suites run. Both architecture-specific `go list` checks failed because the sandbox prevented Go-cache writes; census scope was checked against its source and recorded inventory instead.

**NOT READY**