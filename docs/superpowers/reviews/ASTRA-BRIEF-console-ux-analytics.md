# UX / UI review: the CARLOS console for users (customers)

You are reviewing the customer side of the CARLOS console as run on the
flagship Carloku (console.carloku.com): what a developer sees after signing
in, for their account and their apps. Review it as a product designer for
developer tools. Read only; do not edit any file. (A separate review covers
the operator /fleet pages; skip those.)

Repo: /home/paulca/amadan.net/carlos/platform (Go server-rendered HTML).
Start with:

- internal/console/templates/: home.html, apps.html, layout.html,
  console_chrome.html, appnav.html (the per-app tabs), app_overview.html,
  app_analytics.html, app_activity.html, app_availability.html,
  app_errors.html, app_logs.html, app_instances.html, app_releases.html,
  app_settings.html, app_protection.html, metrics.html, billing.html,
  account_settings.html, team.html
- the analytics code: internal/console/analyticsview.go, analyticsdisplay.go,
  analyticslive.go, analyticsonramp.go, apianalytics.go, and what the edge
  actually records for analytics (follow the data back from apianalytics.go
  to the store / host side, e.g. grep for the analytics rollup types)
- internal/console/overview.go (the app overview)
- internal/console/server.go for the routes, so you know every page and how
  a user reaches each one
- docs/console-styleguide.md and docs/console-mockup-kit/ (house design rules)

## What Paul said

1. "Could we make it clearer?" — the console dashboard as a whole.
2. "The tab that I visit the most is Analytics and it's maybe a few too many
   clicks." Count the clicks today from sign-in to an app's analytics, and
   from one app's analytics to another's. Propose how to cut them (e.g.
   analytics on the app overview or home, a cross-app analytics view, a
   remembered last tab, keyboard or switcher shortcuts, deep-linkable
   ranges).
3. "Can we add any more insights into the Analytics tab?"

## What to produce

Ground every point in the code: cite file:line for what exists today. For
every proposed insight, say whether the data is already recorded (and
where), is derivable from what is recorded, or would need new collection at
the edge. A proposal needing new collection must say so and note any
privacy implication (the product sells privacy-respecting analytics; no
cookies or personal data unless the code shows otherwise).

1. **Clarity of the console overall**: navigation, information hierarchy,
   what the first screen after sign-in tells a user, naming of tabs, empty
   states, where state ("is my app up, what's live, what did it cost") is
   buried.
2. **Click path to Analytics**: the current path, counted, and concrete
   ways to shorten it, ranked.
3. **Analytics insights**: what the tab shows now, and what to add.
   Consider: comparison to previous period with deltas, top pages / entry /
   exit pages, referrers and campaigns (UTM), countries, devices/browsers,
   status-code and error rates beside traffic, response time percentiles,
   bot vs human share, new vs returning (only if privacy-safe), goals or
   events, real-time visitors, anomaly callouts ("traffic up 4x from X"),
   per-path performance, bandwidth/cost, annotations for deploys on the
   chart, cross-app totals for an account. Say which are cheap wins.
4. **UI quality**: hierarchy, density, chart readability, mobile, dark mode,
   accessibility, consistency with the styleguide.

Then a **prioritised list**: P1, P2, P3, each with an effort guess (S/M/L)
and the files it touches. Keep it concrete and tied to this code; no
generic dashboard advice.
