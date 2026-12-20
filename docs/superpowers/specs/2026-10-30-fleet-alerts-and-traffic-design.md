# Alerts, connectors and fleet traffic

Status: APPROVED by Paul 2026-10-30 ("go ahead"). Branch `design-fleet-alerts`.

One alert engine, with connectors (Slack, email, SMS, signed webhook),
serving three audiences: fleet operators, account owners and app owners.
Plus a `/fleet/traffic` page showing all traffic across every edge,
healthy and malicious. Planned in three parts (§11).

Words used here: **operator** means a platform operator (the
`users.operator` bit, the `/fleet` pages). **Managed fleet** means a
customer's own boxes (`fleets/<name>/`), which this design does not
cover in v1 (§3).

## 1. Why

Paul, 2026-10-30: "I would have liked to have got a notification before
it happened so that I could mitigate before anything died (eg a disk
running out of space)."

The disk has filled twice on flagship (2026-09-06 and 2026-10-01), and
both times someone found it by hand. Today:

- Box rules (disk 90%, memory, CPU, GeoIP; `internal/metrics/alert.go`)
  fire at a fixed threshold, too late to act. Nothing forecasts. The
  daily metric rollups are kept forever, and only the economics pass
  reads them (`economicspass.go:433`). Nothing reads them for trends.
- Delivery is in pieces. Boxes page a webhook or SNS topic
  (`internal/alerting`). The console's alert watcher
  (`internal/console/alertwatch.go`) sends Keymail to operators only.
  The console's `deliver()` (`internal/console/delivery.go:41`) sends
  real email (Keymail first, SES fallback) for invites and plan-cap
  notices. There's no chat, no SMS, and no per-person routing.
- End users get one early warning: plan caps notify the owner at 80%
  (`internal/console/plangrace.go`, `plangracepass.go`). Nothing tells
  them their app is down, failing or overloaded.
- Traffic is counted per app. Request summaries (2xx/3xx/4xx/404/5xx,
  protection block/watch, wakes) go into each app's log stream
  (`internal/reqrec`). Rate-limit refusals go into the daily usage files
  (`internal/usage/edge.go` `EdgeRow`). Nothing adds these up across the
  fleet. Unknown-host requests aren't counted
  (`internal/edge/edge.go` `unknownHost`). The `/fleet` pages have no
  traffic view.

## 2. What Paul decided (2026-10-30, in conversation)

1. **Warn before it breaks.** The point is time to act, not news of a
   failure. Disk filling is the reference case.
2. **Chat first, Slack first.** Paul would take warnings in Slack.
3. **Same alert at 3am as at noon** by default. Quiet hours or
   escalation are an option for those who want it, never the default.
4. **One engine, three levels:** fleet operators, accounts, apps.
5. **End users get ready-made alerts** they switch on and point at a
   connector, not a rule builder. The ones named: the app slowed down,
   the app is too busy, the app has fatal errors. "The app is down" was
   added in conversation and accepted.
6. **Fleet traffic page uses layout A:** four answer tiles first
   (healthy, abuse, load, capacity), then a fleet-wide requests chart,
   then busiest apps and bad traffic. Paul's purpose: "make sure that
   everything is OK, that nobody is abusing the system, that I'm not
   overloaded, that everything is running within capacity."
7. **Anti-goal: noise.** Paul would mute alerts that are "just repeated
   noise of things that weren't actually of any concern."
8. **Order:** engine and connectors for operators, then the traffic
   page, then account and app alerts.

Everything else in this document is the author's call and is marked
where it matters.

## 3. Goals, non-goals, anti-goals

### Goals

- An operator gets a Slack message days before a disk fills, with the
  box, how long is left, and what to do.
- Operators manage connectors and fleet rules from `/fleet/alerts`.
  Nothing needs `host.env` edits.
- `/fleet/traffic` answers the four questions at a glance and agrees
  with the alerts.
- An account owner can switch on "app is down", "errors", "too busy"
  and "slow" for any app and send them to Slack, email, SMS or a
  webhook.
- Plan-cap notices move onto the same engine, so owners can route them
  to Slack as well.

### Non-goals (v1)

- A general rule builder with custom metrics and expressions. Operators
  can tune thresholds on console-evaluated built-in rules (§5.2). End users can't.
- On-call rotations, acknowledgement and escalation chains (PagerDuty
  territory). A generic webhook can feed PagerDuty or Opsgenie.
- Managed-fleet owners alerting on their own boxes. The data model must
  not rule it out (§5.1 scope), but v1 doesn't build it.
- Log-based alerts ("tell me when my logs say X").
- Replacing the box-side sinks and the CloudWatch memory alarm. They
  stay as the backstop for when the console itself is down (§8).

### Anti-goals

- **Noise.** An alert nobody acts on is a bug. §6 is binding, not
  advice.
- **Contradiction.** The traffic tiles and the alerts must read the same
  state. A tile saying OK while Slack says disk is filling is a failure.
- **A spam relay.** End-user connectors must not let anyone use CARLOS
  to send email or SMS to people who didn't agree, or POST to internal
  addresses (§5.3).
- **A new S3 polling cost.** See §9.

## 4. The pieces

```
 boxes ──heartbeat (5 min, private block)──┐
       ──alerts/boxes/<box>.json (on change)┤
                                            ▼
                        console: alert engine (one pass, claim worker)
                          │ rule state in console.db
                          │ traffic series in console.db
                          ▼
             notifier ──> connectors: Slack · email · SMS · webhook
                          │
  /fleet/alerts   /fleet/traffic   account + app Alerts tabs
```

- **Signals** are produced where the data already lives:
  - Box conditions (disk, memory, forecast) are evaluated on the box.
  - Traffic and per-app numbers are counted at each edge and reported
    as counters.
  - The console adds the counters up across boxes and evaluates the
    fleet-wide thresholds (§7).
- **The engine** runs in the console as one claim worker, replacing
  today's alert watcher. It merges signals from every box into
  *incidents*, decides who is told, and records history.
- **The notifier** delivers each message through the subscriber's
  connectors, with retries.

## 5. Connectors and subscriptions

### 5.1 Connector

A connector is a named destination owned by a *scope*:

- `fleet`: operators only
- `account:<sqid>`

App-level alerts use the app's account's connectors. My call: one Slack
channel per account is the common case, and per-app connectors would
multiply setup.

| Kind | Setup | Verification before first use |
|---|---|---|
| Slack | paste an incoming-webhook URL | a test message is sent carrying a one-use confirm link; clicking it proves someone saw it |
| Email | an address | a confirm link is sent to the address, and nothing else goes there until it's clicked |
| SMS | a phone number | a six-digit code is sent, and the person types it back |
| Webhook | an https URL | a signed test POST that must answer 2xx |

- **Slack v1 is the incoming-webhook URL.** A Slack app with sign-in is
  later, if wanted. Only `https://hooks.slack.com/` URLs are accepted.
  The message uses Slack's `blocks` format with a plain `text` fallback.
- **Webhook** payloads are JSON with a versioned body (`"v":1`).
  - **Signing:** a `Carlos-Signature` header in the same format as
    `mailpush.go`, but with a new single-purpose alert key and its own
    signed label (`carlos-alert`). Mailpush's key is documented as
    mail-only (`mailpush.go:135-140`). A separate label means a mail
    event can never be passed off as an alert, or the other way round.
  - **Public key:** shown on the connector page and served at a fixed
    console URL, so receivers outside CARLOS can verify.
  This is how PagerDuty, Discord (via its Slack-compatible path),
  Teams relays and home-made bots connect.
- **Email** goes through `deliver()`, so Keymail first and SES fallback.
  Every message carries an unsubscribe link that disables that
  connector.
- **SMS** goes through a provider adapter. The AWS adapter is SNS SMS.
  SMS text is at most 160 characters: subject, scope, a short link.

Connector secrets (Slack URLs, webhook URLs) are sealed at rest and
never shown again after saving. The page shows the host and the last
four characters.

The console has no seal it can open today. `appconfig.Sealer` seals to a
box's key, and the console only holds the public half
(`server.go:654-660`).

So, my call (plan time):
- **Key:** an AES-256-GCM key in its own 0600 file beside console.db,
  created on first use.
- **Why a separate file:** the key must not be in the database. console.db
  is replicated to the bucket, so a replica or backup alone must not
  reveal a Slack URL.
- **If the key file is lost** (a restore from the replica alone), each
  sealed connector shows "needs re-entering" and is skipped, with one
  operator incident. Nothing fails silently.

### 5.2 Subscription

A subscription is (scope, alert, connectors, options):

- **Fleet:** each built-in fleet rule (§7.1) has a list of connectors
  and a threshold.
  - Console-evaluated rules (box silent, certificate expiring) have a
    threshold the operator can change on the page.
  - Box-evaluated rules (disk, memory, CPU, disk forecast) keep their
    per-box `host.env` settings, and the page shows them read-only with
    the variable's name. Sending console settings to boxes would need a
    new control path. (Cut after plan review R1.)

**One console runs the engine.** Like every console worker today (plan
notices, the alert watcher), the engine assumes one console per
deployment. A console started in host-claim mode (shelved, and able to
run several consoles) refuses to start the engine and says so in its job
status.
- **Account:** "plan caps" and the account-wide defaults for app alerts.
- **App:** each ready-made app alert (§7.3) is on or off, and uses the
  account's connectors unless it lists its own subset.
- **Options** on any subscription:
  - quiet hours, with a time zone and window, where only `incident`
    level breaks through
  - "also send to" a second connector after N minutes still firing

  Both are off by default (ruling 3).

Who can change what (my call):

- operators: fleet
- account owners: account and app
- members: can see the Alerts tabs and history, and can add an email
  connector for themselves only

**Day one for operators** (my call). When the alert watcher retires,
each operator gets an email connector for their sign-in address,
already confirmed, and subscribed to every fleet rule. Today's Keymail
messages carry on through `deliver()` with no gap. Slack is added on
top. A person's own sign-in address counts as confirmed everywhere,
because signing in already proved they own it.

**Levels.** Every alert is either `incident` (something is broken now)
or `warning` (something will break, or is degraded). Quiet hours let
only `incident` through. For app alerts, "App is down" is an incident
and the rest are warnings.

### 5.3 Abuse guards (binding)

- **Email and SMS:** confirmed opt-in only, as in §5.1. Unconfirmed
  connectors receive nothing beyond the confirmation itself.
  Confirmations are rate limited: 5 per account per hour and 20 per
  day, the same shape as `emailsignin_limits.go`.
- **SMS cost cap:** my call is SMS for end users only on paid plans, at
  most 100 messages per account per month. Past the cap, messages fall
  back to the account's other connectors and the owner is told once.
  Operators are uncapped.
- **Webhook and Slack URLs:**
  - must be https on port 443
  - the resolved address is checked at send time against loopback,
    private, link-local, CGNAT (Tailscale's 100.64/10) and metadata
  - box public addresses are not refused. They only reach the public
    edge, which anyone can reach. (Changed after plan review R1.)
  - no proxy: the HTTP transport has `Proxy = nil`, so the dial check
    is never applied to a proxy instead of the destination
  - errors are reduced to URL-free categories (timeout, refused,
    connect, TLS, status N) before they are stored or logged, so a
    failed send can't leak the URL
  - redirects are not followed
  - the response body is never read beyond 1 KiB
  - a 5-second timeout

  mailpush only ever POSTs to platform hosts, so this guard is new
  code. It needs its own tests.
- **Failing connectors:** a connector that fails for 24 hours is
  suspended, as mailpush suspends a hook (`mailpush.go:96-101`). Unlike
  mailpush, which tells nobody, the scope's owners are told once
  through their other connectors, or by email if there are none.

## 6. Noise rules (binding)

1. **One message on fire, one on clear.** Nothing repeats while the
   condition holds. An incident still open after 24 hours gets one
   daily reminder, at most.

   **Email (Paul, 2026-12-20).** An email connector gets a message as it
   happens only for an `incident`, a disk forecast or a stopped app copy,
   and never a reminder. Everything open, those included, is listed in one
   digest a day at 07:00 UTC; a day with nothing open sends none. Slack and
   webhook connectors are unchanged. Email's updates keep a clock of their
   own, so a member joining as a reminder is due, or in the hour after it,
   is still emailed. (`internal/console/alertdigest.go`)

   Delivery is at least once. An incident change and its queued
   messages are committed in one transaction, so nothing is lost. A
   console that dies after a send but before recording it may repeat
   that one message. Webhook bodies carry a delivery ID so receivers
   can drop the repeat. Slack can't, and accepts the rare duplicate.
2. **Group.** One rule firing on several boxes, or several apps of one
   account, within 5 minutes is one message listing them. The first
   message waits until 5 minutes after the incident opens, then lists
   every member so far. An incident that fires and clears inside those
   5 minutes sends nothing. Box sinks still send "disk full now" at
   once, as the backstop. A new member
   joining an open incident updates the group, with no new message,
   until the group is 30 minutes old. After that it sends at most one
   "now also" message per hour.
3. **Hold before firing.** Each rule states a sustain window. A
   forecast fires only when the trend has held for its window (§7.2), so
   a burst of writes never says "full in 2 hours".
4. **Hysteresis.** Each rule clears at a gentler level than it fires
   (today's box rules clear 5 points below; keep that).
5. **Every message says three things:** what is wrong, how long you
   have, what to do. It links to the incident page and to a snooze
   (1 hour, 1 day, 1 week, scoped to that rule on that box or app).
6. **Defaults rarely fire.** Ready-made thresholds start conservative
   (§7.3). Each rule shows how many times it fired in the last 30 days
   and how often it cleared within 10 minutes, so a noisy rule is easy
   to spot.
7. **No flapping.** A rule that fires and clears 3 times in an hour
   becomes one open incident marked "flapping" until it has been clear
   for an hour.
8. **One-off events close themselves.** Some sources report a single
   event with no "cleared" signal: region has no room, moves recovery,
   egress conflict, lifetimes, claim loss. Each one opens an incident
   that closes when the source has been quiet for its window. For
   region has no room, which re-reports hourly while it holds, the
   window is 2 hours. For the others it's 24 hours. An operator can
   also close one by hand. The clear message for these says "no
   further reports" rather than "resolved".

## 7. Signals

### 7.1 Fleet rules (operators)

| Rule | Where evaluated | Level | Default |
|---|---|---|---|
| Disk full forecast | box | warning | full within 72 h, trend held 2 h |
| Disk full now | box | incident | 90% (exists) |
| Memory, CPU | box | warning | exist today, unchanged |
| GeoIP database | box | warning | exists |
| Box silent | console | incident | no heartbeat for 15 min |
| Service down | console | incident | a platform service the fleet summary reports not up (`status/fleet.go:81`, the same source as the dashboard's "is down" line, `opdashboard.go:101`) |
| Region has no room | console | incident | exists (`nocapacity.go`), moves onto the engine in a later plan (cut from Plan 1, Paul 2026-10-31) |
| Certificate expiring | console | warning | any served host whose cert expires within 14 days (`CertExpiresAt`) |
| Fleet 5xx rate (Plan 2) | console | warning | above 1% for 15 min, at least 500 requests |
| Abuse surge (Plan 2) | console | warning | blocked + watched above 5x the 7-day same-hour median, at least 1,000 requests. Until 7 days of history exist: above 10,000 an hour |
| Alert delivery broken | console | warning | a box reports `alerts=not-delivered` |

The two Plan 2 rules read the fleet counters (§10.1), which arrive with
that plan.

The **disk forecast** is computed on the box from its own samples:
- a least-squares line over the last 6 hours of disk use, refitted each
  minute. Samples carry only the fraction used (`sample.go:15`), so the
  box converts it to bytes using the filesystem size from `statfs`.
- it fires when the projected time to 100% is under the threshold
  and has stayed under it for the hold window
- it clears when the projection passes 1.5x the threshold, or when the
  fitted trend shows no growth (flat or shrinking), so a deletion clears it
- the box reports `disk_full_eta` in its heartbeat as well
- the box keeps today's samples only until they're flushed (at most 120,
  `metrics_loop.go:50`), so the forecast keeps its own in-memory ring of
  (time, used bytes), one point a minute for 6 hours
- it needs at least 2 hours of points before it forecasts anything, so
  after an agent restart it stays silent for 2 hours (my call; not worth
  persisting)

Other forecasts (memory creep, a region filling) are left for later.
The same fitting function should be reusable.

The existing console pages that call `alerting.Page` (moves recovery,
egress conflict, lifetimes, claim loss) become engine rules in a later
plan, not Plan 1 (Paul, 2026-10-31: they reach nobody on a non-host-claim
console today, and carrying their details was the one fault plan review
kept finding). They
keep their current SNS/webhook path as well, as the backstop (§8).

### 7.2 Where box signals travel

- **Box rule state** keeps going to `alerts/boxes/<box>.json`, written
  only on change. The forecast rule is added there. No new object.
- **Fleet traffic counters** (Plan 2) ride the 5-minute status
  heartbeat's private `Metrics` block (§10.1). No new object.
- **Per-app counters** (Plan 3) go in one new object per box,
  `metrics/boxes/<box>/apps-window.json`, written every 5 minutes, and
  only if some app had requests. It holds the last 3 completed 5-minute
  windows for each app with requests, so a read that misses one write
  loses nothing.

  Per app and window it holds:
  - requests and 5xx
  - failed proxies (502/503/504) and failed wakes
  - enforced rate-limit refusals: shed and ceiling, counted only when
    the limit is enforcing (§7.3)
  - the app's peak memory as a fraction of its limit
  - the timing histogram (§10.2)

  `metrics/` writes never bump the change index (`ChangeScope` reports
  no scope for them).

**Box-side sinks after the engine is live** (my call). Today every
box rule event also goes to the box's own webhook or SNS topic
(`metrics_loop.go:525-537`). Sending forecasts and warnings that way
too would duplicate the engine's grouped messages. So:
- box sinks keep only `incident`-level rules (disk full now) and the
  console-silent rule (§8)
- the forecast and every warning go through the engine only

### 7.3 Ready-made app alerts (end users)

Thresholds are fleet-wide. Each edge reports per-app counters (§7.2).
The console adds up every box's windows, so an app served by three
boxes is judged on its total, then evaluates the alerts and decides who
hears. Subscription state never reaches the boxes.

A per-edge view still matters for one case. When the fleet-wide numbers
fire, the message names the box or boxes where the failures were, so
"down on one edge of a pair" reads differently from "down everywhere".

**Observe mode doesn't count.** The rate limit is in observe mode by
default, and `RateShed`/`RateCeiling` count would-be refusals too
(`usage/edge.go:34-36`). "Too busy" counts only refusals made while
enforcing, from new counters the edge keeps alongside the existing
ones. In observe mode, "too busy" rests on memory alone.

| Alert | Condition (default) | Data |
|---|---|---|
| App is down | at least 5 requests in 5 min across the fleet, and every one failed (502/503/504, or a wake that failed) | per-app counters: failed proxies, failed wakes. No new probe: most apps aren't probed today (`snapshot.go:620-632`) |
| Errors | 5xx above 5% of at least 50 requests over 10 min | per-app counters: requests, 5xx |
| Too busy | enforced refusals above 2% of requests for 10 min, or memory above 90% of the app's limit for 10 min | per-app counters: enforced refusals, peak memory |
| Slow | p95 response time above 3 s over at least 50 requests for 10 min | **new**: edge timing (§10.2) |
| Plan caps | as today, 80% and grace notices | `plangrace.go`, re-routed |

- Hibernating apps are not "down".
- A wake that succeeds is not an error.
- An app with no requests raises nothing.

Owners can switch each one on or off but not change thresholds in v1.
New apps start with "down" and "errors" on, sending email to the
owner. Existing apps start with everything off. My call: this matches
how the analytics on-ramp treated existing accounts.

## 8. When the console is the thing that broke

The engine lives in the console, so a dead console box means silence.
The existing paths stay on as the backstop and are not part of this
design:

- each box's `CARLOS_ALERT_WEBHOOK` / `CARLOS_ALERT_SNS_TOPIC_ARN`
- the per-host CloudWatch memory alarm to SNS email

The plan adds one rule: on the box that runs the console, the agent
pages its own sinks if the console's engine has not written its
heartbeat for 10 minutes, or has never written it within 10 minutes of
the agent starting. A root-run agent does not run this check and says so
in its status line, because reading a console-written file as root
crosses the root trust boundary (Paul, 2026-10-31, after plan review R2).

Flagship boxes already deliver through SNS topics with confirmed email
subscriptions, so that backstop reaches Paul by email today.

To make the backstop post to Slack too, `internal/alerting` learns one
more payload shape. When the webhook URL is on `hooks.slack.com`, it
sends Slack's `{"text": ...}` body instead of today's
`{"kind":"page",...}` or raw `metrics.Event` JSON, which Slack would
reject. After that, pointing a box's `CARLOS_ALERT_WEBHOOK` at a Slack
URL is a one-line `host.env` change, listed in the roll notes.

## 9. Request budget

Steady state, nothing changing, with N boxes:

- **Box writes:** no new objects in Plans 1 and 2. The heartbeat grows
  by about 6 KB (3 windows of fleet counters).
  `alerts/boxes/<box>.json` is written on change only, as today.
- **Console reads:**
  - The engine replaces the alert watcher's every-minute read of
    `alerts/boxes/` (1 LIST + N GETs a minute today). It reads those
    files every minute with conditional GETs (`If-None-Match`), so
    unchanged files cost a 304. That's the same request count as today.
  - Heartbeats are already read by `status.LoadBoxes`. The engine reads
    them every 5 minutes on its own pass, with conditional GETs: about
    288 x N GETs a day, roughly 2,900 a day for 10 boxes.
  - **Plan 3** adds the per-app window object, the only new object here.
    Each box writes it at most every 5 minutes, and the engine reads it
    every 5 minutes. That's at most 288 PUTs and 288 GETs per box a day,
    about 5,800 requests a day for 10 boxes. An idle box (no app
    requests) writes nothing, and its read is a 304.
- **Traffic page:** reads console.db only, so no store requests.
- **Delivery:** no store requests.

The plan includes a test that counts store calls for one engine pass
with nothing changed.

## 10. Fleet traffic (`/fleet/traffic`, layout A)

### 10.1 Data

Each edge keeps 5-minute fleet counters in memory and puts the last
3 completed windows in the heartbeat's private block. Heartbeats are
written and read every 5 minutes with no alignment, so carrying 3
windows means a late read loses nothing. The console de-duplicates by
window start. Each window holds:

- requests by class: 2xx, 3xx, 4xx, 404, 5xx
- protection: blocked, watched
- rate-limit shed and ceiling, plan-throttled
- unknown host: newly counted at `unknownHost`
- top 10 apps by requests: (account, app, requests, 5xx)
- top 10 bad paths: the masked path from reqrec, with hits
- top 10 blocked or watched sources: client hash and country, with hits
- top 10 unknown hostnames, cut to 253 characters and treated as hostile
  text everywhere they're shown

The console's engine pass writes these into a console.db series:
- 5-minute rows kept for 7 days
- hourly rollups kept for 90 days

History starts when the feature is first rolled. There's no backfill.

**A missed window** (a heartbeat the console didn't read in time) is a
gap in the chart. It is not shown as zero, and it is not estimated.

### 10.2 Slow needs timing

The edge starts timing each proxied request, from when the request is
accepted to the first response byte. It keeps a small per-app histogram
per 5-minute window (fixed buckets, so it merges across boxes). This
feeds "Slow" (§7.3) and a p95 line on the traffic page. It ships with
part 3.

### 10.3 The page

From the approved mockup (layout A):

- **Four tiles:** Healthy, Abuse, Load, Capacity. Each tile is OK or
  Watch with one line of evidence. A tile is Watch exactly when one of
  its rules (§7.1) has an open incident, and it links to that incident.
  This keeps the page and the alerts from disagreeing.

  | Tile | Rules |
  |---|---|
  | Healthy | fleet 5xx rate, service down, box silent |
  | Abuse | abuse surge |
  | Load | CPU, memory |
  | Capacity | disk forecast, disk full, region has no room, certificate expiring |

- **Chart:** requests per hour across every edge, stacked as served,
  4xx, 5xx, and blocked or refused. The range is 24 h by default, with
  7 d and 30 d available. A region filter is my call.
- **Busiest apps:** requests and 5xx. Each row links to the app's
  operator view.
- **Bad traffic:**
  - top probe paths
  - top blocked sources
  - unknown hostnames
  - rate-limit refusals by app

  Each links to detail.
- Added to `opRail` between Dashboard and People.
- The `/fleet` dashboard's needs-attention list reads open incidents
  from the engine.

## 11. Plans

Rule 6 (something Paul can see lands first) shapes the order.

1. **Engine, connectors and fleet rules.** This plan builds:
   - the engine and its history tables, and the notifier
   - the Slack and webhook connectors, with the §5.3 guards
   - email through `deliver()`, with the seeded operator connectors
     (§5.2)
   - the disk forecast on the box
   - every §7.1 rule except the two marked Plan 2
   - box sinks narrowed, and the Slack payload shape (§7.2, §8)
   - the `/fleet/alerts` page: Connectors, Rules, History

   The alert watcher retires.
   - **First merge Paul can see:** a Slack message to the operators'
     channel for a forecast disk on dev.
   - **SMS adapter:** moved to Plan 3 (plan-time call). No Terraform
     grants `sns:Publish` today. SMS needs an IAM change and an SNS SMS
     origination setup, both under the production-infrastructure rule.
     Holding Plan 1 for that would delay the Slack path Paul asked for
     first.
   - **Switch-on:** at its release.
2. **Fleet traffic.** Edge fleet counters, unknown-host counting,
   heartbeat fields, console.db series, the `/fleet/traffic` page, and
   the fleet 5xx and abuse surge rules.
   - **Switch-on:** at its release.
3. **Account and app alerts.** Per-app window object, enforced-only
   refusal counters, edge timing,
   the account and app Alerts tabs, member self-serve email, SMS for
   operators and paid plans, quiet hours and "also send to" (§5.2,
   both off by default; moved here at plan time), and plan caps
   re-routed.
   - **Switch-on:** at its release. New apps get the defaults from
     §7.3.

User-facing copy (pages, messages, email, SMS) goes through copy review
in each plan.

## 12. Provider boundary

| Piece | AWS? |
|---|---|
| Engine | core |
| Slack connector | core |
| Webhook connector | core |
| Email connector | core through Keymail; the SES fallback is an AWS adapter |
| SMS connector | the AWS adapter is SNS SMS; an interface allows Twilio and others later |
| Traffic page and counters | core |
| CloudWatch memory alarm and SNS backstop | AWS adapter, unchanged |

A deployment without AWS loses SMS and the SES email fallback, and
keeps Slack, webhook and Keymail email. Core packages don't import the
AWS SDK.

## 13. Testing

- **Engine:** a table-driven simulation over a timeline of signals
  checks each §6 rule:
  - one fire and one clear
  - grouping
  - flapping
  - daily reminder
  - quiet hours with incident-only breakthrough
- **Disk forecast:**
  - a steady fill fires once
  - a burst then flat does not fire
  - a deletion clears it
- **URL guard:** every refused address class, a DNS answer that changes
  between check and connect (dial to the checked IP), and a redirect.
- **Opt-in:** an unconfirmed email or SMS connector receives nothing.
- **Request budget:** a store-call count for an idle engine pass.
- **Tiles:** the tile state is the incident state (one source).

## 14. Left to the builder

- Table shapes, names, and the incident ID format.
- The Slack block layout, within copy review.
- Histogram bucket boundaries for timing.
- Whether the engine's heartbeat reads share `status.LoadBoxes`' cache.
- The SMS sender ID and origination setup on AWS. This needs scoped
  approval under the production infrastructure rule before it's
  created.
