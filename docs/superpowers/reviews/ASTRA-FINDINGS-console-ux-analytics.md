# CARLOS customer console UX review

**My recommendation is to keep Apps as the landing page, give every app a direct Analytics link, and make Analytics answer “what changed?” as well as “how much?”**

The console already has most of the ingredients for a very good developer dashboard. The main problems are the distance between related information, the number of equally prominent navigation choices, and the amount of interpretation the developer has to do themselves.

There is also considerably more analytical value available from the data already collected. I would make several improvements before expanding edge collection.

## Scope and evidence

This is a read-only review of the customer console. I excluded the operator interface.

The supplied checkout is at `5b6d53741`, 424 commits behind the locally tracked amadan `origin/main`, at `2552d7299`. The latter contains important improvements to the app list, onboarding and releases. I reviewed both and used `2552d7299` as the primary reference, so the recommendations account for work already completed. The relevant customer implementation also matches the `v0.57.1` release.

I did not verify which binary is currently running on Carloku or inspect an authenticated production session. Visual findings are based on the templates, CSS, mockup kit and source inspection. The automated source scan returned no findings for `app_analytics.html`, which doesn't establish rendered layout quality.

File references below are relative to `internal/console/` unless otherwise indicated. Template filenames are under `internal/console/templates/`.

---

## 1. Clarity of the console overall

### 1.1 The first screen after signing in

The actual customer dashboard is `apps.html`. Despite its name, `home.html` is the signed-out marketing and authentication screen.

After authentication, the console selects the last account used, falls back to the first membership, or creates a personal account. It then redirects to that account's Apps page.

**Evidence:** `home.html:1–17`, `emailsignin.go:262–296`, `server.go:3073–3114`, `server.go:4077–4138`.

This is a sensible landing behaviour. I would preserve it.

The latest Apps page already does several things well:

- Starred apps have their own section.
- Apps needing attention rise within the relevant lists.
- Temporary and undeployed apps are separated.
- There is a name or hostname filter.
- Each deployed app shows its address, deployment status, region and observed version.
- New accounts get a getting-started sequence.

**Evidence:** `apps.html:5–33,101–114`, `applist.go:92–119,151–181`, `getting_started.html:1–23`.

The older checkout has a denser table arrangement with Starred, Regular and Temporary sections (`apps.html:15–65` at `5b6d53741`). The newer implementation is an improvement.

The remaining weakness is that the page answers **“Which apps do I have?”** much better than it answers the questions a returning developer has.

| Question | Answer available today | What's missing |
|---|---|---|
| Is anything wrong? | Deployment status and summary counts | What happened and where to investigate |
| What's live? | Observed version or multiple versions | Whether that matches the intended release |
| Is anyone using it? | Inside the app's Overview or Analytics | Traffic on the app list |
| Has traffic changed? | Manual comparison of chart bars | A meaningful change indicator |
| What am I paying for? | Account Billing | A concise account usage and renewal summary |
| What changed recently? | Individual app Activity | A cross-app view of consequential changes |

I would make the existing Apps page the account dashboard, without introducing another destination above it.

### 1.2 What the landing page should contain

I would order the page as follows.

1. Account name and Apps heading.
2. Anything requiring attention, linked to the affected apps.
3. A compact account summary with recent traffic and plan usage where available.
4. App search and Create app.
5. The existing starred and grouped lists.

A deployed app row should contain something like this:

| App | Status | Running version | Views, 7 days | Change | |
|---|---|---|---:|---:|---|
| shop | Deployed | `v42` | 12,480 | +18% | Analytics |
| docs | Deployed | `v17` | 3,201 | −6% | Analytics |
| api | Needs attention | `v31` | No HTML views | | Investigate |

These are illustrative values.

The app name should continue to open Overview. The address should continue to open the deployed site. The traffic number and Analytics link should open Analytics.

**There is one important implementation constraint.** The current Apps handler assembles all the account's apps in one operation. The Analytics reader can require a listing and multiple day-file reads per box, per app.

`server.go:4089–4129`, `analyticsview.go:527–545`.

Adding a blocking `readAnalyticsFor` call inside the app-list loop would be a significant regression for large accounts. Start with the direct links, which require no analytics reads. Add traffic figures through a bounded, cached summary or a separately loaded enhancement that leaves the app list usable if it fails.

### 1.3 Status means different things on different pages

This is the most important clarity problem outside Analytics.

The account list determines status largely from route failures, whether remote state is known, and observed versions. It can say **Deployed** without inspecting the app's current process readings or all of its domain health.

The Overview performs a richer evaluation. It considers domain problems, instances reporting, sleeping instances, missing copies and unknown readings. It can show **Needs attention** for an app the account list just described as Deployed.

**Evidence:** `server.go:6797–6838`, `overview.go:125–162,246–276`.

Both evaluations are reasonable individually. Their shared visual vocabulary makes them look like answers to the same question.

I would:

- Keep deployment status distinct from operational health.
- Explain the reason alongside a warning wherever it is known, such as “1 address needs attention” or “2 copies have no readings.”
- Link that reason directly to Running, Domains or Availability.
- Preserve the existing unknown state. A missing measurement must never become a reassuring green result.

The latest account summary also uses the wording “not reporting” for unknown apps, while individual rows say “Can't tell right now.” Standardise those terms.

`applistcopy.go:41–46`, `server.go:6822–6836`.

There is a related issue with the search filter. The individual lists are filtered, but the summary is calculated from every app in the account (`applist.go:179–181`). Someone filtering down to one healthy app can still see an account-wide warning above it. Label the summary **All apps** or update it with the filter and make clearing the filter obvious.

### 1.4 Overview gives too much space to deployment mechanics

An ordinary app's Overview currently proceeds through:

- App identity and addresses.
- Observed versions and an overall verdict.
- A visual explanation of the release pipeline, when applicable.
- Up to six statistics tiles.
- The seven-day traffic chart.
- Safety-delay information and pending actions.
- Recent activity.

**Evidence:** `appnav.html:2–19`, `app_overview.html:20–118`, `flow.html:1–29`.

The release flow is helpful when learning the platform or diagnosing a deployment. It takes up valuable space on every subsequent visit where it is present.

The tiles also give broadly equal weight to Running, Resources, Database, Web addresses, Region and Releases. Counting shipped releases is rarely as useful as seeing whether the running version is the one the developer just promoted.

I would restructure the ordinary app Overview around three questions.

**Is it working?**

Show the operational verdict, the specific reason for any problem, the public address, and reporting or sleeping status.

**What's live?**

Show the intended channel version and the observed version together. Make discrepancies conspicuous. The current Releases page already has this distinction in its Live now table.

`app_releases.html:45–69`, `deployments.go:35–50`, `statuscopy.go:22–28`.

For a straightforward deployment, this could be one line. For a multi-channel app, retain the full table and release flow behind a disclosure or on Releases.

**Is it being used?**

Move the existing traffic card immediately below the status summary. Keep recent activity close to it.

Resources, storage, placement and address configuration can follow as secondary detail.

The newer linked-app Overview already demonstrates that a substantially shorter Overview is possible (`app_overview.html:5–18`, `accountlinks.go:259–297`). Its different ownership model should remain intact.

### 1.5 The app navigation has too many peers

There are ten standard app tabs, in this order.

> Overview · Running · Releases · Logs · Errors · Availability · Analytics · Protection · Activity · Settings

Analytics is seventh.

`mobilenav.go:81–96`, `appnav.html:16–19`.

The tabs wrap when they run out of space (`console_chrome.html:824–837`). On a narrow desktop, a high-frequency destination can migrate to another line.

There are also conceptual overlaps which make sense once someone understands the platform, but require learning.

| Current label | What it actually contains | Recommendation |
|---|---|---|
| Running | Instances, addresses, health, versions, CPU and memory | Keep Running, add a clear Instances heading |
| Releases | Promotion targets, observed versions, rollback and history | Keep |
| Logs | App output, platform events and some edge records | Keep |
| Errors | App failures, selected log errors and HTTP 500s | Explain the boundary with Availability at the top |
| Availability | HTTP 502–504 responses, failed wakes and exits | Group with Errors under a Health destination |
| Analytics | HTML page views, visitors and related traffic | Move immediately after Overview |
| Protection | Requests matching edge protection rules | Keep distinct, link from relevant traffic anomalies |
| Activity | Changes made through the console and CLI | Call it Change history, or explain its scope immediately |
| Settings | Many different configuration sections | Keep, with the existing secondary navigation |

**Evidence:** `app_instances.html:24–41`, `app_errors.html:61–78`, `app_availability.html:19–20,45–59`, `app_protection.html:6–26,48`, `activity.go:19–24`, `app_activity.html:6–20`.

My preferred eventual navigation would be:

**Overview · Analytics · Running · Releases · Health · Logs · Protection · Activity · Settings**

Health could have Errors and Availability as secondary links, keeping both existing URLs and their distinct datasets. There is a useful precedent for secondary navigation in Settings.

Moving Analytics is a cheap improvement. Consolidating Health should be tested separately, since people diagnosing incidents will have established habits.

Linked apps already receive an intentionally smaller set of Overview, Analytics and Protection. Preserve that behaviour (`mobilenav.go:67–80`).

### 1.6 Account settings, team and billing

Account-level navigation contains Apps, Domains, Fleet, Team, conditional Billing and Settings. The profile also has its own personal settings destination.

`mobilenav.go:35–54`, `console_chrome.html:1229–1266`.

The hierarchy is defensible. Some everyday tasks remain unnecessarily difficult to discover:

- **Analytics configuration** is available at account level, app level, app creation and the disabled Analytics tab. Once enabled, the Analytics tab provides no equivalent obvious route back to its configuration.
- **Billing** has useful plan facts, subscription renewal information, usage and pack controls, but the developer has to leave the app context to discover them.
- **Team** is appropriately account-scoped, but it should be easier to reach when a member discovers that an owner must authorise an action.

`account_settings.html:168–210`, `app_settings.html:411–459`, `app_new.html:74–92`, `billing.html:8–32,108–127`, `billingpage.go:421–470`, `team.html:6–42`.

Add a small **Analytics settings** link alongside the period controls when the destination is available. Show whether the app follows the account default or has an override.

The account dashboard should also have a small **Plan and usage** summary linking to Billing, respecting the existing billing configuration and role restrictions.

### 1.7 Empty and unavailable states

There are already good patterns worth preserving. The app list distinguishes an empty account from a search with no matches. Analytics explains how an owner can enable counting. Protection explicitly distinguishes missing counts from zero incidents.

`apps.html:20–33`, `app_analytics.html:7–25`, `app_protection.html:15–19`.

Analytics could do considerably better once counting is enabled.

A developer can see zero page views for several different reasons:

- Nobody visited.
- The app only serves JSON or other API responses.
- Only bots visited.
- Counting was recently enabled.
- The latest edge counts have not been saved yet.
- Counts were lost or a read failed.

The current primary response is simply “No page views in this period.” The remainder of the page may contain several more empty sections (`app_analytics.html:51–96`).

Use the available evidence to explain the situation. For example, when bytes were served but no page views were counted, explain which responses qualify as page views. When bots were observed, say so prominently.

**There is also a concrete correctness defect in the failed-read path.** `readAnalyticsFor` sets `out.On` before reading the day files. If the setting succeeds but the day-file read fails, it returns an enabled window with no totals. The handler sets an error, but the template still renders figures whenever `.Win.On` is true. That can put zeroes and “No page views” underneath a read-error banner.

`analyticsview.go:465–469,489–498,594–606`, `app_analytics.html:7–10,31–34,51–59`.

The error state should suppress the figures entirely until a successful read. This deserves a regression test.

---

## 2. How many clicks does Analytics take?

### Current paths

I counted deliberate navigation actions after the authentication ceremony, assuming the correct account is selected automatically. Signing in by email and Keymail have different authentication interactions, so those are excluded.

| Journey | Current path | Clicks |
|---|---|---:|
| Sign-in to an app's Analytics, desktop | App name → Analytics | **2** |
| Sign-in to seven-day Analytics, desktop | App name → View analytics on Overview | **2** |
| Sign-in to 30-day Analytics, desktop | App name → Analytics → 30 days | **3** |
| Analytics for app A to Analytics for app B, desktop | Apps → B → Analytics | **3** |
| Same journey, retaining a 30-day view | Apps → B → Analytics → 30 days | **4** |
| Sign-in to Analytics, mobile, shortest obvious link | App name → View analytics on Overview | **2** |
| Sign-in to Analytics, mobile, via section navigation | App name → App back link → Analytics | **3** |
| A's Analytics to B's Analytics, mobile | A's app index → Apps → B → View analytics | **4** |
| Same mobile journey via section navigation throughout | A's app index → Apps → B → B's app index → Analytics | **5** |

**Evidence:** `server.go:3090–3109`, `apps.html:101–108`, `mobilenav.go:37–50,81–92,102–118,148–184`, `app_overview.html:121–132`, `console_chrome.html:1197–1207`.

Changing accounts on desktop adds two actions through the account switcher before choosing the app.

There are two important details.

First, the Overview **already contains Analytics**. It shares the traffic figures and chart with the dedicated page. Its View analytics link explicitly opens seven days, whereas the tab opens Today.

`app_overview.html:121–132`, `app_analytics.html:128–163`, `analyticslive.go:58–74`.

Second, **ranges are already deep-linkable**. The console supports `?range=today`, `?range=7d`, `?range=30d`, `?date=YYYY-MM-DD` for recent days, and `?show=pages` for the detailed pages view.

`analyticslive.go:31–96`, `app_analytics.html:39–49`.

The work is mainly making these capabilities easier to reach and retaining the user's context.

### Ranked ways to shorten the journey

#### 1. Put Analytics directly on every applicable app row

**Effort S. Highest return.**

Add a normal Analytics link alongside the app's existing identity and facts, including the starred list.

This brings the desktop journey down from two clicks to **one** and the cross-app journey from three to **two**.

It should work on mobile, with scripts disabled, and when analytics is off. The disabled Analytics page is itself the useful destination for turning it on.

The current app name stretches its clickable area across the whole row. The additional link needs the same independent pointer treatment as the existing hostname and star.

`apps.html:51–67,101–114`.

#### 2. Add an app switcher that preserves the current section

**Effort M. Best improvement for repeated use.**

Turn the app identity at the top of an app page into a clearly marked app switcher, distinct from the existing account switcher.

From Analytics, choose another app and land directly on its Analytics page. Preserve the selected valid range, historical date and pages view.

That makes changing apps **two actions** without traversing Overview or the app list. A small row of recent or starred apps could bring the most frequent changes down to **one**.

The existing account switcher already implements a useful interaction model using `<details>`, filtering, Escape, arrows and Enter.

`console_chrome.html:1231–1251`, `layout.html:57–124`, `analyticslive.go:49–96`.

I would reuse that pattern. Switch only among apps belonging to the current account and continue to apply the existing app access checks. For linked apps, preserve a section only where it exists.

#### 3. Move Analytics to second position and raise the Overview card

**Effort S.**

This saves visual scanning and scrolling, particularly on mobile. It does not change the desktop click count by itself.

The shared `AppLinks()` builder means one navigation change updates both desktop tabs and the mobile index.

`mobilenav.go:60–118`.

#### 4. Preserve analytics deep links across sign-in

**Effort M.**

A bookmark works well while authenticated. An expired session is more frustrating.

The account gate currently sends signed-out visitors to `/`, dropping the requested destination. The sign-in flow already has machinery for a validated local `next` destination.

`server.go:3196–3203`, `emailsignin.go:248–260,288–296`, `home.html:11–15`.

Use the existing safe return mechanism for eligible customer GET pages, preserving the range and app after authentication.

This makes a bookmarked Analytics view effectively **zero additional navigation clicks after authentication**. Keep the existing indistinguishable signed-out behaviour for valid and invalid account segments and the normal membership checks after sign-in.

#### 5. Add account-wide Analytics

**Effort M–L.**

Add an Analytics destination at account level with a ranked app table, each row linking directly to that app's selected period.

This supports a distinct workflow: checking the whole account, noticing which app changed, and then investigating it.

It would be especially useful for someone maintaining many small sites.

#### 6. Remember the preferred range and offer keyboard shortcuts

**Effort S–M.**

Remember the last selected rolling period as a preference. Explicit URLs should always win. Avoid automatically reopening a historical date as the default next week.

An optional keyboard shortcut to open the app switcher would be useful for frequent users. Keep ordinary links fully functional.

I would avoid silently replacing the Apps landing page with whichever app tab was visited last. A remembered preferred landing page could be an explicit personal setting later.

---

## 3. Analytics review

### 3.1 What Analytics already does

The implementation is more capable than the navigation makes apparent.

| Capability | Current implementation |
|---|---|
| Today, seven days, 30 days | URL-backed period links |
| Historical days | Click a daily bar to inspect its hours, with previous/next navigation |
| Page views | Total and hourly or daily chart |
| Visitors | Estimated daily visitors, summed over multiple days |
| Data served | Bytes across observed responses |
| Basic insights | Busiest hour/day and average over completed days |
| Top pages | First 25, with full grouped page view, filtering and sparklines |
| Referrers | First 25, with a count of the remainder |
| Countries | Top ten plus other, with GeoIP attribution |
| Browsers and devices | Page-view counts by classification |
| Bots | Counts by bot family, with a separate pace-based crawler category |
| Data quality | Restart, missing flush and approximation messages |
| Refresh | Periodic refresh while the page is active |

**Evidence:** `app_analytics.html:39–126,145–193,194–287`, `analyticsdisplay.go:70–159,177–227,476–488,535–633`, `analyticsview.go:499–524,609–618`.

Countries, browsers, devices, bots, top pages, historical drill-down and automatic refresh are already present. I wouldn't commission another implementation of them.

### 3.2 What the edge actually knows

The data trail matters because it sets the limits of what the product can honestly claim.

**Edge observation.** The edge passes request method, response status and content type, path, referring hostname, user agent, client IP, response bytes, time and geographical classification into the analytics meter.

`internal/edge/analytics.go:128–158`.

**Page-view classification.** A counted page view is a GET returning HTTP 200 and HTML, with the relevant document destination, excluding prefetches, platform-internal paths and classified bots.

`internal/analytics/meter.go:43–64`.

This means an API can be extremely busy and still have zero page views.

**Privacy.** Daily visitor estimation uses a salted hash of host, IP and user agent. The salt is local to the box and rotates daily. The stored analytics object contains a cardinality sketch and aggregated counters. It does not contain a history of individual visitor journeys.

`internal/analytics/meter.go:66–78,186–216`, `internal/analytics/salt.go:17–25`, `internal/analytics/day.go:38–62`.

Paths are sanitised, including removal of queries and replacement of some token-shaped segments. Referrers are reduced to hostnames. Some ordinary identifiers in paths can survive sanitisation, so I would avoid making a broader claim that arbitrary application paths can never contain personal information.

`internal/apperr/sanitize.go:105–129`, `internal/edge/analytics.go:144–154`.

**Storage.** Per app, box and UTC day, the edge records hourly page views, bot counts and bytes, daily visitor sketches, and aggregate maps for pages, referrers, events, countries, browsers, devices and bot names. The page and referrer maps use bounded summaries with 500 counters and an overflow bucket.

`internal/analytics/day.go:16–62`, `internal/analytics/topk.go:3–13`.

**Refresh.** The host flushes these objects every five minutes. The browser requests refreshed content every minute, subject to visibility, interaction and cache rules.

`internal/host/usage_loop.go:32–60,63–74,100–105`, `analyticslive.go:10–16`, `app_analytics.html:248–285`.

**Assembly.** The console merges day files across boxes, merges visitor sketches within each day, and then adds daily visitor estimates together. It does not deduplicate across days.

`internal/analytics/read.go:18–55,66–69,107–146`, `apianalytics.go:18–45,69–85`.

These are good foundations for useful, privacy-respecting analytics.

### 3.3 The most valuable new insight is change over time

**Data status — derivable from existing records. No new edge collection.**

The three headline numbers currently show totals. The developer still has to decide whether those totals are interesting.

I would add an absolute and percentage comparison beneath each applicable figure.

| Page views | Estimated daily visitors | Data served |
|---:|---:|---:|
| 12,480 | 3,204 | 1.8 GB |
| +2,016 · +19% | +281 · +10% | −0.4 GB · −18% |

Illustrative values only.

The comparison should be explicit and consistent:

- **Today:** compare completed UTC hours with the same completed hours yesterday for page views. Hourly bot and byte counts are also stored, although the current reader only exposes hourly page views.
- **Seven days:** compare equivalent completed periods, or show a separately labelled comparison of the last seven complete days against the preceding seven.
- **30 days:** compare equivalent periods when enough retained history is available.
- **Historical day:** compare with the previous day, or offer the same weekday a week earlier.

There is an important limitation. Visitors are estimated **per day**, with no hourly visitor sketch. A visitor comparison for today against yesterday at the same hour cannot be reconstructed. Daily page and referrer maps have the same limitation for partial-day comparisons.

`internal/analytics/day.go:16–50`, `internal/analytics/read.go:18–31,107–126`.

The current seven- and 30-day windows include today. Comparing those totals directly with a completed previous period will regularly make traffic look worse in the morning.

`analyticsview.go:419–434`.

The existing insight calculation already understands this problem and excludes today from the daily average (`analyticsdisplay.go:209–225`). Extend that discipline to comparisons.

There are also practical constraints:

- The visible day navigation currently covers 30 days.
- Retention is configurable.
- A missing day file is treated as an empty day by the reader.
- Older windows may fall outside the settled-day cache.

`analyticslive.go:31–33`, `server.go:533–535`, `internal/analytics/prune.go:16–22,39–49`, `internal/analytics/read.go:91–102`, `usagedays.go:221–233`.

When history or coverage is uncertain, show an unavailable comparison. Never display an infinite percentage increase from a zero baseline.

**This would be my first substantial Analytics feature.**

### 3.4 Show what drove the change

**Data status — derivable. No new edge collection.**

Once period comparisons exist, the next most useful feature is identifying the pages and sources responsible.

For example:

> Page views increased by 1,840 compared with the previous seven complete days. `/docs/install` accounted for 1,120 of the additional views.

Or:

> Referrals from `example.com` increased from 48 to 312.

The console already has page and referrer totals. It can compare two windows, calculate absolute differences by key, and rank the largest contributors.

`internal/analytics/read.go:118–146`, `analyticsview.go:478–488,509–518`, `analyticsdisplay.go:535–633`.

An effective first implementation would show one or two observations below the chart, replacing less useful repetition of the busiest-day statistic when there is a stronger finding.

Safeguards:

- Require a minimum baseline and meaningful absolute change.
- Exclude the overflow bucket from individual explanations.
- Suppress strong claims when the relevant counts are approximate or incomplete.
- Never imply that a referrer drove traffic to a particular page. The stored page and referrer maps are separate distributions, with no joint attribution.

This is also the natural basis for anomaly callouts such as a fourfold increase from one source.

### 3.5 Improve top pages and referrers

**Data status — recorded. Cheap wins.**

The current pages view already has useful folder grouping, counts, shares, a filter and daily sparklines. The referrer table stops at 25 and reports how many more exist.

`app_analytics.html:61–73,101–126`, `analyticsdisplay.go:476–488`.

I would add:

- **View all referrers**, using the same structure as All pages.
- A previous-period change column on both lists.
- Sorting by views, growth and decline.
- A filter with an explicit no-results message.
- A clear distinction between direct/unknown, known internal hosts and external sources where the host mapping is available.

The meter currently records the referring hostname without excluding the application's own host (`internal/analytics/meter.go:210–215`). A busy site can therefore have its own domain at the top of Referrers.

Classifying known application domains as internal is derivable using the app's domain information. Historical domain changes mean that classification may need qualification.

There is a useful existing regression to be aware of. The supplied older checkout can fail to render a period containing more than 25 referrers because of an `int`/`int64` template mismatch. That is already fixed on tracked main in `3c3337697`, with coverage in `analyticspages_test.go:78–118`. I would check that Carloku has that fix before investigating similar production reports.

### 3.6 Countries, devices and browsers

**Data status — recorded. Cheap wins.**

The useful additional layer here is comparison rather than another chart.

Show the largest changes in traffic share, expressed in percentage points, beside the current figures. For example, mobile increasing from 42% to 57% is immediately understandable.

The implementation already collects country, browser-family and device-class aggregates.

`internal/analytics/day.go:50–61`, `internal/analytics/meter.go:208–216`, `app_analytics.html:74–88`.

Add coverage information where appropriate. GeoIP switched off produces no country count, while a failed lookup can produce an unknown country. Those are different states.

`internal/analytics/day.go:264–279`.

The existing share calculation uses each map's own total (`analyticsdisplay.go:256–283`). A country accounting for half the geographically classified views may represent substantially less than half of all page views. Make that denominator clear.

I would keep geography at country level. City-level tracking would add privacy exposure for limited benefit.

### 3.7 Bot share

**Data status — derivable immediately. Very cheap win.**

Today the tab shows bot counts and a separate bot breakdown. It can also show the proportion of eligible HTML requests classified as bots.

```text
Bot share = bots / (page views + bots)
```

For example, “Bots accounted for 36% of eligible HTML requests.”

This should be labelled carefully. The classifier runs after the successful HTML document checks. It is not measuring bot share across all HTTP requests, nor does the remaining traffic consist of verified humans.

`internal/analytics/meter.go:43–64,170–218`, `internal/analytics/pace.go:5–23`.

The current pace detector also retains the first 19 qualifying views before subsequent requests meet its crawler threshold. Accuracy is necessarily approximate.

I would add a bot-share line alongside the existing quality note, with a link to Protection when appropriate. Bot traffic and malicious traffic are different classifications.

### 3.8 Requests, HTTP errors and availability beside traffic

**Data status — partly recorded elsewhere. Requires console integration, with no new edge collection for a first version.**

This could become one of the console's most useful developer-specific features.

The regular analytics objects don't contain HTTP status distributions. However, the separate request recorder creates minute summaries containing:

- 2xx
- 3xx
- 4xx excluding 404
- 404
- 5xx
- Method counts
- Wakes and wakes associated with 404s
- Protection blocks and watches

`internal/reqrec/recorder.go:251–271,478–500`, `internal/edge/reqrecords.go:63–108`.

These summaries are shipped through the app log sink. Recording can be disabled when the sink is unavailable or by configuration.

`internal/host/reqrec_loop.go:20–45`.

That enables a useful short-window **HTTP traffic** section with total classified responses, 404s, 5xx responses and an error rate.

The correct denominator for a 5xx rate is:

```text
5xx / (2xx + 3xx + 4xx + 404 + 5xx)
```

The 404 count is separate from the recorder's other 4xx count.

Do not divide HTTP failures by HTML page views. Similarly, do not calculate this rate from raw Errors rows, which can include log-derived events and have different grouping and overflow rules.

I would start with a short, clearly labelled window and link to the appropriate detail page:

- Application failures → Errors.
- 502, 503, 504 and lifecycle problems → Availability.
- Suspicious or blocked requests → Protection.
- Individual records → Logs.

`internal/apperr/availability.go:62–87`, `app_errors.html:61–77`, `app_availability.html:19–20`, `app_protection.html:40–48`.

There is a retention and cost issue. The Protection template explicitly describes seven days of request logs (`app_protection.html:48`). A 30-day status chart needs an additional retained aggregate or another suitable source. Scanning many days of logs on every Analytics refresh would be a poor trade.

For HTTP request volume and bandwidth, separate hourly usage records already exist in `internal/usage/edge.go:15–48`. They also make API-only applications much better candidates for useful traffic dashboards.

### 3.9 Response time and per-path performance

**Data status — new edge collection required. Larger project.**

I would like to see:

- Median response time.
- 95th percentile response time.
- The slowest frequently requested pages.
- Changes in response time around releases.

The current analytics observation and stored hour rows do not contain response durations. The request recorder's minute summary doesn't supply a duration distribution either.

`internal/edge/analytics.go:150–158`, `internal/analytics/day.go:16–21`, `internal/reqrec/recorder.go:478–500`.

The console's own performance instrumentation is measuring console requests, so it cannot answer this question about a customer's application.

A suitable collection design would use bounded, mergeable duration histograms by app and time bucket. Compute percentiles from merged distributions. Define whether the measurement describes time to first byte or complete response time, and handle streaming responses separately.

For per-path performance, retain bounded summaries of sanitised paths or application-defined route patterns. Avoid raw queries, request payloads and unbounded identifiers.

**Privacy implication:** aggregated durations are relatively low-risk. Raw paths, especially for infrequently used endpoints, can reveal application-specific information. Use the existing sanitisation, small-count suppression and cardinality controls.

I would establish app-wide performance first.

### 3.10 Deploy annotations on the chart

**Data status — recorded in console activity. No new edge collection.**

This is a particularly good fit for a deployment platform.

The console records promotions and rollbacks from both the UI and CLI, including account, app, time and channel.

`server.go:5961,6239`, `apicli.go:1312,1567`, `store.go:3466–3498`, `activity.go:19–24`.

Add small markers on the chart, with a textual list underneath when something relevant happened during the selected period.

For example:

> 14:32 UTC · Promoted v42 to production

The marker should open the corresponding release or Activity entry.

There are two qualifications:

- The current Activity query is newest-first with a limit. Analytics needs a time-bounded query so a busy app's earlier changes aren't silently lost.
- Promotion time is when a channel changed. Adoption and safety delays can mean the new version reached users later.

`server.go:4917–4951,5111`, `store.go:3472–3483`, `app_releases.html:45–57`.

Label the event **Promoted** or **Rolled back** unless actual adoption time is available.

### 3.11 Bandwidth and cost

**Data status — already recorded across analytics, usage and billing.**

Analytics already reports Data served. The meter increments bytes for every observed response, even when that response isn't a page view.

`internal/analytics/meter.go:170–182`, `app_analytics.html:158–161`.

Add:

- Bandwidth change from the previous period.
- Daily or hourly bandwidth trends.
- The account's monthly bandwidth consumption and allowance, with an as-of timestamp.
- A link to the relevant Billing section.

The billing usage reader already handles current-month validity and unknown readings (`billingusage.go:10–24,51–86,104–127`). The account page also has plan, packs, currency and renewal facts (`billingpage.go:421–470`).

I would resist displaying a currency amount obtained by multiplying analytics bytes by a nominal unit price. The platform has plans, included allowances, packs, storage and other resources. A precise per-app cost allocation is a separate billing product decision.

The useful answer for most developers is closer to “This app served 4.2 GB this week. Your account has used 62% of its monthly transfer allowance.”

### 3.12 Entry pages, exit pages and campaigns

These require distinguishing superficially similar concepts.

| Proposed insight | Can we do it today? | Recommendation |
|---|---|---|
| Most viewed pages | Yes, recorded | Already present |
| Most viewed pages arriving from external sources | No joint page/referrer data | Add a bounded aggregate at the edge if needed |
| Landing pages | No reliable session starts | Consider first-observed-page estimates with explicit limitations |
| Exit pages | No session endings | Defer |
| UTM campaigns | Query parameters excluded | Requires new edge collection |
| Conversion funnel by campaign | No visitor journey or attribution | Defer |

The edge receives the URL path and referring hostname, while the path sanitiser strips query strings. Page and referrer counters are independent.

`internal/edge/analytics.go:144–158`, `internal/apperr/sanitize.go:105–129`, `internal/analytics/meter.go:210–216`.

For **campaigns**, I would consider an optional feature accepting only a small allow-list such as `utm_source`, `utm_medium` and `utm_campaign`, with strict length, character and cardinality limits.

Store aggregated counts only. Avoid arbitrary query parameters, click identifiers, email addresses, full referring URLs and free-form campaign metadata.

**Privacy implication:** even a parameter called `utm_campaign` can contain a person's identifying information. This needs explicit safeguards and an understandable setting.

For **entry pages**, a more privacy-preserving first step would be a count of views with an external referring hostname, grouped by the sanitised destination page. That would be useful without claiming a complete session model.

Exit pages require substantially more state and are uncertain even with browser instrumentation. I wouldn't prioritise them.

### 3.13 Goals and named events

**Data status — partial implementation exists. New event ingestion is required.**

This deserves special attention because the storage schema is ahead of the visible feature.

The API response contains `Events`, the day file contains an events map, and `analytics.Meter.Track` accepts a validated event name.

`apianalytics.go:34–45,79–84`, `internal/analytics/day.go:45–48`, `internal/analytics/meter.go:80–89,221–234`.

However, the meter's `Track` method has no production analytics caller in the reviewed tree. The Analytics page deliberately omits named events, as described in `analyticspages_test.go:78–83`.

There are two sensible stages.

**First, page-based goals.** Let the developer designate a sanitised path such as `/thanks` as a goal and display its page-view count and comparison. This can use existing data, subject to the top-page approximation limit. Call these goal-page views, since refreshes and repeat visits count.

**Later, named events.** Add a supported ingestion route, initially for server-side applications, and expose counts such as `signup_completed`, `order_created` or `download`.

**Privacy implication:** keep event names bounded and controlled. Avoid arbitrary properties, visitor IDs, email addresses and transaction identifiers. A count of completed signups can be useful without maintaining a history of identifiable visitors.

I would avoid claiming a unique-user conversion rate from aggregate events divided by summed daily visitor estimates.

### 3.14 Real-time visitors and returning visitors

**Data status — new collection required for both, with very different privacy consequences.**

The current minute refresh can give a misleading impression of real-time measurement. It refreshes a view of data that normally reaches storage every five minutes.

Furthermore, the displayed **Updated** time is the time the console assembled the view. It is not an edge-provided measurement watermark.

`analyticslive.go:145–164`, `internal/host/usage_loop.go:63–74,100–105`.

A cheap improvement is to say when the page was checked and explain the normal counting delay.

For genuinely recent activity, an initial alternative is to reuse available recent HTTP minute summaries and label them accurately. Those are requests, including non-page traffic.

A true **visitors in the last five minutes** figure would require rolling visitor estimates and a more frequent aggregation or reporting mechanism. This could be designed using short-lived sketches and aggregate-only output, with no enduring identifier.

**New versus returning visitors should remain out of scope.** The current system deliberately rotates visitor identity daily. Distinguishing a returning person across days would require persistent linkage or some other fundamentally different measurement.

The existing privacy promise is a product advantage. I would preserve it rather than pursue conventional retention metrics.

`app_settings.html:456–459`, `internal/analytics/salt.go:17–25`, `internal/analytics/read.go:33–35`.

### 3.15 Account-wide traffic

**Data status — derivable from existing per-app records. No new edge collection.**

This is the larger feature I would prioritise after the individual app improvements.

An account Analytics page could show:

- Total page views.
- Total served bytes within the available analytics coverage.
- Traffic by app.
- Changes by app.
- Apps with unusual increases or declines.
- Apps with failed, missing or disabled counting.

Use the same account-scoped membership and app enumeration already used by the Apps handler.

`server.go:4077–4129`, `analyticsview.go:459–498`, `internal/analytics/read.go:66–87`.

Do not present the sum of app visitor estimates as unique people across the account. The visitor hash includes the host, salts are local, and multi-day totals already add daily estimates. The same person can appear in several applications and on several days.

If a visitor total is included, label it explicitly as summed app-level daily estimates. I would favour page views and bandwidth as the initial account totals.

This feature needs bounded reads, caching, partial-results handling and a visible coverage statement such as “12 of 14 apps reporting.” It should never make an unavailable app look like a zero-traffic app.

---

## 4. UI quality

### 4.1 Keep the existing visual language

The console already has a coherent visual system: restrained plum accents, neutral surfaces, monospace identifiers, compact status indicators, tables, familiar links and native controls.

`console_chrome.html:5–52,464–492,808–838`, `docs/console-styleguide.md:19–48`.

I would evolve it rather than undertake a visual redesign.

The most useful visual change is stronger prioritisation. Region, database size and release count should not compete equally with a live incident or a substantial traffic change.

The styleguide already contains the required components, including status chips, delta chips, statistic tiles, tables and disclosure sections.

`docs/console-styleguide.md:164–178,232–235,544–559`.

### 4.2 The Analytics chart has a strong foundation

Several decisions are particularly good:

- Full-height interaction targets, even for zero-valued hours.
- Accessible labels containing the readings.
- Keyboard navigation with arrow keys, Home and End.
- Daily bars that link to existing URLs.
- Patterned treatment for incomplete periods.
- Distinct restart markers.
- Refresh behaviour that avoids replacing focused content.

`app_analytics.html:175–224,254–279`, `console_chrome.html:1000–1045`.

I would keep these.

The main improvements are:

**Make the chart's content visible in words.** Its caption is currently visually hidden. With three headline figures above it, someone could reasonably wonder whether the graph represents visitors, views or data. Add a visible heading such as **Page views by day**.

**Explain the visual vocabulary.** A small legend should identify the striped current period and restart markers. Today the explanation depends on a combination of hover text and the note beneath the chart.

**Provide a simple data-table alternative.** A collapsed daily or hourly table would improve precise inspection, accessibility and mobile use. The underlying data is already available.

**Make historical navigation more discoverable.** On a desktop, a pointer cursor is the main clue that days open detailed views. A brief “Select a day to see its hours” would help.

**Keep comparisons readable.** Start with headline deltas and a short comparison sentence. Avoid adding several competing series to the same small chart.

### 4.3 The breakdown tables are too long for a summary

A single Analytics page can display 25 page rows, 25 referrer rows, countries, browsers, devices and bot names.

`analyticsdisplay.go:476–488`, `app_analytics.html:61–96`.

I would show the top five to ten entries per section initially and provide full views for pages and referrers. This makes the other breakdowns easier to discover, particularly on a phone.

There is also a subtle visual inconsistency. The printed percentage uses the total of its category, while the bar width is scaled against the largest item.

`analyticsdisplay.go:262–280`.

The leading page can represent 12% of traffic while its bar fills 100% of the track. That is a legitimate ranked-bar scale, but pairing it with a percentage invites the wrong interpretation.

Either make the tracks represent actual shares or describe them as relative volume and use a visual treatment that doesn't resemble a percentage progress bar.

### 4.4 Mobile needs its own shortcuts

At 800px and below, the console hides the regular account links, account switcher, app tabs and settings navigation. Each page relies on a back link and full-screen section indexes.

`console_chrome.html:1197–1223`, `mobilenav.go:130–184`, `navindex.html:24–31`.

This follows the house style. It also makes lateral movement expensive.

The traffic card on the Overview is especially important on mobile because it provides a way around the index. Currently, the release flow and a row of tiles that can become a vertical stack precede it.

`app_overview.html:40–88`, `console_chrome.html:442`.

I would:

- Add the direct Analytics target to the mobile app row.
- Raise Traffic on Overview.
- Make the app switcher available in the mobile page's context.
- Preserve the existing back link for orientation.
- Reduce the number of initially visible breakdown rows.

There is also a chart-size issue. At a 390px viewport, after the existing body padding and chart gutter, a 30-day chart has roughly 10–11px of horizontal space per day. The full-height column helps, but accurately selecting a particular day will still be difficult.

`console_chrome.html:47–52,988–1007`.

A daily data-table alternative would solve much of this without introducing custom gestures. The breakdown grid's minimum width of `20rem` also deserves testing below 390px and with enlarged text (`console_chrome.html:1049`).

### 4.5 Accessibility and browser behaviour

The existing account switcher, semantic links, accessible chart readings and visible focus treatment are good foundations.

There are several specific improvements.

| Finding | Recommendation | Evidence |
|---|---|---|
| App pages generally use only the app name as the document title | Include section, app and account so browser tabs are distinguishable | `layout.html:6`, `server.go:4271–4279` |
| Page-detail sparklines are hidden from assistive technology | Add a textual trend or change figure | `app_analytics.html:115–120` |
| Star buttons use generic repeated accessible labels | Include the app name in each label | `apps.html:101–106`, `applistcopy.go:33–34` |
| Page filter depends on JavaScript but remains visible without it | Provide a GET fallback or reveal the filter only after enhancement | `app_analytics.html:110–115,225–245` |
| Live refresh silently ignores failures | Preserve existing figures and show a small stale-data notice after repeated failures | `app_analytics.html:255–282` |
| Period or date changes can lose the detailed pages view through chart drill-down | Preserve `show=pages` when building appropriate chart links | `analyticslive.go:119–135`, `app_analytics.html:39–48` |

For dashboard refreshes, avoid announcing every changing number with `aria-live`. A single polite status region for meaningful changes or failed refreshes is sufficient.

### 4.6 Dark mode and styleguide compliance

The shared theme already uses `light-dark()` tokens and scheme-aware backgrounds, text, controls and accent colours. Analytics also has forced-colour rules.

`console_chrome.html:5–42,1094–1105`, `fiesta.html:14–24`.

I would retain that implementation and verify the following in both schemes:

- Warning and unknown status text.
- The low-contrast background tracks behind breakdown bars.
- Partial-period hatching and restart markers.
- Tooltip contrast and edge positioning.
- Positive and negative deltas without relying solely on green and red.

The styleguide's existing `.chip-up` and `.chip-down` colours assume that up is good and down is bad (`console_chrome.html:523–524`). That makes sense for page views in many contexts, but an increase in errors or bandwidth consumption is not necessarily good. Separate direction from desirability.

There are also several existing departures from the house rules:

- `apps.html:35–97` and `getting_started.html:24` introduce page-local CSS despite the shared-style requirement.
- The app Overview adds a second `.pagehead` after `appnav.html` has already provided one.
- Several templates still contain em dashes despite the copy rule.
- The pages filter is an example of a control that needs a better no-script fallback.

`docs/console-styleguide.md:21–42,49–64`.

These are worth correcting when changing the relevant surfaces. I would use the existing mockup kit and its 390px and 1280px light/dark checks for any subsequent implementation review (`docs/console-mockup-kit/README.md:19–39`).

---

## 5. Prioritised recommendations

The priorities below reflect customer impact. Effort estimates are relative and include normal implementation and testing, with **S** representing a localised change, **M** representing several coordinated changes, and **L** representing new data infrastructure or a wider product feature.

### P1 — Do these first

| Priority | Change | Effort | Main files |
|---|---|---|---|
| 1 | Add direct Analytics links to deployed and starred app rows, including mobile | **S** | `apps.html`, `console_chrome.html` |
| 2 | Suppress zero totals on failed Analytics reads and distinguish stale, unavailable, disabled and genuinely empty states | **S–M** | `analyticsview.go`, `analyticslive.go`, `app_analytics.html`, `analyticslive_test.go` |
| 3 | Move Analytics beside Overview and raise the existing traffic card above secondary statistics | **S** | `mobilenav.go`, `app_overview.html`, `appnav.html` |
| 4 | Add previous-period comparisons with correct treatment of incomplete periods | **M** | `analyticsview.go`, `analyticsdisplay.go`, `app_analytics.html`, `internal/analytics/read.go`, `analyticsdisplay_test.go` |
| 5 | Add an app switcher preserving Analytics range and detailed view | **M** | `server.go`, `mobilenav.go`, `appnav.html`, `layout.html`, `analyticslive.go`, `console_chrome.html` |
| 6 | Show the reason behind an unhealthy or uncertain app and connect it to the relevant destination | **M** | `server.go`, `overview.go`, `applist.go`, `apps.html`, `app_overview.html` |

### P2 — Make Analytics genuinely insightful

| Priority | Change | Effort | Main files |
|---|---|---|---|
| 7 | Add bot share and explain page-view eligibility, especially for API apps | **S** | `analyticsdisplay.go`, `app_analytics.html` |
| 8 | Rank pages and referrers by growth and decline, with full referrer view | **M** | `analyticsdisplay.go`, `analyticsview.go`, `analyticslive.go`, `app_analytics.html` |
| 9 | Add meaningful traffic-change and anomaly callouts | **M** | `analyticsdisplay.go`, `analyticsview.go`, `analyticsdisplay_test.go` |
| 10 | Annotate promotions and rollbacks on traffic charts | **M** | `store.go`, `analyticsview.go`, `analyticsdisplay.go`, `app_analytics.html` |
| 11 | Shorten breakdown summaries, improve chart labels and offer accessible data tables | **S–M** | `app_analytics.html`, `console_chrome.html`, `analyticsdisplay.go` |
| 12 | Surface account plan usage, bandwidth allowance and renewal information | **M** | `billingusage.go`, `billingpage.go`, `apps.html`, `app_overview.html` |
| 13 | Preserve eligible Analytics bookmarks through authentication | **M** | `server.go`, `emailsignin.go`, authentication tests |
| 14 | Add recent HTTP response volumes and status rates from existing minute summaries | **M–L** | `analyticsview.go`, `errorsview.go`, `server.go`, `app_analytics.html`, `internal/reqrec/recorder.go` as the existing source |
| 15 | Introduce account-wide Analytics with bounded reads, cached totals and reporting coverage | **L** | `routedecls.go`, `mobilenav.go`, `analyticsview.go`, `usagedays.go`, new account Analytics handler and template |

### P3 — Larger opportunities and refinements

| Priority | Change | Effort | Main files |
|---|---|---|---|
| 16 | Remember the preferred rolling period and provide keyboard switching | **S–M** | `layout.html`, `analyticslive.go`, `app_analytics.html` |
| 17 | Consolidate Errors and Availability under Health, preserving existing destinations | **M** | `mobilenav.go`, `app_errors.html`, `app_availability.html`, `appnav.html` |
| 18 | Add page-based goals using existing counts | **M** | `analyticsview.go`, `analyticsdisplay.go`, `app_settings.html`, `app_analytics.html` |
| 19 | Collect app-wide response-time histograms and later bounded per-path performance | **L** | `internal/edge/analytics.go`, `internal/analytics/{meter,day,read}.go`, `apianalytics.go`, `app_analytics.html` |
| 20 | Support carefully constrained campaign attribution | **L** | `internal/edge/analytics.go`, `internal/analytics/{meter,day,read,topk}.go`, analytics settings and templates |
| 21 | Complete named-event ingestion with privacy and abuse controls | **L** | `internal/analytics/meter.go`, `internal/edge/`, `internal/telemetry/`, `apianalytics.go`, `app_analytics.html` |
| 22 | Investigate genuinely recent visitor estimates | **L** | `internal/analytics/{meter,hll,day}.go`, `internal/host/usage_loop.go`, `analyticslive.go` |

I would leave persistent returning-visitor measurement and session-based exit tracking off the roadmap unless there is a compelling customer need and an explicit reconsideration of the privacy model.

## 6. What I would ship first

I would split the work into three visible releases.

**Release 1 — Faster access and clearer answers**

- Direct Analytics links on Apps.
- Analytics second in navigation.
- Traffic higher on Overview.
- Correct failed-read states.
- Clearer chart headings, counting explanations and refresh information.
- Bot share.

This gives Paul a one-click path from sign-in to Analytics and improves the numbers he sees there. It requires no additional edge data.

**Release 2 — Understand what changed**

- Period comparisons.
- Growing and declining pages and referrers.
- Useful anomaly explanations.
- Deployment annotations.
- An app switcher that preserves the current range.

This is where Analytics becomes substantially more useful for someone returning every day.

**Release 3 — Understand the whole account**

- Account-wide traffic.
- Bandwidth and plan usage.
- HTTP response volume and failure rates.
- Cross-app investigation from a shared period.

Only after those releases would I start collecting new categories of visitor or performance data.

---

## Final assessment

The console is already strong at exposing the platform's underlying capabilities. Its weaker area is helping a developer decide what deserves their attention right now.

The opportunity is to make the relationship between deployment, traffic, reliability and cost immediately understandable.

A developer should be able to sign in, see which app needs attention, discover whether its traffic has changed, and investigate whether that change coincided with a release, all within a few interactions.

**The first improvement I would make is the direct Analytics link on every app row. The first new insight I would build is a trustworthy previous-period comparison.** Together they address the two most frequent frustrations without changing what the edge collects or weakening the product's privacy model.