# Edge-held event streams — review findings

Commit reviewed: `9ca0d9209a562a41c265406a0d6e6b4f83a8b6cf` (verified `HEAD`).
Round: **1 of 3**.
Document: `docs/superpowers/specs/2026-10-28-edge-held-streams-design.md`.

Read-only source review. No files changed, no subagents spawned, and no test suites run.

## P1 findings

### P1-1 — Reload does not detect an overlap generation switch

**Section:** §3.5, lines 189–193.

**Problem and evidence:** The design relies on a reload changing the host’s upstream to move held streams off a retiring generation. Generation-managed routes instead select the current generation dynamically. [edge.go:816](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:816) constructs `appSocketProxy`; [genproxy.go:255](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/genproxy.go:255) consults `ServingGen` per request. The switch installs the successor without changing the route or requiring an edge reload: [swap.go:662](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/swap.go:662). Its retirement notification closes idle connections only; active responses continue: [genproxy.go:175](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/genproxy.go:175).

**Failure scenario:** An overlap swap leaves a held leg connected to the old process. No reload or `Stopping` transition occurs for the awake host. The old process’s SIGTERM drain waits on that stream until its stop timeout, contradicting the stated guarantee.

**Concrete fix:** Track each leg’s generation and use the existing `OnGenRetired` notification to cancel legs belonging to the retiring generation before its drain. Reopen through current-generation selection. Define registration and rechecking so a leg cannot miss retirement while opening. Retain reload handling for route ownership changes.

**Fault family:** Generation retirement must shed held legs independently of route reloads.

### P1-2 — A dropped `Stopping` notification leaves the upstream open through the stop

**Section:** §3.5, lines 177–186; §3.7, lines 222–225.

**Problem and evidence:** `Stopping` notifications may be dropped, but the tick only checks streams **without** an upstream. It cannot repair a missed cancellation of an existing leg. Moreover, sending a notification does not establish that cancellation happens before SIGTERM. [activator.go:3003](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:3003) changes state and launches `stop`; [activator.go:4430](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:4430) gives the process a 20-second stop budget. The proposed tick is 25 seconds.

**Failure scenario:** A full notification channel drops `Stopping`. The app’s graceful shutdown waits for its SSE handler, while the edge keeps that handler connected. The tick ignores it because an upstream exists, so the process reaches its stop timeout. There is also an opening race: admission succeeds, stopping occurs, and the leg opens after the cancellation pass.

**Concrete fix:** Make leg cancellation a reliable lifecycle operation, with registration coordinated against stop and generation retirement. Keep lossy notifications for wake acceleration only. Define how an opening leg is cancelled and how cancellation precedes process drain without blocking under `a.mu`.

**Fault family:** Termination ordering and cancellation cannot depend on lossy notifications.

### P1-3 — Passing through a redirect can remove the opt-in and restore ordinary activity

**Section:** §3.3, steps 3 and 5, lines 120–135.

**Problem and evidence:** The design says a 303 is passed through and makes `EventSource` fail. Native `EventSource` uses Fetch, which follows redirects, including 303. The terminal status check occurs after Fetch processes the redirect. See [https://fetch.spec.whatwg.org/#http-redirect-fetch](https://fetch.spec.whatwg.org/#http-redirect-fetch) and [https://html.spec.whatwg.org/multipage/server-sent-events.html#the-eventsource-interface](https://html.spec.whatwg.org/multipage/server-sent-events.html#the-eventsource-interface).

The redirected request need not retain `carlos_hold=1`. An unmarked request reaches ordinary admission at [activator.go:5884](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:5884).

**Failure scenario:** `/live?carlos_hold=1` returns `303 Location: /login`. The browser requests `/login` without the marker, earns activity credit, and can wake the host if it has slept meanwhile. A redirect to an unmarked SSE endpoint can restore an indefinitely counted stream.

**Concrete fix:** Define redirect handling explicitly. A safe default is to convert upstream redirects into a terminal, non-redirect response without following them. If redirects must work, specify a bounded policy that preserves non-waking admission across every target.

**Fault family:** Activity exclusion must survive response-driven follow-up requests.

### P1-4 — The optional-interface fallback explicitly permits waking and counted streams

**Section:** §3.5, lines 170–172.

**Problem and evidence:** If the activator lacks the new optional interface, the design strips the marker and proxies normally. An activator can satisfy the existing edge interface while lacking the new interface; its route remains on the hibernating path. [edge.go:2069](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:2069) calls `ServeHTTP`, which reaches `begin` at [activator.go:5884](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:5884). That path wakes absent entries and increments `inflight`.

**Failure scenario:** A marked request served through an activator without holding support wakes a sleeping instance or keeps an awake instance counted for the stream’s lifetime.

**Concrete fix:** Refuse eligible marked requests without calling the activator when holding support is unavailable. Specify the refusal response. Do not use ordinary proxying as a compatibility fallback.

**Fault family:** Unsupported capability must preserve G1/G2 through refusal.

## P2 findings

### P2-1 — The stated insertion point does not exist in the current request pipeline

**Section:** §3.8, lines 229–235.

**Problem and evidence:** The design places handling after rate admission but before the asset cache. The actual order includes:

- Upgrade dispatch to the activator at [edge.go:1963](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:1963).
- Local asset handling at [edge.go:1980](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:1980).
- Shared-cache lookup at `edge.go:2038`.
- Ordinary rate admission at `edge.go:2052`.

Asset fills independently call the activator at [assetcatch.go:586](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/assetcatch.go:586). The §3.1 predicate also does not exclude an upgrade request carrying the marker and SSE `Accept` header.

**Failure scenario:** A builder inserts the handler beside the ordinary activator call, leaving earlier asset or upgrade dispatch able to wake or count a qualifying request.

**Concrete fix:** Specify early classification and a dedicated admitted hold branch before those dispatches. Explicitly reject marked upgrade combinations without activation. Define bypasses for local, far, and signed-hop asset handling while preserving the existing security gates, account throttle, metering, and exactly-once rate admission.

**Fault family:** Every dispatch path must obey the same activity-exclusion decision.

### P2-2 — First-leg headers need transformation for an edge-owned response

**Section:** §3.3, lines 116–152; §3.8, line 235.

**Problem and evidence:** “The upstream’s response becomes the browser’s” leaves representation and framing headers unspecified. The edge changes the body by inserting heartbeats and concatenating successive upstream responses. Also, forwarding the original `Accept-Encoding` allows an upstream to return compressed SSE that the proposed line parser cannot directly interpret. [compress.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/compress.go:125) only excludes SSE from compression performed by this edge.

**Failure scenario:** A valid finite SSE response supplies `Content-Length`. Copying that length downstream ends the browser response after the first leg or makes subsequent writes fail. A gzip-encoded upstream supplies compressed bytes to the event parser.

**Concrete fix:** Define an identity upstream representation, handling for unexpected content encodings, and removal of upstream body-length/framing metadata from a successful held response. Preserve ordinary response handling separately for terminal non-SSE answers.

**Fault family:** Downstream HTTP metadata must describe the body the edge actually sends.

### P2-3 — Blocking admission and I/O have no specified progress policy

**Section:** §§3.2, 3.3, 3.6 and 3.7.

**Problem and evidence:** The one-goroutine loop must admit, open, read, write, heartbeat, and react to lifecycle events, but the design does not specify how blocking operations coexist with its deadlines. `BeginSidecarRequest` can wait for 30 seconds on another wake: [activator.go:1810](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:1810). Existing local transports have no response-header timeout: [genproxy.go:211](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/genproxy.go:211). A backhaul allows only 30 seconds for response headers: [edge.go:3227](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:3227).

**Failure scenario:** A request joins a slow wake and exhausts the forwarding edge’s header budget before receiving its first response. Alternatively, a silent upstream read or blocked downstream write prevents the owner loop from servicing heartbeats, cancellation, or maximum lifetime.

**Concrete fix:** Define a cancellable I/O arrangement with one downstream writer, bounded opening/header waits, independent heartbeat and lifetime scheduling, and bounded stalled writes. Specify the initial-response policy while joining a wake, plus handling of transport errors before and after downstream headers.

**Fault family:** Stream liveness and resource bounds must survive blocked I/O.

### P2-4 — Successful short streams bypass the reconnect backoff

**Section:** §3.6, lines 208–211.

**Problem and evidence:** Only a leg ending within two seconds **without an event** counts as a quick end; any event resets the counter. The browser’s original request passes rate admission once, whereas each subsequent leg is generated inside the holding loop. Rate admission is per incoming request at [ratelimit.go:124](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/ratelimit.go:124).

**Failure scenario:** An endpoint returns one valid event and immediately closes. Each held connection repeatedly issues upstream GETs as fast as the app can answer. Neither the quick-end limit nor the original request limiter bounds this amplification. The 64-stream cap bounds concurrent connections, not request rate.

**Concrete fix:** Bound reopen frequency regardless of whether a leg emitted an event. Use a minimum reconnect delay or a per-host attempt budget; reset failure backoff only after a defined stable interval. Refusals must remain non-waking.

**Fault family:** One admitted browser connection must not create unbounded upstream request amplification.

### P2-5 — `actAwake` is not equivalent to admission being open

**Section:** §3.5, lines 175–176; §3.7; §7.

**Problem and evidence:** The proposed `Awake` method checks only `actAwake`. Recovery probes can be in that state while still fenced and `probeHeld`: [recoveryprobe.go:228](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/recoveryprobe.go:228). `BeginSidecarRequest` refuses both conditions at [activator.go:1817](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:1817). Opening a probe clears `probeHeld` without another transition to `actAwake`: [recoveryprobe.go:343](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/recoveryprobe.go:343).

**Failure scenario:** The tick repeatedly sees “awake” but cannot open a leg. The §7 invariant then fails for a deliberately unavailable probe, or the implementation treats repeated refused admission as progress and weakens G4. Probe release also produces no proposed `Awake` transition notification.

**Concrete fix:** Distinguish process state from availability to serve held traffic. Define G4 against the latter, preserve admission refusals, and notify when recovery opens admission. Include fenced probes, probe release, shutdown, and failed wakes in the simulation.

**Fault family:** Liveness checks must use the same availability conditions as admission.

### P2-6 — The new relay must explicitly retain existing proxy trust transformations

**Section:** §3.3, lines 116–123; §3.8.

**Problem and evidence:** The design specifies original request headers minus hop-by-hop headers and first-response pass-through, but does not identify how the relay retains the existing proxy’s security transformations. These include forwarded-header reconstruction and signing at [homemap.go:1414](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/homemap.go:1414), inbound purge-header removal at [purge_header.go:218](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/purge_header.go:218), and response cookie scoping at [cookiescope.go:79](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/cookiescope.go:79).

**Failure scenario:** A builder opens legs directly with a transport and follows the stated header-copy rules. Client-supplied forwarded headers reach the app, or a first-leg `Set-Cookie` escapes the existing tenant-domain restriction. Passing the earlier password gate does not provide these later protections.

**Concrete fix:** Name the shared proxy rewrite and response-modification contract that every leg must execute. Require its use before parsing or copying responses, including terminal first-leg responses. Add witnesses for forged forwarded headers and cross-account cookie scope.

**Fault family:** The hold path must preserve the existing client-to-app and tenant-to-browser trust boundaries.

## P3 findings

None.

## Builder questions

1. What terminal response replaces an upstream redirect, and are any redirects supported?
2. What reliable operation registers and cancels a leg against host stopping and generation retirement?
3. While joining a wake or awaiting first-leg headers, when does the edge commit its own SSE response, and when does it terminate instead?
4. Which existing proxy component will the relay reuse to preserve request rewrites, response security hooks, and generation selection?
5. What reconnect-rate budget applies even when every upstream leg emits an event?

**NOT READY**