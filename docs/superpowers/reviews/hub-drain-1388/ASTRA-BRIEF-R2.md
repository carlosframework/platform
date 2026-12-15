# Review brief: branch hub-drain-1388, round 2 of 3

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

## What the change does now

1. `ServeHTTP` puts a shutdown signal (`holdsDone`) on each request's
   context. It closes at the END of `beginShutdown`, after the
   `shutdownStarted` hooks (the tunnel drain) and the tenant admission
   close. `retryLocalDial`, `dialGenUntil` and `waitServingGen` end their
   hold when it closes, and an attempt that is still connecting when it
   closes is cut (`attemptUntilStop`; an attempt begun after the close
   runs whole, so a live socket still serves).
2. `defaultProxyError` on `errShutdownHold`: only with proof of
   non-delivery (`appNotReachedError`, from `appDelivery` on the
   generation path) is the request refused for the hub (`RefuseBeforeApp`)
   or answered with the closed-admission 503 (Retry-After 10, no-store).
   Without proof it is today's 502, sooner. Both answers go through
   `answerWithoutBody`.
3. `fleetWarmPerHost` 64 -> 256 (per-hub cap 1024 unchanged).

## Round 2

Earlier round: `ASTRA-FINDINGS-R1.md` (3 P1, 5 P2, 1 P3). Dispositions:

- R1-1 (P1, replay): fixed by item 2 above; `TestRestartDelivery` (drain)
  still requires a 502 and no peer attempt.
- R1-2 (P1, launch during drain): CUT. The activator start gate is
  removed from this change (no `CloseStartsForShutdown`). On a hub, change
  #1981 (branch hub-restart-1981) leaves a start requested during the
  drain without effect: the new edge's start clears the control service's
  start marks, so the queued start is skipped by its condition. Do not
  re-raise unless this branch still starts something new during the drain.
- R1-3 (P1, sleep): fixed; `holdWaiting` seam (request context), no
  sleep; `make code-health` passes.
- R1-4 and R1-8 (P2): gone with the cut.
- R1-5 (P2, ordering): fixed by item 1 (`holdsDone` closes last).
- R1-6 (P2, blocked dial): fixed by `attemptUntilStop`;
  `TestBlockedDialEndsWhenShutdownBegins`.
- R1-7 (P2, unread body): fixed, `answerWithoutBody`.
- R1-9 (P3): spec figure updated; the 256 witness is a follow-up.

First give one line per R1 P1 and P2: resolved, partly, or not. Carry
anything unresolved forward, then add new findings. The verdict covers
everything outstanding.

## What to check

1. The proof rule: can any path reach `defaultProxyError` with
   `errShutdownHold` wrapped in `appNotReachedError` when bytes of the
   request did reach an app? Can a proven non-delivery reach it unwrapped?
2. `holdsDone` ordering and its lazy creation under `handoffMu`: any
   race with `beginShutdown`, any request that misses the signal.
3. `attemptUntilStop`: goroutine lifetime per attempt, a success racing
   the stop, an unrelated error turned into a shutdown answer.
4. Tests: `internal/edge/shutdownhold_test.go`. Census: the card is
   `docs/superpowers/notes/census-proposal-hub-drain-1388.md`
   (`Edge.ServeHTTP` and the `internal/edge` envelope).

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
