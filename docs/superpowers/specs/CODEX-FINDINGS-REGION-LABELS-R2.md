| Round-1 finding | Disposition |
|---|---|
| 1 — Fleet/pool boundaries | Closed: precedence now respects both boundaries. |
| 2 — Stored versus effective placement | Closed: §3.4 distinguishes them. Its data-access cost is addressed below. |
| 3 — `/list` elsewhere counts | Closed: counts removed; SQLite-only additions are feasible. |
| 4 — Box-to-placement mapping | Closed: retained, with known-home distinct from unknown. |
| 5 — Terminal move endpoints | Closed: endpoint-free outcomes retained. |
| 6 — Active-move response shapes | Closed: companions match the actual fields; command arguments retain codes. |
| 7 — Move direction | Closed: forward and return phases distinguished. |
| 8 — Surface inventory | **Still open, P2.** §5 now incorrectly excludes `carlos routes`; details below. |
| 9 — Single-region visibility | Closed: visibility changes and tests are specified. |
| 10 — Reversed copy IDs | Closed: C11/C12 assignments corrected. |

Reviewed `4df160ea` against local `origin/main` (`7f876771`) and the specified dependency `e448024d`, also checking its current tip (`02edd585`). No self-serve branch is required.

For **round-1 #8**, §5 [spec:154](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:154) says `carlos routes` reads a box registry “with no console.” In fact, [routes_cli.go:52](/home/paulca/amadan.net/carlos/platform-member-moves/routes_cli.go:52) requires an API session and calls the console’s route-list endpoint. **Fix:** add region and label companions to that response and print the label, with an older-console fallback. The stated reason for excluding place names is false.

New findings:

1. **P2 — Reusing `appDefault` breaks the page-read budget.**  
   **§§3.4, 5, 7; [spec:95](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:95), [spec:193](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:193).** The overview and Settings gain explanations sourced from `appDefault`, but neither currently calls it, including on `console-remote-instances`. Every call performs `liveEdges` and `appPolicy` ([regiondefault.go:36](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/regiondefault.go:36)); the latter reads the instance manifest directly ([regioncandidates.go:285](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/regioncandidates.go:285)). Consequently, visiting these pages adds bucket reads despite §7 classifying them as existing reads. The proposed counting-store test would fail.

   **Fix:** separate presentation from live eligibility reads. Specify how these pages obtain policy facts from already-read data or a change-index-backed cache, with an explicit unavailable state. Keep direct `appDefault` calls confined to existing callers unless the request budget is deliberately revised.

2. **P2 — `status --live` needs a separate deployment-store source.**  
   **§5, surface 24; [spec:148](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:148).** “The bucket” is ambiguous here: [cli.go:3638](/home/paulca/amadan.net/carlos/platform-member-moves/cli.go:3638) resolves the **status bucket**, preferring `CARLOS_STATUS_BUCKET`, and opens that store. Edges files belong to the deployment bucket. Separate buckets are supported, so reading `control/edges/` through the existing store produces no labels even when the deployment has complete placement metadata.

   **Fix:** explicitly resolve the deployment store for edges while retaining the status store for box reports. Define the fallback when deployment configuration or access is unavailable, and test distinct status/deployment buckets.

The additive wire changes, C23 suffix rule, fleet/pool precedence, terminal-outcome handling and database-moving fallback are sound. A1 followed by A2 remains feasible after these corrections.

---

**FIRST PROMPT:**  
Round-2 review of the region-labels design at `4df160ea`.

**WHAT:**  
Verify code claims and independence from self-serve branches.

**STATUS:**  
One prior P2 remains open; two new P2 findings. Source review only; no tests run. Read-only permissions prevented writing the requested findings file.

**NEEDED:**  
Nothing for this review.

**RECOMMENDED:**  
Correct the routes exclusion and specify the two missing data-source contracts before implementation.

**SESSION:**  
Safe to close. No files changed or background processes started.

REVISE