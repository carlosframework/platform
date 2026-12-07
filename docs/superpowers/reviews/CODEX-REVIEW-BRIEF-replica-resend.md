# Review brief: branch replica-resend (#1777), round 1 of 3

Repo carlos/platform, branch `replica-resend`, commit 4649e54b73741e124dd26c85fd6e0c48d2eb5dde.
Under review: the diff `main..replica-resend` (`git diff $(git merge-base origin/main HEAD)..HEAD`).
Authorities: `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`
§6.3 (as merged on main; this branch adds one paragraph to it).
Do not review against unmerged branches; if this work needs one, say so as a
P1 and stop.

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code.

## The change

The replica proxy (`internal/edge/replicaproxy.go`) gave a replayable GET 3 s
to return response headers, then cancelled it and sent it to the next copy.
The app finishes the abandoned request anyway (Rack has no cancellation), so
slow requests ran once per copy; production measured duplicates at exactly
3.0 s and 6.0 s. Now, when the 3 s timer fires, the edge pings the copy's
tunnel (`TunnelHub.pingReplica`, h2 PING, 2 s timeout). Ping answered: keep
waiting, no re-send. Ping failed or channel closed/missing: cancel and
re-send as before.

## Fixed: do not re-argue

- The choice of option (b) (re-send only on a failed liveness check) over a
  per-app setting, a re-send budget, or upstream cancellation was agreed with
  the requester (carlos-infrastructure) on 2026-12-07 and is recorded on
  amadan discussion #1777. Losing latency hedging for slow-but-alive copies is
  intended.

## What to check

1. Races in the timer callback: headers arriving during the ping, `stopTimer`
   vs the callback, the ping outliving the attempt, a cancel after headers
   returned (must never turn a response into a 502;
   `TestReplicaHeadersWinTimerRace`).
2. `pingReplica` pings the channel's *current* connection
   (`probeConnection`). Is there a case where the attempt runs on an old
   connection that is dead while the current one answers, so a dead attempt
   is never re-sent? (A re-register closes the old raw conn; check that this
   fails the in-flight stream.)
3. Goroutine/timer leaks: one ping per slow attempt, bounded by 2 s and the
   attempt context.
4. Load: many slow requests at once each ping the same tunnel. Any harm to
   the h2 connection or to `pingLoop` (`tunnel.go`)?
5. Tests: `replica_retry_test.go` "slow live copy is not re-sent" and
   "black-holed copy is re-sent" (fixture `replicaProxyFixtureWrap`,
   `replicaBlackHole`). Do they test what they claim, and are they flaky
   under CI load (timing bounds)?
6. **Census.** `internal/edge` is in the root binary's scope; the card is
   `docs/superpowers/notes/census-proposal-replica-resend.md` (envelope
   re-pinned, no unit changes). Give a verdict on the envelope: reject if the
   change lets root open, run, query or follow anything it did not before from
   a path or input a tenant, an app or a box agent can create, write or name;
   or weakens a check, refusal, validation, argument or environment root
   relies on; or the diff cannot settle either. Otherwise approve.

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
family). Then the census verdict for the `internal/edge` envelope
(APPROVE or REJECT, citing the lines read). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (`go test ./internal/edge -run
TestReplica` is fine).
