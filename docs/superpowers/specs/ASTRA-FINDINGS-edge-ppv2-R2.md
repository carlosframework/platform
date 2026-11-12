- **R1.1 P1 — S3 forgery: partly resolved.** The invariant is explicit, but rollback verification, detection coverage and incident containment remain incomplete.
- **R1.2 P2 — Unknown identity across forwarding: resolved.** §4.6 refuses application requests before forwarding.
- **R1.3 P2 — Empty analytics identity: resolved.** Those requests no longer reach analytics.
- **R1.4 P2 — Deferred connection metadata: resolved.** The connection-owned state, nonblocking context hook and interruptible `Close` address the finding.
- **R1.5 P2 — Cutover witness: partly resolved.** Persistent connections are covered, but the port-80 probe and drain-window conditions remain wrong.
- **R1.6 P2 — ENI discovery: resolved.** Singular, zone-keyed interface lookups provide `private_ip`.
- **R1.7 P2 — Bootstrap compatibility: resolved.** The bootstrap prerequisite and rollback ordering now cover the allowlist.

1. **P1 — S3 is still neither excluded by the rollback procedure nor reliably bounded (§§3, 6.3–6.5).**

   **Evidence:** The convergence predicates at [design:187](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:187) omit reverse B, although [design:199](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:199) requires it before reverse A. S1 and S2 have identical plain/marker answers. Rising `proxied` counters establish S2 activity; they do not establish that preservation has returned on every node.

   **Failure scenario:** During rollback, one node still uses preservation-off when PPv2-off reaches it. That node enters S3 despite each requested move changing only one attribute. The prescribed probes cannot certify the preceding S2→S1 transition. A client-supplied address then becomes signed forwarding identity through [homemap.go:1685](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/homemap.go:1685) and [forwardproof.go:51](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/forwardproof.go:51).

   Detection and recovery do not close this gap:

   - The probe runs only during the window ([design:195](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:195)). Later S3 drift has no specified forgery detector. Forged requests increment `proxied`, not `no_client_refused`; [design:95](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:95) supplies journal output without an alarm. Thus S3 can occur without the promised detection.
   - The incident procedure restores preservation, then performs serial graceful restarts ([design:202](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:202)). Existing forged connections remain usable. W6 explicitly keeps serving before closing ingress ([ingressdrain.go:370](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/ingressdrain.go:370)); member drains can stop with failure ([depart.go:321](/home/paulca/amadan.net/carlos/platform-ppv2/internal/grouproll/depart.go:321)). There is no incident-wide quarantine or closure deadline independent of successful maintenance.

   AWS confirms that preservation changes affect only new TCP connections. [https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html)

   **Concrete fix:** Refuse PPv2-off rollback until fresh, correlated observations establish preserved socket peers on every node; the existing echo/marker pair cannot supply this evidence. Specify detection for the entire armed lifetime, and an incident action that blocks affected traffic and closes potentially forged connections before recovery, even when a normal roll fails.

   **Fault family:** **F1 — client-controlled bytes becoming trusted identity**, carried forward from round 1.

2. **P2 — The per-state probe table is wrong for port 80 (§§6.4, 10).**

   **Evidence:** [Design:174](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:174) requires an echo-app response on both ports. Production port 80 instead redirects routable application requests to HTTPS at [edge.go:3840](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/edge.go:3840).

   **Failure scenario:** On port 80, ordinary requests in S0–S2 return a redirect, not `200` with an address. The S0 marker also redirects; an accepted S3 marker redirects without exposing its forged address. Following that redirect creates a separate TLS connection and loses the original marker identity. Literal enforcement therefore prevents the witness from passing; following redirects does not establish the claimed port-80 result.

   **Concrete fix:** Define separate port-80 expectations with redirects disabled. Obtain port-80 identity and parse-state evidence through correlated target observations, or explicitly design a suitable diagnostic endpoint. Keep the echo-app table for port 443.

   **Fault family:** **Rollout guarantees exceeding transition evidence**, carried forward from R1.5.

3. **P2 — “Every target healthy all the time” contradicts the required drain witnesses (§§6.4, 10).**

   **Evidence:** [Design:191](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:191) requires every target healthy throughout the window. [Design:276](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:276) requires drained restarts and a member replacement during that window. W6 deliberately fails health before withdrawing a target ([ingressdrain.go:385](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/ingressdrain.go:385)).

   **Failure scenario:** A correctly functioning drain violates the probe’s pass condition and aborts the witness.

   **Concrete fix:** Separate attribute-transition gates from maintenance-witness gates. During a named drain, permit only that target’s expected withdrawal while requiring healthy alternatives and successful traffic probes; restore the all-healthy gate before further attribute changes.

   **Fault family:** **Rollout guarantees exceeding transition evidence**, carried forward from R1.5.

No P3 findings.

F1 has recurred in rounds 1 and 2, so stopping rule 2 applies. The choices are to refuse the unsafe rollback up front, cut mixed-state rollback, or enforce the invariant in one place with a guard test or simulation. I recommend the refusal until adequate transition evidence exists.

Reviewed commit `9d1be70aafe46ce56d3b68adb3a70c55620a3b73` against the named `ae1b8cca` code and installed Go 1.26.10 sources. No files changed, subagents spawned, test suites run or AWS calls made.

**NOT READY**