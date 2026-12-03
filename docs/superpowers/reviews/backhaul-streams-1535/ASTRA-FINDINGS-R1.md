Reviewed `583fac44fb7e..9ac6ad3e70cc9a7baf7f590664a82f1a7283383f`, round 1 of 3.

1. **P1 — The larger defaults can exhaust the home box’s memory before admission refuses traffic.**  
   **Evidence:** [edge.go:4711](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4711) makes inbound capacity the sum of siblings’ caps; [edge.go:4745](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:4745) permits 1,024 persistent streams per sender. Local upgrades reach the ordinary reverse proxy at [edge.go:2957](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:2957), without an aggregate home-box stream budget.  
   **Failure scenario:** 32 siblings can maintain 32,768 upgraded connections to one home. The TLS reverse-proxy copy loops alone allocate two 32-KiB buffers per connection: **2 GiB before TLS state, goroutine stacks, requests or applications**. The slice’s 80% memory ceiling therefore forces reclamation or kills on a 2-GiB home before these sender caps protect it. The tunnel’s per-channel cap does not protect locally hosted applications or aggregate multiple channels.  
   **Fix:** Use a conservative starting default of **128 streams and retain 64 requests**, then establish the supported sibling count and measured memory budget before raising them. Arbitrarily large fleets need an aggregate receiving-side budget; no fixed per-sender number alone establishes safety.  
   **Fault family:** Aggregate home-box resource containment.

2. **P1 — A failed publish permanently consumes a shed alert’s triggering counts.**  
   **Evidence:** [metrics_loop.go:668](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:668) advances `prev` immediately. [metrics_loop.go:1097](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:1097) does this before `alertTick`, which retains the old alert state when publication fails.  
   **Failure scenario:** A tick observes 40 refusals, but publishing the firing state fails. The next quiet tick produces zero because the watch already consumed those 40. The rule remains non-firing, emits nothing, and never retries the lost warning. There is no box-sink delivery for this rule.  
   **Fix:** Retain the pending firing transition until publication succeeds, independently of advancing the sampling baseline. Add a failed-publish → quiet-tick regression test.  
   **Fault family:** Alert publication and observation commit ordering.

3. **P2 — The concurrency test never exercises saturation or rollback contention.**  
   **Evidence:** [backhaul_streams_test.go:270](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/backhaul_streams_test.go:270) sets sixteen slots but starts only eight workers, each releasing before acquiring again.  
   **Failure scenario:** Broken concurrent refusal or rollback accounting can pass this test because at most eight acquisitions overlap. Simply adding workers also makes its raw-counter assertion unsuitable: count-first admission deliberately allows temporary increments above the cap before rollback.  
   **Fix:** Coordinate more contenders than slots with barriers; verify admitted holders, refusals, share accounting and final zero counts.  
   **Fault family:** Admission-accounting test coverage.

No P3 findings.

The normal upgrade path selects the separate pool correctly; far asset fills explicitly retain request slots. Slot releases remain once-guarded, and refusal counters are incremented at the response-writing boundary. The metrics addition is additive JSON, uses atomics without new polling, and the console registration consistently treats the rule as a warning.

Census source-review verdicts:

| Unit | Verdict | Basis |
|---|---|---|
| `Edge.serveAssetFar` | APPROVED | [assetcatch.go:1296](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/assetcatch.go:1296): request-pool selection only; existing seven read sites and owner binding unchanged. |
| `RunWithActivatorReady` | APPROVED | [edge.go:5375](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:5375): numeric environment setting; existing five read sites unchanged; no new root path or authority. |
| `runAgent` | APPROVED | [agent.go:1407](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/agent.go:1407): publishes an in-process getter; existing authority disposition and eight read sites unchanged. |
| `sampler.tick` | APPROVED | [metrics_loop.go:155](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:155): samples memory into the existing output path; existing read site unchanged. |

| Envelope / additional pin | Verdict | Basis |
|---|---|---|
| `internal/alerting` | APPROVED | [ruletext.go:89](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/alerting/ruletext.go:89): copy and rule metadata only. |
| `internal/edge` | APPROVED | Pool accounting and atomic counters add no root input or execution authority. Operational default issue remains finding 1. |
| `internal/host` | APPROVED | Getter, sampling and alert wiring add no filesystem or store-read authority. Publication defect remains finding 2. |
| `internal/hostenv` | APPROVED | [hostenv.go:89](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/hostenv/hostenv.go:89): one named numeric setting; no arbitrary environment allowance. |
| `internal/metrics` | APPROVED | [backhaul.go:23](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/metrics/backhaul.go:23) and additive sample/rule fields introduce no I/O authority. |
| `serveAssetFar` group-name re-pin | APPROVED | [group_names_test.go:534](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/group_names_test.go:534): no name derivation or owner-binding change; both group-name census tests passed. |

**Overall census source-review verdict: APPROVED.** This does not clear the operational findings above.

Targeted metrics, host, hostenv, classification/default and console registration tests passed. Socket-based tests were blocked by sandbox socket permissions. Root-read census and scope tests were blocked by the read-only default Go cache, so their mechanical verification remains outstanding.

No tracked-file changes remain. The test command’s incidental `go.mod` rewrite was restored.

**NOT READY**