- **Round 1 P1, closed-door count — resolved.** The inventory and assertion both require 66.
- **Round 1 P1, write identity — partly resolved; P1 remains.** API and store checks are fixed, but the browser still captures identity after its initial app lookup.
- **Round 1 P2, operator paths — resolved under the Round 2 ruling.** Member operators retain authority; non-member operators use the CLI.
- **Round 1 P2, pooled display — resolved.** CLI output now distinguishes the stored region from pooled placement.
- **Round 1 P2, unnamed home — resolved.** Writes are refused before region validation when the home is unnamed.

Reviewed `6f8d3b5c114bcb376d9e84d49855feb150ff83ec` against `origin/main` at `b1d00ca7d84dd2c158151469f9fd40283707e33b`. No files changed.

1. **P1 — Write identity: the browser can still change a replacement app.**

   [handleAppRegionSet:405](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:405) first calls `accountApp`, whose [existence check:3701](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:3701) captures no incarnation. It then calls `FormValue("csrf")`, parsing the request body, before capturing identity at [appregionset.go:427](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:427).

   **Failure scenario:** the handler finds `shop`; form-body reading pauses; another request renames `shop` away and creates a replacement; form reading resumes. The handler captures the replacement’s incarnation. Both later comparisons succeed, and it changes and audits the replacement.

   The [replacement test:488](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset_test.go:488) supplies an already-captured incarnation directly to `setAppRegion`. It cannot catch this handler-level window.

   **Fix:** establish one app-resolution boundary that returns the incarnation with the existence result, and preserve that identity through the mutation. Add a browser-handler test that pauses body reading while the name is replaced.

   **Fault family:** a mutation must affect the app incarnation the request originally resolved. This is the unresolved Round 1 invariant.

2. **P1 — Account resolution: an operator’s name-based API request can mutate another account.**

   [appRegionCaller:124](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:124) tries a global `AccountBySqid` lookup and immediately returns its result. It does this even without `?exact=sqid`, before considering the caller’s account-name matches.

   **Failure scenario:** an operator belongs to account A, named `cdef`, while account B has sqid `cdef`. Both contain `shop`. A direct `PUT /api/cli/apps/cdef/shop/region` intended to address A by name changes B instead. Creating B can therefore change what an existing name-based request targets.

   The shared resolver explicitly rejects this precedence because it silently changes the target account: [apicli.go:172](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/apicli.go:172). The new [operator-name test:465](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset_test.go:465) uses a non-colliding name. The CLI canonicalizes its reference, so this finding concerns direct API requests.

   **Fix:** preserve collision detection for non-exact requests. Refuse a membership-name/global-sqid collision and require `?exact=sqid`; retain operators’ approved access to non-member accounts by explicit sqid.

   **Fault family:** account references must not silently select a different tenant when another matching identifier exists.

3. **P2 — Concurrent placement: the fleet refusal can become stale before the write.**

   Fleet placement is checked at [appregionset.go:298](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:298), before `lockApp`. The placement writer at [fleets.go:657](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/fleets.go:657) does not share that lock. Neither incarnation comparison includes placement, and the [UPDATE predicate:1716](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:1716) checks only identity, live state and the previous region.

   **Failure scenario:** region validation observes an unplaced app; a concurrent placement commits `fleet/racks`; the region write then succeeds and reports that new instances start in the selected region, although the fleet now governs them. I executed the exact UPDATE against in-memory SQLite after that placement transition: it affected one row.

   **Fix:** make the validated placement part of the atomic write condition, or serialize placement validation and mutation with the placement writer. Add a controlled concurrent-placement test.

   **Fault family:** the placement prerequisite for changing the default must remain valid when the write commits.

No P3 findings.

Stopping rule 2 applies to the repeated write-identity finding. Before another patch, choose between refusing the case up front, removing the browser write, or enforcing the incarnation invariant at one shared boundary with a controlled race test. I recommend the shared boundary.

The remaining reader paths do not move or rewrite existing instances. Seeded creates pass through the same defaulting checks; deploy and canary compare the stored region; `changed` is accepted as display metadata. The migration adds and preserves `region_set_at`, and main’s already-rebuilt schema path remains structurally compatible. GET and the added page control introduce no bucket reads or polling.

The targeted Go tests could not start because the read-only sandbox prevented creation of Go’s work directory. This is a validation limitation, not a failing test result. The inspected new Go files are formatted. `git diff --check` reports trailing spaces in the committed Round 1 findings Markdown.

Census verdicts for this tip:

| Unit or envelope | Verdict and evidence |
|---|---|
| `NewServer` | **Approve.** [server.go:1738](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:1738): route registration only; existing read basis unchanged. |
| `Store.NonHomeAppRegions` | **Approve.** [store.go:1735](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:1735): same console-owned query, with the later discrepancy cutoff. |
| `Store.migrate` | **Approve.** [store.go:574](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:574): additive column through existing execution sites. |
| `Store.migrateAppsKey` | **Approve.** [store.go:715](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:715), [store.go:734](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:734): preserves the column in the existing transactional rebuild. |
| Template `external` unit | **Approve.** [app_settings.html:25](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/templates/app_settings.html:25): embedded form and CSRF field; no new read authority. |
| `.` envelope | **Approve.** [apps.go:159](/home/paulca/amadan.net/carlos/platform-app-region/apps.go:159), [apps_region_cmd.go:55](/home/paulca/amadan.net/carlos/platform-app-region/apps_region_cmd.go:55): dispatch, authenticated API calls and formatting; no new root execution or filesystem authority. |
| `internal/console` envelope | **Approve.** [appregionset.go:118](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:118), [appregionset.go:251](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:251), [store.go:1710](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:1710), [server.go:4440](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:4440): configured stores and console-owned SQLite; host-claim writes remain refused. The findings above do not expand root-read targets or weaken the recorded root-read basis. |
| `internal/console/templates` envelope | **Approve.** [app_settings.html:25](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/templates/app_settings.html:25): unchanged embedded-template boundary. |
| `internal/regionlabel` envelope | **Approve.** [regionlabel.go:81](/home/paulca/amadan.net/carlos/platform-app-region/internal/regionlabel/regionlabel.go:81): sorts existing in-memory keys; no I/O. |

**NOT READY**