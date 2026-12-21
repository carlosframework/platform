# Give forwarded requests a chance to finish during a restart

Proposal for #2049, 20 December 2026. Slice 1 incorporates the parent’s first review.

**Start at the sender.** When the ordinary slots to a box fill (64 by
default), let up to 64 unsent GET or HEAD requests wait for a turn.
Admit them as slots return. This covers the period after
HTTPS returns even if the sender missed the start of the restart.

## Where the time went

The two directions between v0.63.1 and v0.65.0 showed the same failure.
These are differences between journal markers on the receiving box.
The first three rows add up to the gap in #2049.

| Interval in seconds | Upgrade | Rollback |
| --- | ---: | ---: |
| Old edge logs shutdown to old unit stopped | 10.254 | 11.765 |
| Old unit stopped to new unit started | 0.028 | 0.027 |
| New unit started to HTTPS serve line | 0.444 | 0.453 |
| **Shutdown to HTTPS** | **10.726** | **12.245** |
| HTTPS to activator armed | 2.763 | 2.693 |
| Armed to first logged successful wake | 0.758 | 0.911 |

Paths below are under `internal/` at 75ab88ee6. Both tags have these mechanisms.

1. **Before the clock starts.** Apply asks for the optional ingress drain
   before swapping files. Apply and automatic rollback both restart
   instance control before the edge (`host/systemapply.go`, `restartEdge`,
   lines 790–845 and 2195–2215). A hub can keep accepting during that earlier
   drain while it waits on older requests (`edge/ingressdrain.go`,
   `keepIngressOpen`). Systemd stops bound instances first by reverse
   ordering (`host/units/carlos-instance@.service`). The 41 and 35 observed
   unit stops took about 2.7 and 3.2 s, all before the shutdown line.
   Local apps can therefore lose service earlier than the table shows.
2. **Old edge.** On SIGTERM, `edge/shutdown.go` announces shutdown, runs
   the agent hook, closes tenant admission where configured and releases
   local dial holds. The old 13 s missing-socket wait already ends here
   (#1388, #1718). After logging, `edge/edge.go:6357–6373` shuts the local door
   if open (its own 5 s budget in `edge/door.go`). `closeAllHeld` signals
   edge-held event streams to close. The public 10 s budget starts next.
3. **Accepted work.** `edge/sigterm_drain.go` parks both accept loops,
   disables keep-alives and waits for accepted connections to reach a
   handler (new connections age out of this check at 5 s). HTTP shutdown
   waits for active handlers with the remaining time. Hijacked sockets
   are excluded. A slow response or an outbound forward still waiting
   for a connection can use the balance. The sender hold watches request
   cancellation, with no local dial shutdown signal. Holds on other
   senders run outside this drain.
4. **Exit.** After HTTP drains or times out, the agent joins background
   work, shuts down the activator and settles children, proofs and leases
   (`host/agent.go:1260–1264,1486–1520`, `host/claimfilesseed_shutdown.go`,
   `activator/activator.go:6576ff`). The 90 s agent budget starts in the
   shutdown hook. Systemd has a 120 s stop limit. Neither is a fixed sleep.
   The first row fits a full HTTP drain plus other work. No marker says
   when the wait ended, what was outstanding, or how much time went to
   the door, shutdown duties, process exit or systemd cleanup.
5. **Restart.** A hub outside a group stores its public listeners with
   systemd (`host/units/carlos-edge.service`, `edge/listeners.go`).
   A restart preserves them. TCP can queue in the kernel while no process
   accepts or completes TLS. The replacement takes the descriptors and
   logs just before `ServeTLS` (`edge/edge.go:6302–6345`). This is a
   processing gap estimate. Already accepted work may still finish.
6. **Starting apps.** On this path the activator starts in parallel with
   listener setup. Configuration, the control sweep, layout recovery and
   `Start` precede opening the startup latch (`host/agent.go:848–939`,
   `host/layoutleg.go:414–440,482–555`). The sweep checks units and jobs
   (`instancectl/server.go:1602ff`). Each run reported one leftover command
   unit. The sweep start was unlogged. From new edge unit start to the
   sweep result took at most 3.196 and 3.139 s. The #1981 start
   marks prevent ordinary relaunches when armed. There is no evidence for
   the old mass relaunch here. Eligible local requests can wait up to
   30 s in `awaitStartup`, then wait again for the app to wake
   (`activator/activator.go:1862,1904,2309,6909`). Some wakes took over
   10 s. A closed tenant gate can instead refuse before a wake.

## Why another box returns 503

`backhaulRouteTo` → `backhaulAttempt` → `hopTo` takes the sender's slot
**before** signing and dialling. The slot lasts through proxy return,
including response copying. A 101 transfers to the stream pool. Upgrade
handshakes, far fills and other users of the request pool still compete
(`edge/edge.go:5543–5674`, `edge/assetcatch.go:1384`, #1535).

Dial and TLS each have a 5 s timeout. After a failed acquisition with
no body bytes read and no eligible alternative, `edge/backhaul_hold.go`
can retry in the same attempt after 250 ms, 500 ms, then every second,
with a 20 s budget from first failure. Its extra limits are 64 per
request host and 1,024 per edge. A hold ends at connection acquisition
or terminal return. The log counts entries over an episode. It gives
neither occupancy nor successes. The slot stays charged through startup,
wake and response wait. The 30 s response-header timeout starts after
writing the request. There is no whole-response timeout.

The observed increments were 105 and 93 ordinary refusals, counted
across sender process lifetimes. At capacity, `backhaulAdmit` returns
503 `backhaul-busy` with `Retry-After: 2` before dial. Neither stream
nor enforced fair-share refusals explain the increments (#2043).

One sender first logged saturation about 1.06 and 0.77 s after HTTPS,
before the activator armed. Another did so at +5.32 and +7.01 s, during
overlapping wakes. The latter sender had itself restarted on rollback.
Cross-box clocks are approximate. Connection holds and slow starts are
consistent with a backlog. We cannot apportion the slots, name the first
successful hop, or attribute every box-wide increment to one destination.
After 5 s, `proxyCause` can record a downstream cancellation as abandoned
(`edge/answered.go`, `edge/edge.go:990–1002`). Usage flushes every five
minutes (`host/usage_loop.go:100–105`) and can miss a restart.

## Choices

* **Shorten the stop.** Instrument its phases and end demonstrably idle
  waits. Cutting the public deadline now risks interrupting useful work,
  including writes whose outcome the caller cannot know. It saves little
  if another phase dominates. Keep stop proofs and the grace period.
* **Delay accepting or advertising.** Holding the shared listeners until
  startup also stalls certificates, static traffic and fleet reconnects.
  Withdrawing ordinary names can replace waiting with immediate refusals
  for another home-map poll (normally 30 s, #1968). Keep fleet eligibility
  separate and preserve all sweep, admission and lease gates (#1788).
  Measure the existing bounded startup wait separately.
* **Queue before forwarding. Recommended.** This buys
  time by retaining clients. Moving only failed dials out of active
  slots misses the post-connect bursts. Waiting until `GotConn` to take
  a slot lets every waiter dial and complete TLS together.
  Raising 64 simply sends more work to the recovering box.

## First slice, on by default for #2049

1. At ordinary first-attempt admission, split trying for a slot from
   writing and counting the refusal. With no queue, use today's fast
   path. Only exhaustion of the request pool opens a first-in, first-out
   queue per destination box. A slow box can trigger it too. No restart
   detection, new wire signal or store read. Enforced share denial stays 429.
2. Only queue ordinary single-name GET and HEAD backhauls with the
   existing bodyless test (zero length and no transfer encoding). Skip
   ambiguous framing, Expect, trailers, upgrades, marked streams, door, tunnel,
   path hops, asset fills, regional forwards, retries and requests with
   an eligible alternative. Other traffic keeps its existing admission.
   Decide before constructing the outbound copy. Never read, close,
   buffer or send a body to wait. Streamed uploads, login buffering and
   bounded early-answer cleanup stay unchanged.
3. Up to 64 waiters per box and 128 total per sender. Limit queued
   request target and headers together to 16 KiB and 100 fields per
   request, measured before stripping. Larger requests skip waiting.
   That bounds counted text at 2 MiB. Budget separately for retained
   handlers, parsed fields, TLS, sockets and HTTP/2 buffers. Add only a
   ticket per handler. Delete empty queues and stop timers.
4. Every returned slot can admit the next eligible waiter immediately.
   Fill every free slot in order. A timer would throttle a healthy box
   after a brief burst. Check the active client share on every grant.
   In observe or off mode one client can occupy all 64 waiting places.
   Respect #2043's mode. In enforce mode use the same client key and
   limit a client to 16 waiting places per destination. Excess gets 429.
5. The queue expires 8 s after the first enqueue. This covers roughly
   2 s to arming after the early hits and several seconds for a wake.
   After expiry refuse immediately while the pool stays at least half
   full. Full and expired waits get today's busy answer and count once.
   Never count enqueue as refusal or mark a box suspect for saturation.
   Set `CARLOS_BACKHAUL_QUEUE=off` on a sender to restore immediate
   refusal. Unset means on. Apply at edge startup like the active limits.
6. Serialize enqueue, head selection, withdrawal and grant. The ticket
   holds no active slot or share. Pass a grant once to `hopTo` instead
   of acquiring twice. Keep its release and 101 transfer. Unlink on
   cancellation or sender drain. Recheck time, cancellation and shutdown
   before dispatch. On any failed check release the grant exactly once.
   Send no answer to a gone client. On shutdown use the existing closed
   admission answer for unsent work. Leave active work to normal drain.
7. Recheck the original routing decision from current local state,
   including owner, class, target, box, address, admission and holder.
   Fail closed on change or missing key. Sign only on dispatch. Preserve
   one-hop and two-attempt limits (`edge/replay.go`). No ticket on a
   follow. A queue timeout cannot trigger fallback.
8. For queued reads, cap acquisition at 20 s from enqueue or the earlier
   caller deadline. Include queue time, dial, TLS and every hold retry.
   Carry the same cutoff on any follow. Stop the acquisition timer on
   connection. Preserve caller cancellation, header and streaming rules.
   Keep the pooled transport and existing hold rules, including Go's
   handling of stale pooled connections for idempotent reads. The queue
   never retries a request. No new replay on possible delivery, timeout,
   EOF, reset or ordinary 503. Keep the existing rules for pre-delivery
   alternatives and platform refusals (`edge/backhaul_holder.go`).

On both restarts eligible overflow could have waited through part of
recovery. We cannot estimate how many would have finished. Admitted reads
still occupy slots and can reconnect together. Updated senders queue
against either receiver version. Older or rolled-back senders refuse
as today. A sender crash loses its waiters. No queue survives a restart.

### What operators can tell

Accumulate episodes per destination. At the next episode after a minute,
log the destination label, episode count, peak waiting, longest wait,
grants, refusals by reason and cancellations. Count refusals during
cooldown as full. Flush the last interval on shutdown. No per-box timer.
Omit addresses, request names, paths, credentials and client identifiers.
Keep `backhaul_shed` counting actual saturation refusals. Log HTTP drain
duration, timeout and remaining tracked requests, then the background
join and activator shutdown times. Preserve shutdown order and deadlines.

### Later slices, each justified by the measurements

* Consider requests with an eligible alternative separately. Keep their existing behaviour in slice 1.
* Park eligible reads between failed attempts to connect. Retake a slot before each paced dial under the same cutoff.
* Show per-phase sender counts and receiver startup waits in heartbeats, the operator API and `carlos system status`.
* Report wake durations, drain phases and work left at cutoff alongside sender timings.
* End any measured redundant drain wait only with proof that no useful work is cut.
* If startup dominates, pace wake admission per app behind the existing startup latch.

## One-machine acceptance test for implementation

Run the count comparison on Linux with `CARLOS_RESTART_TEST=1 go test
./internal/edge -run '^TestRestartForwardsProcesses$' -count=1 -v`.
For a two-binary run follow the commands in `restart_forwards_linux_test.go`.

Build baseline and candidate binaries. Use isolated directories, local
keys, a directory store, TLS on IPv4 loopback and separate sender, receiver
and app processes. A parent keeps listener descriptors across SIGTERM,
exit and replacement. Exercise the real drain, startup latch and wakes.
Run natural restarts and separately force the table's timing with a slow
in-flight response and a delayed control reply. Record the actual gaps.

* Use two senders, 192 independent clients, an unrelated healthy box,
  warm and sleeping apps, and a slow wake. Replay the same schedule
  across stop, listen, startup and recovery. Upgrade the receiver and roll it
  back with old, new and mixed senders. Repeat with a sender restarted
  during recovery. Verify signed arrivals at the receiver and match
  synthetic IDs at the app. Measure time to connection, headers and
  release, and first successful forward per sender.
* For a reproducible count, hold the first 64 reads per sender before
  headers at listen. Send 32 more eligible reads each, then release
  the first wave after 3 s. With no client retries, require **64 busy
  refusals with old senders, 32 with one upgraded, zero with both**.
  Require all 192 reads to succeed with both senders upgraded.
* Compare a short burst at a healthy destination with the queue off and on.
  Require at least baseline throughput and no more refusals.
* Also run sustained overload, absent receiver, disconnects, deadline
  races, route changes, stalled uploads, POSTs, upgrades and a response
  lost after an app write. Check one delivery, acknowledged writes intact,
  no leaks, bounds on memory, descriptors, delay, slots and release rate,
  and prompt drain. Verify healthy traffic continues. Report per process
  and direction the offered, successful, busy, other 5xx, 429, cancelled
  and timed-out counts and latency percentiles through three quiet minutes.
  Require fewer total failures on both loaded restarts without a later burst.

Visitor copy stays unchanged. Leave the setting, README and journal
wording in a draft for Paul's copy review. No new browser page (#1718).
The root census and independent review precede Paul's merge decision.
