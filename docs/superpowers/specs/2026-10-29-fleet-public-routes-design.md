# Fleet public routes: an app on a fleet serves at its URL with no hand row

> **Amended 2026-12-06 (#1722, Paul's rulings):** a fleet forward host
> (ArmForward or ArmReplica, never a link's) now keeps its path map at the
> hub. A prefix whose target is a ready, same-account, UNGATED route served
> on the hub itself selects it there; every other path, and every gated,
> tunnel-served or forward target, still goes down the forward row. Logins
> are unchanged from §4.8: the hub never puts up a gate form or judges a
> password for a fleet hostname, and every login goes down whole. The
> published owner is unchanged (§4.4's rows still do not count). This
> lifts the non-goal in §2 and §4.4's "no path map at the hub". Plan:
> `docs/superpowers/plans/2026-12-06-path-maps-1722.md`.

Status: DRAFT rev 4, 2026-10-30. Discussion: amadan carlos/platform #457
(this is its Phase 1a, pulled out on its own because it needs no rented
boxes and no billing). Branch `design-fleet-public-routes`, cut from main
`1fa2a99b`. Every file:line below is on that commit.

Revisions:
- Rev 1 (855b514e): first draft.
- Rev 2: Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-fleet-public-routes-R1.md`,
  NOT READY, 8 P1 and 5 P2), every finding taken, with the controller's
  rulings (platform-39) on P1-1, P1-2, P1-3, P1-4, P1-5, P1-6, P1-7, P1-8 and
  P2-9 to P2-13. Changes are marked **(R1-n)**. Also found while checking
  R1-9: the retention pass would have started pruning fleet apps' releases
  from the hub (§4.15, marked **(rev 2)**).
- Rev 3: Astra round 2 (`CODEX-FINDINGS-fleet-public-routes-R2.md`, NOT
  READY, 3 P1 and 4 P2; R1-2, 4, 6, 7, 8, 10, 12 resolved), every finding
  taken with the controller's rulings (platform-39). Changes are marked
  **(R2-n)**: the hub does no gate work at all for a forward host, form
  parsing included (R2-1); the floor judges a first publication and the
  barrier's two orders are closed under one mutex (R2-2); bindings are
  applied by one conditional write, `SetFleetBoxIf` (R2-3); canary-status
  reads skip forward rows and the trash prefetch for forward apps reads
  only the marker (R2-4); the domains trash loop skips forward rows
  (R2-5); one exhaustive persisted shape, enforced by the registry's
  writers and checked by `InertForward` (R2-6); the census list per unit,
  release publication included (R2-7). Rounds 1 and 2 are spent; this is
  the text for round 3, the last.
- Rev 4: Astra round 3 (`CODEX-FINDINGS-fleet-public-routes-R3.md`, READY
  AFTER FIXES, no P1, every earlier P1 resolved, the blanket writer guard
  judged sound). Its three P2s applied with no further round, marked
  **(R3-n)**: the full writer inventory and the rule for transactional
  writers (R3-1, §4.2); the instance catch-all reads budgeted (R3-2, §6);
  the writer units in the census list (R3-3, §7).

## 0. Status

Rev 4. Astra R1 NOT READY, R2 NOT READY, R3 READY AFTER FIXES (P2s
applied); awaiting Paul's approval.

## 1. Intent

Paul, 2026-10-29: "these apps need to be behind the router... I want to be
able to see the app running at a URL!"

An app placed on a fleet (BYO today, managed later) must answer at its
public URL through the platform's router, with its certificate and its
custom domains, and nobody writes a route row by hand. Native and rootfs
apps alike.

The witness is the rootfs sample on dev: fleet `r10r`, box `box-1`
(i-0c966f9d7826ed65d, kass eu-west-1), app `shop` in account `bab`,
instance `shop.bab.dev.oncarlos.com`, serving `v1` on box-1. Acceptance:

    curl -sI https://shop.bab.dev.oncarlos.com/up

answers `200` with `X-Carlos-Version: v1`, from anywhere, with no hand row
on any box.

## 2. Goals and non-goals

Goals:

- G1. Every record placed on a fleet gets a row on the box that holds that
  fleet's tunnels (the hub), within seconds of the record appearing, and
  loses it when the record goes, is trashed, moves or stops qualifying.
- G2. The row forwards over the fleet's tunnel and does nothing else on
  the hub: no release staged, no process started, no database replicated,
  no release pruned, no gate interpreted.
- G3. A fleet's tunnel carries only hostnames of the account that owns the
  fleet, and a fleet's writable bucket corner gives authority over that
  fleet alone. One predicate decides serving and publication.
- G4. The app's request policy (rate limit, plan throttle, lapse page,
  password gate) is enforced exactly once.
- G5. Certificates, custom domains, backhaul from other platform boxes and
  `X-Carlos-Version` work through machinery that exists.
- G6. The request budget is stated whole, for every pass a new row reaches.

Non-goals (other work):

- Managed provisioning, billing, enrolment (#457 phases 2 and 3).
- 1b, which box in a multi-box fleet runs an instance (§4.5 states what 1a
  assumes and what it leaves).
- 1c, the reboot lease (#451).
- Fleet boxes not ordering certificates they can never be validated for
  (box-1's failing autocert, §3.6). Noise; a follow-up.
- Platform names (the domains pass's `<app>.<acct>.<domain>` aliases),
  regional domains (#447) and path maps for fleet apps (§4.11).

## 3. What happens today

### 3.1 How a platform record becomes a route

Every platform box runs the instance pass, `provision.Reconcile`, on the
change index (`internal/host/changeindex.go:283`, seconds after a console
write bumps the serial) and on a 5-minute backstop
(`internal/host/agent.go:3878`). The scan reads every instance record in
the bucket, judges it, validates it, and only then asks scope
(`internal/provision/reconcile.go:1217`). A record in scope becomes a row
through `RouteFor`. A row the pass minted or adopted is `Provisioned`,
which is what grants the removal phase authority over it
(`reconcile.go:2044`). Trash is decided later, per app: `declineMint`
(also on an unreadable marker) stops minting, and `removable` (a marker
positively read, production flag clear) allows removal
(`reconcile.go:1465-1520`, `:1533`).

### 3.2 `inScope` refuses fleet records from both sides

`inScope` (`reconcile.go:487-499`): region equality is the home-box test,
widened only for the everywhere classes, and never across the fleet
boundary. A record with `Region == "fleet/<f>"` is in scope only on the
fleet's own boxes. A platform box reads the record and skips it, and its
removal phase cannot see a fleet-placed row either (`reconcile.go:2044`).

That boundary stays: a platform box never runs a fleet record, and a fleet
box never runs a platform record.

### 3.3 The hub and the tunnel

A fleet box dials out. `tunnelLoop` (`internal/host/tunnel_client.go:35`)
reads `CARLOS_TUNNEL_URL`, `CARLOS_TUNNEL_NAME` (`<fleet>/<label>`) and
`CARLOS_TUNNEL_TOKEN`, dials the hub's :443 listener with `GET /register`
and a bearer token, and the connection inverts: the hub becomes the
HTTP/2 client and the box serves its WHOLE edge over it (`go tunnelLoop(e)`,
`agent.go:1026`; `internal/tunnelclient`).

The hub is the box whose edge has `CARLOS_TUNNEL_HOST` set
(`enableTunnelsFromEnv`, `internal/edge/edge.go:4066`). It authenticates a
fleet dial against `fleet_boxes` in its own registry (`FleetChannelAuth`,
`internal/registry/fleets.go:625`, active boxes only), reloaded with the
routes (`edge.go:1112-1134`), which also loads each fleet's owning account
(`fleetAccounts`). The console writes that table into the same
`/data/registry.db` (`cmd/console/main.go:447`), so the hub is in practice
the console's box.

On dev:

| name | resolves to |
|---|---|
| `platform.dev.carlosframework.com` (console) | 99.80.78.4 |
| `tunnel.dev.carlosframework.com` (`CARLOS_TUNNEL_URL`, `platform-infrastructure/dev/region-pi.md`) | 99.80.78.4 |
| `shop.bab.dev.oncarlos.com`, any `*.bab.dev.oncarlos.com` | 99.80.78.4 |
| `bab.dev.oncarlos.com` (apex) | 18.135.60.181 (dennis, uk) |

99.80.78.4 is sophie-knitting (`carlos-dev-ie`, i-05498eada6f0afd23), the
dev console box: hub, console and apps-domain target are one box.
`carlos fleets ls --account bab` (read-only, 2026-10-29): `r10r` bucket
`carlos-r10r-fleet-640012953448`, `box-1` active, secrets key
`c71cc5c26233`; `r10w` `box-1` detached. box-1 reaches the bucket only
through the hub's store door.

### 3.4 What the hub does with a fleet-placed row

`Edge.Reload` binds any ready row whose `Region` parses as a fleet
placement to `fleetProxy`, on placement alone, after the `Tunnel` case
(`edge.go:805`, `:821-825`). `fleetProxy` (`edge.go:3106`) picks the
channel per request (`fleetChannelFor`, `edge.go:3086`): the row's
`FleetBox` if connected, else the first connected box of the fleet, else
503 with `Retry-After: 2` (`errFleetDark`, `edge.go:3071`). The hub never
manages the process (`viaTunnel`, `edge.go:965`).

`FleetBox` comes from bindings: a fleet box writes
`fleets/<f>/bindings/<host>.json` through the store door on wake and at
start (`internal/host/fleetbind.go:302`, `:336`), and
`ReconcileFleetBindings` (`fleetbind.go:210`) runs on every platform box
every five minutes (`agent.go:3894-3898`) and stamps `FleetBox` on an
existing row. It trusts the body's `Host`, `Fleet` and `Box` and never
compares them with the object's key (`fleetbind.go:227-264`), while the
door lets a box write anything under its own `fleets/<f>/`
(`internal/edge/storedoor.go:648`). So a box of fleet A can write
`fleets/A/bindings/x.json` naming fleet B's host and any label, and steer
B's traffic. A hole today, independent of this work **(R1-1)**.

### 3.5 The only ways a fleet row has reached the hub

- `apps place` (`placeAppTarget`, `internal/console/fleets.go:817-829`)
  re-stamps `Region` on the console box's existing rows. It never adds
  one, so an app born placed gets nothing, and rootfs apps cannot be
  placed at all (`internal/console/seedmove.go:174`). The Pi runbook has
  recorded the gap since August (`platform-infrastructure/dev/region-pi.md`).
- A hand row: `carlos add --account-id bab --app <app> --channel r10-proxy <host>`
  on sophie, then `apps place` (`2026-10-24-rootfs-apps-2-verify.md` D7).
  The channel exists nowhere, so the hub's adopt pass stages nothing; a
  real channel on a `Kind = "instance"` row is `release.Adoptable`
  (`internal/release/adopt.go:1302`). `railsdemo.bab.dev.oncarlos.com`
  serves through such a row: 200, one `x-carlos-version: r3b`.

A placed row has no retirement: the removal phase cannot see it (§3.2).

### 3.6 Certificates and where TLS ends

TLS for the public name ends at the hub; tunnel traffic is HTTP/2 inside a
TLS session the box dialed. The hub's autocert asks `issuerHostPolicy`
(`internal/edge/certsync.go:197`), which admits `deploymentHost`: a name in
this edge's map or named by another box's edges file (`edge.go:1363`). On
a deployment with a store one elected issuer orders and publishes to
`control/certs/` (`certsync.go:107-150`). With no row for `shop.bab...`,
sophie refuses the name: `TLS alert, internal error (592)`. box-1 issues
for itself (`certsync.go:122`) and fails, since validations reach sophie.

### 3.7 DNS

The apps domain's names are the deployment's DNS, set in its roots; dev
points `*.dev.oncarlos.com` and the per-account wildcards at sophie. No
DNS change is needed for a fleet app.

### 3.8 Request policy at the two edges

The fleet edge exempts every request that arrived over the tunnel from the
rate limit, plan throttle, guard and request records (`fromTunnel`:
`ratelimit.go:128`, `planthrottle.go:58`, `edge.go:1895`,
`reqrecords.go:64`), on the reasoning that the hub, which has the real
client, enforces them. But the hub enforces the rate limit and the plan
throttle only on `Kind == "instance"` (`ratelimit.go:124`,
`planthrottle.go:53`, upgrade tracking `planthrottle.go:99`,
`internal/host/plans_pass.go:208`). Analytics count once, at the hub
(`analytics.go:117`).

The password gate runs at the edge that holds the row's `Gate`
(`edge.go:1966-1972`). A login POST (`gate.LoginPath`, `/.carlos/gate`)
on a row with no gate is answered 404 and never proxied. Before that, as
soon as the host is known to be served here, `ServeHTTP` reads the login
POST's body (`r.ParseForm()`, `edge.go:1798-1803`) and re-resolves the
upstream by the form's `next` path (`edge.go:1819-1827`); its own comment
says a body drained there cannot be proxied on (`edge.go:1785-1790`).
The gate's handler reads the password with `ParseForm`
(`internal/gate/gate.go:129-136`), which parses urlencoded bodies only.

`X-Carlos-Version` is stamped by the edge holding the row's version
(`versionHeader`, `edge.go:2748`; `genproxy.go:312`). The hub's response
cache stores tunnel responses (`edge.go:2083`); the app's `Carlos-Purge`
is applied and stripped at the box (`purge_header.go:219`, `:331`).

## 4. Design

### 4.1 In one paragraph

The hub's own instance pass, which already reads every record, gives each
fleet-placed record whose fleet is in the hub's local fleets table, owned
by the record's account, and whose app is not trashed, a forward row: a
row of a new kind, `forward`, written and deleted only through two
registry calls that touch nothing but forward rows, carrying the host,
slug, app, account, placement and rate-limit settings and nothing that
makes any pass on the hub run, prune or gate it. The edge serves a forward
row only through `fleetProxy`, only when it is inert and its account owns
the fleet, and the edges file publishes exactly the rows the edge serves,
by the same predicate. The hub enforces the app's rate limit and plan
throttle once; the fleet edge owns the gate, and the hub forwards every
path to it, uncached. Bindings are honoured only from their own key and a
registered box. A release floor stops a channel moving below the first
release that writes forward rows while fleets exist.

### 4.2 The forward row: one exhaustive persisted shape **(R1-7, R1-10, R1-2, R1-3, R2-6)**

Every persisted column of `registry.Route` (`internal/registry/registry.go:43-450`,
and the embedded `ClaimOwnership`, `claimrows.go:16-19`) is in exactly
one of four classes. A column added to `Route` later fails a test until
it is classed (§8 test 1).

| class | columns | who writes them on a forward row |
|---|---|---|
| declared | `Host`; `Kind` = `forward` (`registry.KindForward`, `Route.IsForward()`); `Slug` (R1-10: catch-alls derive from it, `internal/domains/aliases.go:170`); `App`; `Account`; `Region` = `fleet/<f>`; `Channel` (display only); `RateLimit` = `rec.RateLimitColumn()` (R1-2); `Status` = `ready`; `Provisioned` = true; `CreatedAt` (kept from the existing row, else now) | `PutForward` only |
| binding | `FleetBox` | `SetFleetBoxIf` only (§4.5); `PutForward` keeps it while `Region` is unchanged and clears it when `Region` changes |
| observational | `DNSStatus`, `DNSCheckedAt`, `CertExpiresAt` | the domains health pass (`SetDNSStatus`, `SetCertExpiresAt`, `internal/domains/reconcile.go:488`, `:511`); `PutForward` preserves them. No dispatch, publication or eligibility decision reads them for a forward row |
| forbidden, must be zero | `Socket`, `Addr`, `Addrs`, `Health`, `HoldOp`, `Incarnation`, `ServingSeq`, `SeedSource`, `ImportGate`, `AssetsOff`, `AssetGen`, `LastError`, `DBPath`, `Version`, `PrevVersion`, `GoodVersion`, `GoodDigest`, `GoodDemand`, `ServingVersion`, `Pool`, `Environment`, `Tunnel`, `Caps`, `Hibernate`, `HA`, `Runtime`, `Gate`, `Canary`, `Replication`, `NextDue`, `StatusNamed`, `Backing`, `Unit`, `Platform`, `Seed`, `Args`, `IdleSeconds`, `MaxRunSeconds`, `Steering`, `UpdateSettings`, `EgressAllow`, `Size`, `PolicyExpiresAt`, `BuildState`, `Replicas`, `Replica`, `ClaimIncarnation`, `ClaimStamp`, `ClaimOwner`, `ClaimRowID` | nobody |

`Gate` is forbidden on purpose: the fleet edge owns the gate (§4.8).
`Version` too: the box stamps the header. `WakeIncarnation` is not
persisted (`json:"-"`) and is not a column.

`Route.InertForward()` is `IsForward()` and every forbidden column zero,
each compared one by one. Every reader that admits a forward row admits
only an inert one; a forward row that is not inert is served by nobody,
published by nobody and skipped by nothing that would skip an inert one
(§4.4, §4.15).

The registry enforces the shape where rows are written, so a stray value
cannot get there in the first place (R1-7, R2-6):

- `PutForward(rt)`: one transaction. An `rt` that is not a forward row,
  has no `Host`, or whose `Region` is not a fleet placement
  (`FleetPlacement`) is refused with `ErrNotForward` before anything is
  read or written (follow-up to the deferred minors, defence in depth:
  §4.4 already refuses to serve such a row). If a row exists at the host
  and is not a forward row, it returns `ErrHostHeld` and writes nothing.
  Otherwise it writes the declared columns from `rt`, keeps the
  observational ones and (by the rule above) `FleetBox`, and writes zero
  to every forbidden column. The conflict arm is built from one
  production list of the kept columns (`forwardKept`) and
  `ForwardForbidden`, which a test checks together against
  `PRAGMA table_info(routes)`. Never `Upsert`, which keeps non-empty
  existing values (`registry.go:1512`).
- `DeleteForward(host)`: deletes the row only if it is still a forward
  row, in the same statement.
- `SetFleetBoxIf(host, fleet, label)` (§4.5).
- Every other writer of the `routes` table **(R3-1)**. The rule:
  **refuse forward inputs before transactional side effects, guard the
  route writes.** A writer that takes a `Route` (or a claim row) with
  `Kind == forward` returns `ErrForwardRow` before it writes anything,
  journal, archive or other table included. A writer inside a
  transaction that would touch the `routes` row of a forward host checks
  that row first, in the same transaction, and returns `ErrForwardRow`
  before its first write. And every `routes` statement it then runs
  carries `kind <> 'forward'` (an `INSERT` or upsert over a forward host
  is refused, an `UPDATE` or `DELETE` matches nothing). The only
  exceptions are `PutForward`, `DeleteForward`, `SetFleetBoxIf`,
  `SetDNSStatus` and `SetCertExpiresAt`.

  The inventory, from every `INSERT`, `UPDATE` and `DELETE` on `routes` in
  `internal/registry` on `1fa2a99b`, statements built at run time
  included (rev 4 grep; the plan re-derives it, and §8 test 1 runs each
  against a forward row):

  | file | writers |
  |---|---|
  | `registry.go` | `upsertRoute` (the statement under `Upsert` and `UpsertUnlessRootfs`), `Delete`, `InstallLifetimeIf` (its zero-pair condition would otherwise match a forward row, `:1885`), the hold helpers `SetHold`, `SetHoldIf`, `SetHoldIfSeq`, `HandHold`, `ReleaseHold`, `ReleaseHoldSeq`, `DeleteIfHold`, `DeleteIfHoldWithTimers`, `ClearNextDueIf`, and the setters `SetSeedSource`, `SetAccount`, `SetChannel`, `SetStatus`, `SetCaps`, `SetDBPath`, `SetInstancePaths`, `SetBacking`, `SetUnit`, `SetReplication`, `SetUpstreams`, `SetSteering`, `SetAssets`, `SetUpdateSettings`, `SetPolicy`, `SetBuildState`, `SetReplicas`, `SetReplica`, `SetHA`, `SetGate`, `SetRateLimit`, `SetChannels`, `SetEnvironment`, `SetTunnel`, `SetPlacement`, `SetEnvironments`, `SetChannelsAndEnvironments`, `SetVersions`, `SetGoodBuild`, `SetServingVersion`, `SetHibernate` (two statements), `SetNextDue`, `SetSeed`, `SetArgs`, `SetWorkerLimits`, `SetProvisioned`, `SetStatusNamed`; `SetFleetBox` is removed |
  | `routecas.go` | `DeleteIfUnchanged` |
  | `claimhold.go` | `SetClaimHold` |
  | `claimrows.go` | `AdoptClaimRoute` (would add claim ownership, forbidden, `:82`), `RetireClaimRows` (its `DELETE FROM `+table built at run time, `:192`; refuses before writing `claim_row_retirements`) |
  | `coldhandover.go` | `RestoreClaimRows` |
  | `recoveryhandover.go` | `RebindClaimRows` |
  | `importjournal.go` | `SwapForImport` (`:291-324`; refuses before the journal row is written), `insertRouteTx`, `CloseImportGate`, `CommitImport`, `RestoreImportRoute` |
  | `aliassocket.go` | `RepointPlatformSocket`, `carryAliasesTx` (the platform-socket writers) |

  `migrateClaimOwnership` (`claimrows.go:40`) only adds columns and is
  not a writer of rows. Callers outside the package
  (`internal/provision/reconcile.go`, `sidecar_reconcile.go`,
  `internal/domains/reconcile.go`, `internal/hostbox/reconcile_adapter.go`,
  `internal/host/rootinventory.go`, the root package's `cli.go`, and
  `remote_dispatch.go`) change no code: they receive `ErrForwardRow` or a
  no-row result and log it, as they do any refused write today. The
  registry's remote mode (`internal/registry/remote_dispatch.go`) carries
  the three new calls in place of `SetFleetBox`.

So `carlos route`, `carlos add` and `carlos remove` on a forward host fail
in the registry; the CLI names the record and says to change that
instead (copy review).

Why a new kind (Q1, fixed): `instance` is what root adopt, capability,
config sync and the fast sweep select (`adopt.go:1302`); `Platform`
belongs to the domains pass's removal. A selector that names a kind
positively skips `forward`, so an unaware reader fails toward ignoring it.
The cost is the audit of every reader (§4.15).

### 4.3 The writer: the forward phase of the hub's instance pass **(R1-8, R1-7)**

`provision.Reconcile` gains a forward phase over the same scan:

1. **Collect.** At the `inScope` skip (`reconcile.go:1217`) the scan keeps
   the records it skips only because they are fleet-placed and this box is
   not on that fleet. Same judge, validation, `protect`, `unread` and
   `readFailed` bookkeeping as an in-scope record. Their bodies are already
   read. Their apps do NOT join the existing prefetch, which reads each
   live app's manifest right after its marker (`reconcile.go:1281-1298`,
   the manifest at `:1293` onward). A second, trash-only prefetch over the
   kept records' apps reads the marker alone (`release.ReadAppTombstone`),
   with the same `forEach` parallelism, into the same `tombs` map
   `trashFor` answers from; a forward app's manifest, seed and policy are
   never read **(R2-4)**. Budgeted in §6.
2. **Owners.** `ReconcileConfig.FleetOwners func() (map[string]string, error)`
   is set by the agent when `CARLOS_TUNNEL_HOST` is set and `CARLOS_FLEET`
   is not, reading `reg.ListFleets()` once per pass (local SQLite). A read
   error stops the phase for the pass: nothing minted, nothing retired.
3. **Decide, per kept record.** Using the instance pass's own trash lookup
   (`trashFor`):
   - **mint**: `FleetOwners` names the record's fleet, the fleet's account
     equals the record's raw `Account`, the record is not `role: replica`
     and names no `Pool` (a pool is the platform boxes' tenancy boundary
     and has no meaning on a fleet; such a record is refused up front and
     logged, and the forward row's `Pool` is forbidden, §4.2), its host is
     not also an in-scope record's (a collision: logged, given neither),
     and `declineMint` is false;
   - **keep**: `declineMint` is true but `removable` is false (an
     unreadable marker, or a trashed production app): an existing forward
     row is kept as it is, nothing is minted;
   - **retire**: `removable` is true.

   As built (Task 10, with its fix round 1): every refusal (replica,
   pool, unknown fleet, an account that does not own the fleet) is
   logged once per host per pass, and an existing forward row of a
   refused record is retired on a whole pass, as if the record were gone.
   The collision is "given neither", as written: when `FleetOwners` is
   set, a host that an in-scope record and a fleet record both name gets
   no forward row and no instance row on the hub that pass, logged once
   per host per pass (by the instance pass). An instance row already at
   such a host is kept as it is, on every path of the instance pass: the
   in-scope record stays in the pass's record set, the mint loop skips the
   host (no mint, no converge), the removal phase does not retire its row
   (not for a trash marker, not for a gone own record), and its import
   journal is neither finished nor rolled back. The journal row waits for
   a pass on which the collision is gone. Nothing times it out meanwhile:
   the console's seeds sweep times out only imports awaiting or checking
   an upload, and it leaves alone a host two records hold. With `FleetOwners` nil the
   instance pass is today's. Beyond the collision, a forward row is also
   withheld (no mint, no rewrite, an existing one kept) at a host any
   other usable record in the listing names (another fleet, another
   platform region), whose record exists but could not be used
   (`protect`), or that a listed record whose GET failed names (from its
   key; it may be another account's).

   Instance moves refuse fleet records (`internal/console/apiinstancemove.go:91`),
   so no move is in flight.
4. **Write.** `PutForward` for each mint. `ErrHostHeld` (any non-forward
   row at the host, a hand row, a legacy placed row, another account's
   row) leaves that row exactly as it is and is reported: one plain log
   line per host per pass (the provision pass has no throttled report;
   preflight 4.4: none is added), plus a REASON on `instances list` (copy
   review) **(R1-7, ruling: no conversion)**. A forward row already
   current (inert, the declared columns equal) is not written again.
5. **Retire.** Only on a pass where nothing failed to read and the scan
   was whole, under the instance pass's rules (`reconcile.go:1968-2044`):
   over a record view snapshot, every removal is decided again against the
   bucket's own walk and a fresh-store trash read (`trashOver(freshStore(s), ...)`),
   and `removable` keeps its production guard (`productionClear`,
   `reconcile.go:290`). `DeleteForward` for: a forward row whose record is
   gone, whose decision is retire, whose fleet is unknown or owned by
   another account, or whose record is no longer fleet-placed. A host in
   `protect`, or whose decision is keep, is not touched.
6. **Order.** The forward phase runs before the instance phase mints, so a
   record that moved from a fleet into this box's region finds its forward
   row gone before the instance phase looks for a row.

Ownership is disjoint by kind: the forward phase writes and deletes only
`IsForward()` rows; the instance pass's `retirable` excludes them (the
sidecar rule, `reconcile.go:2044`). The domains pass removes rows on two
grounds: its inferred removal touches only `Platform` rows, which a
forward row never is **(R1-11)**; its whole-app trash loop
(`internal/domains/reconcile.go:217-245`) selects every row of a trashed
app with no kind test and calls `DeleteIfUnchanged`, so it gains
`if rt.IsForward() { keptLive = append(keptLive, rt); continue }` ahead
of the delete **(R2-5)**, and `DeleteIfUnchanged` itself matches no
forward row (§4.2). A trashed fleet app's forward row is retired by the
forward phase alone, under its whole-scan, fresh-store and production
rules.

On a box that is not a hub, `FleetOwners` is nil and every forward row is
retired on its next whole pass. With claims on (`ClaimEnabled`, shelved),
the phase does nothing; on a hub it logs that once per pass (a box that
is not a hub logs nothing).

When it appears: a console create of a fleet-placed record bumps the
serial, the hub's change-index pass runs in seconds, and `Edge.Reload`
picks the row up on its 2-second registry watch.

### 4.4 Tenancy: one predicate for serving and publishing **(R1-6, R1-12)**

`edge.FleetServeEligible(rt registry.Route, hub bool, owners map[string]string) (ok bool, why string)`
decides whether a row may take the fleet arm, and is the one place the
rule is written:

- a forward row: eligible only when `hub`, `rt.InertForward()`, its
  `Region` is a fleet placement, the fleet is in `owners`, and the raw
  `rt.Account` is non-empty and equals the owner;
- any other fleet-placed row that would take the fleet arm (no `Tunnel`,
  `hub` true): when the raw `rt.Account` is empty, eligible (the approved
  pre-account compatibility case, logged); when the raw `rt.Account` is
  non-empty and fails `release.ValidAccount`, refused; otherwise eligible
  only when `release.RouteAccount(rt)` equals the owner, and a fleet not in
  `owners` is refused (R1-12: the raw field is checked BEFORE
  `RouteAccount`, which turns an empty or invalid account into
  `OpsAccount`, `adopt.go:1363`, so an invalid account is never mapped to
  `bab` and passed on the ops account's own fleet; controller ruling,
  preflight 4.1, Task 4). The `hub` argument gates forward rows only:
  whether a non-forward row reaches the fleet arm is the caller's dispatch
  (`Reload`: tunnels enabled, as today), and wherever it does, this account
  rule holds (Task 4: Reload passes `e.tunnels != nil &&
  edge.HubArmed(os.Getenv)`, the one hub test, which `internal/host`'s
  `hubArmed` now calls);
- any row that does not take the fleet arm: not this predicate's
  business (unchanged dispatch, including a hand row's socket fallback on
  a box with no hub).

Callers:

- `Edge.Reload` reads the fleets table before the routes loop (today it
  reads it after, `edge.go:1112`). A new first dispatch case for forward
  rows serves an eligible one through `fleetProxy` and gives an ineligible
  one no map entry: it never falls through to the `Tunnel` or socket arms.
  The existing fleet case asks the same predicate. No map entry means
  `Allowed` is false. A forward host has no path map at the hub: path rows
  (`route_paths`) whose host is a forward row's are not folded into the
  map, so every path of a forward host resolves to the forward row, and
  the fleet edge, which holds the app's own paths, routes inside it
  (§4.8 relies on this; path maps for fleet apps are a non-goal).
- The edges-file writer (`internal/host/edgesfile.go:543-598`) reads the
  local fleets table once per write and the hub predicate from the same
  env test, and leaves out every row the predicate refuses, a forward row
  on a box with no hub, and with them every alias, instance catch-all and
  wildcard entry whose primary is left out. A forward row publishes no
  `assets` block. So a refused row is in no edges file, `KnownHost` never
  names it, and no issuer anywhere orders for it (`deploymentHost`,
  `edge.go:1363`; `certsync.go:207`). Task 6, as built: the writer asks
  the predicate about exactly the rows `Reload` asks it about (every
  forward row; any other row only where `edge.TunnelsArmed`, `Reload`'s
  fleet arm, holds; elsewhere a fleet-placed row keeps its old path), in
  `Reload`'s order (sidecar, readiness, then the fleet arm). A withheld
  name is also taken out where another row's alias carries it, a platform
  alias whose source is withheld goes with it, a forward host's path rows
  do not count toward its published owner, and a wildcard entry (both
  halves) whose claim's primary is refused (named by its catch-all
  alias, its plain alias or its own row, including a platform alias
  dropped with a refused source) is left out, so it is in no issuer's
  delegated set; a parent no refused claim derives (certificate-only,
  regional) is unchanged. Aliases resolve as `Reload`'s alias fold does,
  through earlier aliases in name order. The box's own wildcard source is
  closed at its writer: the alias pass derives no `wildcard_domains` row
  for a Wildcard claim whose primary the same rule refuses (the agent
  hands the rule in as `AliasReport.FleetRefused`), and retires an
  earlier one, so a hub that is the elected issuer orders no wildcard for
  it either. This covers every claim shape, including a named-Route claim
  whose own host is another local route of its tenant, which the writer
  cannot trace. All three (Reload, the writer, the alias pass) take the
  refused set from one function, `edge.FleetArmVerdict`, over the listing
  each read (Task 6 fix round 3), so they cannot disagree about a row's
  readiness or a platform alias of a refused source. The one thing
  the file cannot say is `refusedUnder`: a refused name under another
  row's served `*.<parent>` is not in the file (`KnownHost` is exact), and
  a far edge that dials it through that catch-all reaches the hub, which
  refuses it.

The source of the owner is the hub's local `fleets` table, written only by
the console and already the authority for tunnel credentials and the store
door's scope. Records themselves are console-written; a door-backed fleet
box cannot write one (`aclWrite`, `storedoor.go:644`).

### 4.5 Bindings and box choice **(R1-1, R2-3)**

`ReconcileFleetBindings` changes in four ways:

1. A binding is applied only when the object's key equals
   `fleetBindingKey(b.Fleet, b.Host)`. A body naming another fleet or host
   than its key is skipped and logged.
2. It is applied by one conditional registry write, never by a check
   followed by a separate write (R2-3: today's check at `fleetbind.go:255`
   and the hostname-only `SetFleetBox` at `registry.go:2761` can straddle a
   `PutForward` that moves the row to another fleet):

   ```sql
   -- SetFleetBoxIf(host, fleet, label)
   UPDATE routes SET fleet_box = ?label
    WHERE host = ?host
      AND region = 'fleet/' || ?fleet
      AND kind <> 'sidecar'
      AND EXISTS (SELECT 1 FROM fleet_boxes
                   WHERE fleet = ?fleet AND label = ?label AND status = 'active')
   ```

   One statement in the one registry file (`fleets` and `fleet_boxes`
   live in the same `registry.db`, `fleets.go:190`), so SQLite evaluates
   placement, kind and membership in the same write. No row affected is
   not an error: the binding no longer applies, and it is logged once.
   It applies to forward rows and to fleet-placed hand rows alike, as the
   bindings pass does today.
3. The pass's own pre-checks (route exists, not a sidecar, placed on the
   binding's fleet, `FleetBox` differs) stay as a cheap filter, and decide
   nothing: the write decides.
4. It runs on the hub only (the same predicate as §4.3 step 2). Only the
   hub holds rows the fleet arm serves.

So a box can steer only its own fleet's hosts, to an active box of that
fleet, as of the instant of the write. A binding validated for fleet A
whose host moves to fleet B before the write changes nothing; a later
binding from B's own box stamps it.

Box choice: the forward row starts with no `FleetBox`, so the hub takes
the first connected box. Single-box fleet (the witness): fully correct.
Multi-box fleet, unchanged by 1a: every box of the fleet mints the
record's row, the instance runs where its lease is held, and the hub
routes to the bound box or else the first connected one, which may lose
the lease race and answer 503 with `Retry-After`. The binding lags a move
by up to one bindings pass (about 5.5 minutes). 1b owns this.

### 4.6 Retirement and moves

| event | forward row |
|---|---|
| record deleted | retired on the next whole pass, confirmed against the bucket |
| app trashed, marker read, not production | retired (`removable`), confirmed with a fresh-store read |
| app trashed but flagged production, or marker unreadable | kept; nothing minted (`declineMint` without `removable`) |
| app placed back on the platform | retired; the instance pass mints the real row afterwards in the same pass |
| app placed from the platform onto a fleet while the hub held its instance row | two passes (preflight 4.7): pass 1 finds the instance row, leaves it and logs the host; the instance pass then retires that row as record gone; pass 2 mints the forward row. Seconds apart on the change index, the host unreachable in between |
| app placed on another fleet of the same account | rewritten by `PutForward`, `FleetBox` cleared |
| fleet's owner changes, or the fleet row goes | the edge stops serving on its next reload; the pass retires |
| every box of the fleet detached | kept; 503 `fleet unreachable` with `Retry-After` |
| hub stops being the hub | that box's pass retires its forward rows; the new hub mints |
| a read failed, or the scan was partial | nothing retired |

### 4.7 Rows already at the host, and `apps place` **(R1-7)**

The forward phase never converts, overwrites or deletes a row that is not
a forward row. Whatever holds the host (a hand row, a legacy placed row
from `apps place`, another app's row) stays as it is and the host is
reported (§4.3 step 4). railsdemo keeps serving through its hand row;
removing it is an operator step for later, with Paul's approval, after
which the forward row appears on the next pass. A legacy placed
`Provisioned` instance row likewise stays, served as today and still not
retired; the plan lists any such rows on dev and flagship (read-only) and
their removal is approved per row.

`placeAppTarget` stops calling `reg.SetPlacement` on the console box's
rows (`fleets.go:817-829`) (Q5, fixed), so no new legacy placed row is
made.

As built (Task 11, controller rulings): a place onto a fleet writes no
row. An unplace writes one thing to rows: it clears a fleet placement from
the app's own non-forward rows on the console's box
(`clearLegacyPlacement`, through `registry.SetPlacement(host, "")`, whose
statement skips a forward row), before the records. The reason is the
store's placement column: an unplace writes `""`, which is also "never
placed", and `appPlacement` (instance create's inheritance), the startup
backfill (`sealkey.go` `backfillAppPlacements`) and `fleetPlacedApps` then
fall back to the rows. Those three read the rows through
`legacyFleetFromRoutes`, which skips forward rows: a forward row follows a
record already placed and is never a legacy placement. Without both, an
unplaced app would get its old fleet back from a legacy row, or from its
forward row until the hub's next pass retires it. Unplacing an app whose
legacy row is served through the fleet arm stops that, as an unplace
always has.

The held-host REASON (FPR-C08) is shown only where the row at the host
does not take requests toward the record's own fleet: a legacy row of the
same app whose `Region` is the record's fleet and whose raw `Account` is
the record's or empty is served there by the fleet arm
(`edge.FleetServeEligible`), so it shows none.

A stated limitation: the console's fleet page (placed apps, and the apps
its form offers) and the account Fleet tab read the rows. After a place,
an app shows as not placed until the hub's passes have run (two passes
from the platform, §4.6: seconds on the change index), and an app whose
host another row holds never shows as placed there; `instances list`
names that case (FPR-C08). Accepted (controller ruling, Task 11).

### 4.8 Request policy: enforced once, at the hub; the gate at the fleet edge **(R1-2, R1-3)**

Rate limit, plan throttle, lapse page, upgrades. Enforcement for a
forward row happens at the hub; the fleet edge keeps exempting tunneled
requests, unchanged. The selectors that name `instance` admit a forward
row too, with the app's own settings:

- `rateAdmit` (`ratelimit.go:124`): `Kind != "instance" && !IsForward()`;
  the forward row carries `RateLimit`, so `up.rate` (`edge.go:1004`) is the
  app's setting and the plan ceiling applies by account;
- `planThrottleOf` (`planthrottle.go:53`) and `trackUpgrade`
  (`planthrottle.go:99`) the same; `planThrottleFor`
  (`internal/host/plans_pass.go:208`) the same;
- `planDisabledFor` already keys on account and host, kind-free.

The gate. The hub never interprets a gate on a forward row: the row's
`Gate` is empty and the hub forwards every path to the fleet edge, which
holds the record's gate on its own row, renders the form, checks the
password, sets and strips the cookie (`internal/gate/gate.go`).

For a forward host the hub does no gate work at all **(R2-1)**. The
branch point is where `ServeHTTP` decides a request is a login POST,
after the host lookup and before the body is read (`edge.go:1798`):

```go
// edge.go:1798, today:
//   loginPost := r.Method == http.MethodPost && r.URL.Path == gate.LoginPath
loginPost := r.Method == http.MethodPost && r.URL.Path == gate.LoginPath &&
	!up.route.IsForward()
```

`loginPost` has exactly two readers (`edge.go:1799` and `:1966`), so this
one change does three things for a forward host: the body is not bounded,
not parsed and not drained (`:1799-1803`); the upstream is not
re-resolved by `next` (`:1819-1827`), which is also unnecessary because a
forward host has no path map at the hub (§4.4) and so `up` is already the
forward row for every path; and the ungated-route 404 (`:1966`) does not
fire. With `Gate` empty, `Admit` (`:1970`) is not called. The request,
its body untouched and its `Content-Length` true, goes through `fleetProxy`
to the fleet edge, where the same code runs on the box's own row (which
carries the gate) and `gate.login` parses the form.

The gate parses with `ParseForm` (`gate.go:129-136`), which reads
`application/x-www-form-urlencoded` bodies only; the gate's form posts
that encoding. A multipart POST is judged as carrying no password on the
fleet edge, exactly as it is on a platform edge today. The witness (§8)
posts an ordinary urlencoded browser form with a right and a wrong
password through both edges, and a multipart form, which must get the
same wrong-password page it gets from a platform-hosted gated route.

The gate's same-origin check reads `Origin` against `r.Host`, which
`fleetProxy` preserves (`edge.go:3110-3116`). The cookie is host-only and
`Secure`; the browser holds it for the public name and the hub passes it
through untouched.

Caches, which the gate makes load-bearing: the hub cannot see the fleet
edge's gate, so it must never answer a forward row from storage.

- The response cache: `cacheable` (`edge.go:2083`) gains `&& !up.route.IsForward()`
  (Q2, fixed: the purge stops at the box, and a gated page cached at the hub
  would be served without the cookie).
- The asset cache: `localAssetCatch` (`assetcatch.go:256-275`) refuses a
  forward row, which also refuses the hop fill (`serveAssetFillForHop`,
  `assetcatch.go:354`, goes through it). The edges file publishes no
  `assets` block for one (§4.4), so no far edge catches for it either.

The guard (hard and probe checks) and analytics run at the hub, as for
any route, and the fleet edge skips them for tunneled requests.

### 4.9 Certificates and TLS **(R1-6)**

TLS ends at the hub. An eligible forward row is in the hub's map and in
its edges file, so the hub's own policy and a separate issuer both admit
it; the first handshake orders, or a wildcard the deployment issues covers
it; on a multi-box deployment the hub serves the issuer's copy once its
mirror picks it up. A refused row is in neither the map nor the file
(§4.4), so it drives no order anywhere. Custom domains get theirs as any
alias does.

### 4.10 Other platform boxes and DNS

The hub's edges file lists an eligible forward row as `role: home` with
its account and app. A request landing on another platform box backhauls
to the hub (`homemap.go`), one hop. No DNS record is written or changed.
Steering is not asked for: the forward row carries no `Steering`.

### 4.11 Custom domains, catch-alls and platform names **(R1-10, R1-11)**

- An attached custom domain: the hub's alias pass sees a local primary
  and writes the alias; the edge folds it onto the forward row's proxy; the
  edges file publishes it under the §4.4 rule.
- An instance catch-all (`<slug>.<custom-parent>`): derived from the
  forward row's `Slug` (`aliases.go:170`), which the forward phase
  converges. Covered by a test through both edges.
- Platform names: none in 1a. The domains pass picks a source with a
  socket, an address or a static channel (`firstReadyUpstream`,
  `internal/domains/reconcile.go:823`), and a forward row has none, so it
  mints nothing from one. Stated, tested, and left so: widening it would
  make a domains-owned forward-shaped row, and ownership would stop being
  disjoint (§4.3).

### 4.12 Headers and metering

The forward row has no `Version`, so the hub stamps nothing and the box's
header reaches the client once. Usage: the hub meters what it forwards
(`edge.go:1902`), the platform's egress; 1a does not change the box's
meter.

### 4.13 Hibernation and wake

The hub never manages a forward row (`viaTunnel`; no `Hibernate`, no
`Runtime`, `ActivatorManaged` false, `internal/activator/layout.go:65`). A
sleeping native instance wakes on the box when the tunnel delivers the
request; a rootfs instance is resident.

### 4.14 Failure modes

| what fails | what a visitor sees | why |
|---|---|---|
| fleet box or its tunnel down | 503, `Retry-After: 2`, after at most ~10 s of reap | `errFleetDark`; fleet channels ping every 5 s, 5 s deadline (`tunnel.go:58-59`) |
| tunnel drops mid-request | 502 | `fleetProxy`'s other transport errors |
| box up, its own row not minted yet | the box's unknown-host answer | the box's pass has not run |
| instance failed on the box | whatever the box answers | the hub forwards |
| hub down | the host is down | the hub is a single point for its fleets, as today |
| owner mismatch, unknown fleet, non-inert forward row | TLS refusal, as for an unknown host; no order anywhere | §4.4 |
| record deleted or app trashed | TLS refusal after the next whole pass | §4.6 |
| rate limit or throttle hit | 429 from the hub | §4.8 |

### 4.15 Every other reader of a forward row **(R1-4, R1-9, rev 2)**

The plan's first task re-runs this audit over every `reg.List()` reader
and every `Provisioned` selector, with a table test (§8). Known:

Must ignore it, and why that holds:

- Root adopt, capability, fast sweep, config sync: `release.Adoptable`,
  `SidecarAdoptable`, `CapabilityRoute` select `instance` or `sidecar`.
- Named-unit delivery and restart (no `Unit`), rootfs and the activator
  (no `Runtime`, `ActivatorManaged` false), Litestream (`ops.FleetDBs`, no
  `DBPath`), seed passes (`seedreconcile.go:174`), layout, scheduled work,
  build-state refresh (`keepsBuildState`, `internal/host/buildstate.go:367`,
  false).
- **Retention (rev 2).** `retentionPass` (`internal/host/retention.go:50-110`)
  prunes releases for every app with a row on the box, protecting that
  box's versions and the platform box reports. A forward row would have
  brought fleet apps into the hub's retention, and fleet boxes' versions
  are not in those reports, so the hub could have pruned the build box-1
  runs. Its selection skips `IsForward()` rows: fleet apps keep today's
  rule, pruned by no platform box (and never by a fleet box, spec F6).
- The instance pass's removal (§4.3), and the domains pass's whole-app
  trash loop (§4.3, R2-5).
- **Canary status (R2-4).** `countExpiredCanaries`
  (`internal/host/agent.go:3356`), called on every 5-minute status tick
  (`agent.go:4333`), resolves the channel pointer of every non-`Platform`
  canary route. A forward row keeps `Channel` for display, so it would
  have cost one pointer GET per (account, app, channel) per tick for a
  canary the hub does not run. It skips `IsForward()` rows; the fleet box
  counts its own.

Reads it, safe with no change (checked for rev 3):

- `layoutReversalIncomplete` (`internal/host/systemapply.go:1335`, root):
  classifies every row; an inert forward row has no socket and no
  journal, so it is neither fenced nor in conflict (`activator.Classify`,
  `internal/activator/layout.go:95-115`, conflicts only with
  `ActivatorManaged` peers). A planted journal could make it read fenced,
  which blocks a layout reversal: the safe direction.
- The staged-version sweep (`internal/host/versionsweep.go:64-79`) pins
  `Version`, `PrevVersion`, `GoodVersion`, all forbidden on a forward row.
- The egress nudger (`internal/host/egress_nudge.go:107-125`): a row with
  no `EgressAllow` and no expiry sends nothing.
- Restart, proof asks, socket advice, alias sockets, sidecar wake
  (`restart.go:71`, `proofask.go:134`, `proofroot.go:111`,
  `socket_advice.go:35`, `aliassocket.go:54`, `sidecarwake.go:51`): select
  `Adoptable`, `instance`, `Platform` with a socket, or sidecars.

Must treat it correctly, with a change:

- **Root egress (R1-4).** `boxWhollyNested`
  (`internal/host/egress_source.go:59-108`) refuses any kind it does not
  know (`:85`), and root's egress source closes private egress for every
  local instance when it does (`:255`). It gains one case ahead of that
  refusal: a forward row that is `InertForward()` runs no local process
  and is skipped; a forward row that is not inert is refused with its own
  reason; every other unknown kind is still refused. The independent
  runtime evidence (`railEvidence`) is untouched. Root code: claimed in
  §7.
- Request policy (§4.8), caches (§4.8), edge dispatch and publication
  (§4.4), bindings (§4.5).

Must include it, unchanged: the alias pass, analytics' switch (by account
and app), the plans pass (limits by account), telemetry.

Console, which shares the registry: the fleet page's placed-apps list
(`fleets.go:1301-1307`) and the placement readers (`accountfleet.go:144`,
`regionfacts.go:118`) already read fleet-placed rows as placed, which is
now right for apps born placed. Instance health
(`apiinstances.go:405-420`) skips a forward row so a fleet instance keeps
its fleet answer.

## 5. Provider boundary

No cloud API. The forward phase reads records the scan already read and
the local registry; the edge reads the registry; DNS is the deployment's.
Works the same on any provider and with no cloud.

## 6. Request budget **(R1-9)**

Per box per day with nothing changing. `P` = instance passes a day on the
hub (the 5-minute backstop, about 262, plus change-driven passes), `A` =
fleet-placed apps that gain a forward row, `C` = their accounts not
already represented on the hub, `N` = platform boxes, `F` = directories
under `fleets/`, `B` = binding objects.

| reader | before | after |
|---|---|---|
| instance pass, record bodies | read on every platform box | same (no new record read) |
| instance pass, trash markers (hub) | in-scope apps: marker, then manifest | + `A` marker GETs per pass in the trash-only prefetch, no manifest, seed or policy read (R2-4): `A x P` |
| trash removal confirmation, production flag | on a removal only | same, for forward retirements |
| canary status, `countExpiredCanaries` (every 5-minute status tick) | 1 pointer GET per canary (account, app, channel) on the box | unchanged: forward rows skipped (R2-4); a canary forward row would have cost 288 GETs a day |
| alias pass, instance catch-alls (R3-2; every alias pass: the 5-minute loop, `agent.go:3891`, and each change-index pass, `changeindex.go:333`) | per catch-all claim whose app has a provisioned row on the box | + per instance catch-all claim of a forward app: one `List` of the app's instance records per pass (`deriveInstanceAliases` -> `labelHosts` -> `InstanceLabelCountsJudged`, `internal/domains/aliases.go:179`, `:722`; `claims.go:322`), and, for each host in a label group of two or more, one lifetime observation per pass (`claims.go:406`; `LifetimeJudge.Observe`: the record and its incarnation slot, at least 2 GETs, more on a retried round). So `K x Pa` LISTs and about `2 x D x Pa` GETs, `K` the forward apps' catch-all claims, `D` their hosts in duplicate-label groups, `Pa` alias passes a day (at least 262). Zero for an app with no instance catch-all, which is every fleet app today |
| domains pass (housekeeper, apps domain set) | per its own selectors | unchanged: trash loop skips forward rows (R2-5), sources never pick one (R1-11); DNS and TLS stamps read no bucket |
| telemetry (hub; index armed) | per hosted (account, app) | + up to 2 GETs per new pair per scope change and per 30-minute backstop: `<= 2 x 48 x A` (account key shared when the account already has rows) |
| telemetry (index off) | 2 GETs per pair per pass | + `2 x A x` telemetry passes |
| plans pass (plans on) | 1 limits GET per represented account per pass | + `C` per pass |
| retention | per hosted app | unchanged: forward rows excluded (§4.15) |
| build states, alias pass, edges-file assets | per their selectors | unchanged: forward rows excluded or read nothing |
| bindings pass | `1 + F + B` per pass on every platform box | on the hub only: saves `(N - 1) x 262 x (1 + F + B)` |
| edges file | written on change | one more PUT when a forward row appears or goes; readers' existing 30 s mirror |
| console floor and barrier (§9) | none | none in steady state; on each fleet create of a new name (rate-limited: the per-day create budget), one LIST of `control/system/router/` (one page per 1,000 keys, the release identities included) and one GET per published channel pointer (Task 9 R1); none on a create whose name has a row; on a channel move that crosses the floor, as the regional floor |
| fleet boxes | unchanged | unchanged |

So 1a is not free: each fleet app costs the hub about what a platform app
costs its home box (`P + 96` GETs a day with the index armed, plus the
account's limits reads where plans are on), and the bindings saving is a
fixed offset. At S3's GET price that is about a hundredth of a cent per
fleet app per day. No reader polls on its own timer: every one is an
existing pass gated as it is today.

The test: the production pass set (instance pass, telemetry, plans,
retention, build states, bindings, edges file, the status tick's
`countExpiredCanaries`, the domains pass, and production alias
reconciliation, `aliasPassReporting` with the box's judge in the context)
run over identical records and registry twice, once without and once
with a fleet-placed app on a `canary/*` channel and its forward row, with
a counting store keyed by object prefix. The baseline is not a bucket
without the app: both runs hold the fleet app's records, and they differ
only in the forward phase, dormant in the baseline (today's hub, which
skips a fleet-placed record at the fleet boundary) and armed in the
other, which mints the row. The difference must equal the
table's `A = 1, C = 1` row by row, with zero manifest, policy, seed and
channel-pointer reads for the forward app, and the edges file must gain
one PUT on the pass the row appears and one on the pass it goes (the
app's records deleted). The counts are those of the counting store,
which hides the store's optional interfaces, so every reader takes its
fallback path on both runs alike, as the telemetry rows are those of the
index off. Two more cases **(R3-2)**: the
forward app with an instance catch-all claim attached (the difference
gains exactly one instance-prefix `List` per alias pass, `K = 1`), and
the same with two of its instances sharing a label (it gains the two
hosts' lifetime observations per pass, `D = 2`).

## 7. Census **(R1-13, R1-4, R2-7)**

How the card is built, read from `internal/provision/plan14_root_reads_test.go`:
every top-level declaration in scope whose body has a read site (a
selection of a field of an `internal/registry` struct, a whole registry
struct, a file or env primitive, `:192-207`) is a unit, pinned by the
sha256 of its source; and every directory in scope has a source
envelope, the hash of all its files (`:397-405`). So a changed
declaration with sites shows as `body` or `sites`, a new one with sites as
`new`, a removed one as `removed`, and every directory touched re-pins its
envelope whether or not a unit changed.

Input sources are unchanged: the agent-writable `registry.db` (its
console-written `fleets` and `fleet_boxes` tables included) and the bucket
through the existing passes. What is added is read sites, listed here.
This is the list the card should show for rev 4. The builder runs
`make census-card` after every task, reconciles each unit it shows
against this list, and records any difference in this section (with the
reason) before `make census-propose`.

Envelopes re-pinned (seven): the root package `.`, `internal/registry`,
`internal/provision`, `internal/host`, `internal/edge`, `internal/release`,
`internal/domains`.

Units, by file (N = new, R = removed, otherwise a changed body or sites):

- `internal/registry/registry.go`: `Registry.SetFleetBox` (R); and every
  writer that gains `kind <> 'forward'` and reads a `Route` field in its
  body: `Upsert`, `UpsertUnlessRootfs`, `DeleteIfUnchanged`, and those of
  the §4.2 setter list whose bodies select a `Route` field. A setter whose
  body has no read site changes only the envelope. (`Route.IsForward`,
  `Route.InertForward`, `Registry.PutForward` and `Registry.DeleteForward`
  are in `forward.go`, below.)
- The writer guard's other files **(R3-3)**, each declaration below
  changed: `internal/registry/registry.go` also `upsertRoute`, `Delete`,
  `InstallLifetimeIf`, `SetHold`, `SetHoldIf`, `SetHoldIfSeq`, `HandHold`,
  `ReleaseHold`, `ReleaseHoldSeq`, `DeleteIfHold`,
  `DeleteIfHoldWithTimers`, `ClearNextDueIf` and the §4.2 setters;
  `internal/registry/routecas.go` `DeleteIfUnchanged`;
  `internal/registry/claimhold.go` `SetClaimHold`;
  `internal/registry/claimrows.go` `AdoptClaimRoute` (an existing unit,
  `claimrows.go:59`), `RetireClaimRows`;
  `internal/registry/coldhandover.go` `RestoreClaimRows`;
  `internal/registry/recoveryhandover.go` `RebindClaimRows`;
  `internal/registry/importjournal.go` `SwapForImport` (an existing unit,
  `importjournal.go:291`), `insertRouteTx`, `CloseImportGate`,
  `CommitImport`, `RestoreImportRoute`;
  `internal/registry/aliassocket.go` `RepointPlatformSocket`,
  `carryAliasesTx`. Those with read sites appear on the card as `body` or
  `sites`; the rest move only the `internal/registry` envelope. Callers in
  other packages are unchanged (§4.2).

  Task 3's card, reconciled with this list. Every declaration named above
  is on it except `SetDNSStatus` and `SetCertExpiresAt` (exceptions,
  unchanged). `body` (sites unchanged): `RepointPlatformSocket`,
  `carryAliasesTx`, `AdoptClaimRoute`,
  `CloseImportGate`, `CommitImport`, `insertRouteTx`, `ClearNextDueIf`,
  `DeleteIfHold`, `DeleteIfHoldWithTimers`, `HandHold`,
  `InstallLifetimeIf`, `ReleaseHold`, `ReleaseHoldSeq`, `SetAccount`,
  `SetArgs`, `SetHoldIf`, `SetHoldIfSeq`, `SetInstancePaths`,
  `SetNextDue`, `SetServingVersion`, `SetVersions`, `SetWorkerLimits`,
  `Upsert`, `UpsertUnlessRootfs`, `DeleteIfUnchanged` (`IsForward()` is a
  method call, not a field read). `sites`, each `+registry:sql`: `Delete`
  and every setter that errors on an unmatched host (`SetAssets`,
  `SetBacking`, `SetBuildState`, `SetCaps`, `SetChannel`, `SetChannels`,
  `SetChannelsAndEnvironments`, `SetDBPath`, `SetEnvironment`,
  `SetEnvironments`, `SetGate`, `SetGoodBuild`, `SetHA`, `SetHold`,
  `SetPolicy`, `SetProvisioned`, `SetRateLimit`, `SetReplica`,
  `SetReplicas`, `SetReplication`, `SetSeed`, `SetSeedSource`,
  `SetStatus`, `SetStatusNamed`, `SetSteering`, `SetTunnel`, `SetUnit`,
  `SetUpdateSettings`, `SetUpstreams`): the no-match answer now reads
  `r.sql` once more, to tell a forward row (`ErrForwardRow`) from no row;
  that read decides the error, never a write. `SetHibernate` and
  `SetPlacement`: `+whole:Route` (their existing follow-up `Get` now also
  answers `ErrForwardRow`). `SwapForImport`: `+registry:Host`,
  `+registry:Original`, `+whole:Route`; `RestoreImportRoute`:
  `+registry:Original`, `+whole:Route` (each refuses a forward original
  or next before anything). `reads`: `upsertRoute` (`+registry:Host`, the
  forward check on a refused conflict); `SetClaimHold`
  (`+whole:claimTransaction`, the forward check on its transaction);
  `RestoreClaimRows` and `RebindClaimRows` (`+registry:Host`,
  `+registry:Route`, `+whole:Route`, `+whole:claimTransaction`, and
  `-registry:sql`: their `CREATE TABLE IF NOT EXISTS cold_handovers` and
  `recovery_rows` moved from `r.sql` into the claim transaction, after
  the forward check, so a refusal leaves no table behind);
  `RetireClaimRows` (`+registry:Host`, `+registry:Kind`,
  `+whole:claimTransaction`: Task 3's fix round 1 checks each route
  target's host on the transaction before the saved-retirement shortcut,
  so a replay over a forward row refuses before `archive` too). The
  three bulk setters (`SetChannels`, `SetEnvironments`,
  `SetChannelsAndEnvironments`) also check every host of the batch on
  their transaction before the first UPDATE (fix round 1); that adds no
  read site beyond the `+registry:sql` above.
  Differences from the list above, all recorded here: `importRowTx`
  (`importjournal.go`, `+whole:Route`) is a changed unit the list did not
  name: the import's own-row check now answers `ErrForwardRow` for a
  forward row, for `CloseImportGate` and `RestoreImportRoute`.
  `forwardAt` (`forward.go`, N, `+file:QueryRow`) is a new unit the list
  did not name: the one `SELECT kind` every guarded writer uses.
  `noRoute` (`forward.go`) has no read site and moves only the envelope.
  The root package (Task 3's FPR-C01 step and its fix round 1): FPR-C01
  takes precedence on a forward target. `runAdd` (`sites`,
  `+whole:Route`: it reads the row as soon as the host is known and
  refuses a forward one before every other check, the regional-domain
  claim read and the flag checks included); `runRemove` (`reads`,
  `+whole:Route`: a `Get` and the forward check before `Delete`);
  `runRoute` (`sites`, `+registry:Host`, `+whole:Route` x9: it opens the
  registry once the `--host`/`--app` selector resolves and calls
  `refuseForwardTargets` before every flag, value and row check, the
  `--app` batch's collection, skip diagnostics and `suffixRail`
  included); `runRouteGrant`, `runRouteHibernate`, `runRouteBacking`,
  `runRouteUnit`, `runRouteReplication` (`sites`, `+registry:Host` each:
  the write error goes through `refuseForwardWrite`, so a forward row
  that took the host after the read also answers FPR-C01). New units in
  `cli.go`: `forwardRouteRefusal` (N, `+registry:App`, `+registry:Host`,
  `+registry:Region`: FPR-C01's three values), `refuseForwardRoute` (N,
  `+whole:Route` x2), `refuseForwardWrite` (N, `+whole:Route`: reads the
  row again for FPR-C01) and `refuseForwardTargets` (N, `+registry:App`,
  `+whole:Route` x4: the `--host` row or every row the `--app` batch
  selects). `refuseForwardBatch` has no read site. The root envelope `.`
  re-pins. All of these only read an agent-written row to refuse; none
  writes.
- `internal/registry/forward.go` (a new file; the plan puts the forward
  row's writers here rather than in `registry.go`): `Registry.SetFleetBoxIf`
  (N, Task 1). Task 1's card shows it with `+file:Exec`,
  `+registry:Changed`, `+registry:remote` x2, `+registry:sql`,
  `+whole:remoteClient` x2: the remote-or-local shape every narrow setter
  has. Task 2 adds, all N:
  - `Route.IsForward` (`+registry:Kind`);
  - `Route.InertForward` (one `+registry:<field>` site for each of the 50
    forbidden fields of §4.2, nothing else);
  - `Registry.PutForward` (`+file:Exec`, `+file:QueryRow`, the declared
    fields it copies from its argument: `+registry:Account`, `App`,
    `Channel`, `RateLimit`, `Region`, `Slug`; `+registry:Host` x3,
    `+registry:Kind`, `+registry:remote` x2, `+whole:Route` x3,
    `+whole:remoteClient` x2; no `+registry:sql`, as it writes through
    `inImmediateTx`'s transaction);
  - `Registry.DeleteForward` (`+file:Exec`, `+registry:Changed`,
    `+registry:remote` x2, `+registry:sql`, `+whole:remoteClient` x2);
  - `var putForwardSQL` (`+registry:Column`, `+registry:Type`,
    `+whole:ForwardColumn`): PutForward's statement, whose conflict arm is
    built once from `ForwardForbidden`, so it reads that literal's fields.
    Not foreseen by rev 4; a unit because it is a top-level declaration
    with read sites. It reads only a package literal.

  `KindForward`, `ErrForwardRow`, `ErrHostHeld`, `forwardShape`,
  `ForwardForbidden` and `remote.go`'s `remoteErrors` (the two new
  sentinels appended) have no read site and move only the
  `internal/registry` envelope. The new struct `ForwardColumn{Field,
  Column, Type}` (preflight 1.5: an explicit literal, not derived) adds
  struct field names to the registry package, so Task 2's card also shows
  `changed registry schema`, closed by re-pinning the schema at Task 14.
- `internal/registry/remote_dispatch.go`: `Registry.dispatchRemote` (the
  three new cases, `SetFleetBox` gone). Task 1's card shows it as `sites`
  (`+registry:Changed`, `+registry:Fleet`: the `SetFleetBoxIf` case reads
  the request's `Fleet` and answers `Changed`). Task 2's two cases bring the
  card to `+registry:Changed` x2, `+registry:Fleet`, `+registry:Host`,
  `+registry:TValue`, `+whole:Route`: `PutForward` reads the request's
  `TValue` (a whole `Route`), `DeleteForward` reads its `Host` and answers
  `Changed`.
- `internal/provision/reconcile.go`: `Reconcile` (forward phase, trash-only
  prefetch, `retirable` guard); the forward phase's own helpers (N), named
  by the plan; `ReconcileConfig` (the `FleetOwners` field; envelope unless
  a site).

  Task 10's card, reconciled with this list. `Reconcile`: `body`, read
  sites unchanged (174): the scan's collection, the trash-only prefetch,
  the phase call, the instance loop's skip of a host a forward row holds
  and the `retirable` guard read only records, local maps and
  `Route.IsForward()` (a method call, not a field read). `ReconcileConfig`
  (the `FleetOwners` field) has no read site and moves only the
  `internal/provision` envelope. The phase's helpers are in a new file,
  `internal/provision/forward.go`, not in `reconcile.go`; the four with
  read sites are N on the card: `forwardCurrent` (`+registry:Account`,
  `App`, `Channel`, `Provisioned`, `RateLimit`, `Region`, `Slug`,
  `Status`, each x2: the existing row against the wanted one),
  `forwardPhase.mint` (`+registry:Account`, `+registry:App`,
  `+registry:Kind`, `+whole:Route` x4: the held-host line names the
  holding row), `forwardPhase.run` (`+registry:Host`, `+whole:Route` x7:
  the pass's own `reg.List`) and `forwardView.retirements`
  (`+registry:Host` x5, `+whole:Route`). `forwardRowFor`,
  `decideForward`, `forwardView.decide`, `forwardPhase.held` and the
  `forwardDecision` constants have no read site. A difference from the
  list above, recorded here: `internal/provision/seedreconcile.go`
  `retireAbortedSeedRow` (`body`, read sites unchanged, 15) gains
  `rt.IsForward()` in its guard (Task 7's carry: a forward row is never
  handed to its retirement, whose ClaimRetire hook would not refuse one as
  `reg.Delete` does). All of these are the agent's own pass, reading its
  own registry rows; none is a root read and none adds a bucket write.
  Task 10's fix round 1 (failed-read hosts disputed; armed, the collision
  given neither in the mint loop) shows the same card: `Reconcile` body,
  sites unchanged (174), the same four N units, no new unit; its 9B8
  digest is re-pinned again.
  Task 10's fix round 2 (a colliding host's import journal waits, and the
  removal phase keeps a colliding host's row) changes the card:
  `Reconcile` moves from `body` to `sites` (`+registry:Account`,
  `+registry:App`, `+registry:Host` x2: the removal phase's collision
  guard, its log line and its report mark read the row it keeps), and
  `internal/provision/seedreconcile.go` `journalPass` is a changed unit
  this list did not name (`sites`, `+registry:Host` x2,
  `+registry:SeedID`: the waiting journal's host check and log line).
  Both read only the agent's own registry rows and journal rows and
  write less, never more. Both 9B8 digests are re-pinned (`journalPass`:
  key-site, `key:RecordKey`, unchanged).
- `internal/domains/reconcile.go`: `Reconcile` (trash-loop skip).
- `internal/domains/aliases.go`: `ReconcileAliasesReport` (no wildcard
  parent for a refused primary; Task 6 fix round 2, card under
  `edgesfile.go` below).
- `internal/host/agent.go`: `boxProvisionConfig`, now `BoxProvisionConfig`
  (hub predicate; the owner map, reading `Fleet.Name` and
  `Fleet.Account`, is `internal/host/hub.go` `hubFleetOwners`, Task 12);
  `fastConvergeLoop` (Task 12: its pass config call); `instancesLoop`
  (hub-only bindings); `countExpiredCanaries` (skip). The hub predicate `hubArmed`
  is in a new file, `internal/host/hub.go`. Neither `instancesLoop`'s
  change nor `hubArmed` shows on Task 1's card: `hubArmed` reads its
  environment through its `getenv` parameter and `instancesLoop` gained
  only a call, so neither has a read site, and both move only the
  `internal/host` envelope.
- `internal/host/fleetbind.go`: `ReconcileFleetBindings` (key check,
  `SetFleetBoxIf`).
- `internal/host/edgesfile.go`: `edgesFileWriteClaims` (eligibility,
  fleets read, no `assets` for forward rows).

  Task 6's card, reconciled with this list. `edgesFileWriteClaims`:
  `reads` (`+registry:Account`, `+registry:Host` x7, `+registry:Name`,
  `+whole:Fleet` x2, `+whole:Route`, `+whole:RoutePath` x7; keeps
  authority, task F,J1): the `ListFleets` read and the owner map
  (`Fleet.Name`, `Fleet.Account`), the predicate call, the `withheld` and
  `forwards` marks, the platform-alias source check, the path rows of a
  forward host left out of its owner, the catch-all whose primary was
  withheld, and the alias loop now taking its primary from the served
  rows (`owners`) rather than from the growing map. Fix round 1 (Astra
  P1, P2) changes the card to `+registry:Account`, `+registry:Alias` x5,
  `+registry:Host` x5, `+registry:Name`, `+whole:Fleet` x2,
  `+whole:Route`, `+whole:RouteAlias` x2, `+whole:RoutePath` x7,
  `+whole:WildcardDomain` (same class, keeps authority, task F,J1): the
  alias loop replays Reload's alias fold (`resolve`, the served rows then
  every alias by name, each through the map as it grows, an alias of a
  fleet-refused row not folded), so a served chained alias is published
  with its root primary's owner and target; and `certRefused` (the
  withheld rows and every platform alias dropped with its withheld
  source) with `parentRefused` (a wildcard parent whose claim's primary,
  named by its `*.<parent>` alias, its plain alias or its own row, is
  certificate-refused) leaves out both halves of that parent's entry, so
  no separate issuer's `WildcardParents` or delegated set holds it. Rows
  read, all already read in the pass. Fix round 2 (controller ruling on
  the hub's own wildcard source) moves the fleets read and the predicate
  call into `internal/host/hub.go` `fleetServeRefusal` (new, `+registry:Account`,
  `+registry:Name`, `+registry:Status`, `+whole:Fleet` x2, `+whole:Route`:
  `edge.FleetServeEligible` with `edge.HubArmed`, judged on every forward
  row and, where `edge.TunnelsArmed`, every other row; a forward row that
  is not ready refused), which the writer and the alias pass both call, so
  `edgesFileWriteClaims` shows as `sites` (`+registry:Alias` x5,
  `+registry:Host` x5, `+whole:Route`, `+whole:RouteAlias` x2,
  `+whole:RoutePath` x7, `+whole:WildcardDomain`). `internal/domains/aliases.go`
  `ReconcileAliasesReport`: `sites` (`+whole:Route`): a Wildcard claim whose
  primary `AliasReport.FleetRefused` refuses derives no `wildcard_domains`
  row, and an earlier row goes with the pass's ordinary removal; the
  catch-all alias is derived as before. `AliasReport.FleetRefused` (an
  input field; `internal/domains` cannot import the edge) moves only the
  `internal/domains` envelope, and `aliasPassReporting` (`agent.go`), which
  sets it and returns an incomplete pass without running when the fleets
  table cannot be read, has no read site and moves only the `internal/host`
  envelope. Fix round 3 (controller ruling: the refusal decision lives in
  one place) replaces `fleetServeRefusal` (never released, gone) with
  `internal/edge/fleetforward.go` `FleetArmVerdict` (new, `+registry:Host`
  x3, `+registry:Status`, `+whole:Route` x3): over one listing, in
  Reload's order (a sidecar not judged; a row that is not ready not judged
  unless it is a forward row, which is refused; a forward row always
  judged by `FleetServeEligible`, any other row only where tunnels are on;
  a platform alias of a refused source refused with it), the refused set
  with reasons and the accountless notes. `Edge.Reload` serves by it (the
  card now shows `+registry:FleetBox`, `+registry:Host` x7, `+whole:Route`
  x3: the inline predicate calls and the per-arm marks are gone, one
  refusal check before the switch, the accountless note, the alias-fold
  skip and `refusedHosts` read the verdict), the writer publishes by it,
  and the alias pass derives by it through `AliasReport.FleetRefused`,
  now `func([]registry.Route) map[string]string`, called once on the
  pass's own listing (`ReconcileAliasesReport`: `+registry:Host`,
  `+whole:Route`). The host side keeps two thin adapters that decide
  nothing: `internal/host/hub.go` `fleetArmInputs` (new, `+registry:Account`,
  `+registry:Name`, `+whole:Fleet` x2: the fleets table where the edge
  reads it, and the hub and tunnels tests) and `fleetRefusedFor` (new,
  `+whole:Route`: passes the verdict's refused set through).
  `edgesFileWriteClaims`: `+registry:Alias` x5, `+registry:Host` x4,
  `+whole:Route`, `+whole:RouteAlias` x2, `+whole:RoutePath` x7,
  `+whole:WildcardDomain`. `Edge.Reload` moves
  from `+registry:Host` x9 to x10: the alias fold skips an alias whose
  primary is a refused row (`fleetRefused[a.Host]`), so a refused row's
  attached names are not served through an alias that carries the
  refused name. `edge.TunnelsArmed` (new, `fleetforward.go`: Reload's
  fleet arm, `CARLOS_TUNNEL_HOST` set) and `enableTunnelsFromEnv`, which
  now calls it, are not on the card: the env read goes through the
  `getenv` parameter, as `HubArmed`'s does, and both move only the
  `internal/edge` envelope. Envelopes re-pinned: `internal/edge`,
  `internal/host`. No unit on the card for Task 6 is missing from this
  list.
- `internal/host/egress_source.go`: `boxWhollyNested`, **runs as root**.
  The new case reads `Kind` and the forbidden columns of an
  agent-written row only to SKIP that row; every other refusal and the
  root evidence (`railEvidence`) are unchanged. The reviewer checks that a
  row can only skip itself, never another row, and that a non-inert
  forward row is still refused.
- `internal/host/retention.go`: `retentionPass` (skip).

  Task 7's card, reconciled with this list. `boxWhollyNested` (root):
  `sites` (`+registry:Host`, `+registry:Kind`): one case after the
  backing check and before the unknown-kind refusal, `rt.Kind ==
  registry.KindForward`, which `continue`s past that one row when
  `rt.InertForward()` (the 50 forbidden fields, read inside
  `InertForward`, a registry unit since Task 2) and otherwise returns
  false with `<host> is a forward row with a local backend`. An
  agent-written row can only skip itself: the case never returns true
  and never touches another row, so a flat, sidecar, unknown-kind or
  agent-user unit row beside it is still refused, and `railEvidence`
  still decides after the rows. Every unknown kind is still refused. A
  forward row with a non-empty `backing` is refused earlier, by the
  existing backing check; with a `unit`, the existing unit check reads
  its user first and the forward case refuses after it. No new file,
  path or command is read. `retentionPass`: `body`, read sites
  unchanged (10): a forward row brings its app into no pass (an
  `IsForward()` method call). `countExpiredCanaries` (`agent.go`):
  `body`, read sites unchanged (6): a forward row is skipped before its
  channel pointer is read. `internal/domains/reconcile.go` `Reconcile`:
  `sites` (`+whole:Route` x3, the new skip's `keptLive = append(keptLive,
  rt)`): the whole-app trash loop keeps every forward row, ahead of
  `DeleteIfUnchanged` (which refuses one anyway, Task 3), so a trashed
  fleet app's forward row is retired by the forward phase alone (Task
  10). No unit on the card for Task 7 is missing from this list, and
  none listed here for Task 7 is missing from the card. Envelopes
  re-pinned: `internal/host`, `internal/domains`. The selectors in
  "Root's own row readers" below are pinned, unchanged, by
  `TestReadersIgnoreInertForwardRows`.

  Task 7 fix round 1 (Astra P1; invariant: an inert forward row never
  enters local lifecycle processing). `internal/release/rootupdates.go`
  `RootUpdateInputs.routes` (root, `carlos adopt`): `sites`
  (`+registry:Host`, the log line's host). With root update inputs on,
  root reconstructs every registry host's route from its root
  installation (`Resolve`) before any adoption predicate runs, and one
  host without an installation aborts the pass. A forward row has none
  on the hub, so it stopped every resident's adoption. `routes` now
  leaves out every row whose `Kind` is `forward` before `Resolve`: an
  inert one silently, a non-inert one with a log line
  (`adopt: <host> is a forward row that is not inert; root leaves it out
  of the pass`). Both call sites (`adopt.go`, the recovery path and the
  main pass) go through it. The claim: the agent-written row is still a
  selector only. Its `Kind` (and, through `InertForward`, its forbidden
  fields) can only remove that one host from the pass, which is what
  deleting the row from `reg.List()` already does; it adds no host, no
  field of a resolved route, no file, path or command, and every
  resolved host keeps every check `Resolve` and the pass make. A
  non-inert forward row is left out rather than refused: no adoption
  predicate admits the kind, and refusing would let one malformed row
  stop every resident's updates, which is the fault this fixes (egress
  refuses instead because there refusing withholds an allow, the safe
  direction). Swept for other root passes that act on every registry
  host before a kind selector: none. Each root `reg.List()` reader
  filters first (`capabilityPass` by `CapabilityRoute` and the exec
  candidate test, `restartPass` by `restartCandidates`, the root restart
  request pass from root installations, not the registry, `proofRoot` by `Adoptable`, config sync by `syncable`,
  `claimActivationPreflight` by `Unit`/`Backing`, rollback groups by
  upstream, layout by `exempt` and `ActivatorManaged`, the history
  selection after `adopts`). Envelope re-pinned: `internal/release`.
- `internal/host/plans_pass.go`: `planThrottleFor` (admit).
- `internal/edge/edge.go`: `Edge.Reload` (forward case, eligibility, fleets
  read moved before the routes loop, path rows of forward hosts not
  folded, refused hosts held through every fold, no alias folded onto a
  refused row (Task 6)); `Edge.ServeHTTP`
  (`loginPost`, `cacheable`).
- `internal/edge/fleetforward.go` (a new file): `FleetServeEligible` (N).

  Task 4's card (with its fix round 1), reconciled with this list.
  `Edge.Reload`: `sites` (`+registry:FleetBox`, `+registry:Host` x9,
  `+whole:Route` x4: the forward case's `fleetProxy` call and its
  throttled refusal, the fleet case's refusal and accountless log lines,
  the three `fleetRefused[t.Host]` marks, the two predicate calls and the
  path fold's `IsForward` check; the `ListFleets` and `FleetChannelAuth`
  reads moved before the loop and add no site). `Edge.ServeHTTP`: `sites`
  (`+whole:Route` x2, the `IsForward` calls in `loginPost` and
  `cacheable`). `Edge.localAssetCatch` (`assetcatch.go`, below): `sites`
  (`+whole:Route`, its `IsForward` call). `FleetServeEligible`: N,
  `+registry:Account` x7, `+registry:Region` x2, `+registry:Tunnel`,
  `+whole:Route`. Differences from rev 4's list, recorded here:
  `FleetServeEligible` is in `fleetforward.go`, not `edge.go`.
  `HubArmed`, the one hub test (preflight 1.4, 3.6), is in the same file
  and is not on the card: it reads its environment through its `getenv`
  parameter, and `Reload` passes `os.Getenv` as a function value, so
  neither is a read site; it moves only the `internal/edge` envelope.
  `internal/host/hub.go`'s `hubArmed` now calls it and moves only the
  `internal/host` envelope. The fix round's `refusedHosts` (a refused
  host leaves the map after the alias and regional folds and is named on
  its one-label catch-all) and `lookupIn`'s check of that mark read only
  the edge's own map, no registry field, and are not on the card either.
- `internal/edge/ratelimit.go`: `Edge.rateAdmit`.
- `internal/edge/planthrottle.go`: `Edge.planThrottleOf`, `Edge.trackUpgrade`.

  Task 5's card, reconciled with this list and with `planThrottleFor`
  above. `Edge.rateAdmit`, `Edge.planThrottleOf`, `Edge.trackUpgrade`:
  `sites` (`+whole:Route` each, the `IsForward` call added to the kind
  selector). `planThrottleFor`: `body`, read sites unchanged (2). Each
  admits a forward row where it admitted only an instance; the
  `fromTunnel` exemptions are unchanged. No unit on the card is missing
  from this list, and none listed here is missing from the card.
- `internal/edge/assetcatch.go`: `Edge.localAssetCatch`.
- `internal/release/layoutintent.go`: `FleetForwardFloor`,
  `FleetForwardFloorAllows`, `FleetForwardFloorOverrideFlag`,
  `FleetForwardFloorOverrideUsage` (N; envelope-only unless a site).
- `internal/release/systempointer.go`: `SystemPointer` (the additive
  signed field `AllowBelowFleetForwardFloor`; root parses it and does not
  act on it, as on the two other floors' fields); `SystemPromoteOptions`
  (the field `AllowBelowFleetForwardFloor`); `PrepareSystemPromotion` and
  `PrepareSystemRollback` (copy the option onto the pointer, as they copy
  the rootfs and regional ones, `systempointer.go:318`, `:375`). The
  `internal/release` envelope re-pins.
- Root package: `runSystemUpdate` (`system.go:289`) and
  `runSystemRollback` (`system.go:578`) (the flag); `runAdd`,
  `runRemove`, `runRoute` (`cli.go:197`, `:471`, `:709`) (FPR-C01 on a
  forward row, first; Task 3's card, above, adds the three `cli.go`
  helpers).

  Task 8's card, reconciled with the three entries above: none of their
  declarations is a unit. `SystemPointer`, `SystemPromoteOptions`,
  `PrepareSystemPromotion`, `PrepareSystemRollback` and the four new
  `layoutintent.go` declarations have no read site (the new field is a
  plain bool copied from the options), and `runSystemUpdate` and
  `runSystemRollback` gain a flag and a request key, no read site. So
  each moves only its envelope, `internal/release` or `.`, both already
  re-pinned by earlier tasks. Difference from rev 4's list, recorded
  here: those entries name declarations the change touches, not units
  the card shows. The console side (`fleetfloor.go`, `fleetFloorMu`, the
  doors in `apisystemupdate.go`, `hostactivation.go` and
  `rootfsfloor.go`) is outside the root scope and no 9B8 unit
  (`TestPlan9B8RecordWriteCensus` passes unchanged).

  Task 9's card: no unit; the units and the seal (`78b7e7e3...`) are
  Task 8's. The barrier (`fleetCreateFloorRefusal`,
  `createFleetAboveTheFloor` and `fleetFloorHooks` in `fleetfloor.go`),
  the hooks field in `server.go` and the door in `fleets.go`
  (`handleAPIFleetNew`, no 9B8 unit: it writes the registry row and, as
  before, the fleet owner record) are console code, outside the root
  scope; the root package gains only a copy-gate list entry
  (`fleetRoutesCopyBuilt` += FPR-C06, FPR-C07). Nothing to reconcile.
  Task 9 fix round 1 (the barrier lists the pointers and reads no
  heartbeat; the door routes an existing name around it) and fix round
  2 (every `release.ValidChannel` channel, two-segment ones included,
  release identities skipped): console code only, card and seal
  unchanged.

  Task 11's card: no unit, seal unchanged (`78b7e7e3...`). The root
  package changes `instances_cli.go` `reasonCell` (the held-host branch)
  and `apimode.go` `apiInstanceRecord` (the `route_held` field). Neither
  has a read site (they read a decoded console answer, no registry
  struct, file or environment), so they move only the `.` envelope, which
  this list already re-pins; the copy gate gains `fleetRoutesCopyBuilt` +=
  FPR-C08. The console's `placeAppTarget`, `instanceHealth`,
  `forwardHeldReason` and `handleAPIInstanceList`, and `view.go`'s
  `consoleRegistry` (which loses `SetPlacement`), are outside the root
  scope; the two 9B8 units are re-pinned (below). Nothing to reconcile.
  Task 11 fix round 1 (controller rulings): the root package adds
  `region_labels.go` `cleanConsoleText` (`cleanPlace`'s rule with a bound;
  `cleanPlace` now calls it) and `reasonCell` prints `route_held` through
  it; neither has a read site, so the card is unchanged (no unit, seal
  `78b7e7e3...`). The console gains `clearLegacyPlacement` (an unplace's
  row write through `SetPlacement`, which `consoleRegistry` carries again)
  and `legacyFleetFromRoutes` (read by `appPlacement`, the backfill and
  `fleetPlacedApps`), outside the root scope; `placeAppTarget`'s 9B8
  digest is re-pinned again.

  Task 12's card, reconciled with this list. `fastConvergeLoop`: `body`,
  read sites unchanged (2), keeps authority: its pass config is now
  `BoxProvisionConfig(reg, os.Getenv, judge, configure)`, a call and no
  read site (reverting that one line takes the unit off the card).
  `hubFleetOwners` (new, `hub.go`: `+registry:Account`, `+registry:Name`,
  `+whole:Fleet` x2): the hub's `ReconcileConfig.FleetOwners`, the
  fleets table read on each call. Those are the reads Task 6 listed under
  `fleetArmInputs`, which now takes its owners from `hubFleetOwners` so
  the forward phase, the edges file and the alias pass read the table
  the same way. The edge's Reload reads it itself (since the follow-ups,
  through the same `Registry.FleetOwners`), so the phase and the edge
  can disagree for one pass after a fleet is created, deleted or changes
  owner; they converge on their next reads, and the disagreement fails
  closed, since the edge serves a forward row only on its own read of the
  owner. `fleetArmInputs` keeps no read site and leaves the card.
  `BoxProvisionConfig` replaces `boxProvisionConfig`, which was never on
  the card: it reads its environment through its `getenv` parameter
  (`hubArmed(getenv)`, `provisionTickConfig(getenv)`) and the owner map
  through `hubFleetOwners`, so it has no read site. `instancesLoop`
  gained only an argument and is not on the card. Envelopes re-pinned:
  `internal/host`, and `internal/provision` (a comment naming
  `BoxProvisionConfig`). No unit on the card for Task 12 is missing from
  this list, and none listed here for Task 12 is missing from the card;
  the seal is unchanged (`78b7e7e3...`).

  Task 14's card (after the merge of main at `4029ac56`), reconciled with
  this whole list: 112 units and one removed. `body` (31): the Task 3
  writers above, `countExpiredCanaries`, `fastConvergeLoop`,
  `ReconcileFleetBindings`, `planThrottleFor`, `retentionPass`,
  `retireAbortedSeedRow`. `sites` (56): the Task 3 setters, `Delete`,
  `SetHibernate`, `SetPlacement`, `SwapForImport`, `RestoreImportRoute`,
  `importRowTx`, `dispatchRemote`, the seven `cli.go` units, both
  `Reconcile`s, `journalPass`, `ReconcileAliasesReport`,
  `edgesFileWriteClaims`, `boxWhollyNested`, `RootUpdateInputs.routes`,
  and the edge's `Reload`, `ServeHTTP`, `localAssetCatch`, `rateAdmit`,
  `planThrottleOf`, `trackUpgrade`. `new` (19): the four `cli.go`
  helpers, `FleetArmVerdict`, `FleetServeEligible`, `fleetRefusedFor`,
  `hubFleetOwners`, the four `provision/forward.go` helpers, and the
  seven `registry/forward.go` units (`forwardAt` and `putForwardSQL`
  included). `reads` (6): `runRemove`, `SetClaimHold`,
  `RetireClaimRows`, `RestoreClaimRows`, `RebindClaimRows`,
  `upsertRoute`. `other`: the registry schema (`ForwardColumn`),
  re-pinned. `removed`: `SetFleetBox`. Envelopes: the seven above. Every
  unit's read sites are the ones recorded above at its last task;
  `Edge.Reload` shows `+registry:FleetBox`, `+registry:Host` x7,
  `+whole:Route` x3, Task 6 fix round 3's figure (the "x9 to x10"
  sentence there is the fix round 2 card, superseded in the same round).
  Main's changes since the branch point (region HA P1b-2's
  `frontForwardHA` call in `ServeHTTP` among them) are already in main's
  overlays and add nothing here. No unit on the card is missing from this
  list, and none listed is missing from the card. The overlay is
  `plan14-root-reads-fleet-public-routes.tsv`, seal `af326671...` to
  `1fe73b52...`; `fastConvergeLoop`'s claim names `BoxProvisionConfig`.

  Whole-branch review round 1's fixes, re-proposed under the same NAME:
  114 units (32 body, 56 sites, 20 new, 6 reads), seal `af326671...` to
  `5f70d8e1...`. Finding 1 (the edge's
  change poll missed route identity): `internal/registry/registry.go`
  `Registry.Fingerprint` (`body`, read sites unchanged (33)) also selects
  host, kind, account, app, platform and `fingerprintForwardInert`, and
  folds them per row; `internal/registry/forward.go` `var
  fingerprintForwardInert` (new, `+registry:Column` x2, `+registry:Type`,
  `+whole:ForwardColumn` x2), a CASE over the `ForwardForbidden` columns
  built once. Same one SELECT per table on the same fresh connection, no
  table, file or bucket read added. Finding 2 (C08 copied the fleet-arm
  decision): `FleetArmVerdict` (still `new`; now `+registry:App`,
  `+registry:Host` x4, `+registry:Region`, `+registry:Status`,
  `+registry:Tunnel`, `+whole:Route` x3) also returns `Served`, each row
  Reload sends through the fleet arm with its fleet, app and the fleet's
  owner; `Edge.Reload` (`sites`, now `+registry:FleetBox`,
  `+registry:Host` x8, `-registry:Region`, `+whole:Route` x3) takes its two
  fleet cases' fleet from `Served` instead of `FleetPlacement(t.Region)`.
  Envelopes `internal/edge` and `internal/registry` re-pinned. The
  console's `instanceHealth` and `forwardHeldReason` are outside the root
  scope; `handleAPIInstanceList` is re-pinned in 9B8 (below).

  Whole-branch review round 2's fix (C08 must name the destination after
  the platform-alias fold), re-proposed under the same NAME: 116 units (32
  body, 56 sites, 22 new, 6 reads), seal `af326671...` to `bca6ef74...`.
  `internal/edge/fleetforward.go` `DispatchArm` (new, `+registry:Kind` x2,
  `+registry:Socket`, `+registry:Tunnel`): Reload's dispatch order moved
  out of its switch unchanged. `foldPlatformAliases` (new, `+whole:Route`):
  Reload's platform-alias fold moved out unchanged, generic over the entry
  type. `FleetArmVerdict` (still `new`; now `+registry:App`,
  `+registry:Host` x8, `+registry:Region`, `+registry:Status` x2,
  `+registry:Tunnel`, `+whole:Route` x6): the pre-fold fleet rows are
  `Arm`, and `Served` is every entry `DispatchArm` gives, folded by
  `foldPlatformAliases`, kept where it goes to a fleet. `Edge.Reload`
  (`sites`, now `+registry:FleetBox`, `+registry:Host` x8,
  `-registry:Kind` x2, `-registry:Region`, `-registry:Socket`,
  `-registry:Tunnel`, `+whole:Route` x4) switches on `DispatchArm`, reads
  `verdict.Arm`, and folds with `foldPlatformAliases`. Envelope
  `internal/edge` re-pinned. No 9B8 site changes.

Root's own row readers (adopt, capability, named units, restart, stage,
rootfs, `layoutReversalIncomplete`) change no code and select by
`Kind == "instance"`, `IsSidecar()`, `Unit`, `Runtime`, `Backing`,
`Caps`, or classify a row they cannot run as neither fenced nor in
conflict (§4.15); the reviewer checks none admits an inert forward row.

Record-write census (9B8): no new bucket writer. `Reconcile`'s inventory
digest changes and is re-reviewed with the card. The console changes
(`placeAppTarget`, instance health, the floor judge, `fleetFloorMu`, the
fleet-create barrier) are outside the root scope.

They are not outside the record-write census, which pins by digest
(preflight 1.20, 4.3): `TestPlan9B8RecordWriteCensus` now reads one layer,
`fleetPublicRoutesWriteCensusInventory`
(`internal/provision/fleet_public_routes_census_test.go`), on main's
`analyticsLiveWriteCensusInventory` (since Task 14's merge of main at
`4029ac56`; on `rootfsFleetFollowupsWriteCensusInventory` before it). Task 3 re-pins
`internal/registry/importjournal.go` `Registry.SwapForImport` (key-site,
`key:RecordKey`, class and kinds unchanged: the forward refusals; the
journal row and its record key are written as before). Task 3's C01
step re-pins `cli.go` `runRoute` there (key-site, `lit:instances`,
unchanged: FPR-C01 first; `runAdd` and `runRemove` are not 9B8 units),
and its fix round 1 re-pins `runRoute` again and `runRouteHibernate`
(key-site, `key:SidecarManifestKey`, unchanged: the write-race mapping); Task 10 `reconcile.go` `Reconcile`
(key-site, `key:ParseRecordKey,key:RecordKey,lit:instances`, unchanged:
the forward phase reads the same record keys and writes only the
registry);
Task 11 `fleets.go` `Server.placeAppTarget` (record-writer,
`key:RecordsPrefix,key:SetRecordRegion`, unchanged: the row-stamping loop
is gone, an unplace clears legacy rows first (fix round 1), the record
walk is as before) and `apiinstances.go`
`Server.handleAPIInstanceList` (key-site, `lit:instances`, unchanged:
`route_held` from the registry listing instance health already read; no
new bucket read or write), re-pinned again for review round 1's finding
2 (it passes instance health's `hubRouting`, the listing with
`edge.FleetArmVerdict`'s `Served` over it, to `forwardHeldReason`; a
rename at the site, no new key).

Reviewer: Astra, verdict on #280.

## 8. Tests

Unit (`internal/registry`, `internal/provision`, `internal/edge`,
`internal/host`):

1. Shape **(R2-6)**. A reflection test over `registry.Route` fails on any
   field not named in one of §4.2's four classes. For each forbidden
   column, one at a time: a forward row with only that column set is not
   `InertForward()`, is not served, not published and not skipped by
   egress; `PutForward` over it writes zero there. `PutForward` over an
   existing non-forward row writes nothing and returns `ErrHostHeld`; it
   keeps `DNSStatus`, `DNSCheckedAt`, `CertExpiresAt` and (with `Region`
   unchanged) `FleetBox`, and clears `FleetBox` on a `Region` change.
   Every other exported `routes` writer, run against a forward row,
   changes nothing (an `UPDATE` matches no row; `Upsert` and
   `UpsertUnlessRootfs` return `ErrForwardRow`); `SetDNSStatus` and
   `SetCertExpiresAt` stamp it. Every transactional writer of §4.2's
   inventory (`SwapForImport`, `CommitImport`, `RestoreImportRoute`,
   `CloseImportGate`, `AdoptClaimRoute`, `RetireClaimRows`,
   `RestoreClaimRows`, `RebindClaimRows`, `RepointPlatformSocket`,
   `InstallLifetimeIf`, the hold helpers) given a forward host returns
   `ErrForwardRow` and leaves every table it touches, journals and
   archives included, as it was (R3-1). `DeleteForward` leaves a hand row
   alone.
2. Forward phase: every decision of §4.3 step 3 and every row of §4.6,
   including trash read and not production (retired), production
   (kept), unreadable marker (kept, not minted), snapshot removal
   re-confirmed against the bucket; no removal on a failed read or partial
   scan; held host reported once per pass; a record with a `Pool` refused;
   a forward app's manifest never read (the trash-only prefetch).
3. Ownership: the instance pass never retires a forward row; the forward
   phase never touches an instance, sidecar, hand or `Platform` row; the
   domains pass mints nothing from a forward source, and its trash loop,
   given a trashed fleet app with a forward row and a trashed platform app
   with an instance row, deletes the instance row and keeps the forward
   row (R2-5), which the forward phase then retires under its own rules.
4. Readers table: every §4.15 "must ignore" selector answers false for an
   inert forward row, retention (a forward row pins and prunes nothing for
   its app) and `countExpiredCanaries` (a `canary/*` forward row reads no
   pointer) included.
5. `FleetServeEligible`: accountless hand row eligible and logged;
   explicit mismatch refused; invalid account refused (not `OpsAccount`'d
   into a pass); forward row with empty account, unknown fleet, or a stray
   column refused.
6. Edge: an ineligible row has no map entry, `Allowed` false; a forward row
   with a stray `Tunnel` is not served through the tunnel arm; the box's
   `X-Carlos-Version` arrives once; forward rows are never stored in or
   answered from the response or asset cache.
7. Request policy, through both edges: an HTTP request and a WebSocket
   upgrade over the limit get 429 at the hub, and the fleet edge never
   limits a tunneled request; a throttled account's upgrade is refused and
   an open one is closed by `CloseAccountUpgrades` at the hub.
8. Edges file and a separate issuer: a second edge reading only the hub's
   edges file admits an eligible forward row's name and its alias and
   catch-all, and admits none of a refused row's.
9. Bindings through the authenticated store door: a box of fleet A writes
   `fleets/A/bindings/<B's host>.json` naming fleet B and a B label, and a
   binding naming an unregistered label under its own fleet; the bindings
   pass applies neither. Placement change **(R2-3)**, deterministic: A's
   box writes a correctly keyed binding for A's host through the door; a
   test hook stops the bindings pass after its pre-checks; `PutForward`
   moves the row to fleet B (same account) and clears `FleetBox`; the pass
   resumes and its `SetFleetBoxIf(host, "A", label)` affects no row; the
   stored row has an empty `FleetBox`, and a request goes to B's box. Also:
   a binding naming a detached box of the right fleet affects no row.
10. Egress: a box with one nested local instance and an inert forward row
    is wholly nested; with a non-inert forward row or an unknown kind it is
    not.
11. Floor **(R2-2)**: §9's refusals, override and signed flag, on update,
    promote and rollback. A first publication (no pointer) below the floor
    is refused while a fleet exists, both in the up-front gate and under
    `fleetFloorMu`, and allowed with the override or with no fleet; at or
    above the floor it is allowed. The two interleavings, with hooks as
    `regionalFloorHooks` has: (a) no pointer; a below-floor update passes
    the up-front gate with no fleet; a fleet is created (the barrier passes:
    no pointer is on its way); the publication re-judges under
    `fleetFloorMu`, sees the fleet and is refused, and no pointer is
    written; (b) the below-floor publication goes first under the mutex
    with no fleet; the fleet create then reads that pointer and is refused.
12. Login body **(R2-1)**: through both edges, an ordinary
    `application/x-www-form-urlencoded` POST to `/.carlos/gate` with the
    right password gets the cookie and a redirect to `next`; with a wrong
    one, the wrong-password page and no cookie; the fleet edge receives
    the body byte for byte with a matching `Content-Length` (asserted at
    the box). A `multipart/form-data` POST gets the same answer it gets
    from a platform-hosted gated route (no password read). A login POST to
    a forward host with a path row at the hub reaches the fleet edge (path
    rows are not folded for forward hosts).
13. Counting store: §6.

Production-wired witness, the gate ahead of review rounds (memory
`production-wired-witnesses`). In the root package, which can import the
console and the agent, on `internal/edge/tunnel_e2e_test.go`'s real tunnel
loop; no hand-built rows, no fabricated records:

- A real console `Server` over a temp registry and a dir-backed store
  creates account A's fleet `f`, adds `box-1` (keeping the printed token),
  creates app `shop` with `--place fleet/f`, sets a password gate and a
  rate limit, and promotes `v1`.
- The hub: a real `Edge` with the hub armed through `enableTunnelsFromEnv`,
  the same registry, the instance pass through the function the
  change-index leg calls, with the config the agent builds from its env.
- The box: a second real `Edge` on its own registry, its instance pass run
  with `CARLOS_FLEET=f`, serving over `tunnelclient.Loop` with that token,
  and a real process at the derived socket answering `/up` with its build.
- Through the hub's TLS listener (test certificate): `GET /up` gets the
  fleet edge's login form; the form posted back as a browser sends it
  (urlencoded, with `next`) with a wrong password gets the wrong-password
  page; with the right one, the cookie; `GET /up` with it is 200 with one `X-Carlos-Version: v1`; the
  same GET without the cookie is the form again (nothing cached at the
  hub); requests past the limit get 429 from the hub. Then: an instance
  catch-all under an attached custom parent serves; detach the box, 503
  with `Retry-After`; re-add, 200; trash the app, the row goes and the hub
  refuses the name; account B writes a record placed on `fleet/f`
  directly to the store: no row, no edges-file entry.

Live acceptance on dev, after the roll (read-only checks):

- `curl -sI https://shop.bab.dev.oncarlos.com/up` from DOCS-T1: 200,
  `X-Carlos-Version: v1`.
- Through leo (`--resolve shop.bab.dev.oncarlos.com:443:18.200.150.210`):
  200 by backhaul.
- `curl -sI https://railsdemo.bab.dev.oncarlos.com/up`: still 200 through
  its hand row, and the hub's journal reports the held host.
- The r10r fleet page lists `shop`.

## 9. Rollout and the floor **(R1-5)**

No feature switch: a forward row exists only on a hub, for a record whose
fleet the hub's table gives to the record's account. Stopping rule 5: a
user gets their fleet app at its URL; Paul asked (2026-10-29); it switches
on when the release carrying it rolls to dev, and on the flagship with its
next roll.

A release floor, because an older hub serves a forward row (its fleet arm
keys on placement, `edge.go:820`) and cannot retire it (`reconcile.go:2044`),
so after a rollback a deleted or reassigned host would keep pointing at
the old fleet indefinitely. The RegionalDomainsFloor pattern
(`internal/release/layoutintent.go:265`, `internal/console/regionalfloor.go`):

- `release.FleetForwardFloor`, a `SemVer` set to the release that ships
  this (numbered at the cut, pinned by `TestFleetForwardFloorIsPinned`),
  and `release.FleetForwardFloorAllows(installed, candidate)`, the same
  shape as `RegionalFloorAllows` (`layoutintent.go:305`): a channel below
  the floor may move anywhere; one at or above it may not move below it or
  to a version that does not parse.
- Condition: while a fleet exists in the console's registry
  (`ListFleets` non-empty, local, no bucket read). A superset of "a
  fleet-placed record exists" (no fleet-placed record can be made, or
  forwarded, without a fleet), accepted in round 2.
- The judge, `fleetForwardFloorJudge(channel, cur, target, allow)`, has
  three cases **(R2-2)**:
  - a pointer exists: `FleetForwardFloorAllows(cur.Current.Version, target)`
    decides, and a crossing is refused while a fleet exists;
  - no pointer (a first publication; supported, `systempointer.go:296`):
    a target that parses at or above the floor passes; any other target
    is refused while a fleet exists. Absence is not a pass, unlike the
    rootfs and regional floors, whose early return
    (`rootfsfloor.go:61-63`) and `cur != nil` guard
    (`regionalfloor.go:119`) this judge does not share;
  - `allow`: passes, logged.

  A rollback always has a pointer (`PrepareSystemRollback` fails without
  one, `systempointer.go:362`), so only update and promote can be first
  publications.
- Override: `--allow-below-fleet-forward-floor`
  (`release.FleetForwardFloorOverrideFlag`) on `carlos system update` and
  `carlos system rollback`, signed on the pointer as
  `AllowBelowFleetForwardFloor` and part of an activation request's
  identity, as the other two overrides; boxes do not read it. Its log line
  and the CLI's warning say what it costs: the hub keeps serving fleet
  apps it can no longer retire, so remove their rows first.
- Checked where the other floors are: `systemFloorSnapshot`
  (`internal/console/rootfsfloor.go:60`) on the update door's preflight
  (`apisystemupdate.go:428`), `promoteHostUpdate`, and
  `rollbackHostUpdate`. In `systemFloorSnapshot` the fleet judge runs in
  the not-found branch too (with `cur` nil), before that branch returns.
  And again, binding, under a console mutex `fleetFloorMu` held from the
  judgment through the pointer's publication: `fleetFloorPublish`, the
  `regionalFloorPublish` shape, except that it judges when `current()`
  returns no pointer instead of skipping. Lock order: `fleetFloorMu` is
  taken before `regionalMu`, and nothing under either takes the other
  first.
- The barrier for the other order: the fleet-create door
  (`handleAPIFleetNew`, `fleets.go:176`; the only one, Task 9: there is
  no page form, `fleet_byo.html` points at the CLI) holds `fleetFloorMu`
  from its check to its registry write. The check judges the published
  system channel pointers themselves (Task 9 R1 P1, controller ruling),
  not the channels the heartbeats say are followed: a box whose heartbeat
  is stale or missing still follows its channel and could come back on a
  below-floor pointer. It lists `control/system/router/` (every page) and reads
  each channel pointer: every key that is `SystemPointerKey` of a name
  `release.ValidChannel` accepts, two-segment channels such as
  `canary/<branch>` included (Task 9 R2), except a release identity at
  `release.IdentityKey(tag)` (`releases/<tag>.json`, a signed pointer for
  channel stable that no box following a `releases/<tag>` channel could
  verify; the system doors publish only canary and stable), which is
  skipped unread. It refuses (409, FPR-C06) while any pointer names a
  release below the floor or one that does not parse and was not
  published with the signed override (`AllowBelowFleetForwardFloor`: the
  operator has accepted the cost for that channel); a listing or a
  pointer that cannot be read refuses (503, FPR-C07). No heartbeat is
  read. An absent pointer passes, and so does no pointer at all. That is
  the simpler correct choice: nothing is on its way to the boxes, and any
  later publication on that channel, first included, is judged under the
  same mutex with this fleet visible, so a below-floor one is refused
  (interleaving (a) in §8 test 11). Refusing on an absent pointer would
  block fleets on deployments that never publish a channel pointer, for
  no safety it adds. Existing fleets are unaffected: a create whose name
  already has a row creates no fleet and skips the barrier, so the
  caller's own row still gets its owner-record repair (Task 9 R1 P2);
  for a new name the registry's atomic insert still decides.

Refusal, override and barrier strings go to copy review.

Order: dev first (sophie is the dev hub), the witness, then the flagship.
Any other deployment with fleets (Tito, for Eleven) gains public rows for
fleet-placed records where no row holds the host; existing rows keep
winning. The release notes say so, and name the floor.

## 10. Decisions (fixed by the controller, platform-39)

1. A new row kind, `forward`.
2. Forwarded responses skip the hub's response cache (and its asset
   cache, §4.8).
3. Every existing row at the host wins; the forward phase never converts
   one (extended from hand rows by the R1-7 ruling).
4. The edge refuses a fleet-placed row whose account is not the fleet's
   owner; a row with an empty raw account is served and logged.
5. `apps place` stops re-stamping rows on the console box.
6. R1 rulings: bindings hardened here (R1-1); enforcement once at the hub
   (R1-2); the fleet edge owns the gate (R1-3); egress recognises the
   inert forward shape (R1-4); a release floor (R1-5); one eligibility
   predicate (R1-6); no conversion (R1-7); explicit trash decisions
   (R1-8); Slug kept (R1-10); no platform names in 1a (R1-11).
7. R2 rulings: the hub does no gate work for a forward host, form parsing
   included (R2-1); a below-floor first publication is refused while
   fleets exist, and the barrier passes an absent pointer for the reason
   in §9 (R2-2); `SetFleetBoxIf` (R2-3); canary reads skip forward rows
   and the trash prefetch for them is marker-only (R2-4); the domains
   trash loop skips forward rows (R2-5); one exhaustive shape (R2-6); the
   census list per unit (R2-7). The floor's "a fleet exists" condition was
   accepted in round 2.

## 11. Notes against the #457 draft

- "The console never writes route rows": it never adds one, but
  `apps place` re-stamps `Region` on the console box's rows
  (`fleets.go:817-829`).
- "A forwarding row only when the fleet's owner record names the same
  account": the hub's local `fleets` table is the owner, not the bucket
  owner record.
- "The hub edge": concretely the console's box (sophie on dev).
- "Pointing at the fleet and the box running the instance": the record
  names no box; bindings do, and they needed hardening (§4.5).
- `fleetProxy` is at `edge.go:3106` on main, not 3059.
- "Custom domains and certificates follow from the row": only once
  publication obeys the same tenancy rule as serving (§4.4), the row keeps
  its slug (§4.11), and the hub never answers it from a cache (§4.8).
