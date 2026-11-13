# G6 slice 3: the pool path, born-HA apps for allowed accounts (design, rev 3, 2026-11-11)

Design only. Paul approves before any build, and every user-facing string in
§5 goes through Paul's copy review before it is written into code or docs.
Parent: region HA spec `2026-10-26-region-ha-without-claims-design.md`
(**RHA §n**), especially §23 (B10, born HA only in a named HA pool). Line
citations are to `origin/main` at 01d6ca78.

Rev 3 (not reviewed; the two-round budget is spent) answers Astra round 2 (`CODEX-FINDINGS-G6-R2.md`): the row's region and pool are bound at both region doors and into the manifest's `Regions` (G6-2.5); the pool-equality rule applies only to born-HA apps (G6-2.8); the idle storage row is corrected (G6-2.9).

Rev 2 answers Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-G6-R1.md`): the HA choice is stored on the app row and the manifest is written only by the existing person-only enable door (G6-1.8, G6-1.9); the promise table matches the handover exceptions and the fence's condition (G6-1.11); the route is `/new` (G6-1.12).

**Paul's rulings (2026-11-11, via 8a3d302):** the first app is a fresh create
in pool `ha` on flagship US, with no migration; creates in the pool sit behind
a per-account allowlist; the copy states what HA does and does not promise,
including that an unplanned death can take up to about 15 minutes to recover
until storage fencing exists.

## 1. How a record lands in a pool today

- A record's pool is never taken from a create request. The instance create
  door stamps it from the app's manifest (`instances.json`):
  `internal/console/apiinstances.go:1531` ("stamped from the MANIFEST ... the
  body below has no pool field"), `:2160`.
- Only an operator sets `Manifest.Pool`: `carlos instances enable --pool` in
  store mode (`instances_cli.go:51`, refused when signed in). The console's
  enable door leaves Pool untouched on update (`apiinstances.go:3592`).
- B10 decides "born HA": `haCreate(region, pool)` (`internal/console/seedmove.go:40`),
  true in a scoped region only when the pool is in the region's `ha_pools`
  (`CONSOLE_HA_CAPACITY_CONFIG`, parsed in `hacapacity.go`).
  `shouldStampHA` (`seedmove.go:63`) stamps `rec.HA`.
- Nobody but an operator can put an account into pool `ha`, and the web UI
  never mentions pools or HA. On the flagship the canaries (account `bab`) got
  there by store-mode manifests.

So the path needs two things: a way for an allowed account to ask for HA at
app creation, and a gate that keeps everyone else out of the pool, whoever
writes the manifest.

## 2. The allowlist

`CONSOLE_HA_POOL_ACCOUNTS`: a comma-separated list of account sqids, parsed
and validated exactly like `CARLOS_SIDECAR_ACCOUNTS` (`cmd/console/main.go:1157-1191`,
strict, a bad entry stops the console at start). Set by the console's drop-in;
changing it is a console restart.

One difference from the sidecar list, on purpose: **unset or empty means
nobody**. The pool is closed by default.

The gate, `haPoolAllowed(acct, region, pool)`: true unless `pool` is in the
region's `ha_pools` (a scoped HA pool), in which case the account's sqid must
be on the list. It is checked:
- at every create door that can write a record into a scoped HA pool: instance
  create, standalone sidecar create and domain-attach first route, the same
  doors B10 lists (RHA §23), immediately after the door's authentication,
  membership and validation and before any write, as `refuseSidecarsPaused`
  does (`sidecarsgate.go:51-60`);
- at the app create option (§3).

Refusal: 403 with machine code `ha-pool-not-allowed` and the §5 sentence.
Non-members still get the door's identical 404 first, so the gate never
confirms that an account exists.

Removing an account from the list stops its new records in the pool. Its
existing records keep running and keep their HA flag (records are immutable
in this respect, RHA §23). Operators are not exempt: the canary account `bab`
goes on the flagship list, and an operator who writes a store-mode manifest
with pool `ha` for an unlisted account gets the refusal at instance create.

Dev's IE entry carries `ha_pools: ["hapair"]`, so the gate applies on dev
too; the dev list names the dev canary account.

## 3. The create option: a born-HA app in a region

### 3.1 API and CLI

The choice is stored on the app and acted on by the door that already owns
manifests, so no new door writes standing creation policy.

1. **App create.** `POST /api/cli/apps/{account}/new` (`handleAPICreateApp`,
   `internal/console/apicli.go:411`, route `routedecls.go:489`) takes an
   optional `"ha": true`. That route admits Publish service credentials; the
   HA option does not. With `ha`:
   - the caller must be a person (`apiPerson`, as the enable door,
     `apiinstances.go:3486-3488`); a service credential gets 403 before any
     write, and its plain creates are unchanged;
   - `region` is required and explicit (not `@auto`), in
     `CONSOLE_HA_REGIONS` and scoped with a non-empty `ha_pools`; otherwise
     400 (§5);
   - `haPoolAllowed` must hold for the region's pool; otherwise 403 (§2);
   - the app row is inserted as today, in the same statement with a new
     column `ha_pool` (on the `apps` table, `store.go:828-840`, beside
     `region`) set to the region's first `ha_pools` entry (`ha` on the
     flagship). One insert, so there is no half-created state to resume.
     Existing app names still answer `claimTaken` (`server.go:5337-5343`);
     there is no path that adds `ha_pool` to an existing app (that is the
     deferred migration).
2. **Enable.** The existing person-only door `PUT .../{app}/instances-manifest`
   (`handleAPIInstanceEnable`, `routedecls.go:612`) is the only writer of the
   manifest's pool, and only on the manifest's first create (the
   `os.ErrNotExist` branch, `apiinstances.go:3573-3576`): it sets
   `Pool = ha_pool` from the live app row (by `AppIncarnation`, so a trashed
   and recreated name never inherits it) after re-checking `haPoolAllowed`.
   It also sets `Regions = [row region]`, so an instance create naming any
   other region is refused by the manifest's existing regional restriction
   (instance create accepts an explicit region, `apiinstances.go:1871-1888`).
   Before writing, it re-checks that the row's region is still in
   `CONSOLE_HA_REGIONS` with `ha_pool` in its `ha_pools`; otherwise 409.
   For an app whose row carries `ha_pool`, an existing manifest whose pool
   differs answers 409 and changes nothing. Apps without `ha_pool` (every
   legacy and operator-managed app, the canaries included) keep today's
   behaviour exactly (G6-2.8). On update, Pool stays untouched as today
   (`apiinstances.go:3592`).
3. **Instance creates** stamp `Pool` from the manifest and are born HA by
   B10, with `haPoolAllowed` checked again at the create door (§2).
4. **Region binding** (G6-2.5). An app whose row carries `ha_pool` cannot
   change region, before or after enable: both region doors (`PUT .../region`,
   `appregionset.go:187` and `setAppRegion`, `:314-358`, and the settings
   form) refuse with 409 (§5 string 8) when the row has `ha_pool`, reading the
   row, not the manifest (a missing manifest reads as unpooled,
   `regioncandidates.go:289-294`). The check sits in `SetAppRegion`'s
   conditional update, so a create, region change and enable racing each other
   all see the same row.
5. **Swap concurrency.** The swap door (`apiswap.go:67-76`) refuses a
   concurrency above 1 for an app whose row has `ha_pool` (capacity card §3).

Enable and instance create already serialise on the manifest's ETag
(create-only and conditional writes), and the row's `ha_pool` never changes
after insert.

CLI: `carlos apps create <app> --region us --ha` (a signed-in person). Then
`carlos instances enable` (or a first `carlos deploy`, which enables as the
person) writes the manifest with the pool, and the default instance is born
HA (`haCreate(us, ha)`), as the canaries showed in G5. A Publish credential
can deploy to the app afterwards, as to any app.

### 3.2 The web UI

On "Create an app" (`templates/app_new.html`, `handleNewApp`,
`server.go:5590`), when the account is allowed and at least one region it can
pick has an HA pool:
- below the region picker, one checkbox, "High availability", with the §5
  explainer and a link to the docs page;
- it is enabled only while the picked region supports HA (the picker's region
  list gains an `ha` boolean; `regionpicker.go`); the server checks everything
  again (§3.1);
- the form posts `ha=1`; `handleNewApp` runs §3.1 step 1 (the web session is
  a person) and then the enable door's create in the same request, so the app
  is ready to deploy.

App settings (`templates/app_settings.html`) shows one read-only line for an
app whose manifest pool is a scoped HA pool: the §5 status sentence. The
region form on that page refuses a change for such an app (409, §5): moves
into, out of and within HA regions stay refused (N-HA4), and this makes the
refusal say so before anything is attempted.

Accounts not on the list see no change at all.

### 3.3 What is not offered

- Turning HA on for an existing app or instance (the migration slice, deferred).
- Choosing a pool by name: the option picks the region's pool.
- HA in a region without an HA pool (dev IE has one; flagship US only).
- Another replication class: every born-HA route is stream (fence spec §3.3).

## 4. What HA promises, for the copy

The facts the §5 strings must state, each from a measured or specified bound:

| Situation | What the app sees | Source |
|---|---|---|
| Normal running | the app runs on one server at a time; another server in the group can take it over | RHA §6.2, §7.1 |
| Planned work: a release, a member replaced or removed | most requests wait a few seconds, then succeed. Some still get 503 with `Retry-After: 10` for those seconds: bodies over 64 KiB or of unknown length, requests another box already forwarded (most cross-region ones), edge-local and tunnel calls, and requests after the member starts closing connections. Keep-alive connections close, event streams reconnect, WebSockets older than 60 s close, always-on workers pause for a few minutes | `docs/region-ha-runbook.md:147-158`, RHA §25 |
| A server dies without warning | requests get 503 with `Retry-After` until another server takes over; **up to about 15 minutes** until storage fencing exists | RHA §9.8 |
| A server loses its storage connection while the app is writing | about 30 seconds after its writes stop reaching storage, the app refuses new requests at once (503 with `Retry-After: 10`) and stops through its ordinary stop. Writes acknowledged in about the last 32 seconds before that can be lost, plus those of requests already running; the stop ends the app's processes within 30 seconds, or within about 2 minutes when a deploy or a sidecar start is under way. The release is unclean, so the app comes back on a server about 15 minutes after it, or when storage returns if that is later | fence spec §4, RHA §5.2 |
| A server loses its storage connection while the app is idle | nothing is lost. The app keeps answering until its lease renewal fails (within about 5 minutes), then answers 503 with `Retry-After`. When storage returns it recovers by itself; if storage never returns to that server, an operator replaces it (paged at about 10 minutes) | RHA §6.7, §9.5, fence spec §4 |
| A server dies | writes from about the last second can be lost | RHA §5.3 |
| The whole region fails | not covered | out of scope |
| Existing apps | cannot be moved into HA yet | §3.3 |

## 5. Strings for copy review (drafts, not approved)

These go to Paul's copy review before the build writes any of them. Drafts
follow the house voice: plain, no em dashes.

1. Checkbox label: `High availability`
2. Checkbox explainer: `Keeps a second server in this region ready to take over this app. During releases and server maintenance most requests wait a few seconds instead of failing. If a server fails without warning, the app can be unavailable for up to 15 minutes while another server takes over.`
3. Docs link text: `What high availability covers`
4. Refusal, account not allowed, or a service credential asked for it (403 `ha-pool-not-allowed`): `high availability isn't available for this account yet.`
5. Refusal, region without HA (400): `high availability isn't available in %s.` (region label, e.g. `N. Virginia (US)`)
6. Refusal, `--ha` without an explicit region (400): `choose a region to turn on high availability.`
7. Settings status line: `High availability is on in %s.`
8. Region change refused for an HA app (409): `this app has high availability on, so its region can't be changed.`
9. CLI flag help for `--ha`: `turn on high availability (needs --region; only for accounts that have it)`
11. Swap concurrency refused for an HA app (400): `apps with high availability on swap one instance at a time.`
10. Docs page `docs/site/high-availability.md`, short: the §4 table in prose, written with the writing pipeline after the strings above are approved, and reviewed in the same copy pass.

The checkbox string (2) leaves out the storage and write-loss rows on purpose;
the docs page carries them. Paul decides in the review whether that is the
right split.

## 6. Tests and the exit test

Unit, `internal/console` (model: `ha_pool_scope_test.go` and the sidecar gate
tests):
- allowlist parse: strict; empty means nobody;
- `haPoolAllowed` at each create door for a scoped pool: listed account
  passes, unlisted gets 403 `ha-pool-not-allowed` before any bucket write,
  non-member gets 404; legacy creates and unscoped regions unchanged;
- app create with `ha`: person only (an allowlisted account's Publish
  credential gets 403 and writes nothing); explicit region required;
  unscoped region refused; `ha_pool` stored in the same insert;
- enable: first create takes `Pool` and `Regions` from the live row; a
  legacy app with a named pool updates exactly as today;
- region change refused for a born-HA app before and after enable, including
  create, region change and enable racing;
- swap concurrency above 1 refused for a born-HA app;
- enable:  a recreated name does
  not inherit it; an existing manifest with another pool is 409; a removed
  account is refused at enable and at instance create;
- web form: checkbox hidden for unlisted accounts, disabled for a non-HA
  region, server rejects a forged `ha=1`;
- approved-copy tests for the §5 strings once Paul approves them (the pattern of
  `approved_region_ha_copy_test.go`).

**Exit test (dev, then flagship):**
1. An allowed account creates an app with HA in US (dev: IE, pool `hapair`) from
   the web form, then deploys; its default instance record has `ha: true`,
   `pool: ha`, region `us`, and it serves from a group member.
2. An unlisted account sees no checkbox, and a forged API request gets 403;
   a store-mode manifest with pool `ha` for it still gets 403 at instance create.
3. A plain create in US by any account stays legacy and lands on adi-knitting,
   exactly as before.

## 7. Provider boundary

Console-only and provider-neutral. The allowlist, the create option and the
gate read console configuration and the bucket; nothing calls a cloud API. A
self-hosted fleet with a scoped HA pool gets the same path.

## 8. Open for Paul

1. The env list (recommended, matching `CARLOS_SIDECAR_ACCOUNTS`) or a stored
   per-account grant an operator approves (the objstore entitlement pattern,
   `apistore_entitlement.go`). The env list needs a console restart per change;
   the grant needs a table and an operator door.
2. Whether the checkbox text (§5 string 2) names the 15-minute bound, as drafted.
