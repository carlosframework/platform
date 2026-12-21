# Fix wave R1: pq-cert-keys whole-branch Astra findings

Base tip 1339abed9. Seven commits:

| commit | finding |
|---|---|
| 3315fcd5f | P1 covered import falls through to autocert |
| 7b9a0cec4 | P2 #6 harness bounds and joins |
| 5e5b851e9 | P3 #7 wiring test env |
| 261db56ce | P2 #5 reserved cache names |
| 37b414cf8 | P2 #2 and #3 guard membership and coverage |
| 868ae67e5 | P2 #4 GODEBUG scanner |
| 5a250357e | census re-proposal |

P3 #8 (CI weights) was not done, as ruled.

I checked every citation against the code before acting. All of them hold. The only nuance is in #5: `acme_account+key` does not pass `NormalizeAliasHost`, but `wildcard-account.key` and `wildcard-<parent>.pem` do. The test asserts that premise for those two names.

## P1: covered imported name reached autocert

- **Fix:** `internal/edge/certimport.go:156`. In `wrapImported`, when `chooseCert` returns nil and `wild != nil`, the import layer now returns the wildcard and stops there, instead of calling `inner(hello)`. Import precedence is unchanged. An uncovered imported name still reaches inner. The doc comment of `wrapImported` and the doc of `wrapGetCertificateImports` (wildcard.go) now say this.
- **Test:** `TestEdgeTLSCoveredImportNeverOrders`, `internal/edge/edgetls_e2e_test.go:544`. It uses the Task 4 harness and the production `edgeServerTLSConfig`.
  - New `pqSeed` options: `wildcardP256` seeds a P-256 wildcard on disk before the config is built. `coveredImport` publishes a P-384 import for `impw.pq.example.com` and this box's edges file with that name as home and pointing.
  - It asserts that the issuer HostPolicy allows the name. This is the premise: autocert would order if the hello got that far.
  - Phase 1, P-256 wildcard: `modernHello` through `cfg.GetCertificate` gets the wildcard, and the order count does not move.
  - Then the wildcard renews to P-384 and the mirror refreshes. The test asserts that `modernHello` supports neither the import nor the served P-384 wildcard.
  - Phase 2: `modernHello` gets the wildcard (a certificate, no error), and the order count does not move.
  - Helper: `importPEMKey` in certimport_test.go, which `importPEM` now calls.
- **Before the fix**, with the hunk disabled (`if false && wild != nil`):
  `edgetls_e2e_test.go:554: P-384 wildcard: CA saw 3 orders around the modernHello handshake, want 2`, FAIL.
- **After:** PASS (0.31 s).

## P2 #6 and P3 #7: harness

- `pqDial` (edgetls_e2e_test.go, around line 292) uses a `tls.Dialer` under a 10 s context (`pqHandshakeTimeout`).
- `pqServe` (line 310) changes:
  - each server handshake runs under a 10 s context;
  - connections are tracked;
  - cleanup closes the listener, closes the open connections, then waits on a WaitGroup that covers the accept loop and every handler.
- The strict child runs under `exec.CommandContext` with 60 s (`pqStrictChildTimeout`, line 641). Its failure message says "it needs go1.26.12+ for the tlsauth GODEBUG; timeout 60s".
- `get()` parses the leaf into a local and returns `(cert, leaf)`. It no longer writes `c.Leaf` on the served certificate. Both callers are updated.
- **Evidence:** a throwaway probe test, deleted after it ran, served a `GetCertificate` that blocked for 30 s.
  - `pqDial` returned `context deadline exceeded` after 10 s.
  - The test then took 30.0 s in all, which shows cleanup waited for the stuck handler: the probe's release channel was registered before `pqServe`, so it closed after the join.
  - In the real harness, autocert sees the hello context, so the 10 s server deadline bounds it.
- **P3 #7:** `edgetls_test.go:14-18` sets `CARLOS_WILDCARD_DOMAINS`, `CARLOS_DEMO_DOMAIN` and `PLATFORM_APPS_DOMAIN` to empty with `t.Setenv`. These are the inputs of `demoWildcardDomains` and `newWildcardFromEnv`.

## P2 #5: reserved cache names

- **Fix:** `internal/edge/wildcardfit.go:42-46`. After the canonical-name check, `exactFor` returns nil when `accountKeyName` or `wildcardPEMName` is true for `<host>` or `<host>+rsa`. It reads neither the snapshot nor the local cache in that case. The doc comment says so.
- **Test:** `TestWildcardFitRefusesReservedNames`, `wildcardfit_test.go:542`. It uses the counting local cache with entries planted under the reserved keys (and `+rsa`), for `wildcard-account.key`, `acme_account+key`, `wildcard-go.example.com.pem` and `wildcard-wildcard-x.pem.pem`. It asserts a nil result and 0 Gets. It also asserts that the first and third names pass `NormalizeAliasHost`. I added a new test rather than extending `TestWildcardFitRejectsMalformedName`; it uses the same counting cache.
- **Before:** `"wildcard-account.key": 2 Gets, want 0`, FAIL. **After:** PASS.

## P2 #2 and #3: guard membership and coverage

All of this is in `internal/edge/tlskex_guard_test.go`.

**Listings**

- `tlsGuardList` (line 389) and `tlsGuardRunListings` run one `go list -deps -json=Dir,ImportPath,Name,Module,DepOnly,GoFiles,Deps,DefaultGODEBUG` per shipped target.
- They use `EnvFor`, so GOWORK=off and CGO off. An overlay is passed as an `-overlay` file in a `MkdirTemp` dir that is removed afterwards.
- The six listings run concurrently. Goroutines never touch `t`; errors are joined and passed to `t.Fatal` on the test goroutine.
- Results are cached by root, patterns, targets and an overlay hash (`sync.Once` per key), so `TestTLSKeyExchangeStaysHybrid` and `TestTLSGodebugDefaultsKept` share them. In the GODEBUG test the listing cost shows as "0s".

**Deviation from the ruling (please check):** the listing roots are the guarded modules' own patterns (`./...` and `<replaced module>/...`, via `tlsGuardPatterns`) with `-deps`, not only the shipped main packages.

- This is a superset. It includes every root main package and its whole closure, so the spec's "every non-test package of every module the root binary builds from" keeps its old reach. Listing from the mains alone would have refused, as uncompiled, any candidate in an unshipped package of a guarded module.
- The ruling's own sense, the shipped mains' closure, is still enforced as the per-replacement check below. It uses `Deps` of the root module's non-DepOnly main packages.
- I used `-json=fields` rather than a `-f` template because it parses safely. The fields are the ones asked for.

**Restriction to the guarded modules:** a listed package counts when its Dir is under one of the scanned module dirs.

**Membership (#2):** in `tlsGuardScan` (line 484), a candidate is scheduled on a target if and only if that target's listing has it in GoFiles. `tlsGuardMatches`, `build.Default` and the `go/build` import are gone.

**Per-target coverage:** for each target, every scheduled candidate must appear in that target's load CompiledGoFiles. Anything else goes to `res.unloaded`, which is an error in the real-tree test.

**Files read (#3):** `tlsGuardSourceFiles` (line 253) is the filesystem walk plus every file of each listed package directory the walk skipped (`res.added`). It reads the directory itself and the overlay files in it, so ignored files there still become candidates and get reported as uncompiled.

**Coverage witness, in `TestTLSKeyExchangeStaysHybrid`:**

- every listed package dir was read;
- every compiled file in the guarded modules was read (`res.unread`);
- no scheduled candidate was left unloaded;
- `internal/inference/vendor` is both listed and walked;
- each local replacement contributes at least one package to the shipped mains' dependencies on some target. Otherwise it is an error, unless the replacement is named in `tlsGuardReplaceUnused` (line 704). That map starts empty, and a stale entry is also an error.
- Real tree: launchctx 12, litestream 24, ltx 6 (summed over targets). 254 package dirs compiled, 0 missed, 404 dirs read, 0 added from listings, 0 candidates.

`tlsGuardListedDirs` (the old witness, six more listings) is removed. `tlsGodebugDefaults` now reads the shared listings: root-module main packages, not DepOnly.

**New fixtures** in `internal/edge/testdata/tlsguard/`. The harness now lays a fixture subdirectory as it is, without the file prefix.

- `archfeature`: `shared.go` with `//go:build amd64 || arm64.v8.0`. `t_arm64.go` makes `cfgT` a `tls.Config`; `t_other.go` (`!arm64`) makes it a local struct. Expected: found on darwin/arm64, linux/arm64 and windows/arm64.
- `underscore`: `internal/version` imports `.../internal/version/_tlsguardunder`, which writes MaxVersion = TLS12. Expected: found on all six targets.
- `testdatadir`: the same shape through `testdata/tlsguardtd`, which uses CurvePreferences. Expected: all six targets.

**Before** (old guard, new fixture cases), each failed with "the guard refused uses in [], want [...]":

```
--- FAIL: TestTLSKeyExchangeGuardCatches/archfeature
--- FAIL: TestTLSKeyExchangeGuardCatches/underscore
--- FAIL: TestTLSKeyExchangeGuardCatches/testdatadir
```

**After:** all pass with the expected targets.

## P2 #4: GODEBUG scanner

- **String literals:** `tlsGodebugLiterals` (line 1044) no longer prefilters on raw bytes. Every non-test Go file from `tlsGuardSourceFiles` is parsed, and each decoded literal is checked. Real tree: 3490 files in about 0.64 s.
- **Config files:** `tlsGodebugAssignments` (line 1223) takes the value of each GODEBUG assignment across:
  - backslash continuations;
  - a heredoc body (`<<EOT` ... `EOT`);
  - following lines indented deeper than the assignment line (YAML blocks and continued scalars, split HCL expressions).

  A sibling key at the same indent ends the value. The clean tree asserts that a following `NOTE: tlsauth=no256ecc` is not refused.
- **Makefile:** `tlsGodebugCommands` (line 1129) splits a logical recipe line into simple commands at unquoted `; & | ( )`. A word starting with `#` ends the line. `$(...)` and `${...}` stay inside their word. `tlsGodebugGoBuild` (line 1195) requires `GOWORK=off` among the assignment words directly before `go build`, after an optional `env`; the `@ - +` prefixes are dropped. The real Makefile's three recipes pass.
- **Negative fixtures:**
  - `testdata/tlsguard/godebug/literalescaped/{hex,octal,unicode}.go`: `"GODEBUG=tls\x6dlkem=0"`, `"GODEBUG=tls\141uth=no256ecc"`, `"GODEBUG=\u0074lskex=classic"`.
  - In the `repofiles` subtest:
    - Makefile recipes `split` (`GOWORK=off true; go build`), `commented` (`go build ... # GOWORK=off`) and `echoed` (`echo GOWORK=off && go build`);
    - `internal/host/units/cont.service` (backslash-continued `tlsauth`);
    - `infra/fold.yaml` (`>-` block with `tlsmlkem=0`);
    - `.amadan/plain.yaml` (continued plain scalar with `tlssecpmlkem=0`);
    - `infra/heredoc.tf` (heredoc `tlsdemote256ecc=0`).
- **Before** (HEAD scanner with the same fixtures): the literal scan named [] for literalescaped, and repofiles "refused 9, want 16". All seven new repofiles prefixes were missing (the three Makefile lines, cont.service:2, fold.yaml:2, plain.yaml:2, heredoc.tf:2). **After:** all pass.
- Literal-only fixtures reuse the real tree's cached listings, because their overlay files sit in the walked root directory. Only DefaultGODEBUG fixtures list with their own overlay.
- Not covered, not asked, and the same as before: a name built by constant concatenation (`"tls" + "mlkem=0"`).

## Guard timings (go1.26.12, docs-t1, `-count=1 -v`)

| test | HEAD 1339abed9 | after |
|---|---|---|
| TestTLSKeyExchangeStaysHybrid | 4.38 s | 1.23 s |
| TestTLSKeyExchangeGuardCatches | 12.56 s (10 cases) | 14.37 s (13 cases) |
| TestTLSGodebugDefaultsKept | 1.21 s | 0.62 s (shares listings) |
| TestTLSGodebugGuardCatches | 6.00 s (7 cases) | 10.10 s (8 cases) |
| package total | 24.2 s | 26.4 s |

Later runs of the final tree: 25.6 s and 29.8 s, the latter inside the larger covering run.

## Covering runs (final tree, all with -count=1)

```
go test ./internal/edge -run 'TestWildcardFit|TestImport|TestCertImport|TestEdgeTLS|TestMirrorAgreesWithAutocert|TestEdgeServerTLSConfig|TestTLSKeyExchange|TestTLSGodebug'
ok  internal/edge  29.791s
go test ./internal/sourceguardtest ./internal/console ./internal/appconfig -run 'Guard|Sealer|Opener|Seal'
?   internal/sourceguardtest [no test files]
ok  internal/console  68.756s
ok  internal/appconfig  26.358s
go test ./internal/provision -run '^TestPlan9B8RecordWriteCensus$|TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary'
ok  internal/provision  11.051s   (after the re-proposal; before it: FAIL, "changed root source envelope internal/edge")
```

Also run, all passing: `go vet ./internal/edge`, gofmt, and `git diff --check 1339abed9..HEAD`. The new and changed diff lines and the commit messages contain no em dashes.

## Census

- `make census-card` reported one change: the `internal/edge` envelope (from certimport.go, wildcardfit.go and comment lines in wildcard.go). No unit changed.
- I re-ran `make census-propose NAME=pq-cert-keys`. The claims file was the existing `RunWithActivatorReady` claim plus one sentence: exactFor refuses reserved names (fewer reads), and a covered import returns the wildcard (that path no longer orders). No read is added.
- Results:
  - `@coverage internal/edge` 0d9fc874... becomes 735b4481...
  - Seal 16380822... becomes 8e5e7b15...
  - Chain line, overlay and card are updated.
- The `RunWithActivatorReady` body digest is unchanged.
- Record-write census: no re-pin needed. `TestPlan9B8RecordWriteCensus` passes, and `pq_cert_keys_census_test.go` is unchanged.
- **Open:** the Astra census APPROVED verdict in 1339abed9 covers the old seal. The new seal needs a fresh verdict on #280.

## Scratch and processes

Scratch went in `$TMPDIR` and is all deleted: the certimport backup, the guard file swaps, the census claims dir, and the probe test file. The overlay temp dirs are removed by the code. No servers or background processes are left running. Nothing was pushed or merged.
