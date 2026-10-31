**P1s remain: three P1s and two P2s outstanding.** Reviewed HEAD `dd4a864c88402823755516865678050573540591`. Source inspection only; no files changed.

| Round 1 finding | Disposition | Evidence and remaining action |
|---|---|---|
| R1-1: tier conversion | **Fixed** | Task 2 uses `rule.Tier.String()` ([plan:101](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:101)), matching [ref.go:54](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/reqrec/ref.go:54). |
| R1-2: ownership loses matching totals | **Fixed** | Hourly counts and daily groups now share the host-account-app tally. Tests cover transfers within an hour and within a drain ([plan:50](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:50), [plan:108](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:108)). |
| R1-3: coverage depends on the selected window | **Not fixed — P1** | The permanent-partial problem is removed, but Task 4 checks the preceding hour only when its day is among the sources ([plan:201](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:201)); Task 3 reads only supplied dates ([plan:150](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:150)). With uncounted traffic on October 29 at 23:00 and counting beginning October 30 at 00:30, the November 5 **30-day** view marks October 30 partial; the **7-day** view marks that same day complete. **Invariant:** collection coverage is independent of the selected boundary. **Fix:** provide preceding-day evidence within the spec’s extra-day budget, or persist transition evidence; test an upgrade inside the first selected hour. |
| R1-4: group-cap overflow | **Fixed** | `AddGroup` reserves the `other` slot and is used during both accumulation and merge ([plan:54](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:54)). |
| R1-5: size gate exceeds cache limit | **Fixed** | Task 8 requires less than 768 KiB and a second-read cache test ([plan:392](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:392)), below the 1 MiB limit ([usagedays.go:54](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/console/usagedays.go:54)). |
| R1-6: Logs population differs from counts | **Not fixed — P2** | The watch/block union, burst exclusion, filter preservation and retention note are addressed. The link still specifies `since=168h` ([plan:314](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:314)), which means `now−168h` ([filter.go:89](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/applog/filter.go:89)). At November 5, 13:00 UTC, it includes October 29 afternoon, outside the counted October 30–November 5 dates. **Invariant:** drill-down preserves the counted population. **Fix:** use the summary’s UTC start timestamp, intersect with retention, and preserve the bounds through form submission and following. |

The following findings are new.

1. **P1 — Task 2 omits protection checks in the far asset handler.**

   **Invariant:** every eligible protection check and match contributes once fleet-wide.

   Task 2 places counting only in the `ServeHTTP` observer ([plan:123](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:123)). However, `serveAssetFar` returns before that observer is installed ([edge.go:1879](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/edge.go:1879)). It creates its own guard state, checks rules, and can answer a block locally ([assetcatch.go:1095](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/assetcatch.go:1095)); its separate defer records those matches ([assetcatch.go:1086](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/assetcatch.go:1086)).

   A locally blocked asset-path probe therefore appears in Logs but contributes **zero checked, zero blocked and no group count**. Warm asset hits also lose their checked denominator.

   **Fix:** include `assetcatch.go` in Task 2. Define counting ownership across locally answered requests and requests handed to the home, using the existing handoff distinction to prevent duplicates. Test local blocks, warm hits, acknowledged fills and forwarding failures, with request recording disabled too.

2. **P1 — Tasks 1 and 4 let another app’s mode certify uncounted traffic.**

   **Invariant:** “complete” coverage requires evidence for the app’s traffic; a box’s configured mode is insufficient.

   Task 1 adds `GuardModes[hour]` whenever a flush contains any row ([plan:57](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:57)). Task 4 then calls every app’s traffic in that box-hour counted whenever that mode set is nonempty ([plan:200](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:200)).

   Example: no traffic at 08:00; an old binary serves app A at 09:05; after an upgrade, app B receives a request at 09:35. The day merge retains A’s earlier row ([edge.go:100](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/usage/edge.go:100)), while B’s flush adds `catalogue` for hour 09. A now has “complete” coverage despite **no checked count at all**. No preceding uncounted hour exists to trigger `switched`.

   This contradicts the approved rule that traffic with no app checked count must not mean nothing caught ([spec:147](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/specs/2026-10-30-console-protection-tab-design.md:147)).

   **Fix:** preserve coverage evidence per host-owner alongside its protection totals; retain an explicit unknown/uncounted state for pre-upgrade traffic. Use box modes to describe operation, not certify coverage. Test the two-app upgrade above and mixed `off`/enabled hours.

3. **P2 — Task 6 does not place the protection filter before collection limits.**

   **Invariant:** unrelated records cannot evict matching records before filtering.

   Task 6 describes the predicate and console changes but omits its integration into the bounded log reader ([plan:303](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:303), [plan:313](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:313)). Existing `applog.Filter` supports equality constraints, not this catalogue-dependent predicate ([filter.go:14](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/applog/filter.go:14)). `ReadWindow` applies that filter before trimming to `collectCap` ([read.go:203](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/applog/read.go:203)).

   Filtering returned records in the console would lose an older protection match followed by 50,000 ordinary edge records. The four-record test would still pass.

   **Fix:** specify a shared predicate passed into the reader before its per-box and merged caps, and before pagination. Add an over-cap test through both the page and follow endpoint.

The coverage fault family has now appeared in two consecutive rounds. Under stopping rule 2, choose before another repair: refuse unsupported coverage cases, cut the definitive coverage/start claims, or enforce coverage in one place with guard tests. I recommend the third, with conservative unknown states where stored data cannot prove completeness.

**NOT READY.**