Reviewed `da418ae7adbc5da8b12bc303d63214229a4970ba`, branch round 1. **One P1 and one P2.** Findings are verified by source tracing; no tests were run. The census dependency scan was blocked by the read-only filesystem. The packaged diff’s changed lines match Git, and `git diff --check` passes.

**P1 — Stale fleet routes still override a born-HA app’s region.**

The backfill fix at [sealkey.go:298](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/sealkey.go:298) prevents writing fleet placement onto an HA row, but leaves the stale route intact. [appPlacement, fleets.go:723](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/fleets.go:723) still derives placement from that route whenever stored placement is empty, without checking `ha_pool`.

Failure scenario: purge a legacy fleet app, then recreate its name as HA while a non-forward fleet route remains. Enable correctly writes `Pool: "ha", Regions: ["us"]`, but the next instance create derives `fleet/<name>` from the stale route. [apiinstances.go:2043](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances.go:2043) substitutes that region and skips the manifest’s region restriction. With the fleet otherwise admitted, the record can be created outside the bound region, without HA stamping.

[TestBackfillSkipsHAAppWithStaleRoute:786](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/appregion_ha_test.go:786) already constructs the stale-route state, but checks only stored placement and the app row—not effective placement or instance creation.

Fix: enforce “a born-HA app has no fleet placement” in the shared effective-placement resolver, preserving fallback for legacy apps. Extend the test through instance creation and verify the record’s region, pool and HA flag, with a legacy positive control.

**Fault family:** G6-2.5, placement remains bound to the app incarnation. This repeats the plan’s P1-3 and Task 4’s backfill finding. Apply stopping rule 2 before another local patch: my recommendation is its central-invariant-and-guard-test option.

**P2 — Home-region refusals omit the allowed region.**

At [apiinstances.go:2047](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances.go:2047), the message renders stored region codes directly. A home-region HA app has `Regions: [""]`, so requesting `us` produces:

> region us is not one this app runs in — allowed:

The new [home-region test:216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/internal/console/apiinstances_haenable_test.go:216) establishes this manifest shape but checks only the refusal status.

Fix: render both the requested region and allowed regions through `homeRegionOut` or the existing region-label formatter; assert that the refusal names the home region. Fix before merge, without another review round.

**Fault family:** internal region representation must not erase actionable information from user-facing errors.

**Census verdict**

| Card item | Verdict | Evidence |
|---|---|---|
| Root envelope `.` | **APPROVE** | Read `runAppsCreate` and `haMismatchErr` in [apps.go:511](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/apps.go:511), and the response fields, delegation and request construction in [apimode.go:1075](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-pool/apimode.go:1075). The change adds an optional JSON boolean, response decoding, confirmation checking and output. It retains the existing request transport and introduces no new tenant-controlled filesystem path, execution input or weakened root check. |
| Individual units / disposition changes | **None** | The card and overlay contain zero unit changes and one envelope re-pin. |

This approves the source change represented by the card; it does not claim a successful census test run.

**Deferred minors triage**

| Ledger item | Before merge? | Disposition |
|---|---|---|
| Task 3: blank home-region names | **Yes** | P2 above. |
| Task 4: recorder omits GETs and fleet-registry snapshots | No separate requirement | Keep deferred; the P1 fix needs effective-placement and record assertions. |
| Task 5: handler-written `got` lacks explicit synchronization | No | Keep deferred; use a channel or mutex. No race-detector result was obtained here. |
| Task 6: HA failure hides simultaneous analytics failure | No | Keep for the copy follow-up; both failures are logged. |
| Tasks 2/6: extra manifest read on General | No | Request-cached; no correctness defect established. |
| Task 6: missing forged-field combination tests | No | The server ignores `ha_region` without HA and validates the selected region with HA. Add coverage later. |

No additional P3 findings. Tasks 8 and 9 remain the acknowledged copy/docs merge gates; their placeholders were not counted as new findings.

**NOT READY**