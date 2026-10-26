Reviewed round 1 of 3 at `f686d3d5e26efd000f144e10a94318f96a7f65e5` against `origin/main` (`b1d00ca7d84dd2c158151469f9fd40283707e33b`). No files changed.

1. **P1 — Tests: the closed-route test necessarily fails.**
   The two additions at [svcroutes_test.go:260](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/svcroutes_test.go:260) increase `closedDoors` from 64 to 66. [Line 1103](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/svcroutes_test.go:1103) still requires `seen == 64`. Even when every authorization refusal succeeds, the test fails its final assertion. I verified both list counts directly from the Git revisions.
   **Fix:** update the expected count and its explanatory message to include both region routes, then run this targeted test.
   **Fault family:** the security-route inventory and its executable assertion must agree.

2. **P1 — Write identity: an in-flight request can change a replacement app.**
   [appRegionApp](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:148) checks existence without capturing an incarnation. The first incarnation read occurs at [appregionset.go:311](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:311), after request parsing, remote reads and policy validation.

   If `shop` is renamed away or purged and recreated during that interval, the handler captures the replacement’s incarnation and writes its region. The SQL comparison succeeds because it compares against the replacement it just read. Earlier policy checks can also belong to the previous app.

   Furthermore, [SetAppRegion](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:1705) ignores `AppIncarnation.freed`, comparing only second-resolution `created_at`. An in-memory check using the exact SQL confirmed that replacing a row with the same timestamp permits the stale update.

   **Fix:** capture the incarnation when resolving the app, then compare the complete identity under the existing app/name locking discipline before validation and commit. Preserve identity through the write. Add controlled rename/recreate and same-second replacement tests.
   **Fault family:** a mutation must affect the app incarnation the request originally resolved.

3. **P2 — Authorization: operator permission is lost on two supported paths.**
   The browser handler calls `accountApp` at [appregionset.go:394](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:394). Its underlying [account gate](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:2696) searches memberships only. An ops owner or listed system operator who is not a member receives 404 before CSRF or operator authorization is checked. They also cannot reach the Settings control.

   Separately, an operator who is an ordinary member and addresses the API by account name falls through to [appregionset.go:139](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:139), which requires ownership and forgets their operator status. The equivalent sqid request succeeds.

   **Fix:** retain operator authority through account resolution; implement the browser’s session → CSRF → owner/operator gate and provide access to the advertised control. Add browser tests for both operator kinds without membership, and API tests for the name fallback.
   **Fault family:** equivalent authorized requests must retain the same owner-or-operator permission.

4. **P2 — CLI output: stored region is presented as effective placement for pooled apps.**
   [apps_region_cmd.go:106](/home/paulca/amadan.net/carlos/platform-app-region/apps_region_cmd.go:106) always prints “new instances start there” for a non-fleet app. GET returns the stored region without reading pool policy. An app storing `uk` with a pooled manifest therefore reports London, although [regiondefault.go:70](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/regiondefault.go:70) explicitly makes its no-region pooled creates use the home.

   **Fix:** describe GET’s result as the stored app region and qualify its applicability. Preserve the zero-bucket-read GET budget. Add a pooled-app output case and correct the equivalent documentation claim.
   **Fault family:** stored defaults must not be presented as effective placement when another policy overrides them.

5. **P2 — Configuration: an unnamed home makes the change one-way.**
   [appregionset.go:253](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:253) rejects an empty value but permits an eligible non-home code without requiring `HomeRegion`. With no named home, [explicitChoices](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/regionclaim.go:83) omits the home, and [homeRegionIn](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/apiinstancemove.go:312) cannot map any nonempty input to it.

   Consequently, a console with eligible `uk` boxes and no `CONSOLE_HOME_REGION` can change an app to `uk`, but neither this command nor an explicit instance-region value can select the home afterward.

   **Fix:** require a named home before accepting a non-home default, while retaining the approved switch-off behavior when the home is named. Test this configuration explicitly.
   **Fault family:** every stored non-home default must leave the home explicitly selectable.

No P3 findings.

The shared authentication code refuses expired/revoked tokens and every service role before account resolution. Ordinary non-members retain the standard 404, and API Trash details follow account authorization. Existing-instance readers do not move or rewrite records; seeded creates use the same defaulting path. The migration preserves `region_set_at` through the rebuild, and rollback to main remains structurally compatible. GET and the added page controls introduce no bucket reads or polling.

The new tests cover ordinary owner/member behavior, several refusals, unchanged existing instances and deploy-region behavior. They do not cover the replacement races or operator paths above. Go tests could not start because the read-only sandbox prevented creation of Go’s work directory; this is a validation limitation, not a test result. `git diff --check` passed.

Census verdicts for the reviewed tip:

| Unit or envelope | Verdict and evidence |
|---|---|
| `Server.NewServer` | **Approve.** [server.go:1738](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:1738): route registration only; existing read basis unchanged. |
| `Store.NonHomeAppRegions` | **Approve.** [store.go:1725](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:1725): same console-owned query, with a later discrepancy cutoff. |
| `Store.migrate` | **Approve.** [store.go:574](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:574): additive column through existing execution sites. |
| `Store.migrateAppsKey` | **Approve.** [store.go:715](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:715), [store.go:734](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/store.go:734): preserves the new column in the existing transactional rebuild. |
| Template `external` unit | **Approve.** [app_settings.html:25](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/templates/app_settings.html:25): embedded form markup and CSRF field; no new read. |
| `.` envelope | **Approve.** [apps.go:156](/home/paulca/amadan.net/carlos/platform-app-region/apps.go:156), [apps_region_cmd.go:55](/home/paulca/amadan.net/carlos/platform-app-region/apps_region_cmd.go:55): CLI dispatch, authenticated API calls and formatting; no new root execution or filesystem authority. |
| `internal/console` envelope | **Approve.** [appregionset.go:116](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:116), [appregionset.go:246](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/appregionset.go:246), [server.go:4440](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/server.go:4440): existing configured stores and validated region vocabulary; host-claim writes refused. The correctness findings above do not introduce a new root-read target or weaken the recorded root-read basis. |
| `internal/console/templates` envelope | **Approve.** [app_settings.html:25](/home/paulca/amadan.net/carlos/platform-app-region/internal/console/templates/app_settings.html:25): same embedded-template boundary. |
| `internal/regionlabel` envelope | **Approve.** [regionlabel.go:81](/home/paulca/amadan.net/carlos/platform-app-region/internal/regionlabel/regionlabel.go:81): sorts keys from an existing in-memory map; no I/O. |

**NOT READY**