# Console app pages: dashboard, ladder, confirms, instances, settings

2026-08-07. Follows the 2026-08-06 console redesign (PR #68), which split the
app page into tabs but deliberately moved no furniture and added no features.
This is the furniture-and-features pass, from Paul's review of the redesign:

> The "Overview" page should be a dashboard rather than the ladder. It should
> show vital statistics. The ladder should be much more human friendly ...
> less verbosity, more clarity. Releases should have buttons rather than
> links for things like Promote, and actions like "Promote" should have a
> confirm step. Instances view is currently slow. It should be a table, and
> each instance should show what channel / release / version it's on, as well
> as its resource usage. Settings doesn't actually have any settings.
> Settings should allow adding custom domains, attaching them, changing the
> name of the app, deleting the app, moving to a different account.

## 1. Overview is a dashboard

`app_overview.html` renders `OverviewStats` (overview.go): what stable
serves, instance count and how many report, CPU/memory summed across
reporting instances, domains and how many need attention, releases and the
newest. Every number is derived from reads the app pages already did —
`AppView`, the shared metrics sweep, the versions list; the dashboard adds no
bucket or registry I/O, and it DROPS the overview's old self-report HTTP poll
(`instances.Report`), so the landing tab never waits on a tenant's own
endpoint. Tiles link to the tab that explains them. A one-line bake status
and the last five audit events close the page.

The ladder renders on Releases now, above the channels table. Overview keeps
the AccountMismatch banner (pointing at Settings, which now owns the repair —
§5), because "this app is not deploying" belongs on the landing tab.

## 2. The ladder, humanized

Template-only change (ladder.html): the three-sentence philosophy intro is
one line; promotion times read "2h4m ago" (absolute stamp in the title
attribute); the unrecorded-actor apology is dropped — no actor shown means
not recorded; hotfix and fast-track become permanent chips (`zap`,
`fast-forward`, vendored in icons.go) instead of prose clauses; the trailing
canary essay is gone (the Releases canary section explains them). The
assembly (ladder.go) and its gate copy are untouched.

## 3. Actions are buttons, with a confirm step

Promote, rollback, fast-track and canary-retire submit via real buttons
(`.btn-sm`, danger variants filled red) and pass through a server-rendered
confirm interstitial (confirm.go, confirm_action.html): one card saying what
serves now, what will serve after, the bake consequence, and — for stable —
the one red line about every user getting it. No JavaScript; the card is the
POST's response, and its button re-POSTs the same fields plus `confirmed=1`.

The card is a UI affordance, not a gate. Placement inside each handler is
load-bearing and tested: after CSRF and input validation (the card never
describes an invalid request), after any owner-only 404 (a member probing an
owner action meets the byte-identical 404, never a card), before
`requireFreshAuth` (the step-up replay carries `confirmed=1`, so confirm and
passkey each happen exactly once, in that order). A hand-written POST with
`confirmed=1` meets exactly the doors a button does.

The beta→stable `enable_bake` checkbox moved from the ladder form onto the
stable confirm card — the card is where that decision is actually being made.
The production toggle keeps its inline linkish form: OFF already carries the
passkey ceremony, and ON is the cheap, safe direction.

## 4. Instances: one table, and a sweep that doesn't crawl

`app_instances.html` renders one row per route of the viewed account
(`InstanceRow`, overview.go): host, channel, the release the host reports it
is RUNNING (registry `Route.Version`), status (hibernate-aware), and CPU/
memory with 48h sparklines inline. The join key is the host; the metrics
side is the same `OwnerAppMetrics` allowlist as before — the tenant boundary
does not move. The app's own `/.carlos/instances` self-report demotes to an
"Inside the app" section, for apps that manage internal instances.

The slowness was the cold metrics sweep: `boxes × 48` SEQUENTIAL bucket
reads (metricsview.go). The sweep now runs boxes 4 at a time and each box's
48 hourly reads 12 at a time, with results assembled in deterministic order
(hour-order concatenation before the non-stable sort — equal timestamps must
not flap between renders) and the same failure semantics: missing hour
skipped, unparsable chunk skipped, any other read error fails the whole
sweep and caches nothing. Exec-backed apps that publish no per-instance
readings (issue: instances-readings gap) are a separate feature, untouched
here.

## 5. Settings: the settings an app record can have

What Settings now offers, and the line it deliberately draws: the console
mutates its own database and the bucket's markers, never the registry.

- **Rename** — for an app that has NEVER deployed: nothing under its bucket
  prefix (account-qualified or legacy), no registry route wearing the name,
  no legacy owners-table grant on either name. Then the name is still only a
  console record, and `RenameAppIn` (store.go) renames it transactionally,
  audit history following. Anything else refuses with the reason: the app
  name is a literal key segment in bucket prefixes, signed pointer payloads,
  registry rows, the platform hostname, even a host-role app's Unix user — a
  live rename is a coordinated migration this platform does not have, not a
  form.
- **Delete** — the deletion-policy trash, from the browser: owner types the
  app's name (a which-app control, checked before step-up so a slip costs no
  passkey touch), confirms with the passkey, and the handler mirrors the API
  door exactly — production flag refuses (unreadable = production), the
  bucket marker is written create-only, and the console row carries the
  MARKER's clock. Restore and purge stay on the Trash page.
- **Move to a different account** — the repair half. When the app's routes
  already read from another account (AccountMismatch), an owner standing in
  both accounts can make the console record agree — `console migrate-app`
  from the browser, target taken from the ROUTES, never the form. The full
  move (bucket objects + route re-stamp) remains `carlos accounts migrate`,
  an operator act, and the page says so.
- **Custom domains** — the table stays (DNS/TLS status, pointing guidance),
  and the page now states the attach recipe honestly: `carlos add` on the
  box, an operator act. Console-driven attach needs a new platform feature —
  below.

Gate order throughout, unchanged from ownership.go's mandate: session →
CSRF → owner (byte-identical 404) → cheap refusals → type-the-name where
destruction warrants it → confirm card → `requireFreshAuth` LAST.

## 6. Future: console-driven custom domain attach

Filed as an issue rather than built here, because it is a fleet feature, not
a console handler. The design that fits everything this platform already
does (mirroring instance provisioning, the closest precedent):

- Write side: Settings/API writes a create-only desired-domain record,
  `apps/<sqid>/<app>/domains/<host>.json` — host, app, account, actor,
  added_at — after validating the host is a real FQDN, not a platform
  domain, not already routed.
- Box side: the domains reconcile pass (which already minted platform hosts
  and already drops a trashed app's routes) materializes a route for each
  record whose app it already serves — copying kind/socket/channel from the
  app's existing primary route, stamped with a `domain_record` ownership
  flag (the `Provisioned` precedent) so the reconciler owns the route's
  lifecycle and never touches operator-added rows. Record deleted → route
  dropped.
- Certs need nothing: the edge already mints per-host certificates on first
  handshake for any route it serves; DNS guidance and health stamps already
  exist on the Domains table.

Open questions for that issue: which box claims the record when the app
serves from several (all of them? the stable-route boxes?), the registry
schema addition (one column, additive), and rollout order (box binaries
before the console door opens, or records simply sit unmaterialized).
