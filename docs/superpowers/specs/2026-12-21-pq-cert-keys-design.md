# P-384 certificate keys and a post-quantum TLS guard

**Status: approved by Paul on 2026-12-21 at revision 4 (57e46f3db), with
approach A.** Per-host and exact names wait for upstream golang/go#83663.
If it has not merged by 2027-02-15, Paul gets approach B to decide on.

Item 2 of the post-quantum order of work (discussion #1735). Base: main
08386e72d, Go toolchain go1.26.12, golang.org/x/crypto v0.62.0 (main's
go.mod; an uncommitted go.mod in the shared checkout is not main).

## Why

The NSA advisory of 2026-12-01 asks for an immediate move to post-quantum
cryptography. Filippo Valsorda's reading of it is that P-256, X25519 and
Ed25519 may be weaker than believed. The advisory still accepts P-384 for
ECDH and ECDSA.

Go is already acting on it. The Go blog of 2026-12-17
(go.dev/blog/go-256ecc-pqc) and the go1.26.12 source
(`crypto/tls/defaults.go:25-40`, `internal/godebugs/table.go:68-74`) show
what our pinned toolchain does:

- Key exchange defaults to `X25519MLKEM768, SecP256r1MLKEM768,
  SecP384r1MLKEM1024`, then `P384, P521, X25519, P256`. TLS 1.3 servers and
  all clients prefer P-384 to X25519 and P-256. `tlsdemote256ecc=0`,
  `tlsmlkem=0` and `tlssecpmlkem=0` undo this.
- `GODEBUG=tlsauth=no256ecc` makes a Go peer refuse P-256 and Ed25519
  certificate keys. It still accepts RSA, P-384 and P-521. The blog says Go
  plans the same for publicly trusted chains, after Chrome, Apple, Mozilla
  and Microsoft stop trusting P-256 CA keys on 2027-03-15.
- The Go 1.28 draft notes (read 2026-12-21) say nothing about certificate
  keys beyond the blog.

Upstream autocert is moving as well. golang/go#83663 ("update default
cryptographic algorithms", Go security team, 2026-12-04, after Let's
Encrypt's guidance of 2026-12-03) has a stack of open CLs. All five were
last updated 2026-12-14, and none is reviewed or merged:

| CL | What | autocert.go lines (+/−) |
|---|---|---|
| 714280 | Pebble integration tests | test only |
| 870823 | document and test ECDSA certificate selection | 18/0 |
| 870824 | check the ECDSA signature scheme when TLS 1.3 is offered | 11/4 |
| 870825 | serve ECDSA certificates to TLS 1.3-only clients (fixes #50522) | 13/4 |
| 870826 | P-384 and RSA-3072 by default; cached P-256 and RSA keys under 3072 bits count as cache misses, so they reissue | 20/4 |

Account keys stay P-256 upstream for now (#83663, #80381). None of this is
in x/crypto v0.62.0, tagged 2026-12-15.

**What waiting costs, and what it doesn't.** A certificate key only
authenticates the handshake. Traffic recorded today cannot be decrypted
later because of a weak certificate key, since the session keys come from
the key exchange. That is hybrid post-quantum already, and this branch
guards it. The cost of a P-256 leaf is narrower: a client running
`tlsauth=no256ecc` cannot reach that host, and that set of clients grows.

## Goals

1. TLS key exchange stays hybrid post-quantum. Guard tests fail if
   production code or build settings take the hybrid groups out, and an
   end-to-end test proves what the production edge handshake negotiates.
2. Every wildcard certificate key the edge generates is ECDSA P-384, and
   the next order replaces each existing wildcard. These are the names the
   platform itself serves: account subdomains and configured parents.
3. Per-host certificate keys become P-384, or
   RSA-3072 for clients that cannot use ECDSA. When that happens depends on
   the approach Paul picks below.
4. The reissue burst that the per-host change causes stays inside Let's
   Encrypt's rate limits, and nobody loses a working certificate during it.
   This spec states the requirements (§4); the pacing design gets its own
   short spec, written with the per-host change.

## Non-goals

- **The console's `keymail-sign` key** (`internal/console/store.go:3646`).
  It is an ECDSA P-256 key that signs envelopes to Keymail's app API, which
  pins P-256 in a grant (`store.go:3617-3619`, used at `server.go:2074`). It
  is not a TLS key, and it is a protocol shared with another project. It
  belongs to the signature work (item 3) and Keymail's `keymail1` job.
- **Web Push VAPID keys** (`internal/pusher/config.go:310`). RFC 8292
  requires P-256.
- **Imported customer certificates** (`internal/console/apidomaincert.go:230`).
  We accept P-256 or P-384 keys that the customer made. Refusing P-256 would
  break their certificates, and the choice is theirs.
- **Existing ACME account keys.** They sign ACME requests (JWS), not
  handshakes, so nothing recorded today depends on them. Moving them needs
  ACME key rollover, which goes with the signature work. A new DNS-01
  account key becomes P-384 (below), which costs nothing. Upstream keeps
  autocert's account keys on P-256.
- **Key-exchange ECDH sites** (`ecdh.P256()` in `appconfig`, `dbreads`,
  `signin`, `console/keymail*`). They are item 1 and its follow-ups.
- **TLS-ALPN-01 validation certificates** (R1 P3-11). autocert builds them
  through `acme.Client.TLSALPN01ChallengeCert` (`autocert.go:804-812`),
  whose default key is P-256 (`acme/acme.go:785-789`), and upstream's
  CL 870826 leaves them P-256 too. They are served only for handshakes
  that ask for ACME validation (the `acme-tls/1` protocol,
  `autocert.go:277-288`), while a validation is pending (R2 P3-8). So
  "every certificate key" in this spec means the certificates that ordinary
  handshakes are served.
- **Forcing `tlskex=pq` or `tlskex=no256ecc` on the edge.** Both are
  process-wide and fixed at start. On the public edge they would refuse
  ordinary clients.
- ML-DSA certificates (Go 1.27), SSH host keys, a Go bump, rolling or
  releasing.

## Approaches for per-host certificates

autocert has no key setting. In v0.62.0 it makes P-256 keys in `certState`
(`autocert.go:635-639`), renews with the same key (`renewal.go:76, 122`),
and picks its RSA-2048 certificate for any hello whose `supported_groups`
leave out P-256 (`autocert.go:327-360`). The cert mirror keeps a copy of
that rule, `helloSupportsECDSA` (`certsync.go:1900`), and the two must agree.
Otherwise the mirror serves one type and autocert the other for the same
hello.

**A. Wait for upstream (recommended).** This branch ships the guards and
the wildcard change. Per-host P-384 arrives as a separate small branch: bump
x/crypto once the stack is merged and tagged, update the mirror's copy of
the ECDSA rule, and add the pacing, with its own short spec meeting §4's
requirements. No fork and no maintenance burden; we get the Go security team's
reviewed code. Cost: per-host names stay P-256, and the RSA fallback stays
2048-bit, until the stack lands. Nobody knows when that will be. x/crypto
tags about monthly, so mid-January 2027 is the earliest. If the stack has not
merged by **2027-02-15**, I come back to Paul with B.

**B. A temporary fork of exactly that stack.** Vendor autocert v0.62.0 into
`third_party/autocert` with the production hunks of 870823 to 870826 and
nothing else, and drop the fork at the bump. Per-host P-384 ships with this
branch. Because CL 870826 treats cached P-256 entries as misses, the
pacing (§4) then has to be designed, reviewed and built on this branch
too, before anything merges. Round 1 found that pacing is the hardest part
of this work. Cost: about 60 changed lines of unreviewed upstream code on
the handshake path, plus the pacing. The census reviews a whole
new package in the root binary. If upstream revises the CLs in review, the
fork has shipped a version that never landed. Each resync before the bump is
a new census card.

**C. Our own per-host ACME.** Replace `autocert.Manager` with our own
issuer, renewal timers and per-host locking. 600 lines or more of new
handshake-path code, redoing what upstream is fixing anyway. Rejected.

## Design (approach A)

### 1. Wildcard certificates

`dns01Order` (`wildcard.go:786`) takes the certificate key's curve as a
parameter instead of hard-coding P-256 at `wildcard.go:819`. The wildcard
manager passes P-384. It already mints a key per order, so each wildcard
becomes P-384 at its next order, 30 days before expiry (`wildcard.go:62`).
Nothing is forced, and no extra orders are placed.

**Exact names stay P-256 on this branch (R2 P1-2).** The pre-issuer
(`precert.go:222-229`) also calls `dns01Order`, for one exact hostname, and
puts the result under the bare `<host>` entry that autocert and the mirror
serve. Their ECDSA test (`autocert.go:327-371`, `certsync.go:1900-1942`)
accepts a hello that offers only `ecdsa_secp256r1_sha256`, such as
`modernHello` (`certimport_test.go:119-129`). A P-384 leaf there fails that
handshake (`crypto/tls/auth.go:203-209`), even though a usable RSA entry
exists. So the pre-issuer passes P-256 until the per-host change, when
autocert's selection checks the P-384 scheme (CL 870824). A regression case
serves `modernHello` against a pre-issued name and expects success.

**The wildcard layer selects by compatibility (Paul's ruling, 2026-12-21,
after round 3; R3 P1-1).** Today the wildcard layer
(`wrapGetCertificateImports`, `wildcard.go:1191-1205`) serves the wildcard
for any covered name, whatever the hello says. Revision 4 changes one step.
For a covered name, the layer serves the wildcard only if
`hello.SupportsCertificate` accepts it. If not, it serves the name's
existing CARLOS entry that the hello accepts: `<host>` first, then
`<host>+rsa`, chosen by certimport's `chooseCert` (`certimport.go:157-167`)
with no import. Those entries come from the mirror's snapshot. On an edge
with no store, they come from the local cache, read directly the way the
mirror's `localCertificate` reads it (`certsync.go:1958`). Nothing in this
step places an order. If no entry fits, the layer serves the wildcard,
exactly as today. A tls-alpn-01 hello and a name the import layer owns
(`imported`) still go down to the inner chain, as now.

That states the invariant in one place: if any certificate already on the
box fits the hello, an ordinary handshake for a covered name gets one that
fits. Tests, through the production chain (§3):

- **Overlap.** An exact-only name holds a P-256 entry, and `modernHello`
  succeeds. Then a P-384 wildcard for its parent arrives. `modernHello`
  still gets the exact entry, and a default client gets the wildcard.
  Before and after, each case checks both the selected leaf and
  `SupportsCertificate`. The fake CA's order counter does not move.
- **Wildcard-only boundary.** A name with no exact entry has nothing else
  to offer, so `modernHello` gets the P-384 wildcard and fails, as stated
  below.

**The compatibility boundary for wildcard-only names (R3 P2-5).** A P-384
leaf in TLS 1.3 needs the client to offer `ecdsa_secp384r1_sha384`. Current
browsers, and the Go, OpenSSL, BoringSSL, NSS, SChannel and Apple stacks,
offer it in their default configuration. A client configured without it
(for example an OpenSSL client with a narrowed `-sigalgs`) fails on a name
covered only by a wildcard. Synthetic-hello cases check both selection and
`SupportsCertificate`, as `certimport_test.go:967-974` already does.

`dns01AccountKey` (`wildcard.go:976`) mints
P-384 when the cache holds no key. A stored key is used as it is:
x/crypto/acme signs ES256 or ES384 according to the key's curve
(`acme/jws.go:228-240`). The fake CA in the edge tests accepts only P-256
account keys (`certsync_e2e_test.go:380-401`), so the account-key change
breaks `TestPreIssueE2E`, `TestWildcardObtainOverDNS01` and the delegated
pre-issuance test (R1 P1-1). The fake CA's JWK decoder is extended to take
P-256 and P-384, parsing by the declared curve. Tests assert three things: a
fresh DNS-01 account is P-384, a stored P-256 account still works, and
autocert's own account key is unchanged.

Readers need no change. `x509.ParseECPrivateKey` (`wildcard.go:552, 968`)
and `tls.X509KeyPair` (`certsync.go:1243`, `domains/certusable.go:44`,
`domains/certimport.go:95`) read P-384 keys. The PEM layout (key, then
chain) is unchanged, so old and new boxes read each other's entries.

What clients see: a P-384 leaf from Let's Encrypt's ECDSA hierarchy, the
same chain as today's ECDSA leaves. TLS 1.3 handshakes sign with
`ecdsa_secp384r1_sha384`. On docs-t1 a P-384
signature costs about 0.17 ms against 0.025 ms for P-256 (go1.26.12, one
core). That is paid once per full handshake; resumed handshakes do not sign.
The plan runs a handshake benchmark on arm64, before and after.

### 2. Guard: `TestTLSKeyExchangeStaysHybrid`

The guard checks the property itself where it can, and refuses whole
mechanisms where it cannot. Main has no production `CurvePreferences` use,
so none is allowed (R1 P2-6, P2-7).

**Boundary (Paul's ruling, 2026-12-21, after round 2).** The guard covers
what the repository decides: its source, and the effective built-in GODEBUG
of every binary it ships. Overrides supplied at run time are operator
territory, are not guarded, and are written down here instead. They are:
the process environment, host.env, the devbox env file
(`devbox_envfile.go:85-117`, which can set `GODEBUG`), and TLS config
decoded from data. The P-384 classical preference is left to Go's defaults,
and the no-`CurvePreferences` rule is what keeps it. No test checks Go's
internal preference order. This settles R2 P1-1, P2-3, P2-4 and P2-5.

**2a. No production code touches `CurvePreferences`.** The guard
type-checks every non-test package of every module the root binary builds
from: the root module and each module its go.mod `replace`s with a local
directory (`./launchctx`, `./third_party/litestream`, `./third_party/ltx`
today, read from go.mod, not hard-coded). It type-checks them once for each
of the six shipped targets in §2b (R3 P2-3), because a shared selector can
resolve to `tls.Config` on one target and to a local type on another. It
also walks the tree for files that none of those builds compile, as
`sealkey_guard_test.go` does. A fixture whose shared assignment reaches a
guarded field only on windows proves the per-target load catches it. Any use of the field
`crypto/tls.Config.CurvePreferences`, found by object identity, is refused:
a read, a write, a composite-literal key, its address, `append` or `copy`.
A config with default preferences never exposes the slice, so no alias or
later `copy` can change it. If a real need comes up, it goes through an
allowlist in the guard, which starts empty and is reviewed whenever it
changes. Negative fixtures, laid over real packages with go list's overlay
(as in `testdata/sealguard`), prove each form is caught.

**2b. Every shipped binary keeps the default GODEBUG.** This replaces
searching for the setting names one source at a time (R1 P1-2). For each
`main` package in the root module, the guard reads `go list -f
'{{.DefaultGODEBUG}}'` once for each shipped target. Those are the five
cross targets in `.amadan/checks/cross` (darwin/arm64, darwin/amd64,
linux/arm64, windows/amd64, windows/arm64) plus linux/amd64. Each run uses
`GOWORK=off` and `CGO_ENABLED=0`, as releases do (R2 P1-1). The go command
computes that value from the files the target selects, the go.mod `go` line,
and a go.mod `godebug` block. It includes `//go:debug` lines, `default=goX.Y`
among them. The guard fails if any target's result sets any of
`tlsmlkem`, `tlssecpmlkem`, `tlsdemote256ecc`, `tlskex` or `tlsauth`. It
also fails on:

- a `go.work` file at the module root. The Makefile's `build`,
  `build-console` and `media-image-binary` recipes gain `GOWORK=off` (R3
  P2-4), so a release built inside an enclosing workspace computes the same
  defaults the guard does. The guard checks that each of those recipes
  sets it.
- a `-X` linker flag naming `runtime.godebugDefault` in the Makefile,
  `.amadan/`, `scripts/` or `infra/` (`cmd/go/internal/work/gc.go:627-647`).
- a `GODEBUG` setting naming any of those five, in a file under
  `internal/host/units`, `infra` or `.amadan`, or in a Go string literal in
  a non-test file. These are repository source, unlike the run-time
  overrides above.

Negative fixtures cover `//go:debug default=go1.23`, `//go:debug
default=go1.25`, `//go:debug tlsmlkem=0`, a go.mod `godebug` line, and a
`//go:debug default=go1.23` in a main-package file built only for darwin. The
version floor reaches only the shipped main packages, through
`DefaultGODEBUG`. The nested modules' own `go` lines
(`third_party/ltx/go.mod:3`, `third_party/litestream/go.mod:3`) set no
GODEBUG for a binary built from the root module, so the guard leaves them
alone.

**2c. MaxVersion.** In the same package set, any write to
`tls.Config.MaxVersion` other than `tls.VersionTLS13` is refused. TLS 1.2
has no hybrid groups.

Dependencies outside these modules, such as the AWS SDK and MinIO, are not
scanned; each `tls.Config` they build is their own. The end-to-end test
covers the edge, which is where the exposure is.

### 3. End-to-end: `TestEdgeTLSNegotiatesHybrid`

**Production wiring (R1 P2-8).** One function, `edgeServerTLSConfig`,
builds the edge's server TLS config. It is factored out of `edge.go`, from
the `autocert.Manager` literal at 6160 through `tlsCfg.GetCertificate =
getCert` at 6271, without changing behaviour. It returns the config, the
manager, and the captured per-host callback (`perHostCert`) that the warm
needs. Production and the test both call it.

The test gives it a test deployment store and a refreshed mirror,
registered names, the wildcard manager and one imported certificate, so
every layer of the chain is present. The ACME directory points at the
existing fake CA, never a real one. Test certificates chain to a **P-384
test root** generated at run time: under `tlsauth=no256ecc` Go checks every
certificate in the chain (`crypto/tls/policy.go:163-186`), and the fake
CA's root is P-256 today (`certsync_e2e_test.go:139-154`). Clients verify
the chain normally. The test serves on `127.0.0.1`, dials it with Go
clients, and checks the negotiated group:

| Client | Expected group |
|---|---|
| default config | `X25519MLKEM768` |
| `CurvePreferences: [X25519MLKEM768]` | `X25519MLKEM768` |
| `[SecP256r1MLKEM768]` | `SecP256r1MLKEM768` |
| `[SecP384r1MLKEM1024]` | `SecP384r1MLKEM1024` |
| `[CurveP384]`, TLS 1.3 | `CurveP384` |

**Strict authentication.** Under a wildcard name, the leaf must be the
P-384 key from the `dns01Order` path. GODEBUG is fixed per process, and
under `tlsauth=no256ecc` a server also refuses to sign with a P-256 key
(`crypto/tls/auth.go:232-239`). So the ordinary server runs in the parent
test, and only the strict client runs in a child process started with
`GODEBUG=tlsauth=no256ecc` (R2 P2-7). In the child, the wildcard handshake
runs over TLS 1.3 and must succeed. A strict TLS 1.3 client never offers the
P-256 signature scheme, so its handshake with a P-256 leaf would fail at
signing, before the chain is ever checked (`crypto/tls/policy.go:101-115`).
So the negative control is pinned to TLS 1.2 (R3 P2-2). The parent first
shows that the control name succeeds over TLS 1.2 with an ordinary client
and serves a P-256 leaf. In the child, the same TLS 1.2 connection must fail
with a `*tls.CertificateVerificationError` naming that leaf. Paul can repeat
the positive check against dev after a roll, with any Go client.

**Per-host names** stay P-256 on this branch. The test records today's
behaviour as an expectation table of the leaf type each client is served.
Today a client offering only hybrid groups gets the RSA entry, as the Eleven
session saw. The bump branch changes this table.

**Mirror agreement test (R1 P2-9).** For each hello in a table, the test
compares the entry `helloSupportsECDSA` picks with the entry the real
`autocert.Manager` serves from the same cache. The cache is seeded with
genuine entries that can be told apart: ECDSA under `<host>` and RSA under
`<host>+rsa`, of the key types and sizes that the autocert version in go.mod
accepts. Each case checks the returned leaf against the expected entry and
asserts that no order was placed, so a bad fixture cannot pass as
agreement. Every hello spells out its versions, signature schemes, groups
and suites: hybrid-only TLS 1.2+1.3, TLS 1.3-only, TLS 1.2 with P-384 only,
RSA-only TLS 1.2, one without `ecdsa_secp384r1_sha384`, and `warmHello`
itself (`certwarm.go:702`). The test passes on v0.62.0. At the bump it fails
until the mirror's copy matches upstream's new rule.

### 4. Per-host at the bump: requirements for its own spec

Round 1 showed that pacing the per-host migration is a design of its own
(R1 P1-3, P1-4, P1-5, P2-10):

- Admitting a hostname is not the same as creating an ACME order.
  Renewals and validation retries order without consulting the host policy.
- A held `+rsa` entry can expire with nobody asking for it.
- A no-store edge has no fallback.
- autocert issues inside the visitor's handshake, for up to five minutes,
  against a ten-second handshake deadline.

So this spec does not design the pacing. Before any code, the bump branch
(approach A), or this branch if Paul picks B, writes its own short spec
meeting these requirements:

1. **Serving is separate from ordering.** Every kind of edge (no store,
   gated, issuer) keeps serving a usable legacy certificate while its
   replacement is ordered. A migration order never runs inside a visitor's
   handshake.
2. **Orders are counted where they are created**, at the ACME new-order
   boundary, per cache entry (`<host>` and `<host>+rsa` separately), across
   retries, renewals and issuer takeover.
3. **Every legacy entry is reconsidered on a schedule**, with or without
   traffic. No entry may expire because it was held back. The spec says
   what happens when urgent replacements exceed the budget.
4. **The budget sits under Let's Encrypt's real limits.** Those include
   exact-identifier issuance and authorization failures, not only new
   orders; LE exempts many same-identifier renewals from the per-account
   order limit. The deployment's own cap is stated separately from the
   CA's.
5. **The inventory comes first.** The domain API reports one expiry per
   name (`internal/console/apidomains.go:1391-1397`,
   `domains/reconcile.go:1401-1415`). Use the API to list each certificate
   entry, with its type, key size and expiry, before estimating how long
   the migration takes.
6. **Tests** use the fake CA's order counter, a stalled CA, simulated time
   with no traffic, a no-store edge and issuer takeover.
7. **Existing fixtures move too (R2 P2-6).** Every positive cache-hit
   fixture switches to a key that the new autocert accepts, for example
   `certsync_e2e_test.go:1003-1064`, which builds a fresh P-256 entry and
   expects an offline manager to serve it. Legacy fixtures are kept, under
   separate names, for the migration tests. The synthetic hellos
   (`warmHello`, `modernHello` and the rest) are checked as part of the
   same audit.
8. **Exact names move to P-384 with the bump.** The pre-issuer switches
   then (§1), together with a `modernHello` case against the new selection.

After that, the bump branch updates `helloSupportsECDSA` until the agreement
test passes, and updates the per-host expectation table. Under the new rule,
a TLS 1.3-only client offering the P-384 scheme gets ECDSA. A client that
also offers TLS 1.2 without P-384 in its groups gets RSA-3072, which
`tlsauth=no256ecc` accepts. It also extends the strict-authentication case
to per-host names.

## Constraints

- **Census.** `internal/edge` is in the root binary's scope. Run `make
  census-card` and `make census-propose`, and get a cross-family (Astra)
  review, recorded on #280. Hand-kept inventories and gitleaks may need
  entries, as slice 1a's did. Test keys are generated at run time and never
  committed.
- **No user-facing copy.** Only journal lines change. If the plan adds any
  CLI or console text, it goes through copy review first.
- **Toolchain.** go1.26.12 stays. Nothing here needs Go 1.27 or 1.28.

## Left to the builder

- Whether `edgeServerTLSConfig` takes the mirror and wildcard layers as
  arguments or reads them from `Edge`. It must be the function production
  calls.
- How the end-to-end test seeds a wildcard. Either through `dns01Order`
  against a fake ACME server already used in the wildcard tests, or by
  writing an entry with the P-384 key function the production path calls.
- Guard file names and fixture layout.

## Follow-ups (not this branch)

- The per-host bump branch (§4), when the stack is tagged. Watch #83663; on
  2027-02-15 with no merge, bring Paul approach B.
- ACME account key rollover to P-384 (signature work).
- Hybrid-only `CurvePreferences` on box-to-box links (backhaul, mesh,
  forwardha). These would be the first entries in the guard's allowlist
  (§2a).

## Review history

- Round 1 (Astra, `CODEX-FINDINGS-pq-cert-keys-R1.md`): NOT READY, 5 P1,
  5 P2, 1 P3. Revision 2 accepts every finding:
  - P1-1 is fixed in §1.
  - P1-2 is fixed in §2b, by reading the effective `DefaultGODEBUG`.
  - P1-3, P1-4, P1-5 and P2-10 all belong to one fault family, ordering
    during the per-host migration. They are resolved by a cut: §4 now
    states requirements, and the pacing design goes into its own spec,
    written with the per-host change.
  - P2-6 and P2-7 are fixed in §2a, which now refuses every use of
    `CurvePreferences`.
  - P2-8 and P2-9 are fixed in §3.
  - P3-11 is fixed under non-goals.
- Round 2 (Astra, `CODEX-FINDINGS-pq-cert-keys-R2.md`): NOT READY, 2 P1,
  5 P2, 1 P3. Round 1's P1-1, P1-3, P1-4, P1-5, P2-6, P2-8 and P2-10 were
  resolved. P1-2 recurred, as R2 P1-1 and P2-4 ("effective TLS
  configuration of production binaries"). Two more families recurred: R2
  P2-3, source-guard completeness, and R2 P2-5, classical preference. Under
  AGENTS.md rule 2, Paul ruled on 2026-12-21: cut to the repository (§2,
  "Boundary"). Revision 3 applies that ruling, along with these fixes:
  - P1-2: exact names stay P-256 until the bump, and the wildcard boundary
    is stated and tested (§1).
  - P2-6: §4 item 7.
  - P2-7: the strict client runs in its own process (§3).
  - P3-8: non-goals.

  Round 3 checks only the P1-2 fix and the boundary.
- Round 3 (Astra, `CODEX-FINDINGS-pq-cert-keys-R3.md`): NOT READY, 1 P1,
  4 P2. R2 P1-1 and P2-3 to P2-6 are resolved. R3 P1-1 is the second
  round in the certificate-compatibility family: a later P-384 wildcard can
  beat a compatible exact entry. Paul ruled on 2026-12-21 to select by
  compatibility, with the invariant in one place, in the wildcard layer
  (§1). The P2s are fixed with no fourth spec round:
  - P2-2: the strict control runs over TLS 1.2 (§3).
  - P2-3: the guard type-checks per target (§2a).
  - P2-4: the release recipes set `GOWORK=off` (§2b).
  - P2-5: the compatibility claims are qualified (§1).

  The selection change gets its scrutiny at plan review and in the
  whole-branch review. The spec review is closed at three rounds.
- Re-read the Go 1.28 notes when final (February 2027).
