## Round 2 findings

| Finding | Status | Verification |
|---|---|---|
| P1 #1 — Covered imports lose compatible local certificates | Resolved | Both layers use `coveredCert` and the same disk-backed `exactFor` (`edgetls.go:63–88`, `certimport.go:157–159`, `wildcardfit.go:94–107`). Regression cases cover all three reported states (`edgetls_e2e_test.go:659–760`). |
| P2 #2 — Repository configuration overrides | Partly resolved | Both reported examples are refused. Two gaps remain in the replacement guard. |
| P2 #3 — Unbounded handshake ACME requests | Resolved | The counting transport immediately rejects requests, and cleanup checks the count after joining handlers (`edgetls_e2e_test.go:208–259,365–413,903`). |

## P1

### 1. §1, Tasks 2 and 4 — A covered handshake can still enter autocert when an import disappears

**Fault family** — Covered-name selection must be terminal and must never initiate issuance.

**Evidence** — `internal/edge/edgetls.go:63–72,88`, `wildcard.go:1231–1237`, `certimport.go:82–92,145–159`, `certsync.go:130–135,235–270,1049–1058,1187–1191,1805–1813`. `golang.org/x/crypto@v0.62.0/acme/autocert/autocert.go:291–309,695–698`.

**Failure scenario**

1. A settled deployment host has a valid wildcard, a usable import and no exact CARLOS certificate.
2. The wildcard wrapper calls `imported(name)`, which observes the usable import and delegates before checking wildcard coverage.
3. The mirror publishes a snapshot withdrawing the import. Alternatively, the import crosses its expiry time.
4. `wrapImported` obtains a fresh snapshot and timestamp. It finds no usable import and calls `inner` at `certimport.go:150`, before reaching the new `coveredCert` call.
5. On the issuer, the mirror calls autocert. The withdrawn import no longer prevents issuance, and the cache miss can start an order.

The two observations are individually synchronized, but nothing makes them one selection decision. The new invariant test holds the import state constant throughout each case (`wildcardfit_test.go:706–758`).

This timing window predates the branch. It remains relevant because Paul's R2 ruling explicitly requires covered-name selection never to enter autocert, and the new shared selector does not govern this path.

**Fix** — Make wildcard coverage decisive before the import layer's early delegation. For a covered name, call `coveredCert` with the currently eligible import or nil. Preserve the ALPN exception and existing uncovered-name behavior. Add a deterministic regression that withdraws the import between the outer predicate and inner selection, asserting the wildcard result and zero inner calls.

**Round 3 stopping rule** — There is one P1 cause, the separate observations of import eligibility. Refusing delegation to autocert up front for covered names removes it. Cutting import support would also remove the overlap, at unnecessary compatibility cost. I recommend the former. A fourth review round requires Paul's approval.

## P2

### 2. §2b, Task 6 — The release guard accepts an additional unguarded build

**Fault family** — Every release build must use the workspace configuration that the guard checks.

**Evidence** — `internal/edge/tlskex_guard_test.go:1143–1186`, `docs/superpowers/plans/2026-12-21-pq-cert-keys.md:427–432`.

**Failure scenario** — The replacement scanner records a boolean when it finds one compliant build line. Subsequent lines containing no `GOWORK` token are ignored. Consequently this recipe passes its check:

```makefile
build:
	CGO_ENABLED=0 GOWORK=off go build -o helper ./cmd/helper
	go build -o carlos .
```

The second command can build the shipped binary using an enclosing workspace. The previous scanner refused individual build commands missing `GOWORK=off`.

**Fix** — Retain the exact-prefix ruling. Refuse additional `go build` occurrences outside the approved prefix, including a second occurrence on an otherwise accepted line. Add fixtures for both forms. This requires no shell parser.

### 3. §2b, Task 6 — The `UnsetEnvironment` exception applies outside systemd units

**Fault family** — Repository-controlled GODEBUG assignments must be refused up front.

**Evidence** — `internal/edge/tlskex_guard_test.go:1127–1132,1221–1226`, `internal/host/units/carlos-demo-build@.service:29`.

**Failure scenario** — The scanner exempts every trimmed line beginning `UnsetEnvironment=` across all three directories. In an `.amadan` shell script, that prefix can be an ordinary environment assignment alongside a `GODEBUG` assignment.

I verified locally that `UnsetEnvironment= GODEBUG=http2debug=1 printenv GODEBUG` prints `http2debug=1`. The scanner accepts that line.

**Fix** — Restrict the exception to recognized systemd unit files and genuine unset directives. The existing unit's line can be explicitly allowed. Add a negative shell-script fixture.

## P3

### 4. Tasks 5 and 6 — Hosted shard weights remain outstanding

**Fault family** — CI shard balance.

**Evidence** — `.amadan/test-gate.sh:332–344`, `.amadan/test-weights.tsv`, `internal/edge/tlskex_guard_test.go:373–411`.

The new guards receive the default 0.05-second allocation. The listing cache is process-local, so separate shards cannot share it.

**Fix** — Keep the existing decision to measure the first hosted run and refresh weights as necessary. This does not block merge.

### 5. Tasks 3 and 4 — Test-client comments describe the previous mechanism

**Fault family** — Test documentation accuracy.

**Evidence** — `internal/edge/edgetls.go:24–25`, `edgetls_e2e_test.go:849–851,901–903`.

The comments describe a dead directory. The handshake harness now uses a live fake directory URL with a refusing transport.

**Fix** — Update the comments to describe the transport and its counting assertion.

## Remaining checks

- **Keys and renewal** — Existing wildcard certificates retain their current keys until renewal. Renewal generates a fresh P-384 key and persists the certificate before replacing the in-memory entry. Stored DNS-01 account keys remain unchanged. Exact pre-issuance stays P-256 (`wildcard.go:384–388,594–665,757–786,830,970–1005`, `precert.go:222–229`).
- **Selection** — The stable-state selection order, ALPN exception, hostname verification, reserved-key exclusions and lazy disk reads follow the rulings. Finding 1 concerns the transition between states.
- **Source guards** — Per-target membership, field identity, replacement-module coverage and tool-error handling remain intact. Independently listed all six targets using Go 1.26.12, `CGO_ENABLED=0` and `GOWORK=off`. Each returned 19 main packages with no prohibited built-in TLS GODEBUG setting.
- **Release recipes** — GNU Make environment probes confirmed the ordinary builds inherit their requested targets and the media binary retains linux/arm64 and go1.26.12 despite conflicting command-line overrides. The linker flags, output paths and trimming settings are preserved.
- **End-to-end tests** — The negotiated-group table, strict authentication control, per-host table, mirror agreement and disk-only overlap cases exercise the intended mechanisms. The refusing transport closes the reported ACME timeout gap.
- **Extraction** — The original inline block and `edgeServerTLSConfig` preserve production client selection, warm callback capture, issuance gates and startup registration.
- **Deferred minor findings** — No additional deferred item requires a pre-merge fix.

## Census re-verdict

Reviewed tip `9b546c56cf7138ae361552fd6bd850373ea2a18f` against merge base `08386e72d`.

| Unit or envelope | Verdict | Reason and evidence |
|---|---|---|
| `RunWithActivatorReady` | Approve | `edge.go:5941–5959,6104–6137,6159–6179`. The five direct read sites and legacy disposition remain unchanged. |
| `edgeServerTLSConfig` | Approve | `edgetls.go:26–149`. Preserves issuance authority and the raw local cache handle. |
| `wildcardManager.obtain` | Approve | `wildcard.go:757–777`. Coverage validation remains. One existing wildcard PEM write. |
| `wildcardKeyCurve`, `preIssueKeyCurve` | Approve | `wildcard.go:779–786`. No external reads or writes. |
| `dns01Order`, `dns01OrderFunc` | Approve | `wildcard.go:797–850`, `precert.go:222–230`. Curve selection changes key generation only. |
| `dns01AccountKey` | Approve | `wildcard.go:970–1005`. Fixed cache key, serialized access and genuine-miss requirement preserved. |
| `wrapGetCertificate`, `wrapGetCertificateImports` | Approve | `wildcard.go:1193–1247`. No expanded issuance authority relative to main. Finding 1 remains a separate selection defect. |
| `exactFit`, `exactFor` | Approve | `wildcardfit.go:12–72`, `certsync.go:1222–1226,1717–1721,1838–1844`, `domains/claims.go:966–994`. Canonical, bounded names and reserved-key refusals precede at most two local reads. |
| `coveredCert` | Approve | `wildcardfit.go:94–107`. Uses existing candidates and the validated lookup. No independent storage access or issuance. |
| `certMirror.wrapImported` | Approve | `certimport.go:137–168`. Reuses the same bounded exact lookup. No new authority or write. |
| `internal/edge` envelope | Approve | Independently recomputed the 155-file Linux envelope digest `0bd1d35c…`, declaration digest, legacy fingerprint and chain seals through `771cce1f…`. All match the proposed overlay and chain lines 434–435. |
| 9B8 `wildcardManager.obtain` | Approve | `plan9_b8_census_test.go:785–786`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest matches. Remains `nonrecord`, `sel:Put`. |
| 9B8 `dns01AccountKey` | Approve | `plan9_b8_census_test.go:787–788`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest matches. Same classification and write site. |
| 9B8 inventory layer | Approve | `pq_cert_keys_census_test.go:17–33`, `plan9_b8_census_test.go:360–372`. Only the two reviewed digests change. |
| Remaining production diff | Approve | `Makefile:25–60`, `internal/sourceguardtest/sourceguardtest.go:25–118`. No additional root authority or production storage access. |

CENSUS APPROVED

**Verification limitations** — `git diff --check` and Go 1.26.12 formatting checks passed. The read-only sandbox prevented targeted Go tests from creating their build directory, and the escalation request failed. I could independently verify the census digests and target listings, but could not execute the handshake or guard tests. No files were edited, no agents were spawned, and no full suites or race tests were run.

**NOT READY**