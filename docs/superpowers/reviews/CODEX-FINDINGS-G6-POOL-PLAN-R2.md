- **R1 P1-1 — resolved:** restricted pools are collected from every configured region, independently of `HARegions`.
- **R1 P1-2 — resolved:** authorization uses the pool name, covering records served across regions.
- **R1 P1-3 — resolved:** placement now requires an incarnation recheck under locks and a conditional store update.
- **R1 P1-4 — partly resolved:** `AppsDomain` is supplied, but the revised tests still require controls that cannot succeed.
- **R1 P2-5 — resolved:** the race test requires successful creation, a forced interleaving, and successful enable.
- **R1 P2-6 — resolved:** the older-console test now exercises the real CLI’s exit status and output.

Reviewed commit `db44f924bf93e84ebb5b72735e24719eb1fe604b`.

**P1 — Tasks 1 and 3: required positive controls conflict with existing behavior.** Carries forward R1 P1-4.

Two concrete failures remain:

1. **Task 3’s plain-instance control fails before the HA assertions.** [Plan:270](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:270) requires a plain app to enable and create a home-region instance with status 201. However, `haPoolWorldNew` configures a hibernation bucket and installs a `dbReplica` stub that calls `t.Error` and returns an error ([fixture:134](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/ha_pool_scope_test.go:134), [fixture:179](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/ha_pool_scope_test.go:179)). This unpooled home create enters the legacy leftover check, calls that stub, and returns 503 ([createleftovers.go:45](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/createleftovers.go:45), [createleftovers.go:195](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/createleftovers.go:195)). Setting `AppsDomain` does not resolve this failure.

2. **Task 1’s pooled `--from` control cannot succeed by listing the account.** [Plan:139–145](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/docs/superpowers/plans/2026-11-12-g6-pool-path.md:139) requires successful controls for the gate tests, including the seeded request. But `seedPlacementRefusal` rejects every nonempty manifest pool with 409 ([apiinstanceseed.go:114](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstanceseed.go:114)), before source resolution ([apiinstanceseed.go:262](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstanceseed.go:262)). Listing `bab` cannot make that pooled request succeed.

**Concrete fix:** Give the plain-home control an empty, working replica reader, retaining the rejecting stub for scoped-HA operations. For pooled `--from`, assert that listing the account advances the request from the HA authorization 403 to the existing seed-placement 409, with no writes. Keep a separate successful plain-create control.

**Fault family:** Test prerequisites must reach the behavior being tested. This family remains outstanding for two consecutive rounds; stopping rule 2 applies. I recommend consolidating fixture prerequisites into one shared contract with a guard test before further implementation.

No additional P2 or P3 findings. The rollout instructions are sufficient provided the account inventory and allowlist installation precede restart; a permissive code fallback would violate the required empty-list behavior.

No files were changed or test suites run. Both architecture-specific `go list` checks were blocked by read-only Go-cache access, so live census enumeration remains unverified.

**NOT READY**