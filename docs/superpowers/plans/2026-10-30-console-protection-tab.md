# Console Protection Tab Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A per-app Protection tab and an operator page that say plainly how much bad traffic edge protection caught.

**Architecture:** The edge counts protection checks and matches per host and owner, and flushes them with the usage counters it already writes every 5 minutes (`usage/edge/<box>/days/<date>.json`): hourly counts and a daily group tally in one record per host-owner-day, plus the box's protection mode per hour. The console reads those day objects (root and fleet boxes) through the settled-day cache, sums them per app over whole UTC days, and renders a tab, an operator page and a JSON door.

**Tech Stack:** Go, `html/template`, the console's existing store and cache layers.

**Spec:** `docs/superpowers/specs/2026-10-30-console-protection-tab-design.md` (rev 2, approved by Paul 2026-10-30). Read it first; this plan argues from it.

**Review history:** plan rev 1 Astra R1 NOT READY (4 P1, 2 P2: tier key conversion, owner-change reconciliation, counting-start tied to the window, group-cap off by one, size gate, Logs link population). Rev 2 fixes all six; findings at `docs/superpowers/plans/CODEX-FINDINGS-CONSOLE-PROTECTION-TAB-PLAN-R1.md`. Plan rev 2 Astra R2 NOT READY: coverage ("counting since", partial days) failed a second round, so under stopping rule 2 Paul chose on 2026-10-30 to **cut the coverage claim**; also the far asset path's checks (P1), the logs filter placement (P2) and the logs link's start time (P2), all fixed in rev 3. Findings at `CODEX-FINDINGS-CONSOLE-PROTECTION-TAB-PLAN-R2.md`. Plan rev 3 Astra R3 (the last round) NOT READY: 1 P1 (a foreign fleet's malformed day could fail other accounts' reads: the reader now scopes fleets by owner before any I/O) and 1 P2 (owner-change tests now keep host and app and change only the account, with valid account names), both fixed in rev 4. Findings at `CODEX-FINDINGS-CONSOLE-PROTECTION-TAB-PLAN-R3.md`. The review budget is spent; a fourth round only on Paul's go. Plan's call, refining spec §3.1 to meet its own ownership rule: the hourly protection counters live on the host-owner record beside the group tally, not on `usage.EdgeRow`, so an owner change mid-hour erases nothing and each owner's group total always equals their caught total. Paul's ruling (R2): no coverage claim at all. The page's only evidence is the app's own checked count: zero checked reads "No protection counts yet", never "nothing caught". No "counting since", no partial days, no stored modes.

## Global Constraints

- No new storage writes. Counters ride the existing `usage.UpsertEdgeDay` 5-minute conditional put; a flush with no rows and no guard deltas writes nothing (spec §3.3).
- Every new JSON field on stored objects is additive and `omitempty`; an object written before them parses with them zero (spec §5).
- Burst-mode rules (`edgeguard.ModeBurst`, the `probe/admin` group) are never counted as caught (spec §2).
- The share's denominator is the checked count, never `Requests` (spec §3.1).
- Protection counts are keyed by host, account and app together, hourly counts and daily groups alike; nothing is reset on an owner change, and `usage.EdgeRow` gains no fields (refines spec §3.1, see Review history).
- Group keys are `rule.Tier.String() + "/" + rule.Group` (`reqrec.Tier` is a `uint8`; never `string(rule.Tier)`).
- Windows are whole UTC days: 7 (default) or 30, including today (spec §3.2).
- No coverage claims (Paul, R2): nothing on the page or in the JSON says a window was fully counted, partly counted or when counting began. "Nothing caught" needs the app's checked count above zero.
- Counts follow records: every place that creates a guard state and may file its Match record also makes exactly one `RecordGuard` call, under the same "this box answered it" condition, whether or not a rule matched and whether or not records are on.
- A fleet box's row counts only when its account is the fleet's owning account (`registry.Fleet.Account`). A fleet box writes what it likes under its own prefix (any bytes, unvalidated); its rows may vouch only for its own account, and an account-scoped read never lists or reads another account's fleet (R3 finding 1).
- Test accounts are valid account names (3-16 lowercase letters, `launchctx/controlname`), e.g. `bab` and `bdk`; an owner-change fixture keeps host and app and changes only the account (R3 finding 2).
- Group tally: at most 32 keys per host-owner-day including `other`, so at most 31 named groups; a new group past that counts under `other`, an existing one keeps counting (spec §3.1).
- Copy: every user-facing string comes from the approved deck `docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md`, verbatim. No em dashes. Never "exactly". No tenant names anywhere.
- Provider-neutral: only `release.Store`.
- Tests: run only the touched packages locally, with `-run` where possible (`go test ./internal/usage/ ./internal/edge/ -run 'Guard|EdgeDay'`). CI runs the full suite. Leave `GOCACHE` at its default.

## Review Focus

1. **A request a tunnel delivered, or one backhauled over a verified hop.** Expected: counted once fleet-wide. Counting sits exactly where `out.guard` is set (Task 2), so it follows the guard's own rule; Task 2's test pins the tunnel case. If the hop test shows the guard runs on both legs, that is a pre-existing double count in request records too: report it on the branch, do not fix it here.
2. **A fleet box writing rows for an account that does not own its fleet.** Expected: those rows are ignored. Task 3's test pins it.
3. **A host that changed owner mid-day.** Expected: the new owner sees only their own counts, and the old owner keeps theirs for the earlier hours and their own group tally. Tasks 1 and 4 pin it.
4. **An app with traffic but no checked count (servers not yet on the release, or protection off).** Expected: "No protection counts yet", never "nothing caught". Task 6 pins it.
5. **An edge day over the cache's body limit or unreadable.** Expected: the read fails visibly (an error on the page), never a short total presented as complete. Task 3 pins it, following `rateLimitCounts`'s rule.

---

### Task 1: Stored shape: protection counters on the edge day

**Files:**
- Modify: `internal/usage/edge.go`
- Test: `internal/usage/edge_test.go`
- Modify (callers of the changed signature): `internal/host/usage_loop.go`, any test calling `UpsertEdgeDay` or `AddDeltas` (`grep -rn 'UpsertEdgeDay\|AddDeltas' internal`)

**Interfaces:**
- Produces:
  - `type GuardHour struct { Checked, Watch, Block int64 }`, JSON `checked`, `watch`, `block`, each `omitempty`.
  - `type GuardTally struct { Host, Account, App string; Hours map[string]GuardHour; Groups map[string]int64 }`, JSON `host`, `account`, `app`, `hours`, `groups`. One per host-owner-day.
  - `type GuardDelta struct { Host, Account, App string; Checked, Watch, Block int64; Groups map[string]int64 }`: what the meter accumulates between flushes for one host-owner.
  - `func GuardKey(host, account, app string) string` returning `host + "|" + account + "|" + app`.
  - `const GuardGroupCap = 32`, `const GuardGroupOther = "other"`.
  - `func AddGroup(groups map[string]int64, group string, n int64)`: adds to an existing key; a new key is admitted only while fewer than `GuardGroupCap-1` named (non-`other`) keys exist, otherwise the count goes to `GuardGroupOther`. Used by the meter and by the day merge.
  - `EdgeDay` fields `Guard map[string]GuardTally \`json:"guard,omitempty"\`` (keyed by `GuardKey`).
  - `type EdgeFlush struct { Rows map[string]EdgeRow; Guard map[string]GuardDelta }` (`Guard` keyed by `GuardKey`).
  - `func (d *EdgeDay) AddFlush(hour string, f EdgeFlush)`: replaces `AddDeltas`. Folds `Rows` exactly as `AddDeltas` did; folds each `GuardDelta` into `Guard[key]`: `Hours[hour]` gains its three counts, its groups merge via `AddGroup`.
  - `func UpsertEdgeDay(ctx context.Context, s release.Store, box string, now time.Time, f EdgeFlush) error`: writes nothing when `len(f.Rows) == 0 && len(f.Guard) == 0`.
  - `EdgeRow` and `SetOwner` are unchanged.

- [ ] **Step 1: Write the failing tests** in `internal/usage/edge_test.go` (host `shop.example.com`, account `bab`, app `shop` unless stated):
  - `TestAddFlushSumsGuardHours`: two flushes into hour `"09"`, each delta `Checked 10, Watch 2, Block 1, Groups {"probe/wordpress":2,"hard/secrets":1}`. Want `Guard[key].Hours["09"] == {20,4,2}` and `Groups {"probe/wordpress":4,"hard/secrets":2}`.
  - `TestGuardOwnerChangeMidHourKeepsBoth` (Review Focus 3): in hour `"09"`, a delta for `bab/shop` with `Watch 3, Groups {"probe/wordpress":3}`, then a row whose `SetOwner` moves the host to `bdk/shop` and a delta for `bdk/shop` with `Watch 2, Groups {"probe/wordpress":2}`. Want exactly the keys `GuardKey("shop.example.com","bab","shop")` and `GuardKey("shop.example.com","bdk","shop")`: `bab` hour `"09"` watch 3 with groups summing to 3, `bdk` watch 2 with groups summing to 2.
  - `TestAddGroupCapsAtOther`: add 40 distinct groups `g00`..`g39` with 1 each, then `g00` again with 1. Want `len == 32`, 31 named keys, `other == 9`, `g00 == 2`, total 41.
  - `TestUpsertEdgeDayEmptyFlushWritesNothing`: `EdgeFlush{}` against a store that fails the test on any `Put`.
  - `TestEdgeDayOldShapeParses`: unmarshal a day JSON with no guard fields. Want nil `Guard`, rows intact.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/usage/ -run 'Guard|AddFlush|AddGroup|EmptyFlush|OldShape'`
Expected: FAIL (undefined types and functions).

- [ ] **Step 3: Implement the Interfaces above in `internal/usage/edge.go`**, and update `internal/host/usage_loop.go` and the tests that call `AddDeltas`/`UpsertEdgeDay` to the new signatures (the drain argument becomes `func() usage.EdgeFlush` in Task 2; in this task wrap the existing map as `usage.EdgeFlush{Rows: drain()}` so the build stays green).

- [ ] **Step 4: Run the tests and see them pass**

Run: `go test ./internal/usage/ ./internal/host/ -run 'Guard|AddFlush|AddGroup|EmptyFlush|OldShape|EdgeDay|UsageFlush'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/usage/ internal/host/usage_loop.go
git commit -m "usage: protection counters, group tally and modes on the edge day"
```

---

### Task 2: Counting at the edge

**Files:**
- Modify: `internal/edge/usagemeter.go`, `internal/edge/edge.go` (the ServeHTTP observer defer, around the `out.guard = e.newGuardState()` site and the `m.Record(...)` call), `internal/edge/assetcatch.go` (`serveAssetFar`'s defer, beside its `observeRecords` call), `internal/host/usage_loop.go`, `internal/host/agent.go:1074`
- Test: `internal/edge/usagemeter_test.go`, `internal/edge/guard_usage_test.go` (new)

**Interfaces:**
- Consumes: Task 1's `EdgeFlush`, `GuardDelta`, `GuardKey`, `AddGroup`.
- Produces:
  - `func (u *UsageMeter) RecordGuard(rt registry.Route, rule *edgeguard.Rule, blocked bool)`: on the delta for `GuardKey(rt.Host, release.RouteAccount(rt), rt.App)`, `Checked++` always; when `rule != nil && rule.Mode != edgeguard.ModeBurst`, `Block++` or `Watch++` and `AddGroup(groups, rule.Tier.String()+"/"+rule.Group, 1)`. It does not touch the host's `EdgeRow`.
  - `func (u *UsageMeter) Drain() usage.EdgeFlush`: rows and guard deltas; resets both.
  - `func (e *Edge) observeGuardCount(rt registry.Route, out *outcome)`: when the meter is set and `out != nil && out.guard != nil`, one `RecordGuard` with the verdict's rule and block flag (nil rule when there is no verdict). Called from both sites below.
  - `func usageLoop(drain func() usage.EdgeFlush, am *analytics.Meter)` and `usageFlush(..., drain func() usage.EdgeFlush, ...)`.

- [ ] **Step 1: Write the failing tests**
  - `internal/edge/usagemeter_test.go`, `TestRecordGuardCounts`: rules taken from the real catalogue (`edgeguard`), not built by hand: a watch on a `probe/wordpress` rule, a block on a `hard/secrets` rule, a check with no rule, and a match on a `probe/admin` (burst) rule. Want the delta `Checked 4, Watch 1, Block 1`, groups exactly `{"probe/wordpress":1,"hard/secrets":1}`.
  - `TestRecordGuardOwnerChangeWithinDrain` (Review Focus 3): one match for route `bab/shop`, then the same host as `bdk/shop`, then a match for it, all before one `Drain`. Want two deltas, each with `Watch 1` and one group count.
  - `internal/edge/guard_usage_test.go`, through a real `Edge` serving the real catalogue (production wiring, as `guard_test.go` builds one), with a `UsageMeter` enabled:
    - `TestGuardUsageCountsAProbe`: `GET /wp-login.php` on a routed host. Want delta `Checked 1, Watch 1`, groups `{"probe/wordpress":1}`.
    - `TestGuardUsagePlainRequestCountsChecked`: `GET /`. Want `Checked 1`, no watch, no groups.
    - `TestGuardUsageBurstRuleNotCaught`: `GET /admin`. Want `Checked 1, Watch 0`, no groups.
    - `TestGuardUsageTunnelDeliveredNotCounted`: the same probe arriving as a tunnel delivery (the context `fromTunnel` reads, as `guard_test.go` sets it). Want no delta.
    - `TestGuardUsageCountsWithRecordsOff`: no request recorder enabled. Want the probe still counted.
    - `TestGuardUsageModeOff`: an Edge with `CARLOS_EDGE_PROTECT=off`. Want no delta.
    - `TestGuardUsageFarAssetBlockCounted` (R2 finding 1): a probe on a declared asset path answered by the far edge's block page (`serveAssetFar`, `CARLOS_EDGE_PROTECT=block`). Want `Checked 1, Block 1` and one group count.
    - `TestGuardUsageFarAssetHitCounted`: a plain request for a cached asset answered from the far edge's store. Want `Checked 1`.
    - `TestGuardUsageFarAssetReachedHomeNotCountedHere`: a request the far edge handed to the home (a fill that reached it). Want no delta on the far edge; the home's own serving counts it.
    - `TestGuardUsageCountsFollowRecords`: for every request in this file's tests that runs with a request recorder, the recorder's Match records (excluding burst rules) equal `Watch + Block`, request for request.
    - Review Focus 1: `TestGuardUsageHopCountsOnce`: a probe backhauled over a verified hop (the setup `homemap` tests use). Want the two edges' `Checked` sum to 1. If it is 2, mark the test `t.Skip` with a comment naming the pre-existing double count and record it on the branch (amadan discussion); do not change the guard's rule.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/edge/ -run 'RecordGuard|GuardUsage'`
Expected: FAIL (undefined `RecordGuard`).

- [ ] **Step 3: Implement.** In ServeHTTP's observer defer, call `e.observeGuardCount(up.route, out)` beside `observeRecords` (not under `!out.unbilled`). In `serveAssetFar`'s defer, call it when `out != nil && out.guard != nil && (billed || !reached.Load())`, the same condition that decides its records minus the verdict check. One call per guard state, so a request cannot be counted twice on one box. Update `usageLoop`/`usageFlush`/`agent.go` to the `EdgeFlush` drain.

- [ ] **Step 4: Run the tests and see them pass**

Run: `go test ./internal/edge/ ./internal/host/ -run 'RecordGuard|GuardUsage|UsageMeter|UsageFlush|Guard'`
Expected: PASS (or the hop test skipped with its note).

- [ ] **Step 5: Commit**

```bash
git add internal/edge/ internal/host/
git commit -m "edge: count protection checks and matches into the usage meter"
```

---

### Task 3: One edge-day reader for root and fleet boxes

**Files:**
- Create: `internal/console/edgedays.go`
- Modify: `internal/console/usagedays.go` (`usageDayDate`), `internal/console/apiinstances_ratelimit.go` (`rateLimitCounts`)
- Test: `internal/console/edgedays_test.go`, `internal/console/usagedays_test.go`

**Interfaces:**
- Consumes: Task 1's `usage.EdgeDay`.
- Produces:
  - `type edgeDaySource struct { Day usage.EdgeDay; Fleet string; FleetAccount string }` (`Fleet == ""` for a root box).
  - `func (s *Server) readEdgeDays(ctx context.Context, st release.Store, dates []string, acct string) ([]edgeDaySource, []string, error)`: lists root boxes (`usage.EdgeBoxesPrefix`) and the boxes under `fleets/<name>/usage/edge/` for the fleets from the registry (`ListFleets`, as `fleetMeterBoxes` opens it), then reads each box's day for each date through `st`. A missing object is skipped.
    - `acct != ""` (an account's view): only fleets whose `Account` is `acct` are listed or read; every other fleet is dropped before any store call. Any read or parse error on a root box or on one of the account's own fleets fails the call.
    - `acct == ""` (the operator view): every fleet is read. A root box's error fails the call. A fleet's unreadable day does not: that fleet's sources are left out and its name is returned in the second result, so the page can say which fleets it could not read.
  - `func rowCounts(src edgeDaySource, row usage.EdgeRow, acct, app string) bool`: true when the row is the app's (account defaulting to `release.OpsAccount` when empty, as `rateLimitCounts` does) and, for a fleet source, the row's account equals `FleetAccount`.
  - `func tallyCounts(src edgeDaySource, t usage.GuardTally, acct, app string) bool`: the same rule for a guard tally.
  - `usageDayDate` recognises `fleets/<fleet>/usage/edge/<box>/days/<date>.json`.
  - `rateLimitCounts` reads through `readEdgeDays` with the instance's account, and `rowCounts`; its results for root boxes are unchanged.

- [ ] **Step 1: Write the failing tests** in `internal/console/edgedays_test.go` against a memory store and a registry with fleet `f1` owned by `bab`:
  - `TestReadEdgeDaysRootAndFleet`: one root box and one `f1` box each with a day for `2026-11-02`. Want two sources, the fleet one with `Fleet "f1"`, `FleetAccount "bab"`.
  - `TestRowCountsRefusesForeignFleetRow` (Review Focus 2): a row and a guard tally in `f1`'s day claiming `bdk/shop`. Want `rowCounts(...) == false` and `tallyCounts(...) == false` for `bdk/shop`; the same claiming `bab/shop` gives true.
  - `TestReadEdgeDaysParseErrorFails` (Review Focus 5): a root day holding `{not json`. Want an error, not a short result; the same for a malformed day in the reading account's own fleet.
  - `TestReadEdgeDaysNeverTouchesForeignFleet` (R3 finding 1): fleet `f2` owned by `bdk` holds a malformed day. A read for `bab` succeeds, and a store wrapper records that no key under `fleets/f2/` was listed or read.
  - `TestReadEdgeDaysOperatorSkipsBadFleet`: the same store, `acct ""`. Want success with `f1`'s sources and `["f2"]` as the unreadable list.
  - `TestRateLimitCountsIgnoresForeignFleet`: the same malformed `f2` day; rate-limit counts for a `bab` instance return 200 with its own counts.
  - `TestRateLimitCountsIncludesFleetBoxes`: a fleet row for `bab`'s host with `RateShed 4`. Want `Shed 4`.
  - In `usagedays_test.go`, `TestUsageDayDateFleetEdgeDay`: `fleets/f1/usage/edge/box-a/days/2026-11-02.json` gives `("2026-11-02", true)`; `fleets/f1/usage/edge/box-a/x/days/2026-11-02.json` gives `false`.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'ReadEdgeDays|RowCounts|RateLimitCounts|UsageDayDate'`
Expected: FAIL.

- [ ] **Step 3: Implement the Interfaces above.**

- [ ] **Step 4: Run the tests and see them pass**

Run: `go test ./internal/console/ -run 'ReadEdgeDays|RowCounts|RateLimit|UsageDay'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/edgedays.go internal/console/edgedays_test.go internal/console/usagedays.go internal/console/usagedays_test.go internal/console/apiinstances_ratelimit.go
git commit -m "console: one edge-day reader for root and fleet boxes; fleet rows vouch only for their own account"
```

---

### Task 4: Summing a window

**Files:**
- Create: `internal/console/protection.go`
- Test: `internal/console/protection_test.go`

**Interfaces:**
- Consumes: Task 3's `edgeDaySource`, `rowCounts`, `tallyCounts`.
- Produces:
  - `type protectionDay struct { Date string; Checked, Watch, Block int64 }` (JSON `date`, `checked`, `watch`, `block`).
  - `type protectionSummary struct { From, To string; Days []protectionDay; Checked, Watch, Block int64; Groups map[string]int64 }` (JSON `from`, `to`, `days`, `checked`, `watch`, `block`, `groups`). `From` and `To` are the window's first and last dates.
  - `func protectionDates(days int, now time.Time) []string`: the last `days` UTC dates including today, oldest first. `days` other than 7 or 30 is read as 7.
  - `func sumProtection(srcs []edgeDaySource, dates []string, acct, app string) protectionSummary`: per-app (`acct`, `app` non-empty) totals.
  - `func sumProtectionAll(srcs []edgeDaySource, dates []string) (protectionSummary, []protectionAppRow)` with `type protectionAppRow struct { Account, App string; Checked, Watch, Block int64 }`, sorted by `Watch+Block` descending, then account, then app. Fleet tallies are included only where `tallyCounts` would accept them for their own account.

  Rules: counts sum `Hours` of the accepted tallies (`tallyCounts`) over the window's dates, per day and in total; `Groups` sums their `Groups`. Nothing else is derived (no coverage, Paul's R2 ruling).

- [ ] **Step 1: Write the failing tests** in `internal/console/protection_test.go`, building `edgeDaySource` values in memory, app `bab/shop` on host `shop.example.com`:
  - `TestProtectionDatesWholeDays`: `protectionDates(7, 2026-11-05T13:00Z)` is `2026-10-30` to `2026-11-05`, 7 entries; `protectionDates(9, …)` gives 7.
  - `TestSumProtectionTotals`: two boxes, hours `"09"` and `"10"` on `2026-11-05`, tally hours checked 100/50, watch 6/2, block 0/1, groups `probe/wordpress: 5`, `hard/secrets: 4`. Want `Checked 150, Watch 8, Block 1`, `Groups {"probe/wordpress":5,"hard/secrets":4}`.
  - `TestSumProtectionNothingCaught`: tallies with checked counts and zero watch and block. Want `Checked > 0, Watch 0, Block 0`.
  - `TestSumProtectionNoTallies`: rows with traffic, no tallies. Want `Checked 0` and every day zero.
  - `TestSumProtectionOwnerChange` (Review Focus 3): host re-owned to `bdk/shop` in hour `"12"`, both owners' tallies present for that hour. Want `bab/shop` to see only its tally (caught equals its group total), `bdk/shop` only its own.
  - `TestSumProtectionAllSortsApps`: three apps with caught 5, 12, 0. Want rows ordered 12, 5, 0 and summary totals the sum.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'Protection'`
Expected: FAIL.

- [ ] **Step 3: Implement the Interfaces above.**

- [ ] **Step 4: Run the tests and see them pass**

Run: `go test ./internal/console/ -run 'Protection'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/protection.go internal/console/protection_test.go
git commit -m "console: sum protection counts over whole UTC days"
```

---

### Task 5: Copy deck and its review

**Files:**
- Create: `docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md`
- Create: `internal/console/approved_protection_copy_test.go`

**Interfaces:**
- Produces: deck rows `PT-C01`.. with approved text; `protectionCopyBuilt map[string]bool` (empty in this task; Tasks 6 and 7 add their ids); test `TestProtectionCopyDeckIsApprovedAndApplied`.

The deck follows the analytics on-ramp deck's rules verbatim (`docs/superpowers/plans/2026-10-26-analytics-onramp-copy.md`, header): one table `| id | where | old | new | checked by | status |`, `where` relative to `internal/console/`. The gate copies `approved_analytics_onramp_copy_test.go`'s shape with `| PT-` rows.

Draft rows (status `pending`; placeholders in braces are filled by the template):

| id | where | draft |
| --- | --- | --- |
| PT-C01 | templates/appnav.html (tab) | Protection |
| PT-C02 | templates/app_protection.html (watching headline) | In the last {days} days, {caught} requests to this app looked like attacks. Protection is recording them and letting them through while we check it never stops a real visitor. |
| PT-C03 | templates/app_protection.html (blocking headline) | In the last {days} days, protection blocked {blocked} requests to this app. |
| PT-C04 | templates/app_protection.html (mixed headline) | In the last {days} days, protection blocked {blocked} requests to this app and recorded {watched} more. |
| PT-C05 | templates/app_protection.html (share) | That's {pct} of the {checked} requests protection checked. |
| PT-C06 | templates/app_protection.html (nothing caught) | Nothing in the last {days} days looked like an attack. |
| PT-C10 | templates/app_protection.html (no counts yet) | No protection counts yet for this app. Counting starts once the servers that run it take the release that adds it, and only while protection is on. |
| PT-C11 | templates/app_protection.html (bars heading) | Day by day |
| PT-C12 | templates/app_protection.html (legend) | blocked |
| PT-C13 | templates/app_protection.html (legend) | recorded |
| PT-C14 | templates/app_protection.html (groups heading) | What they were after |
| PT-C15 | templates/app_protection.html (logs link) | See these requests in Logs |
| PT-C16 | templates/app_protection.html (range) | 7 days |
| PT-C17 | templates/app_protection.html (range) | 30 days |
| PT-C18 | protection.go (read error) | Protection counts could not be read just now. Try again in a moment. |
| PT-C19 | templates/app_protection.html (logs note, 30-day view) | Logs keep these requests for 7 days, so older ones are counted here but no longer listed. |
| PT-C37 | templates/app_logs.html (protection filter label) | protection matches |
| PT-C20..C35 | protectiongroups.go (group names) | hard/traversal: Paths that try to climb out of the site's folder · hard/secrets: Secret files such as .env and .git · hard/keys: Private keys and cloud credentials · hard/dumps: Database dumps · hard/source: Editor and backup copies of PHP files · probe/admin: Admin pages · probe/cgi: Old CGI scripts and router pages · probe/devconfig: Docker and CI config files · probe/dumps: Backup and dump files · probe/java: Java server pages and consoles · probe/metadata: Cloud server metadata · probe/phpframework: PHP framework debug pages · probe/phpmyadmin: phpMyAdmin · probe/php: PHP scripts · probe/status: Server status pages · probe/wordpress: WordPress logins and admin pages |
| PT-C36 | protectiongroups.go (other) | Other |
| PT-C40 | templates/fleet_protection.html (title) | Protection |
| PT-C41 | templates/fleet_protection.html (headline) | In the last {days} days, {caught} requests across {apps} apps looked like attacks. |
| PT-C42 | templates/fleet_protection.html (table headings) | Account · App · Caught · Blocked · Share |
| PT-C43 | templates/fleet_protection.html (unreadable fleets) | These fleets' counts could not be read and are left out: {fleets}. |

- [ ] **Step 1: Write the deck** with the rows above, one row per group name (PT-C20 to PT-C35, in the order listed), status `pending`, `checked by` = `gate` for literal strings and the owning test name for strings with placeholders.
- [ ] **Step 2: Write the gate test** (`TestProtectionCopyDeckIsApprovedAndApplied`): fails while any row is `pending`, and for every id in `protectionCopyBuilt` checks the `new` text appears in its file (`gate`) or the named test exists.
- [ ] **Step 3: Run the copy review** with the `copy-review` skill on every `new` cell: launch its server, give Paul the link as a Markdown link, wait for his edits, apply them verbatim, set each row `approved`. Read `result.json` before any server restart.
- [ ] **Step 4: Run the gate**

Run: `go test ./internal/console/ -run 'TestProtectionCopyDeck'`
Expected: PASS (all rows approved, `protectionCopyBuilt` empty).

- [ ] **Step 5: Commit**

```bash
git add docs/superpowers/plans/2026-10-30-console-protection-tab-copy.md internal/console/approved_protection_copy_test.go
git commit -m "console: protection tab copy deck, reviewed by Paul"
```

---

### Task 6: The per-app tab and its JSON door

**Files:**
- Create: `internal/console/protectionview.go`, `internal/console/protectiongroups.go`, `internal/console/templates/app_protection.html`
- Modify: `internal/console/server.go` (routes beside the analytics ones, ~line 1868), `internal/console/templates/appnav.html` (link between Analytics and Activity), `internal/console/templates/app_logs.html`, `internal/console/apilogs.go` and the Logs page handler (a `protection` filter carried through the form and the live follow), `internal/edgeguard/catalogue.go` (rule lookup by id, if none exists), the page struct that carries `AnalyticsWin` (add protection fields)
- Test: `internal/console/protectionview_test.go`, `internal/console/approved_protection_copy_test.go` (add ids)

**Interfaces:**
- Consumes: Tasks 3 and 4 (`readEdgeDays`, `protectionDates`, `sumProtection`), Task 5's approved text.
- Produces:
  - Routes `GET /a/{sqid}/apps/{app}/protection` (`handleAppProtection`, page via `s.appPage(w, r, "protection")`, same access as Analytics) and `GET /a/{sqid}/apps/{app}/protection/data` (`handleAppProtectionData`, JSON `protectionSummary` with `groups` keys unchanged).
  - Query `range=7d|30d`; anything else is `7d` (a page never 400s over its query, as `handleAppAnalytics`).
  - `func protectionGroupName(key string) string` in `protectiongroups.go`, from PT-C20..C36; unknown keys give PT-C36.
  - Reads with `readEdgeDays(ctx, s.usageDayReader(now), dates, acct.Sqid)` under `instanceStoreTimeout`, so only the account's own fleets are touched.
  - Logs filter (plan R1 finding 6): the logs door and page accept `protection=1`, which keeps only records with `Fields["kind"]` `watch` or `block` whose `Fields["rule"]` names a catalogue rule that is not `edgeguard.ModeBurst` (lookup `func edgeguard.RuleByID(id string) (*edgeguard.Rule, bool)` over the embedded catalogue, added if none exists). It is a predicate on `applog.Filter` (new field `Keep func(Record) bool`, consulted by `Filter.Match`), so `ReadWindow` applies it inside `ReadChunks` before the per-box and merged `collectCap` trims and before pagination (R2 finding 3). The page form carries `protection=1` as a hidden input so submitting the form and live following keep it.
  - Logs link: `{Nav}/apps/{app}/logs?stream=edge&protection=1&since=<start>`, where `<start>` is the window's first date at `00:00:00Z` in RFC 3339, or `now-168h` when that is later (logs keep 7 days). The same population the counts cover (R2, R1-6). The Logs page keeps a `since` value it does not list as a selected option already (`app_logs.html`). On the 30-day view, PT-C19 sits beside the link.

- [ ] **Step 1: Write the failing tests** in `internal/console/protectionview_test.go`, through the real server and router (as the analytics page tests do):
  - `TestProtectionTabRendersHeadline`: a seeded root edge day with 8 watched of 150 checked today. Want status 200, PT-C02 with `8` and `7`, PT-C05 with `150`.
  - `TestProtectionTabBlockingHeadline`: block 3, watch 0. Want PT-C03.
  - `TestProtectionTabNoCounts` (Review Focus 4): days with traffic and no guard tallies. Want PT-C10 and never PT-C06.
  - `TestProtectionTabNothingCaught`: tallies with checked counts, zero watch and block. Want PT-C06.
  - `TestProtectionTabReadErrorSaysSo`: an unparseable edge day. Want PT-C18 and no headline.
  - `TestProtectionDataJSON`: the data door returns the summary's `checked`, `watch`, `block`, `days`, `groups`.
  - `TestProtectionTabMembersOnly`: a signed-in user without access to the account gets what Analytics gives them (same status).
  - `TestEveryCatalogueGroupHasAName`: for every rule in `edgeguard`'s embedded catalogue, `protectionGroupName(tier+"/"+group)` is not PT-C36.
  - `TestAppNavHasProtection`: the app nav shows PT-C01 between Analytics and Activity.
  - `TestLogsProtectionFilter`: seeded edge records: a `watch` on a `probe/wordpress` rule, a `block` on a `hard/secrets` rule, a `watch` on a `probe/admin` (burst) rule, and a plain `response` record. `GET …/logs/data?stream=edge&protection=1` returns exactly the first two.
  - `TestLogsProtectionFilterBeforeCap` (R2 finding 3): one protection match followed by `collectCap`+1 ordinary edge records in the window (cap lowered for the test if the reader exposes it, otherwise that many records). Both the data door and the follow endpoint with `protection=1` return the match.
  - `TestProtectionLogsLinkStart`: at `2026-11-05T13:00Z`, the 7-day link's `since` is `2026-10-30T00:00:00Z`; the 30-day link's is `2026-10-29T13:00:00Z`.
  - `TestLogsPageCarriesProtectionFilter`: `GET …/logs?stream=edge&protection=1` renders with the edge stream selected, PT-C37 shown, and `protection=1` in the form and in the data URL the live follow uses.
- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'ProtectionTab|ProtectionData|CatalogueGroup|AppNavHasProtection|LogsProtectionFilter|LogsPageCarriesProtection'`
Expected: FAIL.

- [ ] **Step 3: Implement.** Template in the Analytics tab's look (`app_analytics.html`): headline, share, day bars (blocked and recorded apart), groups table largest first, logs link, range switch. Add PT-C01..C06, PT-C10..C19 and PT-C20..C37 to `protectionCopyBuilt`.
- [ ] **Step 4: Run the tests and the copy gate and see them pass**

Run: `go test ./internal/console/ -run 'Protection|CatalogueGroup|AppNav|LogsPage|TestProtectionCopyDeck'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/
git commit -m "console: per-app Protection tab and its JSON door"
```

---

### Task 7: The operator page

**Files:**
- Create: `internal/console/templates/fleet_protection.html`
- Modify: `internal/console/protectionview.go`, `internal/console/server.go` (route beside `GET /fleet/economics`, ~line 1754), the operator nav template (add a link after Economics)
- Test: `internal/console/protectionview_test.go`, `internal/console/approved_protection_copy_test.go`

**Interfaces:**
- Consumes: `readEdgeDays`, `protectionDates`, `sumProtectionAll`.
- Produces: `GET /fleet/protection` (`handleFleetProtection`, operator access exactly as `handleEconomics` checks it, page via `s.opPage(addr, raw, "protection")`) and `GET /fleet/protection/data` (JSON `{summary, apps, unreadable_fleets}`). Reads with `readEdgeDays(..., "")`; unreadable fleets are named on the page with PT-C43.
  - *Plan's call (spec §4.1 leaves the spot to the builder):* its own page in the operator section, linked from the operator nav beside Economics, rather than a section inside Economics, which is about money.

- [ ] **Step 1: Write the failing tests**
  - `TestFleetProtectionOperatorsOnly`: a non-operator gets what `/fleet/economics` gives them.
  - `TestFleetProtectionListsApps`: three apps seeded, one on a fleet box owned by its account and one fleet row claiming a foreign account. Want PT-C41 with the two legitimate apps' total and the foreign row absent from the table.
  - `TestFleetProtectionData`: the JSON door's `apps` sorted by caught, descending.
  - `TestFleetProtectionNamesUnreadableFleet`: a malformed fleet day. Want 200, the other apps listed, and PT-C43 naming the fleet.
- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'FleetProtection'`
Expected: FAIL.

- [ ] **Step 3: Implement**, adding PT-C40..C43 to `protectionCopyBuilt`.
- [ ] **Step 4: Run the tests and the copy gate and see them pass**

Run: `go test ./internal/console/ -run 'FleetProtection|TestProtectionCopyDeck'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/
git commit -m "console: operator Protection page across every app"
```

---

### Task 8: Branch checks before review

**Files:** whatever the census asks for (`docs/superpowers/notes/census-proposal-console-protection-tab.md` and overlay, if any).

- [ ] **Step 1: Census.** Run `make census-card`. If it reports changes, follow AGENTS.md "The census: the reviewer decides" (`make census-propose NAME=console-protection-tab CLAIMS=<file>`); the whole-branch reviewer decides each class.
- [ ] **Step 2: Cross-compile.** Run `GOOS=darwin go build ./... && GOOS=windows go build ./...`. Expected: both succeed.
- [ ] **Step 3: Touched packages.** Run `go test ./internal/usage/ ./internal/edge/ ./internal/host/ ./internal/console/`. Expected: PASS.
- [ ] **Step 4: Object size** (plan R1 finding 5). Find the largest flagship edge day from yesterday, read-only: `aws s3 ls --profile keymail s3://<deployment bucket>/usage/edge/ --recursive | grep "/days/<yesterday>.json" | sort -k3 -n | tail -3` (the bucket is in the flagship's host env or `carloku-infrastructure`; read nothing else). Build a fixture with that object's host count, every host with 24 hours of rows, a guard tally per host with 24 hours and 16 groups, and 24 mode entries; marshal it as the agent does. Expected: under 768 KiB (75% of `usageDayCacheMaxBody`, 1 MiB). If the real object is already over that before the change, or the fixture is, stop and report on the branch with both sizes instead of continuing. Record before and after sizes in the branch description.
- [ ] **Step 4b: Cache keeps it.** Add `TestUsageDayCacheKeepsGuardDay` to `internal/console/usagedays_test.go`: a settled edge day carrying guard tallies, read twice through `usageDayReader`; the second read does not reach the underlying store.
- [ ] **Step 5: Commit any census files, push, and request the whole-branch review** (Astra, at most three rounds, AGENTS.md stopping rules).

```bash
git add docs/superpowers/notes/ internal/provision/testdata/ 2>/dev/null; git commit -m "census: console protection tab" || true
git push
```
