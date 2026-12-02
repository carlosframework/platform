**Verdict: READY.** No P1 or P2 outstanding; three P3s for the follow-up list. Reviewed 776896ea7 (the tip 894e44b06 adds only the R2 brief).

## Round 1 dispositions

- **Astra P1 (relative lookup): resolved.** Both lookups ask absolute names (`internal/edge/precert.go:268`, `:306`). The `cnames` fake answers a search-suffixed name to any relative query, so the "no CNAME: direct" cases fail if the dot is dropped (`precert_cname_test.go:20-31`).
- **Fable P2 (wildcard-synthesized CNAME): resolved.** `wildcardSynthesized` (`precert.go:301-308`) sends it direct, covered by the two `wildcardZone` cases.
- Fable P3-2, P3-3 and P3-5 are resolved; P3-4 is carried below.

## P3

**1. An explicit foreign CNAME can still go direct when `*.<host>` has the same target.**
- **Evidence:** the probe at `precert.go:302-307` compares only the sibling's target.
- **Scenario:** `_acme-challenge.go.ti.example CNAME x.other.net` is explicit and `*.go.ti.example CNAME x.other.net` also exists. The probe matches, so the order goes direct and fails validation at the CA once an hour.
- **Bound:** this is main's behaviour, logged and backed off; no TXT is written anywhere but `direct`.
- **Fix:** state it in the comment as accepted, or accept it as is.

**2. A wildcard CNAME in a zone hosted elsewhere loses the "point it at …" refusal.**
- **Scenario:** the #1441 shape plus `*.ti.example CNAME …` at the real host, before the owner adds the delegation CNAME. The probe says wildcard, the order goes direct into the provider's unasked copy, and the CA fails it hourly.
- **Bound:** same as main. It works as soon as the explicit CNAME exists, because the delegation match at `precert.go:281` runs before the probe.
- **Fix:** add the delegation target to the retry log line at `precert.go:422`, or to the docs.

**3. The census basis is stale, and Fable P3-4 is still open.**
- The card and overlay say "one DNS CNAME query per order … only compared with two locally built names". The probe adds a second query for a random sibling, compared with the first answer.
- Carried from round 1: no test covers a delegated pre-issue and a delegated wildcard for the same parent.

## Checks with no finding

1. **Regression:** NXDOMAIN, NODATA and a TXT-only name all return `IsNotFound` from Go 1.26.10's pure resolver, so they go direct (`precert.go:271`). A wildcard A answers the name itself (`:277`). Builds are `CGO_ENABLED=0` (`Makefile:26`), and the cgo path falls back to the pure one on error (`net/lookup_unix.go:89-94`).
2. **Write targets:** the TXT goes only to `direct` or `want`, both built locally; the probe name is never written. A delegated pre-issue and a delegated wildcard build the same name and share `lockChallenge` (`wildcard.go:448`, `:826`).
3. **The probe question:**
   - It cannot turn an explicit delegation into a direct order: the `got == want` match returns before the probe runs (`precert.go:281-287`).
   - `LookupCNAME` returns the first hop of a chain (`net/dnsclient_unix.go:765-776`), so records at the target cannot change `got`.
   - An explicit foreign CNAME goes direct only in P3-1's shape.
   - A probe error or timeout returns false, which keeps the refusal.
4. **Caching:** unchanged from round 1. Go's resolver does not cache, each failure is logged with an hourly backoff, and the log line still says HTTP-01 covers once the name points (`precert.go:422`).
5. **`acmeDelegationZone`:** `newWildcardFromEnv` calls it with `warn=true` at the same position, with the same trim, lowercase, `ValidHostShape` check and log string (`wildcard.go:936-945`, `:1036`). The pre-issuer warns only when `wm == nil` (`precert.go:339`), so an invalid value is logged exactly once.
6. **Tests:** `TestPreIssueE2EDelegated` runs a real ACME exchange with the fake CA following the CNAME. By reading, it fails with the delegated branch removed, because the fake provider does not hold `ti.example`. I did not mutate the code to confirm that.

## Census

- **`internal/edge/wildcard.go` `newWildcardFromEnv`: APPROVE.** Read `wildcard.go:929-945` and `953-1040`. The parse moved unchanged, with the same getenv and the same 3 sites.
- **Envelope `internal/edge`: APPROVE.** Read `precert.go:217-308` and `314-342`, and `wildcard.go:936-945`.
  - The new reads are up to two DNS CNAME queries per order, made by the edge process as `carlos`, not root.
  - The host is limited to operator zones and accounts; the answers are only compared, never followed, opened or written to.
  - `crypto/rand.Text` is not a file read.
  - The basis wording should mention the probe (P3-3).
- **Seal verified:** `go test ./internal/provision/ -run 'TestPlan14RootReadCensus$'` passes. It needed the sandbox off, because the Go build cache is read-only inside it.

## Tests run

- `go test ./internal/edge/ -run 'TestPreIssue|TestACMEDelegationZone|TestSameChallengeName'`: pass.
- `go vet ./internal/edge/`: clean.

No files were edited. Plan mode was active, so I wrote no plan file and am returning the review directly.

**READY**
