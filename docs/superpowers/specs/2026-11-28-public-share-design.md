# Public shares: `carlos share`

Status: design, 2026-11-28, rev 3.1, **reviewed: round 3 READY AFTER FIXES**, fixes applied. Discussion: amadan #1464. Branch
`public-share`, cut from `origin/main` at e210550b1. Asked for by Paul on
2026-11-28 ("the platform should encourage this kind of thing"), relayed
by the agent manager. Everything not quoted from him is marked as the
designer's call. Review budget: AGENTS.md stopping rules, at most three
rounds.

- **Rev 1** (f1b2cb82), Codex round 1 (`CODEX-FINDINGS-public-share-R1.md`):
  NOT READY, 3 P1 and 5 P2. The serving approach and the reading of the
  credential rule were confirmed. **Rev 2** answers all eight; §12 maps
  each. The P1s were: the limits were not atomic with plans off; the hub's
  link sightings cannot judge liveness; and self-unlink could not revoke
  while the registry was down. Rev 2 enforces both limits inside one SQL
  statement each, replaces hub sightings with a CLI heartbeat to the
  console, and records a share's revocation before any registry write.
- **Rev 2** (3b98b6a0), Codex round 2 (`CODEX-FINDINGS-public-share-R2.md`):
  NOT READY, 2 P1 and 3 P2. R1-1, R1-4, R1-6, R1-7 and R1-8 resolved.
  **Stopping rule 2 fired**: R2-1 is a second P1 in R1-2's family
  (liveness evidence used to authorize termination), and R2-3 and R2-4 are
  second-round findings in R1-3's (truthful termination guarantees) and
  R1-5's (request accounting). No third fix is written in those families;
  §10 Q4 to Q6 put the choice to Paul. **Rev 2.1** applies only the two
  findings outside them: R2-2 (a share is bound to its mint-time name) and
  R2-5 (self-unlink answers 204). §12 maps each.
- **Rev 3** applies Paul's rulings of 2026-11-28 on #1464 (§10): the
  heartbeat-based ending is **cut** (Q4 a), so no liveness evidence ends a
  share any more; the stop guarantee is stated in its weaker form (Q5);
  the numeric request budget is dropped (Q6); the lifetime is **8 hours**
  everywhere. The rest was ruled as proposed.

Line citations are to `origin/main` at e210550b1.

Authorities, all merged: the linked deployments design
(`2026-11-10-linked-deployments-design.md`, built in 01d6ca782, first
released in v0.34.46), the tunnel WebSockets design
(`2026-10-30-tunnel-websockets-design.md`, #471), the devbox design
(`2026-10-30-devbox-mode-design.md`, whose §5.6 `share` is tailnet-only),
and the hub HA design (`2026-11-25-hub-ha-design.md`, approved, not built).

## 1. Why

A member has a server running on their own computer, such as a dev server,
a demo, or a webhook receiver, and wants a link anyone on the internet can
open. Today the platform offers three relatives of that, none of which fit:

| Feature | Why it is not this |
|---|---|
| Fleet tunnel hub | Carries a whole box of an account's fleet; an owner mints its token with `carlos fleets add-box`. |
| Linked deployments (`carlos link`) | Needs a whole CARLOS deployment at home, plus a browser approval. |
| `carlos devbox share` | Tailnet only. Public sharing is a non-goal there. |

Members get around this with ngrok, cloudflared or Tailscale Funnel, which
skip Carloku's edge. Eleven ran its own gateway for the same job
(`lchat try`, relay mode), and is the first consumer of the later,
app-brokered slice (§9).

## 2. What it is (slice 1)

    carlos share 3000

The command prints a public HTTPS link and keeps running. Anyone with the
link reaches the member's server on `127.0.0.1:3000`, through Carloku's
hub, with nothing listening on the member's machine but that server. Ctrl-C
ends the share, and the link stops working.

- The link is a hostname under the account's own apps domain,
  `<name>.<sqid>.<apps domain>`, shown as `<name>.<subdomain>.<apps
  domain>` when the account has a subdomain. It is the hostname an app
  called `<name>` would get.
- The member's machine only dials out: the CLI opens the existing
  `carlos-tunnel/1` channel to the hub. WebSockets are carried (#471).
- It is signed in as the member: the CLI's `carlos login` session asks
  the console for the share. Nothing new to install, approve or configure.
- It is bounded: a lifetime cap, a per-account limit on live shares, the
  person's daily create budget, the account's running-things cap, the
  edge's rate limits and protection, and several kill switches (§6.5).

### 2.1 How: a share is a one-app link whose home is the CLI

Designer's call, and the core of the design. A linked deployment already
does everything a share needs on the serving side: a credential bound to
one account and one link (`links_store.go:124`), a channel name no fleet
can take (`registry/links.go:53`), a forward row on the hub placed on the
link (`apilinks.go:136`), the hub's link verdict (`edge/fleetforward.go:134`),
a proxy that resolves the channel per request and answers the offline page
when it is down (`edge/linkforward.go`, `edge/linkoffline.go`), a linked
app record that every app surface understands and every app-acting path
refuses (`linkedpolicy.go`), the publish door's name, cap and collision
checks (`apilinks.go:197`), and unlink, which revokes the credential,
closes the channel and deletes the app row (`accountlinks.go:316`).

So a share is a **link of kind `share`** that may hold **one**
publication, and whose "home" is the `carlos share` process itself. The
new parts are small:

1. a person-only console door that mints a share link (§4.1);
2. a sweep that ends shares (§4.4);
3. the CLI verb, which dials with `internal/tunnelclient` and proxies to
   the local target (§4.2).

**The hub is not changed.** No file under `internal/edge`, `internal/host`
or `internal/registry` changes in slice 1. A share is a link to the hub.

## 3. Goals, non-goals, anti-goals

### Goals

1. One command, signed in as the member, prints a working public HTTPS
   link to a local port or Unix socket.
2. Outbound only: nothing on the member's machine listens for the public.
3. Ending is prompt when the parts are up: Ctrl-C stops serving at once,
   and the lifetime, an owner's unlink, an operator's stop and the
   deployment switch each revoke the share on the console, after which
   serving stops as §6.5 states (R3-1: no unconditional deadline).
4. Abuse is bounded by limits that already exist, plus one new one (live
   shares per account).

### Non-goals (slice 1)

- Stable or reserved names that survive the process. A share's name lives
  as long as the share.
- Custom domains on a share. The linked policy already refuses them.
- Access control on a share. Anyone with the link can open it.
- The app-brokered form, where an app mints channel credentials for
  processes it trusts (§9). Eleven needs that form, not this one.
- A console section of its own for shares (§8, P3 list).
- Sharing a folder. `carlos deploy` of a static site already does that.

### Anti-goals (failure even if everything else works)

1. **Public traffic reaches anything on the member's machine other than
   the one target they named.** The CLI proxies to exactly that loopback
   address or socket and nothing else (§4.2).
2. **The share credential reaches anything other than its own link's doors
   and its own channel.** It is a link credential (`PrincipalLink`): every
   other gate already refuses it, and the store door, fleet verification
   and `ConnectedOfFleet` refuse link channel names
   (`edge/storedoor.go:183`, `edge/tunnel.go:429-466`, `tunnel.go:689`).
   A share link additionally may not publish a second app (§4.3).
3. **A share serves a hostname other than its one platform name.** No
   custom domain, no wildcard, no catch-all, no second publication.
4. **A share outlives the end of its process, its lifetime, its creator's
   membership, an owner's unlink, an operator's stop, or the deployment
   switch**, beyond the bounds in §6.5.
5. **New object-store polling.** Nothing here polls. A share's start and
   end cost the same few requests a link publication's do, and no more
   (§6.7).

## 4. How it works

### 4.1 The share door

`POST /api/cli/shares/{account}` with `{"name": "<optional>"}`, `kindCLI`
with `Allow: svcrole.Set{}`, so people only: a service credential, an app's
instance token and every other credential kind are refused, as at every
other person-only door (`closedDoors`, `svcroutes_test.go:112`).

It refuses, in this order, each with its own copy:

1. shares are switched off on this deployment (§5);
2. the console has no apps domain or no tunnel host, or has host claims on
   (`refuseLinkedHostClaim`, `apilinks.go:113`), since a share is a linked
   app;
3. the caller is not an owner or member of the account (`linkRoleCreates`,
   `links_store.go:102`: the role creating an app needs);
4. the person's create budget is spent (`allowAppCreate`,
   `svcprincipal.go:736`, keyed on the person, so a new share link brings
   no fresh budget);
5. the account already has its live-share limit (§5).

It then mints, in one transaction, a links row with `kind = 'share'`,
`expires_at = now + lifetime` and `share_name`, and its
credential: a `cli_tokens` row of kind `link` whose `expires_at` is the
same instant (today's link rows carry 0, `links_store.go:146`).

**The limit is enforced by the insert itself** (rev 2, R1-1). The links
row is written by one statement, `INSERT INTO links (...) SELECT ... WHERE
(SELECT COUNT(*) FROM links WHERE account_id = ? AND kind = 'share' AND
revoked_at = 0) < ?`, and no row inserted means refusal 5. A share link
counts from its mint, published or not, until it is revoked. SQLite runs
one statement atomically, so no lock is needed and the check holds with
or without a plan catalog (`planLock` is a no-op without one,
`plancaps.go:247`). The credential row is written after it in the same
transaction, so a refused insert mints nothing. Test: N concurrent mints
on a console with no plan catalog leave exactly the limit's worth of
links.

It starts the first channel sync (`firstLinkSync`) and answers:

    {"link_id", "token", "tunnel_url", "channel", "expires_at", "name"}

`name` is the requested name, normalised and checked with
`release.ValidApp`, or a minted `share-<6 lowercase letters and digits>`.
The name is only checked for shape here; the publish (§4.3) is where it is
claimed, with app create's collision, reserved-name and cap checks. The
links row stores it (`share_name`), and it is the only name the share's
credential can ever publish (rev 2.1, R2-2). The
token is sent once, in this answer, over TLS to the person's own CLI, which
keeps it in memory only (§4.2).

The link's `name` (what the Fleet tab and `carlos links ls` show) is the
share's name, and `created_by` is the person. Designer's call: shares show
on the Fleet tab's Linked deployments card for slice 1, which is what gives
an owner the Unlink kill switch with no new console UI. A section of their
own is a follow-up (§8). The strings those existing surfaces show for a
link would misdirect for a share ("managed by its home deployment",
"Runs at home", LD-C11, LD-C25), so for a share link they show
share-specific strings in the same places and layouts: the linked-app
refusal names the share and the person, and the card's kind chip says
the app runs on a person's computer. Copy review covers them with the
rest.

**Not a credential minting a credential.** A person's sign-in mints this,
as a person's sign-in already mints instance tokens and door keys. The rule
in AGENTS.md is about service credentials. The door's pattern goes in both
`closedDoors` and `mintDoors` (`svcroutes_test.go:96,112`; rev 2, R1-8), so
`TestNoRoleReachesAMintFleetOrPolicyDoor` pins that no role reaches it,
and what it mints is a link credential, which reaches no mint door.
Nothing here widens the platform-door exception.

### 4.2 The CLI

    carlos share <port | host:port | socket> [--account <account>] [--name <name>]

1. **Target.** A bare port means `127.0.0.1:<port>`. `localhost:<port>`,
   `127.0.0.1:<port>` and `[::1]:<port>` are accepted. An argument
   containing `/` is a Unix socket path. Anything else is refused:
   designer's call, so a share cannot point the public at another machine
   on the member's network. The target is not probed before sharing; a
   target that refuses gets the visitor a 502 and the member a line on
   stderr.
2. **Mint.** `POST /api/cli/shares/{account}` through the session's
   console (`resolveMode`, refusing direct bucket mode as `linkSession`
   does). Account resolution is the CLI's usual: `--account`, else the
   person's only account.
3. **Dial.** `tunnelclient.Loop` with the answer's URL, channel and token
   (`tunnelclient.go:60`). The first dial may meet a hub that has not
   reloaded the new channel yet; the loop's backoff (250 ms to 2 s) covers
   it. If no connection is up within 30 s the CLI ends the share (step 6)
   and says so.
4. **Publish.** Once connected, the CLI publishes the share's one app with
   the share credential: `POST /api/link/publications {"app": name}`, the
   existing door, so the name, cap, reserved-name and collision checks are
   the publish door's own (`apilinks.go:197-305`). Publishing after the
   connection is up means a first visitor never sees the offline page.
5. **Serve.** It prints the link (§7) and serves every request the channel
   carries with one handler:
   - it requires exactly one `Carlos-Link-App` header equal to the share's
     name (`tunnelclient.LinkAppHeader`), else 404 without touching the
     target, as the home side's link handler does;
   - it removes that header and proxies the request to the target with
     `httputil.ReverseProxy`, keeping the `Host` the hub sent and the
     forwarded headers the hub set, and carrying upgrades;
   - it reaches the target and nothing else: no other path, port, host or
     handler is served.
   Connection state changes print one line on stderr ("Reconnecting",
   "Connected again").
6. **Status check** (R1-7; rev 3, Paul's Q4 ruling). Once a minute, and
   never more often however often the loop redials (R2-4), the CLI calls
   `GET /api/link` with the share credential. A 401 means the share was
   ended elsewhere (an owner, an operator, the sweep, expiry): the CLI
   stops the loop and exits with its own line. Any other failure is
   retried at the next check. The answer only tells the CLI; the console
   records nothing and nothing is ever ended for a missed check.
   `tunnelclient.Loop` is not changed.
7. **End.** On Ctrl-C, SIGTERM, a failed dial window or a 401, the CLI
   cancels the loop first, so nothing serves the target any longer, then
   calls `DELETE /api/link` with the share credential (the existing
   self-unlink) and exits. Its answers:
   - 204: revoked, and the hub registry has the revocation
     (`apilinks.go:521`; rev 2.1, R2-5).
   - 202: revoked on the console; the hub's cut is pending and the sync
     pass retries it (§6.5).
   - 401: already ended elsewhere.
   - 503 or no answer: the CLI says it could not confirm the stop. The
     process has stopped serving either way; the link shows the offline
     page until the share's lifetime ends it (§4.4).

The token is never printed, logged or written to disk.

### 4.3 The one-publication rule

`handleLinkPublish` refuses, for a share link, any name other than the
link's `share_name` (409, its own copy), first publication or not, and
after an unpublish too (rev 2.1, R2-2): the credential's whole publishing
power is the one name the person's mint paid for, so publish, unpublish
and republish under other names spends nothing because it is refused. A
retry of the same name is the door's existing idempotent path. Tests:
substituting another name at first publication, and unpublish then
publish under another name, are both refused.

The rule is enforced where the apps row is written (rev 2, R1-1): for a
share link, `CreateLinkedApp`'s insert carries `WHERE NOT EXISTS (SELECT 1
FROM apps WHERE linked_link_id = ? AND app != ?)`, so two concurrent
publishes of different names leave one row whatever locks are or are not
held; the loser gets the same 409. Test: concurrent publishes of two names
by one share link, plans off.

(Plan review round 1 confirmed that since rev 2.1's name binding no
second name can ever pass the publish door, and the apps table's primary
key holds one row per account and name, trashed rows included, so the
clause is redundant; the plan relies on the binding and keeps the
concurrency test.)

`POST /api/link/rotate` refuses a share link (rev 2, R1-6):
`RotateLinkToken` mints its replacement with no expiry
(`links_store.go:310`), and a share has no reason to rotate.
`DELETE /api/link/publications/{app}` stays open: it leaves a share with
nothing to serve, which the CLI ends at its exit or the sweep at its
expiry.

**Self-unlink revokes first** (rev 2, R1-3). `linkRoute` syncs the
registry before every link door and answers 503 when that fails
(`apilinks.go:71-80`), so today a self-unlink during a registry outage
never reaches its revocation. For a share link, `linkRoute` skips that
pre-sync on `DELETE /api/link` only: the door's own `unlink` records the
revocation on the console first (`RevokeLink`, `apilinks.go:543`), then
syncs, and answers 202 when the sync is what failed. Home links keep
today's order.

### 4.4 The share sweep

A step added to `linkSyncPass` (every 10 s). For each live share link it
ends the share, through the same `unlink` that the owner's Unlink runs
(`accountlinks.go:316`), when any of these holds:

1. `expires_at` has passed;
2. shares are switched off on this deployment;
3. its creator no longer holds a creating role in the account
   (`linkApproverHolds`, `links_store.go:107`);
Nothing ends a share for looking dead (rev 3, Paul's Q4 ruling, cutting
R1-2's family). A CLI that was killed or lost its network without calling
`DELETE /api/link` leaves its link on the offline page until the lifetime
(8 hours) ends it, and the share counts against the account's live-share
limit until then; an owner's Unlink frees the slot sooner. The hub's link
sightings (`SetLinkSeen`) are not read by the sweep.

Each end writes an Activity row with the reason (§4.6). `unlink` already
handles the registry being unreachable (`errUnlinkPending`), and the next
pass retries.

### 4.5 Operator stop

`POST /api/cli/system/shares/stop {"host": "<host or URL>"}`, under the
same operator gate as `carlos system demos takedown`
(`routedecls.go:1319`), ends the share serving that host by the same
`unlink`. `carlos system shares stop <host or URL>` is the CLI. A host that
is not a live share is refused with the same words as one that never
existed.

### 4.6 Activity

Two actions, both on the account's Activity log and the operator's:
a share started (by whom, its name) and a share ended (its name and the
reason: stopped, expired, creator left, switched off, owner
unlink, operator stop). Hostnames appear; tokens never do.

## 5. Settings and defaults

| Setting | Default | Meaning |
|---|---|---|
| `CONSOLE_SHARES` | `on` | `off` refuses the door and ends every live share at the next sweep. |
| `CONSOLE_SHARE_LIMIT` | 3 | Live shares per account. |
| `CONSOLE_SHARE_LIFETIME` | 8h | A share's whole life, set at mint; at most 7 days. |

All ruled by Paul on 2026-11-28 (§10): default-on, these defaults, free
accounts included, and a share counting as one running thing against the
plan's cap, as a link publication does (linked deployments §6.7).

## 6. Trust boundary

### 6.1 TLS

TLS ends at the hub, under the account's wildcard certificate
`*.<sqid>.<apps domain>` (and `*.<subdomain>.<apps domain>`), which the edge
orders by DNS-01 once per account (`edge/wildcard.go:218`). While that
wildcard is present a share orders no certificate of its own.

Rev 2 (R1-4): while it is missing, as for an account's first app or
share, or lapsed, a handshake falls back to a per-host order
(`edge/wildcard.go:354-373,1128-1131`). That is the path an app's first
hostname takes today; shares add no new one. What bounds it is how many
names an account can mint: the person's create budget and the live-share
limit (§6.3). The docs say a brand new account's first link can take a
minute to answer over HTTPS.

The platform sees a share's traffic in the clear between the hub and the
CLI's tunnel, as it sees any app's. The docs say so. The member's machine
sees visitors' addresses in the forwarded headers; visitors learn nothing
about the member's machine.

### 6.2 Which hostnames a share can hold

Exactly one: `<name>.<sqid>.<apps domain>` of an account the person is an
owner or member of, where `<name>` passes app create's rules and is held by
no app, publication or reserved name in that account (the publish door's
checks). No custom domain (refused by the linked policy), no wildcard, no
catch-all, no name in another account's namespace. The account-name form
reaches it through the box's derived alias, as a link publication's does.

### 6.3 Limits

- Per account: `CONSOLE_SHARE_LIMIT` live shares, and the running-things cap.
- Per person: the daily create budget (`allowAppCreate`).
- Per share: lifetime, and the channel's own bounds: 250 streams
  (`tunnelclient/upgrade.go:60-75`) and 128 upgraded streams per channel
  connection (`edge/upgrades.go:25`).
- Per request: the edge's rate limit and plan throttle apply to forward
  rows (`edge/ratelimit.go:127`, `edge/planthrottle.go:55`), and edge
  protection with them.
- Known gap, not widened here: one visitor withholding request bodies can
  hold a channel's streams (#1461). For a share, the blast radius is that
  one share.

### 6.4 The member's machine

The CLI serves one handler, which reaches one loopback address or one
socket, and only for requests that carry the share's own publication
header (§4.2). It never serves the CLI's own state, the person's
credentials, or another port. Loopback ports are shared by every user of
the machine, as the devbox design notes (§5.4 there); the docs say a share
exposes whatever listens on that port.

### 6.5 Kill switches, and how fast each one is

Three different things happen when a share ends, and they are kept
apart (R1-3):

- **The console revokes** the credential, when the console is up to
  record it: from then on no console door accepts it except
  `DELETE /api/link`, which takes a revoked link's last credential only
  to retry delivering the revocation (`apilinks.go:58-65`), and the CLI's
  next status check gets a 401.
- **The CLI stops serving**: it cancels its loop, so the hub has nothing
  to send traffic to and visitors get the offline page.
- **The hub cuts the channel** once the registry write of the revocation
  lands and the hub's next reload sees the hash gone
  (`edge/tunnel.go:558-611`); the forward row goes with it
  (`registry/links.go:122`), and visitors then get no route at all.

**The guarantee, stated plainly** (rev 3, Paul's Q5 ruling): once a share
is revoked, serving stops when its CLI hears it was stopped, or when the
hub cuts the channel, whichever comes first. Neither has a hard bound:

- the CLI hears it at its next status check (a minute) only if it can
  reach the console;
- the hub cuts only once the registry write lands. `linkSyncPass` retries
  every 10 s, but the pass runs its links one after another, so a slow
  pass delays the next; with the registry unreachable, the cut waits for
  it;
- so a CLI that can reach the hub but not the console, while the registry
  is unreachable, keeps serving until one of the two happens, and so does
  a CLI changed to ignore the 401;
- with the console down, expiry and the sweep wait for it.

| Switch | Who | Console revokes |
|---|---|---|
| Ctrl-C | the member | when the console records the self-unlink; serving has already stopped locally either way |
| Lifetime (8 h, a scheduled expiry, not a serving cutoff) | automatic | the first sweep after `expires_at` |
| Creator leaves the account | automatic | the next sweep |
| Owner's Unlink (Fleet tab, `DELETE /api/cli/links/{account}/{id}`) | an owner | at once |
| `carlos system shares stop` | an operator | at once |
| `CONSOLE_SHARES=off` | an operator | the first sweep after a console restart |

A CLI that died without saying so is not on this list: its share ends at
its lifetime (§4.4). Designer's call: slice 1 accepts all of this rather
than teaching the hub about expiry, which would put the first share change
into `internal/registry` and `internal/edge`.

### 6.6 Hub restarts

A share rides a link channel, so it behaves as a linked app does
(linked deployments §6.8): a hub restart drops it, the CLI redials within
seconds (the loop's backoff), and visitors get the offline page meanwhile.
Whatever the hub HA work does for link channels applies to shares with no
change here.

### 6.7 Requests (rev 3, Paul's Q6 ruling)

No polling. A share's start and end make the object-store reads and
deletes a link publication's and unpublish's do (the running-things and
name checks, the apex collision check and the app prefix cleanup), which
grow with the account's app count. A bucket failure at the end leaves the
app row behind a revoked link, which `linkSyncPass` finishes
(`revokedLinksHoldingApps`); the channel is already cut. There is no
numeric budget and no call-count witness.

The CLI's status check is one console request a minute per live share at
most, however often its loop redials; each runs `linkRoute`'s registry
sync (`links_sync.go:57`), which rewrites the channel row it already holds.

## 7. What the member sees

UX pass done on the text below in its terminal layout (the state first,
then one line of explanation); the strings go to copy review (Luna) before
they are written.

    $ carlos share 3000
    https://share-k3x9q2.acme.carloku.app

    Sharing 127.0.0.1:3000. Anyone with the link can open it.
    Press Ctrl-C to stop. It stops by itself in 8 hours.

"It stops by itself" is the scheduled expiry: the console ends the share
then, and the CLI stops at its next status check (§6.5 says when that
may not happen).

Then, only on changes, `Reconnecting…` and `Connected again.`, and at the
end `Stopped. The link no longer works.`, or, after a 401, a line saying
the share was stopped from elsewhere. The link is the first line on
stdout, alone, so an agent can pass it on as it is; everything else goes
to stderr.

## 8. Follow-ups (slice 2 and later, not built here)

- A Shares section of its own on the console and `carlos share ls|stop`,
  replacing the Linked deployments card as the place shares show.
- Offline page copy for a share ("runs at its owner's home" is a link's
  wording; for a share it shows after a CLI dies without stopping, until
  the lifetime ends it).
- Stable names that survive restarts, held by a key on the member's
  machine (Eleven's relay mode).
- Expiry known to the hub, if the console-down case in §6.5 matters.

## 9. The app-brokered form (later; Eleven's)

An app that holds a wildcard claim mints channel credentials, through its
instance credential, for hostnames under that claim, with a lifetime and
connection cap, for processes it trusts. An admission hook lets the app
refuse a channel before its name goes public (Eleven's door probe), and
`carlos tunnels ls|kill` lets the app owner see and end them. The share
link of this design is the primitive it builds on; that design needs its
own spec, review and Paul's ruling on a credential minting credentials,
because an instance credential minting channel credentials is exactly what
AGENTS.md's rule forbids today.

## 10. Decisions (Paul, 2026-11-28, on #1464)

Relayed by the agent manager.

| Q | Question | Ruling |
|---|---|---|
| Q1 | Default on, or off until a deployment turns it on | **On by default**; `CONSOLE_SHARES=off` turns it off. |
| Q2 | Limits | **3 live shares per account**; a share counts as one running thing; **free Carloku accounts included**. Lifetime **8 hours** (from Q4). |
| Q3 | Default name shape | **`share-<6 characters>`**. |
| Q4 | Ending a share whose CLI died (stopping rule 2, R1-2/R2-1) | **(a)**: cut heartbeat-based ending. A dead share's link shows the offline page until its lifetime ends; the lifetime becomes 8 hours everywhere. |
| Q5 | Termination guarantees (R1-3/R2-3) | **State the weaker guarantee plainly**; no CLI self-stop. |
| Q6 | Request accounting (R1-5/R2-4) | **Drop the numeric budget.** |
| Q7 | Create budget | **Shares spend the person's 10-a-day app create budget.** |

## 11. Delivery

One slice, in one branch: the store columns, the door, the one-publication
rule, the sweep, operator stop, Activity, the CLI, docs (`docs/site/cli.md`
for `carlos share` and `carlos system shares`), parity rows, copy, and an
end-to-end test that drives a real hub, a real console and the CLI's
handler: a request and a WebSocket reach a loopback server through the
public hostname; a second publication is refused, also when raced; the
live-share limit holds under concurrent mints with no plan catalog;
Ctrl-C, expiry, an owner's Unlink and operator stop each end the link; a
CLI killed without stopping leaves the offline page until expiry; a
self-unlink with the registry down revokes on the console and answers
202; a request without the publication header never reaches the target;
and that the CLI's status checks stay at one a minute while its loop
redials. No store-call budget witness (Paul's Q6 ruling).

The root package gains the CLI file, so the census card applies (AGENTS.md
§ The census). No unit that reads root-owned state changes.

## 12. Round 1 findings and where they went

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R1-1: limits not atomic with plans off | P1 | Accepted. Each limit is one conditional SQL statement: the live-share count in the links insert, one publication in the apps insert. No lock relied on. | §4.1, §4.3 |
| R1-2: hub sightings cannot judge liveness | P1 | Rev 2 tried a heartbeat; R2-1 found it too. Rev 3: **cut** (Paul, Q4 a): nothing ends a share for looking dead. | §4.4 |
| R1-3: self-unlink cannot revoke with the registry down | P1 | Accepted. For a share, `DELETE /api/link` skips the pre-sync and revokes first, answering 202 when the sync fails. The three effects of an end are stated apart, with the registry-down case named. | §4.2, §4.3, §6.5 |
| R1-4: per-host ACME fallback exists | P2 | Accepted. Claim corrected; bounded by the create budget and limit. | §6.1 |
| R1-5: unlink does bucket requests | P2 | Anti-goal restated as no polling. Rev 2's numeric budget was itself found short (R2-4); Paul dropped it (Q6). | §3, §6.7 |
| R1-6: rotation drops the expiry | P2 | Accepted. Rotation refused for share links. | §4.3 |
| R1-7: the CLI never learns of a revocation | P2 | Accepted. A status check's 401 ends the CLI; no change to `tunnelclient`. | §4.2 |
| R1-8: the door needs the mint pin | P2 | Accepted. In `mintDoors` as well as `closedDoors`. | §4.1 |

## 13. Round 2 findings and where they went

| Finding | Sev | Family | Disposition | Where |
|---|---|---|---|---|
| R2-1: heartbeats cannot be recorded while the registry is down | P1 | R1-2 liveness | Cut (Paul, Q4 a, 2026-11-28): no heartbeat, no liveness ending. | §4.2, §4.4 |
| R2-2: one-at-a-time publication lets a share cycle through names | P1 | publication authority (new) | Accepted. The share is bound to its mint-time name; every other name is refused, after an unpublish too. | §4.1, §4.3 |
| R2-3: termination bounds stronger than the mechanisms | P2 | R1-3 guarantees | Weaker guarantee stated plainly (Paul, Q5, 2026-11-28); no CLI self-stop. | §6.5 |
| R2-4: request budget undercounts; reconnect heartbeats storm | P2 | R1-5 accounting | Numeric budget dropped (Paul, Q6, 2026-11-28); status checks at most one a minute. | §6.7, §4.2 |
| R2-5: self-unlink answers 204, not 200 | P2 | API contract (new) | Accepted. | §4.2 |

## 14. Round 3 findings and where they went

Codex round 3 (`CODEX-FINDINGS-public-share-R3.md`, against rev 3,
32c45471): **READY AFTER FIXES**, no P1. Review closed.

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R3-1: deadlines still promised in §3, §6.5, §7 | P2 | Fixed (text): no unconditional deadline; revocation conditional on the console; lifetime is a scheduled expiry; the unlink door's retry exception named. | §3, §6.5, §7 |
| R3-2: delivery still asked for the cut budget witness | P2 | Fixed (text). | §11, §12 |
| R3-3: "disconnected" ending reason | P3 | Removed (trivial; follow-up list empty). | §4.6 |
