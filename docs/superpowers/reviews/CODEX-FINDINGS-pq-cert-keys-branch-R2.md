## Round 1 findings

| Finding | Status | Verification |
|---|---|---|
| P1 #1 — Handshake-driven orders | Resolved | Covered imports now terminate at the wildcard when selection fails (`certimport.go:156–160`). A separate compatibility regression is listed below. |
| P2 #2 — Architecture feature tags | Resolved | Per-target `GoFiles` determine candidate membership and each target's load is checked separately (`tlskex_guard_test.go:484–549`). |
| P2 #3 — Dependency coverage | Resolved | Dependency listings recover skipped directories and check replacement-module participation (`tlskex_guard_test.go:253–280,748–781`). |
| P2 #4 — Repository GODEBUG checks | Partly resolved | Decoded literals and the reported fixtures are covered. Two configuration cases remain. |
| P2 #5 — Reserved cache names | Resolved | Both candidate keys are checked before either source is accessed (`wildcardfit.go:39–46`). |
| P2 #6 — Handshake harness | Partly resolved | Workers are joined and the child has a deadline. The server deadline does not bound autocert's work. |

## P1

### 1. §1, Tasks 2 and 4 — Covered imports can lose a working local exact certificate

**Fault family** — An ordinary covered handshake must receive a compatible certificate whenever one already exists on the box.

**Evidence** — `internal/edge/certimport.go:137–162`, `wildcard.go:1232–1234`, `wildcardfit.go:47–69`, `certsync.go:326–338,1704–1709,1805–1824,1958–1978`. Spec §1, lines 178–180.

**Failure scenario** — A covered deployment name has a P-384 import and a P-256 wildcard. A compatible P-256 exact certificate exists on disk, but the mirror snapshot lacks it or holds an expired copy. This is a supported state because publishing writes locally first and a bucket failure leaves that copy live.

After wildcard renewal to P-384, `modernHello` accepts neither the wildcard nor the import. The outer wrapper delegates before reaching `exactFor`. The import layer considers only the wildcard and snapshot entries, then immediately returns the incompatible wildcard.

The previous inner chain could serve that local certificate. The new terminal return prevents it. TLS 1.3 consequently fails at signature selection (`crypto/tls/handshake_server_tls13.go:491–505`, `auth.go:203–209`, Go 1.26.12).

The new regression test explicitly excludes exact entries (`edgetls_e2e_test.go:539–545`).

**Fix** — Preserve the controller's terminal wildcard ruling. Include the validated, lazy local exact candidates in covered-import selection before declaring that nothing fits. Reuse `exactFor` without entering autocert or introducing a memo. Extend the production-chain regression with a disk-only P-256 entry and a stale snapshot, checking the selected leaf, compatibility and unchanged order count. Cover disk-only RSA as well.

## P2

### 2. §2b, Task 6 — Repository configuration checks still accept effective overrides

**Fault family** — Repository-controlled TLS settings and workspace selection must match the guarded builds.

**Evidence** — `internal/edge/tlskex_guard_test.go:1195–1213,1233–1243,1336–1343`.

**Failure scenarios**

- The Makefile check accepts `GOWORK=off GOWORK=auto go build .` because it tests membership anywhere in the assignment prefix. The shell supplies `auto` to the process.
- The continuation scanner inserts a newline while retaining the backslash. A shell assignment split within the setting name, as below, produces `tlsmlkem=0` at execution but escapes the substring check.

```sh
GODEBUG=tlsml\
kem=0
```

I verified both shell interpretations locally. The current release recipes themselves are correct.

**Fix** — Require a single effective `GOWORK=off` assignment on each build command. Normalize shell backslash-newline continuations before matching assignment names and values. Add negative fixtures for both cases.

### 3. §3, Task 4 — The server's ten-second deadline does not bound autocert

**Fault family** — Handshake tests must terminate predictably and join their workers under hosted race CI.

**Evidence** — `internal/edge/edgetls_e2e_test.go:202,321–328,349–353`, `golang.org/x/crypto@v0.62.0/acme/autocert/autocert.go:272–275,292–309`, Go 1.26.12 `crypto/tls/conn.go:1536–1547,1562`.

**Failure scenario** — The fix report's statement that autocert uses the hello context is incorrect (`pq-cert-keys-fix-wave-R1-report.md:42–45`). Autocert creates a separate five-minute background context. Handshake cancellation closes the connection, but a synchronous certificate callback can continue running. An unintended order against a stalled or repeatedly failing fake CA can therefore hold cleanup at `wg.Wait()` well past ten seconds.

**Fix** — Bound the injected test ACME client's HTTP requests and disable retries for these handshake tests, or use a counting transport that immediately rejects unexpected issuance attempts. Keep the existing worker joins and child deadline.

## P3

### 4. Tasks 5–6 — Hosted shard weights remain outstanding

**Fault family** — CI shard balance.

**Evidence** — `.amadan/test-gate.sh:332–344`, `.amadan/test-weights.tsv`, `tlskex_guard_test.go:373–411,802–932,1388–1503`.

The new guards still receive the default 0.05-second allocation. The listing cache is process-local, so separate shards cannot share it.

**Fix** — Retain the controller's decision to measure the first hosted run and refresh weights where necessary. This does not block merge.

## Remaining checks

- **Keys and renewal** — P-384 wildcard and fresh DNS-01 account keys are correct. Stored account keys remain unchanged. Exact pre-issuance stays P-256. Existing wildcards remain available through ordinary renewal, with persistence preceding the in-memory swap (`wildcard.go:384–388,594–665,757–786,830,970–1005`, `precert.go:222–229`).
- **Selection and extraction** — ALPN precedence, ordinary exact fallback, hostname validation, reserved-key exclusions and devbox behavior are preserved. Direct comparison with the original inline block confirms the intended extraction and wiring.
- **Guards** — The broader module-pattern listings are an acceptable superset of the shipped dependency closure. Listing failures, JSON errors and package-loading errors are fatal. I found no additional target-membership or field-identity defect.
- **End-to-end tests** — The negotiated-group table, strict authentication control, per-host table and mirror agreement exercise the intended paths. Finding 1 identifies the missing overlap case.
- **Deferred items** — R1 P3 #7 is resolved. No other deferred minor item requires a pre-merge fix beyond the findings above.

The repository-configuration and harness findings recur from R1. Under stopping rule 2, I recommend enforcing each invariant in one place with regression fixtures before another fix cycle.

## Census re-verdict

Reviewed at `bd26a7f6efa9765a5711bb54e66497cfe3bddfd3` against merge base `08386e72d`.

| Unit or envelope | Verdict | Reason and evidence |
|---|---|---|
| `RunWithActivatorReady` | Approve | `edge.go:5941–5959,6104–6137,6159–6179`. All five direct read sites unchanged. Existing legacy disposition remains correct. |
| `edgeServerTLSConfig` | Approve | `edgetls.go:26–147`. Preserves issuance gates, wrapper construction, warm registration and production client selection. |
| `wildcardManager.obtain` | Approve | `wildcard.go:757–777`. Coverage validation retained. Same single wildcard PEM write. |
| `wildcardKeyCurve`, `preIssueKeyCurve` | Approve | `wildcard.go:779–786`. No external reads or writes. |
| `dns01Order`, `dns01OrderFunc` | Approve | `wildcard.go:797–850`, `precert.go:222–230`. Curve parameter changes key generation only. |
| `dns01AccountKey` | Approve | `wildcard.go:970–1005`. Fixed cache key, existing-key handling and genuine-miss requirement preserved. |
| Wildcard wrappers | Approve | `wildcard.go:1193–1255`. No new issuance authority. |
| `exactFit`, `exactFor` | Approve | `wildcardfit.go:12–72`, `domains/claims.go:966–994`, `certsync.go:1222–1226,1717–1721,1838–1844`. Canonical, bounded names and reserved-key refusals precede reads. At most two local entries. |
| `certMirror.wrapImported` | Approve | `certimport.go:132–164`. Terminal fallback adds no read or authority. The compatibility defect in finding 1 remains a separate merge blocker. |
| `internal/edge` envelope | Approve | Independently recomputed the 155-file Linux envelope digest `735b4481…`, declaration digest, legacy fingerprint and chain seals through `8e5e7b15…`. All match the proposed overlay and chain lines 434–435. |
| 9B8 `wildcardManager.obtain` | Approve | `plan9_b8_census_test.go:785–786`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest matches. Still `nonrecord`, `sel:Put`. |
| 9B8 `dns01AccountKey` | Approve | `plan9_b8_census_test.go:787–788`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest matches. Same classification and write site. |
| 9B8 inventory layer | Approve | `pq_cert_keys_census_test.go:17–33`, `plan9_b8_census_test.go:360–372`. Only the two reviewed digests change. |
| Remaining production diff | Approve | `Makefile:26,30,47`, `internal/sourceguardtest/sourceguardtest.go:25–118`. No additional root authority or production storage access. |

CENSUS APPROVED

**Verification limitations** — `git diff --check` and Go 1.26.12 formatting checks passed. The sandbox refused Go's temporary build directory and both escalation requests failed, so I could not independently execute the targeted tests. No files were edited, no agents were spawned, and no full suites or race tests were run.

**NOT READY**