1. **Important — Seasonal crons bypass the minimum interval.** [internal/schedule/mingap.go:30](internal/schedule/mingap.go:30)  
   `*/1 * * 4 *` returns 62 days because its first firing falls outside the fixed January–March window. The console therefore accepts it on free, although it fires every minute throughout April. Leap-day bursts such as `0,5 0 29 2 *` escape too. **Fix:** establish the shortest gap across the expression’s permitted calendar patterns; absence from this window cannot prove compliance. Add seasonal, leap-day, and combined day-of-month/day-of-week cases.

2. **Important — Promotion bypasses the daemon refusal.** [internal/console/apicli.go:846](internal/console/apicli.go:846)  
   Promotion reads an existing manifest but discards its capabilities. A daemon release shipped before plans were enabled can still be promoted on shared boxes. Browser promotion and approved-proposal execution also lack the check. Even where convergence subsequently refuses the daemon, the channel has already changed, violating §5.2’s explicit promotion-time refusal. **Fix:** check the target manifest’s daemon capability against current limits and placement before every member-facing promotion executes.

3. **Important — Creating a sidecar can introduce a new always-on worker.** [internal/console/apisidecars.go:323](internal/console/apisidecars.go:323)  
   An older `hibernate:false` manifest survives enabling plans, as intended. But a member below the worker-count cap can then create a new sidecar on shared boxes: creation checks only the count, and reconciliation applies the manifest’s `false` setting to the new worker. Preserving existing workers does not justify creating additional always-on workers. **Fix:** check the effective manifest hibernation setting during creation, before either record-write path. Preserve the required omitted-field behavior for enable.

4. **Important — App placement does not prove existing sidecars moved to own boxes.** [internal/console/plancaps.go:315](internal/console/plancaps.go:315)  
   With `HostClaim` off, place an app containing hibernating sidecars onto an owned fleet, then enable `hibernate:false`. The new check permits this from stored app placement. However, `placeAppTarget` rewrites instance records, not sidecar records; shared-box reconciliation still selects those sidecars by their original record region and applies the new hibernation setting. This creates new always-on behavior on shared boxes, rather than preserving the explicitly deferred fleet-to-shared leftovers. **Fix:** verify affected sidecar records actually target owned fleets before granting the exception, or complete their relocation first.

5. **Minor — Fleet syntax is treated as ownership evidence.** [internal/console/plancaps.go:360](internal/console/plancaps.go:360)  
   `FleetPlacement` only parses the string. A stored or fallback placement naming a nonexistent fleet or another account’s fleet receives all three exemptions. The new test helper even creates no fleet record. Normal placement APIs validate ownership, which limits ordinary reachability, but this helper does not establish what it claims. **Fix:** resolve the fleet, require `fleet.Account == acct.Sqid`, and propagate lookup failures. Test owned, foreign, missing, and unreadable fleets.

6. **Minor — The census card omits new indirect reads.** [docs/superpowers/notes/census-proposal-plans-3b-never-sleep.md:7](docs/superpowers/notes/census-proposal-plans-3b-never-sleep.md:7), at the reviewed commit.  
   The unchanged direct read-site count is consistent with the scanner, but “No new read” does not describe the added execution path: shipping now reads account-plan and app-placement state and can open/list the registry. **Fix:** distinguish unchanged direct census sites from these newly reachable reads so the approval describes the actual change.

**Declined to judge**

- Approved copy, section 3 decisions, operator-only paths, and the explicitly deferred fleet-to-shared leftovers.
- Test success and census approval provenance. Targeted Go tests could not start because the sandbox refused the temporary build directory. Static inspection supports plans-off behavior, identical daemon re-ship refusal, and preservation of omitted hibernation settings; `git diff --check` passed.
- The checkout advanced externally to `9f19e13` during review, adding only census approval notes. Findings remain scoped to `4d2b80284b80165b8dc7a253495303cd7c5ad12f`.

**Verdict:** Changes required: four Important findings remain. I made no repository changes.