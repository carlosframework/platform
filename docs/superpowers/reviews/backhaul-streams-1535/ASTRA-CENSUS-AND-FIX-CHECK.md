Reviewed `87f84c41f5155614518bd2a7ad5b9e0a11042d12` within round 2’s budget, excluding merged-main changes. No new P1 or P2 findings.

**Overall census verdict: APPROVED.**

| Unit / envelope / pin | Verdict | Basis |
|---|---|---|
| `RunWithActivatorReady` | APPROVED | [Numeric environment setting only](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:5486); existing read sites and disposition preserved. |
| `runAgent` | APPROVED | [In-process counter getter](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/agent.go:1407); no new read or authority. |
| `sampler.tick` | APPROVED | [Adds counters to the existing sample](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:155); no new read. |
| `internal/alerting` | APPROVED | [Rule metadata and wording](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/alerting/ruletext.go:89); no authority change. |
| `internal/edge` | APPROVED | [Pool admission and response handling](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/edge/edge.go:5048); no new root input or weakened trust check. |
| `internal/host` | APPROVED | [Counter sampling and failed-publication carry](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/metrics_loop.go:678) retain existing paths and authority. |
| `internal/hostenv` | APPROVED | [One named numeric setting](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/hostenv/hostenv.go:89) added. |
| `internal/metrics` | APPROVED | [Additive counters](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/metrics/backhaul.go:12) and in-memory evaluation; no new I/O authority. |
| `serveAssetFar` group-name pin | APPROVED | [Function pin](/home/paulca/amadan.net/carlos/platform-backhaul-1535/internal/host/group_names_test.go:541) and function unchanged in this delta; group-name checks passed. |

- **Astra R2 P2: resolved.** A locally refused 101 invokes `onResponse` before returning the admission error, preserving the destination’s health observation.
- **Fable R2 P2-1: resolved.** A full stream pool refuses upgrade-shaped requests before request-slot acquisition or dialling; the 101 check still handles races.
- **Astra R2 P1: closed by the scope cut.** Defaults are **64 requests / 128 streams** per sender per destination. The [README](/home/paulca/amadan.net/carlos/platform-backhaul-1535/README.md:1104) agrees and identifies the aggregate receiving-side limit as future work, tracked as #1660.

Targeted defaults, host, metrics, hostenv and group-name checks passed. Socket tests were blocked by sandbox listener permissions; root census tests were blocked by the read-only Go cache. Those runtime checks remain unverified here.

The worktree is clean. Go’s incidental `go.mod` rewrite was restored exactly; no changes remain.

FIXES CONFIRMED