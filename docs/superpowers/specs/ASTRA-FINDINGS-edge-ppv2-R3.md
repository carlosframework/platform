- **R2.1 P1 — S3 exclusion and containment: partly resolved.** One-way PPv2 removes the unsafe rollback transition. The new close action still permits forged connections to survive containment.
- **R2.2 P2 — Port-80 probe: partly resolved.** The response table distinguishes ports, but the convergence gate still requires an impossible port-80 response.
- **R2.3 P2 — Health gates versus maintenance: resolved.** §6.4 separates transition gates from named maintenance withdrawals.

1. **P1 — `close-trusted` does not close every potentially forged connection (§§4.7, 6.5).**

   **Evidence:** [Design:109](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:109) registers connections only when parsing resolves, closes only `proxied` and `no-client`, and explicitly continues accepting connections. [Design:212](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:212) restores preservation and immediately runs this one-shot close.

   **Failure scenarios:**

   - An attacker opens an S3 connection and sends a partial header. It remains `pending` during `close-trusted`, so the action misses it. The attacker completes a forged header within the ten-second deadline afterward. The connection becomes `proxied` and can serve requests indefinitely. Restoring preservation does not change an existing connection’s peer.
   - While preservation-on propagates, a node still in S3 accepts another connection after that target’s close action. Nothing prevents it from establishing another forged identity.

   The resulting address feeds forwarding at [homemap.go:1685](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/homemap.go:1685) and is signed at [forwardproof.go:51](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/forwardproof.go:51). AWS confirms preservation changes affect only new connections. [https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html)

   **Concrete fix:** Track trusted socket peers from acceptance, including pending parsers. Make containment establish a persistent refusal barrier before closing that population, covering concurrent accepts and parse completion. Keep it until explicitly verified recovery; alternatively, stop public ingress during containment. Add witnesses for a partial header spanning the action and a new connection from a node still in S3.

   **Fault family:** **F1 — client-controlled bytes becoming trusted identity.**

2. **P2 — The convergence gate still cannot pass on port 80 (§6.4).**

   **Evidence:** [Design:197](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:197) requires plain responses to remain `200` with the probe’s address, per target-group port; the next line inherits that requirement. Port 80 returns `302` at [edge.go:3840](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/edge.go:3840), as the revised table correctly states.

   The S3 marker row also contradicts the new detector: [design:192](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:192) predicts an echo or redirect, while line 194 closes that marker connection before either response.

   **Failure scenario:** A correctly functioning A80 step cannot obtain its convergence record. A probe implementing the S3 table also expects responses the marker detector prevents.

   **Concrete fix:** Make convergence explicitly require `302`, without following redirects, on port 80 and `200` plus identity on port 443. Change the S3 marker expectations to connection closure plus `marker_trusted`.

   **Fault family:** **Rollout guarantees exceeding transition evidence**, carried from R2.2.

3. **P2 — The root changes omit inputs needed to create and notify the trust alarm (§8).**

   **Evidence:** [Design:270](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:270) gates the alarm on `regional_metrics`; [variables.tf:68](/home/paulca/amadan.net/carlos/platform-ppv2/infra/modules/region-host/ingress/variables.tf:68) defaults that input to null. The checked roots omit it:

   - `platform-infrastructure@a314594d`, `dev/region-ha-ingress.tf:24`: assignment remains commented out; the module also has no alarm topic.
   - `carloku-infrastructure@afa6ed16`, `region-ha-us.tf:5`: module supplies a topic but no `regional_metrics`.

   **Failure scenario:** The repins described at [design:278](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:278) create no trust alarm. Enabling the shared input also enables the existing clock and admission alarms, so the stated “one new alarm” plan is inaccurate.

   **Concrete fix:** Specify the dimensions and notification topic in both roots, account for all resulting alarms, and verify notification delivery. Alternatively, give the mandatory trust alarm its own explicit configuration.

   **Fault family:** **Required detection omitted by infrastructure configuration.**

4. **P2 — The health-only exception relies on incorrect handler ordering (§4.6).**

   **Evidence:** [Design:101](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:101) says `lbHealthAnswer` already answers first. In fact, [edge.go:3788](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/edge.go:3788) calls `redirectDemoRequest` before the health handler. That function selects an upstream at [demo.go:94](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/demo.go:94) and can return a demo response.

   **Failure scenario:** A `no-client` request matching the permitted health method and path, but carrying a demo Host, passes the proposed exception and reaches host routing or a demo response instead of the health answer.

   **Concrete fix:** Have the outer wrapper dispatch permitted `no-client` health requests directly to `lbHealthAnswer`, without entering the ordinary handler chain. Test ordinary, demo and unknown Host values.

   **Fault family:** **Identity-free connections escaping the health-only boundary.**

5. **P3 — The existing drain socket is not root-only (§4.7).**

   **Evidence:** [hadrain_socket_linux.go:23](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/hadrain_socket_linux.go:23) admits the agent’s UID; root verbs use a child that drops to that UID.

   **Failure scenario:** A direct root caller is rejected, while another process running as the agent can call the socket. This differs from [design:109](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:109).

   **Concrete fix:** Describe the root command and service-UID socket separately, preserving the existing caller mechanism.

   **Fault family:** **Control-interface authority description.** Follow-up only.

The sole outstanding P1 remains F1; both containment races share the absence of a barrier covering all trusted socket peers. Refusing trusted application traffic during containment, or cutting continued public serving during the incident, removes those races without reversing the accepted one-way PPv2 decision. This exhausts round 3; I do not recommend another review round.

Reviewed `b06da7a081ac3e881300e438d0d91ecdda715bc4` against the named `ae1b8cca` code and installed Go 1.26.10 sources. No files changed, subagents spawned, test suites run or AWS calls made.

**NOT READY**