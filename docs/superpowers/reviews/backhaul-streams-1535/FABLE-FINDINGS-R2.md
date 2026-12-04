# Review R2: backhaul stream pool (#1535), commit fb535ebb5

No P1. One new P2, in the 101 swap. Targeted tests pass in `internal/edge` (`Backhaul|AssetFar|Handover`), `internal/metrics`, `internal/host`, `internal/hostenv` and `internal/console`. I did not run `-race`. Census skipped as instructed.

## Round 1 findings

| Finding | Status | Evidence |
|---|---|---|
| Astra P1-1, home-box memory defaults | Partly | Now 512 streams and 128 requests (`internal/edge/edge.go:4758`, `4726`), not the 128 and 64 asked for. No aggregate receiving-side budget, and the cost is estimated, not measured (`edge.go:4743`). The parity argument holds: the home edge does not cap direct upgrades. Residue is P3-1 and P3-2, not a blocker. |
| Astra P1-2, alert lost on failed publish | Resolved | The watch commits only when `alertTick` returns nil (`internal/host/metrics_loop.go:671-681`), and `alertTick` returns only the publish error (`metrics_loop.go:630`). Pinned by `TestBackhaulShedFiresAfterAFailedPublish` (`internal/host/metrics_backhaul_test.go:203`). |
| Astra P2-3, contention test | Resolved | 24 contenders on 8 slots behind a barrier, checking holders, shares, zero counts and refusal counts (`internal/edge/backhaul_streams_test.go:331`). |
| Fable P2-1, client-controlled classification | Resolved | Every hop is admitted on a request slot and swaps at the 101 (`edge.go:5084-5098`). Pinned by `TestBackhaulUpgradeRequestAnswered200StaysInRequestPool` (`backhaul_streams_test.go:674`). |
| Fable P2-2, 1024 default | Resolved | 512, with the per-socket cost in the doc (`edge.go:4743-4751`). |
| Fable P2-3, unscaled share | Resolved | `backhaulShare` caps the share at a quarter of the limit (`edge.go:4807`). Tested at a small cap (`backhaul_streams_test.go:220`, `718`). |

## P1

None.

## P2

**P2-1. A full stream pool no longer refuses without dialling, so socket retries spend request slots.**
- **Problem:** the stream refusal now happens only after the home has answered 101. Every over-cap socket attempt holds a request slot for the whole handshake and opens a fresh TLS connection across the region. It also reaches the app, which accepts the socket and is then cut off.
- **Evidence:**
  - Admission is request-pool only (`edge.go:5045`), and the stream pool is first consulted inside `ModifyResponse` (`edge.go:5085-5089`).
  - The test requires the dial: "it must be refused at the 101, not at admission" (`backhaul_streams_test.go:648-650`).
  - The containment ruling still says a hop at the limit is answered "rather than dialling" (`edge.go:4692`).
  - The handshake wait is bounded only by `backhaulHeaderTimeout`, 30 s (`edge.go:4994`).
- **Failure scenario:** 512 sockets are open toward one home box and several hundred more clients reconnect on backoff. Each attempt holds a request slot until the app answers the handshake. If the app is slowed by that churn to about a second per handshake, around 128 attempts a second fill the request pool and ordinary requests get 503. That is the incident's shape again, driven by sockets. Short of that, a sleeping instance is woken by sockets that are refused straight away.
- **Fix:** keep the slot swap at the 101, and add an advisory check at admission. If the request is upgrade-shaped and the box's stream counter is already at the cap, answer `backhaul-streams-busy` with no dial and count it as a stream shed. The header only gets a client refused earlier, so Fable P2-1 stays closed. Re-pin the test: no dial when the pool is already full, with the 101 refusal kept for the race.
- **Fault family:** refusal placed after the cost it bounds.

## P3

- **P3-1. Unbounded catch-up in the shed watch.** The comment says a held-back count "may count two minutes" (`metrics_loop.go:669-670`). A store outage of any length fails every tick that has an event, so `prev` never advances. A trickle of 11 refusals over hours then fires "more than 10 in a minute" on recovery. Either cap the carry to the pending firing transition or correct the comment.
- **P3-2. Sender-side sum missing from the doc.** The `backhaulMaxStreams` doc sums the cost over siblings for the home box (`edge.go:4749-4751`). It does not say the sender pays about 50 MB per destination box, so its worst case scales with the number of home boxes.
- **P3-3. No reason given for 128.** The doc says the request pool "holds no open sockets, and its default is 128" (`edge.go:4700`). With sockets gone, 64 already has more headroom than before. The doubling of the 2026-08-24 bulk-transfer bound needs its reason stated (presumably SSE and long polls) or should go back to 64.
- **P3-4. Stale value while firing.** `RuleState.Value` keeps the first reading for as long as the rule fires (`internal/metrics/alert.go:498-500`), so a worsening shed shows the opening count.
- **P3-5. Two upgrade predicates remain.** The R1 P3 on `isUpgradeRequest` still stands and is now harmless, since classification is by response. The P2-1 fix should reuse it, not add a third.

## Checked and clean

- **101 swap.**
  - It acquires the stream slot before releasing the request slot, on the `ServeHTTP` goroutine, with one deferred release of whichever slot is held (`edge.go:5054-5055`, `5090-5092`).
  - A refusal returns before `onResponse` or the scrub runs, and the stdlib closes the backend connection.
  - A 101 that the proxy then rejects for a protocol mismatch releases its stream slot through the defer.
- **Holder and forward hooks.**
  - Stream errors are answered before `onError`, so the holder path sets no retry target and drops no holder (`internal/edge/backhaul_holder.go:298-317`).
  - On the forward path the result keeps status 0 with no holder, which the holder cache treats as no information (`internal/activator/hacache.go:516-521`).
  - Holder and handover retries fire only on a 503 at the transport, never on a 101.
- **Accounting.** Each refusal is counted once: request-pool refusals in `backhaulAdmit`, stream-pool refusals in `backhaulStreamAt101`. Door callers stay unkeyed (`backhaul_streams_test.go:755`).
- **Alert.**
  - It holds through two quiet minutes and clears on the third (`alert.go:491-503`).
  - A nil reading holds the state.
  - A restored fire clears because the loop reads the counters directly, not the sample's nil-when-zero copy (`metrics_loop.go:1107-1113`).
  - Fair-share 429s are excluded from the rule (`internal/metrics/backhaul.go:20`).
  - Quiet boxes' samples are unchanged (`internal/host/agent.go:4938-4944`).
- **Console.** Level, order, valued entry, value text and copy are all registered, and the console tests pass.

**Verdict: READY AFTER FIXES**
