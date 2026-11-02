# Edge-held event streams — round 2 findings

Commit reviewed: `538fdfe33cac6291e3d377b9087d6f1b33bdb92b` (verified `HEAD`).
Round: **2 of 3**.

Read-only review of the design and its code authorities. No files changed, subagents spawned, or test suites run.

## Round 1 disposition

- **P1-1 — Resolved:** cancellation moves into the generation-switch critical section; it no longer depends on reload.
- **P1-2 — Resolved:** admission, registration and cancellation share `a.mu`; stop cancellation no longer depends on notifications.
- **P1-3 — Resolved:** upstream redirects become terminal 204 responses.
- **P1-4 — Resolved:** holding support is required; the waking fallback is removed.
- **P2-1 — Partly resolved:** the dedicated branch avoids ordinary dispatch, but its stated position conflicts with existing gate ordering.
- **P2-2 — Resolved:** identity encoding and removal of upstream framing headers are specified.
- **P2-3 — Resolved:** independent leg I/O, initial-response and header bounds, and downstream write deadlines are specified.
- **P2-4 — Resolved:** reopen spacing and short-leg backoff apply regardless of emitted events.
- **P2-5 — Partly resolved:** probes and fences are covered, but the explicit admissibility predicate still omits existing admission conditions.
- **P2-6 — Resolved:** reusing `up.proxy` preserves the cited forwarded-header, signing, purge and cookie transformations. A separate activator-side transformation remains missing, identified below.

## P1 findings

None.

## P2 findings

### P2-1 — The classification position still conflicts with existing gate handling

**Sections:** §§3.1 and 3.8.

**Problem and evidence:** The design places classification after the password gate but before the hop asset-fill handler, while saying existing ordering stays unchanged: [design:338](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:338). The actual order is hop asset fill at [edge.go:1903](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:1903), then password admission at `edge.go:1926`.

There is also an executable exception to §3.1’s marked-invalid-request rule. `Gate.Admit` consumes login POSTs before returning: [gate.go:110](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/gate/gate.go:110). Successful login redirects to the submitted `next` path at `gate.go:171`.

**Failure scenario:** A marked login POST with valid credentials returns 303 instead of the specified 400. Following an unmarked `next` URL reaches ordinary activity admission. A planner following the stated insertion position must also guess whether to reorder the gate and asset-fill handler.

**Concrete fix:** Specify early marker classification and invalid-request refusal before login handling can answer or redirect. Keep eligible stream admission behind the security gates. State the actual order explicitly, retaining the prescribed marker bypass in hop asset fill.

**Fault family:** Every dispatch and response-driven follow-up must obey the activity-exclusion decision. Carries forward round 1 P2-1.

### P2-5 — The explicit admissibility predicate is not equivalent to admission

**Sections:** §§3.2 and 3.5.

**Problem and evidence:** §3.2 requires the decisions of `BeginSidecarRequest`, but §3.5’s exhaustive predicate checks state, child liveness, fences, probe holds and shutdown only: [design:285](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:285).

Existing admission also detects a lost lease through `e.rep.Err()` and starts a stop instead of admitting: [activator.go:1838](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:1838). It first waits for startup recovery at `activator.go:1812`; that wait can fail or remain pending.

**Failure scenario:** An awake child with a failed replica satisfies §3.5 but fails the required admission operation. Implementing the explicit predicate literally either admits traffic after lease loss or makes the tick report admissibility while admission refuses it.

**Concrete fix:** Include lease validity and completed startup recovery in the shared predicate. Keep stop initiation as a separate admission-side action when lease loss or child death is detected. Test that `HeldAdmissible` cannot report true when immediate admission would wait or refuse.

**Fault family:** Liveness checks must use the same availability conditions as admission. Carries forward round 1 P2-5.

### P2-7 — A forwarding tunnel edge can cache the held response

**Sections:** §§3.3, 3.4 and 3.8.

**Problem and evidence:** The holding edge bypasses its shared cache, but forwarding edges are instructed to proxy normally. Only asset-cache bypasses are specified: [design:350](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:350).

A tunnel route sets `viaTunnel` and uses ordinary dispatch: [edge.go:789](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:789). Its GET remains eligible for shared-cache lookup and recording at `edge.go:2028` and `edge.go:2078`. `maybeStore` accepts a small successful response with positive cache lifetime; it has no SSE exclusion: [edge.go:2140](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:2140). Flushing does not disable recording (`edge.go:2513`).

**Failure scenario:** An app’s first SSE response includes `Cache-Control: public, max-age=60`. The holding edge preserves that header. When its downstream closes normally—after the maximum hold or repeated short legs—the tunnel hub can cache the captured stream. Subsequent marked requests receive a finite cached replay without reaching the holding edge, losing live updates until expiry.

**Concrete fix:** Bypass shared-cache lookup and storage for marked forwarding requests as well as held requests. Give edge-owned held responses an explicit non-cacheable policy, including successful first-leg responses.

**Fault family:** A forwarding edge must preserve the live connection to the holding edge.

### P2-8 — Calling `up.proxy` skips removal of the sidecar marker

**Sections:** §§3.3 and 3.3a.

**Problem and evidence:** Legs copy original headers, excluding hop-by-hop headers, and call `up.proxy` directly: [design:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:229).

Removal of `X-Carlos-Sidecar` occurs in the bypassed activator handler: [activator.go:5854](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:5854). Neither the generation proxy’s rewrite at [genproxy.go:369](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/genproxy.go:369) nor the Unix proxy’s rewrite at `edge.go:2708` performs that removal.

**Failure scenario:** An outsider sends an otherwise eligible held request with `X-Carlos-Sidecar`. The app receives this edge-only signal on every leg, although the ordinary activator path strips it expressly to prevent downstream interpretation of a spoofable marker.

**Concrete fix:** Explicitly remove the sidecar header when constructing every held leg. Add it to the production-wired request-header witness alongside forwarded-header and purge-header checks.

**Fault family:** Bypassing activity accounting must retain existing client-to-app header boundaries.

### P2-9 — Heartbeats can erase a reconnecting browser’s resume cursor

**Sections:** §§3.3 and 3.7.

**Problem and evidence:** The edge seeds its cursor from the browser’s `Last-Event-ID`, but its synthetic held response sends no corresponding ID field: [design:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:229). Heartbeats are comment lines followed by a blank line: [design:323](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:323).

For each new response, the browser initializes its parser’s ID buffer to empty. Processing a blank line copies that buffer to the EventSource’s last-event-ID string **before** checking whether the block contains data. A comment-only heartbeat can therefore reset the cursor. [https://html.spec.whatwg.org/multipage/server-sent-events.html#event-stream-interpretation](https://html.spec.whatwg.org/multipage/server-sent-events.html#event-stream-interpretation)

**Failure scenario:** A browser reconnects with `Last-Event-ID: 42` while the instance sleeps. The edge remembers `42`; its first heartbeat clears the browser’s cursor. If that downstream disconnects before the app supplies another ID, the next browser request omits `Last-Event-ID`, losing the resume position.

**Concrete fix:** Initialize downstream parser state from the incoming cursor before emitting heartbeat-only blocks—for example, with a correctly framed ID-only block. Keep subsequent cursor updates synchronized with completed downstream blocks, including empty-ID resets. Add a witness covering two reconnects with sleep and heartbeats between them.

**Fault family:** Edge-generated SSE framing must preserve the browser’s resume cursor.

## P3 findings

None.

## Builder questions

1. Where does early marked-invalid-request refusal sit relative to login POST routing and password admission? The current ordering promises incompatible behavior.
2. Will marked requests bypass shared caching on every forwarding edge, with a non-cacheable downstream response policy?
3. How will the initial downstream ID state be established before the first heartbeat?

This round has no P1, so numbered review stops under the repository’s stopping rule. Apply the P2 fixes without reopening review, retaining the required checks for newly changed security behavior. The repeated P2-1 and P2-5 fault families should be addressed through their central classification and admission invariants, with guard tests.

**READY AFTER FIXES**