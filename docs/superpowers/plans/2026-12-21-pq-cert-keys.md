# P-384 certificate keys and post-quantum TLS guard: implementation plan

**Status: approved by Paul on 2026-12-21 at revision 4 (914e9ff52).** Build it subagent-driven: Opus implementers, with a review after each task. Astra reviews Task 2, the census and the whole branch.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Wildcard certificate keys become P-384. The wildcard layer serves
a certificate the client can use. Guards keep TLS key exchange hybrid
post-quantum across source and every shipped build.

**Architecture:** `dns01Order` takes the key curve. The wildcard manager
passes P-384; the pre-issuer keeps P-256 until the upstream autocert bump.
The wildcard layer checks `hello.SupportsCertificate` and falls back to an
existing exact entry, and never orders. The edge's server TLS config is
built in one extracted function, which an end-to-end test drives. Source
guards live in `internal/edge`, and type-check per shipped target.

**Tech Stack:** Go 1.26.12 (`.amadan/go-toolchain.sh`),
golang.org/x/crypto v0.62.0 (acme, autocert), golang.org/x/tools/go/packages.

**Spec:** `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md`
(approved revision 4, approach A). Read it first; section numbers below
are its own.

## Global Constraints

- Toolchain stays go1.26.12. No go.mod `go`, `toolchain` or dependency
  change.
- Per-host autocert keys and exact pre-issued names stay P-256 (spec §1,
  approach A).
- No user-facing copy. Journal lines only; no new log line on the handshake
  path.
- Test keys and certificates are generated at run time. No key material is
  committed.
- Local verification is targeted only: `go test ./<pkg> -run <X>`. Never a
  full suite, and never `-race` locally; hosted CI runs everything. Leave
  GOCACHE at its default. If Go reports "read-only file system", rerun that
  one command with the sandbox off.
- Commit subjects are under 80 characters, followed by a blank line and a
  body, and end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- The tip commit carries a `CI-Checks: all` line.
- Push named branches only: `git push origin pq-cert-keys`.
- Shared machine: no glob deletes, no pkill. Scratch goes in `$TMPDIR` and
  is removed afterwards.

## Review Focus

1. **A client that cannot use the wildcard, on a name with no exact
   entry.** It must get the wildcard exactly as today, with no order and no
   error. Task 2 test `TestWildcardFitFallsBackToWildcard`.
2. **An expired or wrong-name exact entry while the wildcard doesn't fit.**
   The wildcard must still be served, never a dead exact entry. Task 2 test
   `TestWildcardFitSkipsUnusableExact`.
3. **A tls-alpn-01 hello, or an imported name, under a covered parent.**
   Both must still go to the inner chain untouched. Task 2 test
   `TestWildcardFitLeavesALPNAndImports`.
4. **A stored P-256 DNS-01 account key after the upgrade.** It must keep
   working, and must not be replaced, which would mean a new ACME account.
   Task 1 test `TestDNS01AccountKeyStoredP256Kept`.
5. **The no-store edge** (mirror nil) with an exact P-256 entry on local
   disk, receiving a hello the wildcard doesn't suit. It must get the local
   exact entry. Task 2 test `TestWildcardFitNoStoreReadsLocalCache`.

---

### Task 1: DNS-01 key curves, and a fake CA that takes P-384

**Files:**
- Modify: `internal/edge/wildcard.go:758` (wildcard obtain call), `:786-838` (`dns01Order`), `:959-990` (`dns01AccountKey`)
- Modify: `internal/edge/precert.go:222-229` (`dns01OrderFunc`)
- Modify (test helper): `internal/edge/certsync_e2e_test.go:139-160` (`newFakeACME` root key), `:380-401` (`jwkThumbprintFromJSON`)
- Test: `internal/edge/wildcard_keys_test.go` (new)

**Interfaces:**
- Produces: `dns01Order(ctx context.Context, cache autocert.Cache, directory string, dns dnsProvider, identifier, challengeFQDN, label string, curve elliptic.Curve) (*tls.Certificate, *ecdsa.PrivateKey, error)`
- Produces: package vars `wildcardKeyCurve = elliptic.P384()` and `preIssueKeyCurve = elliptic.P256()`, in `wildcard.go`, each with a comment citing the spec §1. The pre-issuer's comment says it moves with the per-host bump.
- Produces (test helper): `newFakeACME` signs with a **P-384** root. `jwkThumbprintFromJSON` accepts `crv` "P-256" or "P-384" and parses the point on the declared curve.

- [ ] **Step 1: Write the failing tests** in `wildcard_keys_test.go`. Use
  the existing harness from `TestWildcardObtainOverDNS01`
  (`precert_test.go:240`): `newLiveDNS`, `newFakeACME`, `noTXTWait`,
  `e2eQuietLogs`.
  - `TestDNS01WildcardKeyIsP384`: after `w.obtain`, the leaf from
    `w.certFor("x.go.example.com")` has an `*ecdsa.PublicKey` with
    `Curve == elliptic.P384()`, and its chain verifies against
    `ca.rootPool()`.
  - `TestPreIssueKeyStaysP256`: `dns01OrderFunc(...)(ctx, "shop.example.com")`
    against the fake CA returns a leaf on `elliptic.P256()`.
  - `TestDNS01AccountKeyFreshIsP384`: on an empty `autocert.DirCache`,
    `dns01AccountKey` returns a key on P384, and a second call returns the
    same key (`k1.Equal(k2)`, as `wildcard_test.go:261-276` does; reading `D` is deprecated and fails staticcheck SA1019, plan R2 P1-3).
  - `TestDNS01AccountKeyStoredP256Kept`: put a P-256 `EC PRIVATE KEY` PEM
    under `wildcardAccountKeyName`. `dns01AccountKey` returns that key, the
    cached bytes are unchanged, and `w.obtain` against the fake CA succeeds,
    with `ca.counts()` showing accounts == 1.
  - `TestAutocertAccountKeyStaysP256`: after one per-host issuance through
    an `autocert.Manager` whose `Client` points at the fake CA, decode the
    cached `acme_account+key` and assert it is on P-256. Autocert's own
    account key is unchanged (spec §1).
  - `TestDNS01FakeCAAcceptsBothCurves`: `jwkThumbprintFromJSON` round-trips
    a P-256 and a P-384 JWK made by `acme.JWKThumbprint`'s inputs.

- [ ] **Step 2: Run them and confirm they fail.**
  `go test ./internal/edge -run 'TestDNS01|TestPreIssueKeyStaysP256' -count=1`.
  Expect a compile failure on `dns01Order`'s arity, or assertion failures
  on the curve.

- [ ] **Step 3: Implement.**
  - Add the curve parameter to `dns01Order`. `ecdsa.GenerateKey(curve, rand.Reader)` replaces `:819`.
  - The wildcard call at `:758` passes `wildcardKeyCurve`. `dns01OrderFunc` passes `preIssueKeyCurve`.
  - `dns01AccountKey` mints `elliptic.P384()` on a genuine cache miss only. The load path is unchanged.
  - In the test helpers, the fake CA's root is P-384, and the JWK decoder takes either curve.

- [ ] **Step 4: Run the new tests and every existing test that uses the fake CA.**
  `. .amadan/go-toolchain.sh && go test ./internal/edge -run 'TestDNS01|TestAutocertAccount|TestPreIssue|TestWildcard|TestCertSyncE2E|TestCertImport|TestNonHomeEdge|TestAlias|TestPreIssueE2E|TestDelegated|TestIssuerServesButNeverOrdersAnAliasNotPointingYet|TestImportE2EServeBeforePointingThenCarlosThenRemoval|TestHostPolicyRefusesAnImportedNameBeforePointing|TestSameChallengeNameOrdersDoNotCollide|TestSameDelegatedChallengeNameOrdersDoNotCollide' -count=1`.
  This covers every `newFakeACME` user: `alias_prepoint_e2e_test.go:54`,
  `certimport_e2e_test.go:31`, `certimport_test.go:601`,
  `precert_test.go:586` and `precert_cname_test.go:211`. Before running,
  grep `newFakeACME(` and add any test function the pattern misses.
  Expect PASS.

- [ ] **Step 5: Commit.** Subject: `edge: P-384 keys for wildcard certs and new DNS-01 accounts`.

---

### Task 2: The wildcard layer serves only a certificate the client accepts

Security-relevant: per-task Astra review (AGENTS.md stopping rule 3).

**Files:**
- Create: `internal/edge/wildcardfit.go`
- Modify: `internal/edge/wildcard.go:1179-1205` (`wrapGetCertificate`, `wrapGetCertificateImports`)
- Modify: `internal/edge/edge.go:6211` (pass the new argument)
- Modify: `internal/edge/certimport_test.go:1296`. This test calls `wrapGetCertificateImports` directly, so it takes the fourth argument `exactFor(m, nil)` (plan R1 P1-3).
- Test: `internal/edge/wildcardfit_test.go` (new)

**Interfaces:**
- Consumes: `chooseCert(hello, carlos []*tls.Certificate, imported *tls.Certificate, now time.Time, host string) *tls.Certificate` and `usableAt` (`certimport.go:157-178`); `serverName`, `helloContext`, `parseCertEntry` and `(*certMirror).snapshot`/`localCertificate` (`certsync.go`).
- Produces: `type exactFit func(hello *tls.ClientHelloInfo, name string, now time.Time) *tls.Certificate`. It returns the first of the name's existing CARLOS entries that is `usableAt` and that `hello.SupportsCertificate` accepts, or nil. It never orders, never enters autocert, and remembers nothing.
- Produces: `func exactFor(m *certMirror, local autocert.Cache) exactFit`. It returns nil when both are nil. **No memo (Paul's ruling, 2026-12-21, after plan round 2):** it checks candidates lazily, in this order, and stops at the first fit:
  1. snapshot `<host>`, when `m != nil`;
  2. local `<host>`;
  3. snapshot `<host>+rsa`;
  4. local `<host>+rsa`.

  Each local candidate is read straight from `local.Get` and parsed with `parseCertEntry`, so a certificate just written to disk is seen at once. That is why both sources are offered: the snapshot can hold an expired or superseded entry while disk holds its replacement (`certsync.go:326-338`, `:1704-1709`; plan R1 P1-1, R2 P1-1). Before any read, `name` must pass `domains.NormalizeAliasHost` unchanged (lowercase, label syntax, an interior dot). Otherwise nothing is read and the result is nil (plan R2 P2-1).
- Produces: `wrapGetCertificateImports(w *wildcardManager, inner func(*tls.ClientHelloInfo) (*tls.Certificate, error), imported func(string) bool, exact exactFit)`. `wrapGetCertificate(w, inner)` passes `nil, nil`, which behaves exactly as today. That matters for devbox (`devbox.go:321`) and the existing tests.

Behaviour (spec §1). A tls-alpn-01 hello and an `imported` name return
`inner(hello)` as today. Coverage keeps today's matching: `c :=
w.certFor(hello.ServerName)`, on the raw SNI. The import check and the exact
lookup use `name := serverName(hello.ServerName)`, as the import layer
does (plan R3 P2-1). If `c` is non-nil:

- With `exact == nil`, return `c`, which is today's behaviour.
- With `usableAt(c, name, now)` and `hello.SupportsCertificate(c) == nil`, return `c`. `certFor` checks only `NotAfter` (`wildcard.go:362-379`), so this also catches a wildcard not yet valid (plan R1 P1-2).
- Otherwise, `fit := exact(hello, name, now)`. If `fit != nil`, return it. Else return `c`.

With no wildcard, return `inner(hello)`. The fast path reads nothing
locally. Only a hello that the wildcard does not suit reaches the disk:
at most two small page-cached reads, and none when the snapshot's `<host>`
fits.

- [ ] **Step 1: Write the failing tests** in `wildcardfit_test.go`. Build
  the wildcard as `TestWildcardObtainOverDNS01` does (fake CA, P-384 after
  Task 1). Build exact entries as genuine fake-CA leaves: P-256 under
  `<host>` and RSA-2048 under `<host>+rsa`, written to an
  `autocert.DirCache` in autocert's PEM layout. `modernHello` is
  `certimport_test.go:120`. A "default hello" is a TLS 1.3 hello offering
  `ECDSAWithP384AndSHA384`, `ECDSAWithP256AndSHA256` and `PSSWithSHA256`,
  with groups `X25519MLKEM768, CurveP384, CurveP256`.
  - `TestWildcardFitServesWildcardWhenSupported`: a default hello gets the P-384 wildcard.
  - `TestWildcardFitPrefersCompatibleExact`: `modernHello` gets the P-256 `<host>` leaf, and `modernHello.SupportsCertificate(got) == nil`.
  - `TestWildcardFitFallsBackToWildcard`: with no exact entry, `modernHello` gets the wildcard and no error, and `inner` is never called (counting stub).
  - `TestWildcardFitSkipsUnusableExact`: with an exact `<host>` entry that has expired, and a `<host>+rsa` entry for another name, `modernHello` gets the wildcard.
  - `TestWildcardFitLeavesALPNAndImports`: an `acme-tls/1`-only hello, and a name for which `imported` returns true, both reach `inner` (counting stub returns a sentinel).
  - `TestWildcardFitNoStoreReadsLocalCache`: `exactFor(nil, dirCache)` with the P-256 entry on disk. `modernHello` gets it.
  - `TestWildcardFitNeverOrders`: every case above runs with the fake CA, and `ca.counts()` orders are unchanged across the calls.
  - `TestWildcardFitStaleSnapshotLiveDisk`: the snapshot `<host>` is an expired P-256 leaf, and disk `<host>` is a live P-256 leaf with a different serial. `modernHello` gets the disk leaf.
  - `TestWildcardFitFutureWildcard`: the wildcard's `NotBefore` is an hour ahead, and a live exact entry exists. A default hello gets the exact entry.
  - `TestWildcardFitReadsLazily`: a counting cache (`certsync_test.go:430-441`). A default hello makes 0 `Get` calls. When the snapshot's `<host>` fits `modernHello`, there are 0 `Get` calls. With no snapshot entry, `modernHello` makes 1 `Get` when local `<host>` fits, and 2 when nothing fits (plan R2 P2-2).
  - `TestWildcardFitSeesFreshWrite`: an incompatible hello first finds no exact entry and gets the wildcard. Then `local.Put` writes a valid P-256 `<host>`, with the snapshot left unchanged. The very next `modernHello` gets that leaf. Repeat with an expired local entry replaced by a live one (plan R2 P1-1).
  - `TestWildcardFitRejectsMalformedName`: call `exactFor` directly. A name with `_`, with an empty label, in uppercase, or ending in a dot returns nil, with 0 `Get` calls (plan R2 P2-1, R3 P2-1).
  - `TestWildcardFitMixedCaseSNI`: through the wrapper, `modernHello` with a mixed-case SNI under a covered parent still finds the lowercase exact entry.
  - `TestWildcardFitRSAFallback`: use `rsaOnlyHello` (`certimport_test.go:131-140`), with a live P-256 `<host>` entry. In case (a) the RSA entry is in the snapshot; in case (b) it is local only. Each returns the exact RSA leaf, with `SupportsCertificate == nil`, the order count unchanged, and `inner` not called. Case (a) makes exactly 1 `Get` call, for local `<host>` (plan R3 P2-2).

- [ ] **Step 2: Run them and confirm they fail.**
  `go test ./internal/edge -run TestWildcardFit -count=1`. Expect a compile
  failure: `exactFor` is undefined.

- [ ] **Step 3: Implement** `wildcardfit.go` (`exactFit`, `exactFor`) and
  the new branch in `wrapGetCertificateImports`. In `edge.go:6211`, pass
  `exactFor(mirror, certCache)`. Update the doc
  comment on `wrapGetCertificateImports` to state the invariant from spec §1.

- [ ] **Step 4: Run the tests.**
  `go test ./internal/edge -run 'TestWildcardFit|TestWildcard|TestCertImport|TestDevbox|TestSteering' -count=1`.
  Expect PASS.

- [ ] **Step 5: Commit.** Subject: `edge: wildcard layer serves a certificate the client accepts`.

- [ ] **Step 6: Astra task review.** Brief from
  `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, as
  `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-pq-cert-keys-task2.md`. The
  diff is Task 2's commit. What to check: no path orders; tls-alpn-01 and
  import precedence are unchanged; nil `exact` is byte-identical behaviour;
  what an attacker-chosen hello can make the layer serve. Run it, commit the
  findings unedited, and fix within the round budget.

---

### Task 3: Extract `edgeServerTLSConfig` (no behaviour change)

**Files:**
- Modify: `internal/edge/edge.go:6160-6271`. The block moves into a new method in `internal/edge/edgetls.go`.
- Test: `internal/edge/edgetls_test.go` (new)

**Interfaces:**
- Produces: `func (e *Edge) edgeServerTLSConfig(certCache autocert.Cache, mirror *certMirror, perHostClient *acme.Client) (*tls.Config, *autocert.Manager)`. The return values are unnamed, and the body ends with `return tlsCfg, m` (plan R1 P1-4).
  - The body is the moved block, from the `m :=` at `edge.go:6160` through `tlsCfg.GetCertificate = getCert` at `:6271`. That includes `perHostCert` and its warm, `wm`, the pre-issuer, the import reconciler, the `e.OnServing` registrations and the `preBind` steps.
  - Two edits only. The block assigns `endStep = …` (`:6206`), but its declaration (`:5981`) stays behind, so the method declares its own with `endStep := …` at its first use. And move whatever imports the move leaves unused in `edge.go` (autocert, at least) to `edgetls.go`.
  - `perHostClient` is assigned to `m.Client` when non-nil, before any use of `m`. Production passes nil, which leaves autocert's default, as today.
  - `RunWithActivatorReady` (`edge.go:5942`) calls it, and keeps `m` for `m.HTTPHandler` at `:6288`.

- [ ] **Step 1: Write the test** `TestEdgeServerTLSConfigWiresTheChain`.
  On a test `Edge` with no store, call
  `edgeServerTLSConfig(autocert.DirCache(tmp), nil, &acme.Client{DirectoryURL: deadDirectory(t)})`.
  Assert three things: `tlsCfg.GetCertificate != nil`; `tlsCfg.NextProtos`
  contains `acme.ALPNProto`; and `m.Client.DirectoryURL` is the dead
  directory.

- [ ] **Step 2: Run it and confirm it fails** (method undefined):
  `go test ./internal/edge -run TestEdgeServerTLSConfig -count=1`.

- [ ] **Step 3: Move the block.** Check that `git diff -M` reads as a pure
  move plus the signature and the two returns.

- [ ] **Step 4: Run the test**, plus the tests that cover Run's wiring:
  `go test ./internal/edge -run 'TestEdgeServerTLSConfig|TestCertSyncE2E|TestPreBind|TestPrebind|TestRun' -count=1`.
  Add `TestEdgeBindsAndServesFromDiskWithEveryStoreReadHeld`
  (`prebind_child_test.go:51`) to that `-run` pattern (plan R1 P2-4).
  Expect PASS. Then run `go vet ./internal/edge`.

- [ ] **Step 5: Commit.** Subject: `edge: build the server TLS config in one function`.

---

### Task 4: End-to-end handshake tests

**Files:**
- Test: `internal/edge/edgetls_e2e_test.go` (new)

**Interfaces:**
- Consumes: `edgeServerTLSConfig` (Task 3). The harness is the store-backed
  box from `certsync_e2e_test.go:430-472`: test store, mirror, registry
  names, `CARLOS_ACME_DIRECTORY` set to the fake CA through `t.Setenv`, and
  `perHostClient` pointed at the fake CA. `testIssuerEdge` leaves `e.reg`
  nil, and the wildcard manager's refresh dereferences it
  (`wildcard.go:1118`). So the harness opens a temporary registry, as
  `wildcard_parents_test.go:156-161` does, sets a static wildcard parent
  through the env var `demoWildcardDomains` reads, and sets every env var
  `newWildcardFromEnv` reads with `t.Setenv` (plan R1 P1-5). The DNS-01
  fixture uses `cnames(nil)` (`precert_test.go:192`) and stores its
  certificate and key in autocert's PEM layout. The import fixture
  follows `certimport_e2e_test.go:34-71`, but its `e2eCA` is built from the
  fake ACME root and key, so the imported leaf verifies against
  `ca.rootPool()` (plan R2 P2-3). One handshake to `imp.example.com` goes
  through the extracted chain. It checks the imported leaf, and that the
  order count is unchanged. Also consumes `modernHello` and Task 1's P-384
  root. The listener is `127.0.0.1:0`. Clients verify against
  `ca.rootPool()`.

Names used below:
- `w.<parent>` is a wildcard-covered name.
- `exact.<parent>` holds a P-256 exact entry, issued through
  `dns01OrderFunc` (`preIssueKeyCurve`), for the overlap test.
- `solo.example.com` is outside every wildcard parent, and holds a genuine
  P-256 exact entry. It is the strict client's negative control (plan R1
  P1-7): no wildcard can answer for it.
- `host.example.com` is per-host, seeded with genuine P-256 `<host>` and
  RSA-2048 `<host>+rsa` entries.
- `imp.example.com` has an import.

- [ ] **Step 1: Write the tests.**
  - `TestEdgeTLSNegotiatesHybrid`: dial `w.<parent>` once per row of spec
    §3's table. Assert `ConnectionState().CurveID`: default config gives
    `X25519MLKEM768`; `[X25519MLKEM768]` gives `X25519MLKEM768`;
    `[SecP256r1MLKEM768]` gives `SecP256r1MLKEM768`; `[SecP384r1MLKEM1024]`
    gives `SecP384r1MLKEM1024`; `[CurveP384]` with `MinVersion` TLS 1.3
    gives `CurveP384`. Each leaf is ECDSA P-384.
  - `TestEdgeTLSPerHostToday`: dial `host.example.com` and assert the
    served leaf type. Default config gets ECDSA P-256. `[X25519MLKEM768]`,
    `[SecP384r1MLKEM1024]` and `[CurveP384]` get RSA (their groups lack
    P-256; `autocert.go:327-371`). `[CurveP256]` gets ECDSA. Every
    handshake succeeds. The comment says the bump branch changes this
    table.
  - `TestEdgeTLSWildcardOverlap` (spec §1). Before any wildcard exists,
    `modernHello` on `exact.<parent>` gets the P-256 exact leaf. Then a
    P-384 wildcard for `<parent>` is obtained through the fake CA. After
    that, `modernHello` still gets the exact leaf, and a default client
    gets the wildcard. In both phases, assert the leaf and
    `SupportsCertificate == nil`. Read the order count around each
    handshake separately and assert it unchanged each time. Assert exactly
    one more order across the explicit wildcard `obtain` (plan R1 P1-6).
  - `TestEdgeTLSWildcardOnlyBoundary`: `modernHello` on `w.<parent>`, a
    name with no exact entry, returns the P-384 wildcard, and
    `modernHello.SupportsCertificate(c) != nil`.
  - `TestEdgeTLSStrictClient` (parent side). First, an ordinary client on
    TLS 1.2 to `solo.example.com` succeeds, and its leaf is P-256. Then it
    starts the child, `os.Args[0] -test.run=^TestEdgeTLSStrictClientChild$`,
    with `GODEBUG=tlsauth=no256ecc` and `PQ_STRICT_ADDR`, `PQ_STRICT_ROOT`
    (a PEM path in `t.TempDir()`) and `PQ_STRICT_NAMES` in the env. The
    child must exit 0.
  - `TestEdgeTLSStrictClientChild` skips unless `PQ_STRICT_ADDR` is set.
    A TLS 1.3 handshake to `w.<parent>` must succeed. A TLS 1.2 handshake
    to `solo.example.com`, the same configuration the parent used, must
    fail, with `errors.As` matching a
    `*tls.CertificateVerificationError` whose `UnverifiedCertificates[0]`
    public key is P-256.
  - `TestMirrorAgreesWithAutocert` (spec §3). For each hello, compare the
    entry `helloSupportsECDSA` picks with the leaf
    `offlineManager(t, cache, nil).GetCertificate` (a nil policy admits
    every host) returns from the
    same `host.example.com` cache. Assert that `GetCertificate` returns no
    error (any order fails offline). The hellos, each with every field
    spelled out:
    - hybrid-only TLS 1.2+1.3;
    - TLS 1.3-only, TLS 1.3 suites, `ECDSAWithP384AndSHA384` only;
    - TLS 1.2 with `CurveP384` only;
    - RSA-only TLS 1.2;
    - TLS 1.3 without `ecdsa_secp384r1_sha384`;
    - `warmHello("host.example.com")`.

- [ ] **Step 2: Run them under the pinned toolchain.** The default `go` on
  docs-t1 is go1.26.10, which has no `tlsauth` policy (plan R1 P2-4):
  `. .amadan/go-toolchain.sh && go test ./internal/edge -run 'TestEdgeTLS|TestMirrorAgreesWithAutocert' -count=1 -v`.
  Expect PASS. These pin current behaviour plus Tasks 1 to 3. A failure
  means a wiring mistake or a wrong expectation: re-read the cited rule
  before changing an expected value, and say in the commit body which
  expectation moved and why.

- [ ] **Step 3: Watch one fail.** Change `wildcardKeyCurve` to P-256
  temporarily. `TestEdgeTLSStrictClient` and the P-384 leaf assertions must
  fail. Revert.

- [ ] **Step 4: Commit.** Subject: `edge: end-to-end tests for hybrid key exchange and P-384 leaves`.

---

### Task 5: Source guard: `CurvePreferences` and `MaxVersion`

**Files:**
- Modify: `internal/sourceguardtest/sourceguardtest.go`
- Create: `internal/edge/tlskex_guard_test.go`
- Create: fixtures under `internal/edge/testdata/tlsguard/`

**Interfaces:**
- Produces, in sourceguardtest:
  - `EnvFor(goos, goarch string) []string`, which appends `GOOS`, `GOARCH`, `CGO_ENABLED=0` and `GOWORK=off`. `Env()` stays and returns `EnvFor("linux", "amd64")`.
  - `LoadFor(t testing.TB, root, goos, goarch string, overlay map[string][]byte, paths []string) []*packages.Package`. `Load` stays as `LoadFor` with linux/amd64.
  - `ShippedTargets(t testing.TB, root string) [][2]string`, which parses the `GOOS=… GOARCH=…` pairs from `.amadan/checks/cross` and adds linux/amd64. It fails the test if it finds fewer than 6 distinct targets.
- Produces, in the guard file: `tlsGuardModuleDirs(t, root) []string`, which is the root plus each local-directory `replace` in go.mod, read with `golang.org/x/mod/modfile` if it is already a dependency, else a line parse.

Algorithm (spec §2a, §2c):
1. Walk each module dir with the skip rules of `sgIgnoredFiles`
   (`sealkey_guard_test.go:290-330`) and parse every non-test `.go` file.
   Each file with an `*ast.Ident` named `CurvePreferences` or `MaxVersion`
   is a candidate.
2. Type-check every package holding a candidate with `LoadFor`, once per
   shipped target. Packages are named by import path; replaced modules
   resolve through the root module.
3. On each, find by `TypesInfo.Uses` or `Selections` any use of the field
   object `crypto/tls.Config.CurvePreferences`, and refuse it. For
   `crypto/tls.Config.MaxVersion`, refuse any use where the field is
   written (`sourceguardtest.Writes`, composite-literal keys included)
   with a value other than the constant `crypto/tls.VersionTLS13`,
   resolved by identity.
4. A candidate file that no shipped target compiles is refused outright,
   with its path listed.

The failure message names each file:line and says to talk to Paul before
adding an allowlist entry. Both allowlists start empty.

- [ ] **Step 1: Write the fixtures and tests.** Fixtures are laid with
  `overlay` over the real package `internal/version`:
  - `curvelit`: `&tls.Config{CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}`
  - `curveappend`: `cfg.CurvePreferences = append(cfg.CurvePreferences, tls.X25519)`
  - `curveaddr`: `p := &cfg.CurvePreferences`
  - `curveread`: `_ = len(cfg.CurvePreferences)`
  - `curvecopy`: `copy(cfg.CurvePreferences, x)`
  - `maxv12`: `cfg.MaxVersion = tls.VersionTLS12`
  - `maxv13ok`: `cfg.MaxVersion = tls.VersionTLS13`, which must pass
  - `windowsonly`: three files. `t_windows.go` has `type cfgT = tls.Config`.
    `t_other.go` has `//go:build !windows` and `type cfgT struct{ MaxVersion uint16 }`.
    `shared.go` has `func f(c *cfgT) { c.MaxVersion = 0x0303 }`. It must be
    caught on windows/amd64 and windows/arm64, and on no other target. The
    guard collects the set of targets per finding before it deduplicates by
    file (plan R1 P2-2). The candidate walk reads overlay files as well as
    the disk, so the plan9 fixture is seen.
  - `ignored`: `//go:build plan9` with a `CurvePreferences` use, which must be refused as uncompiled.

  Tests:
  - `TestTLSKeyExchangeStaysHybrid` runs on the real tree and must pass today.
  - `TestTLSKeyExchangeGuardCatches` has one subtest per fixture, each asserting that the guard reports exactly that fixture's file. `maxv13ok` asserts nothing is reported.

- [ ] **Step 2: Run it and confirm the fixtures fail as designed.**
  `go test ./internal/edge -run 'TestTLSKeyExchange' -count=1 -v`. Then run
  `go test ./internal/sourceguardtest ./internal/console ./internal/appconfig -run 'Guard|Sealer|Opener|Seal' -count=1`
  to check the existing guards with the unchanged `Env`/`Load`.

- [ ] **Step 3: Commit.** Subject: `edge: guard that no shipped code sets TLS curves or caps TLS 1.2`.

---

### Task 6: GODEBUG guard, and GOWORK=off in the release recipes

**Files:**
- Modify: `Makefile:25-30,46-47`. Add `GOWORK=off` to the `build`,
  `build-console` and `media-image-binary` recipes, beside `CGO_ENABLED=0`.
- Modify: `internal/edge/tlskex_guard_test.go`
- Create: fixtures under `internal/edge/testdata/tlsguard/godebug/`

**Interfaces:**
- Consumes: `ShippedTargets`, `EnvFor` (Task 5).
- Produces: `tlsGodebugNames = []string{"tlsmlkem", "tlssecpmlkem", "tlsdemote256ecc", "tlskex", "tlsauth"}`.

Checks (spec §2b):
1. For each shipped target, run `go list -f '{{if eq .Name "main"}}{{.ImportPath}}|{{.DefaultGODEBUG}}{{end}}' ./...` with `EnvFor(goos, goarch)` (and `-overlay` for fixtures). Fail on any `name=` from `tlsGodebugNames` in any package's value.
2. Fail if `go.work` exists at the module root.
3. Every Makefile line that runs `go build` contains `GOWORK=off`.
4. No file under `Makefile`, `.amadan/`, `scripts/` or `infra/` contains `runtime.godebugDefault`.
5. No file under `internal/host/units`, `infra` or `.amadan` contains a `GODEBUG` assignment naming any of `tlsGodebugNames`. No non-test Go string literal in the module dirs (Task 5) contains any name in `tlsGodebugNames` followed by `=` (plan R1 P2-3). `UnsetEnvironment=… GODEBUG …` (`carlos-demo-build@.service:29`) names none, and must pass.

- [ ] **Step 1: Write the tests.**
  - `TestTLSGodebugDefaultsKept` runs on the real tree; it passes after the Makefile edit and fails before it.
  - `TestTLSGodebugGuardCatches` has one subtest per fixture. Each is an overlay adding a file to the root `package main`:
    - `//go:debug default=go1.23` (caught on every target);
    - `//go:debug default=go1.25` (`tlssecpmlkem`);
    - `//go:debug tlsmlkem=0`;
    - a darwin-only file (`//go:build darwin`) with `//go:debug default=go1.23`, caught on darwin/* and on no other target;
    - a non-test Go literal `"GODEBUG=tlskex=pq"` used to build a child process environment, and one with `tlsauth=no256ecc`, each caught by check 5;
    - a go.mod `godebug tlsmlkem=0` line. If `go list -overlay` does not take a go.mod overlay, copy a minimal module (go.mod plus one main file) into `t.TempDir()` and run the same check there. Say which in a comment.

- [ ] **Step 2: Run it and confirm the real-tree test fails before the
  Makefile edit**, then passes after it:
  `. .amadan/go-toolchain.sh && go test ./internal/edge -run 'TestTLSGodebug' -count=1 -v`.

- [ ] **Step 3: Commit.** Subject: `edge: guard the built-in TLS GODEBUG of every shipped target`.

---

### Task 7: Handshake cost, measured

**Files:**
- Test: `internal/edge/edgetls_bench_test.go` (new)

- [ ] **Step 1: Write `BenchmarkEdgeTLSFullHandshake`**, with
  sub-benchmarks `P256` and `P384`. It serves a self-signed leaf of each
  curve through a plain `tls.Config` and runs full handshakes with session
  tickets off, in-process over `net.Pipe`.

- [ ] **Step 2: Run on docs-t1:**
  `go test ./internal/edge -run '^$' -bench BenchmarkEdgeTLSFullHandshake -benchtime 2000x -cpu 1`.
  Record ns/op for both. For arm64, only if an arm64 Linux host is
  already reachable without new infrastructure, build with
  `GOOS=linux GOARCH=arm64 go test -c -o "$TMPDIR/pq-edge-arm64.test" ./internal/edge`
  (plan R3 P2-3). Then run it there with `-test.run '^$' -test.bench
  BenchmarkEdgeTLSFullHandshake -test.benchtime 2000x -test.cpu 1`, require
  results for both curves, and remove the binary. Otherwise state that only
  amd64 was measured. Put the numbers in the branch description, not in a
  file.

- [ ] **Step 3: Commit.** Subject: `edge: benchmark full TLS handshakes on P-256 and P-384 leaves`.

---

### Task 8: Census and inventories

- [ ] **Step 1:** `make census-card`. Write CLAIMS from the units the card
  actually lists, never from this plan's guess (plan R1 P2-5), since
  `census-propose` refuses a claim for a change the census does not see
  (`census_propose_test.go:278-298`). Expect `RunWithActivatorReady`
  (already a row, `plan14-root-reads-startup-bind-before-caches.tsv:7`) and
  the `internal/edge` source envelope. The Makefile and test files are out
  of scope.

  The census review brief names these explicitly, even where they get no
  row of their own: `(*wildcardManager).obtain` (`wildcard.go:757-758`),
  `dns01Order`, `dns01AccountKey`, `dns01OrderFunc`,
  `wrapGetCertificateImports` and `exactFor`, and the extracted
  `edgeServerTLSConfig`. The one new read is in `exactFor`. It reads
  `<host>` and `<host>+rsa` from the edge's own autocert cache directory:
  the same entries `certMirror.localCertificate` already reads. The key is
  a hostname the TLS client sent, normalised by `serverName` and accepted
  only if `domains.NormalizeAliasHost` leaves it unchanged.
- [ ] **Step 2:** Write a CLAIMS file in `$TMPDIR`, one line for each unit
  the card lists: `<file>:<unit><TAB><what changed>`. Describe the one new
  read exactly as Step 1 does.
- [ ] **Step 3:** `make census-propose NAME=pq-cert-keys CLAIMS=$TMPDIR/<file>`.
  Commit the overlay, its chain line and the card. Remove the CLAIMS file.
- [ ] **Step 4: Record-write census (plan R2 P1-2).** Task 1 changes two
  declarations pinned in `internal/provision/plan9_b8_census_test.go:786,788`:
  `wildcardManager.obtain` and `dns01AccountKey`. Add
  `internal/provision/pq_cert_keys_census_test.go` with
  `pqCertKeysWriteCensusInventory() []censusEntry`. It wraps
  `edgeImageResize2WriteCensusInventory()` and re-pins only those two
  units, keeping `nonrecord` and `sel:Put`, in the pattern of
  `edge_image_resize_2_census_test.go:23-38`, and panics on an unlisted
  re-pin. Point `plan9_b8_census_test.go:369` at it. Re-pin any other
  unit the test reports only after reading its writes, and list each one
  in the census review brief.
  `. .amadan/go-toolchain.sh && go test ./internal/provision -run '^TestPlan9B8RecordWriteCensus$|TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1`
  must pass.
- [ ] **Step 5:** Astra census review, briefed from the template, with the complete inventory from Steps 1 to 4 (plan R3 P3-2). It gives
  a verdict per unit and envelope. Record the verdict, the reviewer and the
  tip on #280.
- [ ] **Step 6:** Run `make gitleaks` and the hand-kept inventory tests the
  card names, with `-run` for each. Add entries only where they fail.
  Commit.

---

### Task 9: Whole-branch review and handoff

- [ ] **Step 1:** Run the whole-branch Astra review from the template:
  `main..pq-cert-keys`, three rounds at most. Commit the brief and findings
  unedited. Fix P1s and P2s; P3s go on the branch's follow-up list.
- [ ] **Step 2:** Run the local gate on the changed packages only:
  `gofmt -l internal/edge internal/sourceguardtest internal/provision`,
  `go vet ./internal/edge ./internal/sourceguardtest`,
  `GOOS=darwin GOARCH=arm64 go build .`, and `make code-health`
  (AGENTS.md: required before pushing Go; plan R2 P2-4), all under
  `. .amadan/go-toolchain.sh`.
- [ ] **Step 3:** Make the tip commit carry `CI-Checks: all`. Push with
  `git push origin pq-cert-keys`. Read
  `amadan ci status carlos/platform -branch pq-cert-keys` until it passes,
  and fix anything red.
- [ ] **Step 4:** Describe the branch (`amadan branch describe`): what
  changed, the benchmark numbers, and how Paul checks it after a dev roll.
  The check: `openssl s_client -connect <host>:443 -servername x.<apps domain> </dev/null 2>/dev/null | openssl x509 -noout -text | grep -A1 'Public Key Algorithm'`
  shows a 384-bit key once the wildcard has renewed. Then write the handoff,
  post on #1735, and bring Paul a short summary ending "say merge".

## Self-review notes

- Spec coverage:
  - §1 is Tasks 1, 2 and 4.
  - §2a and §2c are Task 5; §2b is Task 6.
  - §3 is Tasks 3 and 4.
  - §4 is out of this branch (requirements only).
  - The benchmark is Task 7; the census is Task 8.
- The follow-ups (the per-host bump; the 2027-02-15 check on #83663) go in
  the handoff, not in tasks.

## Review history

- Plan round 1 (Astra, `CODEX-FINDINGS-pq-cert-keys-plan-R1.md`): NOT
  READY, 7 P1, 5 P2, 1 P3. All accepted.
  - Task 2: P1-1 (candidates from both the snapshot and the disk), P1-2
    (`usableAt` on the fast path), P1-3 (the existing test caller) and P2-1
    (`localEntryCache`).
  - Task 3: P1-4 (unnamed returns, local `endStep`, imports) and P3-1 (the
    real function and line).
  - Task 4: P1-5 (registry and env in the harness), P1-6 (counting orders
    per handshake) and P1-7 (`solo.example.com` control).
  - Task 5: P2-2 (both Windows targets).
  - Task 6: P2-3 (all five names in Go literals).
  - Tasks 1, 3 and 4: P2-4 (pinned toolchain, fake-CA users, autocert's
    account key, nil policy, the startup test).
  - Task 8: P2-5 (claims from the card).
- Plan round 2 (Astra, `CODEX-FINDINGS-pq-cert-keys-plan-R2.md`): NOT
  READY, 3 P1, 4 P2, 1 P3. All of round 1's findings are resolved apart
  from P1-1. That one recurred as R2 P1-1, the second round in the
  certificate-compatibility family, from the local cache's remembered
  misses. **Paul ruled on 2026-12-21 to drop the cache:** check the
  snapshot first, then read the disk directly, lazily, and only for a
  validated hostname (Task 2).
  - R2 P1-2: record-write census (Task 8, step 5).
  - R2 P1-3: `Equal`, not `D` (Task 1).
  - R2 P2-1: hostname validation (Task 2).
  - R2 P2-2: lazy reads (Task 2).
  - R2 P2-3: import fixture CA (Task 4).
  - R2 P2-4: `make code-health` (Task 9).
  - R2 P3-1 is on the follow-up list.

  Round 3 is the last without Paul's go.
- Plan round 3 (Astra, `CODEX-FINDINGS-pq-cert-keys-plan-R3.md`): READY
  AFTER FIXES, no P1, 3 P2, 2 P3. All of round 2's findings are resolved.
  Fixed without another round:
  - P2-1: raw SNI for coverage, `serverName` for lookups (Task 2).
  - P2-2: RSA fallback tests (Task 2).
  - P2-3: the arm64 build command (Task 7).
  - P3-1: the fake-CA tests named in the command (Task 1).
  - P3-2: the record-write census runs before the census review (Task 8).

  The plan review is closed.
