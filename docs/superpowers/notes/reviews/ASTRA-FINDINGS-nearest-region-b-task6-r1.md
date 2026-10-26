Reviewed Task 6, round 1, at `45dbce1b4b75f890eca1988eea4dd47c28c882aa`.

1. **P1 — Closing a fleet can exempt a region’s bucket.** Spec §3; Task 6.
   
   [`closedTargets`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:114>) excuses every bucket named by any closed fleet. [`complete`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:433>) skips those targets, including their imported hostnames at line 476. Fleet creation accepts a bucket name without checking exclusive ownership ([fleets.go:198](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/fleets.go:198>)).
   
   **Failure:** A fleet names `data-ie`, also used by region `ie`. Closing that fleet allows completion without scanning `data-ie`; a hostname with only bucket leftovers remains unmarked and reusable in `ie`.
   
   **Fix:** Track every target’s consumers. Excuse a target only when all consumers are closed fleets; region/pool consumers must always require inventory. Add shared-bucket witnesses.
   
   **Fault family:** Fleet closure must not waive inventory for an open placement target.

2. **P1 — An old completion can activate a newly opened window.** Spec §3a; Task 6.
   
   [`complete`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:406>) checks drain and listings before its final transition. That transition checks only `cur.Mode == activating` ([line 514](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:514>)); it does not verify that this is the same window. `hostsTransition` uses the latest cached ETag, so CAS does not reject this sequence.
   
   **Failure:** Pause completion after its checks, cancel, admit a lifetime allocation, then begin again. Resuming the old completion activates the new window despite its pending allocation and cleared listings. The allocation can subsequently publish over earlier data.
   
   **Fix:** Bind completion and imported listings to a persistent window identity, and reject stale operations atomically. Serialize conflicting window operations or enforce equivalent generation checks. Add a barrier-based cancel/rebegin witness.
   
   **Fault family:** Activation must use the drain and inventory of one uninterrupted maintenance window.

3. **P1 — The mapper breaks an existing guard test.** Task 6.
   
   The new literal at [hostsused_map.go:100](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/provision/hostsused_map.go:100>) matches the prohibition in [`TestRawInstancesDirectoryIsNamedOnlyHere`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/layout/rawdir_test.go:49>). Reproducing that test’s file selection and regular expression read-only identifies this exact line.
   
   **Failure:** The layout test fails when CI runs it. This is separate from the pending root-read census decisions.
   
   **Fix:** Provide an appropriate layout-owned parsing interface, or narrowly amend the guard to permit this pure listing parser while preserving its prohibition on filesystem access elsewhere.
   
   **Fault family:** Raw instance-directory ownership and the existing regression gate.

4. **P2 — Malformed flat filenames disappear instead of being reported unmapped.** Review Focus 5; Task 6.
   
   [`flatNameHosts`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/provision/hostsused_map.go:154>) returns nothing for `Shop.example.com.db` or `shop.example.com..db`. Its [caller](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/provision/hostsused_map.go:129>) never adds these entries to `unmapped`.
   
   **Failure:** An otherwise clean import containing these malformed host-shaped files permits completion instead of C9. The normalization witness covers nested/offline paths but omits flat files.
   
   **Fix:** Distinguish malformed host-shaped entries from the agreed platform-file exclusions, report them unmapped, and extend both mapper and completion witnesses.
   
   **Fault family:** Invalid inventory names must fail closed without normalization.

5. **P2 — Pools are inferred from records instead of fixed in the roster.** Spec §3; Task 6.
   
   [`hostsRosterNow`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:73>) adds boxes, regions, buckets and fleets, but no pools. [`complete`](</home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:510>) instead takes examined pools from current instance bodies.
   
   **Failure:** A configured pool with no current instance record is omitted despite successful box inventory. Pool membership changes also escape the roster comparison, while a record alone can introduce an “examined” pool.
   
   **Fix:** Capture configured pool membership and its serving targets at `begin`, compare that membership at completion, and derive examined pools from successfully inventoried roster entries.
   
   **Fault family:** Examined placement targets must come from the frozen inventory roster.

No files changed; `GOCACHE` remained unset. The targeted Go test could not start because the read-only sandbox blocked work-directory creation. No full suites ran.

**NOT READY**