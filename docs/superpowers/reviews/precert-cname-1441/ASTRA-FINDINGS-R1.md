Reviewed `1c62f8ed2a98133acce75b616c2e2a33050caaa8`, round 1, against local `origin/main` (`583fac44f`). **One P1; no P2 or P3 findings.**

**P1 — Make the challenge lookup absolute to preserve direct issuance.**

At [precert.go:253](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert.go:253), `lookup(ctx, direct)` passes a name without a trailing dot. Go can therefore search additional DNS suffixes and return an address record’s owner as the canonical name. Verified in the installed Go resolver and its upstream implementation: [https://go.dev/src/net/dnsclient_unix.go](https://go.dev/src/net/dnsclient_unix.go).

Failure scenario: `_acme-challenge.billing.example.com` returns NXDOMAIN or NODATA, but a configured search domain supplies an address for `_acme-challenge.billing.example.com.corp.example`, for example through wildcard DNS. `LookupCNAME` returns that suffixed name successfully. Lines 265–273 classify it as a foreign CNAME and refuse issuance before contacting the CA. Every hourly retry repeats the refusal, although the original direct TXT order would work.

Fix: call `lookup(ctx, direct+".")`, retaining the existing normalization and publication names. Add a regression covering a missing absolute challenge record alongside a resolvable search-suffixed name, and assert that lookup receives an absolute name.

**Invariant / fault family:** delegation decisions must concern the exact challenge owner; resolver search configuration must not disable previously working direct issuance.

The other requested checks found:

- Ordinary NXDOMAIN and NODATA, including TXT-only names, reach the direct path through `IsNotFound`; the inspected Unix cgo implementation falls back to Go when its CNAME lookup fails. Search expansion is the exception above.
- DNS answers cannot supply arbitrary TXT destinations. Delegated wildcard and exact-name orders use the same constructed challenge name and shared lock.
- Stale DNS answers produce bounded, logged attempts with existing backoff. HTTP-01 remains independently available once the hostname points here.
- The wildcard configuration extraction preserves normalization, validation, logging text and execution position.
- The delegated test exercises an ACME exchange with CNAME-following validation. By inspection, removing delegation makes its provider-zone check fail and violates its order/publication assertions. This was not mutation-tested.

Census verdicts for the requested commit:

| Unit or envelope | Verdict | Lines read and basis |
|---|---|---|
| `wildcard.go:newWildcardFromEnv` | **APPROVE** | [wildcard.go:953](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/wildcard.go:953), lines 953–1110, plus helper 936–945. Existing registry reads and disposition remain unchanged. No new root-controlled path or input is followed. |
| `internal/edge` envelope | **APPROVE** | [precert.go:214](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert.go:214), lines 214–308; wildcard helper/caller above; changed tests; challenge selection and locking at wildcard.go 448–459 and 785–874. New DNS selection runs in the existing edge service as `carlos`, with unchanged scope gates. No additional root file, command or database authority. The P1 is an issuance regression. |

Validation limitations: targeted tests could not start because the read-only sandbox blocked Go’s build directory. Remote verification failed because `amadan.net` could not resolve. No files changed; no census verdict was posted externally.

**NOT READY**