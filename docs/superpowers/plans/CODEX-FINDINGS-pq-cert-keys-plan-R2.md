## Round 2 — disposition of round 1 findings

| Finding | Status | Assessment |
|---|---|---|
| P1-1 | **Partly resolved** | Both storage sources are consulted, but the new local cache can hide a newly written certificate. |
| P1-2 | Resolved | The wildcard fast path now requires `usableAt` and `SupportsCertificate`. |
| P1-3 | Resolved | The existing direct caller receives the fourth argument. |
| P1-4 | Resolved | Unnamed returns, local `endStep` and import changes make the extraction possible. |
| P1-5 | Resolved | The harness now initialises the registry and wildcard environment. |
| P1-6 | Resolved | Handshake counts are measured separately from explicit wildcard acquisition. |
| P1-7 | Resolved | The strict negative control uses an exact-only hostname outside the wildcard. |
| P2-1 | Resolved | Repeated lookups for the same name reuse bounded positive and negative entries. |
| P2-2 | Resolved | The fixture expects both Windows architectures and includes overlay files in candidate discovery. |
| P2-3 | Resolved | The Go literal guard covers all five settings. |
| P2-4 | Resolved | The missing tests, account-key assertion, nil policy and pinned toolchain are addressed. The instruction to extend the test pattern remains necessary. |
| P2-5 | Resolved | Root-read claims come from the actual card. A separate record-write inventory remains outstanding below. |

Reviewed plan `83978cd650297420e8a8868ea42e6b6caed822eb` against approved spec revision 4, main `08386e72d`, Go 1.26.12 and x/crypto v0.62.0. The requested tip `47144ad5dc246721e6cbdf8717d37b585d7c58a9` adds only the review brief.

## P1 — blocking

### P1-1 — Task 2. A cached miss or stale entry can hide a newly available exact certificate

**Fault family — certificate compatibility across storage layers.** Carried forward from R1 P1-1.

Plan lines 137–139 introduce a separate `localEntryCache` remembering hits and misses for 30 seconds. Lines 146–147 rely on its results to choose the certificate. No invalidation mechanism accompanies local writes.

The proposed counting test at line 169 explicitly expects no new reads after an entry becomes present, without asserting which certificate those subsequent handshakes receive.

**Evidence**

- `internal/edge/certsync.go:1944–1947,1962–1986` defines the 30-second memoisation behaviour being copied.
- `internal/edge/certsync.go:326–338` writes locally before publishing and deliberately retains the local certificate if publication fails.
- `internal/edge/precert.go:398–422,441–463` selects candidates before ordering and subsequently writes the completed certificate.
- Approved spec lines 178–186 require an available compatible certificate to be served.

**Failure scenario.** An exact order is already underway when the covering wildcard arrives. An incompatible hello encounters the wildcard and caches a miss for the exact entry. The order finishes and writes a valid P-256 certificate locally, but publication fails or the mirror has yet to refresh. Subsequent incompatible hellos continue receiving the P-384 wildcard until the cached miss expires. The same problem applies to a cached expired entry replaced on disk.

**Fix.** Establish one cache-coherence rule covering the local certificate writers and the wildcard reader. Successful local writes must update or invalidate the corresponding memoised entry, including negative entries, with concurrency handled so an older in-flight read cannot restore stale state. Retain the bounded lookup cache and the prohibition on ordering.

Add a regression that primes a miss, writes a valid certificate through the production cache arrangement, leaves the snapshot unchanged, and immediately asserts that `modernHello` receives the exact leaf. Repeat with an expired cached entry.

This is the second plan round involving the same compatibility invariant. Under `AGENTS.md:84–94`, I recommend the single-enforcement-point option with a guard test. The alternatives are refusing the unsupported overlap case up front or cutting the additional local fallback. Both would require revisiting the approved behaviour.

### P1-2 — Task 8. The record-write census will reject two Task 1 changes

**Fault family — completeness of independently reviewed write inventories.**

Plan lines 456–483 correctly address the root-read census but leave other inventory tests to those named by its card. The record-write census is independent.

**Evidence**

- `internal/provision/plan9_b8_census_test.go:185–190` fingerprints entire declarations containing recognised write sites.
- `:269–270,360–373` rejects changed declaration digests.
- `:786,788` explicitly pins `wildcardManager.obtain` and `dns01AccountKey`.
- `internal/edge/wildcard.go:757–777,959–991` contains the two declarations Task 1 changes.
- `internal/provision/census_propose_test.go:516–561` constructs the root-read card from its own changes.
- `AGENTS.md:578–579` retains the separate record-write census.

I independently calculated both current declaration digests. Both match their existing inventory entries.

**Failure scenario.** Task 1 changes the wildcard order call and the DNS-01 account-key generation. Both declarations acquire new digests. The root-read proposal can succeed while `TestPlan9B8RecordWriteCensus` fails.

**Fix.** Explicitly include both declarations in Task 8's record-write review. After reviewing their writes and callers, update their effective inventory digests, retaining the existing `nonrecord` classification and `sel:Put` kinds. Run:

```sh
go test ./internal/provision -run '^TestPlan9B8RecordWriteCensus$' -count=1
```

The existing layered inventory pattern is illustrated at `internal/provision/edge_image_resize_2_census_test.go:23–38`.

### P1-3 — Task 1. Comparing the private scalar directly fails Staticcheck

**Fault family — compatibility with the pinned verification toolchain.**

Plan lines 87–89 direct the implementation to compare `D` when checking account-key persistence.

**Evidence**

- Go 1.26.12 `crypto/ecdsa/ecdsa.go:171–179` marks `PrivateKey.D` deprecated.
- Staticcheck v0.8.2 `knowledge/deprecated.go:239–241` explicitly registers that field as deprecated in Go 1.26.
- `staticcheck.conf:34` enables all SA checks.
- `Makefile:94–98` fails the gate on any finding.
- `.amadan/ci.d/20-checks@10:146–157` enables the normally main-only checks when the tip carries `CI-Checks: all`, as this plan requires.

**Failure scenario.** The new account-key test passes its assertions but produces SA1019 during branch CI.

**Fix.** Use `k1.Equal(k2)`, following the existing account-key stability test at `internal/edge/wildcard_test.go:261–276`. Go's implementation at `crypto/ecdsa/ecdsa.go:218–224` compares both the public key and private scalar.

## P2 — fix without reopening review

### P2-1 — Task 2. The new disk lookup needs an explicit cache-name boundary

**Fault family — client-controlled input reaching local certificate storage.**

Plan lines 137–150 and 468–472 describe local lookup using a hostname normalised by `serverName`.

**Evidence**

- `internal/edge/certsync.go:1834–1844` deliberately retains the lowercased input when IDNA conversion fails.
- `internal/edge/wildcard.go:362–379` checks the parent suffix and label depth. It does not validate DNS-label syntax.
- x/crypto `acme/autocert/cache.go:42–51` maps the supplied cache key to a filesystem read.
- `internal/edge/certsync.go:387–405` already recognises the need to keep certificate cache names within a flat namespace.

**Failure scenario.** A malformed client-supplied name can reach the new local lookup despite being unsuitable as an exact certificate hostname. The subsequent certificate checks protect selection, but they happen after the unnecessary storage access.

**Fix.** Validate the normalised hostname before constructing the two exact-entry keys. Return no exact candidates for invalid hostnames, retaining the existing wildcard fallback. Add a counting-cache test proving rejected names cause no local reads.

### P2-2 — Task 2. Snapshot hits still perform unnecessary local reads

**Fault family — bounded work for client-selected handshakes.**

Plan line 137 requires both local candidates to be offered on every incompatible-wildcard lookup. Line 147 constructs the complete candidate list before calling `chooseCert`.

**Evidence**

- `internal/edge/certimport.go:161–170` returns the first usable compatible candidate.
- `internal/edge/certsync.go:1944–1947,2139–2143` documents the lookup lifetime, capacity and limitation of negative caching across distinct names.
- x/crypto `acme/autocert/cache.go:42–62` performs an actual file read for an uncached lookup.

**Failure scenario.** A compatible `<host>` entry already exists in the highest-priority snapshot slot. The plan nevertheless reads both local keys on a cold lookup or after eviction. Neither result can change the selection. Repeated lookups across a working set larger than the cache can repeatedly incur this cost.

**Fix.** Evaluate candidates lazily in the prescribed order. A usable compatible snapshot `<host>` should finish selection without local I/O. Consult the corresponding local candidate when needed, then progress to RSA. Add a counting-cache assertion for a compatible snapshot hit.

### P2-3 — Task 4. The imported fixture uses a different certification authority

**Fault family — fidelity of end-to-end certificate fixtures.**

Plan lines 248–251 combine the existing import fixture with verification against `ca.rootPool()` and Task 1's P-384 root.

**Evidence**

- `internal/edge/certimport_e2e_test.go:34–35,62–71` creates a separate import CA and explicitly trusts both roots.
- `internal/edge/backhaul_e2e_test.go:163–188` generates that separate CA on P-256.
- `internal/edge/certimport_test.go:68–107` signs the imported leaf with the supplied `*e2eCA`.
- `internal/edge/certsync_e2e_test.go:237–241` puts only the fake ACME root in `ca.rootPool()`.

**Failure scenario.** Following the named import fixture literally produces an imported certificate outside the harness's trust pool. The listed handshakes never dial `imp.example.com`, so the harness can pass without demonstrating that its import layer works.

**Fix.** Construct the import fixture using an `e2eCA` backed by the fake ACME root and key. Dial the imported name once through the extracted production chain, verify the expected imported leaf against `ca.rootPool()`, and assert unchanged order counts.

### P2-4 — Task 9. The required local code-health gate is missing

**Fault family — repository verification requirements.**

Plan lines 492–498 list formatting, vet and a cross-build before pushing.

`AGENTS.md:393–397` explicitly requires `make code-health` before pushing a branch touching Go and states that it is separate from `make test`.

**Failure scenario.** The prescribed handoff sequence reaches the push without checking the repository's Go ratchet locally.

**Fix.** Add `make code-health` under the pinned toolchain before the push. This is a targeted repository guard and is compatible with the plan's restriction on local full-suite runs.

## P3 — follow-up

### P3-1 — Task 1. Make the fake-CA test command self-contained

**Fault family — reproducible regression coverage.**

Plan lines 112–117 correctly instruct the implementer to supplement the expression after checking fake-CA users. The printed expression itself still misses five test functions:

- `alias_prepoint_e2e_test.go:54`
- `certimport_e2e_test.go:31`
- `certimport_test.go:601`
- `precert_test.go:586`
- `precert_cname_test.go:211`

Someone copying the command alone will skip these tests. Include their names directly in the expression while keeping the discovery instruction for future additions.

## Checks with no further findings

- **Task 1.** Existing fake-CA consumers do not require a P-256 root. The CA signs the CSR's public key at `certsync_e2e_test.go:947–981`. x/crypto `acme/jws.go:228–240` supports both account curves.
- **Task 2.** The proposed ALPN, import and nil-exact precedence matches `wildcard.go:1179–1205`. The covered-name selection branch has no ordering call. Go installs `chi.config` at `crypto/tls/handshake_server.go:1041–1059`, and `SupportsCertificate` uses it at `common.go:1395–1401`. TLS 1.3 certificate compatibility is independent of the offered key-exchange curves.
- **Task 3.** The revised extraction is mechanically sound. `perHostCert`, `wm` and their consumers move together. The original caller retains `m` for `edge.go:6288`. Production's nil `perHostClient` preserves the manager's existing behaviour.
- **Task 4.** All five negotiated-group rows and five per-host leaf expectations agree with the pinned code. The strict TLS 1.2 control correctly reaches `CertificateVerificationError` under `tlsauth=no256ecc`. The mirror and autocert selection rules agree at `certsync.go:1900–1942` and `autocert.go:327–371`. The revised registry and wildcard setup is constructible.
- **Tasks 5 and 6.** The production-source scan found no existing guarded field use or named TLS setting. The Windows and Darwin fixture expectations agree with the shipped target list. `DefaultGODEBUG` is the appropriate effective built-in setting, as shown by Go's `cmd/go/internal/load/godebug.go:75–109,143–148` and `cmd/go/internal/work/gc.go:628–629`. The Go 1.23 and 1.25 fixtures have the stated effects.
- **Task 8.** The revised root-read claim procedure is sound independently of the record-write finding above. The existing `RunWithActivatorReady` row and the edge source envelope are correctly identified.

Verification was read-only. The sandbox blocked the six-target `go list` run from writing to the default Go build cache, and the approval request failed. I verified those expectations against the pinned source. No files were edited, no subagents were used, and no full test suites were run.

**NOT READY**