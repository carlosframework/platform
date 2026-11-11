# Linked deployments: publish an app from a home deployment through Carloku

Status: design, 2026-11-10, rev 3 (rev 2 after a Fable 5.2 builder check; rev 3 corrects storage
and routing details found while planning slice 1). Branch `design-linked-deployments`.
Brainstormed with Paul in session on 2026-11-10; his answers are marked
as his, and everything else is marked as the designer's call.

## 1. Why

Some people run their own CARLOS deployment at home, for example on a
Raspberry Pi on their tailnet. Its apps are reachable only from the
tailnet. The same person usually also has a Carloku account.

Sometimes one of those home apps needs to be public:

- a personal blog;
- a small personal app shared with family by link;
- a demo shown at a conference talk.

Today the options are to move the app to Carloku, to make the Pi a box in
a Carloku BYO fleet (which takes it away from the home deployment and
needs an S3 bucket), or to work around the platform with Tailscale Funnel
or cloudflared, which skips Carloku's edge.

Paul's reasons for keeping these apps at home, all three of which count:
the Pi is already paid for; the data stays in the house; and "this runs on
a Pi in my house, behind Carloku" is a CARLOS story worth telling on stage.
So linking and publishing must be easy enough to demo live: a command or
two, not a runbook.

## 2. What it is

A self-hosted CARLOS deployment can **link** to a Carloku account. The
linked deployment is a peer of the account, not a fleet: Carloku knows it
exists and serves chosen apps for it, and has no other control over it.

The home deployment then **publishes** individual apps. A published app
gets a public link that works exactly as if the app were hosted on
Carloku (Paul: "a link anyone could follow ... as if I had hosted the app
on carloku.com, but actually the app is running in my house"):

- a hostname under the account, as a Carloku app would get;
- HTTPS, with TLS ending at the Carloku hub;
- Carloku's edge protection, rate limits and plan throttle;
- traffic analytics and usage metering, counted against the account's
  plan like any Carloku app;
- custom domains, attached as on any Carloku app;
- WebSockets.

Everything else stays with the home console: deploys, secrets, data,
logs, instances and boxes.

Two kinds of published app behave differently:

- **Dynamic apps** (anything with instances) are served from the home
  deployment through a tunnel that the home deployment dials out to the
  hub. When home is unreachable, visitors get a clear "this app runs at
  home and home is offline right now" page from Carloku, not a bare error.
- **Static sites** are copied to Carloku on each deploy, and Carloku serves
  the copy. They stay up when the Pi is off. The home deployment is still
  the source of truth: nothing on Carloku changes until home publishes a
  new release.

The design is provider-neutral and symmetric: any CARLOS deployment can be
the serving side. Carloku is the common case and the one this document
names.

## 3. Goals, non-goals, anti-goals

### Goals

1. Link a home deployment to a Carloku account in one command plus one
   browser approval.
2. Publish and unpublish one app with one command each. Unpublishing stops
   the public link within one hub reload after the serving console records
   it, and the home side stops serving it before that (§6.3).
3. A published app looks to a visitor like a Carloku app: hostname, TLS,
   protection, custom domain, WebSockets.
4. A published static site keeps serving while home is offline.
5. A published dynamic app shows a clear offline page while home is
   offline.
6. The Carloku console shows that the linked deployment exists, whether it
   is reachable right now, and which apps Carloku serves for it (Paul: "I
   want to see that it exists, and what apps that we're serving on its
   behalf"). Nothing more is managed there except unlinking.

### Non-goals (v1)

- **Fallback to a standby copy on Carloku.** Paul ruled this out: for a
  demo he will give the audience a second link to a copy deployed on
  Carloku proper.
- **Syncing a dynamic app's data to Carloku.** The data stays at home.
- **Access control on published apps.** Anyone with the link can use
  them, as on Carloku today.
- **Making the home deployment a fleet**, or letting Carloku place,
  deploy, start or stop anything at home.
- **#486 internal apps** (a public/internal flag inside one deployment).
  This design does not need it: a home deployment that is tailnet-only
  stays tailnet-only, and publishing is a separate, per-app grant to the
  link.
- Several home deployments serving one published app, or one home app
  published to two Carloku accounts.

### Anti-goals (failure even if everything else works)

1. **Carloku reaches anything at home other than published apps.** Not
   the tailnet, not unpublished apps, not the home console, not the
   instances' sockets for other apps, not the store. A compromised or
   misbehaving hub must still be unable to reach an unpublished app; this
   is enforced at home, not only at the hub (§6.3).
2. **Carloku gains control over the home deployment.** No deploys,
   secrets, exec, runs, store access or config delivery flow from Carloku
   to home.
3. **A link or publication outlives its revocation.** Unlink and unpublish
   take effect promptly on both sides.
4. **New per-box object-store polling** on either deployment. Publication
   state flows through console APIs, not new bucket polls (see the S3
   request cost rule in AGENTS.md and the platform's request meter).

## 4. Words

- **Serving deployment**: the deployment that owns the public front door,
  here Carloku. Its hub is the console's edge box that terminates
  tunnels (the "hub" in the fleet public routes spec).
- **Home deployment**: the self-hosted deployment that runs the app.
- **Link**: a record on the serving console binding one home deployment
  to one account, plus the credential the home deployment holds.
- **Publication**: a record on the serving console saying "serve this
  home app at this hostname for this link".
- **Linked app**: the app record a publication creates in the serving
  account (§6.0). It is how every existing app surface sees a publication.

## 5. User flows

### 5.1 Link

On the home deployment (Paul's Pi), an operator runs:

    carlos link create --to https://console.carloku.com

The home console starts the serving console's existing device-code flow
(`/auth/cli/start`, `/auth/cli/poll`, approval at `/auth/cli` with passkey
step-up; `internal/console/authcli.go`). The CLI prints the approval link.
In the browser the person signs in to Carloku, chooses the account and
sees what they are approving: the home deployment's name, and that it will
be able to publish apps under this account. Approval mints a **link
credential** (§6.1) and returns it to the home console, which stores it.
The plaintext credential is shown to nobody.

Designer's call: approval needs an account role that can create apps, the
same role `carlos deploy` of a new app needs today.

The home deployment's name defaults to its console's `consoleName()`
and can be set with `--name`. It is shown on both consoles.

### 5.2 Publish

    carlos link publish <app>              # platform hostname
    carlos link publish <app> --name blog  # choose the label

The home console checks the app exists and is the operator's to publish,
then calls the serving console with the link credential. The serving
console checks the account's plan caps and that the hostname is free,
records the publication, and returns the public URL. The CLI prints it.

Publishing creates a linked app (§6.0) named `<name>` in the account.
Its hostname is the platform name any Carloku app of that name gets,
minted by the same code from the same namespace. Designer's call:
a name already used by a Carloku app in the account (or by another
publication) is refused, not shadowed. Paul's demo app already exists on
Carloku, so its home copy gets a different name.

Custom domains attach with the existing `carlos domains` commands on the
serving side, naming the linked app. They work because the linked app is a
real app record.

### 5.3 Unpublish and unlink

    carlos link unpublish <app>
    carlos link remove

Both work from the home side. Carloku's console also offers **Unlink** on
the linked deployment's card, for the case where the Pi is lost or
dead. Unlinking deletes every publication of that link, revokes the
credential, and drops the tunnel. A static copy is deleted with its
publication.

`carlos link status` on the home side shows the link, the tunnel state and
each publication with its public URL.

### 5.4 What Carloku shows

The account's Fleet tab gets a **Linked deployments** section beside
fleets (`assembleAccountFleet`, `internal/console/accountfleet.go`). Each
linked deployment shows:

- its name, and when it was linked and by whom;
- reachable now or not, and when it was last seen;
- its published apps, each with its public URL and kind (static or
  dynamic);
- an Unlink action.

Published apps also appear in the account's app list, marked as served
from the linked deployment, so analytics, protection and usage views work
for them as for any app. They have no deploy, secrets, instances or logs
views on Carloku. Those live at home.

`carlos links ls --account <acct>` gives the same on the CLI.

## 6. How it works

### 6.0 A publication is an app record

Designer's call, settling the builder check's first question. A
publication creates an ordinary app row in the serving console's `apps`
table (app records live there, not in the bucket), marked **linked** with
the link it belongs to. The record is
what lets every existing app surface treat it as an app: the app list,
analytics, protection, usage, the app cap, name collisions and
`carlos domains`, with no second source of truth.

Every path that acts on an app's code or config must refuse a linked app
with a clear message saying the app is managed by its home deployment:
deploy, promote, secrets, env, instances, runs, exec, logs, db, moves,
regions and replicas. Builder to enumerate these from the CLI registry and
the console's app API, and to guard them in one place (a single
"is this app linked?" check consulted by each), with a test that walks
the registry and fails on any app-acting command that does not consult
it.

Unpublishing or unlinking deletes the linked app record, and with it any
static release and custom-domain attachments.

### 6.1 The link credential

A new credential kind on the serving console, minted only by link
approval. It is bound to one account and one link record and carries no
user's authority. It can:

- create, update and delete publications for its own link;
- upload static releases for its own static publications;
- dial the tunnel (§6.2) as its own link's channels.

It cannot do anything else: no account APIs, no store door, no replica
coordinator, no runs, no fleet APIs. The store door's and the fleet APIs'
existing identity checks must refuse it.

The device-code flow today yields only user-scoped tokens: approval
records the user (`ApproveCLIAuth`) and the token is minted when the CLI
polls (`internal/console/authstore.go:505-507`). Builder's choice whether
link approval is a new flow kind on the same endpoints or a separate
endpoint pair, provided the approval page names the link and the account.

Rotation and revocation: `carlos link rotate` from home; unlink revokes.
Both cut any connected tunnel at once. Fleet box detach already cuts a
channel; fleet rotation deliberately does not
(`internal/edge/tunnel.go:375-389`), so link rotation must call
`CloseChannel` itself, because a rotation here is the response to a
leaked credential.

### 6.2 Dynamic apps: the tunnel

Reuse the fleet tunnel unchanged on the wire: `GET /register` with
`Upgrade: carlos-tunnel/1`, inverted HTTP/2, WebSocket upgrades carried
(#471, `internal/tunnelclient`).

**Channel names must not be confusable with fleet channels.** Fleet names
are any `ValidTunnelName` with no reserved words
(`internal/registry/fleets.go:232`), and three places take a channel's
first segment as a fleet: `VerifyDynamic` (`tunnel.go:345`), the store
door (`storedoor.go:181-182`) and `ConnectedOfFleet`'s prefix match
(`tunnel.go:452`). Link channels therefore use a form no fleet name can
take (a prefix outside the fleet name alphabet, or a reserved name that
fleet creation refuses; builder's choice), and each of those three places
must refuse a link channel explicitly. A test proves a link credential is
refused by the store door, the replica coordinator and the fleet APIs.

**Where the hub learns about links and publications.** As for fleets:
the serving console writes link credential hashes and publication rows
straight into the hub's registry (as `internal/console/fleets.go:259`
does for fleet rows), and the hub's reload picks them up (`edge.go:969`).
No new hub pass reads the console database, and no new bucket polling.

**Routing.** A forward row (`Kind` forward) whose placement is
`link/<link id>` instead of `fleet/<fleet>`. Rev 3, from planning: this
keeps everything forward rows already get on the hub (TLS for exact
registry hosts, backhaul from other edges, metering, protection, the
page and asset cache exclusions) with no new plumbing. The hub's forward
retirement pass must skip link placements, since no bucket record names
them. The publication's name on the serving side is the linked app's
name, and that is the value the hub puts in the publication header. Eligibility is judged at reload, as
fleet rows are through `FleetArmVerdict`
(`internal/edge/fleetforward.go:31-57`, `edge.go:1043`): the row's account
must own the link. Only the channel choice happens per request. One
verdict function serves both fleet and link rows.

**Home shapes in scope for v1.** Designer's call: a home deployment whose
console and serving edge run on the same machine and share a registry,
which is the Pi. The link credential and the published set reach the
edge through that registry, so publishing takes effect without a
restart. A box's tunnel today is one loop configured from environment at
agent start (`internal/host/tunnel_client.go:35`); the link adds a second,
registry-driven loop beside it, started and stopped as the link comes
and goes. Rev 3, from planning: one box per link. The first home box whose
agent sees the link claims it (one conditional registry update), and only
that box dials. A box that is itself a fleet box of another hub never
claims. A request for a published app that the claiming box does not
serve gets a clear error from the home side. Wider shapes are a
follow-up.

Client address: the home app sees the visitor's address in the usual
forwarded headers, as fleet apps do (see #476).

### 6.3 Home-side enforcement

Home enforces **by published app, not by host**. Designer's call,
because custom domains are attached on the serving side and the home
console never learns them, and having Carloku tell home which hosts to
trust would be trust flowing the wrong way.

- On every request down a link channel, the hub names the publication it
  is serving in a header it sets and always strips from client requests,
  as #471 does for its hub marker.
- The home box's link handler maps that publication to a home app using
  its own published set, read from its own registry. It serves that app's
  instances whatever the Host header says, and refuses anything that
  names no currently published app, without touching an instance.
- Unpublishing removes the app from the home set before the home console
  calls the serving console.

The link handler is new and separate from the fleet tunnel handler,
which serves the box's whole edge (`internal/host/agent.go:1257`). It
reaches published apps' instances and nothing else: not the devbox
listener, not admin or health endpoints, not other apps. This is the
guard for anti-goal 1. Its test drives the real handler, through real
wiring, with an unpublished app, an unknown publication, a missing
header, and a client-supplied header.

### 6.4 Offline page

When no home box for the publication is connected, the hub answers with a
Carloku-rendered page saying the app runs at home and home is offline
right now, with status 503 and `Retry-After`. Today this case gives the
plain text "fleet unreachable: no connected box" (`errFleetDark`,
`internal/edge/edge.go`). The page's copy goes through copy review; fleet
apps keep their current answer unless the copy review rules otherwise.

### 6.5 Static sites: the copy

When the home deployment deploys a release of a published static app,
the home console uploads the built release to the serving console with
the link credential. The serving console stores it as an ordinary static
release of the linked app (§6.0), under the app's own key, and promotes
it. From there it is placed and served exactly as any Carloku static site
is, on any edge box, with the edge page cache and asset cache. It does
not go through the hub. Publishing a static
app uploads its current release straight away.

The serving side checks the upload as it checks any static release
(size limits, plan caps, `_headers` rules) and refuses anything else. A
static publication never opens a tunnel.

If the upload fails, the home deploy still succeeds at home and reports
that the public copy is behind. `carlos link status` shows which release
each static publication serves.

### 6.6 Caching for dynamic apps

The edge page cache and asset cache skip forward rows today
(`edge.go`, `!up.route.IsForward()`; `internal/edge/assetcatch.go`).
For v1, linked dynamic apps keep that behaviour: every request goes home.
Designer's call, because both caches take inputs (release manifests,
asset declarations) that a linked app does not have on the serving side,
and the freshness rules for those caches took several spec rounds to get
right. Caching for linked dynamic apps, including serving a stale page
while home is offline, is a follow-up design.

### 6.7 Plans, caps and metering

A publication counts as an app against the account's app cap. Its
requests and bytes count as usage, as today's forward rows already do
(`usagemeter.go`). A static copy counts against storage like any static
release. Plan throttle and lapse apply as for any app.

### 6.8 The hub, and rolls

Linked dynamic apps are served on the hub only, as fleet apps are
(fleet public routes spec §4.10); other boxes backhaul to it. A hub
restart drops every link tunnel, and the tunnels redial when it is back.
Designer's call: v1 accepts this, for the same reason fleet apps do, and
visitors see the offline page (§6.4) for those seconds. Fitting links into
region HA is a follow-up. Static copies are unaffected (§6.5).

### 6.9 Versions

The serving console and hub need a release with link support. The home
deployment needs one too. A home deployment on an older release cannot
link; the serving console refuses an unknown client cleanly. Builder sets
the floor.

## 7. Delivery order

Designer's call, following "something Paul can see lands first":

1. **Link and dynamic publish.** Link credential, device-code approval,
   link channels on the hub, publication records and routing, home-side
   enforcement, offline page, the Linked deployments section, the CLI.
   Witness: an app on a home box behind NAT is reachable at its public
   URL from outside the tailnet, an unpublished app on the same box is
   not, and pulling the box's network gives the offline page.
2. **Static copies.** Upload on deploy, serving from the copy. Witness:
   a static site published from home keeps serving with home switched
   off.
3. **Custom domains** on publications, if they do not fall out of slice
   1 through the existing alias pass.

Caching for linked dynamic apps (§6.6) is a separate design after these.

## 8. Left to the builder

- New flow kind or new endpoints for link approval (§6.1).
- New route kind or forward row with a link owner (§6.2).
- Channel naming, within the constraints in §6.2.
- The list of app-acting paths a linked app refuses, and the one guard
  they all consult (§6.0).
- Schema for link and publication records on the serving console.
- How the home console stores the link credential (it must not be
  readable by apps).
- The version floor (§6.9).
- CLI flag names beyond those shown, following the CLI registry's
  conventions.

## 9. Copy

User-facing strings (CLI output and refusals, the approval page, the
Linked deployments section, the offline page) go through copy review
before they are written, per AGENTS.md. Neutral names only in examples.
