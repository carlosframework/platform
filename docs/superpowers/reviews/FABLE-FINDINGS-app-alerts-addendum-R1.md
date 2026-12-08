**Verdict: READY AFTER FIXES.** No P1. Eight P2s, all spec-text fixes with a clear answer; four P3s. I read the code at 3bc2a7f05 and ran no tests.

## P2

**1. §3: a `down` copy never satisfies the firing formula as written.**
- Evidence: `reset()` builds a fresh sample with no `ObservedAt` (`internal/edge/replicaprober.go:172-181`). The disconnected branch (`:190-191`) and `Eject`/`EjectConn` (`:427-448`) do not set it either. Only a recorded probe does (`:305`).
- Scenario: a copy's box dies, its tunnel drops, and the heartbeat carries `state: down` with a zero `observed_at`. `observed_at - state_since >= N` is never true, so the headline case never fires. §10's own "a copy down for N fires once" would fail.
- Fix: measure against the heartbeat's `GeneratedAt`, not the copy's `observed_at`, and judge only a fresh hub heartbeat (`status.BoxStale`).
- Family: a missing observation read as healthy.

**2. §3: resetting `state_since` on every State change lets a dead copy never fire.**
- Evidence: unhealthy states change into each other and through `unknown`. `Eject` turns `failed` into `down` and zeroes the count (`:427-435`), the next probe reads `unknown`, then `failed` again (`:309-319`). A reconnect goes `down` → `unknown` → `failed` (`:184-189`). A stale-evidence answer is `unknown` indefinitely with `Healthy` false (`:270-274`).
- Scenarios:
  - A dead app on a box whose tunnel reconnects more often than N never fires.
  - A copy crash-looping faster than N (two passes, two fails; `internal/edge/prober.go:596-626`) never fires.
  - A copy stuck on `replicaStale` serves nothing and never fires.
- Fix: carry `not_running_since`, reset only when the copy becomes `running` (or the job starts). Fire when the state is `down`, `failed` or `unknown` and that age is at least N. `starting` stays exempt until the cap. A restart still passes: it is back to `running` inside N.
- Note for the plan: `record` replaces the whole sample (`:286`), so the timestamp must live on the job.
- Family: a timer that any transition resets.

**3. §4.1: "counted once, where the visitor connected, by final status" is not what the reqrec point does.**
- Evidence: an edge with no route row backhauls and returns before the observer defer (`internal/edge/edge.go:2658`, HA forward at `:2687`; defer at `:2925-2948`). The code comment says the sending edge "stays meterless by design" (`:2898-2901`). A delivered hop is counted on the home box, not at ingress.
- Scenario: the home box or hub is down or refusing, the sending edge answers 502/503 itself, and nothing counts it. Errors stays silent for the outage where every visitor through another edge gets a 5xx. Ruling 10's "final status at ingress" is not honoured on that path.
- Fix: say what is counted ("on the box that serves the route row; tunnel-delivered requests on the hub"). Either count sender-side failed hops by host and attribute them at the console, or list it as a known miss and bar slice 3's Down from relying on these counters.
- Smaller miss: far asset-cache hits are uncounted (`internal/edge/assetcatch.go:1210-1221`), which shrinks the denominator.
- No double count found for replica re-sends, tunnels, websockets (101, not a 5xx) or held streams.
- Family: counting point is not the ingress.

**4. §4.3/§9: fleet boxes' windows need reads the budget says do not exist.**
- Evidence: the heartbeat pass reads only `status/boxes/` (`internal/console/alertsignals.go:424-445`). A fleet's `fleets/<name>/status/boxes/` is listed and read only while its account has a mail-switched app, or for the demo fleet (`:562-603`).
- Scenario: either the trust rule in §4.3 is dead text and directly served fleet routes are never counted, or every fleet costs a new LIST plus a GET per box each heartbeat pass. "New requests: none" is false in the second case.
- Fix: choose one. Slice 1 counts root boxes only (delete the fleet half of the trust paragraph), or state the added per-fleet requests in §9.
- The ownership check itself is sufficient if kept: it is applied before any row is written, by the fleet's registry owner.
- Family: request budget honesty.

**5. §4.3 step 2: partial sums are routine, so a crossing can be invented against the true share.**
- Evidence: boxes write heartbeats at their own 5-minute phase. On most passes one box's newest window is in and another's is not.
- Scenario: an app served from two boxes. Box A reports 60 requests with 5 failed; box B's 300 clean requests land a pass later. The crossing is recorded at 8% when the truth is 1.4%, and it is never deleted. This is #497 family A arriving by timing, not by a fault.
- Fix: judge an interval only once it is at least 10 minutes old. A window stays in the heartbeat for 15 minutes, so every live box has reported by then. This adds to the stated latency.
- Family: late window diluting the sum.

**6. §4.3/§5: re-judging two hours with `observed_at = now` fires on old news.**
- Scenario: an operator lowers a threshold or switches the rule on. The next ingest judges every interval of the last 2 hours and inserts crossings stamped now. An alert fires for an hour about errors that ended up to 2 hours ago. This contradicts "a threshold that changes does not reopen anything by itself".
- Fix: the signal reads `interval_end` within the last hour, not `observed_at`; or judge only intervals that include a window first written this pass.
- Family: invented crossing.

**7. §4.3/§7: `alert_app_crossings` has no scope, but the two scopes have different thresholds.**
- Scenario: fleet threshold 5%, owner's 2%. One row per (rule, account, app, interval) cannot be a crossing at both.
- Fix: add `scope` to the key now, since slice 1 creates the table. Or store the interval's `requests` and `s5xx` and compare per scope when signalling, which also removes finding 6.
- Family: one record serving two audiences.

**8. Engine changes the addendum does not name (§3, §4.3, §7).**
- Off rules still open incidents. Only the emit is skipped (`internal/console/alertengine_pass.go:333-351`), and no `alert_rules` row means enabled. A default-off rule and a per-app off must be applied when signals are made, or every tenant's 500s appear as open incidents on `/fleet/alerts`. Say what happens to an open member when its app is switched off.
- A copy reading `unknown` or `starting` must be put in the rule's unknown set. Otherwise `withGone` marks it gone (`internal/console/alertsignals.go:333-355`) and the incident closes "no further reports" at every hub restart, then re-fires and trips the flap hold.
- Both rules must join `alertConsoleRules` (`:873-876`), or the every-pass box listing marks their members gone.
- The addendum does name the new close reason; the step sets gone only from a Gone signal today (`internal/console/alertengine.go:229-232`).
- The subject has no hub in it and the step keeps the last signal per key (`alertengine.go:97-112`). If two root boxes ever report the same copy (hub HA part 2 is approved but not in this code), the verdict depends on read order. State a merge rule: unhealthy only if no fresh hub reports it running.

## P3

- §3: after a hub restart a dead copy reads `starting` for up to 15 minutes (`replicaprober.go:161`, `:315-319`), so worst-case latency is about N + 25 minutes, not N + 10.
- §4.1: the counters must sit above the `ref == nil` and demo returns in `observeRecords` (`internal/edge/reqrecords.go:64-67`). Say whether demo apps are counted.
- §4.1: platform-made 503s (wake path, hub warm-up, admission) count as the app's 5xx. At a 1% threshold a roll can fire Errors fleet-wide. In slice 3 the refusals will also double as Too busy.
- §4.2: I did not measure today's heartbeat. It already carries per-route maps (`RouteVersions`, `RouteServing`, `Upstreams`, `ReplicaCopies`, `DBBytes`, `Layout`), so state the measured size of the largest hub next to the 65 KB.

## Brief questions without a finding

- **Slice 1 (Q6)** stands alone and gives an operator value once findings 1 and 2 are fixed.
- **§6 no-traffic** is coherent.
- **§5 ranges** are coherent apart from findings 6 and 7.
