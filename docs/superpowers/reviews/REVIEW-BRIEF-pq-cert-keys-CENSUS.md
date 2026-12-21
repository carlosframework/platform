# Census verdict: pq-cert-keys, branch tip

Repo carlos/platform, branch `pq-cert-keys`, commit named in your prompt.
AGENTS.md's census needs an independent reviewer's verdict on every unit and
envelope of `docs/superpowers/notes/census-proposal-pq-cert-keys.md`, plus the
record-write census layer, before merge. Authorities: AGENTS.md (census
criteria), the spec `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md`
and plan `docs/superpowers/plans/2026-12-21-pq-cert-keys.md` (both approved by
Paul 2026-12-21, carried on this branch).

**Paul's rulings, fixed (recorded in the spec and plan status/history):**
- Approach A: wildcard keys P-384 now; per-host and pre-issued exact names stay
  P-256 until the upstream autocert change.
- Wildcard layer selection by compatibility: serve the wildcard only if usable
  and `SupportsCertificate` accepts it; else the existing exact entry the hello
  accepts (`<host>` then `<host>+rsa`); never order; else the wildcard.
- No memo in `exactFor` (plan round 2 ruling): lazy reads, snapshot then local.

Judge each unit and envelope under the AGENTS.md census criteria (does the
change let root, or the edge process, open, run, query or follow anything new
from tenant/app/agent-controlled or client-controlled input; does it weaken a
check root relies on; is the disposition right for the reads; does the diff
settle it), with the rulings above as given. The one new read is client-keyed
(TLS SNI): check its key derivation and bounds yourself in
`internal/edge/wildcardfit.go` and `internal/edge/certsync.go` (`serverName`),
and `domains.NormalizeAliasHost`. Check that the record-write re-pins are
honest (read the writes of `wildcardManager.obtain` and `dns01AccountKey`).
Check that nothing in the diff outside the listed units changes production
reads or writes (`git diff 45f50900d..<tip> -- ':!*_test.go' ':!*/testdata/*' ':!docs/*'`).

Cite lines read. Output a table of verdicts (Approve / Reject with the reason),
and one line: CENSUS APPROVED or CENSUS REJECTED. Do not edit files, spawn
agents, or run the full suite.

## Inventory (prepared by the implementer; verify, do not trust)

Branch pq-cert-keys, base 45f50900d. Census commits: ff8e04152 (root-read
overlay, chain line, card), 170f80337 (record-write layer). Line numbers are
at 170f80337.

Process: every unit below runs in the edge process (carlos-edge.service,
user carlos), not root.

## Root-read census: what the card lists

Card: `docs/superpowers/notes/census-proposal-pq-cert-keys.md`. Overlay:
`internal/provision/testdata/plan14-root-reads-pq-cert-keys.tsv`. Seal
`c671c29e...96ed` -> `16380822ad9548bacfc935fb87ed5f97c4bbaf8af9ed5b35836ca092f2bba0b1`.

### Unit: `internal/edge/edge.go` `RunWithActivatorReady` (edge.go:5941), class `body`

- Disposition kept: legacy, accepted-legacy. Read sites unchanged (5).
- What changed: the inline server TLS config block (autocert manager,
  mirror wrap, perHostCert capture, import wrap, wildcard wrap, the cert
  warm, pre-issuer and import reconciler registrations) moves into
  `(*Edge).edgeServerTLSConfig` (edgetls.go:26). It is called at edge.go:6159
  as `e.edgeServerTLSConfig(certCache, localCerts, mirror, nil)`, at the same
  point. `localCerts` is the raw local cache (edge.go:6112, before
  `armCertIssuance` wraps `certCache` at 6119); it was already passed to
  `newCertMirror` (6133). The unused autocert import is dropped from edge.go.
- Reads: none added in this unit. The one new read is in exactFor (below),
  reached through edgeServerTLSConfig.
- Writes: none added.

### Envelope: `internal/edge` (re-pinned)

Every changed non-test function in the package:
`edge.go` (RunWithActivatorReady), `edgetls.go` (new, edgeServerTLSConfig),
`wildcardfit.go` (new, exactFit type, exactFor), `wildcard.go` (obtain,
wildcardKeyCurve, preIssueKeyCurve, dns01Order, dns01AccountKey,
wrapGetCertificate, wrapGetCertificateImports), `precert.go`
(dns01OrderFunc). Everything else in the package diff is `_test.go` or
`testdata/tlsguard/` fixtures (Go files under testdata, not compiled into
the binary).

## Units the brief names (no row of their own)

| unit | file:line | what changed | reads | writes | keys |
|---|---|---|---|---|---|
| `(*wildcardManager).obtain` | internal/edge/wildcard.go:757 | passes `wildcardKeyCurve` as dns01Order's new last argument | unchanged | unchanged: one `w.cache.Put(wildcardPEMKey(parent), PEM)` | wildcard cert key now P-384 |
| `wildcardKeyCurve` / `preIssueKeyCurve` | wildcard.go:781 / 786 | new package vars, `elliptic.P384()` / `elliptic.P256()` | none | none | P-384 wildcard; pre-issue stays P-256 |
| `dns01Order` | wildcard.go:797 | new `curve elliptic.Curve` parameter; `ecdsa.GenerateKey(curve, ...)` instead of a fixed P-256 | unchanged | unchanged | cert key on the caller's curve |
| `dns01AccountKey` | wildcard.go:970 | on `autocert.ErrCacheMiss` only, mints P-384 (was P-256). A stored key of any curve loads as before; a non-miss error still fails | unchanged: `cache.Get(wildcardAccountKeyName)` | unchanged: one `cache.Put(wildcardAccountKeyName, PEM)` on a miss | new DNS-01 account keys P-384 |
| `dns01OrderFunc` | internal/edge/precert.go:222 (call at 228) | passes `preIssueKeyCurve` (P-256, no behaviour change) | unchanged | unchanged | pre-issued exact keys P-256 as before |
| `wrapGetCertificate` | wildcard.go:1193 | passes `nil, nil` to the 4-arg form; behaviour identical | none | none | none |
| `wrapGetCertificateImports` | wildcard.go:1217 | new 4th param `exact exactFit`. nil keeps old behaviour exactly. Non-nil: for a covered name, serve the wildcard if `usableAt` and `hello.SupportsCertificate` accept it; else the first exactFit answer; else the wildcard as before. tls-alpn-01 hellos and imported names still go to inner first. Coverage still matches on raw SNI; exact uses `serverName(...)` | only through exact (below) | none | none |
| `exactFor` | internal/edge/wildcardfit.go:31 (Get at 53) | new. Returns an existing usable, client-accepted exact CARLOS cert, or nil. Never orders, never enters autocert, no memo | **The one new read.** It reads `<host>` and `<host>+rsa` from the edge's own autocert cache directory: the same entries `certMirror.localCertificate` (certsync.go:1958) already reads. The key is a hostname the TLS client sent, normalised by `serverName` (certsync.go:1838) and accepted only if `domains.NormalizeAliasHost` leaves it unchanged (wildcardfit.go:36). Also reads the mirror's in-memory snapshot (`snap.certs[key]`, line 48). Order: snapshot host, local host, snapshot +rsa, local +rsa | none | none |
| `(*Edge).edgeServerTLSConfig` | internal/edge/edgetls.go:26 | new; the moved block. Differences from the inline original: `perHostClient` param (nil from Run = autocert default client; tests pass a dead-directory client), and the wildcard wrap passes `exactFor(mirror, localCerts)` (edgetls.go:85) | as before plus exactFor | as before | none |

Reviewer note on exactFor: unlike `localCertificate`, which keeps a TTL
memo, exactFor calls `local.Get` on every call. It runs only when a covered
name's wildcard is not usable or not accepted by the client (for example a
P-256-only client under a P-384 wildcard), and the key set is fixed to two
canonical names per hello.

## Record-write census (9B8)

New layer `internal/provision/pq_cert_keys_census_test.go`:
`pqCertKeysWriteCensusInventory()` wraps
`edgeImageResize2WriteCensusInventory()`, panics on an unlisted re-pin.
`TestPlan9B8RecordWriteCensus` (plan9_b8_census_test.go:369) now uses it.
No new entries.

Re-pins (class `nonrecord` and kinds `sel:Put` kept), each after reading
its writes:

- `internal/edge/wildcard.go` `wildcardManager.obtain`:
  314c6883...e97e -> 23a78ccc775867f92949ef230b4a14a9b0426453f8de3092cb66efc83ae6cd65.
  Reason: new curve argument to dns01Order; still one Put of the wildcard
  PEM, no record.
- `internal/edge/wildcard.go` `dns01AccountKey`:
  86ce92c4...ecc50d -> 2bcc309327839e4bcf23a7bcbe746b73830e5176aa4c881147373fb516cf4213.
  Reason: P-384 on a miss; still one Put of the account key PEM, no record.

The test reported no other unit, so nothing else was re-pinned.
