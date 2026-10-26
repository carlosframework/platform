Reviewed the plans at `2e487606` against the accepted spec, the pinned `18b5884b` baseline, `origin/main`, and the supplied remote-instances worktree. This was a source review; no files changed or tests ran. The sandbox is read-only, so the report follows here.

Code citations below refer to `18b5884b` unless stated otherwise.

1. **P0 — Plan 2, Task 7: the proposed pull error branch does not compile.**  
   [Plan line 1437](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1437) inserts `return errors.New(line)` into both forwarding functions. `dbPullForward` returns `(*dbdoor.Restored, error)` (`dbforward.go:481`), so it needs `return nil, errors.New(line)`. **Fix:** give the query and pull branches their respective return forms.

2. **P1 — Plan 1, Task 7: unreadable registries still produce HTTP 500 instead of unknown placement.**  
   [Plan line 2153](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2153) populates facts only after successful assembly and passes `routesOK=true`; the account loop does likewise at line 2140. However, `Assemble` returns an error on registry failure (`internal/console/view.go:595`), and both callers return HTTP 500 (`server.go:3255`, `3411`). The spec’s dash and Settings refusal never render. **Fix:** carry registry-read status through page assembly, render the specified unknown state, and test actual account, overview and Settings requests with a failing registry.

3. **P1 — Plan 1, Task 8: fleet instance creation omits `region_label`.**  
   [Plan line 2482](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2482) assigns the field inside `if placed == ""`. Fleet placements take the other path (`internal/console/apiinstances.go:1802`). Plan 2 consequently prints no placement for those creates, although §4 requires the added field and the helper already supports fleet labels. **Fix:** assign `RegionLabel` outside that conditional; retain the existing conditional for legacy fields. Add a fleet-create response and CLI-output test.

4. **P1 — Plans 1/2, Tasks 9/6: offline waiting sentences still expose raw region codes.**  
   [Plan 1 line 3175](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:3175) explicitly leaves these unchanged; [Plan 2 line 1269](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1269) changes only locally formatted arguments. The console constructs the waiting sentence using the raw code (`apiinstancemove_offline.go:122`), and the CLI prints that sentence verbatim (`move.go:1322`). Adding endpoint labels cannot change it. **Fix:** label the console-generated waiting prose using the cached map, cover its copy gate, and test a waiting response through the CLI.

5. **P1 — Plan 1, Task 4, and Plan 2, Task 5: incomplete snapshots are treated as successful reads.**  
   [Plan 1 line 1176](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:1176) accepts an incomplete first snapshot. [Plan 2 line 1104](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1104) checks only `err`. `ReadSnapshot` returns `err=nil, Complete=false` when individual files cannot be fetched or parsed (`internal/edgesfile/snapshot.go:225`). This violates both “codes before the first success” and the live-status fallback warning; missing files can also change the winning city vote. **Fix:** reject incomplete rebuilds, retain the previous console map, and use box words plus one warning in live status. Test failed GETs and malformed files, including the initial read.

6. **P1 — Plan 2, Task 2: older-console output contradicts the compatibility requirement.**  
   [Plan line 501](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:501) replaces parentheses with commas for every console; line 516 also removes the visibility gate regardless of label-field presence. Baseline `region_copy.go:11` uses parentheses, and `apps_region.go:37` suppresses the ordinary line when fewer than two regions are available. The “older console” test at line 442 derives its expectation from the newly changed formatter, so it endorses the regression. **Fix:** preserve baseline formatting and visibility when the new field is absent; use the new rules when present. Assert literal baseline output, including the single-region case.

7. **P1 — Plan 1, Task 10: a known but unavailable pooled placement still disappears.**  
   [Plan line 2929](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2929) deliberately says nothing for `Reason=="pooled"` with `Available=false`. That is a known result, produced when the manifest excludes home (`internal/console/regiondefault.go:67`). Surface 5 requires the placement line whenever the region is read. **Fix:** specify and review a pooled-unavailable line that accurately distinguishes the effective home placement from the stored region. Add this case beside the successful pooled test.

8. **P1 — Plan 1, Task 6: local rows lose labels when no release store is configured.**  
   [Plan line 1906](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:1906) makes local labeling conditional on `remote != nil`. But `remoteSource` returns nil when `cfg.Releases` is nil (`internal/console/remoteinstances.go:423`), even though registry rows still exist. Running, address flow and instance facts therefore receive empty labels instead of code/home/fleet fallbacks. **Fix:** supply label context independently of remote-record availability, and test registry-only rendering without a release store.

9. **P1 — Plan 2, Task 8: the app-list documentation describes the wrong placement.**  
   [Copy row RL-D2, line 64](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:64), installed at line 1479, calls the displayed region “the one its new instances start in.” `/list` displays stored placement. A pooled app can store `uk` while new pooled instances start at home (`internal/console/regiondefault.go:67`). **Fix:** describe the column as stored region or fleet, and direct readers to Running for effective creation placement, as §3.4 requires.

10. **P2 — Plan 1, Task 9: the move-view fixture cannot reach its assertions.**  
    [Plan line 2546](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2546) uses `newTwoBoxes`, whose manifest has `Pool:"shop"` (`remoteinstances_test.go:56`). `moveGate` rejects pooled instances (`apiinstancemove.go:86`). Independently, the test enables Phase 1 and then requests the offline door, which rejects `MovesEnabled=true` (`apiinstancemove_offline.go:98`). **Fix:** use valid non-pooled move fixtures, separate Phase 1 and offline configurations, and assert successful HTTP status before inspecting fields.

11. **P2 — Plan 2, Task 7: DB test expectations change without changing direct helper inputs.**  
    [Plan line 1450](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1450) changes `"uk"` expectations to `"region uk"`. Several unit tests call the formatting helpers directly with `"uk"` (`dbforward_test.go:77`, `81`, `260`); they never pass through `fwdPlace`. After the format-string change, those calls still produce `uk`, so the revised expectations fail. **Fix:** migrate direct helper inputs to complete place strings as well. Keep separate endpoint tests proving that absent `region_name` produces the legacy sentence.

12. **P2 — Plan 1, Task 4: the busy-day budget test allows generation changes to be ignored.**  
    [Plan line 1020](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:1020) asserts only an upper bound and discards GET counts. A refresher running solely on the 30-minute backstop passes both quiet and busy cases. **Fix:** assert the expected busy-day lower bound and GET count, verify that `Gen` receives `control/edges`, and prove that a generation change refreshes the published labels after the floor.

13. **P2 — Plan 1, Tasks 4/7/8: the store-budget tests do not prove zero added reads.**  
    [Plan line 2077](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2077) compares modified code with an empty versus populated cache. An unconditional new manifest read occurs in both measurements and passes. Task 4’s page comparison at line 1042 has the same weakness. Task 8’s `/list` check at line 2402 ignores calls outside three prefixes. The existing `TestRemoteInstanceRequestBudget` counts selected remote-record/report operations, not every store access. **Fix:** pin baseline operation counts by method and prefix for representative requests; assert zero total store calls for `/list`. Demonstrate failure when an unconditional read is added.

14. **P2 — Plan 2, Task 5: the required live-status store configurations are not exercised through production wiring.**  
    [Plan line 1004](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1004) supplies boxes directly to the printer. Its “one bucket” case only makes the deployment-store constructor fail. Neither case calls `statusLive`, where status-store selection actually occurs (`cli.go:3636`). These tests pass if production wiring omits labels or reads edges from the status bucket. **Fix:** exercise `statusLive` with injectable stores for successful shared-bucket and distinct-bucket cases, plus absent deployment configuration. Assert which store receives each read.

15. **P2 — Plan 1, Task 8: the claimed byte-identical `/api/cli/apps` check only checks shape.**  
    [Plan line 2414](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:2414) decodes the response and checks account keys and app-array types. Changed account values, omitted apps or reordered content can pass. That does not establish the explicit §10 compatibility requirement. **Fix:** compare the complete deterministic response with a baseline fixture, including values and ordering.

16. **P2 — Plan 1, Task 11, and Plan 2, Task 8: copy review can invalidate the census and leave reviewed changes uncommitted.**  
    [Plan 1 line 3132](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-1-console.md:3132) obtains census approval before applying Luna’s edits to console code and templates. Those edits can change the envelopes checked by `TestPlan14RootReadCensus` (`internal/provision/plan14_root_reads_test.go:587`). Its final `git add` at line 3153 excludes the copy changes and review artifacts. [Plan 2 line 1503](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-25-region-labels-2-cli.md:1503) likewise excludes code and copy-record changes made in its Luna step. **Fix:** finish and commit copy review first, regenerate the census against that code, obtain the applicable independent approval, and explicitly stage all reviewed changes and artifacts before pushing.

Interpretation rulings:

- Plan 1 item 1: **holds**; the registry predicate needs an exported wrapper.
- Plan 1 item 2: **holds**; no `queued` constant exists in the relevant state blocks.
- Plan 1 item 3: **holds with correction**; the pooled-unavailable case still needs a placement line, finding 7.
- Plan 1 item 4: **holds** under the spec’s explicit `s.audit`/C21 scope.
- Plan 1 item 5: **holds**; conflicting account-local app names must not acquire an arbitrary account’s label.
- Plan 1 item 6: **does not hold**; incomplete initial reads must retain fallback behavior, finding 5.
- Plan 1 item 7: **holds**; field presence distinguishes unknown placement from an older console.
- Plan 1 item 8: **holds**; the additional flat field is compatible with older consumers.
- Plan 1 item 9: **holds**; the existing empty-cell mark is appropriate.
- Plan 1 item 10: **holds**; everywhere rows and other accounts are excluded.
- Plan 1 item 11: **does not hold**; the CLI prints the server’s waiting sentence verbatim, finding 4.
- Plan 2 item 1: **holds**; preserve older consoles’ existing full-place text.
- Plan 2 item 2: **does not hold** against the brief’s explicit older-console byte compatibility, finding 6.
- Plan 2 item 3: **holds for label-capable consoles**. Keep RC-8’s accepted sentence as specified; dropping it would require a separate spec/copy decision.
- Plan 2 item 4: **holds**; C30 already names the fleet.
- Plan 2 item 5: **holds**; without a configured home name, use “the home region.”
- Plan 2 item 6: **holds**; DBF-33 needs its own recorded row.
- Plan 2 item 7: **holds**; reusing the initial instance list respects the request budget.
- Plan 2 item 8: **holds** for the specified new and legacy response shapes.

REVISE