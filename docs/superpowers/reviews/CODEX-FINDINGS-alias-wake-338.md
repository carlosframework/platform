| Census item | Verdict | Evidence |
|---|---|---|
| `Edge.currentHosts` | APPROVE | [edge.go:1215](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1215) preserves platform aliases in the parent set; attached hostnames clear `platformAlias` at line 1062. No new input authority. |
| `Edge.Reload` | APPROVE | [edge.go:1023](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1023) uses the existing registry snapshot and already-built upstreams. No additional privileged filesystem operation or root-side validation change. |
| `platformAliasFold` | APPROVE | [platformalias.go:37](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:37) reads route columns and builds maps; it opens nothing. The `legacy` / `accepted-legacy` disposition fits these reads. |
| `internal/edge` envelope | APPROVE | Reviewed all changed production declarations and their dispatch consumers. The Linux envelope, three function digests, frozen-row fingerprints and appended chain seal match. These census approvals do not clear the behavioral findings below. |

1. **P1 — Tenant boundary / maintenance fence: non-ready sources restore the unsafe direct proxy.**  
   [platformalias.go:41](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/platformalias.go:41) excludes non-ready routes from both ownership maps. When an instance changes from `ready` to `moving`, its still-ready platform alias therefore becomes neither resolved nor rejected. Reload retains the alias’s original `unixProxy`, without hibernation or the instance’s fence. The move path explicitly sets that status before quiescence at [movespass.go:1557](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/movespass.go:1557). While the socket remains live, alias requests can still reach it. A foreign alias likewise escapes rejection when the foreign socket owner becomes non-ready.

   **Fix:** distinguish socket ownership from eligibility to serve. Refuse aliases whose known source is non-ready or foreign instead of treating those sockets as unowned. Add a request-level test covering a ready → moving transition and reload. **Fault family:** alias requests must retain the source’s readiness, tenancy and maintenance restrictions.

2. **P1 — Path routing: an alias’s own prefix map disables the wake fix entirely.**  
   The `own.paths != nil` condition at [edge.go:1034](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1034) preserves the complete old alias entry. Requests for `/` or an unmatched prefix return that entry through [edge.go:1496](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1496). Consequently, a sleeping instance still produces 502, and the instance’s gate and fence remain bypassed on that fallback.

   **Fix:** inherit the instance’s upstream entry while preserving the alias’s own prefix map. Test both an unmatched path waking the instance and a matched prefix reaching its configured target. **Fault family:** path dispatch must preserve lifecycle protection for the default backend.

3. **P2 — Asset cache: policy resolution disagrees permanently with the folded upstream.**  
   After [edge.go:1038](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1038), the alias’s upstream names the instance. However, [assetpolicy.go:253](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/assetpolicy.go:253) still resolves it to the platform row. Ordinary minted aliases lack the instance’s asset generation; aliases carrying asset metadata instead fail the primary comparison at [assetcatch.go:245](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/assetcatch.go:245). Local caching and acknowledged remote fills cannot work for these folded names, including hostnames attached to them.

   **Fix:** apply the same primary resolution in asset-policy construction, including generation, gates and path exclusions. Test cache fill followed by a hit through a platform alias. **Fault family:** cache policy and request dispatch must identify the same primary.

4. **P2 — Homes / ACME: rejected aliases remain advertised deployment-wide.**  
   Deleting a foreign alias at [edge.go:1026](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/edge.go:1026) changes only the local routing map. The publisher still includes its ready registry row at [edgesfile.go:584](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/host/edgesfile.go:584). Other edges continue advertising that home and forwarding requests that it refuses. Certificate admission also remains possible because [certsync.go:195](/home/paulca/amadan.net/carlos/platform-alias-wake/internal/edge/certsync.go:195) uses `deploymentHost`, which accepts published home-map membership.

   **Fix:** apply the alias rejection rule before publishing homes and dependent attached hostnames. Test the published file and another edge’s certificate admission. **Fault family:** advertised serving and certificate eligibility must match actual routing.

No P3 findings.

Reviewed requested commit `e06f553b312a4e7f71dfb4e09443861bf13e9eb7` against `origin/main`. Formatting and diff checks passed. Targeted alias tests could not start because the read-only filesystem prevented Go from creating its build directory; execution and mutation-test results remain unverified. No files changed.

NOT READY