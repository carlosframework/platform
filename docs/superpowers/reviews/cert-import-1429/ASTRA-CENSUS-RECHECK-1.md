Reviewed `a7952ca8c9216cb8f72576f2bee123c4b2f9dae8`, within round 3’s budget.

| Census unit | Verdict | Basis |
|---|---|---|
| [`certMirror.backfill`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1346) | APPROVED | Imports are excluded before disk reads and publication. |
| [`RunWithActivatorReady`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/edge.go:5172) | APPROVED | Wires in-memory selection and issuer-gated reconciliation; no additional root authority. |
| [`edgesFileWriteClaims`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/host/edgesfile.go:887) | APPROVED | Publication checks usability, account and app through one bounded read. |
| [`readCertFile`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/domains_cert_cli.go:95) | APPROVED | Bounded operator-selected CLI input. |
| [`UsableImportedCert`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport.go:126) | APPROVED | Delegates to the single validated read; checks its returned account. |
| [`ReadImportedCert`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_read.go:23) | APPROVED | Linux path validates one descriptor’s bytes, capped at 64 KiB. |
| [`openImportEntry`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_read_nofollow.go:13) | APPROVED | `O_NOFOLLOW`, `O_NONBLOCK`, descriptor type and size checks enforce the Linux basis. |
| [`openImportEntryPortable`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_read.go:58) | REJECTED | Submitted symlink-swap refusal guarantee is false; explanation below. |
| [`certMirror.pruneLocalImports`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certimport.go:186) | APPROVED | Removes regular cache entries absent from a successful listing. |
| [`certMirror.reconcileLocalImport`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certimport.go:226) | APPROVED | Removes nonregular entries without reading them; cache writes use temporary-file replacement. |
| [`importBoundTo`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/host/edgesfile_import.go:19) | APPROVED | Account and app come from the same entry whose usability was checked. |

The portable opener’s [recorded basis](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/provision/testdata/plan14-root-reads-cert-import-1429.tsv:16) claims a swapped symlink is refused. After `Lstat(p)`, rename that file to `saved` and replace `p` with a symlink to `saved`. `Open(p)` follows the link; `SameFile(before, after)` succeeds because both identify the original inode. This rejects the submitted basis, not the separate Linux production opener.

| Re-pinned envelope | Verdict | Basis |
|---|---|---|
| `.` | APPROVED | CLI registration, bounded file reads and API calls preserve the authority boundary. |
| `internal/domains` | REJECTED | Portable opener’s recorded refusal guarantee is not established. |
| `internal/edge` | APPROVED | Cache replacement, wildcard selection and conditional reconciliation preserve their census boundaries. |
| `internal/host` | APPROVED | Early publication now uses one validated entry with account/app binding. |

| Record-write entry | Verdict | Basis |
|---|---|---|
| [`routeDecls`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/console/routedecls.go:909) | APPROVED | Existing key-site classification retained; person-only, host-claim-gated routes. |
| [`linkedPolicies`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/console/linkedpolicy.go:92) | APPROVED | Existing classification retained; linked credentials refused. |
| [`WriteImport`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_invariant.go:139) | APPROVED | `nonrecord`: writes only the certificate import object. |
| [`reconcileLocalImport`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certimport.go:226) | APPROVED | `nonrecord`: writes only the local certificate cache. |

**Overall census verdict: REJECTED.**

- **R3 P1 — resolved:** wildcard-covered imported names reach compatible-certificate selection; deterministic whole-chain coverage exists at [certimport_test.go:1275](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certimport_test.go:1275). The console refuses known wildcard overlap; static wildcard parents are handled by the edge guard.
- **R3 P2-2 — partly:** unsupported-store refusal, detached bounded completion, distinct withdrawal errors and failure simulation are implemented. The [spec’s unconditional claim](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:156) remains inconsistent with permitted failed withdrawal.
- **R3 P2-3 — partly:** Linux reads and remove-and-rewrite are fixed; the portable opener’s claimed symlink refusal remains unproven as detailed above.
- **R3 P2-4 — resolved:** [cursor rotation](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certimport.go:375) advances past failures while retaining the five-attempt limit.
- **R3 P2-5 — partly:** [removal documentation](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/site/cli.md:2038) includes 30 minutes but still presents it as an unconditional maximum and omits storage-failure delays.

**New P2 — failed-confirmation response promises removal that may never happen.** At this commit, [certWithdrawFailed](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/console/domaincert_copy.go:55) promises issuer removal within minutes. If confirmation reads fail and withdrawal fails while the claim remains unchanged, [finishImport](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_invariant.go:198) returns that error. After storage recovers, [StaleImport](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/certimport_invariant.go:310) preserves the matching entry. An operator is therefore promised withdrawal while the certificate can remain served. Fault family: acquisition-bound authority and withdrawal recovery.

Targeted domains tests and the record-write census passed. Edge, host, console and root-read census checks were blocked by the read-only default Go cache. No files edited; concurrent copy edits were excluded from this commit-specific review.

**FIXES NOT CONFIRMED**