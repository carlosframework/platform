# Apps List Traffic Sparkline Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Each app row on the account's Apps list is tidy at every width and shows a small graph of its daily page views for the last seven full UTC days, in place of the Analytics link, without the page ever waiting on S3.

**Architecture:** The console keeps each app's seven daily counts in memory. The Apps page looks them up and, when some are missing or out of date, drops the account on a queue without waiting. One background worker reads S3 and fills the memory for the next visit.

**Tech Stack:** Go, server-rendered templates, inline SVG. No new dependency, no table, no JavaScript.

**Spec:** Paul, 2026-12-14: "Yes to sparkline. Make sure it's cached so it doesn't affect load time." This plan is the spec; there is no other document. Revised after Astra's plan review the same day: the first version kept the counts in SQLite, which put cache writes and page reads on the store's one connection. Revised again 2026-12-14, Paul: "Can we try again with keeping these list items tidy and organised ... If we have the sparkline we don't need the Analytics link." Astra designed the row; Task 2 builds that design.

## Global Constraints

- The Apps page makes no analytics request and takes no SQLite query for the line. Its only cost is a map lookup under a short lock and a send on a channel that never blocks.
- No timer. S3 is read only because someone opened the list. Budget: one successful read per app per window, costing one LIST of the app's boxes and at most seven GETs per box, and again after a console restart.
- Seven full UTC days. The window moves at 00:15 UTC, because boxes write a day's last counts up to a few minutes after it ends. Today is never drawn: a part day reads as a fall. A box that writes later than that is missed until the next window; accepted.
- The counts are page views (`analytics.DaySummary.PV`), bots excluded. An app with analytics turned off keeps the line for days already counted, as the Analytics tab keeps its figures.
- A missing or failed read draws the muted dashed line. It never draws zeros and never shows an error on the list. A read that counted no views draws a solid flat line at the bottom.
- Entries are keyed by account ID and the app's `lifetime`. A rename keeps the line. A moved, deleted or recreated app has another key, so nothing needs deleting.
- A console restart empties the memory: the first visit after it has no lines, the next one does. Accepted.
- No new wording. The graph is the link to the app's Analytics page and keeps the approved name "Analytics for {app}".
- No tenant names in code, tests or copy. `internal/console/server.go` is at its size cap: one field, and take a line out elsewhere if the ratchet objects.
- No em dashes in copy. No coloured left borders.

## Review Focus

1. An app with no counts, and an app with no page views: each has its own line, and the row keeps its columns.
2. A refresh that fails for one app of many: the others are kept, that app keeps its last line, and reloading does not retry it in a loop.
3. Many people opening the same account at once: one read per app.
4. The first page of a new window: the old counts are drawn at their own dates, then replaced.
5. A console with no deployment bucket, and a console stopping in the middle of a read.

---

### Task 1: Keep the counts and fill them in the background

**Files:**
- Create: `internal/console/apptraffic.go`
- Modify: `internal/console/applist.go` (`fillAppLists` sets each row's counts and queues the account), `internal/console/server.go` (one field, one `appRow` field), `cmd/console` (start the worker through `workers.Go`, beside the other loops)
- Test: `internal/console/apptraffic_test.go`, and the worker list test in `cmd/console` if there is one

**Interfaces produced:**

```go
// appTraffic is one app's page views on seven consecutive UTC days ending Last.
type appTraffic struct {
	Last  string   // "2006-01-02"
	Views [7]int64 // oldest first
}

// appTrafficWindow is the seven full days to show at now, both ends inclusive.
func appTrafficWindow(now time.Time) (from, to time.Time)

// appTrafficCache holds counts by account ID and app lifetime. The zero value is ready.
type appTrafficCache struct{ /* mutex, entries, queued accounts, channel */ }

// RunAppTraffic fills the cache for queued accounts until ctx ends.
func (s *Server) RunAppTraffic(ctx context.Context)
```

`appRow` gains `Traffic *appTraffic`, nil when there is nothing to draw.

Rules:
- The page queues an account when a deployed or temporary app that has an address has no counts for the current window and was not tried in the last 10 minutes. The queue holds 64 accounts; an account already queued or a full queue is a no-op. With `cfg.Releases` nil, never queue.
- One worker for the whole server, one app at a time. `readAnalyticsRange` already reads ten objects at once. Each app gets 20 seconds.
- The worker checks the window and the 10 minutes again before each app, and reads the app's current name and lifetime from the store then, not from the page. An app that is gone is skipped.
- Every try is recorded, success or not. A failure logs one line and leaves the older counts. A read with no views is kept as seven zeros, so it is not read again in this window.
- Counts whose `Last` is more than seven days before the window's last day are not drawn.
- At most 5,000 entries; past that, the one tried longest ago goes.

- [ ] **Step 1: Failing tests.** Use a deployed route, and a store that counts and can hold `ListDirs`, `Open` and `Get` for `/analytics/` keys:
  - `TestAppsPageNeverWaitsForTraffic`: hold the analytics reads. The page answers 200 with its rows and no line while the worker is proved to be inside a read. Release it; the next page has the line.
  - `TestAppTrafficSumsBoxes`: seven day files on each of two boxes give the sums, oldest first.
  - `TestAppTrafficReadsOncePerWindow`: twenty concurrent pages and ten later ones make one read per app; the first page after the next 00:15 UTC makes one more.
  - `TestAppTrafficFailureWaits`: one app's LIST fails. The other app is kept, the failed app keeps its last counts, a page inside 10 minutes reads nothing, and one after 10 minutes tries again.
  - `TestAppTrafficKey`: a rename keeps the counts; deleting the app and creating one with the same name shows none.
  - `TestAppTrafficWithoutABucket`: a console with no deployment bucket renders a deployed app and queues nothing.
  - `TestAppTrafficStops`: cancel the worker's context during a held read; `RunAppTraffic` returns.
  - `TestAppTrafficWindow`: 00:00, 00:14, 00:15 and 23:59 UTC, and a month boundary; `to` minus `from` is six days.
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestAppsPageNever|TestAppTraffic' -count=1`. Expected: build failure, undefined names.
- [ ] **Step 3:** Implement, and start the worker in `cmd/console`.
- [ ] **Step 4:** Same command passes, and once with `-race`; `go test ./cmd/console -count=1` passes.
- [ ] **Step 5:** Commit `console: keep app traffic in memory, filled after the Apps page`.

Known and accepted: the settled-day cache under `readAnalyticsRange` keys by app name, so an app deleted and recreated under the same name on the same box within six hours can show the old app's counts, as the Analytics tab already does.

### Task 2: The new row, with the graph

**Design:** `row.html` in the plan's workspace. Its `<style id="row-design">` is the CSS and its `.app-row` items are the markup; build those. What follows is only what the design file does not settle.

**Files:**
- Modify: `internal/console/apptraffic.go`, `internal/console/applistcopy.go`, `internal/console/templates/apps.html` (`app_rows`), `internal/console/templates/console_chrome.html` (the Apps list block), `docs/console-mockup-kit/shell.html` (regenerated by `make console-mockup-kit`), `internal/console/demo_claim_footer_test.go` (digests)
- Test: `internal/console/apptraffic_test.go`, `internal/console/applistview_test.go`, `internal/console/console_analytics_r1_test.go`

**Interface:** `func (t appTraffic) Spark() string`: seven polyline points on the 60 by 20 box, x from 2 to 58, y from 18 (none) to 2 (the app's own busiest day), one decimal. Every day zero gives a flat line at y 18.

Rules:
- Every row has `<a class="app-traffic" href="{{Nav}}/apps/{{App}}/analytics" aria-label="Analytics for APP">`. `.Traffic` set draws the polyline; nil draws the dashed path `M2 10H58`. The old `.app-analytics` link, `.app-who`, `.app-facts` and every rule for them go. `appListCopy.Analytics` goes if nothing else uses it.
- Merge the design CSS into the existing Apps list rules: replace the old declarations, do not add the block on top of them, and drop the `#app-lists` prefix where no other rule needs beating. Keep the attention tint, the hover tint, the whole-row link, the focus ring and the star's 44px target. No selector containing `:has(time)` may share an `:is()` list with `.app-region`: it outranks the phone rule that hides the region.
- The title on a cut version stays reachable: `.app-observed code` stays above the row link where `(hover: hover)`.
- The test version count moves from the versions to the state: `<span class="app-test">`, same words as now.
- Cases the design file does not show:
  - an address and an expiry together: one line; the address is cut first and the expiry stays whole, down to 320px;
  - several versions: the existing "mixed" words, on one line, cut with dots;
  - `Elsewhere` region lines: shown under the region above 1040px, hidden from there down;
  - no address: the middle line is empty and the row keeps its height.
- The undeployed chips and `.app-mark` elsewhere on the console do not change.
- From the Task 1 review: `fillAppTraffic` calls `AppLivesIn` once per account, not once per app, as long as an app deleted during the pass is never filled; drop the unused index in `newTrafficFixture`; test `drawable` at exactly 7 and 8 days; a GET of the Apps page with `Releases` nil answers 200 with dashed lines.

- [ ] **Step 1: Failing tests:** `TestAppSpark` (rising, one busy day, all zeros flat at 18, every point inside the box); `TestAppRowShowsItsTraffic` (counts give the polyline, none gives the dashed path, both inside a link named "Analytics for APP" to the analytics page; no `app-analytics` class and no visible "Analytics" text in the row); `TestAppRowPhoneHidesTheSmallFacts` (the 639px block hides mark, region and observed, and no `:is()` list holds both `:has(` and `.app-region`); update the tests that pin the old row.
- [ ] **Step 2:** Run them; they fail.
- [ ] **Step 3:** Implement; `make console-mockup-kit`; retake the demo claim digests.
- [ ] **Step 4:** `go test ./internal/console -run 'TestAppSpark|TestAppRow|TestAppTraffic|TestAppsPage|TestAppList|TestDemoClaimFooter|TestConsoleAnalytics|TestApps' -count=1` passes, and any other test naming a class you removed.
- [ ] **Step 5:** Write `rendered.html` to the workspace: the real Apps page from a test server, with the rows of `row.html` plus one for each case above. The controller takes the screenshots.
- [ ] **Step 6:** Commit `console: tidy app rows, with a traffic graph for the Analytics link`.

### Task 3: Land it

- [ ] `make code-health`, then the two censuses (`go test ./internal/provision -run 'TestPlan9B8|TestPlan14' -count=1`); re-pin as needed, reviewed by Astra and recorded on discussion 280.
- [ ] Astra reviews the whole branch. One fix wave, then one scoped check.
- [ ] CI green on the tip, then ask Paul to say "merge".
