# Review: imported certificates design (#1429), spec round 2

Reviewed the spec at `20b0dc8c`. No P1, two P2s, seven P3s. No files edited, no suites run.

The worktree HEAD has since moved to `1d7528cb`, which adds only `internal/domains/certimport.go` and its test; the spec and the authority code are unchanged.

## Round-1 findings

**Astra**
- P1-1 (orphaned import, binding): resolved. Residual gap is new P2-1.
- P1-2 (order before pointing on the issuer as home): resolved. autocert runs the policy before its cache lookup (`autocert.go:292`), so a refusal also blocks the load and the timer.
- P1-3 (retirement drops RSA coverage): resolved. No retirement; the sweep only removes by expiry (`certsweep.go:158-173`).
- P2-4 (ALPN): resolved.
- P2-5 (disk copy by expiry): resolved.

**Fable**
- P2-1 (ALPN): resolved.
- P2-2 (binding by hostname): resolved, same residual as Astra P1-1.
- P2-3 (three meanings of "usable"): resolved.
- P2-4 (local-delete mechanism): resolved. The changed-only read lists the whole prefix by ETag (`certsync.go`, `refreshChanged`), so "not in the listing" is safe on both paths.
- P2-5 (home box without a mirror): partly. Carried as P2-2.
- P2-6 (mixed fleet): resolved as a precondition.

## P2

**P2-1. The reconcile can read an unreadable claim as "gone" and delete a live import (Binding to the claim)**
- **Problem:** the spec says the reconcile deletes when the "claim is gone", from a `ClaimCache`, without saying how a failed read is told from an absence.
- **Evidence:** `ClaimCache.List` silently drops any claim whose GET failed, did not parse, or has a newer schema (`internal/domains/claimcache.go:80`, `:117-128`). Only `ListWithUnread` separates those from a real absence (`claimcache.go:95-108`).
- **Failure:** one transient claim GET failure on the issuer deletes that name's import. Before the move nobody notices, because DNS is elsewhere. At the move that name has TLS errors, which is the outage the feature exists to prevent. The conditional delete does not help: the import's revision has not changed.
- **Fix:** state that the reconcile uses `ListWithUnread`, deletes nothing on a failed listing, and skips any host in the unread set. Add "claim unread: kept" to the reconcile tests.
- **Family:** never delete on a failed or partial read (check 4's rule, applied to the new deleter).

**P2-2. The precondition excludes fleet boxes without saying whether Tito Pro is on one (Preconditions; carried from Fable R1 P2-5)**
- **Problem:** rev 2 states "every box runs with the deployment bucket" but the door neither checks it nor reports it.
- **Evidence:** a fleet box with no deployment store has no mirror and no gate (`certsync.go:128-152`, `armCertIssuance`). It never holds `<host>+import`, so its writer never publishes early (`internal/host/edgesfile.go:880`) and its own edge never serves the import.
- **Failure:** if the Tito Pro app is homed on such a box, every import returns 200 and does nothing. I could not confirm from the repo where that app is homed.
- **Fix:** name the home box class for the Tito Pro move in the spec. Have the import answer and `domains get` say whether the home box has published the alias (`dns_pointing: false` present in its edges file) rather than relying on the operator's `curl`.
- **Family:** an accepted import must take effect.

## P3

- **Acquisition identity.** `Claim-Created` is second-granular RFC3339 (`domainattach.go:207`, `apidomains.go:608`). Claims already carry a purpose-built acquisition ID, `acq` (`claims.go:40`, set in `claim_alias.go:142`). Bind to `acq` when present, `created_at` otherwise.
- **Empty `created_at`.** First-route claims are written without one (`claim_first_route.go:46`). Say that gate 3 refuses a claim with no `created_at`, so an empty binding can never match.
- **Ownership state.** Claims carry `ownership_state` (`claims.go:42`), including a quarantined state read in `claim_purge.go:562`. Say which states count as "held" for gate 3 and the reconcile.
- **Binding `Host`.** Nothing says the mirror, the writer or the handshake layer checks that the binding's `Host` equals the object name. One line closes it.
- **Root constraints.** Check whether `bundle.Roots()` carries per-root constraints and keep them when building the pool; a plain DER pool would drop them.
- **Bucket outage at boot.** Memory-only serving means a box that boots while the bucket is unreachable serves no imports, though CARLOS entries still come from disk. Say so in the spec.
- **Removal latency.** The worst case is the 30-minute backstop. State it in the docs for the compromised-key case. The conditional delete does bump the index (`conditional_delete.go:94-100`). Also confirm the edge's store handle implements `ConditionalDeleter`, or the reconcile never deletes.

## Verified as claimed

- **Serving placement (check 3):** the new layer sits above `perHostCert` (`edge.go:5160-5176`), so the warm never sees it. Disk fallback reads only `<host>` and `<host>+rsa`.
- **After the move (check 6):** the warm set excludes not-pointing names (`homemap.go:762`, `servedInput`), and the same sources drive the new HostPolicy rule.
- **Old binaries (checks 4 and 7):** `parseCertEntry` uses `tls.X509KeyPair`, which skips the binding block, so old boxes parse and persist the object but never serve it. Old backfill never republishes it (`ownsCertName` trims only `+rsa`).
- **Relay extension (check 5):** no widening for a tenant. The import needs an operator, the account check gates early publication, and `AliasNotPointing` (`homemap.go:1425`) still refuses orders on non-home issuers.

**Verdict: READY AFTER FIXES**
