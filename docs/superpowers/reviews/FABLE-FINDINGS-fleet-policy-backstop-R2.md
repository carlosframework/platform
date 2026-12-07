**Verdict: READY AFTER FIXES.** No P1, two P2. Round 1's fixes hold for an idle fleet box, but d00955b1e removed the jitter from platform boxes, and the "about 6 minutes" bound fails when a non-floor full pass does the listing.

## Round 1 P1 and P2

- **Astra P1-1 / Fable P2-1 (an idle box skips a floor pass): partly resolved.** The exact 5:00 period fixes the idle case, and `TestAFleetCacheListsAtEveryFloorPass` pins it. It is not fixed when another full pass lists (P2-2 below).
- **Astra P1-2 (census overlay cannot land on main): resolved.** The chain entry follows `managed-fleets-2c` at seal `9031288c…`, and both census tests pass at e459dafe9.
- **Astra P2-3 / Fable P2-3 (tests do not pin 5 minutes, 288, or the wiring): resolved.** There is a literal `5*time.Minute` pin, a 287–288 day count, and `TestArmPolicyCacheArmsTheFleetBackstopOnAFleetBox` goes through `armPolicyCache`.
- **Fable P2-2 (docs sentence): partly resolved.** It now says "about 6 minutes", which is right for an idle box only (P2-2).

## P2

1. **Platform boxes lost their backstop jitter, so the platform path is not unchanged.**
   - `policyBackstop` returns `release.ChangeIndexBackstop` for a non-fleet box (`internal/host/agent.go:2224`), and `armPolicyCache` always passes it to `WithBackstop` (`agent.go:2214`).
   - That makes `c.every` 30 minutes, so `completeBackstop` takes the exact branch (`internal/provision/apppolicy_cache.go:171-174`) and never reaches the jittered line.
   - Every platform box now lists exactly 30:00 after its last listing, not 30–33 minutes. The comments still say 30 to 33 (`apppolicy_cache.go:29`, `agent.go:2204`).
   - No test catches it: the wiring test compares `Backstop()`, which returns the same value either way, and the quiet-day test (`apppolicy_cache_test.go:248`) builds a default cache.
   - Fix: have `policyBackstop` return 0 on a non-fleet box, or call `WithBackstop` only on a fleet box. Add a test that the armed platform cache schedules with jitter.

2. **"Every floor pass finds the backstop due" is false when another full pass lists, so the lag can reach about 11 minutes.**
   - The fast converge loop also runs full passes with the same cache on a fleet box: on a serial move and on `backstopFullDue` requests (`agent.go:3334-3352`, `3401-3408`, `fleetbind.go:393`), with the cache attached at `agent.go:4044`.
   - Any of those lists when the backstop is due, which moves the listing off the floor's phase.
   - Example: a deploy's full pass lists at L, a floor pass runs at L+4:59 and finds it not due, and the next floor pass is at L+10:59. A change written just after L waits nearly 11 minutes.
   - I derived this from the code and did not run it. The new test models only floor passes.
   - The claim appears in `apppolicy_cache.go:108-112` and `61-64`, `docs/site/cli.md:272`, and the spec amendment (`2026-10-21-instance-sizes-and-egress-design.md:261-265`).
   - Fix, either:
     - let only the floor pass run a fleet box's listing, which gives a hard 6 minutes plus pass time and still at most 288 a day; or
     - keep the code and say "usually within about 6 minutes, at most about 11" in the comment, docs and spec.

## P3

3. The R2 brief names commit c497aedba as under review (`CODEX-REVIEW-BRIEF-fleet-policy-backstop-R2.md:3-4`); the fixes are in d00955b1e. I reviewed e459dafe9 as you asked.
4. The spec amendment says the backstop runs "exactly every 5 minutes". The period is exact, but the listing runs at each 5–6 minute floor pass.
5. `TestAFleetCacheListsAtMost288TimesADay` steps one minute at a time, so on its own it would pass for any period from 4:01 to 5:00. The literal pin covers this.
6. `Backstop()` documents the default as "jittered upward by up to a tenth" but returns the unjittered value (`apppolicy_cache.go:123-125`).

## Brief checks

- **Detection and arming:** `policyBackstop` uses `shouldSkipPublisherElection` (`agent.go:2221`, `4675`). `armPolicyCache` runs at `agent.go:1131`, before `fastConvergeLoop` (`1147`) and `instancesLoop` (`1159`).
- **Read rules 2–4:** unchanged; only `completeBackstop` and the new period plumbing differ.
- **Tests run:** the four new provision tests, the two host tests, `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` all pass. The census pair needed the sandbox off because the Go build cache is read-only inside it.

## Census verdicts

- **`internal/host`: approve.** I read `armPolicyCache` and `policyBackstop` (`agent.go:2213-2225`) and `shouldSkipPublisherElection` (`4675`). The only input is `CARLOS_FLEET` from the agent's own environment, which it already reads. There is no new open, exec, query or path, and no check is weakened. P2-1 is a timing regression, not a new root input.
- **`internal/provision`: approve.** I read `WithBackstop`, `Backstop`, `period`, `completeBackstop` (`apppolicy_cache.go:116-176`) and what they reach: `read`, `backstop`, `readDue` (`:196-345`). It is the same `ListETags` of `control/app-policy/` and the same verified `apppolicy.Get`, only more often. The period is a compile-time constant that nothing a tenant, app or box agent writes can reach.
- **Overlay and seal:** the seal is unchanged (`9031288c…` → same), which fits an envelope-only overlay on current main. Fixing P2-1 or P2-2 changes both packages, so the overlay needs regenerating afterwards.

**READY AFTER FIXES**
