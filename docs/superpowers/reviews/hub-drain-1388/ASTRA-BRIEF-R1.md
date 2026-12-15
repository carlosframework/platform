# Review brief: branch hub-drain-1388, round 1 of 3

Repo carlos/platform, branch `hub-drain-1388`, commit named in the
reviewer's prompt. Under review: the diff `origin/main..hub-drain-1388`
(one change commit, plus this brief).
Authorities: the code on main; discussions #1388 and #1718 describe the
hub restart traffic; AGENTS.md ("The census", "Stopping rules").

You are an independent reviewer. Read the diff, then the code it touches
and calls, and check every claim in the commit message against that code.

## What happened (evidence, fixed)

On a hub restart (carlos-edge.service restart on a hub with fleet
tunnels) the old edge's SIGTERM drain ran to its full 10 s bound
(`sigtermShutdown`, internal/edge/edge.go). Requests for a hub-local
instance whose unit had already been stopped (BindsTo=carlos-edge.service
stops every instance at the start of the restart) sat in the local dial
hold (`localDialHold`, 13 s, internal/edge/localhold.go), so the drain
waited for them and they ended in a bare 502 or a closed connection. The
old agent also started instances during the drain: on a box with no
group admission `TenantAdmissionClose` is nil and nothing closed starts.

## What the change does

1. `ServeHTTP` puts the edge's shutdown channel (`shutdownBegun`) on each
   request's context. `retryLocalDial`, `dialGenUntil` and
   `waitServingGen` end their hold when it closes, with
   `shutdownHoldError` (wraps `errShutdownHold` and the last dial error).
2. `defaultProxyError` answers that error with `RefuseBeforeApp` (a fleet
   tunnel stream is refused unprocessed, so the hub resends it) or else
   `AdmissionUnavailableResponse` (503, Retry-After 10, no-store, the
   existing closed-admission body), for every method.
3. `activator.Service.CloseStartsForShutdown` sets a flag that
   `tenantStartRefusal` checks first; the refusal wraps both
   `errShuttingDown` and `ErrTenantAdmission`. `edge.beginShutdown` calls
   it on `e.act`, and `Service.Shutdown` sets it too.
4. `fleetWarmPerHost` 64 -> 256 (per-hub cap 1024 unchanged).

## What to check

1. Can the shutdown signal end a hold for a request that would otherwise
   have been served by this process (an instance that comes back, a
   generation swap in progress, a request already past the dial)? Is any
   request answered 503 that today gets a 200?
2. Does any caller of the three hold functions treat the new error
   differently from the old one in a way that matters: delivery
   accounting (`appDelivery`, `refuseUnreachedApp`), replays, retries of
   a POST body, usage or metrics?
3. The start refusal: every start path that reaches `tenantStartRefusal`
   (HTTP wakes, `doWakeOnce` recycle, scheduled work, workers,
   ServeScheduled). Does any of them now spin, retry without bound, log a
   storm, or mark state wrongly when refused during shutdown? Does any
   path start an instance without passing `tenantStartRefusal`?
4. Exempt routes (platform units, `TenantExempt`) are refused too once
   the shutdown begins. Is any such start needed during the drain (the
   console, a platform unit the drain itself relies on)?
5. The HTTP answer: GET and POST to an asleep host after shutdown began
   must get the closed-admission 503 with Retry-After, as today's
   closed admission does; a browser POST must see the same page it gets
   today for a closed admission, not a different error.
6. 256 per host: memory and goroutine cost of 256 held requests per host
   within the 1024 per-hub cap; any other limit that assumed 64.
7. Census: the card is `docs/superpowers/notes/census-proposal-hub-drain-1388.md`.
   Give a verdict for each unit and each re-pinned envelope
   (`internal/activator`, `internal/edge`), per AGENTS.md "The census".
8. The tests: `internal/edge/shutdownhold_test.go`,
   `internal/edge/shutdownstarts_export_test.go` with
   `TestNoStartsOnceEdgeShutdownBegins`, and
   `internal/activator/shutdownstarts_test.go`. Do they fail without the
   change and pin the behaviour above?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` on the
changed packages is fine.
