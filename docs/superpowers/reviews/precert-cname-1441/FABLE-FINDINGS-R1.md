**Verdict: READY AFTER FIXES.** No P1; one P2 and four P3s. The targeted edge tests pass, but I could not run the census pin test here, so the seal is unverified.

## P2

**1. A wildcard CNAME in the host's zone now refuses a pre-issue that used to work.**
- **Problem:** `preIssueChallenge` treats any CNAME answer other than the delegation target as a refusal (`internal/edge/precert.go:265-273`). A resolver cannot tell a CNAME synthesised from a wildcard apart from an explicit one.
- **Scenario:** the zone is authoritative in Route 53 and has `*.example.com CNAME lb.elsewhere.net`. An allowed account attaches `new.example.com`, which has no records yet. `_acme-challenge.new.example.com` answers with the wildcard's CNAME, so the name is refused every hour with "point it at …". Before #1441 the direct TXT created an explicit node that beat the wildcard, and the order succeeded.
- **Bound:** logged, backs off an hour, never reaches the CA, and HTTP-01 covers once the name points. It clears itself when the host gets any record of its own. A wildcard A record is fine: the resolver answers the name itself and the code goes direct.
- **Fix:** on a foreign CNAME, look up one random sibling such as `_acme-challenge-<nonce>.<host>`. If it returns the same target, the answer is wildcard-synthesised, so go direct. Otherwise, state the limit in the refusal text and the header comment as accepted.
- **Invariant broken:** check 1, "names that worked before still land on the direct path".

## P3

**2. The lookup is not rooted, so resolv.conf search domains apply.** `lookup(ctx, direct)` at `precert.go:253` passes a relative name. After not-found on the real name, Go's pure resolver tries each search suffix. A search domain that answers unknown names would return `<direct>.<search>` as the canonical name, which is refused as a foreign CNAME. EC2 and Tailscale search domains answer NXDOMAIN, so this is unlikely. Fix: look up `direct + "."`. The console gate at `internal/console/apidomains.go:972` has the same shape.

**3. "The wildcard manager has already logged an invalid value" is not always true** (`precert.go:305`). `newWildcardFromEnv` returns before the zone parse when neither `CARLOS_WILDCARD_DOMAINS` nor `PLATFORM_APPS_DOMAIN` is set (`wildcard.go:956-958`). On such a box an invalid zone is never logged, and a delegated name is refused as "CARLOS_ACME_DELEGATION_ZONE is unset". Fix: say "unset or invalid", or log from the pre-issuer when the manager is nil.

**4. No test covers a delegated pre-issue and a delegated wildcard for the same parent.** Both build `_acme-challenge.<parent>.<zone>` (`wildcard.go:450`, `precert.go:268`), so `lockChallenge` serialises them. `TestSameChallengeNameOrdersDoNotCollide` only covers the direct name. Follow-up: add a delegated variant.

**5. The `precert.go` header comment (lines 3-64) still says only zones "the deployment's own DNS provider writes".** Add the #1441 path there. The census card's basis also omits the new DNS lookup; see the census section.

## Checks with no finding

1. **Regression, apart from P2-1:** NXDOMAIN, NODATA and a name with only a stale TXT all return `IsNotFound` from Go's pure resolver (`net/dnsclient_unix.go:225`, `:259`), so they go direct. Production builds are `CGO_ENABLED=0` (`Makefile:26`), and the cgo path falls back to the pure one on error (`net/lookup_unix.go:89-94`). The delegated case works when the target has no records: the A and AAAA queries get NXDOMAIN, but the CNAME query answers and wins (`dnsclient_unix.go:765`, `:800`). A timeout or SERVFAIL is refused and backs off, as the brief describes.
2. **Write targets:** the TXT goes only to `direct` or `want`, both built locally; the DNS answer is only compared (`precert.go:252-275`). Two different hosts cannot produce the same delegated name. A token is bound to its order and account key, so a shared name cannot cross-issue.
3. **Caching:**
   - Before the owner adds the CNAME, a negative answer takes the direct path as before #1441: one failed order an hour, logged.
   - A CNAME removed before renewal, or a stale positive answer, also costs one failed validation an hour, logged.
   - The log line still says HTTP-01 covers once the name points (`precert.go:389`).
   - A refusal still spends an hourly budget slot (`precert.go:376`), which is no worse than before.
4. **`acmeDelegationZone`:** same trim, lowercase, `ValidHostShape` check and log string with the raw value (`wildcard.go:936-945` against the removed lines). Behaviour is identical.
5. **Tests:** `TestPreIssueE2EDelegated` runs a real ACME exchange with the fake CA following the CNAME. With the delegated branch removed it fails, because the fake provider does not hold `ti.example` and `checkZone` returns `errNoZone`. I established that by reading the fakes (`precert_test.go:62-97`), not by mutating the code. Nothing exercises the real `net.Resolver`; the resolver claims above rest on reading the Go 1.26.10 source.

## Census

- **`internal/edge/wildcard.go` `newWildcardFromEnv`: APPROVE.** Read `wildcard.go:929-945` and `953-1036` plus the removed lines in the diff. The parse moved unchanged, with the same getenv and no read added.
- **Envelope `internal/edge`: APPROVE.** Read `precert.go:214-222`, `251-276`, `282-309` and `wildcard.go:936-945`.
  - The one new read is a DNS CNAME query for `_acme-challenge.<claim host>`.
  - It is made by the edge process, which runs as `carlos`, not root (`internal/host/units/carlos-edge.service:41`).
  - The host is limited to operator-named zones and accounts.
  - The answer is never followed, opened or written to.
  - The card's basis should mention this lookup (P3-5).
- **Seal not verified.** `go test ./internal/provision/ -run 'TestPlan14RootReadCensus$'` failed in this sandbox with "read-only file system" on the Go build cache, before reaching the census. CI needs to confirm the seal.

## Tests run

- `go test ./internal/edge/ -run 'TestPreIssue|TestACMEDelegationZone|TestSameChallengeName|…'`: pass.
- `go vet ./internal/edge/`: clean.
- The tip `1c62f8ed2` adds only the review brief over `c1aa13715`.

No files were edited. Plan mode was active, so I wrote no plan file and am returning the review directly.

**READY AFTER FIXES**
