**Verdict: READY AFTER FIXES.** No P1, one P2 (the census chain conflicts with current main), three P3. Reviewed at 03ec2c802 against `origin/main` d507d876f, which is one commit past the branch's merge base.

## Round 2 P1 and P2

- **Astra P1 / Fable P2-1 (platform boxes lost their jitter): resolved.** `policyBackstop` returns 0 off-fleet (`internal/host/policybackstop.go:21-25`), so `completeBackstop` takes the jittered line (`internal/provision/apppolicy_cache.go:178-182`). The wiring test now checks `Exact()` and the default test checks the 30 to 33 minute spread.
- **Astra P2 / Fable P2-2 (the six-minute promise): resolved as recommended.** The code is unchanged; the cache comment, `docs/site/cli.md:272` and the spec amendment all say "usually within about 6 minutes and at most about 11".

## P2

1. **The branch no longer merges cleanly into main.** Main's d507d876f appended `plan14-root-reads-backhaul-race.tsv` to `plan14-root-reads-chain.tsv` at the same line this branch appends its overlay, so `git merge-tree` reports a content conflict.
   - Both entries carry the same seal (`9031288c…`), and main's overlay re-pins only `internal/edge`, so the fix should be mechanical: keep both lines, main's first.
   - Re-run the two census tests after resolving.

## P3

2. `internal/host/agent.go:2204` still states the budget as "one backstop listing every 30 to 33 minutes" with no fleet exception.
3. `apps_policy.go:40` (the `carlos apps set -h` text) still says "within about 33 minutes on another box". That is true as a bound for a fleet box, but it no longer matches `cli.md:272`.
4. The R3 brief names c497aedba as the commit under review; the fixes are in 62e7f7d8c.

## Brief checks

1. **Period and platform path:** only `completeBackstop` and the period plumbing changed. With `every == 0` the code path is the old one, and rules 2 to 4 are untouched (`apppolicy_cache.go:230-260`). The "at most about 11" bound holds: once due, any full pass lists, and floor passes are 5 to 6 minutes apart plus pass time (`agent.go:4465-4469`).
2. **Detection and arming:** `policyBackstop` calls `shouldSkipPublisherElection` (`agent.go:4659`). `armPolicyCache` runs at `agent.go:1131`, before `fastConvergeLoop` (1147) and `instancesLoop` (1159).
3. **Tests:** the four provision tests and two host tests pass. They would fail on a changed constant, fleet jitter, dropped wiring, or lost platform jitter. Nothing pins the off-phase case (a floor pass at 4:59 skipping), but the 288 test covers "never lists before due".
4. **Census tests:** `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` pass at the tip. They needed the sandbox off, because the Go build cache is read-only inside it.
5. **Docs:** the sentence at `cli.md:272` matches the behaviour.

## Census verdicts

- **`internal/host`: approve.** I read `armPolicyCache` and `policyBackstop` (`policybackstop.go:10-25`) and `shouldSkipPublisherElection`. The only input is `CARLOS_FLEET` from the agent's own environment, which it already reads. Nothing new is opened, run or queried, and no check is weakened.
- **`internal/provision`: approve.** I read `WithBackstop`, `Backstop`, `Exact`, `period`, `completeBackstop` (`apppolicy_cache.go:97-183`) and what they reach: `read` and `backstop` (`:206-330`). It is the same `ListETags` of `control/app-policy/` and the same verified GET, only more often. The period is a compile-time constant no tenant, app or box agent can reach.

**READY AFTER FIXES**
