| Unit or envelope | Verdict | Reason and lines reviewed |
|---|---|---|
| `RunWithActivatorReady` | Approve | `edge.go:5941–5959,6104–6137,6159–6179`. All five direct read sites unchanged. The extraction preserves the raw cache handle and issuance gate. `legacy`, `accepted-legacy` remains correct. |
| `(*Edge).edgeServerTLSConfig` | Approve | `edgetls.go:26–147`. Preserves host policy, wrapper order, warm registration and issuance gates. Production passes a nil ACME client. The only added read is through `exactFor`. |
| `(*wildcardManager).obtain` | Approve | `wildcard.go:757–777`. Passes the P-384 curve. Coverage validation remains intact. One existing PEM `Put` under `wildcardPEMKey(parent)`. |
| `wildcardKeyCurve` | Approve | `wildcard.go:779–781`. P-384 as approved. No external reads or writes. |
| `preIssueKeyCurve` | Approve | `wildcard.go:783–786`. Retains P-256. No external reads or writes. |
| `dns01Order` | Approve | `wildcard.go:797–850`. Only certificate key generation changes. Zone checks, account handling, authorization and DNS challenge processing remain intact. |
| `dns01AccountKey` | Approve | `wildcard.go:970–1005`. Existing keys load unchanged. Only a genuine cache miss permits minting P-384. Serialization, error handling and the single fixed-key PEM `Put` remain intact. |
| `dns01OrderFunc` | Approve | `precert.go:222–230`. Preserves challenge validation and passes P-256 for exact names. |
| `wrapGetCertificate` | Approve | `wildcard.go:1193–1195`. Both optional callbacks are nil. Existing behavior preserved. |
| `wrapGetCertificateImports` | Approve | `wildcard.go:362–381,1217–1252`. Preserves ALPN and import precedence, raw-SNI coverage and wildcard fallback. Checks usability and client compatibility before exact lookup. No new issuance path. |
| `exactFit` / `exactFor` | Approve | `wildcardfit.go:12–64`, `certsync.go:1838–1844,1878–1885,1958–1978`, `domains/claims.go:966–994`, `certcache.go:33–42`, `certimport.go:175–178`. Canonical hostname validation precedes reads. Labels are bounded to 63 characters and hosts to 253. Separators and arbitrary suffixes are excluded. At most two local keys per hello, snapshot before local for each, with no memo, publishing, ordering or writes. |
| `internal/edge` envelope | Approve | `census-proposal-pq-cert-keys.md:7–19`, `plan14-root-reads-pq-cert-keys.tsv:3–5`, `plan14-root-reads-chain.tsv:434–435`. Independently recomputed the declaration digest, legacy fingerprint, both chain seals and the 155-file envelope digest. All match. The service runs as `carlos` (`carlos-edge.service:41,70`). No additional root authority or weakened check. |
| 9B8 `wildcardManager.obtain` re-pin | Approve | `wildcard.go:763–775`, `plan9_b8_census_test.go:785–786`, `pq_cert_keys_census_test.go:19–26`. Both declaration digests verified. The sole cache write remains `nonrecord`, `sel:Put`. |
| 9B8 `dns01AccountKey` re-pin | Approve | `wildcard.go:970–1005`, `plan9_b8_census_test.go:787–788`, `pq_cert_keys_census_test.go:19–26`. Both declaration digests verified. The sole account-key write remains `nonrecord`, `sel:Put`. |
| 9B8 inventory layer | Approve | `pq_cert_keys_census_test.go:17–33`, `plan9_b8_census_test.go:360–372`. Copies the previous inventory, changes only the two digests and rejects unlisted re-pins. |
| Remaining production diff | Approve | `Makefile:26,30,47`, `internal/sourceguardtest/sourceguardtest.go:25–116`. Build recipes disable workspace overrides. The source guard is test-only. No additional production reads or writes in `45f50900d..71ccf3945624e46c75263cc6b94ebf691850a878`. |

CENSUS APPROVED