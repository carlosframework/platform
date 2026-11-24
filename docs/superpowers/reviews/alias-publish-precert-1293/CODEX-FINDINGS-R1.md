Reviewed `75964a7c6b3039c14e3e82c1fb83490f66cbc172`, diff `origin/main...HEAD`, round 1.

1. **P1 — Publishing the alias also enables uncapped handshake-driven ACME orders.**

   The new publication at [edgesfile.go:870](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/host/edgesfile.go:870) makes `KnownHost` true regardless of `dns_pointing`. Consequently, `deploymentHost` and [issuerHostPolicyAt:207](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/edge/certsync.go:207) authorize issuance.

   **Failure scenario:** a remote-home alias has its pre-issued ECDSA certificate and still points elsewhere. After publication settles, send an RSA-only ClientHello directly to the issuer. The issuer invokes autocert before the mirror fallback ([certsync.go:1607](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/edge/certsync.go:1607)). Autocert selects the absent `<host>+rsa` entry and creates an order ([autocert.go:292](/home/paulca/go/pkg/mod/golang.org/x/crypto@v0.52.0/acme/autocert/autocert.go:292)). These attempts bypass the pre-issuer’s hourly cap and backoff; failed state becomes retryable after one minute. A missing ECDSA cache entry opens the same path.

   Ordinary ECDSA handshakes also arm autocert renewal timers. Those timers bypass HostPolicy and can order when DNS-01 renewal stops supplying fresh material. The false mark protects only the warm set.

   **Fix:** distinguish permission to relay and serve cached certificates from permission to order. Serve these aliases through a cache-only path until pointing, without newly arming autocert renewal timers. Add issuer-side regressions for RSA-only hellos, cache misses and renewal eligibility, asserting no additional ACME orders.

   **Fault family:** pre-DNS publication must not bypass issuance admission and rate bounds.

2. **P2 — The expiry stamp does not establish that a usable certificate covers the alias.**

   The new gate trusts `CertExpiresAt > now`, but [hostCertExpiry:1208](/home/paulca/amadan.net/carlos/platform-alias-publish-precert-1293/internal/domains/reconcile.go:1208) selects files by name, and `certExpiry` returns the first certificate’s `NotAfter` without checking hostname coverage or a matching private key. It also counts a wildcard file without checking whether that parent remains active in the serving wildcard manager.

   **Failure scenario:** a misnamed or certificate-only PEM supplies a future stamp, or a removed wildcard configuration leaves its current PEM on disk. The alias publishes even though the serving chain cannot use that material. Remote TLS/backhaul can fail; on the issuer, finding 1 permits an attempted replacement order. Deleting material also leaves the previous stamp effective until a successful health pass and subsequent publication.

   **Fix:** derive publication readiness from validated, currently usable certificate material: matching hostname, private key and validity, plus active wildcard coverage where applicable. Add wrong-name, missing-key, inactive-wildcard and removal regressions.

   **Fault family:** certificate expiry metadata must not substitute for serving readiness.

No P3 findings.

The routing trace otherwise preserves alias resolution, refused-primary exclusions, route precedence, hub forwarding and owner checks. The timer eventually publishes expiry changes, but certificate stamping and publication each have a separate 5–6 minute cadence. Existing tests check writer output and home-map lookup; they do not exercise the complete TLS/backhaul path with a non-pointing alias.

`git diff --check` and changed-file formatting checks passed. Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. No files were edited.

The census verdicts address the root-read boundary; they do not clear the issuance findings.

| Census item | Verdict | Lines read and basis |
|---|---|---|
| `edge.go:RunWithActivatorReady` | **APPROVE** | Lines 5065–5165, especially 5156–5158. Log field access changes; no new root read or weakened root check. |
| `edgesfile.go:edgesFileWriteClaims` | **APPROVE** | Lines 645–908 and 1019–1070. Additional fields come from the existing alias listing; scope comes from operator configuration. No new tenant-selected root path, command or query. Retains `authority`, task `F,J1`. |
| `internal/edge` envelope | **APPROVE** | `dns01scope.go` 1–49; changed parser, constructor and candidate functions in `precert.go` 118–272; startup change and changed tests. Shared authorization retains the account-and-zone intersection; no added privileged I/O. |
| `internal/host` envelope | **APPROVE** | Writer changes and `edgesfile_precert_test.go` 1–141, including reached publication and asset-policy paths. Existing destination and primary/refusal checks remain; no new root read authority. |

**NOT READY**