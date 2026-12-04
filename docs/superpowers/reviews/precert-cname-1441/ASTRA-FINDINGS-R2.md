- **Astra R1 P1 — resolved.** Both lookups use absolute names: [precert.go:268](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert.go:268) and line 306.
- **Fable R1 P2 — partly resolved.** The reported wildcard-only case now works, but the probe cannot reliably distinguish a wildcard answer from an explicit CNAME.

Reviewed `894e44b06bcb65f4c8321af6b04b5df6ef3852b7` against local `origin/main` at `583fac44f`. No P1 findings.

**P2 — Matching sibling answers can bypass the foreign-CNAME refusal.**

At [precert.go:301](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert.go:301), `wildcardSynthesized` treats equal targets as proof of wildcard synthesis. Lines 287–288 then select direct issuance.

Consider these two records:

```text
_acme-challenge.go.ti.example. CNAME foreign.example.net.
*.go.ti.example.               CNAME foreign.example.net.
```

The challenge lookup returns the explicit record; the random sibling returns the wildcard record. Both targets match, so the code orders directly. An explicit record and a sibling wildcard can coexist under DNS’s exact-match and closest-encloser rules. [https://www.rfc-editor.org/rfc/rfc4592.html#section-3.3.1](https://www.rfc-editor.org/rfc/rfc4592.html#section-3.3.1)

If Route 53 holds a non-authoritative copy of `ti.example`, the zone check succeeds and the TXT is written there. The CA follows the authoritative foreign CNAME and validation fails. The attempt remains bounded, but violates the promised refusal before any account or order.

An explicit delegation matching the configured target is protected: lines 281–285 return before the probe.

**Fix:** remove the inference that matching sibling targets authorize direct issuance. The conservative option already offered in R1 is to refuse ambiguous foreign answers and document the wildcard limitation. Add the coexistence case above as a regression. This is the second round in the CNAME-classification fault family; apply stopping rule 2 rather than extending the heuristic again.

**Invariant:** a foreign explicit CNAME must remain refused before contacting the CA.

**P2 — The foreign-CNAME test can pass with the refusal removed.**

At [precert_cname_test.go:157](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert_cname_test.go:157), the host is `go.ti.example`, but the fake provider holds only `example.com` and `other.example.net`.

If challenge selection incorrectly returns the direct name, [wildcard.go:731](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/wildcard.go:731) rejects that missing provider zone before contacting the CA. All existing assertions still hold: zero accounts, zero orders, zero TXT writes, and backoff.

**Fix:** give this fake provider `ti.example`, representing the non-authoritative copy central to #1441. Add the explicit-CNAME-plus-wildcard case above and require zero accounts and orders.

**Invariant:** the test must prove the CNAME refusal itself, independently of provider-zone rejection.

**P3 — Census explanation omits the sibling lookup.**

The [card’s claim at line 7](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/docs/superpowers/notes/census-proposal-precert-cname-1441.md:7), repeated in the overlay, describes one lookup per order. The current implementation can make a second lookup at `precert.go:306`.

**Fix:** describe both lookup calls and their inputs if the probe remains. This affects the accuracy of the review record, not root authority.

**P3 — Carry forward the delegated collision-test follow-up.**

[TestSameChallengeNameOrdersDoNotCollide](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert_test.go:586) still covers direct challenges only. Add a delegated variant as already recorded in R1. Production code constructs the same delegated FQDN for both orders and uses the shared lock; no collision defect was found.

The remaining requested checks found:

- Ordinary NXDOMAIN, NODATA, and TXT-only answers reach the direct path. Inspected Go 1.26.10’s pure resolver and Unix cgo fallback; the absolute-name fix removes search-suffix substitution.
- TXT destinations remain the two locally constructed names. The DNS answer cannot directly supply a publication destination.
- Cached negative or stale positive answers can cause failed attempts, but deadlines, logging, hourly limits, and backoff remain. Missing provider zones retain the twelve-hour backoff. HTTP-01 remains independently wired.
- `newWildcardFromEnv` retains the same normalization, validation, logging text, and parsing position.
- `TestPreIssueE2EDelegated` exercises the ACME exchange with CNAME-following validation. By inspection, removing delegated selection makes its provider-zone check fail and breaks its assertions. This was not mutation-tested.

Census verdicts:

| Unit or envelope | Verdict | Lines read and basis |
|---|---|---|
| `wildcard.go:newWildcardFromEnv` | **APPROVE** | [wildcard.go:936](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/wildcard.go:936), lines 936–945 and 953–1110. Parsing moves unchanged; existing registry reads and disposition remain. No new root path or input is followed. |
| `internal/edge` envelope | **APPROVE** | [precert.go:217](/home/paulca/amadan.net/carlos/platform-precert-cname-1441/internal/edge/precert.go:217), lines 217–341, 351–462; wildcard.go 448–459, 693–874; changed tests and edge wiring. DNS selection runs as `carlos`, with unchanged account/zone gates and locally constructed publication names. No additional root file, command, or database authority. The P2 findings concern issuance classification and test coverage. |

Validation: targeted tests could not start because Go attempted to update `go.mod` in the read-only sandbox. Census seals remain unverified. Remote verification failed because `amadan.net` did not resolve. `git diff --check` passed; no files changed or verdicts posted externally.

Round 2 has no P1. Fix the listed P2s without reopening review; retain P3s as follow-ups.

**READY AFTER FIXES**