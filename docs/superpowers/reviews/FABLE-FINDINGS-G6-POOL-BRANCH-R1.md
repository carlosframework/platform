# G6 pool path branch review, round 1 (tip da418ae7)

**Verdict: READY AFTER FIXES.** No P1, one P2, four P3s.

This is a read-only review: I ran no tests, no build and no census run (the session was in plan mode). Everything below comes from reading the diff and the code it touches; CI on the tip is the authority for compile, test and census-hash results.

## Findings

### P2-1: a stale legacy fleet route still places a born-HA app at the create doors

- **Where:** `internal/console/fleets.go:723-738` (`appPlacement`), read by the instance door at `apiinstances.go:1735` and applied at `:2043` (`region = placed`, skipping `m.Regions`). The sidecar door (`apisidecars.go:291`), the region door (`appregionset.go:204`) and `regioncandidates.go:304` read the same function.
- **Problem:** Task 4 fix round 2 guarded only the backfill's write (`sealkey.go` `backfillApp` → `SetAppPlacementIfContext`). When the placement column is empty, `appPlacement` falls back to `legacyFleetFromRoutes`, so the same stale route is still read live on every create.
- **Evidence:** the branch states the premise itself in the `backfillApp` comment: "Nothing deletes a purged app's routes, so a stale fleet/<f> route can outlive its app and name a born-HA app recreated under the same name". `TestBackfillSkipsHAAppWithStaleRoute` asserts only that the column stays empty; no test creates an instance in that world.
- **Failure scenario:**
  1. A listed account purges a legacy fleet-placed app whose non-forward route survives.
  2. It recreates the name with `--ha --region us` and enables; the manifest is `Pool ha, Regions [us]`.
  3. An instance create reads `placed = fleet/<f>` and writes a record `Pool: "ha", Region: "fleet/<f>", HA: false`.
  4. The app shows as HA in Settings but its instance is legacy on a fleet, and a static record with that pool is served by the HA pool's boxes whatever its region.
- **Scope:** this is not an admission breach, because the account is listed and the pool gate still runs. The precondition is narrow.
- **Fix:** in `appPlacement`, when the stored column is empty and the live row has `ha_pool`, return `""` without the route fallback. Extend `TestBackfillSkipsHAAppWithStaleRoute`, or add a sibling on `haEnableWorld`, to create an instance and assert `Region us, HA true`, with a plain legacy app still inheriting the route as the control.
- **Fault family:** G6-2.5, a born-HA app's placement stays bound to its row (the same family as plan R1 P1-3). The fix touches the instance create door, so the fix itself gets checked under the stopping rules.

### P3 (follow-up list)

1. `hapool.go:150`: `haCreateChoice` passes `""` as the app to `haPoolRefusal`, so the journal line reads `api create bab/: pool ha refused`. Pass the name through.
2. `cmd/console/main.go:70`: the header comment names only the instance and sidecar doors; the list also gates app create with `ha` and the enable door's first create.
3. `hapoolcopy.go:21,24`: two constant comments describe the wrong refusal. `haCopyNeedsRegion` is "no explicit region"; `haCopyRegion` is "region has no HA pool". Fix with Task 8.
4. `server.go:5597`: `claimAppWith` picks the temporary insert before the HA insert. No caller sets both today; make the combination an explicit refusal.

## What I checked and found sound

- **Pool admission.**
  - `refuseHAPool` sits after `ValidateShape` and `haCreateShapeRefusal` and before the environment binding, on the one path every instance arm passes; the sidecar gate sits after the pause.
  - The only console record writers are `createRecordWithLifetime`, `createRecordMarked`, `CreateSidecarRecord` (all behind the two gated doors) and the domain-attach first route (pool `""`).
  - The only manifest writers are the enable door, the updates-policy door (409 with no manifest, copies the existing one) and the two demo writers (no pool).
  - Non-members get the 404 before the gate; the tests assert it byte-identical with no bucket change.
- **Binding.**
  - Create re-checks `region != rq.haRegion` after `beforeClaimRegion`.
  - Enable binds only on `created`, under `beginCopiesMutation`'s incarnation pin.
  - `SetAppRegion` and `SetAppPlacementIfContext` carry `ha_pool = ''` in the UPDATE.
  - The place door has all three layers.
  - Both swap doors capture admission before the `AppHAPool` read (`apicli.go:109`, `appswap.go:42`), so the recreated-name case is pinned.
  - The row-level account move carries `ha_pool` with the row, and the destination still meets the gate at enable and instance create.
- **Person-only.** `haCreateChoice` checks `p.Kind` first; a plain create's answer is unchanged.
- **Legacy.** `haManifestBinding` returns nil for an empty row pool before anything else; the status line changes only pages whose manifest pool is HA-scoped.
- **Web UI.** The server re-runs `pickedRegion` and `haCreateChoice`; `ha_region` is read only when `ha` is set and `region` is empty; the templates use constants and the existing `small` class only.
- **Tests.** I sampled the gate tests and the create-binding race test. Refusals snapshot bucket keys, write counts and LISTs; controls repeat the same request; the race uses a blocking hook, not timing.

## Census

| Unit / envelope | Lines read | Verdict |
|---|---|---|
| Envelope `.` (root package) | `apps.go` `runAppsCreate` 517-640, `haMismatchErr` and constants 641-656; `apimode.go` `apiCreateAppResult` 1064-1080, `createAppAnalytics` / `createAppHA` 1113-1140 | **APPROVE** |
| Units with a new disposition | none (overlay: 0 body, 0 sites, 1 envelope; seal unchanged `bc138ce5…`) | n/a |

The change adds one bool flag, one `omitempty` JSON field on an existing POST, two decoded response fields, one string compare and one print of a console-supplied string. Root opens, runs, queries and follows nothing new, and no check is weakened. The root package does not import `internal/console`, so the card's scope claim holds. I did not recompute the envelope hash.

## Deferred minors

None must be fixed before merge.

| Minor | Triage |
|---|---|
| Task 3: `apiinstances.go:2047` prints "allowed: " with an empty name for a home-region HA app | Fix with Task 8. Dev's HA region is its home, so the exit test will show it. |
| Task 4: pre-hook recorder does not witness Gets or snapshot the registry | Follow-up. |
| Task 5: `TestCreateAppHASendsTheFlag` reads `got` without a mutex | Follow-up; a cheap mutex if CI's race run ever flags it. |
| Task 6: HA refusal and analytics failure show only the HA flash | Needs copy; follow-up. |
| Task 2/6: one extra manifest read per Settings General view | Follow-up; it is request-cached and only on that section. |
| Task 6: no direct test for forged `ha_region` without `ha`, or `ha` with both fields | Follow-up; the code path at `server.go` `handleNewApp` is unambiguous. |

**READY AFTER FIXES**: fix P2-1 without another round. The branch still cannot merge until Tasks 8 and 9 replace the COPY-PENDING strings.
