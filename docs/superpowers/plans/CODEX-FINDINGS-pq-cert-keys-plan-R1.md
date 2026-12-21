# pq-cert-keys implementation plan — round 1 of 3

Reviewed `c34a3cf5c` against approved spec revision 4, main `08386e72d`, Go 1.26.12 and x/crypto v0.62.0. The requested tip `088b7c755` adds only the review brief.

**Seven P1s, five P2s and one P3.** The production selection logic has two correctness gaps. The remaining blockers concern implementation and test construction.

## P1 — blocking

### P1-1 — Task 2. A stale snapshot can hide a usable local certificate

**Fault family — certificate compatibility across storage layers.**

Plan lines 128–136 fill a snapshot slot from disk only when it is absent. A present entry can be unusable.

`internal/edge/certsync.go:1175–1182` puts parseable certificates into the snapshot without checking validity dates. At `:1704–1709`, reconciliation deliberately preserves a fresher local certificate. At `:326–338`, publication failure explicitly leaves the new certificate live locally.

**Failure scenario.** The snapshot contains an expired P-256 certificate. Disk contains its successfully renewed replacement, whose publication failed. A P-384 wildcard covers the name. `modernHello` cannot use the wildcard. The proposed lookup retains the expired snapshot entry, `chooseCert` rejects it, and the layer returns the incompatible wildcard despite a usable exact certificate on disk.

**Fix.** Check the snapshot candidates first, then consult local candidates when the snapshot cannot supply a compatible, usable certificate. Preserve the specified key preference. Add a regression test with different certificates in the snapshot and on disk, including the expired-snapshot case. Never enter autocert to perform this fallback.

### P1-2 — Task 2. The wildcard fast path accepts a certificate that is not yet valid

**Fault family — certificate usability at selection time.**

Plan lines 133–136 return the wildcard immediately when `SupportsCertificate` succeeds.

`internal/edge/wildcard.go:362–379` checks expiry but not `NotBefore`. `coversParent` at `:482–491` checks hostname and key agreement. Go 1.26.12 `crypto/tls/common.go:1389–1414,1452–1465` checks compatibility and hostname, without checking certificate validity dates. The existing `usableAt` at `internal/edge/certimport.go:175–177` checks both dates.

**Failure scenario.** A cached wildcard has a future `NotBefore`, while an exact certificate is currently valid. A compatible client gets the wildcard and fails certificate verification.

**Fix.** With exact selection enabled, require both `usableAt` and `SupportsCertificate` on the wildcard fast path. Try the exact entries when either check fails. Preserve the approved fallback when no entry fits and the existing nil-exact behaviour. Test a future-dated wildcard alongside a live exact certificate.

### P1-3 — Task 2. An existing caller will no longer compile

**Fault family — handshake wrapper interface compatibility.**

Plan lines 120–130 and 160–163 change `wrapGetCertificateImports` to four arguments and update the production caller and convenience wrapper.

`internal/edge/certimport_test.go:1296` calls it directly with three arguments.

**Failure scenario.** Every `go test ./internal/edge` invocation fails to compile, including targeted runs that exclude this test.

**Fix.** Add `certimport_test.go` to Task 2. Update that call with the appropriate fourth argument. Using `exactEntries(m, nil)` exercises the production arrangement with the test's empty exact inventory.

### P1-4 — Task 3. The specified verbatim extraction does not compile

**Fault family — production TLS configuration construction.**

Plan lines 188–204 require named return values `tlsCfg` and `m` and a verbatim move apart from returns.

In `internal/edge/edge.go`:

- `:6160` declares `m :=` and `:6168` declares `tlsCfg :=`. Both names already exist as named results in the proposed method.
- `:6206` assigns `endStep =`, whose declaration remains outside the extraction at `:5981`.
- `:73` imports autocert, whose remaining executable references move out of this file.

**Failure scenario.** The moved block has two invalid short declarations and an undefined `endStep`. The original file retains an unused import.

**Fix.** Use unnamed return values and an explicit `return tlsCfg, m`, or change both short declarations to assignments. Declare `endStep :=` locally and move the necessary imports. Call the method from `RunWithActivatorReady`, retaining `m` for `HTTPHandler` at `:6288`.

`wm` and `perHostCert` can stay within the extracted method because their consumers move with them. Assigning a non-nil `perHostClient` before using the manager is behaviour-neutral for production's nil argument.

### P1-5 — Task 4. The named harness cannot initialise the production wildcard manager as written

**Fault family — end-to-end equivalence to production wiring.**

Plan lines 220–226 use the store-backed harness from `certsync_e2e_test.go:430–472`.

That harness constructs its edge through `testIssuerEdge` at `certsync_e2e_test.go:433`. The helper at `certsync_test.go:287–295` installs a host map on an otherwise empty `Edge`. It does not initialise `e.reg`.

The production path calls `w.refresh()` at `edge.go:6217`. That invokes the delegated source at `wildcard.go:303`, which calls `e.reg.ListWildcardDomains()` at `:1118`. `internal/registry/registry.go:3827–3828` dereferences the receiver.

**Failure scenario.** With the wildcard manager enabled, the extracted production constructor panics on a nil registry. Without a configured wildcard parent, `newWildcardFromEnv` returns nil at `wildcard.go:1017–1022`, leaving the intended layer absent.

**Fix.** Explicitly initialise a temporary registry as `wildcard_parents_test.go:156–161` does, configure a static wildcard parent, and set the relevant environment deterministically. Seed and refresh the mirror through the production cache arrangement. For the DNS-01 fixture, use `cnames(nil)` as in `precert_test.go:192` and persist the returned certificate and key in autocert's format.

### P1-6 — Task 4. The overlap test counts its own wildcard order

**Fault family — proving selection places no ACME orders.**

Plan lines 249–255 require obtaining the wildcard through the fake CA between two `modernHello` calls and asserting that the order counter is unchanged between those calls.

`wildcard.go:757–758,809` performs the order. The fake CA increments `ca.orders` at `certsync_e2e_test.go:302–304`.

**Failure scenario.** A correct implementation increases the counter by one, failing the test.

**Fix.** Assert an unchanged counter around each handshake separately. Assert exactly one additional order during the explicit wildcard acquisition. Alternatively, obtain the wildcard before the first measurement and introduce it into the serving cache between phases.

### P1-7 — Task 4. The strict client's negative control is covered by the wildcard

**Fault family — isolating certificate authentication policy in the negative control.**

Plan lines 229–234 and 259–269 put both the positive wildcard name and the negative exact name beneath the same parent.

Go 1.26.12 `crypto/tls/defaults.go:25–39` includes P-384 in the default classical groups. `crypto/tls/auth.go:190–207` permits the ECDSA signature schemes independently of the certificate curve before TLS 1.3. `crypto/tls/common.go:1485–1506` accepts the P-384 certificate when its curve is offered.

**Failure scenario.** An ordinary TLS 1.2 client accepts the covering wildcard. Task 2 correctly returns that wildcard ahead of the P-256 exact entry. The parent's P-256 assertion fails. The strict child can also accept this P-384 wildcard, defeating the negative control.

**Fix.** Use a separate exact-only hostname outside every configured wildcard parent, with a genuine P-256 entry. Keep the parent and child on the same TLS 1.2 configuration and hostname. The expected `*tls.CertificateVerificationError` is correct once the client actually receives the P-256 leaf, as shown by `crypto/tls/policy.go:128–140,166–184` and `crypto/tls/handshake_client.go:1218–1228`.

## P2 — fix without reopening review

### P2-1 — Task 2. The no-store fallback pays for disk reads on every incompatible handshake

**Fault family — bounded work for client-selected handshakes.**

Plan line 129 reads and parses both local entries on every no-store fallback.

`internal/edge/certcache.go:33–36` returns `autocert.DirCache`. Its `Get` at x/crypto `acme/autocert/cache.go:42–62` performs a file read. The mirror already remembers both hits and misses for 30 seconds precisely to avoid this cost (`certsync.go:1944–1947,1954–1985`).

**Failure scenario.** Repeated incompatible hellos for the same covered name cause two local reads per handshake, even when neither exact entry exists. Successful lookups additionally repeat PEM and key parsing.

**Fix.** Share a bounded, short-lived positive and negative local lookup cache between the two arrangements. Add a counting-cache test using `certsync_test.go:430–441` that proves repeated hellos reuse results. Retain the compatible-wildcard fast path with zero local reads.

### P2-2 — Task 5. The Windows fixture has the wrong expected target set

**Fault family — per-target source guard coverage.**

Plan lines 341–344 expect the selector to be caught only on windows/amd64.

`.amadan/checks/cross:47–48` ships windows/amd64 and windows/arm64. Go's `go/build/build.go:1980–1989,2015–2025` interprets `_windows.go` as an OS constraint covering both architectures.

**Failure scenario.** A correct per-target guard reports the shared assignment on both Windows targets. An assertion of the stated target set rejects that correct result.

**Fix.** Expect both Windows targets and no others. Collect the target set before deduplicating diagnostics by file. Ensure the initial candidate walk incorporates overlay files, including the uncompiled Plan 9 fixture.

### P2-3 — Task 6. The Go literal guard omits two settings required by the spec

**Fault family — repository-controlled TLS defaults.**

Spec lines 265–279 require all five named GODEBUG settings to be covered in non-test Go literals. Plan lines 370 and 377 define all five but apply the literal check to only three.

**Failure scenario.** A production Go literal setting `tlskex` or `tlsauth` passes the planned literal guard. The built-in `DefaultGODEBUG` check cannot detect a setting supplied through such a literal.

**Fix.** Use `tlsGodebugNames` for the Go literal check too. Test both omitted names, including a literal used to construct a child process environment.

### P2-4 — Tasks 1, 3 and 4. The verification instructions omit required coverage and prerequisites

**Fault family — reproducible regression coverage.**

- Spec lines 205–208 require an assertion that autocert's own account key remains P-256. Task 1 tests only the DNS-01 account. Autocert creates its separate key at `acme/autocert/autocert.go:933–963`.
- Task 1 line 109 misses fake-CA consumers at `alias_prepoint_e2e_test.go:54`, `certimport_e2e_test.go:31`, `certimport_test.go:601`, `precert_test.go:586` and `precert_cname_test.go:211`.
- Task 3 line 207 misses the production startup regression `prebind_child_test.go:51,255`.
- Task 4 line 272 names `allowAll`, which the edge package does not define. `offlineManager` accepts a host policy at `certsync_test.go:326`. Autocert's nil policy permits all hosts (`autocert.go:90–93,1020–1024`).
- The local default Go executable reports **go1.26.10**. The pinned release environment is selected by `.amadan/go-toolchain.sh:20–24`. The older toolchain lacks the `tlsauth` policy required by the strict-child test.

**Failure scenario.** The prescribed targeted runs miss relevant regressions, and an unpinned local run can fail its strict-client expectation independently of the change.

**Fix.** Source the pinned toolchain environment before verification. Expand the targeted expressions, use `offlineManager(t, cache, nil)`, and decode the cached autocert account key after a real fake-CA issuance to assert P-256.

### P2-5 — Task 8. The proposed census claims do not match the scanner's units

**Fault family — complete and accurate root-read review.**

Plan lines 420–431 identify `Run`, omit the changed `(*wildcardManager).obtain` caller, and treat ordinary changed declarations as claimable units.

The actual containing function is `RunWithActivatorReady` at `edge.go:5942`, already recorded in `internal/provision/testdata/plan14-root-reads-startup-bind-before-caches.tsv:7`. The wildcard caller changes at `wildcard.go:757–758`.

`internal/provision/plan14_root_reads_test.go:89,386–399` distinguishes recognised reads from changes covered only by the source envelope. In particular, `Get` is absent from `rootReadIO`. `census_propose_test.go:278–298` rejects claims for changes the census does not see.

**Failure scenario.** Writing one claim for each anticipated declaration can make `census-propose` reject the input. The reviewer can also miss the changed caller or the newly reachable local-cache read in an envelope-only change.

**Fix.** Generate CLAIMS from the actual card's claimable units. Expect `RunWithActivatorReady` and the `internal/edge` source envelope. Explicitly include `obtain`, the new cache lookup and the extracted method in the envelope review, even where they receive no separate census row. Describe the added read and its input boundary accurately.

## P3 — follow-up

### P3-1 — Task 3. Correct the extraction references

**Fault family — traceability of production wiring.**

Plan line 191 calls the containing function `Run` and places `m.HTTPHandler` at line 6293. The actual locations are `edge.go:5942` and `:6288`. Line 6293 starts the public-server setup.

Correct those references so the implementer and reviewer can find the extraction boundaries directly.

## Checks with no further findings

- **Task 1.** I found no existing fake-CA consumer that requires the root itself to remain P-256. The CA signs the CSR's public key at `certsync_e2e_test.go:947–981`. The existing signature checks use the generated root.
- **Task 2.** The proposed ordering of the tls-alpn-01 and import checks preserves their existing precedence. Nil exact selection preserves devbox's refusal chain. Go sets `chi.config` in `crypto/tls/handshake_server.go:1041–1058`, and `SupportsCertificate` uses it at `common.go:1395–1401`. TLS 1.3 compatibility does not require the certificate curve to appear in the client's key-exchange groups.
- **Task 4.** All five hybrid negotiation rows and the five per-host leaf expectations agree with the pinned sources. The mirror and autocert ECDSA selection rules agree at `certsync.go:1900–1942` and `autocert.go:327–371`. The agreement fixture must retain `warmHello`'s actual nil fields.
- **Tasks 5 and 6.** The production-source scan found no existing guarded field use or named TLS setting. The three release recipes are at `Makefile:26,30,47`. `DefaultGODEBUG` is the appropriate effective built-in value with the specified target environment and workspace disabled. The Go 1.23 and 1.25 directive fixtures have the stated effects, and the Darwin-only fixture should affect both Darwin targets. See `cmd/go/internal/load/godebug.go:75–109,143–148`, `cmd/go/internal/work/gc.go:628–629` and `internal/godebugs/table.go:68–74`.

Verification was read-only. The sandbox prevented the six-target `go list` run from accessing the default build cache, and the escalation request failed. Those expectations were verified against the pinned source rather than an executed six-target run. No files were edited, no subagents were used, and no full test suites were run.

**NOT READY**