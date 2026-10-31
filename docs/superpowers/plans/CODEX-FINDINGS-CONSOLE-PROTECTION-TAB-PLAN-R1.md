**NOT READY — round 1: four P1 findings and two P2 findings.** Reviewed at `381294a6f0b52128ae898397bf7c7274939331ae`. No files changed; findings are based on source inspection.

1. **P1 — Task 2: group keys use the wrong tier conversion.**  
   **Invariant:** stored group keys must match the catalogue’s `<tier>/<group>` names.

   [Plan:97](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:97) specifies `string(rule.Tier)`. However, `Tier` is a `uint8`; hard and probe are values 1 and 2 ([ref.go:40](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/reqrec/ref.go:40)). That conversion produces `"\x01/secrets"` and `"\x02/wordpress"`, not the promised keys. The group-name lookup falls back to “Other”, and Task 2’s expected tallies fail.

   **Fix:** use `rule.Tier.String()`, already implemented at [ref.go:54](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/reqrec/ref.go:54), consistently in counting and catalogue-coverage tests.

2. **P1 — Tasks 1 and 4: ownership changes leave group counts without matching totals.**  
   **Invariant:** each owner’s group total must equal their watched-plus-blocked total.

   The plan resets hourly protection counters on ownership change but preserves both owners’ daily tallies ([plan:46](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:46), [plan:60](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:60)). Existing accumulation holds only one row per host per hour and replaces its owner before adding deltas ([edge.go:100](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/usage/edge.go:100)); the live meter likewise holds one row per host ([usagemeter.go:37](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/usagemeter.go:37)).

   Example: owner A records three watches at 09:05; owner B takes over at 09:30. A’s hourly counters disappear, but A’s daily group tally remains three. A can therefore see zero caught alongside three grouped matches. The approved spec explicitly requires these totals to match ([spec:128](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/specs/2026-10-30-console-protection-tab-design.md:128)); its proposed reset mechanism also needs reconciliation.

   **Fix:** preserve protection aggregates by host and owner through both meter drain and stored merge, additively beside the legacy rows. Test transfers within one hour and within one drain interval, asserting totals and groups agree for both owners.

3. **P1 — Task 4: every counted window becomes permanently partial.**  
   **Invariant:** counting-start and coverage information must describe collection history, not the selected range’s boundary.

   [Plan:195](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:195) takes the first checked hour **inside the window**, marks its day partial, then makes the summary partial. Thus every nonempty counted window is partial forever, and switching between 7 and 30 days changes the claimed counting-start date. This directly contradicts `TestSumProtectionNothingCaught`, which requires `Partial false` for a window after counting began ([plan:205](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:205)). The reader supplies only the requested dates ([plan:145](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:145)), so the aggregator cannot establish that earlier start.

   **Fix:** supply start/coverage evidence independent of the selected window, or explicitly distinguish a known start from “already counting by this date”. Define how that evidence is stored or read within the request budget. Test the same established collection history through both ranges.

4. **P1 — Task 1: the specified overflow algorithm fails its own cap test.**  
   **Invariant:** the group map contains at most 32 keys, including `other`.

   [Plan:50](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:50) redirects a new group only once the map already contains 32 keys. Starting empty, that admits 32 named groups, then creates `other` as key 33. Forty distinct groups produce 33 keys and `other == 8`; [plan:59](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:59) requires 32 keys and `other == 9`.

   **Fix:** reserve one slot for `other`: admit at most 31 named keys, while continuing to increment existing keys. Apply the same rule during tally merging.

5. **P2 — Task 8: the size gate permits objects that defeat the read budget.**  
   **Invariant:** representative edge days remain cacheable, preserving the promised warm-view request count.

   [Plan:378](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:378) accepts anything below 2 MiB. The approved spec requires staying well below **1 MiB**, the cache-body limit ([spec:183](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/specs/2026-10-30-console-protection-tab-design.md:183)). Bodies above that limit remain readable but are discarded from the cache ([usagedays.go:448](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/console/usagedays.go:448)). A 1.5 MiB fixture would pass while requiring settled-day GETs on every view.

   **Fix:** assert a documented margin below `usageDayCacheMaxBody`, separately from `usageDayReadCap`, and verify a second read of a settled fixture avoids the underlying store.

6. **P2 — Task 6: the Logs link does not select the requests represented by the count.**  
   **Invariant:** drilling into a count preserves its counted population.

   [Plan:301](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/docs/superpowers/plans/2026-10-30-console-protection-tab.md:301) selects only blocks whenever any block exists, hiding all watched matches in a mixed total. Otherwise it selects every watch, including excluded burst-rule matches: the observer records those as watches without a burst exclusion ([reqrecords.go:75](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/edge/reqrecords.go:75)). Existing field filters support exact equality; repeated `kind` parameters overwrite each other rather than forming an OR ([apilogs.go:134](/home/paulca/.cache/tmp/claude-1001/design-console-protection-tab/internal/console/apilogs.go:134)).

   **Fix:** provide separate watched/blocked links or a protection filter supporting both kinds while excluding burst rules. Preserve it through form submission and live following. Test mixed traffic and ordinary `/admin` visits. Match the selected UTC window where records remain available, and state the retention limit for older counts.

**Verdict: NOT READY.**