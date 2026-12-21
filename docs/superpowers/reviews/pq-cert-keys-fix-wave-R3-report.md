# Fix wave R3: pq-cert-keys, Paul's rulings after branch round 3

Base tip 3b1019720. Five commits:

| commit | ruling |
|---|---|
| 158c35e3b | 4. stale "dead directory" comments (Astra R3 P3 #5) |
| 4fce3f3f6 | 1. a covered name never reaches the inner chain except ALPN-01 (Astra R3 P1) |
| 4766dc8aa | 2. release guard: any `go build` outside the exact prefix fails (Astra R3 P2 #2) |
| 0f09c7dd9 | 3. GODEBUG guard: `UnsetEnvironment=` only in systemd unit files (Astra R3 P2 #3) |
| (this commit) | census re-proposal and this report |

R3 P3 #4 (CI shard weights) was not touched, as in R1 and R2. Line numbers below are at the tip of this wave.

## Ruling 1: covered names never reach the inner chain

**What changed**

- `internal/edge/certimport.go:85` adds `(*certSnapshot).eligibleImport(host, now, deployed)`. It returns `usableImport(host, now)` when `deployed` is non-nil and `deployed(host)` holds, otherwise nil. This is the condition `wrapImported` used inline before (usable import, then `deployed`).
- `certimport.go:99` adds `type importLookup func(name string, now time.Time) *tls.Certificate`. `certimport.go:106` adds `(*certMirror).importFor(deployed)`. Each call takes one `m.snapshot()` and returns `eligibleImport` from it. A nil mirror returns a nil `importLookup`.
- `certimport.go:180`: `wrapImported` now computes its import with the same `snap.eligibleImport(name, now, deployed)`, so both layers use one rule. The covered branch at line 192 is unchanged, `coveredCert(..., wild, exact, imp)`. Its comment and the function's doc comment now say that the wildcard layer answers every name it finds covered, so a covered name reaches this branch only if that layer's check found no wildcard a moment earlier.
- `(*certMirror).servesImport` is deleted. Nothing in production used it after this change.
- `internal/edge/wildcard.go:1222`: `wrapGetCertificateImports` takes `imports importLookup` in place of `imported func(string) bool`. In order:
  1. a hello offering only `acme-tls/1` goes to `inner` (unchanged);
  2. `c := w.certFor(hello.ServerName)` (line 1232), on the raw SNI as before. If it is nil, the hello goes to `inner`, as uncovered names always did;
  3. if `imports` and `exact` are both nil, the answer is `c` (line 1236). That is `wrapGetCertificate` and the devbox, exactly as before;
  4. otherwise it sets `name := serverName(...)` and `now := time.Now()`, calls `imp = imports(name, now)` once when `imports` is non-nil (line 1245), and returns `coveredCert(hello, name, now, c, exact, imp)` (line 1249).

  A covered name is never passed to `inner`. Before, it was passed down whenever `imported(name)` held.
- The doc comment (line 1197) states the invariant: a name the wildcard covers never reaches `inner` except in a tls-alpn-01 hello. It also says the import comes from one snapshot through `importFor`.
- `internal/edge/edgetls.go:68` builds `imports := mirror.importFor(e.deploymentHost)` and hands it to `wrapGetCertificateImports` at line 93. The `importedHere` variable is gone. With no mirror, `imports` is nil and `exact` is unchanged, which matches the previous nil-mirror path (`importedHere` nil). The comments at both places state the invariant.

**Behaviour differences, all intended by the ruling**

- A covered name with an eligible import used to be answered by the import layer. Its answer was `coveredCert(..., wild, exact, imp)`, where `wild` came from `wm.certFor` on the normalised name. Now the wildcard layer gives the same answer, using `c` from `certFor` on the raw SNI. `certFor` lowercases and trims the trailing dot. `serverName` also applies IDNA `ToASCII`. For ASCII names the two agree.
- `deploymentHost` is now called only when the snapshot holds a usable import for the name. Before, `servesImport` called it first, for every non-ALPN hello.
- A test-only combination, `exact` nil with `imports` non-nil (`TestImportUnderAWildcardThroughTheWholeChain`), now answers a covered imported name in the wildcard layer with `coveredCert(..., nil exact, imp)`. Before, the import layer answered it with `exactFor(m, nil)`. That test passes unchanged except for its wiring line.

**Pinning tests**

- New: `TestCoveredImportChangesMidHello` (`internal/edge/coveredimport_test.go:25`), with subtests `withdrawn` and `expired`. The setup is:
  - the fit fixture (a P-384 wildcard from the fake CA over `x.go.example.com`), plus a P-384 import for that name, published to the bucket and the mirror;
  - `deployed` = that name;
  - the import layer (`wrapImported`) over a counting `innerProbe`, with the wildcard layer on top. The wildcard layer is wired as `edgeServerTLSConfig` wires it: `importFor(deployed)` and the shared `exactFor(f.m, f.local)`.

  The test wraps the production `importFor` in a test-only lookup (`coveredImportSeamChain`, line 97). The wrapper runs `mutate` right after the observation. `mutate` either deletes the import from the bucket, or replaces it with an expired copy, then refreshes the mirror, and asserts the snapshot no longer holds a usable import. Production code has no seam. For each of `fitDefaultHello` and `modernHello`, the test:
  - republishes the import;
  - asserts the snapshot changed exactly once during the hello;
  - asserts `innerProbe` saw zero calls;
  - asserts the result is the wildcard (`wantWildcard`).
- Changed, because the ruling forbids what they asserted:
  - `TestWildcardFitLeavesALPNAndImports` is renamed `TestWildcardFitLeavesOnlyALPN` (`wildcardfit_test.go:292`). It used to require that an imported covered name reach `inner`. Now:
    - only the ALPN-01 hello reaches `inner` (1 call);
    - the imported covered name is answered by the wildcard layer: `rsaOnlyHello` and `modernHello` get the stand-in RSA import, and the default hello gets the wildcard;
    - the lookup is called once per covered hello (3).

    The plan (`2026-12-21-pq-cert-keys.md:56,176`) still names the old test; I did not edit the plan.
  - `TestWildcardFitNeverOrders` (`wildcardfit_test.go:359`): the case `modernHello("imp.go.example.com")` changes from "reaches inner once" to "answered by this layer". The stub lookup returns an unusable certificate (no leaf) for that name.
  - Wiring only, `servesImport` replaced by `importFor`:
    - `TestCoveredSelectOneAnswer` (`wildcardfit_test.go:752`). Its oracle and assertions are unchanged, and it still requires zero `inner` calls across 63 cases.
    - `TestImportUnderAWildcardThroughTheWholeChain` (`certimport_test.go:1302`).

**Before and after**

- Before: production code and the other test files were checked out at 3b1019720. Only the new test file was laid over them, with one difference: `coveredImportSeamChain` used that tip's wiring, the `imported` predicate `f.m.servesImport(name, deployed)`, with `mutate` run right after it. That predicate is the observation the old code made before passing the name down.

  ```
  === RUN   TestCoveredImportChangesMidHello/withdrawn
      coveredimport_test.go:86: default: the inner chain was reached 1 times for a covered name, want 0
  === RUN   TestCoveredImportChangesMidHello/expired
      coveredimport_test.go:86: default: the inner chain was reached 1 times for a covered name, want 0
  --- FAIL: TestCoveredImportChangesMidHello (0.05s)
  ```

  I then restored the wave's files, compared against the saved copies.
- After: both subtests pass (0.12 s).

## Ruling 2: any `go build` outside the exact prefix fails

All of this is in `internal/edge/tlskex_guard_test.go`.

- `tlsGodebugGoBuild` (line 1131) is the regexp `` \bgo[ \t]+build\b ``. It is a text match, not shell parsing, so comments and quoted text count too.
- `tlsGodebugMakefileFindings` (line 1189) counts the occurrences on every line (line 1211).
  - A counting line is unchanged: a release recipe line that starts with the exact prefix, has `GOWORK` once, and does not continue the line before. On such a line the first occurrence is the prefix's own, because the line starts with the prefix. Any further occurrence is refused.
  - On every other line, every occurrence is refused, with `Makefile:N (<target>): runs go build K time(s) outside the exact "CGO_ENABLED=0 GOWORK=off go build" prefix`.
  - The `GOWORK` refusals and the "recipe has no line starting" refusals are unchanged.
- The check-3 summary in the header comment says the same.
- `Makefile:25`: the comment above the release recipes used to say "go build line", which the guard now refuses. It now reads "build line" and says no other line may spell out the Go build command. No recipe changed.

**Fixtures**

- New subtest `makefile-go-build` (line 1574). The base Makefile has the three release recipes plus `test: go test ./...`. With a clean `build`, it is refused nothing. Each of these variants must give exactly one refusal:
  - second recipe line: `\tgo build -o b .` gives `Makefile:3 (build): runs go build 1 time(s)`;
  - same line: `CGO_ENABLED=0 GOWORK=off go build -o a . && go build -o b .` gives `Makefile:2 (build): runs go build 1 time(s)`;
  - spaced: `\t@go \t build -o b .` gives `Makefile:3`;
  - comment: `# then go build -o b .` gives `Makefile:4 (build)`. A comment line does not end a recipe, as before.
- `repofiles` (line 1444) also expects the new refusal on each of the 8 existing `go build` lines in the refused Makefile: lines 5, 8, 11, 12 (2 times), 15, 17, 19 and 21. The count check is exact.

**Before:** I ran a throwaway probe (since removed) through the 3b1019720 `tlsGodebugMakefileFindings`, using the same base with both required forms:

```
second line: []
same line: []
```

**After:**

```
second line: ["Makefile:3 (build): runs go build 1 time(s) outside the exact \"CGO_ENABLED=0 GOWORK=off go build\" prefix"]
same line: ["Makefile:2 (build): runs go build 1 time(s) outside the exact \"CGO_ENABLED=0 GOWORK=off go build\" prefix"]
```

`TestTLSGodebugDefaultsKept` passes on the real Makefile. Its only `go build` occurrences are the three prefix lines, 35, 39 and 61.

## Ruling 3: `UnsetEnvironment=` only in systemd unit files

- `tlsGodebugUnsetDirective(rel, lines, i)` (line 1161) is the only exception to check 5 (line 1276). A line qualifies only if all of these hold:
  - `rel` is under `internal/host/units/`;
  - the file has an extension in `tlsGodebugUnitExts` (line 1149: `.service`, `.socket`, `.timer`, `.target`, `.path`, `.mount`), or it is a `.conf` directly inside a `*.d` directory;
  - the trimmed line starts with `UnsetEnvironment=`;
  - the previous line does not end in a backslash. I added this condition because, in a unit, a continued `Environment=A=1 \` line followed by `UnsetEnvironment= GODEBUG=...` would be one `Environment=` directive that sets GODEBUG. That reading of systemd's line joining is my own; I did not cite systemd source for it.
- The tree has `.service`, `.socket`, `.timer`, `.path`, `.mount`, `.slice` and one top-level `.conf` under `internal/host/units`. It has no `*.d` directory. The only GODEBUG line in the three directories is `internal/host/units/carlos-demo-build@.service:29`, and it still passes.
- The doc comments on `tlsGodebugConfigDirs` and check 5's header say the same.

**Fixtures** (`repofiles`, from line 1509). The clean tree adds a drop-in, `internal/host/units/demo.service.d/env.conf` (indented `UnsetEnvironment=GODEBUG`), which is accepted. The refused tree adds five refusals:

- `.amadan/build.sh:2`: `UnsetEnvironment= GODEBUG=http2debug=1 printenv GODEBUG`. Run through `sh -c` here, that line prints `http2debug=1`;
- `infra/box.service:2`: a unit extension outside the units directory;
- `internal/host/units/run.sh:1`: not a unit file;
- `internal/host/units/notdropin/env.conf:1`: a `.conf` not in a `*.d` directory;
- `internal/host/units/cont.service:3`: a line continuing `Environment=A=1 \`.

The refused tree now has 35 refusals, matched exactly.

**Before:** the throwaway probe, on a tree with only `.amadan/build.sh` holding the shell line, through the 3b1019720 `tlsGodebugRepoFindings`: `shell script: []`. **After:** `shell script: [".amadan/build.sh:2: names GODEBUG; no unit, infra or CI file may set it (a unit's UnsetEnvironment= excepted)"]`.

## Ruling 4: comments

- `internal/edge/edgetls.go:24`: the `perHostClient` doc now says tests pass a client whose transport refuses every request at once and counts it, and that each test asserts the count stayed zero.
- `internal/edge/edgetls_e2e_test.go:849-853`: the `TestMirrorAgreesWithAutocert` doc no longer says the directory is dead. It names `pqBox.acmeClient`, `pqRefusingTransport` and the zero-count cleanup in `newPQBox`. The inline comment at line 903 says the same.

## Commands and output (final tree, go1.26.12, all with -count=1)

```
gofmt -l internal/edge internal/provision    (nothing)
go vet ./internal/edge                       (clean)
git diff --check 3b1019720                   (clean)
go test ./internal/edge -run 'TestWildcardFit|TestImport|TestCertImport|TestEdgeTLS|TestMirrorAgreesWithAutocert|TestEdgeServerTLSConfig|TestTLSKeyExchange|TestTLSGodebug|TestCovered|TestDevbox|TestSteering|TestWrappedGetCertificateFallsThrough|TestWildcardWinsAheadOfTheMirror|TestWildcardNonIssuerWithoutDNSServesMirroredTLS|TestWildcardWithoutDNSNeverOrders|TestWildcardUngatedWithoutDNSStaysOff|TestMemberWithoutDNSServesMirroredAppsWildcard' -count=1
ok  internal/edge  33.894s
go test ./internal/provision -run '^TestPlan9B8RecordWriteCensus$|TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1
ok  internal/provision  11.095s   (after the re-proposal)
```

The extra names in the edge run are the other callers of `wrapGetCertificate` (`wildcard_test.go`, `certsync_test.go`, `wildcard_serveonly_test.go`, `wildcard_hapool_tls_test.go`). There were no package-wide, `./...` or `-race` runs.

## Census

- `make census-card` reported one change, the `internal/edge` envelope. No unit body changed.
- `make census-propose NAME=pq-cert-keys CLAIMS=<file>`. The claims file was the existing `RunWithActivatorReady` claim, verbatim from the card, with one sentence appended. The sentence starts "Fix wave R3:" and says:
  - a covered name now never reaches the inner chain except in a tls-alpn-01 hello;
  - the wildcard layer answers it with `coveredCert`, using the import eligible in one mirror snapshot (`certSnapshot.eligibleImport`, over the in-memory snapshot and `deploymentHost`);
  - there is one snapshot for the import decision, no read is added, and the imported-name path no longer reaches autocert.

  I checked that the overlay's unit line differs from the previous one only by that appended sentence.
- Results:
  - `@coverage internal/edge`: 0bd1d35c... becomes 3974f2b7....
  - The `@legacy` line of `RunWithActivatorReady`: 5779f6d8... becomes 84e397a3.... The claim text is part of that line; the body is unchanged.
  - Seal (chain line 435): 771cce1f... becomes 00f5f41f3421d1bcab9aabe0343ecf327a75fa13280a7aba392643acbbfd6bf1.
  - The card (`docs/superpowers/notes/census-proposal-pq-cert-keys.md`) and the overlay (`internal/provision/testdata/plan14-root-reads-pq-cert-keys.tsv`) are updated.
- Record-write census: I read the production diff, `certimport.go`, `wildcard.go`, `edgetls.go` and the Makefile comment. It adds no `Put`, `Delete`, write or store call. The new code reads only `m.snapshot()` and calls `deployed`. `wildcardManager.obtain`, `dns01AccountKey` and `pq_cert_keys_census_test.go` are untouched. `TestPlan9B8RecordWriteCensus` passes, so nothing was re-pinned.
- **Open:** Astra's CENSUS APPROVED in R3 covers seal 771cce1f. The new seal 00f5f41f needs a fresh verdict on #280, in round 4.

## Scratch and processes

- Scratch went in one `mktemp -d` directory under `$TMPDIR`. It held:
  - copies of the wave's files for the before runs;
  - the new guard file;
  - the census chain copy;
  - the claims file.

  It is removed. The throwaway probe test `internal/edge/zzprobe_r3_test.go` was deleted after the before and after runs.
- The only processes were test servers on 127.0.0.1, inside test processes that exited.
- Nothing was pushed or merged.

## Correction (R4)

Astra branch R4 P3 #5. Under "Behaviour differences", the third bullet is wrong about `TestImportUnderAWildcardThroughTheWholeChain`. The test passes `exactFor(m, nil)` (non-nil) to the wildcard wrapper, `wrapGetCertificateImports`. The `nil` argument belongs to the import wrapper beneath it, `m.wrapImported(inner, deployed, w.certFor, nil)`, which then builds its own snapshot-only lookup, `exactFor(m, nil)` (`certimport.go:169-172`). So that test does not exercise an `exact`-nil wildcard wrapper with a non-nil import lookup. The test wiring itself is sound.

Astra branch R4 P3 #4 (the `perHostClient` comment in `edgetls.go` overstating its scope) is deferred to a follow-up. Editing that comment moves the `internal/edge` census envelope digest, and the census was approved at seal 00f5f41f.
