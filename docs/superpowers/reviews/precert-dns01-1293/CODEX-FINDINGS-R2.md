R1 P1-1 — **Resolved:** issuance now requires both an operator-listed account and zone.
R1 P1-2 — **Resolved:** the shared challenge lock covers TXT publication, validation, and cleanup.
R1 P2 — **Resolved:** least-recently-tried ordering prevents failing names from starving untried names.

Reviewed `ec7b62d2261e9f854a953d28cfcf2022edd80a7c`, diff `origin/main...HEAD`, merge base `d3266e8e`.

No P1 findings.

**P2 — First-route claims are incorrectly excluded from pre-issuance.**

[precert.go:263](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/precert.go:263) skips every nonregional claim with an empty `Route`. That shape also represents a legitimate first-route attach: [domainattach.go:205](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/console/domainattach.go:205) constructs the claim, and lines 248–324 retain its empty `Route` while creating the static instance record at `Host`. [apidomains.go:520](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/console/apidomains.go:520) explicitly preserves that representation on re-attach.

**Failure scenario:** an allowed account attaches a hostname inside an allowed zone as its first static route, before moving DNS. Even after provisioning succeeds, every pre-issuer pass skips it. It still depends on HTTP-01 after the switch.

**Fix:** distinguish a reservation from a first-route claim backed by its matching instance record. Admit the latter while retaining the pending, account, zone, and catch-all exclusions. Add a regression covering this first-route shape alongside an unbacked reservation.

**Fault family:** candidate selection must recognize every supported representation of a served claim.

No P3 findings.

The cache format and serving fallback support pre-issued certificates on both issuer and non-issuer edges. Autocert renewal checks the refreshed cache before ordering. The fake CA’s DNS-01 mode checks the expected TXT digest.

`git diff --check` and formatting checks passed. Targeted tests could not start: the read-only sandbox prevented Go from creating its work directory. Census execution was therefore not verified. No files were edited.

| Census item | Verdict | Lines read and basis |
|---|---|---|
| `edge.go:RunWithActivatorReady` | **APPROVE** | [edge.go:5020](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/edge/edge.go:5020), lines 5020–5150. Optional edge-process loop; no added root read or weakened root check. |
| `internal/edge` envelope | **APPROVE** | `precert.go` 1–461; `wildcard.go` 693–926; changed tests and reached serving/provider paths. [carlos-edge.service:28](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/host/units/carlos-edge.service:28), lines 28–46, confirms execution as `carlos` using the protected environment. |
| `internal/host` envelope | **APPROVE** | [agent.go:139](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/host/agent.go:139), lines 139–147. Comment-only configuration additions. |
| `internal/hostenv` envelope | **APPROVE** | [hostenv.go:56](/home/paulca/amadan.net/carlos/platform-precert-dns01-1293/internal/hostenv/hostenv.go:56), lines 56–95, 129–144, 386–434. Operator configuration allowlist additions preserve value validation and introduce no tenant-controlled root path. |

**READY AFTER FIXES**