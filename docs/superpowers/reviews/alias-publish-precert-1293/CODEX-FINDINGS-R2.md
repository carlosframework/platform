R1 P1 — **Resolved:** remote, non-pointing aliases are refused before autocert’s cache load, order creation or renewal registration.
R1 P2 — **Partly resolved:** certificate contents and removal are checked, but readiness can be checked against the wrong cache directory.

No new P1 findings.

1. **P2 — Publication ignores the configured certificate cache.**

   [edgesfile.go:863](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/host/edgesfile.go:863) always derives `$CARLOS_DATA_DIR/acme`. The edge honors `-acme-cache`, and the domain sweep explicitly receives that override at [agent.go:4571](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/host/agent.go:4571).

   **Failure scenario:** a usable pre-issued certificate exists only in the configured cache. Publication still withholds its alias, preserving the original post-switch delay. Conversely, a valid certificate left in the default directory can pass readiness even when neither the active cache nor mirror can serve it.

   **Fix:** pass the effective serving-cache directory to the writer. Test both a certificate present only in the configured directory and stale material present only in the default directory.

   **Fault family:** publication readiness must reflect the certificate material actually available for serving.

2. **P2 — The issuer regression does not exercise the behavior it claims to prove.**

   [homemap_dnspointing_test.go:148](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/edge/homemap_dnspointing_test.go:148) calls HostPolicy directly. It creates no ClientHello, autocert manager, certificate cache or ACME order counter. The adjacent relay test checks map lookup, without sending a request.

   **Failure scenario:** broken mirror fallback or TLS/backhaul wiring could leave these tests green while pre-issued aliases fail handshakes or requests. The requested RSA-only, cache-miss and renewal-registration regressions remain unverified.

   **Fix:** exercise the composed certificate path with cached ECDSA, RSA-only and missing-cache cases; assert zero orders and no autocert cache load for refused aliases. Add a remote-to-home request using the published false-marked alias and its pre-issued certificate.

   **Fault family:** tests must cover the issuance and serving boundary, beyond its policy predicate.

No P3 findings.

The readiness invariant has findings in both R1 and R2. Under stopping rule 2, the choices are an upfront refusal for unsupported cache configurations, cutting early publication, or enforcing one shared cache/readiness source with a guard test. I recommend the shared source. This round has no P1; do not reopen review after the P2 fixes, apart from the required census and newly changed security-behavior checks.

Census verdicts for `69ec96c1057aa8ff9f393beb723cb4fb0404861b`:

| Item | Verdict | Lines read and basis |
|---|---|---|
| `domains.UsablePerHostCert` | **APPROVE** | `certusable.go` 26–54; `claims.go` 970–979; `carlos-edge.service` 41–50. Hostname-constrained, bounded certificate parsing in the agent process; no added root execution or authority. Accept `legacy / accepted-legacy`. |
| `edge.RunWithActivatorReady` | **APPROVE** | `edge.go` 5060–5165, especially 5156–5158. Log-field access changes; existing read sites and startup authority remain unchanged. |
| `host.edgesFileWriteClaims` | **APPROVE** | `edgesfile.go` 646–919, 1010–1168; `agent.go` 1137–1156. Retains served-primary, refusal and ownership checks. Scoped certificate inspection affects publication, without granting root authority. Retains `authority / F,J1`. |
| `internal/domains` envelope | **APPROVE** | `certusable.go` 1–55; `certusable_test.go` 1–26; reached hostname validator. No additional privileged operation. |
| `internal/edge` envelope | **APPROVE** | `dns01scope.go` 1–49; `precert.go` 118–272; `certsync.go` 104–229; `homemap.go` 1031–1106, 1420–1438; startup and changed tests. Account-and-zone intersection remains; the new policy narrows issuance admission. |
| `internal/host` envelope | **APPROVE** | Writer ranges above; `edgesfile_precert_test.go` 1–216; reached asset-policy and scheduling paths. Existing publication destination and authority checks remain. |

`git diff --check` and changed-file formatting checks passed. Targeted tests could not start: Go attempted to update `go.mod`, which the read-only sandbox refused. No files were edited, no subagents were spawned, and no full suites ran.

**READY AFTER FIXES**