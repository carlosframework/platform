# Console Protection tab: how much bad traffic the edge catches

Status: revision 2, APPROVED by Paul 2026-10-30 ("Sounds good."). The plan
(`docs/superpowers/plans/2026-10-30-console-protection-tab.md`) refines §3.1
after its review round 1: the hourly protection counters sit on the
host-owner record beside the group tally rather than on `usage.EdgeRow`, so
an owner change erases nothing, and "counting since" is read from each box's
mode entries rather than from `guard_checked`. After plan review round 2
Paul cut the coverage claim altogether (2026-10-30, stopping rule 2): no
"counting since", no partial or not-counted days, no stored modes. The only
evidence is the app's own checked count, and zero checked reads "No
protection counts yet", never "nothing caught". Where this spec's §3.1 and
§4 describe modes, "counting since" or partial days, the plan supersedes
them. Branch
`design-console-protection-tab`. Builder check by Astra on rev 1 (8 points,
all settled as calls in §7).

Builds on the edge request protection design
(`docs/superpowers/specs/2026-10-24-edge-request-protection-design.md`,
"the protection spec" below). Plans 1 (request records, 6e2d9817) and 2
(hard and probe tiers in watch mode, 96564cf3) are merged and live.

## 1. What this is for

Paul, 2026-10-29/30: "I want to know plainly how much bad traffic the WAF is
filtering so that I know it's working!"

Today the only evidence is `watch probe` lines in an app's Logs tab, mixed
with the app's own lines. Nobody can tell from the console whether
protection is on, how much it caught this week, or what the probes were
after. The per-minute records (`kind=minute`, with `block` and `watch`
counts) exist but nothing adds them up.

The tab answers one question first: **is protection working on this app,
and how much did it catch?** Everything else on the page supports that
answer.

Who reads it:
- Paul, as the operator, checking protection works across the flagship.
- An app's owners, checking their app is covered. The framing must
  reassure: "we caught these and they reached nothing" rather than "you
  are under attack".

## 2. Goals, non-goals, anti-goals

Goals:
1. A per-app **Protection** tab in the console showing, for the last 7 days
   (30 days on request): how many requests the edge caught, blocked versus
   only recorded, the share of all the app's requests that was, and
   whether protection is watching or blocking.
2. A breakdown by what the requests were after, in plain words (secret
   files, WordPress, PHP admin tools...), from the catalogue's groups.
3. A platform-wide view for system operators: the same totals across every
   app, so Paul can see protection working on the whole flagship at once.
4. A way from any count to the requests behind it (the Logs tab, filtered
   to protection records).

Non-goals (v1):
- Top paths, top client addresses, top countries. The request records in
  Logs carry them for 7 days; aggregating them needs top-k sketches and is
  a later step.
- Alerts or emails when an app is being probed.
- Any control: turning rules on or off, tenant rules, allow rules, the
  under-attack switch. The protection spec puts those on this tab later
  (§6.2, §5.6); this design leaves room for them but builds none.
- A CLI command. The tab reads a JSON door, so a `carlos` command can
  follow cheaply.
- Rate-limit refusals. *My call (builder check 8):* the stored counters
  cannot tell a refusal from an observe-mode "would have refused" across a
  window, and the plan throttle always enforces, so showing them honestly
  needs its own stored mode. They are about load, not attacks; they get
  their own section once that is fixed.
- Burst-mode rules (the five `probe/admin` rules). *My call (builder
  check 1):* no burst limit exists yet, so today every match of an admin
  path is filed as a watch, and real admins use those paths. They are left
  out of every count on this page until the burst limit ships.

Anti-goals (a failure even if it works):
- **A number that overstates.** A request counted twice (hub and fleet box,
  ingress and backhauled box), or a burst-rule match below its limit
  counted as "caught", makes the page lie in the flattering direction.
- **Zero that means "not counting".** A box that does not count yet, or an
  app whose traffic was served by such a box, must never read as "nothing
  caught".
- **New storage traffic.** No new per-box polling and no new writes per
  request or per flush (house rule: S3 requests cost money).
- **A previous owner's traffic.** A host that changed hands shows the new
  owner only their own counts, as the rate-limit counts already do.
- **Alarm.** Copy that frightens app owners about routine internet noise.

## 3. Where the numbers come from

### 3.1 Counting at the edge

The edge already writes per-host, per-hour counters every 5 minutes into the
box's usage edge day (`usage.EdgeRow` in
`usage/edge/<box>/days/<date>.json`, `internal/usage/edge.go`), and the
rate-limit refusals ride there today (`RateShed`, `RateCeiling`,
`PlanThrottled`). Protection counts ride the same object, so they add no
request.

On `usage.EdgeRow` (per host, per hour), additive and `omitempty` like the
hop and rate counters:
- `guard_block`: requests a protection rule blocked.
- `guard_watch`: requests a protection rule matched and let through.

- `guard_checked`: requests the protection checks ran on. This is the
  page's denominator ("3% of the requests protection checked").

All three are inside `Requests`, never added to it. They are counted by the
rule the guard itself runs by (`internal/edge/edge.go`, where
`newGuardState` is set): only on the first box to see a request, never for
door calls, and never for a request a tunnel delivered, which the hub that
forwarded it already checked. So each request is counted once fleet-wide.
*My call (builder check 2):* the denominator is `guard_checked`, not
`Requests`, because usage metering counts a tunnelled request on both legs
and a share against it would be wrong.

`guard_block` and `guard_watch` count at the moment the edge files a Match
record (`observeRecords`, `internal/edge/reqrecords.go`), whether request
records are on or off (`CARLOS_EDGE_RECORDS=off` stops records, not
counts). Matches of burst-mode rules are not counted (§2).

Counts are never sampled, but they are best effort like every usage
counter: the usage flush does not re-queue a failed write
(`internal/host/usage_loop.go`), so a failed flush loses that 5-minute
window. *My call (builder check 5):* accepted; the copy never says
"exactly".

Per host and owner, per **day** (not per hour, to keep the object small):
the counts by catalogue group, keyed `<tier>/<group>` (`hard/secrets`,
`probe/wordpress`...). The catalogue has 16
groups today. *My call:* the map holds at most 32 keys, and anything past
that counts under `other`, so a future tier cannot grow it without bound.
*My call:* this sits on `usage.EdgeDay` as a host-keyed map beside `hours`,
not on the hourly row, because 24 copies of a group map per host would
multiply the object's size.

Ownership (builder check 3):
- On the hourly row, `SetOwner` resets all three protection counters when
  the owner changes, as it does the rate-limit counters. Because the share
  uses `guard_checked`, never `Requests`, no previous owner's traffic shows.
- *My call:* the daily group map is keyed by host, account and app
  together, so a transfer starts a new entry and erases nothing. Each owner
  reads only their own entry, and its total matches their hourly rows.

Per box, per hour: the set of protection modes the box ran in that hour
(`watch`, `block`, `off` or `catalogue`, from `CARLOS_EDGE_PROTECT`,
`internal/edge/guard.go`; a restart mid-hour can add a second). This gives
the headline its "watching" or "blocking".

"Nothing caught" versus "not counting" (builder check 4): an app is counted
from the first hour any box wrote `guard_checked` for it ("counting
since"). *My call:* that first hour, and its day, are marked partial,
because the box may have switched binaries inside it. After that, an hour
where the app had traffic but `guard_checked` is zero on every box is shown
as not counted rather than as nothing caught. A partial window says so on
the page.

### 3.2 Reading in the console

The console sums the app's rows (matching account and app, as
`rateLimitCounts` does in `internal/console/apiinstances_ratelimit.go`)
over every box's edge days in the window.

Windows (builder check 7): *my call:* whole UTC days, the last 7 (or 30)
including today, so the hourly totals, the bars and the daily group map
all cover the same days. The page says "since <date>", not "in the last
168 hours".

Which boxes: every box that writes edge days, including fleet boxes under
their status prefix. Builder check 6 found that nothing in the console
reads fleet edge days today: the economics sweep reads only the root
`usage/edge/` prefix (`internal/console/economicspass.go`), and the cache
recognises fleet metrics paths but not fleet edge-day paths
(`internal/console/usagedays.go`). The builder adds fleet edge days to the
shared reader and the cache, and `rateLimitCounts` moves onto the same
reader so the two never disagree about which boxes exist.

Reads go through the settled-day cache (`internal/console/usagedays.go`):
a settled day is read once and kept for 6 hours. The hourly economics pass
fills it for root boxes in the current month only, so it helps but is not
relied on.

### 3.3 Request budget

- Writes: none added. Counters ride the existing 5-minute conditional put.
- Reads (restated after builder check 6): a cold 7-day view reads up to 8
  edge days per metering box, root and fleet; with the cache warm, 2 per
  box (today and yesterday). A cold 30-day view reads up to 31 per box. At
  about a dozen boxes that is a few hundred GETs at most, a fraction of a
  cent, and no background polling is added. The operator view reads the
  same objects, since every app's rows are in them.
- Object size: three integers per host-hour with traffic, one group map per
  host-day, and one mode per box-hour. The builder measures the largest
  flagship edge day before and after on a test fixture shaped like it, and
  the result must stay well under `usageDayReadCap` and
  `usageDayCacheMaxBody` (1 MiB).

## 4. What the tab shows

All wording below is indicative. Every string goes through copy review
before it is written into a template (house rule), in the house voice: no
em dashes, plain words, reassuring.

The tab sits in the app nav between Analytics and Activity, labelled
**Protection**. App members who can see Logs can see it.

1. **The headline.** One sentence that answers the question.
   - Watching: "In the last 7 days, 1,284 requests to this app looked like
     attacks. Protection is recording them and letting them through while
     we check it never stops a real visitor."
   - Blocking: "In the last 7 days, protection blocked 1,284 requests to
     this app."
   - With the share beside it: "That's 3% of the 41,200 requests
     protection checked."
   - Nothing caught: "Nothing in the last 7 days looked like an attack."
   - Not counting: "Protection counts started on 4 November." Or, when part
     of the window was served by boxes that do not count: "Some of this
     app's traffic was served before counting started, so the real number
     may be higher."
2. **Day by day.** A bar per day of caught requests, blocked and recorded
   shown apart. Plain numbers on hover or beneath.
3. **What they were after.** A short table by catalogue group, largest
   first, with a plain name for each group ("Secret files such as .env and
   .git", "WordPress logins and admin pages", "PHP admin tools", "Database
   dumps"...) and its count. The group names are copy, kept beside the
   catalogue so a new group cannot ship without one.
4. **See the requests.** A link to the Logs tab filtered to protection
   records. If Logs cannot filter by record kind today, the builder adds
   that filter.

Window: 7 days by default, with a 30-day choice, as whole UTC days
(§3.2). *My call:* no custom ranges in v1.

### 4.1 Operator view

System operators (`CARLOS_SYSTEM_OPERATORS`) get the same headline,
day-by-day bars and group table for every app at once, plus a table of
apps sorted by caught requests (account, app, caught, blocked, share of
its requests). *My call:* it lives as a section of the existing operator
pages (`/fleet/economics` neighbourhood) rather than a new top-level page;
the builder picks the exact spot. It reads the same objects as the per-app
view.

### 4.2 The JSON door

The tab renders from one JSON endpoint per app (and one for the operator
view) returning the window's totals, per-day rows, group counts, the
modes seen, `counting_since`, and which days are partial or not counted. The page
and any later CLI command read the same answer.

## 5. Constraints

- **Provider-neutral.** Everything goes through `release.Store`. No AWS
  service is touched beyond the existing store.
- **Census.** The edge day gains fields the agent writes and the console
  reads. Run `make census-card`; the reviewer decides the census classes
  (AGENTS.md, "The census: the reviewer decides").
- **Old boxes and old objects.** A day object written before these fields
  parses with them zero and no mode, and reads as "not counting". An older
  binary reading a new object ignores the new fields.
- **No tenant names** in code, fixtures, copy or docs.
- **Rollout:** dev boxes, dev console, check, flagship boxes, flagship
  console. Counts start from the roll, so the tab's first week will show
  "counting started on".

## 6. Left to the builder

- Field names and the exact JSON shape of the door.
- Where the group plain names live (catalogue file or a console table), as
  long as a group without a name fails a test.
- The chart drawing, within the console's existing look (match the
  Analytics tab).
- How the Logs filter link is expressed.
- The exact spot of the operator section.

## 7. Builder check (Astra, rev 1) and what it changed

Astra read rev 1 as a builder (`gpt-6-astra`, high effort) and raised
eight points. The code citations were checked and held. What rev 2 does
with each:

1. No burst limit exists, so burst rules file a watch for every admin-path
   request. Burst rules are left out of every count (§2).
2. Usage metering counts a tunnelled request on both legs. The share uses
   a new `guard_checked` counter, counted by the guard's own rule (§3.1).
3. The share could expose a previous owner's traffic, and resetting a
   daily group map on transfer would erase a day. `guard_checked` resets
   with the owner; the group map is keyed by owner (§3.1).
4. One mode per hour cannot certify a mid-hour upgrade. "Counting since"
   comes from `guard_checked`, and the first hour and day are marked
   partial (§3.1).
5. A failed usage flush loses its window. Accepted as best effort; the
   copy never says "exactly" (§3.1).
6. The console reads no fleet edge days today, and the economics pass
   warms the cache for root boxes in the current month only. The read
   budget is restated for cold views, and fleet edge days join the shared
   reader (§3.2, §3.3).
7. Rolling windows cannot match a daily group map. Windows are whole UTC
   days (§3.2).
8. Rate-limit counters cannot separate observe from enforce, and the plan
   throttle always enforces. Rate limits leave v1 (§2).

This was review round 1 of at most three (AGENTS.md stopping rules).
