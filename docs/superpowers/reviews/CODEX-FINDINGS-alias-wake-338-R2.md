| Round-1 finding | Disposition |
|---|---|
| P1: non-ready sources restore direct proxy | **Resolved.** Ownership includes non-ready routes; their aliases are refused ([platformalias.go:46](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:46)). |
| P1: alias prefix map disables wake | **Resolved.** The instance’s entry supplies the default backend while the alias retains its prefix map ([edge.go:1038](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1038)). |
| P2: asset-policy primary disagrees | **Partly resolved.** Direct platform aliases resolve correctly; hostnames attached to them still resolve incorrectly. Carried forward below. |
| P2: refused aliases remain advertised | **Resolved.** Refused rows are excluded before dependent aliases are published ([edgesfile.go:542](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:542), [edgesfile.go:645](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:645)). |

Census verdicts cover root-input authority; they do not clear the behavioral findings below.

| Census item | Verdict and evidence |
|---|---|
| `Edge.currentHosts` | **APPROVE.** Preserves platform names without giving attached names wildcard-parent authority ([edge.go:1224](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1224), [edge.go:1071](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1071)). |
| `Edge.Reload` | **APPROVE.** Reuses existing registry rows and upstreams; adds no privileged input source or root-side operation ([edge.go:1025](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1025)). |
| `assetInputs.primary` | **APPROVE.** Resolves already-read rows; no new root read. Existing disposition remains appropriate ([assetpolicy.go:261](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:261)). |
| `newAssetInputs` | **APPROVE.** Indexes the existing snapshot through the shared fold ([assetpolicy.go:208](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:208)). |
| `edgesFileWriteClaims` | **APPROVE.** Adds publication filtering over the same listing; retains `authority`, `F,J1`, with no additional root input ([edgesfile.go:534](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:534)). |
| `PlatformAliasFold` | **APPROVE.** Reads route fields and builds maps; opens nothing. `legacy` / `accepted-legacy` fits its reads ([platformalias.go:43](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:43)). |
| `internal/edge` envelope | **APPROVE.** Reviewed the changed declarations and dispatch consumers. Linux source fingerprint matches the overlay. |
| `internal/host` envelope | **APPROVE.** Reviewed the changed publication and policy declarations and their consumers. Linux source fingerprint matches the overlay. |

1. **P1 — Inherited prefixes escape the remote door’s app scope.**  
   **Fault family:** published ownership must cover every backend reachable through a hostname.

   A `shop` instance has `/docs → docs-app`; its platform alias has no prefix map of its own. [edge.go:1038](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1038) copies the instance’s map into the alias. However, publication still uses `servedOwners`, which counts only path rows keyed directly on each hostname ([edgesfile.go:158](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:158), [edgesfile.go:609](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:609)). The alias is consequently advertised as wholly owned by `shop`.

   A `shop` door caller on another box can request that alias’s `/docs` path: the remote ownership check admits it ([edge.go:1703](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1703)). Only the door flag crosses the hop, not the caller’s identity ([edge.go:3291](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:3291)), so the home cannot enforce the final app check and serves `docs-app`, retaining the door’s rate-limit exemption.

   **Fix:** derive published ownership from the same effective default backend and prefix map used by the edge, including attached hostnames. Publish no owner for mixed-app dispatch. Add a two-edge door test proving the other app is never reached.

2. **P2 — Attached hostnames still miss platform-alias asset resolution.**  
   **Fault family:** cache policy and dispatch must identify the same primary. **Carried forward from round 1.**

   For `www.example → platform-alias → instance`, the new checks resolve only the initially requested hostname. The attached-alias arm then returns `in.byHost[ph]` directly ([assetpolicy.go:265](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:265), [assetpolicy.go:272](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:272)). Policy therefore selects the platform row, while dispatch selects the instance.

   Ordinary minted platform rows lack `AssetGen`, so caching is refused. Even with metadata, the primary comparison fails ([assetcatch.go:245](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/assetcatch.go:245)); local caching and acknowledged remote fills remain unavailable.

   **Fix:** resolve the attached target through the platform fold, preserving refusal and intermediate prefix-map exclusions. Test fill followed by hit through an attached hostname. This family recurs in rounds 1 and 2: under stopping rule 2, choose an explicit refusal, remove this caching case, or centralize complete resolution with a guard test. I recommend centralizing it.

No P3 findings.

Reviewed `76af20e0274f925ee521e1d7667eec388eed024b` using `git diff origin/main...HEAD`. All six function digests, frozen-row fingerprints, both envelopes and the chain seal match. Changed Go files are formatted. Targeted tests could not start because Go’s build directory was blocked by the read-only sandbox; runtime and mutation-test results remain unverified. No files changed.

NOT READY