| Earlier finding | Disposition |
|---|---|
| Round 1 #8 — Surface inventory | **Partially closed.** §§4–5 now cover the console-backed routes command. However, [spec:155](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:155) promises a raw-code fallback against older consoles, whose [`apiRoute`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/apiroutes.go:51) contains neither `region` nor `region_name`. **Fix:** explicitly display an unavailable value when both fields are absent; distinguish absence from a known empty/home region. |
| Round 2 #1 — Added `appDefault` reads | **Closed for request cost.** [§3.4, spec:97](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:97) confines the new labels to SQLite and cached names, avoiding the live reads in [`regiondefault.go:36`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/regiondefault.go:36). The replacement introduces the separate compatibility issue below. |
| Round 2 #2 — Separate status/deployment stores | **Closed.** [§5 row 24, spec:149](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:149) explicitly separates the stores and defines failure handling. This matches the distinct resolution paths in [`cli.go:3638`](/home/paulca/amadan.net/carlos/platform-member-moves/cli.go:3638) and [`cli.go:2067`](/home/paulca/amadan.net/carlos/platform-member-moves/cli.go:2067). |

Reviewed `dab12d2c` against local `origin/main` (`7f876771`) and `console-remote-instances` (specified `e448024d`, also checked current tip `02edd585`). No self-serve dependency is required.

3. **P2 — The SQLite-only replacement loses supported legacy fleet placements.**  
   **§3.4, [spec:97](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:97).** The revised rule recognizes fleet placement only through `apps.placement`. Main still supports apps whose placement exists solely in registry routes: [`appPlacement`, fleets.go:490](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/fleets.go:490) falls back to those routes when the stored column is empty. [`TestAppPlacementFallsBackToRouteWhenStoreEmpty`, fleets_test.go:373](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/fleets_test.go:373) explicitly preserves this case.

   **Breaking case:** An existing app has empty `apps.region` and `apps.placement`, but its routes carry `fleet/private`. The revised overview, Settings and app-list rules label it with the platform home region, although placement resolution still returns `fleet/private`. Rev 2’s use of `appPlacement` retained that distinction.

   **Fix:** Preserve the route-derived fallback without calling `appDefault`: reuse already-loaded registry rows where available and provide a cached placement result for SQLite-only consumers. Define an unavailable state when placement cannot be established. Add the existing legacy-fleet fixture to the label and request-budget tests.

Source review only; no tests run. Read-only permissions prevented writing `CODEX-FINDINGS-REGION-LABELS-R3.md`. No files changed.

REVISE