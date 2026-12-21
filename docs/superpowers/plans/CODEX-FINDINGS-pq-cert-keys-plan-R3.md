## Round 3 — disposition of round 2 findings

| Finding | Status | Assessment |
|---|---|---|
| P1-1 | Resolved | Direct local reads eliminate remembered misses and stale entries. The fresh-write regression covers both cases. |
| P1-2 | Resolved | Task 8 identifies both record-write fingerprints and specifies the correct inventory layering. |
| P1-3 | Resolved | `k1.Equal(k2)` avoids the deprecated private scalar. |
| P2-1 | Resolved | `NormalizeAliasHost` must accept the normalized hostname unchanged before any exact lookup. |
| P2-2 | Resolved | Candidate evaluation is lazy and a compatible first snapshot entry avoids local I/O. |
| P2-3 | Resolved | The import fixture shares the fake ACME root and receives its own verified handshake. |
| P2-4 | Resolved | Task 9 includes `make code-health` before pushing. |

Reviewed plan `b3a0f2b980bbc258d984b4c02a0080b381a3a8ca` against approved spec revision 4, main `08386e72d`, Go 1.26.12 and x/crypto v0.62.0. The requested tip `f57d5f189442dd4e35eed7aac42bf54bd30698cb` adds only the review brief.

## P1 — blocking

None.

## P2 — fix without reopening review

### P2-1 — Task 2. Distinguish wildcard matching from exact-cache hostname normalization

**Fault family — preservation of wildcard coverage and the client-input boundary.**

Plan lines 145–153 specify `w.certFor(name)` while requiring unchanged nil-exact behaviour. Lines 483–486 identify `name` as the result of `serverName`. These operations currently use different normalization rules.

**Evidence**

- `internal/edge/wildcard.go:362–379,1196–1205` passes the original SNI to `certFor`, which lowercases it and removes one trailing dot.
- `internal/edge/certsync.go:1838–1844` additionally performs IDNA conversion.
- `internal/edge/devbox.go:315–321` depends on the existing wildcard matching and refusal behaviour.
- `internal/domains/claims.go:987–993` lowercases the input and removes one trailing dot before validation.

**Failure scenario.** Passing the normalized cache name to `certFor` changes which names the existing wrapper considers covered. For example, an IDNA-mapped separator in the parent can turn a previous miss into a wildcard match. A synthetic name ending in two dots can lose both dots through successive normalization. Meanwhile, the proposed malformed-name test at plan line 179 cannot exercise an uppercase name remaining uppercase through `serverName`.

**Fix.** Explicitly retain `w.certFor(hello.ServerName)` for coverage. Use `serverName(hello.ServerName)` for import and exact-cache lookup. Test the unchanged-name requirement directly against `exactFor` with uppercase and trailing-dot inputs. Separately test that ordinary mixed-case SNI still finds its lowercase exact entry through the wrapper.

### P2-2 — Task 2. The new fallback has no successful RSA selection test

**Fault family — certificate compatibility across both exact-entry types.**

Plan lines 139–145 require four ordered candidates. Lines 168–179 establish successful selection of the P-256 candidates, but the only explicit RSA fallback fixture has a wrong-name certificate.

**Evidence**

- Approved spec lines 163–180 require a compatible existing exact entry whenever one is available, including `<host>+rsa`.
- `internal/edge/certimport_test.go:131–140` already provides `rsaOnlyHello`.
- `internal/edge/certimport.go:161–178` establishes the compatibility and validity checks.
- `internal/edge/certimport_test.go:1296–1308` exercises an RSA import and an ordinary name without an exact entry. Neither exercises successful RSA selection by the new fallback.
- Go's `crypto/tls/common.go:1452–1474,1521–1535` supports this TLS 1.2 RSA test configuration.

**Failure scenario.** An implementation that performs the prescribed number of reads but discards a valid RSA result can pass the proposed tests. An RSA-only client then receives the incompatible wildcard despite an existing usable RSA certificate.

**Fix.** Add successful RSA fallback cases using `rsaOnlyHello`. Cover a snapshot RSA hit and a local-only RSA hit, with a live but incompatible P-256 entry. Assert the exact RSA leaf, successful `SupportsCertificate`, unchanged order count and no call to `inner`. The snapshot RSA hit should require only the preceding local `<host>` lookup.

### P2-3 — Task 7. The arm64 command builds the wrong test package

**Fault family — reproducible verification of handshake cost.**

Plan lines 449–461 put the benchmark in `internal/edge` but prescribe `GOOS=linux GOARCH=arm64 go test -c` without a package argument.

**Evidence**

- Approved spec lines 215–220 call for the arm64 handshake comparison.
- Go 1.26.12 `cmd/go/internal/test/test.go:64–69,98–101,150–151` establishes that an invocation without package arguments compiles the current directory's test binary.
- The repository root is `package main`, as shown by `commands_test.go:1`.

**Failure scenario.** Following the command from the repository root produces a test binary without `BenchmarkEdgeTLSFullHandshake`. Running its benchmark filter on arm64 produces no measurements.

**Fix.** Under the pinned toolchain, compile the intended package explicitly.

```sh
GOOS=linux GOARCH=arm64 go test -c \
  -o "$TMPDIR/pq-edge-arm64.test" ./internal/edge
```

On an already authorized arm64 host, run the binary with `-test.run '^$' -test.bench BenchmarkEdgeTLSFullHandshake -test.benchtime 2000x -test.cpu 1`. Require results for both curves. Remove the scratch binary afterwards. If no host is available, retain the explicit disclosure that arm64 remains unmeasured.

## P3 — follow-up

### P3-1 — Task 1. Make the fake-CA regression command self-contained

**Fault family — reproducible regression coverage.**

The round 2 follow-up remains at plan lines 112–118. Someone copying the command without extending it will omit five existing fake-CA consumers.

Add these verified test names directly to the expression.

| Test | Evidence |
|---|---|
| `TestIssuerServesButNeverOrdersAnAliasNotPointingYet` | `internal/edge/alias_prepoint_e2e_test.go:54,79` |
| `TestImportE2EServeBeforePointingThenCarlosThenRemoval` | `internal/edge/certimport_e2e_test.go:31,34` |
| `TestHostPolicyRefusesAnImportedNameBeforePointing` | `internal/edge/certimport_test.go:601,622` |
| `TestSameChallengeNameOrdersDoNotCollide` | `internal/edge/precert_test.go:586,590` |
| `TestSameDelegatedChallengeNameOrdersDoNotCollide` | `internal/edge/precert_cname_test.go:211,219` |

### P3-2 — Task 8. Complete inventory discovery before briefing the census reviewer

**Fault family — review completeness.**

Plan lines 492–505 schedule the census review before the record-write check that can discover additional units requiring inclusion in that review.

`internal/provision/plan9_b8_census_test.go:360–373` checks the independent write inventory. An unexpected additional fingerprint discovered at Step 5 would arrive after Step 4's verdict.

Move Step 5 before Step 4 so the reviewer receives the complete inventory in one brief.

## Checks with no further findings

**Task 1.** The fake CA signs the CSR's public key independently of its root curve (`certsync_e2e_test.go:947–981`). The existing consumers do not require a P-256 root. Both account curves are supported by `acme/jws.go:228–240`. Autocert's account-key generation and cache name agree with the plan (`autocert.go:933–960`).

**Task 2.** The ALPN and import precedence matches `wildcard.go:1196–1205`. The proposed exact selection has no ordering call. The publishing cache delegates `Get` directly to its local backend (`certsync.go:319–321`). A compatible wildcard or first snapshot candidate requires zero local reads. An incompatible hello can cause two local reads on every handshake, including repeated handshakes for one name. That is consistent with Paul's no-memo ruling.

Go installs `chi.config` at `crypto/tls/handshake_server.go:1041–1059`. `SupportsCertificate` uses it at `common.go:1395–1401`, checks the original SNI and signature schemes, and completes TLS 1.3 compatibility checking independently of the offered key-exchange groups at `:1452–1465`.

**Task 3.** The extraction is mechanically sound. `perHostCert`, `wm`, their consumers and the serving registrations move together. The local `endStep` declaration resolves the scope change. The caller retains `m` for `edge.go:6288` and `tlsCfg` for `:6294`. Production's nil client preserves autocert's default at `autocert.go:983–990`.

**Task 4.** All five negotiated-group rows and five per-host leaf expectations agree with the pinned sources. The strict TLS 1.2 negative control reaches `CertificateVerificationError` as specified (`crypto/tls/policy.go:101–115,166–184`, `handshake_client.go:1218–1228`). The mirror and autocert selection rules agree at `certsync.go:1900–1942` and `autocert.go:327–371`. The revised registry, wildcard, import and mirror harness is constructible.

**Tasks 5 and 6.** The source scan found no existing guarded production field use or named TLS setting. The Windows and Darwin fixture expectations agree with `.amadan/checks/cross:44–48`. The effective built-in setting is correctly obtained from `DefaultGODEBUG` under `GOWORK=off`, as established by Go's `cmd/go/internal/load/godebug.go:75–109,143–148` and `cmd/go/internal/work/gc.go:627–630`. The Go 1.23 and 1.25 fixtures have the stated effects.

**Task 8.** The anticipated root-read row and edge source envelope are correct. `plan14_root_reads_test.go:89,332–394,397–423` explains why the new cache lookup requires explicit envelope scrutiny even without its own scanner row. The two write fingerprints at `plan9_b8_census_test.go:786,788` are correctly identified.

**Verification limits.** The read-only sandbox blocked the six-target `go list` run from writing to the default Go build cache. The escalation request failed. I verified the expected defaults against the pinned source. No files were edited, no subagents were used, and no full test suites were run.

The three P2 fixes require no fourth plan review.

**READY AFTER FIXES**