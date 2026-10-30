Reviewed round 1 at `2a6a483508a3e5bb0c0edbf5fc4d8e1865614d04`. No files changed, subagents spawned, or tests run.

1. **P1 — Tasks 2–3: Forwarding breaks password-protected hosts.**  
   **Evidence:** The proposed insertion is after password admission ([plan:118](docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:118)). Admission runs at [edge.go:1970](internal/edge/edge.go:1970) and removes the gate cookie at [gate.go:121](internal/gate/gate.go:121).  
   **Failure scenario:** A visitor presents a valid cookie to A. A strips it, then forwards to holder B. B runs its gate without the cookie and returns 401. Logging in again repeats this indefinitely. WebSocket handshakes fail too.  
   **Fix:** Preserve the cookie privately for the outbound mesh request so B can validate it, while still stripping it before the app. Add a two-edge test through both actual gate paths.  
   **Fault family:** Authentication evidence survives forwarding.

2. **P1 — Tasks 2–3: Every forwarded request is billed twice.**  
   **Evidence:** The activator runs underneath the usage observer. Both A and B execute [edge.go:1902](internal/edge/edge.go:1902); `UsageMeter.Record` adds requests and bytes unconditionally ([usagemeter.go:37](internal/edge/usagemeter.go:37)). Its hop counters are subsets, not deductions.  
   **Failure scenario:** A forwards one response from B. Both boxes record one billable request and its response bytes. HTML responses also reach both analytics observers. Existing backhaul avoids this because its sending edge has no local route; this slice gives both edges one.  
   **Fix:** Define which edge owns accounting and suppress the duplicate usage and analytics observation. Cover successful forwarding, forwarding failures, and locally served cache hits with aggregate-counter assertions.  
   **Fault family:** One request has one accounting owner.

3. **P1 — Task 3: The forwarding decision also forwards scheduled ticks.**  
   **Evidence:** `ServeScheduled` calls the same `serve` function with `stamp=false` ([activator.go:5940](internal/activator/activator.go:5940)). The planned decision checks HA and the forwarder, with no scheduled-delivery exclusion ([plan:127](docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:127)). Scheduled-token replacement happens inside the local proxy wrapper ([activator.go:5930](internal/activator/activator.go:5930)), which forwarding bypasses.  
   **Failure scenario:** A scheduled tick on A encounters cached holder B. It leaves through B’s public edge with A’s potentially missing or stale token. With a valid token, B treats it as visitor activity and resets the idle clock. A recurring schedule present on both boxes can now deliver through both runners.  
   **Fix:** Restrict this slice’s forwarding to visitor requests; preserve `ServeScheduled`’s existing local behavior until duties are implemented. Test that scheduled delivery never calls the forwarder.  
   **Fault family:** Scheduled delivery stays local and activity-invisible.

4. **P1 — Tasks 2–3: Regional custom domains reject the new forward.**  
   **Evidence:** Regional aliases retain the target route, including HA ([regional.go:140](internal/edge/regional.go:140)), but `regionalGate` rejects every verified hop ([regional.go:76](internal/edge/regional.go:76)), before the activator. HA instances remain eligible regional targets ([regionaltarget.go:17](internal/release/regionaltarget.go:17)).  
   **Failure scenario:** A and B serve an HA instance behind a regional domain; B holds its lease. A forwards the domain’s request as required. B rejects it with 503 despite being the holder in the correct region. The response has no holder update, so A retains B and repeats the failure.  
   **Fix:** Specify how same-region HA forwarding passes this boundary while preserving cross-region refusal. Add regional apex and wildcard tests through two edges, including a cross-region negative case.  
   **Fault family:** Regional isolation permits legitimate same-region forwarding.

5. **P2 — Task 2: The transport-sharing instructions omit timeout isolation.**  
   **Evidence:** The plan requires the same transport with a two-second connect timeout ([plan:99](docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:99)). Existing transports use five seconds and are cached solely by address ([edge.go:3510](internal/edge/edge.go:3510)). The prescribed extraction names only error and response hooks.  
   **Failure scenario:** Reusing an existing transport retains five seconds; changing the shared transport changes ordinary backhaul behavior. A closed-port test fails immediately and proves neither timeout.  
   **Fix:** Specify separate transport profiles or caches. Test both call orders with a controlled stalled dial, preserving ordinary backhaul’s timeout.  
   **Fault family:** Transport configuration cannot depend on cache population order.

6. **P2 — Task 3: Same-box held leases miss the forwarded retry contract.**  
   **Evidence:** The special forwarded answer applies only when the owner reference differs from this box ([plan:130](docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:130)). Otherwise today’s held response uses the remaining lease lifetime ([activator.go:6064](internal/activator/activator.go:6064)).  
   **Failure scenario:** B restarts with its previous process’s unexpired lease. A forwards to B, which cannot acquire yet. B returns a potentially fifteen-minute retry instead of the required `Retry-After: 1`.  
   **Fix:** Apply the one-second retry to every forwarded held-lease refusal, including same-box ownership, with the appropriate holder diagnostic. Add that restart case.  
   **Fault family:** Forwarded refusal semantics are consistent.

7. **P2 — Task 4: Wiring must handle an absent activator.**  
   **Evidence:** Task 4 requires `svc.SetForwarder(e)` on every box ([plan:162](docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:162)), but `svc` exists only when `cfg != nil` ([agent.go:415](internal/host/agent.go:415)); the ready callback runs outside that condition.  
   **Failure scenario:** A box without hibernation calls the setter on a nil service and panics unless the new setter explicitly supports nil receivers.  
   **Fix:** Require `if svc != nil` around the wiring and test both armed and unarmed cases.  
   **Fault family:** Optional activator wiring preserves startup.

No P3 findings.

NOT READY