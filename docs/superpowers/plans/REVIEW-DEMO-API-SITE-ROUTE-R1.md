# Review, round 1: demo API site route plan (commit 4a27835c)

Reviewer: Opus subagent. No live boxes checked, so two facts are unknown: whether
any group-launched box takes public traffic today, and whether any deployment
sets `CARLOS_RATE_LIMIT=enforce`.

## P1

None.

## P2

### 1. The alias silently drops the edge rate limit (plan:60, :86; Task 2)

The bypass list never names `rateAdmit`, and the requirement is "body and rate
limits unchanged". The plan cites `edge.go:2638` without saying it is the rate
limit. The console row is `Kind` instance, so today it is judged at
`internal/edge/ratelimit.go:127-146`; defaults ClientShare 16, Rate 300, Burst
1000 (`internal/ratelimit/settings.go:48`). The hook returns at about
`edge.go:2009`, before that check, and the console-host arm returns there too.

Failure: with `CARLOS_RATE_LIMIT=enforce`, unlimited `POST /api/demo/apps` with a
bogus bearer each reach `LookupDemoToken` (`internal/console/apidemo.go:328-345`)
with no console budget in front; the anonymous path does a database check per
request after the create budget is spent (`:367-374`). In observe mode (default,
`ratelimit.go:68`) the observation is lost.

Fix: on local console delivery, including a verified hop, call
`e.rateAdmit(w, r, consoleUpstream)` before the proxy and honour its release. It
keys on the route host and `clientIP(r)`, which uses the hop chain
(`analytics.go:100`), so buckets match today's. Add an enforce-mode case to
`TestDemoAPIAliasIsolation` on both hosts. Name the limiter in plan:86 as retained.

Family: edge admission boundary, "rate limits unchanged".

### 2. Hand-installed drop-ins do not reach group-launched or replaced ingresses (plan:56, Switch-on 2)

The plan requires "every public site ingress" but its only delivery is a
hand-written file. Group boxes get a fixed drop-in set at boot
(`infra/modules/region-host/group-init.sh.tftpl:87`, `:296`); `host.env` comes from
`system host-env write --group` (`:332`), limited to the `hostenv` allowlist. The
plan keeps these settings out of `hostenv.Optional`, calling the exclusion
"explicit", which overstates it: `hostenv.go:53` allows an endpoint override
because only operators can write the parameter paths.

Failure: a group or replaced box takes site traffic with the alias off, so
`/api/demo/*` falls through to the static site: a non-retryable 404, intermittent
per ingress, invisible to page checks.

Fix, pick one: add the two names to `hostenv.Optional`; or add the drop-in through
provisioning; or a Switch-on stop with a per-ingress check.

Family: every public ingress carries the alias.

### 3. Switch-on and Rollback use bare edge restarts while claiming to ride the roll (plan:144, :149)

Step 2 rolls binaries, installs the edge drop-in, then restarts again: about 11 s of
refused connections per box (project history, 2026-11-01). Bad settings fail startup
(plan:54) and with `Restart=always` a typo takes every tenant on that box down.

Fix: install the edge drop-in just before the roll (the old binary ignores it, the
roll's restart picks it up); install the console setting just before the console's
roll restart; add a stop-at-first-box check; mark Rollback's edge restart as
announced downtime. This reverses plan:58's order, which is safe if Switch-on first
confirms the site host is already claimed by the intended account: the hook never
consults claims, and with the edge on first the console keeps returning console-origin
links. The plan's order has the opposite gap: the console hands out site `statusUrl`s
before the edges serve them.

Family: operator activation must not cause tenant downtime.

### 4. The Plan 4 amendment misses the contract line that matters most (plan:94)

Task 1 edits Plan 4 lines 81, 84, 123. Plan 4 line 83 still says "Explain one exact
console hostname to allow". `verifyStartOrigin` (Plan 4:188) checks only the page and
starter, so a site with the alias off passes.

Fix: add line 83 and its `blocked host` transcript fixture (Plan 4 Task 2 Step 2) to
the amendment. Add a non-mutating check to `verifyStartOrigin`: a well-formed unknown
`GET /api/demo/jobs/<id>` must return the console's JSON 404 with no-store.

Family: one host for the agent journey.

### 5. The real-budget cross-box witness cannot be written as split (plan:124, :126-127)

`NewDemoAPITestIngress` is visible only to `edge_test`; TLS and port seams are private
to edge (`backhaul_e2e_test.go:578`). Console-package tests have the private fixtures
(`apidemo_test.go:26-45`) but cannot reach those seams. In `edge_test`,
`SpendDemoCreate` (`apidemo.go:383`) sits behind `demoPublishReady` (`:378`, `:704`),
which needs a connected worker; without one, create returns 503 and spends nothing.
The helper returns one client, so distinct real IPs have no path either.

Fix, say which: connect a real worker over `/api/box/demo-builds` and let the helper
accept a source address; or witness cross-box attribution through the real status
limiter (no peer needed, `apidemo.go:517-523`) and prove in the console package that
create and status share `clientIP`.

Family: production-wired witness for client attribution.

## P3 (follow-up list; no round)

- `withForwardKey` runs at `edge.go:2034`, after the hook. The hook must call it as
  `replicaconsole.go:38` does, or every local delivery is unsigned and gets 503.
- `hostPlatform` also closes `apiplacements.go:478` to operators, plus
  `domaincatchall.go:60`, `domainbuy.go:97` and the plan cap at `plancaps.go:246`.
  Harmless for a static site; plan:58 does not list them.
- `carlos-edge.service:15` should be `:18`. The `Environment=` survival claim matters
  only for `console.service`, because `carlos-edge` is not a stamped route.
- Cuts: `StartConfig.demoAPIOrigin` must equal `siteOrigin`, so it carries no
  information; the 1xx and trailer machinery guards against console behaviour these
  handlers do not have.
- The hook skips `observeRecords` and `emitEdgeError`, so abuse and 5xx on these paths
  leave no edge record. A loss worth stating, not a leak.
- Plan 4:85 verifies a saved row at the permanent URL, which conflicts with Switch-on
  3's site-only egress allowlist.
- Flagship Switch-on 5 does not state an edge/console order.

## Checked and true

IP chain (same-box and hop; forged hops stripped at `homemap.go:1412-1414`; proof gate
breaks no legitimate path). Dispatch (earlier branches are host-specific; `:80` never
reaches `ServeHTTP`). Destination (`internal/host/edgesfile.go:620-640`, `ExactHome`,
`hopTo` hooks at `edge.go:4196`, `proofnamed.go:141`). Authority (static ship goes
through channels, so deploys keep working; hook reads only process environment).
Delivery (`appconfig/dropin.go:41-47`, `guardexec.go:106`). Tokens (no path to logs).
Generality. Agent contract (only `statusUrl` and `claimUrl` carry the console origin,
`apidemo.go:455`, `:459`). Census (`Makefile:49-53`, `AGENTS.md:296-322`).

## Verdict

**READY AFTER FIXES.** No P1s. P2s 1 to 5 are fixed without another round. The census
and the review of newly changed security behaviour (P2 1) still check the fixes.
