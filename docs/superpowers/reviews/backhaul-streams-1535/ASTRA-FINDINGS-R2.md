- **Astra R1 P1, memory defaults: partly resolved.** Defaults fell to 512 streams/128 requests; aggregate home-box safety remains unestablished.
- **Astra R1 P1, failed publication: resolved.** The watch commits its baseline only after successful publication; the regression test passes.
- **Astra R1 P2, contention test: resolved in source.** Barriers now coordinate 24 contenders for eight slots and check refusals, shares and releases. Execution remains sandbox-blocked.
- **Fable R1 P2-1, client-controlled classification: resolved.** Admission takes a request slot; only a 101 triggers the swap.
- **Fable R1 P2-2, 1024 default’s classification assumption: resolved as framed.** Classification is corrected and the default reduced; Astra’s aggregate-memory finding remains.
- **Fable R1 P2-3, unscaled share: resolved.** Both shares scale to `min(share, max(1, cap/4))`.

Reviewed `583fac44fb7e..fb535ebb5dd50fd0c6fd90fbdf799350ad18cd0a`, round 2.

1. **P1 — The revised defaults still permit home-box memory exhaustion.**

   **Evidence:** [edge.go:4711](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4711) bounds inbound traffic only by summing siblings’ caps. [edge.go:4743](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4743) estimates socket memory but establishes neither a supported sibling count nor a receiving-side budget; [edge.go:4758](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4758) sets 512 streams. The shared edge/instance slice has [MemoryMax=80%](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/units/carlos.slice:24).

   **Failure scenario:** 64 senders can maintain 32,768 upgraded hops to one home. The two 32-KiB proxy copy buffers alone require **2 GiB**, before TLS state, goroutine stacks, ordinary requests and applications. A 2-GiB home reaches memory pressure before these admission limits protect it. The existing absence of a direct-upgrade cap does not establish safety for this enlarged backhaul allowance.

   **Fix:** The R1 recommendation remains a conservative **128 streams/64 requests**, conditional on an explicit fleet-size and measured memory budget. No fixed per-sender default establishes safety for arbitrarily many siblings.

   **Fault family:** Aggregate home-box resource containment — repeated in rounds 1 and 2. The stopping rule now requires a decision before another fix attempt: enforce a fleet-size/memory gate, cut the capacity increase, or enforce one aggregate receiving-side budget. I recommend the aggregate budget.

2. **P2 — Refusing a 101 skips the forwarder’s healthy-response observation.**

   **Evidence:** [edge.go:5085](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:5085) returns a stream-admission error before invoking the existing response callback. That callback [records the upstream status and holder](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/forwardha.go:463). Without it, `forwardHANoted` [reports status zero](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/forwardha.go:326); the placement classifier [treats that as failure](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/activator/haplacement_peers.go:101).

   **Failure scenario:** A placement target successfully answers 101, but the sender’s stream cap or client share refuses it. The healthy destination is then marked suspect. For a holder already reported silent during a slow handshake, the confirming response is likewise lost.

   **Fix:** Preserve the upstream-response observation before returning the local stream refusal. Keep the refusal interception that prevents retries. Add a regression covering a successful upstream 101 rejected by local stream admission.

   **Fault family:** Local admission failures contaminating destination-health observations.

No P3 findings.

Census verdicts for the reviewed commit:

| Unit | Verdict | Basis |
|---|---|---|
| `RunWithActivatorReady` | APPROVED | [edge.go:5438](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:5438): numeric environment configuration; existing read sites and disposition preserved. |
| `runAgent` | APPROVED | [agent.go:1407](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/agent.go:1407): publishes an in-process getter; no new root input or authority. |
| `sampler.tick` | APPROVED | [metrics_loop.go:155](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:155): adds in-memory counters to the existing sample; no new external read. |

| Envelope / additional pin | Verdict | Basis |
|---|---|---|
| `internal/alerting` | APPROVED | [ruletext.go:89](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/alerting/ruletext.go:89): rule metadata and copy only. |
| `internal/edge` | APPROVED | [edge.go:4832](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4832): pool accounting, response handling and counters introduce no new root input or execution authority. Operational findings remain above. |
| `internal/host` | APPROVED | [metrics_loop.go:671](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:671): observation and publication ordering use existing paths and authority. |
| `internal/hostenv` | APPROVED | [hostenv.go:89](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/hostenv/hostenv.go:89): one specific numeric setting added. |
| `internal/metrics` | APPROVED | [backhaul.go:12](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/metrics/backhaul.go:12), [alert.go:491](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/metrics/alert.go:491): additive data and in-memory evaluation; no I/O authority. |
| `serveAssetFar` group-name pin | APPROVED | [group_names_test.go:533](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/group_names_test.go:533): both the function and pin are unchanged from the review base after R2. |

**Overall census verdict: APPROVED.** This does not clear the operational findings.

Targeted census, group-name census, metrics, host, hostenv, default-value and console-registration checks passed, as did the enabled code-health gate. Socket-based tests were blocked by sandbox listener permissions; their runtime behavior remains unverified here. No files were edited; tracked working-tree and index diffs remain empty.

**NOT READY**