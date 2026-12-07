**Verdict: READY AFTER FIXES.** No P1. The code is correct and the platform-box path is unchanged, but the 5-minute period is not reliably met on a real fleet box, and the docs sentence overstates it.

## P2

1. **The backstop can skip a whole floor pass, so a policy change can take about 11.5 minutes.**
   - A fleet box has no change index, so its only periodic full pass is the instances floor, which sleeps 5:00–6:00 between passes (`internal/host/agent.go:4480-4484`).
   - The backstop comes due 5:00–5:30 after the last one (`internal/provision/apppolicy_cache.go:154-158`).
   - When the floor's sleep is shorter than the backstop's jitter, that pass finds it not yet due and the read waits for the next pass.
   - I simulated this: with fast passes, 25% of backstop gaps exceed 400 s and the longest was 690 s; at 20 s passes 2.8%; at 40 s passes none.
   - Fix: make the fleet period fall safely inside the floor's minimum, for example no upward jitter on fleet boxes or a period of about 4 minutes. The floor still caps listings at 288 a day.

2. **The docs sentence is too optimistic** (`docs/site/cli.md:272`). "Within about 5 minutes" is really 5 to 6 minutes plus pass time at best, and up to about 11.5 minutes under finding 1. Fix finding 1 and say "about 6 minutes", or reword to match.

3. **No test pins the wiring.** Removing `.WithBackstop(policyBackstop(os.Getenv))` from `armPolicyCache` (`internal/host/agent.go:2214`) fails nothing: `policybackstop_test.go` tests only the pure function, and `apppolicy_cache_test.go:504` builds its own cache. Add a witness that the armed cache on a fleet box lists again after about 5 minutes.

## P3

4. **The provision test's bounds are loose** (`internal/provision/apppolicy_cache_test.go:508-530`). It steps one minute at a time, so a period anywhere from about 4:00 to 5:27 passes. It also never models the production 5–6 minute cadence, which is why it misses finding 1.
5. **Stale comments in `apppolicy_cache.go`.** Line 30 still says "30 to 33 minutes" in rule 1; lines 57-61 say a disarmed box waits "up to about 33 minutes", with no fleet exception; lines 25-27 have two parentheticals run together.
6. **The authority spec is not amended.** `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:250,262` still says at most 48 LISTs and about 33 minutes, with no fleet exception.
7. **"Owned fleet" in the new docs sentence** differs from "your own fleet" three lines above it. I did not check whether the sentence went through copy review.

## Brief checks

- **Read rules and platform path:** only `completeBackstop` changed. A non-fleet box gets `release.ChangeIndexBackstop` through `policyBackstop`, and zero falls back to the same value, so the arithmetic is identical. Rules 2-4 are untouched.
- **Detection and arming:** `policyBackstop` uses `shouldSkipPublisherElection(getenv)`, the same test `armChangeIndex` uses (`internal/host/changeindex.go:66`). The period is set before the cache is stored (`agent.go:1131`), and both reconcile loops start after that (`agent.go:1147,1159`).
- **Tests run:** the two new provision tests, `TestPolicyBackstopFollowsTheFleetBox`, `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` all pass at 85bfa49a2. `go vet` printed nothing for either package. The census tests needed the sandbox off because the Go build cache is read-only inside it.

## Census verdicts

- **`internal/host`: approve.** Read `armPolicyCache` and `policyBackstop` (`agent.go:2213-2225`) and `shouldSkipPublisherElection` (`agent.go:4675`). The only input is `CARLOS_FLEET` from the agent's own environment, which the agent already reads. No new open, exec, query or path, and no check weakened.
- **`internal/provision`: approve.** Read `WithBackstop`, `period`, `completeBackstop` (`apppolicy_cache.go:105-158`) and what they reach: `backstop`, `read`, `readDue` (`:178-334`). Same `ListETags` of `control/app-policy/` and the same verified `apppolicy.Get`, only more often. The period is a compile-time constant; nothing a tenant, app or box agent can write or name reaches it.
- **Overlay and seal:** the unchanged seal (`31a6e408…` → same) fits an envelope-only overlay, and the census test passes with it.
