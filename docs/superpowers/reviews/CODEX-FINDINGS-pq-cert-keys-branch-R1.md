## P1

### 1. §1, Tasks 1–2 — Wildcard renewal can introduce handshake-driven orders for imported names

**Fault family:** Certificate selection must never introduce an ACME order.

**Evidence:** `internal/edge/wildcard.go:758,1229–1230`, `internal/edge/certimport.go:142–150`, `internal/edge/certsync.go:130–135,257–270,1805–1813`, `golang.org/x/crypto@v0.62.0/acme/autocert/autocert.go:291–309,695–698`.

**Failure scenario:** A settled, pointing deployment host has a usable P-384 import, a P-256 wildcard and no exact CARLOS certificate. This overlap is possible because the console cannot see static wildcard parents (`internal/console/apidomaincert.go:488–510`) and accepts P-384 imports (`:221–234`).

Before renewal, `modernHello` accepts the wildcard. After renewal, it accepts neither the P-384 wildcard nor the import. The wildcard wrapper delegates to the import layer, `chooseCert` returns nil, and the import layer falls through to autocert. On the issuer, the pointing check permits issuance. The cache miss starts an order.

The existing whole-chain test uses a non-issuer and a P-256 wildcard (`internal/edge/certimport_test.go:1277–1308`, `internal/edge/wildcard_test.go:27–36`). The new import handshake is outside wildcard coverage (`internal/edge/edgetls_e2e_test.go:39–43,348–360`).

**Fix:** Preserve import precedence, but make exhausted selection for a covered imported name terminal. Check existing compatible exact entries without issuance and return the wildcard when nothing fits. Add a pointing-issuer regression through `edgeServerTLSConfig` covering the P-256 to P-384 renewal transition and asserting unchanged CA order counts.

## P2

### 2. §2a, §2c, Task 5 — Target preselection retains the host architecture’s build tags

**Fault family:** Every shipped target must be checked using its actual compiled source.

**Evidence:** `internal/edge/tlskex_guard_test.go:287–301,316–336,364–370`. Go 1.26.12 `go/build/build.go:333–345,1947–1977` and `internal/buildcfg/cfg.go:409–437`.

**Failure scenario:** `tlsGuardMatches` copies `build.Default` and changes `GOARCH`, leaving `ToolTags` populated for the host architecture. A shared candidate selected by an architecture feature constraint can compile on both amd64 and arm64 while the preliminary filter schedules only the amd64 load. If its selector resolves to a local field on amd64 and a TLS field on arm64, the guard misses the latter. The global `compiled` map considers the file covered.

**Fix:** Derive candidate-package membership from Go’s actual per-target file listings. Track compiled coverage per target. Add a fixture combining architecture feature tags with target-dependent field identity.

### 3. §2a, Task 5 — The coverage witness can omit compiled dependencies

**Fault family:** The guard must cover all shipped source in the guarded modules.

**Evidence:** `internal/edge/tlskex_guard_test.go:167–180,507–537,554–573`. Go 1.26.12 `cmd/go/internal/modload/search.go:103–130` and `cmd/go/internal/list/list.go:179–182`.

**Failure scenario:** The walk skips underscore-prefixed directories and `testdata`. Go’s recursive package patterns skip them too, even though explicitly imported packages there can be compiled as dependencies. Both sides of the coverage comparison can therefore omit the same production package. A replaced module returning zero packages is likewise accepted without an independent coverage check.

**Fix:** Compare the walk against the actual per-target dependency closure of shipped packages, restricted to the guarded modules. Require every expected local replacement to be accounted for. Add an explicitly imported skipped-directory fixture.

### 4. §2b, Task 6 — Repository GODEBUG checks have false negatives

**Fault family:** Repository-controlled TLS defaults and settings must be guarded.

**Evidence:** `internal/edge/tlskex_guard_test.go:852–875,919–928,957–976,993–1005`.

**Failure scenario:** The Go literal scanner skips parsing a file unless a setting name appears literally in its raw bytes, despite subsequently decoding string escapes. The configuration scanner examines physical lines independently, missing assignments whose values continue onto another line. The Makefile check also accepts `GOWORK=off` anywhere on a logical line, including a different shell command or a comment.

The current release recipes themselves are correct.

**Fix:** Inspect decoded Go literals without the unsafe raw-name prefilter. Check complete configuration assignments across continuations. Require `GOWORK=off` on the actual build command. Add negative fixtures for each form.

### 5. §1, Task 2 — Hostname validation does not exclude reserved cache names

**Fault family:** SNI-derived reads must remain within the exact-certificate namespace.

**Evidence:** `internal/edge/wildcardfit.go:35–57`, `internal/domains/claims.go:960–993`, `internal/edge/wildcard.go:518–519,952–955`, `internal/edge/certsync.go:1193–1201,1222–1226,1717–1721`.

**Failure scenario:** Some reserved cache names satisfy `NormalizeAliasHost`. With a correspondingly configured wildcard parent, the exact fallback can read a reserved entry from the raw local cache. The subsequent certificate parsing and hostname checks prevent serving account material, but the read itself violates the stated boundary.

**Fix:** Exclude `accountKeyName` and `wildcardPEMName` before accessing either source. Extend the counting-cache tests to assert zero reserved-entry reads.

### 6. §3, Task 4 — The handshake harness does not bound or join its workers

**Fault family:** Test isolation and bounded execution under hosted race CI.

**Evidence:** `internal/edge/edgetls_e2e_test.go:223–254,461–470`. The repository’s race-testing rule requires test goroutines to finish before the test ends.

**Failure scenario:** Cleanup closes the listener without joining the accept loop or outstanding handshakes. Both the dial and server handshake lack deadlines. The strict child has no deadline either. A stalled handshake can retain workers beyond cleanup or consume the shard’s entire 15-minute timeout.

**Fix:** Use bounded client and server handshake contexts, close active connections during cleanup, join the accept loop and handlers, and run the strict child with `exec.CommandContext`.

The deferred child-deadline finding should be fixed before merge.

## P3

### 7. Task 3 — The wiring test inherits wildcard configuration

**Fault family:** Reproducible test setup.

**Evidence:** `internal/edge/edgetls_test.go:13–18`, `internal/edge/wildcard.go:1031–1035,1103–1110,1131–1133`, `internal/edge/edgetls.go:76–91`.

**Failure scenario:** An environment with wildcard domains and a configured DNS provider can activate wildcard refresh against the test’s nil registry.

**Fix:** Clear the wildcard-domain and apps-domain environment variables with `t.Setenv`.

### 8. Tasks 5–6 — Hosted CI has no measured weights for the new guards

**Fault family:** CI shard balance.

**Evidence:** `internal/edge/tlskex_guard_test.go:316–337,518–527,603–627,775–791,1065–1074`, `.amadan/test-gate.sh:332–344`. The new guards have no entries in `.amadan/test-weights.tsv`.

**Failure scenario:** The source fixtures schedule 54 target-specific package loads. The GODEBUG tests schedule 36 target listings, alongside six coverage listings. The shard allocator initially assigns each top-level test only 0.05 seconds. The race gate repeats this work.

**Fix:** Measure the first hosted run and refresh the weights if these tests materially skew the shards.

## Remaining checks

- **Key curves and renewal:** Correct. Existing P-256 wildcards remain available until ordinary renewal. A successful renewal persists a fresh P-384 key before switching the in-memory certificate. Existing account keys are preserved. Pre-issued exact names stay P-256 (`wildcard.go:384–388,757–786,830,970–1004`, `precert.go:222–229`).
- **Selection:** The ordinary non-import path implements the approved lazy ordering, validates candidate names and dates, preserves ALPN-01 precedence and retains devbox behavior.
- **Extraction:** Comparing the original block directly with `edgetls.go` confirms the intended move, client injection, local variable declaration and exact-lookup wiring.
- **End-to-end tests:** The negotiated-group table, strict authentication control, per-host expectations and mirror agreement exercise the intended production chain. Finding 1 identifies the missing overlap case.
- **Deferred findings:** The zero-package coverage issue and child deadline require fixes above. The remaining deferred items can stay on the follow-up list. The no-memo ruling stands.

**Verification:** Confirmed the requested tip and merge base. `git diff --check` and formatting checks passed. Targeted Go tests could not run because the sandbox refused temporary build writes and both escalation requests failed. No files were edited. No full suites or race tests were run.

**NOT READY**