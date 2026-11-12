Reviewed commit `5eae4ea7569451db267f2a15541edece108e5107` against `origin/main` at `ae1b8cca` and the installed Go 1.26.10 sources. No files changed, subagents spawned, test suites run, or AWS calls made.

1. **P1 — S3 allows client-address forgery, not just disabled limits (§§4.2, 4.4, 6.3).**

   The fallback described at [design:161](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:161) is unsafe. In S3, the NLB supplies its trusted socket address but supplies no header. A client can send a valid PPv2 header followed by TLS; [design:73](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:73) then accepts the client’s chosen address. AWS documents the NLB source address when preservation is disabled and that TCP payload, including client-supplied proxy headers, is retained. [https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html)

   That forged address reaches limits and becomes edge-signed forwarding identity through [homemap.go:1685](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/homemap.go:1685) and [forwardproof.go:51](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/forwardproof.go:51). The design also gives affected connections no maximum lifetime.

   **Fix:** remove the claim that §4.6 safely bounds S3. Make “the NLB prepends its own header whenever its source address grants trust” an explicit operational invariant. Specify transition verification and an S3 incident procedure that blocks affected traffic and closes existing connections before recovery. Add a forgery witness; merely refusing headerless application requests does not reject a forged, well-formed header.

   **Fault family:** client-controlled bytes becoming trusted client identity.

2. **P2 — “Client unknown” becomes a known NLB address after forwarding (§§4.6, 5).**

   [Design:91–96](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:91) keeps the NLB address in `r.RemoteAddr` and outbound `X-Forwarded-For`, while storing unknown status only in local context. On another edge, [analytics.go:101](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/analytics.go:101) takes the last forwarded address on a verified hop. [ratelimit.go:133](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/ratelimit.go:133) and [guard.go:161](/home/paulca/amadan.net/carlos/platform-ppv2/internal/edge/guard.go:161) then treat that node address as a client.

   **Failure scenario:** unknown-client requests forwarded to a holder share one rate-limit and probe-burst bucket per NLB node—the aggregation §4.6 intends to prevent.

   **Fix:** either restrict unknown-client handling to health checks and refuse application traffic, or carry authenticated unknown status across forwarding and consume it before client-address readers. Add a two-edge witness.

   **Fault family:** loss of client-identity status across a trusted hop.

3. **P2 — Analytics does not treat an empty address as “no client” (§4.6).**

   The claim at [design:94](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:94) stops at the observation’s string field. [meter.go:191](/home/paulca/amadan.net/carlos/platform-ppv2/internal/analytics/meter.go:191) still hashes that field, and [meter.go:68](/home/paulca/amadan.net/carlos/platform-ppv2/internal/analytics/meter.go:68) accepts an empty IP. The hash feeds visitor counting and the pace detector.

   **Failure scenario:** unrelated unknown clients with the same user agent collapse into one visitor. Their combined requests can trigger the 20-page pace threshold at [pace.go:19](/home/paulca/amadan.net/carlos/platform-ppv2/internal/analytics/pace.go:19), misclassifying subsequent pageviews as bot traffic.

   **Fix:** specify and test analytics behavior for missing client identity, including skipping visitor deduplication and pace classification while retaining applicable aggregate counts.

   **Fault family:** missing identity becoming a shared analytics identity.

4. **P2 — The unknown-client context mark needs a deferred-state contract (§§4.3, 4.6).**

   [Design:91](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:91) says `ConnContext` sets the mark, but header parsing happens later. Go invokes `ConnContext` before launching the connection goroutine at [server.go:3474](/home/paulca/.local/go-dist/src/net/http/server.go:3474); that goroutine first calls `RemoteAddr` at [server.go:1908](/home/paulca/.local/go-dist/src/net/http/server.go:1908).

   **Failure scenario:** a snapshot taken in `ConnContext` cannot distinguish PROXY from LOCAL or absent headers. Parsing there instead blocks acceptance, contrary to §4.3.

   **Fix:** explicitly put a reference to connection-owned parse state in context without reading the connection. Resolve it once on the serving goroutine and expose the completed status to handlers. Require `Close` to interrupt pending parsing without waiting for its lock, and test silent/partial headers through `Shutdown` and `CloseIngress`.

   **Fault family:** connection metadata becoming available without blocking acceptance or shutdown.

5. **P2 — The witness does not establish the stated cutover guarantees (§§3, 6.2, 10).**

   [Design:35](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:35) says the design does not depend on PPv2 changes affecting only new connections; [design:143](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:143) explicitly assumes that behavior. The parser consumes exactly one initial header. The probe at [design:229](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:229) exercises one NLB address and does not require connections spanning attribute changes.

   **Failure scenario:** the witness passes while an unprobed node, port, or established connection behaves differently. Fixed watch periods and aggregate counter increases do not establish convergence on every node.

   **Fix:** state the assumption honestly and gate rollout on a dev witness covering both NLB addresses and ports, fresh connections, and persistent HTTP/1.1, HTTP/2 and streaming connections across forward and reverse changes. Define the evidence required before proceeding to the next attribute change; retain zero downtime as a measured result.

   **Fault family:** rollout guarantees exceeding transition evidence.

6. **P2 — The ENI data source does not provide private addresses (§8.1).**

   [Design:202](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:202) names `aws_network_interfaces` as the source of node private addresses. Its schema exposes interface IDs and tags, not private addresses; its read function stores only IDs (`vpc_network_interfaces_data_source.go:27–35,65–70`). [https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/ec2/vpc_network_interfaces_data_source.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/ec2/vpc_network_interfaces_data_source.go)

   **Failure scenario:** implementing the stated lookup alone cannot produce `proxy_protocol_sources`.

   **Fix:** specify the singular `aws_network_interface` lookups that obtain `private_ip`. Prefer stable zone-keyed lookups filtered by NLB description and subnet, enforcing one interface per expected zone; this also avoids an initial-create `for_each` based on unknown interface IDs.

   **Fault family:** infrastructure discovery producing a complete trust list.

7. **P2 — Host-env prerequisites omit the independently selected bootstrap binary (§§6.1, 8.3).**

   Naming vN in the launch template does not update the binary that initially reads host-env. [group-init.sh.tftpl:208](/home/paulca/amadan.net/carlos/platform-ppv2/infra/modules/region-host/group-init.sh.tftpl:208) fetches and verifies the independently seeded bootstrap object; [group-init.sh.tftpl:332](/home/paulca/amadan.net/carlos/platform-ppv2/infra/modules/region-host/group-init.sh.tftpl:332) runs that binary’s `host-env write` before installation. [group.go:112](/home/paulca/amadan.net/carlos/platform-ppv2/internal/hostenv/group.go:112) rejects keys outside its compiled allowlist.

   **Failure scenario:** the new parameter exists and the launch template names vN, but an older bootstrap rejects `CARLOS_INGRESS_PROXY_SOURCES`; replacement members never reach installation or health.

   **Fix:** explicitly require updating and verifying the bootstrap object/version/hash to a build accepting the key before publishing it. Include bootstrap compatibility in rollback instructions while the parameter remains present.

   **Fault family:** bootstrap/configuration compatibility during member replacement.

No P3 findings.

**NOT READY**