# Fix wave R2: pq-cert-keys, Paul's rulings after branch round 2

Base tip 71a370970. Four commits:

| commit | ruling |
|---|---|
| b0be472ed | 1. covered-name selection in one place (Astra R2 P1) |
| 1e1f140c7 | 2. repository config refused up front (Astra R2 P2 #2) |
| 747487213 | 3. handshake harness refused up front (Astra R2 P2 #3) |
| (this commit) | census re-proposal and this report |

R2 P3 #4 (CI shard weights) was not touched, as in R1.

Line numbers below are at the tip of this wave.

## Ruling 1: one covered-name selection

**What changed**

- `internal/edge/wildcardfit.go:94` adds `coveredCert(hello, name, now, wild, exact, imp)`. In order, it returns:
  1. `wild`, when `usableAt` and `hello.SupportsCertificate` accept it;
  2. `exact(hello, name, now)` when `exact` is non-nil (the unchanged `exactFor` at `wildcardfit.go:34`: snapshot `<host>`, local `<host>`, snapshot `<host>+rsa`, local `<host>+rsa`, lazily, with the canonical-name and reserved-key refusals and no memo);
  3. `imp`, when usable and accepted;
  4. `wild`.

  It makes no reads beyond what `exact` reads, and it does not call `inner`.
- `internal/edge/wildcard.go:1245`: `wrapGetCertificateImports` answers a covered name that it does not pass down with `coveredCert(hello, name, time.Now(), c, exact, nil)`. With `exact == nil` it still returns the wildcard directly, as before. ALPN-01 hellos and imported names still go to `inner` first.
- `internal/edge/certimport.go:137`: `wrapImported` takes a fourth parameter, `exact exactFit`. If it is nil, the function uses `exactFor(m, nil)` (line 139), the snapshot-only lookup. That is the same set of entries the old `chooseCert` call read, `snap.certs[name]` and `snap.certs[name+"+rsa"]`.
  - A covered name, meaning `wildcard(name)` is non-nil, returns `coveredCert(..., wild, exact, imp)` (line 159). The answer is terminal.
  - An uncovered imported name keeps `chooseCert` over the snapshot entries, then the import, then `inner` (line 162 onward).
- `internal/edge/edgetls.go:63` builds `exact := exactFor(mirror, localCerts)` once. It hands that to both `wrapImported` (line 71) and `wrapGetCertificateImports` (line 88).
- Doc comments on `wrapGetCertificateImports`, `wrapImported`, `coveredCert` and the `edgeServerTLSConfig` wiring now state the invariant and say it lives in `coveredCert`.
- Existing callers of `wrapImported` in tests pass `nil` for the new parameter: `certimport_test.go` (4 calls) and `certimport_e2e_test.go` (1 call).

**One behaviour difference with `exact == nil` on a covered imported name.** Before, the order was: snapshot `<host>`, snapshot `+rsa`, import, wildcard. Now `exactFor(m, nil)` refuses non-canonical and reserved names before reading the snapshot. A name that has an import and is a deployment host is already a hostname, so this is not expected to matter. No test changed because of it.

**Pinning tests**

- `TestEdgeTLSCoveredImportKeepsLocalExact` (`edgetls_e2e_test.go:659`) runs through the production `edgeServerTLSConfig` chain, using the Task 4 harness with `pqSeed{wildcardP256: true, coveredImport: true}` (P-384 import for `impw.pq.example.com`, published home and pointing). It has three subtests:
  - P-256 exact entry on disk only (`b.local.Put`, the raw DirCache), with the bucket and snapshot holding none;
  - the same, with an expired P-256 copy in the bucket, and so in the snapshot;
  - RSA `<host>+rsa` on disk only, with `rsaOnlyHello`.

  Each subtest:
  - asserts the premise that the issuer's HostPolicy allows the name;
  - after every mirror refresh, asserts that the snapshot holds no usable entry (and does hold the expired one, in the expired case);
  - with the P-256 wildcard, checks the served leaf: the wildcard for `modernHello`, the RSA disk leaf for `rsaOnlyHello`;
  - renews the wildcard to P-384 and refreshes the mirror;
  - asserts that the hello supports neither the import nor the served P-384 wildcard;
  - asserts that the disk leaf is served.

  Every lookup asserts the exact leaf, `SupportsCertificate == nil`, and an unchanged CA order count. Since ruling 3, it also asserts zero refused ACME requests.
- `TestCoveredSelectOneAnswer` (`wildcardfit_test.go:628`) covers 3 hellos (default, modern, rsaOnly) x 7 exact-entry states x 3 import states (none, P-384, RSA). The exact-entry states are:
  - none;
  - snapshot P-256;
  - disk P-256;
  - expired snapshot plus disk P-256;
  - disk expired P-256;
  - disk RSA;
  - snapshot RSA plus disk P-256.

  Each state gets a fresh fit fixture: a P-384 wildcard from the fake CA, a mirror and a counting local cache. A test-side oracle writes out the ruled order over the known certificates. For every case, the test requires these to equal the oracle:
  - `coveredCert` itself;
  - the wildcard layer alone (no import passed down);
  - the import layer alone (`wrapImported` with `w.certFor` and the same `exactFor`);
  - the whole chain (wildcard layer over import layer).

  Where the import does not decide the answer, the wildcard layer and the import layer must agree. `inner` must never be reached.

**Before and after**

- At 71a370970 (production code and the other test files checked out at 71a370970, only the new e2e test laid over them):

  ```
  --- FAIL: TestEdgeTLSCoveredImportKeepsLocalExact
      --- FAIL: .../P-256_on_disk,_snapshot_missing
          P-384 wildcard: served ECDSA P-384 (serial ...), want ECDSA P-256 (serial ...)
      --- FAIL: .../P-256_on_disk,_snapshot_expired
          P-384 wildcard: served ECDSA P-384 (serial ...), want ECDSA P-256 (serial ...)
      --- FAIL: .../RSA_on_disk,_snapshot_missing
          P-256 wildcard: served ECDSA P-256 (serial ...), want RSA (serial ...)
  ```
- After: all three subtests pass in 0.68 s.
- Mutation check on `TestCoveredSelectOneAnswer`: I changed `wrapImported` to pass `exactFor(m, nil)` instead of its `exact`, so the import layer read the snapshot only. The test then failed in every disk-only state with an import ("import layer served X, the ruled order says Y"). I reverted the mutation.

## Ruling 2: repository config refused up front

All of this is in `internal/edge/tlskex_guard_test.go`, plus the Makefile.

**Deleted:** `tlsGodebugCommands` (the shell word splitter), `tlsGodebugGoBuild`, `tlsGodebugAssignments` (the continuation, heredoc and indentation reader), the regexps `tlsGodebugAssign`, `tlsGodebugEnvWord` and `tlsGodebugHeredoc`, and the backslash-joining loop in check 3.

**Check 5, files:** `tlsGodebugConfigDirs` (line 1132) lists `internal/host/units`, `infra` and `.amadan`. Any line in a file under them that contains `GODEBUG` is refused (line 1224), whatever the value, unless the line, trimmed, starts with `UnsetEnvironment=`.

This is a little broader than "assigns": a comment naming GODEBUG in those directories is refused too. The tree has none. The only GODEBUG line there is the `UnsetEnvironment=` line in `internal/host/units/carlos-demo-build@.service:29`.

**Check 3, Makefile:** `tlsGodebugMakefileFindings` (line 1143), with `tlsGodebugBuildPrefix = "CGO_ENABLED=0 GOWORK=off go build"` (line 1121).

- A line counts for a release recipe (`build`, `build-console`, `media-image-binary`) only when all of these hold:
  - it is a tab-led recipe line under that target;
  - after leading whitespace and an optional `@`, it equals the prefix or starts with the prefix plus a space;
  - `GOWORK` occurs on it exactly once;
  - the previous line does not end in a backslash.
- Every other line containing `GOWORK` is refused. So is a release recipe with no counting line.
- Target tracking:
  - a rule line (matched by the existing `tlsGodebugTarget`, with no `=` after the colon) starts a recipe;
  - any other non-blank, non-comment, non-tab line ends one, including target-specific variable lines;
  - blank and comment lines do not end a recipe.

**Makefile change, needed for the real tree to pass:** the three release lines used to start `CGO_ENABLED=0 GOWORK=off GOOS=$(GOOS) ...` and `GOTOOLCHAIN=$(MEDIA_IMAGE_GO) CGO_ENABLED=0 ...`, which do not start with the exact prefix. They now start with it (Makefile:34, 38, 60). The other settings come from exported target-specific variables:

- `build build-console: export GOOS := $(GOOS)` and the same for GOARCH (Makefile:30-31);
- `media-image-binary: override export GOTOOLCHAIN = $(MEDIA_IMAGE_GO)`, and `GOOS := linux`, `GOARCH := arm64` (Makefile:55-57). `override` keeps a command-line GOOS or GOARCH from retargeting it, as the old literal prefix did.

The Makefile comment above them avoids the word GOWORK, because the guard refuses it on any other line.

I checked the environment `go` receives, using a stub `go` on PATH that prints its environment, on the real Makefile:

```
make build                                    -> CGO_ENABLED=0 GOARCH= GOOS= GOWORK=off
make build GOOS=darwin GOARCH=arm64           -> GOARCH=arm64 GOOS=darwin
make build-console GOOS=linux GOARCH=amd64    -> GOARCH=amd64 GOOS=linux
GOOS=windows make build                       -> GOOS=windows
make media-image-binary                       -> GOARCH=arm64 GOOS=linux GOTOOLCHAIN=go1.26.12 GOWORK=off
make media-image-binary GOOS=darwin GOARCH=amd64 GOTOOLCHAIN=x
                                              -> GOARCH=arm64 GOOS=linux GOTOOLCHAIN=go1.26.12
```

The empty-GOOS case exports `GOOS=` (empty), as the old `GOOS=$(GOOS)` prefix did.

**Fixtures** (the `repofiles` subtest, line 1391)

The clean tree has:

- a Makefile with the three recipes, including an `@` prefix, a comment between a rule and its recipe, a blank line inside a recipe, and target-specific variable lines;
- a unit file whose only GODEBUG line is `UnsetEnvironment=`;
- a YAML `NOTE:` key that mentions a setting.

It is not refused.

The refused tree adds 22 expected refusals, all found, and the count matches:

- Makefile:
  - top-level `export GOWORK := auto`;
  - `build`: the prefix line continues an `echo \` line;
  - `build-console`: `CGO_ENABLED=0 GOWORK=off GOWORK=auto go build`;
  - `media-image-binary`: `GOWORK=off CGO_ENABLED=0 go build` (the recipe has no line with the exact prefix), plus a prefix line followed by `&& GOWORK=auto go build`;
  - `split` (`GOWORK=off true; go build`);
  - `commented` (`# GOWORK=off`);
  - `other` (the exact prefix outside a release recipe);
  - the three "recipe ... has no line starting" refusals;
  - the existing runtime.godebugDefault cases.
- Units and config:
  - `internal/host/units/split.service`: `Environment=GODEBUG=tlsml\` then `kem=0`;
  - `internal/host/units/plain.service`: `Environment=GODEBUG=http2debug=1`;
  - `infra/plain.tf`: `"GODEBUG" = "http2debug=1"`;
  - `.amadan/task.json`: `{"name": "GODEBUG", ...}`;
  - the earlier `edge.service`, `env.yaml`, `.amadan/env` and `fold.yaml` cases.

The Go-literal check (`tlsGodebugLiterals`) and the DefaultGODEBUG check are unchanged.

**Before:** with the 71a370970 guard file checked out, I ran a throwaway probe test over a tree with these files (both the probe and the swap were removed afterwards):

- a Makefile with `build` = `GOWORK=off GOWORK=auto go build`, `build-console` = `GOTOOLCHAIN=x CGO_ENABLED=0 GOWORK=off go build`, and `media-image-binary` with the exact prefix;
- the split and plain unit files.

The output was `old guard refused 0: []`.

**After:** `TestTLSGodebugGuardCatches/repofiles` passes, and `TestTLSGodebugDefaultsKept` passes on the real tree.

## Ruling 3: handshake harness refused up front

All of this is in `internal/edge/edgetls_e2e_test.go`.

- `pqRefusingTransport` (line 235) is an `http.RoundTripper` that counts each request, closes its body, and returns `errPQNoACME` without sending anything.
- `(*pqBox).acmeClient` (line 258) returns `&acme.Client{DirectoryURL: <fake CA>, HTTPClient: &http.Client{Transport: b.acme}}`. It is the `perHostClient` that `newPQBox` hands to `edgeServerTLSConfig`.
- `TestMirrorAgreesWithAutocert` now builds its autocert manager with this client (line 903). It used `offlineManager`, whose client points at a dead directory.
- `newPQBox` registers a cleanup asserting `b.acme.count() == 0` (line 210). It is registered before `pqServe`, so it runs after pqServe's cleanup has closed the listener and connections and joined every handler. Every test that builds a pqBox asserts it.
- Deliberate issuance is unchanged: `orderWildcard` and `orderWildcardCurve` (their own wildcard manager and `dns01Order` against the fake CA), and the `dns01OrderFunc` exact pre-issue. These do not go through the handshake chain.
- The worker joins in `pqServe`, the 10 s handshake contexts and the 60 s strict-child deadline are unchanged.
- **Correction to the R1 report** (`pq-cert-keys-fix-wave-R1-report.md`, "In the real harness, autocert sees the hello context"): that was wrong. The transport's comment now says what I read in x/crypto v0.62.0:
  - `autocert.go:274` makes its own `context.WithTimeout(context.Background(), 5*time.Minute)` in GetCertificate;
  - `acme.Client` returns a transport error at once, without retrying: `acme/http.go:135-138` in `get`, and `175-177` in `post`, whose `postNoRetry` gets its nonce through `fetchNonce`, which also calls `doNoRetry`.

  No other test comment repeated the claim.

**Evidence:** I made a throwaway mutation of `wrapImported` that sends a covered name to `inner` whenever the hello rejects the wildcard that `coveredCert` returns, then reverted it. With it:

```
--- FAIL: TestEdgeTLSCoveredImportNeverOrders (0.23s)
    P-384 wildcard: GetCertificate = <nil>, Get "http://127.0.0.1:.../directory": pq test: ACME request refused; no handshake may reach a CA; want a certificate
    a handshake path made 1 ACME request(s); every one was refused, and none may be made
```

The failing test finished in 0.23 s, and the cleanup assertion reported the request. Unmutated, every pqBox test passes with a count of zero.

## Commands and output (final tree, go1.26.12, all with -count=1)

```
go vet ./internal/edge                       (clean)
gofmt -l internal/edge internal/provision    (nothing)
git diff --check 71a370970                   (clean)
go test ./internal/edge -run 'TestWildcardFit|TestImport|TestCertImport|TestEdgeTLS|TestMirrorAgreesWithAutocert|TestEdgeServerTLSConfig|TestTLSKeyExchange|TestTLSGodebug|TestCoveredSelect' -count=1
ok  internal/edge  31.003s
go test ./internal/provision -run '^TestPlan9B8RecordWriteCensus$|TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1
ok  internal/provision  10.971s   (after the re-proposal)
```

No package-wide, `./...` or `-race` runs.

## Census

- `make census-card` reported one change, the `internal/edge` envelope, from wildcardfit.go, wildcard.go, certimport.go and edgetls.go. No unit body changed. The Makefile and test files are not in the card.
- `make census-propose NAME=pq-cert-keys CLAIMS=<file>`. The claims file was the existing `RunWithActivatorReady` claim, verbatim, plus one sentence. That sentence says:
  - in both layers, a covered name is now chosen by `coveredCert`;
  - the import layer receives the same `exactFor(mirror, localCerts)`, so a covered imported name can reach exactFor;
  - that reads only the same two local entries, with the same refusals, and no read beyond them;
  - it never orders.
- Results:
  - `@coverage internal/edge`: 735b4481... becomes 0bd1d35c....
  - The `@legacy` line of `RunWithActivatorReady`: bb2bbe7c... becomes 5779f6d8.... The claim text is part of that line; the body is unchanged, and R1's re-proposal moved this digest the same way.
  - Seal: 8e5e7b15... becomes 771cce1f....
  - Chain line 435, the overlay, and the card (`docs/superpowers/notes/census-proposal-pq-cert-keys.md`) are updated.
- Record-write census: I read the production diff for writes. It adds no `Put`, `Delete`, write or store call; the only cache access is exactFor's existing `local.Get`. `wildcardManager.obtain` and `dns01AccountKey` are untouched, and `pq_cert_keys_census_test.go` is unchanged. `TestPlan9B8RecordWriteCensus` passes, so nothing was re-pinned.
- **Open:** Astra's CENSUS APPROVED in R2 covers seal 8e5e7b15. The new seal 771cce1f needs a fresh verdict on #280.

## Scratch and processes

Scratch went in `$TMPDIR` (`mktemp -d`), and every file I created there is removed:

- file backups for the before runs and mutations;
- the Makefile-semantics probe;
- the stub `go`;
- the probe test;
- the claims file.

The only processes were test servers on 127.0.0.1, inside test processes that exited. Nothing was pushed or merged.
