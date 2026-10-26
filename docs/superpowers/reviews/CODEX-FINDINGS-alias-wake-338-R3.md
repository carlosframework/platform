| Earlier finding | Disposition and verified evidence |
|---|---|
| R1 P1: non-ready sources restore direct proxy | **Resolved.** Ownership includes non-ready routes; their aliases are refused ([platformalias.go:46](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:46)). |
| R1 P1: alias prefix map disables wake | **Resolved.** The source supplies the upstream entry while the alias retains its own paths ([edge.go:1039](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1039)). |
| R1 P2: asset policy identifies the wrong primary | **Resolved within the accepted cut.** Direct platform aliases resolve to their source; attached hostnames are refused asset policy ([assetpolicy.go:261](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:261)). |
| R1 P2: rejected aliases remain advertised | **Resolved.** Publication excludes refused aliases and requires a served primary for attached hostnames ([edgesfile.go:542](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:542), [edgesfile.go:645](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:645)). |
| R2 P1: inherited prefixes escape door app scope | **Resolved.** Unconditional assignment of `own.paths` removes inherited source paths, including when the alias has none ([edge.go:1045](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1045)). |
| R2 P2: attached hostnames miss asset resolution | **Resolved by explicit refusal.** The policy returns no primary for hostnames attached to folded or refused platform aliases ([assetpolicy.go:278](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:278)). |

Census verdicts:

| Item | Verdict and evidence |
|---|---|
| `Edge.currentHosts` | **APPROVE.** Retains platform aliases as wildcard-parent inputs; attached hostnames clear that authority ([edge.go:1224](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1224), [edge.go:1071](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1071)). |
| `Edge.Reload` | **APPROVE.** Reuses existing upstreams from the registry snapshot. Adds no privileged input source; preserves the source’s wake, gate and generation handling ([edge.go:1027](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1027)). |
| `assetInputs.primary` | **APPROVE.** Resolves existing rows or refuses them; adds no root read. Existing `legacy` disposition remains appropriate ([assetpolicy.go:261](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:261)). |
| `newAssetInputs` | **APPROVE.** Indexes the existing snapshot through the shared fold; no additional input authority ([assetpolicy.go:208](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:208)). |
| `edgesFileWriteClaims` | **APPROVE.** Narrows publication using the same route listing. Retains `authority`, `F,J1`; introduces no new root input ([edgesfile.go:534](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:534)). |
| `PlatformAliasFold` | **APPROVE.** Compares route fields and constructs maps without opening resources. Effective-account/app matching and readiness refusal support `legacy` / `accepted-legacy` ([platformalias.go:43](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:43)). |
| `internal/edge` envelope | **APPROVE.** Reviewed changed declarations and dispatch consumers, including source-keyed activation ([edge.go:2067](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:2067)). Recomputed Linux envelope matches. |
| `internal/host` envelope | **APPROVE.** Reviewed policy and publication changes and their consumers, including asset eligibility checks ([assetpolicy.go:295](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:295)). Recomputed Linux envelope matches. |

Findings: **P1: none. P2: none. P3: none.**

Reviewed `66150cc19abf1d695d982212b1fc4a9320af5bb7` using `git diff origin/main...HEAD`. All six declaration hashes, five frozen-row fingerprints, both envelopes and the chain seal match. Changed Go files are formatted.

Targeted tests could not start because the sandbox blocked Go’s build directory. Runtime and mutation-test results remain unverified. Network restrictions prevented reading discussions #338 and #392. No files changed.

READY