# Console Analytics, release 1 (C1.1 to C1.6) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Analytics is one click from the Apps list, second in the app's
sections, higher on Overview, never shows zeros under a read error, labels
its chart, explains drill-down and bot share, and gets three small
accessibility fixes.

**Architecture:** Template and copy changes in `internal/console`, plus
three small Go changes: the Analytics handler passes the live part a nil
window when the read fails (the documented "read failed" value), the
analytics window gains a bot-share sentence, and app pages build their
document title from the tab label, the app and the account. No new edge
data, no new store reads, no new routes.

**Tech Stack:** Go, `html/template`, the console's shared CSS
(`internal/console/templates/console_chrome.html`).

**Spec:** `docs/superpowers/plans/2026-12-12-dashboard-ux-roadmap.md`,
table "C1, release 1". Evidence:
`docs/superpowers/reviews/ASTRA-FINDINGS-console-ux-analytics.md`
(C §1.4, §1.5, §1.7, §2, §3.7, §4.2, §4.5). Copy deck (draft):
`docs/superpowers/plans/2026-12-12-console-analytics-r1-copy.json`.

## Global Constraints

- Release 1 collects no new data at the edge and adds no analytics reads to
  the Apps list. The C1.1 link is a plain link; no traffic numbers on the
  list.
- No string from the deck is written into Go or a template before Task 1
  approves it. Every deck string quoted in this plan is the **draft**; use
  the approved text from the deck wherever the plan quotes one. Tests
  reference copy through its Go field or constant where one exists, so an
  edit to the text does not change test code.
- Copy: plain English, no em or en dashes, no tenant or customer names
  anywhere (code, tests, fixtures, copy). Tests use account `shop`
  (owner `you@example.com`), apps `web` and `preview`, hosts
  `*.example.com`, referrer `news.example.org`.
- Styling goes in `console_chrome.html` only (styleguide house rules): no
  page-local `<style>`, no coloured left-border accents, built from
  existing components. Everything works with scripts off.
- Tests go through the console's HTTP fixture (`newConsoleFixture`,
  `signInAs`, `get`, `postForm`), with unit tests only for pure helpers.
- Targeted runs only while iterating:
  `go test ./internal/console/ -run 'TestX' -count=1`. Leave `GOCACHE`
  unset. The full `internal/console` package runs once, in Task 8.
- No Go function past 300 lines and no Go file past 3,000 lines grows
  (`make code-health`); `server.go` edits are net zero lines.
- Commit subjects under 80 characters, body after a blank line.
- No task touches a security gate, root, a cache, storage or billing, so
  no per-task Astra review (AGENTS.md stopping rule 3): one whole-branch
  review before the squash merge on amadan.

## Review Focus

1. A failed read on a past day (`?date=`) or on the pages view
   (`?show=pages`) must also show the error alone, not just the default
   range (Task 2, `TestAnalyticsTabFailedReadShowsErrorAlone` loops over
   four queries).
2. The Apps list must not start reading analytics because a link to it
   appeared: an account with many apps would pay a read per app (Task 5,
   `TestAppRowsLinkToAnalytics` asserts no store call under
   `/analytics/` while rendering the list).
3. The Analytics link on a starred app that was never deployed must open a
   working page (the off state with the way to turn it on), not a 404
   (Task 5, `TestAppRowsLinkToAnalytics` follows the link).
4. Bot share at the extremes: 1 bot in 1,000 requests must not read 0%,
   and 1 page view in 1,000 must not read 100% (Task 6, `TestBotShare`).
5. A day opened from a 30-day pages view stays in the pages view, and so
   do that day's Previous day and Next day links (Task 6,
   `TestChartDrillDownKeepsPagesView`).

---

### Task 1: UX pass, then copy review of the deck

No code. AGENTS.md puts the UX pass before the copy review, so the copy is
reviewed in the layout it ships in.

**Files:**
- Modify: `docs/superpowers/plans/2026-12-12-console-analytics-r1-copy.json`
- Scratch (never committed): `$TMPDIR/console-analytics-r1/`,
  `~/amadan.net/carlos/copy-console-analytics-r1/copy-review/`

- [ ] **Step 1: Mock the four changed screens in the kit**

  Per `docs/console-mockup-kit/README.md`: copy `shell.html` into
  `$TMPDIR/console-analytics-r1/` and draw, with the deck's draft text:
  (a) an Apps list with a starred row, a deployed row and a temporary row,
  each ending in the Analytics link; (b) Overview with the traffic card
  directly under the status block and above the release flow and tiles;
  (c) the Analytics tab with the visible chart heading, the day hint and
  the bot share sentence in the quality note; (d) the Analytics tab's
  error state (period links, the banner, nothing else). Screenshot each at
  390 px and 1280 px, light and dark. Fix what crowds or wraps badly at
  390 px (the Analytics link on a phone row is the likely one). If the
  pass moves an element from where Tasks 4 to 6 put it, write the change
  into those tasks before building.

- [ ] **Step 2: Run the copy review**

  Invoke the `copy-review` skill. Build its `strings.json` from the deck's
  entries (`id`, `section`, `label`, `text`, `context`, `notes` carry over
  as they are) in `~/amadan.net/carlos/copy-console-analytics-r1/copy-review/`,
  not the repo's tracked `copy-review/strings.json`. Use the Step 1
  screenshots as the preview. `copy-review submit` cannot reach the review
  app from inside the sandbox here: tell Paul, then run it unsandboxed.
  Give him the review URL as a Markdown link with the full URL as text and
  target.

- [ ] **Step 3: Record Paul's text verbatim**

  In the deck: each `text` becomes Paul's text exactly; fill `approved_by`
  (`"Paul"`), `approved_on` (the date) and `source` (`"copy review <id>
  (generation N)"`, plus `", approved unedited"` if so); delete `status`.
  If an approved text drops or renames a placeholder (`{app}`, `{share}`,
  `{section}`, `{account}`), note it beside the task that fills it. Delete
  both scratch directories.

- [ ] **Step 4: Commit**

  ```bash
  git add docs/superpowers/plans/2026-12-12-console-analytics-r1-copy.json
  git commit -m "docs: approved copy for console analytics release 1"
  ```

### Task 2: A failed analytics read shows the error alone (C1.4)

Today `readAnalyticsFor` sets `out.On` from the setting
(`analyticsview.go:469`) before the day-file read, which can still fail
(`:495-497`); the handler sets `AnalyticsErr` but still builds the live
part from that window (`:594-605`), and `app_analytics.html:31` renders
the figures whenever `.Win.On` is true, so zeros, "No page views in this
period." and a live refresher appear under the error banner.

**Files:**
- Modify: `internal/console/analyticsview.go` (`handleAppAnalytics`, a new const)
- Create: `internal/console/console_analytics_r1_test.go`

**Interfaces:**
- Produces (test file, used by Tasks 4 to 7):
  - `type shopFixture struct{ fx *consoleFixture; c *http.Client; csrf, sqid string }`
  - `func newShopFixture(t *testing.T) *shopFixture`: `newConsoleFixture`,
    then `fx.st.CreateAccount(4242, accountSqid(4242), "shop", "you@example.com", now)`,
    `fx.st.CreateAppIn(4242, "web", "you@example.com", now)`,
    `fx.st.CreateTemporaryAppIn(4242, "preview", "you@example.com", now, now.Add(24*time.Hour))`,
    and `c, csrf := signInAs(t, fx, "you@example.com", "code-shop-r1")`.
  - `func (s *shopFixture) u(p string) string` = `s.fx.ts.URL + "/a/" + s.sqid + p`
  - `func (s *shopFixture) analyticsOn(t *testing.T, app string)`:
    `telemetry.Update` on `telemetry.AppKey(s.sqid, app)` setting
    `Analytics.Count = telemetry.CountEdge`.
  - `func seedAppAnalytics(t *testing.T, fx *consoleFixture, sqid, app string, when time.Time)`:
    `seedAnalytics`'s observations (5 HTML page views of `/pricing` from
    five addresses with referrer `news.example.org`, 1 `Googlebot/2.1`
    hit) for `sqid`/`app`, host `app + ".example.com"`; no `Track` call.
  - `type analyticsFailStore struct{ release.Store; touched *atomic.Int32 }`:
    `ListDirs`, `Get` and `Open` on a key or prefix containing
    `/analytics/` add one to `touched` and return
    `errors.New("test: analytics read refused")`; everything else passes
    through.
- Produces (code): `const analyticsReadErr = "Analytics couldn't be read just now. Try again in a moment."` (deck `analytics.error`).

- [ ] **Step 1: Write the failing test**

  ```go
  // TestAnalyticsTabFailedReadShowsErrorAlone: the setting resolves (counting
  // on), the day-file listing fails. The page shows the period links and the
  // error, and nothing that reads as a count.
  func TestAnalyticsTabFailedReadShowsErrorAlone(t *testing.T) {
  	s := newShopFixture(t)
  	s.analyticsOn(t, "web")
  	seedAppAnalytics(t, s.fx, s.sqid, "web", seedTime())
  	var touched atomic.Int32
  	s.fx.srv.cfg.Releases = analyticsFailStore{Store: s.fx.srv.cfg.Releases, touched: &touched}
  	yesterday := seedTime().AddDate(0, 0, -1).Format("2006-01-02")
  	for _, q := range []string{"", "?range=7d", "?date=" + yesterday, "?range=30d&show=pages"} {
  		status, _, body := get(t, s.c, s.u("/apps/web/analytics"+q))
  		// want: status 200; body contains analyticsReadErr and
  		// `<nav class="an-range" aria-label="Period">`
  		// want absent: `class="an-figures"`, "<dt>Page views</dt>",
  		// `class="an-chart`, "No page views", `class="an-live"`,
  		// "Top pages", "All pages", "Turn on analytics",
  		// "Analytics is off for this app."
  	}
  	// want: touched.Load() > 0 (the failure really came from the read)
  }
  ```

- [ ] **Step 2: Run it to make sure it fails**

  Run: `go test ./internal/console/ -run 'TestAnalyticsTabFailedReadShowsErrorAlone' -count=1`
  Expected: FAIL: the body contains `class="an-figures"` and "No page
  views" (and the old error text).

- [ ] **Step 3: Implement**

  In `handleAppAnalytics`, on a read error set
  `p.AnalyticsErr = analyticsReadErr` and build the live part with a nil
  window: `newAnalyticsLive(nil, false, p.AppName, p.Nav, q, now)`. `nil`
  is `analyticsLive.Win`'s documented "the read failed" value; the
  template's existing `{{if and .Win ...}}` then takes the
  `analyticsnav`-only branch, with no `data-live` element, so nothing
  refreshes figures into the page. Keep `win.Setting = resolveDefaults(...)`
  and `p.AnalyticsWin = win` as they are. No template change.

- [ ] **Step 4: Run the test, and the tab's neighbours**

  Run: `go test ./internal/console/ -run 'TestAnalyticsTabFailedReadShowsErrorAlone|TestAnalyticsTabDayView|TestAnalyticsLiveDoor|TestAnalyticsTabOffState' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/analyticsview.go internal/console/console_analytics_r1_test.go
  git commit -m "console: a failed analytics read shows the error alone"
  ```

### Task 3: Analytics second in the app's sections (C1.2)

`AppLinks` (`mobilenav.go:81-92`) builds the desktop tabs and the phone's
app index alike, so one reorder changes both. The linked-app set
(`mobilenav.go:71-75`: Overview, Analytics, Protection) is unchanged.

**Files:**
- Modify: `internal/console/mobilenav.go:81-92`
- Test: `internal/console/mobilenav_test.go` (`TestAppIndex`), `internal/console/appnav_test.go` (`TestAppTabBarIsOneLevel`)

**Interfaces:** none new.

- [ ] **Step 1: Change the two tests' expected order**

  New order everywhere: Overview, Analytics, Running, Releases, Logs,
  Errors, Availability, Protection, Activity, Settings.
  `TestAppTabBarIsOneLevel`'s `want` becomes
  `[]string{"Overview", "Analytics", "Running", "Releases", "Logs", "Errors", "Availability", "Protection", "Activity", "Settings"}`;
  `TestAppIndex`'s `want` rows move `{"analytics", base + "/analytics", "Analytics"}`
  to second place (Settings still `base + "/settings/index"`).

- [ ] **Step 2: Run them to make sure they fail**

  Run: `go test ./internal/console/ -run 'TestAppIndex$|TestAppTabBarIsOneLevel' -count=1`
  Expected: FAIL with the old order in the "got" lists.

- [ ] **Step 3: Move the `analytics` entry to second place in `AppLinks`'s standard list**

- [ ] **Step 4: Run them to make sure they pass**

  Run: `go test ./internal/console/ -run 'TestAppIndex$|TestAppTabBarIsOneLevel|TestMobile|TestLinked' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/mobilenav.go internal/console/mobilenav_test.go internal/console/appnav_test.go
  git commit -m "console: Analytics second in the app's tabs and phone index"
  ```

### Task 4: Traffic card directly under the status summary (C1.3)

**Files:**
- Modify: `internal/console/templates/app_overview.html` (move `{{template "overviewtraffic" .}}` from line 88 to between the status section's `{{end}}` at line 39 and `{{template "flow" .}}` at line 40)
- Test: `internal/console/console_analytics_r1_test.go`

**Interfaces:**
- Consumes: `newShopFixture` (Task 2).

- [ ] **Step 1: Write the failing test**

  ```go
  func TestOverviewTrafficSitsUnderStatus(t *testing.T) {
  	s := newShopFixture(t)
  	status, _, body := get(t, s.c, s.u("/apps/web"))
  	st := strings.Index(body, `aria-label="App status"`)
  	tr := strings.Index(body, `id="an-overview-head"`)
  	vs := strings.Index(body, `aria-label="Vital statistics"`)
  	// want: status 200; 0 <= st < tr < vs
  	// want: the release flow section (`class="flow"`), when present, after tr
  	// want: exactly one `id="an-overview-head"`
  }
  ```

- [ ] **Step 2: Run it to make sure it fails**

  Run: `go test ./internal/console/ -run 'TestOverviewTrafficSitsUnderStatus' -count=1`
  Expected: FAIL: the traffic card comes after "Vital statistics".

- [ ] **Step 3: Move the include as above.** The linked-app branch (line 18) is unchanged.

- [ ] **Step 4: Run it and the card's existing tests**

  Run: `go test ./internal/console/ -run 'TestOverview|TestLinkedAppOverview' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/templates/app_overview.html internal/console/console_analytics_r1_test.go
  git commit -m "console: Overview shows traffic right under the app's status"
  ```

### Task 5: Analytics link on app rows; star buttons name their app (C1.1, C1.6)

Every row the `app_rows` template draws (Starred, Deployed and Temporary
lists, `apps.html:101-115`) gets the link; the compact Not deployed list
does not. The row's name link stretches over the whole row
(`.app-name::after`, `apps.html:62`), so the new link needs its own
stacking, like the star and the host link. That CSS lives in a page-local
`<style>` today (`apps.html:35-97`), so this task moves that block into
`console_chrome.html` first, unchanged, then edits it there.

**Files:**
- Modify: `internal/console/applistcopy.go` (fields, methods)
- Modify: `internal/console/templates/apps.html` (`app_rows`; delete lines 35-97)
- Modify: `internal/console/templates/console_chrome.html` (the moved block, after the `.tabs` / `header nav` rules near line 839, under a comment naming apps.html)
- Test: `internal/console/applistview_test.go`, `internal/console/console_analytics_r1_test.go`

**Interfaces:**
- Consumes: `newShopFixture`, `analyticsFailStore` (Task 2).
- Produces on `appListCopy`: fields `Analytics`, `AnalyticsLabel` (deck
  `applist.analytics`, `applist.analytics.label`); `Star` and `Unstar`
  take the deck's `applist.star` / `applist.unstar` texts (with `{app}`);
  methods `func (c appListCopy) AnalyticsFor(app string) string`,
  `StarFor(app string) string`, `UnstarFor(app string) string`, each the
  field with `{app}` replaced.
- Row markup, appended as the last child of `.app-row`, after `.app-facts` and the star:
  `<a class="app-analytics" href="{{$p.Nav}}/apps/{{.App}}/analytics" aria-label="{{$p.AppListCopy.AnalyticsFor .App}}">{{$p.AppListCopy.Analytics}}</a>`.
  The star button's `aria-label` becomes
  `{{if .Starred}}{{$p.AppListCopy.UnstarFor .App}}{{else}}{{$p.AppListCopy.StarFor .App}}{{end}}`.
- CSS (in the moved block). Desktop: `.app-row` gains a fourth column for
  the link; `.app-facts` keeps its three;
  `.app-row > .app-analytics { position: relative; z-index: 2; white-space: nowrap; }`.
  Phone (Paul, 2026-12-13, from a screenshot): the star sits top-right
  beside the name, Analytics bottom-right on the versions line, the facts
  on two even lines under the name. These rules replace what the moved
  `@media (max-width: 800px)` block says for the same selectors:

  ```css
  /* Phone balance (Paul, 2026-12-13): star top-right beside the name, Analytics
     bottom-right on the versions line; facts on two even lines under the name. */
  @media (max-width: 800px) {
    .app-row { align-items: start; row-gap: .15rem; padding: .75rem .25rem .75rem 1rem; }
    .app-row .app-star { align-self: start; margin-top: -.35rem; }
    .app-row > .app-analytics { position: absolute; right: .25rem; bottom: .55rem; display: inline-flex; align-items: center; min-height: 32px; padding: 0 .75rem; font-size: .85rem; }
    .app-row .app-facts { grid-column: 1 / -1; }
    .app-who { align-items: center; }
    .app-facts { display: grid; grid-template-columns: auto minmax(0, 1fr); align-items: center; gap: .2rem .75rem; padding: .2rem 0 0 3.5rem; font-size: .85rem; line-height: 1.5; }
    .app-facts .app-health, .app-facts .app-region { display: flex; align-items: center; min-height: 1.5rem; }
    .app-facts .app-health .chip, .app-facts .app-region { font-size: .85rem; line-height: 1.5; }
    .app-facts .app-region { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .app-facts .app-observed { grid-column: 1 / -1; flex-wrap: wrap; gap: .3rem .4rem; min-width: 0; padding-right: 5.5rem; }
    .app-facts .app-observed code { white-space: nowrap; }
    .app-facts .app-observed code { font-size: .75rem; padding: .1rem .35rem; }
    .app-facts .chip-canary { font: 500 .75rem/1.4 var(--sans); padding: .05rem .5rem; white-space: nowrap; }
  }
  ```

- [ ] **Step 1: Write the failing tests**

  In `TestAppListGroupsRenderExpiryAndOwnerControls` (template level,
  six rows): add `strings.Count(body, `class="app-analytics"`) == 5`,
  `body` contains `href="/a/example/apps/broken/analytics" aria-label="`+c.AnalyticsFor("broken")+`"`,
  and no `/apps/draft/analytics"` (the Not deployed list); add
  `aria-label="`+c.UnstarFor("tmp-favourite")+`"` and
  `aria-label="`+c.StarFor("permanent")+`"`.

  ```go
  // TestAppRowsLinkToAnalytics: through the fixture. The list renders the
  // links without touching analytics, and the link opens a working page.
  func TestAppRowsLinkToAnalytics(t *testing.T) {
  	s := newShopFixture(t)
  	// star web (never deployed) so it sits in Starred
  	postForm(t, s.c, s.u("/apps/web/star"), url.Values{"csrf": {s.csrf}, "starred": {"true"}})
  	var touched atomic.Int32
  	real := s.fx.srv.cfg.Releases
  	s.fx.srv.cfg.Releases = analyticsFailStore{Store: real, touched: &touched}
  	status, _, home := get(t, s.c, s.u("/"))
  	// want: 200; touched.Load() == 0
  	c := approvedAppListCopy
  	// want in home, for web and preview:
  	//   `/apps/web/analytics" aria-label="`+c.AnalyticsFor("web")+`">`+c.Analytics+`</a>`
  	//   `/apps/preview/analytics" aria-label="`+c.AnalyticsFor("preview")+`">`
  	//   `aria-label="`+c.UnstarFor("web")+`"`, `aria-label="`+c.StarFor("preview")+`"`
  	s.fx.srv.cfg.Releases = real
  	// follow web's link: extract href with
  	// regexp `href="([^"]+/apps/web/analytics)"` and GET s.fx.ts.URL+href
  	// want: 200, body contains "Analytics is off for this app." and "Turn on analytics"
  }

  // TestAppListStylesAreShared: the list's CSS is in the shared sheet.
  func TestAppListStylesAreShared(t *testing.T) {
  	// templates/apps.html (os.ReadFile) contains no "<style"
  	// on the account home: cssBlock(t, body, ".app-row > .app-analytics") contains "z-index: 2"
  	// the phone block places the link: body contains "position: absolute; right: .25rem; bottom: .55rem"
  }
  ```

- [ ] **Step 2: Run them to make sure they fail**

  Run: `go test ./internal/console/ -run 'TestAppListGroupsRenderExpiryAndOwnerControls|TestAppRowsLinkToAnalytics|TestAppListStylesAreShared' -count=1`
  Expected: FAIL (no `app-analytics` link; `apps.html` still has a `<style>`).

- [ ] **Step 3: Move the CSS, then implement the copy fields, methods, markup and the three CSS rules above**

  Move `apps.html:35-97` verbatim first (indent to the sheet's two
  spaces), then make the edits, so the diff shows the move apart from the
  change.

- [ ] **Step 4: Run the tests and the list's other tests**

  Run: `go test ./internal/console/ -run 'TestAppList|TestAppRowsLinkToAnalytics|TestAppStar|TestAccountHome|TestConsoleStyleguideClassesExist|TestAppExpiry' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/applistcopy.go internal/console/templates/apps.html internal/console/templates/console_chrome.html internal/console/applistview_test.go internal/console/console_analytics_r1_test.go
  git commit -m "console: Analytics link on app rows; stars name their app"
  ```

### Task 6: Chart heading, day hint, bot share; drill-down keeps the pages view (C1.5, C1.6)

The chart's caption is visually hidden today (`app_analytics.html:181`).
`linkChartDays` (`analyticslive.go:122-137`) builds `?date=` and
`?range=today` links without `show=pages`, while the period and day links
(`app_analytics.html:41-47`) already keep it. The `trafficchart` template
is shared by the tab and the Overview card, so both get the heading and
hint.

**Files:**
- Modify: `internal/console/analyticsdisplay.go` (`trafficChart.Opens`, `botShare`, const `botShareText`)
- Modify: `internal/console/analyticsview.go` (`analyticsWindow.BotShare`, set in `readAnalyticsFor`)
- Modify: `internal/console/analyticslive.go` (`linkChartDays`, its call in `newAnalyticsLive`)
- Modify: `internal/console/templates/app_analytics.html` (`trafficchart` figcaption, `trafficquality`)
- Modify: `internal/console/templates/console_chrome.html` (three rules beside the `.an-chart` rules, near line 988)
- Test: `internal/console/analyticslive_test.go` (`TestLinkChartDays`), `internal/console/console_analytics_r1_test.go`

**Interfaces:**
- Consumes: `newShopFixture`, `seedAppAnalytics`, `analyticsOn` (Task 2).
- Produces:
  - `func (c *trafficChart) Opens() bool`: any column has a non-empty `Href`.
  - `const botShareText = "That is {share} of all page requests."` (deck `analytics.botshare`).
  - `func botShare(pv, bots int64) string`:
    ```go
    if bots <= 0 || pv+bots <= 0 { return "" } // none seen: "No bots detected." already says so
    share := sharePct(bots, pv+bots)
    if share == "<1%" { share = "under 1%" }
    if share == "100%" && pv > 0 { share = "over 99%" }
    return strings.ReplaceAll(botShareText, "{share}", share)
    ```
  - `analyticsWindow.BotShare string`, `= botShare(sum.PV, sum.Bots)` after a successful read.
  - `func linkChartDays(c *trafficChart, base, show string, now time.Time)`:
    when `show == showPages`, append `&show=pages` to both link forms.
    `newAnalyticsLive` passes `q.Show`.
- Template: the figcaption becomes
  `<figcaption><h3 class="an-chart-head">{{if eq .Unit "day"}}Page views by day{{else}}Page views by hour{{end}}</h3>{{if .Opens}}<p class="small an-chart-hint">Select a day to see its hours.</p>{{end}}</figcaption>`
  (deck `analytics.chart.day`, `.hour`, `.hint`); the columns group keeps
  its `aria-label`. `trafficquality` adds `{{with .BotShare}} {{.}}{{end}}`
  right after the bot-count sentence.
- CSS: `.an-chart > figcaption { margin: 0 0 0.75rem -2.25rem; }` (undoes
  the figure's axis gutter), `.an-chart-head { font-size: 1rem; margin: 0; }`,
  `.an-chart-hint { margin: 0.15rem 0 0; }`.

- [ ] **Step 1: Write the failing tests**

  ```go
  func TestBotShare(t *testing.T) {
  	for _, c := range []struct{ pv, bots int64; share string }{
  		{0, 0, ""}, {5, 0, ""}, {5, 1, "17%"}, {1, 1, "50%"},
  		{0, 3, "100%"}, {999, 1, "under 1%"}, {1, 999, "over 99%"},
  	} {
  		want := ""
  		if c.share != "" { want = strings.ReplaceAll(botShareText, "{share}", c.share) }
  		// want: botShare(c.pv, c.bots) == want
  	}
  }

  // TestTrafficChartHeadingAndHint: through the fixture, counting on, the
  // seed's 5 page views and 1 bot today.
  func TestTrafficChartHeadingAndHint(t *testing.T) {
  	// GET /apps/web/analytics?range=7d: contains
  	//   `<h3 class="an-chart-head">Page views by day</h3>`,
  	//   `<p class="small an-chart-hint">Select a day to see its hours.</p>`,
  	//   botShare(5, 1)
  	// GET /apps/web/analytics?range=today: contains "Page views by hour",
  	//   not `an-chart-hint`
  	// GET /apps/web (Overview card): contains "Page views by day" and `an-chart-hint`
  	// figcaption no longer has class="visually-hidden"
  }

  // html/template writes & in an attribute as &amp;.
  func TestChartDrillDownKeepsPagesView(t *testing.T) {
  	// yesterday := seedTime().AddDate(0, 0, -1).Format("2006-01-02")
  	// GET ?range=30d&show=pages: contains
  	//   `/apps/web/analytics?date=`+yesterday+`&amp;show=pages"` and
  	//   `/apps/web/analytics?range=today&amp;show=pages"`
  	// GET ?range=7d: contains `/apps/web/analytics?date=`+yesterday+`"`,
  	//   and no `&amp;show=pages"`
  	// GET ?date=<yesterday>&show=pages: contains `&show=pages">Previous day`
  	//   and `&show=pages">Next day` (literal template text, not escaped)
  }
  ```

  `TestLinkChartDays`: pass `""` as `show` to both existing calls, and add
  a call with `showPages` whose hrefs are
  `/a/shop/apps/site/analytics?date=2026-10-28&show=pages` and
  `/a/shop/apps/site/analytics?range=today&show=pages`.
  `TestAnalyticsTabFailedReadShowsErrorAlone` (Task 2): add
  `strings.Split(botShareText, "{share}")[0]` and `an-chart-head` to the
  absent list.

- [ ] **Step 2: Run them to make sure they fail**

  Run: `go test ./internal/console/ -run 'TestBotShare|TestTrafficChartHeadingAndHint|TestChartDrillDownKeepsPagesView|TestLinkChartDays' -count=1`
  Expected: FAIL (compile errors first: `botShare`, `botShareText`, the
  new `linkChartDays` argument).

- [ ] **Step 3: Implement the interfaces above**

- [ ] **Step 4: Run the tests and the analytics suite's neighbours**

  Run: `go test ./internal/console/ -run 'TestBotShare|TestTrafficChart|TestChartDrillDown|TestLinkChartDays|TestAnalytics|TestOverviewTraffic|TestOneTooltip' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/analyticsdisplay.go internal/console/analyticsview.go internal/console/analyticslive.go internal/console/templates/app_analytics.html internal/console/templates/console_chrome.html internal/console/analyticslive_test.go internal/console/console_analytics_r1_test.go
  git commit -m "console: chart heading, day hint, bot share; drill-down keeps pages"
  ```

### Task 7: App page titles name the section, app and account (C1.6)

`layout.html:6` renders `<title>{{.Title}} · {{.Brand}}</title>`: the
console's titles already run most specific first, separated by " · ".
App pages set `p.Title = app` in `appPage` (`server.go:4272`) and in the
two index handlers (`mobilenav.go:237`, `:252`). No existing page builds a
section-app-account title, so this follows the layout's order and
separator.

**Files:**
- Modify: `internal/console/mobilenav.go` (`appDocTitle`, const `appTitleFormat`, `handleAppIndex`, `handleAppSettingsIndex`)
- Modify: `internal/console/server.go:4272-4279` (`appPage`: drop `p.Title = app` and set the title after `p.ActiveTab = tab`, net zero lines)
- Test: `internal/console/mobilenav_test.go`, `internal/console/console_analytics_r1_test.go`

**Interfaces:**
- Consumes: `newShopFixture` (Task 2); `page.appLinkLabel(key string) string` (existing, `mobilenav.go:207`).
- Produces:
  - `const appTitleFormat = "{section} · {app} · {account}"` (deck `app.title`).
  - `func appDocTitle(section, app, account string) string`: the format
    filled, then `strings.TrimPrefix(…, " · ")`, so an empty section gives
    `app · account`.
  - `appPage`: `p.Title = appDocTitle(p.appLinkLabel(tab), app, acct.Name)`,
    after `LinkedApp` and `ActiveTab` are set (a linked app's label comes
    from its own set). `handleAppIndex`: `appDocTitle("", app, acct.Name)`.
    `handleAppSettingsIndex`: `appDocTitle(p.appLinkLabel("settings"), app, acct.Name)`
    after `p.AppName` is set.

- [ ] **Step 1: Write the failing tests**

  ```go
  func TestAppDocTitle(t *testing.T) {
  	// appDocTitle("Analytics", "web", "shop") == "Analytics · web · shop"
  	// appDocTitle("", "web", "shop") == "web · shop"
  }

  func TestAppPageTitlesNameSectionAppAccount(t *testing.T) {
  	s := newShopFixture(t)
  	for path, want := range map[string]string{
  		"/apps/web":                "Overview · web · shop",
  		"/apps/web/analytics":      "Analytics · web · shop",
  		"/apps/web/releases":       deploymentsCopy.Title + " · web · shop",
  		"/apps/web/settings":       "Settings · web · shop",
  		"/apps/web/index":          "web · shop",
  		"/apps/web/settings/index": "Settings · web · shop",
  	} {
  		// want: status 200 and body contains "<title>"+want+" · "
  	}
  }
  ```

- [ ] **Step 2: Run them to make sure they fail**

  Run: `go test ./internal/console/ -run 'TestAppDocTitle|TestAppPageTitlesNameSectionAppAccount' -count=1`
  Expected: FAIL (`appDocTitle` undefined).

- [ ] **Step 3: Implement as above**

- [ ] **Step 4: Run them and the nav tests**

  Run: `go test ./internal/console/ -run 'TestAppDocTitle|TestAppPageTitles|TestAppIndex|TestAppSettingsIndex|TestAppTabBar|TestMobile' -count=1`
  Expected: PASS

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/mobilenav.go internal/console/server.go internal/console/mobilenav_test.go internal/console/console_analytics_r1_test.go
  git commit -m "console: app page titles name the section, app and account"
  ```

### Task 8: Copy gate, mockup kit, final checks

**Files:**
- Create: `approved_console_analytics_r1_copy_test.go` (repo root, `package main`)
- Modify: `docs/console-mockup-kit/shell.html` (regenerated)

**Interfaces:**
- Consumes: `checkApprovedCopy(t, raw, root string, ids []string, fragments map[string]bool)` (`approved_copy_test.go:71`).

- [ ] **Step 1: Write the gate**

  ```go
  const consoleAnalyticsR1CopyRecordPath = "docs/superpowers/plans/2026-12-12-console-analytics-r1-copy.json"

  var consoleAnalyticsR1CopyIDs = []string{
  	"applist.analytics", "applist.analytics.label", "applist.star", "applist.unstar",
  	"app.title", "analytics.chart.day", "analytics.chart.hour", "analytics.chart.hint",
  	"analytics.botshare", "analytics.error",
  }

  func TestApprovedConsoleAnalyticsR1Copy(t *testing.T) {
  	raw, err := os.ReadFile(consoleAnalyticsR1CopyRecordPath)
  	if err != nil { t.Fatal(err) }
  	checkApprovedCopy(t, raw, ".", consoleAnalyticsR1CopyIDs, nil)
  }
  ```

- [ ] **Step 2: Run it**

  Run: `go test . -run 'TestApprovedConsoleAnalyticsR1Copy' -count=1`
  Expected: PASS. A failure names the entry whose approved text is not in
  its file: fix the code to the deck, never the deck to the code.

- [ ] **Step 3: Regenerate the mockup kit shell** (the shared CSS changed in Tasks 5 and 6)

  Run: `make console-mockup-kit`, then `git diff --stat docs/console-mockup-kit/shell.html`
  Expected: the shell changes only in its inlined CSS.

- [ ] **Step 4: Final checks, once**

  Run, in order: `gofmt -l .` (no output), `go vet ./internal/console/ .`,
  `go build ./...`, `make code-health`,
  `go test ./internal/console/ -count=1`,
  `go test . -run 'TestApproved' -count=1`.
  Expected: all clean and PASS. Then open the four screens from Task 1 in
  a fixture console (or regenerate the kit screenshots) at 390 px and
  1280 px, light and dark, and compare with the approved mockups.

- [ ] **Step 5: Commit**

  ```bash
  git add approved_console_analytics_r1_copy_test.go docs/console-mockup-kit/shell.html
  git commit -m "console: copy gate and mockup kit for analytics release 1"
  ```
