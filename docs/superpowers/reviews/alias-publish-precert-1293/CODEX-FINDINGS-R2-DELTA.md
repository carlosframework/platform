**R2 fix check at `ce92e0db`: both P2s resolved. No new P1 or P2 found in the delta.** This is not a new review round.

- **P2 cache directory — resolved.** Startup passes the effective cache through `edgesFileLoop` to the writer. Tests cover configured-only certificates and stale default-only certificates (`agent.go:1156,4037–4059,4584`; `edgesfile.go:866–880,1313–1338`; `edgesfile_precert_test.go:218–277`).
- **P2 regression coverage — resolved.** The composed mirror/autocert test exercises ECDSA, RSA-only hellos and cache misses, checks zero accounts/orders, and checks that the cached ECDSA entry never reaches autocert’s renewal-registering load. The backhaul test verifies the served certificate and home-app response (`alias_prepoint_e2e_test.go:20–104`).

Census verdicts for the requested card at `ce92e0db`; unchanged R2 approvals carry forward. Paths below are under `internal/`.

| Unit or envelope | Verdict | Lines read and basis |
|---|---|---|
| `runAgent` | **APPROVE** | `host/agent.go:1130–1159`: passes operator-derived cache configuration; retains `authority / B,C,D,F`. |
| `edgesFileWriteClaims` | **APPROVE** | `host/edgesfile.go:649–918`: configured cache replaces the hardcoded default; scope, served-primary and ownership checks remain. Retains `authority / F,J1`. |
| `edgeAcmeDir` — new | **APPROVE** | `host/agent.go:4037–4059`: operator flag/environment path computation; accepts `legacy / accepted-legacy`. |
| `domainsTickConfig` — quiet | **APPROVE** | `host/agent.go:4089–4148`: path literals move to `edgeAcmeDir`; no remaining direct census read sites. Quiet retirement is appropriate. |
| `UsablePerHostCert` | **APPROVE** | `domains/certusable.go:26–55`; `domains/claims.go:965–979`: hostname validation and bounded certificate parsing unchanged from R2; accepts `legacy / accepted-legacy`. |
| `RunWithActivatorReady` | **APPROVE** | `edge/edge.go:5060–5165`: log-field change only; existing reads and startup authority unchanged. |
| `internal/domains` envelope | **APPROVE** | `certusable.go:1–55`; `certusable_test.go:1–26`; validator above. No delta since R2. |
| `internal/edge` envelope | **APPROVE** | `alias_prepoint_e2e_test.go:1–104`; reached `certsync.go:210–229,1603–1642`, `backhaul_e2e_test.go:409–449,532–591`. Delta adds tests only; production authority unchanged. |
| `internal/host` envelope | **APPROVE** | Agent/writer ranges above; `edgesfile_precert_test.go:218–277`; `fleet_secrets_key_test.go:306–309`. Cache wiring preserves publication guards and adds no root authority. |

`git diff --check` passed. Targeted tests could not start because the read-only sandbox denied Go’s work-directory creation. No files were edited.