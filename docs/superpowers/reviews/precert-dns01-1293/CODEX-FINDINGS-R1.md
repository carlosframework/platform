Reviewed `b823417eb6e95be0f6febdb87bb081c2bea6445d` against `origin/main`, merge base `d3266e8e`.

1. **P1 — Non-pending claims do not establish ownership for DNS-01 issuance.**

   [precert.go:223](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/precert.go:223) accepts any non-pending, routed claim inside a listed zone. However, [domainpolicy.go:302](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/console/domainpolicy.go:302) returns “proven” without checking DNS when `CONSOLE_DOMAIN_PROOF` is off—the default. `AttachClaimProven` then stores `Pending=false`.

   **Failure scenario:** configure `CARLOS_DNS01_ZONES=example.com`, leave domain proof off, and leave that zone available to ordinary member attaches. A member attaches an unclaimed `billing.example.com` to their app without controlling its DNS. The issuer publishes the challenge using the operator’s credentials and obtains the certificate. Previously, the member’s attach alone could not satisfy ACME validation against the domain’s existing servers.

   **Fix:** require positive DNS-01 authorization from a trusted path: actual ownership proof or an operator-authorized attach. Legacy/proof-disabled claims must not qualify solely through `Pending=false`. Add a regression covering a member attach with domain proof disabled.

   **Fault family:** tenant claim data must not substitute for authorization to use the operator’s DNS authority.

2. **P1 — Concurrent apex and wildcard orders overwrite each other’s Route 53 challenge.**

   The wildcard and pre-issuer loops start independently at [edge.go:5106](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/edge.go:5106) and line 5142. Orders for `*.example.com` and `example.com` both publish `_acme-challenge.example.com`. The account mutex ends before challenge handling; [wildcard.go:821](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/wildcard.go:821) has no shared challenge lock. [route53dns.go:106](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/route53dns.go:106) UPSERTs a record set containing exactly one value.

   **Failure scenario:** both certificates are missing or due. One order replaces the other’s TXT before validation, causing that order to fail and back off for an hour. An initial apex pre-issuance can therefore fail precisely when preparing a DNS switch.

   **Fix:** serialize publication through validation and cleanup by challenge FQDN, shared across both managers and provider instances. Add a deterministic concurrent apex/wildcard test using Route 53 replacement semantics. The current fake provider appends values at [precert_test.go:87](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/precert_test.go:87), masking this collision.

   **Fault family:** an active DNS challenge must retain its TXT value until validation completes.

3. **P2 — Repeated failures can permanently starve later hostnames.**

   Candidates are sorted at [precert.go:236](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/precert.go:236), every pass restarts at the beginning, and budget exhaustion returns immediately at line 275. Failed names become eligible again after the same hour that releases their budget slots.

   **Failure scenario:** the first 20 names repeatedly fail with ordinary errors. They consume every hourly slot, so a later, issuable name never receives an attempt. An in-memory simulation of this scheduling logic over 180 minute passes produced three attempts for each failing name and zero for the final healthy name.

   **Fix:** retain a rotating cursor or prioritize the least recently attempted eligible name. Add a mixed failure/success regression proving eventual progress while preserving both caps.

   **Fault family:** bounded retry scheduling must preserve progress for other eligible claims.

No P3 findings. The fake CA does check the expected DNS-01 digest. Targeted Go tests could not run: Go attempted to update `go.mod`, which the read-only sandbox refused. `git diff --check` passed; no files were edited.

The census verdicts below address the root-read criteria; they do not clear the issuance defects above.

| Census item | Verdict | Lines read and basis |
|---|---|---|
| `internal/edge/edge.go:RunWithActivatorReady` | **APPROVE** | Lines 5020–5150, especially 5138–5144. Starts the optional loop in the edge process; no added root read or weakened root check. |
| `internal/edge` envelope | **APPROVE** | `precert.go` 1–412; `wildcard.go` 691–898; changed test code and serving/provider paths cited above. New certificate work runs as `carlos`; `carlos-edge.service` lines 28–46 confirm the environment source and execution identity. |
| `internal/host` envelope | **APPROVE** | `agent.go` 139–148. Comment-only configuration documentation; no runtime change. |
| `internal/hostenv` envelope | **APPROVE** | `hostenv.go` 56–95, 129–132, 391–434. Adds an operator-supplied variable to the allowlist; existing value validation remains intact. No tenant-controlled root path or command is introduced. |

**NOT READY**