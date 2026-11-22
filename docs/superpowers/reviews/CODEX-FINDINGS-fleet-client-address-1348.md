Reviewed `origin/main...69f84d5c`, round 1.

No P1, P2, or P3 findings.

The tunnel senders reconstruct forwarding headers before dispatch. The box preserves validated chains through its app proxies and onward mesh hop; `signForwarded` signs the final outbound chain. Gate-key assignment follows hop acceptance and leaves linked requests’ existing key intact. The test’s `fromTunnel` override is restored during cleanup and does not overlap parallel tests.

Census verdicts:

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `Edge.ServeHTTP` | **Approve** | `internal/edge/edge.go:2265–2276`: validated request metadata becomes an in-memory gate key; no new filesystem, registry, or storage access. |
| `internal/edge` | **Approve** | `edge.go:1954–1993`, `homemap.go:1714–1759`: transport-scoped header trust, malformed-chain fallback, and final-chain signing preserve the existing checks. |
| `internal/gate` | **Approve** | `internal/gate/gate.go:212–219`: documentation change only; executable behavior unchanged. |

Validation limits: targeted Go tests could not start because the sandbox forbids filesystem writes. The amadan discussions were inaccessible because networking was blocked; I used the brief and local specs. `git diff --check` passed. No files changed.

**READY**