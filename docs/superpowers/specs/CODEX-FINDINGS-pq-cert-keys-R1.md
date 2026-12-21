# P-384 certificate keys and post-quantum TLS guard — round 1 of 3

Reviewed design `a483fbc16` against main `08386e72d`, Go 1.26.12 source and x/crypto v0.62.0. The brief commit `94c7cf2f3` adds only the brief. I found no dependency on unmerged work.

## P1

### 1. §1, §3 — The DNS-01 account-key change breaks existing tests

**Fault family — ACME account-key compatibility.**

The fake CA accepts only P-256 account keys.

**Evidence.** `internal/edge/certsync_e2e_test.go:266–270,381–401` rejects any JWK whose curve is not P-256 and explicitly parses the point using `elliptic.P256()`. The real DNS-01 path registers its account before ordering at `internal/edge/wildcard.go:800–809`.

**Failure.** A fresh cache generates the proposed P-384 account key. Registration fails before issuance. This breaks at least `TestPreIssueE2E`, `TestWildcardObtainOverDNS01` and the delegated pre-issuance test (`precert_test.go:183–198,240–252`, `precert_cname_test.go:123–146`).

**Fix.** Extend the fake CA's JWK decoder to accept both curves and parse using the declared curve. Assert that fresh DNS-01 accounts use P-384, existing P-256 accounts survive, and autocert retains its existing account-key behaviour.

### 2. §2 — The guard misses Go's compatibility-default override

**Fault family — Effective TLS configuration of production binaries.**

A production main package can disable hybrids without mentioning any of the three settings the guard searches for.

**Evidence.** Go `cmd/go/internal/load/godebug.go:75–109,143–149` processes `default=goVERSION` before deriving compatibility settings. `internal/godebugs/table.go:72,74` assigns the older defaults to the hybrid settings. `cmd/go/internal/modload/init.go:272–289` selects workspace directives when building in workspace mode.

**Failure.** A `//go:debug default=go1.23` directive in the root main package disables all three hybrids while leaving `go.mod` at 1.26. The proposed source guard passes. The edge package's test binary does not inherit that main package's directive, so its handshake test passes too.

**Fix.** Check effective `DefaultGODEBUG` for every production main package under the shipping build configurations. Cover compatibility directives in `go.mod`, `go.work` and main-package source. Include a negative fixture for `default=go1.23` and another for `default=go1.25`.

### 3. §4 — `issuerHostPolicy` cannot enforce the migration-order budget

**Fault family — Deployment-wide accounting of ACME orders.**

Host-policy admission and ACME order creation are different events.

**Evidence.**

- `autocert/autocert.go:292–309` runs policy before choosing RSA or ECDSA and before checking the cache.
- `autocert/autocert.go:688–697,738–755` can create another order during the same admitted call.
- `autocert/renewal.go:103–123` orders independently of host policy.
- `internal/edge/certsync.go:203–223` explicitly documents renewal bypass and overlapping issuer holdings.
- `autocert/autocert.go:405–409` also runs policy when answering HTTP-01 challenges.

**Failure.** One hundred admitted migrations can create more than one hundred orders when validation retries. Conversely, counting policy calls spends budget on cache hits and challenge requests. A hostname with a valid legacy ECDSA entry and a missing RSA entry cannot be classified correctly from the hostname alone.

**Fix.** Specify accounting at the actual ACME new-order boundary, with cache-key-aware migration classification and deployment-wide reservations that survive issuer changes. Preserve challenge serving independently of budget admission. Test retries, concurrent requests, dual certificate types and issuer takeover against the fake CA's order counter.

### 4. §4 — A held certificate can still expire

**Fault family — Renewal coverage for every held certificate entry.**

The 30-day exception helps only when somebody attempts the relevant order.

**Evidence.** `internal/edge/certwarm.go:630–632,689–707` constructs a single ECDSA-selecting hello. `certwarm.go:709–730,806–824` excludes several classes of names. `autocert/autocert.go:292–300,438–464` shows that a policy refusal prevents the cache load that starts the renewal timer.

**Failure.** An issuer holds an RSA-2048 entry back, then receives no further RSA-selecting handshakes. Other edges continue serving it. The warm visits the ECDSA entry alone. No timer or scheduled order revisits the RSA entry when it crosses 30 days, and it expires.

There is also a conflict between the absolute 100-order cap and the unrestricted last-30-days exception when many certificates become due together.

**Fix.** Maintain a migration inventory per cache entry, including `+rsa`, with scheduled reconsideration independent of visitor traffic. Preserve existing DNS and authority gates. Specify how urgent replacements consume capacity and what happens when their demand exceeds it. Test simulated time passage without issuer traffic, including takeover.

### 5. §4 — The serving guarantee fails without a mirror and during an admitted order

**Fault family — Continuity of service during certificate replacement.**

The fallback described in the spec exists only inside the mirror wrapper, and it runs after autocert returns.

**Evidence.**

- `internal/edge/certsync.go:172–176,674–677` leaves a no-store edge without a mirror.
- `internal/edge/edge.go:6173–6176` installs the fallback only when the mirror exists.
- `internal/edge/certsync.go:1811–1824` waits for autocert before falling back.
- `autocert/autocert.go:274–275,564–583` permits a five-minute synchronous issuance.
- `internal/edge/ingressdrain.go:105–108` and Go `net/http/server.go:910–923,1917–1924` give the public TLS handshake a ten-second deadline.

**Failure.** A policy refusal on a no-store edge leaves a valid local certificate inaccessible. On a store-backed issuer, an admitted replacement taking longer than ten seconds can lose visitor handshakes despite a valid existing certificate.

**Fix.** Separate serving a usable legacy certificate from ordering its replacement. Provide the local fallback independently of mirror availability, and perform migration orders outside the visitor handshake. Test a no-store edge, a gated edge, an issuer and a deliberately stalled CA.

## P2

### 6. §2 — The proposed scan misses nested modules and mutable curve slices

**Fault family — Completeness of the source guard.**

`internal/sourceguardtest/sourceguardtest.go:20–32,72–132` loads Linux/amd64 packages and identifies syntactic writes. The example guard's filesystem walk explicitly skips nested modules (`internal/console/sealkey_guard_test.go:309–319`).

The repository already has a TLS client inside a nested module at `third_party/litestream/s3/replica_client.go:392–394`. A root `./...` scan misses it. A permitted literal can also be modified later through an alias or `copy` without another direct field assignment.

**Fix.** Enumerate the relevant module roots and shipping build variants explicitly. Cover excluded source files. Since main has no production `CurvePreferences` writes, the simplest enforceable rule is to reject all production uses that expose or replace the slice, with independently reviewed exceptions.

Apply the Go-version floor to the effective main module. Applying it indiscriminately to nested library modules would falsely reject `third_party/ltx/go.mod:3` and `third_party/litestream/go.mod:3` today. I found no current production field write or named TLS debug setting that the proposed guard would falsely reject.

### 7. §2, §3 — The P-384 preference is insufficiently guarded

**Fault family — Preservation of the classical fallback preference.**

Go `crypto/tls/handshake_client.go:209–232` adds the initial P-384 share only when `CurvePreferences` is empty. `crypto/tls/handshake_server_tls13.go:209–231` considers available shares before its fixed preference within each group class.

An explicit list containing all three hybrids can therefore pass the guard while changing fallback behaviour or removing P-384 entirely. The existing P-384-only handshake proves support, not preference.

**Fix.** Preserve default preferences for ordinary clients and add a negotiation case with multiple classical choices and no mutual hybrid. Assert the intended preference under explicitly defined client-share conditions. Also cover release build settings outside the three named directories, including linker overrides of `runtime.godebugDefault` (`cmd/go/internal/work/gc.go:627–630,646–647`).

### 8. §3 — The production-wiring and strict-authentication fixtures need more detail

**Fault family — Fidelity of the end-to-end handshake test.**

The chain is constructible. The proposed extraction range omits the final `tlsCfg.GetCertificate = getCert` at `internal/edge/edge.go:6271`. A seeded `DirCache` alone also leaves the mirror and import layers absent unless a deployment store is configured.

The existing fake ACME root is P-256 (`certsync_e2e_test.go:139–154`). Go `crypto/tls/policy.go:163–186` checks every certificate in a verified chain under `tlsauth=no256ecc`.

**Failure.** A test can exercise autocert alone while claiming production coverage, or fail strict authentication with a perfectly valid P-384 leaf because its test root is P-256.

**Fix.** Include the final assignment in the shared builder. Return the manager and captured per-host callback needed by production. Use a test deployment store, refreshed mirror, registered names, wildcard manager and an actual import fixture. Use a P-384 or RSA test root, verify the chain normally, and include a negative P-256 control. Keep the manager pointed at a local fake or offline directory.

### 9. §3, §4 — The agreement test needs valid, distinguishable cache entries across the bump

**Fault family — Agreement between mirror selection and autocert selection.**

The proposed direct comparison is sound on v0.62.0. `certsync.go:1900–1942` matches `autocert.go:327–371`.

However, the existing mirror test writes ECDSA material under both cache names (`certsync_test.go:1007–1012,537–544`, `wildcard_test.go:34–36`). Autocert rejects a mismatched key type (`autocert.go:1129–1152`). The proposed bump also invalidates the existing P-256 cache-hit fixtures, including `certsync_e2e_test.go:1043–1064`.

**Failure.** The new agreement test or existing cache-hit tests can enter issuance instead of checking selection. A disagreement then becomes indistinguishable from an invalid fixture.

**Fix.** Seed genuine, distinguishable P-384 and RSA-3072 entries for the agreement oracle. Compare the returned leaf with the expected cache entry and assert zero orders. Keep separate legacy fixtures for migration tests. Fully specify versions, schemes, groups and suites for each hello, including the actual `warmHello`.

### 10. §4 — The rate-limit rationale and API inventory are incomplete

**Fault family — Migration capacity planning.**

Autocert requests a single-identifier order (`autocert.go:697`). Let's Encrypt exempts qualifying same-identifier non-ARI renewals from its account new-order and registered-domain limits. Exact-identifier and authorization-failure limits still apply. See [https://letsencrypt.org/docs/rate-limits/](https://letsencrypt.org/docs/rate-limits/).

The current domain API exposes one expiry (`internal/console/apidomains.go:1391–1397,1572–1577`). `internal/domains/reconcile.go:1401–1415` collapses ECDSA, RSA and wildcard expiry into the latest value.

**Failure.** Counting domain rows cannot establish the number, algorithms or deadlines of migration entries. The proposed calculation can miss both duplicate issuance pressure and an earlier-expiring certificate.

**Fix.** Distinguish the deployment's chosen migration cap from CA-enforced limits. Budget and test exact-identifier issuance and validation failures. Specify an API-backed inventory of individual certificate types, key parameters and expiries before calculating migration duration.

## P3

### 11. Goals and non-goals — Clarify which TLS certificates change

**Fault family — Accurate statement of certificate coverage.**

The listed Keymail, VAPID, account and stored-secret keys are correctly outside the edge's TLS leaf generation scope. Imported certificates are customer-generated.

One additional TLS key exists. `autocert/autocert.go:804–812` calls `acme.Client.TLSALPN01ChallengeCert`, whose default key is P-256 (`acme/acme.go:785–789`). This is the temporary validation certificate.

**Fix.** Explicitly distinguish publicly served leaf certificates from temporary TLS-ALPN-01 validation certificates. Record the latter's disposition so the migration claim has a precise boundary.

## Confirmed without findings

- **Wildcard compatibility and rollback.** The PEM encoder, parser, matching check and mirror accept both curves (`wildcard.go:482–491,525–569`, `certsync.go:1242–1254`). The DNS-01 account loader preserves stored keys, and `acme/jws.go:228–240` supports ES256 and ES384. I found no P-256-only production reader in the domain, host, HA-drain or import paths.
- **Mirror fallback.** With a mirror installed, both gated and ungated paths can return a valid cached entry after a policy refusal (`certsync.go:1805–1824`). The limitations are covered in P1-5.
- **Negotiated groups.** The five proposed handshake expectations agree with the pinned Go implementation (`crypto/tls/defaults.go:25–40`, `common.go:1281–1304`, `handshake_server_tls13.go:209–231`).
- **Approaches.** A, B and C are internally consistent as implementation choices, subject to the pacing findings applying to both A's follow-up and B. I found no reason to reopen Paul's fixed scope or choose an approach for him.

This was a read-only source review. No files were edited and no test suites were run.

**NOT READY**