# Review R1: backhaul stream pool (#1535), commit 9ac6ad3e7

No P1. Targeted tests pass: `go test ./internal/edge/ -run Backhaul`, plus the Backhaul/alert tests in `internal/metrics`, `internal/host`, `internal/hostenv` and `internal/console`. Census skipped as instructed.

## P1

None.

## P2

**P2-1. The Upgrade header buys any request out of the request pool (brief item 1).**
- **Problem:** the pool is chosen from the request alone, with no method, body or response check. Any request sent with `Connection: Upgrade` and `Upgrade: x` takes a stream slot and keeps it for its whole response when the home answers 200.
- **Evidence:** `internal/edge/edge.go:4800-4803` (the predicate), `edge.go:5085-5086` (pool choice at admission), `edge.go:5030-5036` (slot held until `ServeHTTP` returns). The code comment at `edge.go:4797-4799` accepts this on the grounds that the stream pool is "just as capped". The home edge's own ruling says the opposite at `edge.go:2919-2926`: "the header is the client's to send, so it must not buy a slow request out of the busy count", and it releases only at the 101 hijack.
- **Failure scenario:** one address adds the two headers to ordinary large GETs. It holds 512 concurrent byte-carrying hops toward one home box before any share applies (busy starts at `limit/2`, `edge.go:4903`), then 64 more per extra address up to 1024. The honest request pool allows it 128, then 8. So the egress ruling's bound (`edge.go:4702-4706`, concurrent streams × bandwidth) is 1024 bulk transfers per sender per home box, not the 256 the README states for ordinary requests. The same trick lets SSE and long polls dodge the request pool, which the README says they hold (`README.md`, "Server-sent events and long polls are ordinary requests here").
- **Fix:** follow the home edge's precedent and classify on the 101. Either admit an upgrade request on a request slot and swap to a stream slot in `ModifyResponse` when `resp.StatusCode == 101` (503 if the stream pool is full); or keep the stream slot at admission and swap to a request slot on any non-101 final answer. Add a test: upgrade headers plus a 200 body must end up counted in the request pool.
- **Fault family:** client-controlled classification.

**P2-2. Default of 1024 streams is only justified once P2-1 is fixed (brief item 3).**
- **Problem:** as real idle sockets, 1024 per sender is acceptable on memory. As 1024 possible bulk transfers it is 16 times the 2026-08-24 ruling's 64.
- **Evidence:** `edge.go:4745` (`defaultBackhaulMaxStreams = 1024`), `edge.go:4712-4714` (bound is the sum of both pools over every sibling). The home edge has no cap of its own on direct client upgrades (`internal/edge/planthrottle.go:85-92` only refuses throttled accounts), so hop sockets add no exposure that direct sockets do not already have.
- **Memory estimate (not measured):** roughly 100 KB per upgraded hop on each box, from the proxy's two 32 KB copy buffers, bufio, three goroutine stacks and TLS state. That is about 100 MB per sender on the home box at a full pool, or about 400 MB with four siblings, and the same per home box on the sender.
- **Fix:** keep 1024 if P2-1 lands. If P2-1 is deferred, ship 256 streams so the worst case stays near the request default, and record the per-socket cost in the `backhaulMaxStreams` doc.
- **Fault family:** default sized on an assumption the code does not enforce.

**P2-3. A lowered stream cap silently loses the fair share.**
- **Problem:** the share is a constant 64 regardless of the configured cap.
- **Evidence:** `edge.go:4788` (`backhaulStreamClientShare = 64`), `edge.go:4840` (passed unscaled), `edge.go:4903-4904` (refuses only when held ≥ share while busy).
- **Failure scenario:** an operator sets `CARLOS_BACKHAUL_MAX_STREAMS=64` (the old cap). One client can then take all 64 slots, which is the incident shape again, for sockets. At 100, one client holds 64 of 100.
- **Fix:** use `min(backhaulStreamClientShare, max(1, limit/4))` or similar in `streamPool()`, with a test at a small cap. The README sentence "64 sockets once half used" needs the same qualifier.
- **Fault family:** constant not scaled with its knob.

## P3

- **Lost reading on a failed publish.** `backhaulShedWatch.read` advances `prev` (`internal/host/metrics_loop.go:669`) before `alertTick` knows whether the publish succeeded. When it fails, the state does not advance (`metrics_loop.go:617-621`) but the delta is gone. A one-minute burst that coincides with a store error never fires. Every other rule re-evaluates from a level reading.
- **Flapping.** The rule fires at more than 10 and clears on the first zero tick with no sustain (`internal/metrics/alert.go:486-497`). Bursts on alternate minutes notify on every cycle. Fair-share 429s count too (`edge.go:5100`), so one scraper being correctly limited raises "Visitors are already getting errors" (`internal/alerting/ruletext.go:103`). Consider counting only the two saturation kinds toward the rule, or holding the clear for a few quiet ticks.
- **Two upgrade predicates.** `isUpgradeRequest` (`edge.go:3138`, Connection token only) and `backhaulUpgrade` (`edge.go:4800`, token plus Upgrade header) now coexist. The retry path uses the first (`internal/edge/backhaul_holder.go:292`). It is safe today, since the mismatch lands in the request pool, but one should be defined in terms of the other.
- **Sample size.** Every sample on every box now carries `backhaul_sheds` with three zeros once the edge is ready, including single-box deployments (`internal/host/agent.go:4927-4934`). Returning nil while all three are zero would keep old chunks byte-identical.
- **Tests (brief item 6).** `TestBackhaulWebSocketsDoNotStarveRequests` (`internal/edge/backhaul_streams_test.go:448`) does prove the incident through the real handler. Missing: the P2-1 case, the share at a small cap, and a share test through `backhaulAdmit` with real client addresses (the current share tests call `backhaulAcquireStream` with a literal key, `backhaul_streams_test.go:557`).

## Checked and clean

- **Classification otherwise (item 1).** The predicate matches `ReverseProxy`'s `upgradeType` and the transport's HTTP/1.1 forcing. `backhaulProxy` uses `Rewrite` (`edge.go:5238`), so the proxy reads the same headers admission did. HTTP/2 clients cannot send `Connection`. Door and tunnel callers stay unkeyed as before (`edge.go:4813`). Far asset fills are pinned to the request pool (`internal/edge/assetcatch.go:1296`).
- **Accounting (item 2).** Count-first with rollback on both refusals, a once-guarded release, and observe mode re-acquiring unconditionally (`edge.go:4886-4928`). Each refusal is counted once, in `backhaulAdmitPool` only (`edge.go:5097-5113`), and observe mode is not counted.
- **Metric seam (item 4).** Atomics only, no store reads or new polling. The watch lives on the metrics loop goroutine alone (`metrics_loop.go:1048`, `1097`). A counter reset counts from zero (`internal/metrics/backhaul.go:28-30`). A nil reading holds the state. The new JSON field is `omitempty` and nothing in the read path uses `DisallowUnknownFields`. The box sink does not page for it (`internal/host/disktrend.go:103-105`).
- **Console (item 5).** Level, order, copy, page copy and valued entries are all present. The console reads box rules generically (`internal/console/alertsignals.go:400-408`), so an older console shows it as a warning with a bare title.

**Verdict: READY AFTER FIXES**
