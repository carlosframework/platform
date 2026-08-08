# Instance provisioning — placing an instance is a data write

**Date:** 2026-08-04 · **Status:** draft (built on Tito's request; design
decisions recorded here for review) · **Requested by:** Tito (titogo), whose
self-serve signup provisions per-account instances at runtime today via a
root daemon doing host surgery.

**Extends:** the tito production infra design (2026-08-01, §4 §7 — "placing
an instance is a data write, never host surgery"), the platform design
(2026-08-01, §3's `instances` records in the bucket state hierarchy), and
the CLI console API design (2026-08-03 — the verb family these join).

## 1. Why

Tito's signup (`go.tito.io/signup`) needs to provision a new per-account
instance in seconds, from an app process holding no AWS credentials and no
box access. Today titogo's root "controld" writes env files, creates
directories, runs `systemctl enable --now`, and regenerates litestream
config — bypassing the platform's control plane entirely. The tito spec §7
already names the right shape: the provisioner **writes an instance record
to the deployment bucket**; eligible host agents race the lease; the
operator CLI is the same core with a different front.

This is a platform capability any tenant app can use, not a Tito special.

## 2. The model

Three pieces, each following an existing pattern:

1. **Instance records in the bucket** (the `account.json` pattern):
   `apps/<sqid>/<app>/instances/<host>.json`, created with a create-only
   write so identity survives a registry rebuild and two racing signups
   cannot both claim a host. Deletion is object deletion (the
   canary-channel-removal precedent: the bucket record disappearing is what
   authorizes the one sanctioned destructive reconcile move).
2. **Reconciler materialization** (the domains-reconcile pattern): a new
   pass turns records into registry routes — mint on appearance, remove on
   disappearance, touching only routes it minted itself.
3. **Console API verbs** (the `registerCLIRoutes` family):
   `POST/GET/DELETE /api/cli/apps/{account}/{app}/instances[/{host}]`, with
   the family's byte-identical-404 refusal ordering, plus an **app-held
   token kind** that authorizes only these verbs for its own app.

## 3. Bucket shapes (all additive)

### 3.1 The app instances manifest — the app's opt-in and policy

`apps/<sqid>/<app>/instances.json` (the `ledgers.json` naming precedent:
per-app manifest beside the collection it governs):

```json
{
  "schema": 1,
  "app": "tito",
  "domain": "go.tito.io",
  "pool": "tito",
  "channel": "stable",
  "regions": ["ie"],
  "seed": ["seed"]
}
```

- `domain` (required): every instance host must be exactly one DNS label
  followed by `.` + this domain. This is the "validate the host against the
  app's domain suffix" rule — the platform checks shape and suffix;
  reserved-slug policy stays the app's concern (tito refuses `www` before
  ever calling the API).
- `pool`, `channel`: stamped into every record at create ( `channel`
  defaults to `stable`; the request may override channel, never pool).
- `regions`: allow-list for the record's `region`; empty = any
  shape-valid region. (Tito starts `["ie"]`.)
- `seed`: argv of the app's first-boot init command (§6). App-level, not
  per-record: seeding is a property of the app's current release contract.

Written by the operator (`carlos instances enable`, direct/store mode —
the `carlos env set` pattern). **Absence means the feature does not exist
for that app** — the litestream convention — and the API refuses creates
with a clear message once membership is proven.

### 3.2 The instance record

`apps/<sqid>/<app>/instances/<host>.json`:

```json
{
  "schema": 1,
  "host": "acme.go.tito.io",
  "slug": "acme",
  "app": "tito",
  "account": "bad",
  "pool": "tito",
  "region": "ie",
  "channel": "stable",
  "created_at": "2026-08-04T12:00:00Z",
  "created_by": "app:bad/tito"
}
```

Create-only (`Put` with `ifMatch ""` → S3 `If-None-Match: *`): a lost race
is a 409, never a silent overwrite. Like account manifests, the record must
agree with its own key path (body host/app/account vs path segments) or the
reconciler skips it loudly — a record that lies about identity is never
guessed at.

No tombstone: deletion deletes the object. The parked database, WAL stream,
and blobs under the regional bucket's prefix are deliberately untouched
(the same data-safety contract as `registry.Delete` and `carlos remove`) —
retiring a route is not destroying a customer's data. Purging parked data
is a separate operator act (the unit-tenant-purge-channel precedent).

## 4. Reconciler: records → routes

A new pass in a new `internal/provision` package (the feature's owner
package; `internal/domains` stays the platform-domains pass), run from the
host agent on the same cadence as the domains loop:

```go
provision.Reconcile(ctx, store, reg, provision.ReconcileConfig{
    Region:  os.Getenv("CARLOS_REGION"),   // agent's region code
    Pools:   splitPools(os.Getenv("CARLOS_POOLS")), // pools this box serves
    DataDir: dataDir,
})
```

- **Scope**: an agent mints (and removes) only records whose
  `region` equals its own and whose `pool` is in its pool set. Unset env =
  the empty region and the empty (shared) pool only — a box that hasn't
  been told its place serves only unconstrained records, never someone
  else's residency promise.
- **Mint**: a scoped record with no route gets one:
  `Kind "instance"`, `Socket /run/carlos/<host>.sock`,
  `DBPath <DataDir>/<host>.db`, `Hibernate true`, `Status "ready"`,
  `Provisioned true`, app/account/pool/region/channel/slug from the record,
  `Seed` from the manifest (as a JSON argv string). Socket and DB paths use
  the same helpers `carlos add` now uses — the shared provisioner core.
- **Converge**: an existing route it minted gets its `Seed` re-stamped
  (narrow UPDATE) when the manifest's seed changed. A host whose existing
  route it did NOT mint (`Provisioned` false, or a different app/account)
  is a conflict, logged and left alone — reconciliation never clobbers an
  operator's row.
- **Remove**: only routes with `Provisioned` set, inside the agent's own
  region/pool scope, whose record is gone from the bucket. Same
  three-conditions discipline as canary removal: the flag (not the app, not
  the channel) grants removal authority.
- **Fail-safe**: if the accounts listing or any account manifest read
  fails, the removal phase is skipped for the whole pass — a transient
  read failure must never mass-retire a tenant's fleet. (Minting still
  proceeds; minting is additive.)

### Why a new `Provisioned` column, not the `Platform` flag

`Platform` marks routes that are *aliases* — minted apex/canary domains
proxying to another route's upstream. Three consumers rely on that meaning:
`execRouteBase` (config sync skips Platform routes — ours need config
delivered), `firstReadyUpstream` (never copies from a Platform route —
ours are legitimate upstreams), and `candidateApps` (Platform routes don't
make an app "real" — a provisioned instance genuinely does, and its
existence should mint the app's apex). Provisioned instance routes own
processes; reusing the flag would silently break all three. A new additive
registry column (`provisioned`) carries removal authority instead. A second
additive column (`seed`) carries the first-boot argv to the activator —
materialized from the manifest, truth stays in the bucket.

## 5. Replication from birth

Minted routes always carry `db_path` and `hibernate`. For a hibernating
exec instance the activator's per-lease litestream replicates the DB from
its first wake (and `ops.FleetDBs` correctly excludes it from box-wide
config — an explicit `db_path` is exactly what makes that exclusion work).
An operator who later flips hibernation off hands the DB to box-wide
litestream by the same `db_path`. Either way the database is covered before
its first write is a day old.

## 6. First-wake seed

The activator's `Restore` already computes the one fact that matters —
restore-on-miss found **no replica** — and discards it. The `Backend` seam
widens:

- `Restore(ctx, rt) error` → `Restore(ctx, rt) (fresh bool, err error)`.
  `fresh` is true only when the local DB was absent AND no replica existed
  in the bucket. A restore is never mistaken for a first boot.
- New `Seed(ctx, rt) error`, called by `doWake` between `Restore` and
  `Start` — strictly before the first health probe — only when `fresh` and
  the route carries a seed. `UnitBackend` is a no-op (unit tenants never
  report fresh).
- `ExecBackend.Seed` execs the live binary with the declared argv plus the
  instance's database: `live/<host> <seed args...> --db <dbPath>`, under
  the same merged env layers the instance itself gets, bounded by a
  timeout. A non-zero exit fails the wake (the `Start`-failure precedent:
  release the lease, surface the error) — a half-seeded instance must not
  serve.

**The seed contract, stated for app authors:** the platform invokes your
binary with your manifest's `seed` argv followed by `--db <path>`; you
create your schema and starter content and exit 0. `titogo seed` is the
shape this was named for.

## 7. Console API verbs

All under `registerCLIRoutes`, all bearer, all JSON:

- `GET    /api/cli/apps/{account}/{app}/instances` — the app's records
  (capped at 500 + a `truncated` flag; instance fleets can be large).
- `GET    /api/cli/apps/{account}/{app}/instances/{host}` — one record,
  404 (byte-identical with the membership 404) when absent.
- `POST   /api/cli/apps/{account}/{app}/instances` — body
  `{"host": "...", "region": "...", "channel": "..."}` (channel optional).
  Refusal order: principal gate (§8) → rate limit → manifest present
  (409 naming `carlos instances enable` — membership already proven, no
  leak) → host shape+suffix (400) → region shape+allow-list (400) →
  channel validity (400) → create-only write (lost race → 409 "already
  exists"; store failure → 502, bucket-side errors never described in
  bucket-side terms). 201 with the record.
- `DELETE /api/cli/apps/{account}/{app}/instances/{host}` — deletes the
  record; idempotent 200 (the `DeleteAccount` philosophy: the caller's
  goal is "not there"). The route disappears on the agent's next pass;
  parked data stays.
- `POST   /api/cli/apps/{account}/{app}/instance-token` — member-only
  (§8), mints the app-held credential, returns the raw token exactly once.

Every mutation audits through `s.audit`, actor = the principal (§8),
detail suffixed `" (cli)"` per the family convention.

Rate limits: instance create/delete/list get their own `cliLimits` bucket
**keyed by token hash** — the app token is the natural principal here (it
is not a person, and signup bursts are the workload), unlike the
address-keyed write budget. Token minting uses the existing address-keyed
write limiter.

## 8. The app-held credential: a token kind, not scoped keys

**Decision (recorded per the brief):** the smallest honest slice is a
dedicated `cli_tokens` kind, not the scoped-signing-keys grant machinery.
Scoped keys exist to delegate *signing* under a singular trust anchor with
no server in the loop; these verbs already terminate at the console, which
can simply know what a token is for. The grant apparatus would buy nothing
here but ceremony.

Additive `cli_tokens` columns: `kind` (`''` = user token, `'app'`),
`account_id`, `app`. Properties:

- **Containment both ways**: `CLITokenAddress` (the gate every existing
  CLI verb goes through) now answers only `kind = ''` tokens, so an app
  token presented to promote/ship/ledgers meets the same 401 as a
  fabricated one. The instance verbs' own gate accepts either: a user
  token resolves through the normal membership chain (`apiAccountApp`); an
  app token must match the path's account (exact sqid) and app or meet the
  byte-identical 404. An app token cannot mint tokens.
- **No expiry** (`expires_at = 0`, "never", honoured only for app tokens):
  a production signup path that silently dies on day 91 is a worse failure
  than a long-lived credential whose rotation is one `carlos env set` +
  bounce away. Revocation (the minting member's tokens page, where it
  lists under their address) is the control. Recorded as a deliberate
  trade against the 90-day user-token TTL.
- **Delivery**: like any other app secret — the operator mints it and
  `carlos env set -app tito -secret CARLOS_INSTANCE_TOKEN=...` puts it in
  the config-env layer; the app reads its env. Blast radius of a theft:
  create/list/delete instance records of that one app. No key material, no
  releases, no other app, no AWS.

**Rollout note — the purge guard is a one-way door.** `expires_at = 0`
("never") is only safe because `PurgeCLIAuth`'s sweep excludes it; a console
binary from *before* that guard runs the unguarded
`DELETE FROM cli_tokens WHERE expires_at < now`, and 0 is less than every
now — so it deletes **every app token in the deployment** within
`cliPurgeEvery` (60s) of its first write request. Consequences, both
operational:

- Do not mint app tokens until the guarded console is adopted **fleet-wide**
  (adoption swaps a symlink and does not restart the console — promote →
  adopt → **restart** is the order that actually puts the new binary in
  front of traffic).
- A rollback past that console is a **credential-rotation event**, not a
  revert: every app token is gone, every signup path holding one starts
  failing, and recovery is re-minting and re-delivering each one via
  `carlos env set` + a bounce. Roll forward instead where there is a choice.

## 9. `carlos add` and the shared core

The honest shared core is the **route conventions**: socket and DB path
defaults move to `internal/provision` (`DefaultSocket`, `DefaultDBPath`)
and both `runAdd` and the reconciler mint use them. `runAdd` itself stays
a box-side, registry-direct verb — deliberately **not** rebased onto
instance records, because it provisions things records don't model
(services, static routes, unit tenants, non-hibernating rows) and must
keep working with no bucket configured at all. The reconciler never fights
it: a hand-added row is `Provisioned false` and untouchable. The API is
the provisioner core the tito spec §7 means; support reaches it with a
user token, signup with the app token. A `carlos instances
create/list/delete` CLI front over these verbs is a natural follow-up
slice, not built here.

## 10. DNS: the recorded seam

On single-region deployments nothing writes DNS: the `*.go.tito.io`
wildcard already resolves every instance host to the edge. Multi-region
(tito spec §6) wants `<slug>.go.tito.io` CNAME → `<region>.go.tito.io`
(TTL 60) written at provision time and flipped at relocation. **The seam
is the console's create/delete handlers** — after the record write
succeeds, before the response — behind an interface the deployment
configures (Route53 client; nil = wildcard-covered). Recorded, not built;
a comment marks the spot in code.

## 11. Security notes

- Refusal-order discipline: unknown account, someone else's account,
  unknown app, and an app token probing a foreign path are all the same
  404. Only after membership (or binding) is proven do 400/409s name
  causes.
- Host validation is path-traversal defense stated as such: the host
  becomes a bucket key segment and a filesystem path segment
  (`<host>.sock`, `<host>.db`, env files); the label+suffix regex check
  precedes any use.
- The registry stays a materialization: every fact on a minted route
  (including seed) re-derives from bucket state; no truth lives only in a
  registry row.
- The console still never writes routes; the agent's reconcile pass is
  the only route writer, on its own box only.
- A malicious bucket writer could create instance records directly —
  same trust level as today's channel pointers and account manifests
  (bucket write access is deployment-operator trust; the
  `materializeOwner` precedent documents the same boundary).

## 12. After this lands

titogo's controld shrinks to a thin client of the instance API (titogo-side
follow-up, not this task): signup validates its own reserved slugs, calls
`POST .../instances` with its app token, and deletes on account closure.
systemd-per-instance and generated litestream config retire per tito spec
§4 as instances migrate to activator management.

**Known gap (Task 8 review): a minted route has no binary until the next
adopt pass.** Provisioning is seconds; being *wakeable* is not. Minting
writes a route, and nothing stages `live/<host>` — that is the hourly
adoption pass's job (`adoptLoop`, hourly + jitter), and
`ExecBackend.Materialize` is nil in production, so the wake path has no
on-demand fallback: it fails with "no live binary for <host>" and the edge
answers a 503 "instance failed to wake". First-wake latency for a brand new
instance is therefore up to ~1h + jitter today, and the instance looks
broken to its first visitor for that whole window. Follow-up, one of: wire
`Materialize` to stage the route's channel head on demand (which retires "no
live binary" as a wake-failure class entirely, for hand-added routes too), or
kick a targeted adopt for newly minted hosts from the provision pass.
Until one lands, titogo's signup UX has to account for it — tell the user
their instance is being prepared rather than linking them straight at a host
that will 503.

**Follow-up (Task 7 review): app-token authority does not re-derive from
membership.** An app token authorizes the instance-create/list/delete verbs
for its own app regardless of who currently belongs to the account: a
member who mints one and is later removed from the account keeps a token
that still works, and only that ex-member (holding the token) can revoke
it — there is no account-scoped listing of outstanding app tokens an
operator can use to find and kill it after the fact. Follow-up is one of:
an account-scoped token listing (so a remaining member can enumerate and
revoke), or a gate-time membership re-check for the minter on every use
(which trades a cheap gate for a lookup per call). Not built here.

## 12a. Addendum (2026-08-06, issue #66): the member-facing enable door

§3.1's "written by the operator, direct/store mode" left one bucket-only
prerequisite between "shipped, promoted, claimed, configured over the
console API" and "reachable": nothing a login credential holds could create
an app's first route. Built to close that:

- **`PUT /api/cli/apps/{account}/{app}/instances-manifest`** — the
  member-facing half of `carlos instances enable`. Gated by `apiAccountApp`
  directly (user tokens only — enabling is policy, a human act; an app
  token meets cliUser's 401, as at the token mint), budgeted on the
  address-keyed write limiter. The manifest's **domain is pinned
  server-side to `<sqid>.<PLATFORM_APPS_DOMAIN>`** — the account's own
  platform subdomain; nothing the request carries can name another. Custom
  domains stay operator/store-mode, and a standing manifest under any other
  domain is a 409, never an overwrite. Channel and seed follow the
  absent-vs-explicit split (absent preserves, explicit replaces, seed `[]`
  clears); pool and regions are operator policy the door never writes.
  The console learns the apps domain from `PLATFORM_APPS_DOMAIN` — the
  same variable the edge and agent read; unset = the door refuses (503)
  naming the store-mode operator act.
- **`carlos instances enable` API mode** — credential-first resolution
  (the §1 pattern from 2026-08-03-cli-console-api-design.md);
  `-domain`/`-pool`/`-regions` are refused in signed-in mode rather than
  ignored.
- **`carlos instances create / list / delete`** — the §9 follow-up slice,
  built: thin CLI fronts over the §7 record verbs, signed-in only
  (operators placing routes by hand keep `carlos add`).

The go-live path this completes, for a platform-domain app: enable (manifest
under `<sqid>.<domain>`) → create the record for `<app>.<sqid>.<domain>`
(one label under the pin) → provision.Reconcile mints the real route at the
apex host itself — domains.Reconcile's `byHost` guard then skips apex
minting idempotently, and `wildcardParent` covers the host at exactly the
per-account wildcard depth. No console route write anywhere: §11's "the
agent's reconcile pass is the only route writer" stands untouched.

Review outcomes (Opus, 2026-08-06), built:

- **Sibling-apex refusal.** The platform subdomain is a namespace every
  app's apex shares, so a platform-pinned manifest makes sibling apexes
  valid host shapes for the wrong app — and a record there would mint a
  real route the domains pass defers to forever. The create door refuses a
  label naming another claimed app in the account (user and app tokens
  both); custom-domain manifests never enter apex space and are untouched.
- **Guarded manifest write.** The enable door writes with
  `PutManifestIfMatch` against the etag it READ ("" = create-only), so an
  operator's store-mode manifest landing between check and write surfaces
  as a 409, never a silent re-home. `PutManifest`'s upsert stays the
  store-mode (operator-authority) semantics.
- **Domain validated at both ends.** The console refuses a malformed
  `PLATFORM_APPS_DOMAIN` at boot (the secretsPub precedent) and the door
  re-checks the composed `<sqid>.<domain>` shape before stamping it.

Recorded, not built: no per-app/per-account cap on records beyond the rate
limiter (the operator opt-in used to be the admission control — a ceiling
wants its own ruling); the enable door's read-modify-write would drop
schema-1 fields added by a NEWER binary (upgrade the console before
shipping such a field — same property the store-mode upsert has); a
non-apex instance (e.g. `alice.<app>.<sqid>.<domain>`-style multi-tenant
use under the account pin) still causes candidateApps/firstReadyUpstream to
mint the app's apex onto that one customer's socket — pre-existing
behaviour, now reachable by members, worth its own slice if platform-pinned
multi-tenant apps become a real shape.

## 12b. Addendum (2026-08-07): the console must advertise the API-backed verb

§9's "`runAdd` stays a box-side, registry-direct verb" is a statement about
where that verb *lives*, not about what the **console** should tell a reader
to run. The console had been doing both: the canary form on the app's releases
tab and the post-create flash each printed `carlos add -app <a> -channel canary/<n>
<host>` into a browser. That command opens the box's registry on local disk
(`cli.go`'s `defaultRegistry`), so it cannot work from wherever a dashboard is
being read — the same box-local-only gap CLAUDE.md names for `carlos
instances`. An operator followed it from a laptop and hit the flag validation
instead of a route.

Nothing new was needed underneath: `POST .../instances` already takes an
explicit `channel` (§7), and `provision.Reconcile`'s mint already carries
`rec.Channel` onto the route, so a canary host has been a supported
API-backed create since §12a. Both doors now render `carlos instances create
-app <a> -host <name>.<domain> -channel canary/<n>`, computed from the app's
own manifest, and lead with `carlos instances enable` when the manifest is
**proven** absent, computed in the releases tab handler rather than the shared
app chrome — the canary form lives on that tab and nowhere else. Proven is
load-bearing: the enable door writes guarded and
409s over a standing manifest, so an unreadable bucket renders the neutral
form rather than sending someone at a refusal.

`carlos add` remains correct and documented for an operator on the box — it
provisions shapes records do not model (§9). It is simply not what a console
page should hand to its reader.

Recorded, not built: the minted route shape is fixed (`Hibernate: true`, exec
backing, `DefaultSocket`) — an instance record cannot ask for `-backing unit`,
so a deployment that needs unit tenants still reaches for `carlos add` on the
box. Worth its own slice if unit-backed instances become a real shape.

## 13. Testing

- `internal/provision`: record/manifest validation matrices, key parsing
  (incl. hostile keys), create-only conflict, reconcile mint/converge/
  remove/conflict/scope/fail-safe against a dir store + temp registry.
- `internal/activator`: fresh-vs-restored matrix (absent+no replica =
  fresh; absent+replica = restored, no seed; present = warm, no seed);
  seed failure fails the wake and releases the lease; seed ordering before
  the health probe.
- `internal/console`: refusal-order tests (non-member vs member vs app
  token, byte-identical 404s asserted byte-for-byte, the family's existing
  pattern); token-kind containment both directions; create/delete/list
  e2e against an httptest console + dir store, then a
  `provision.Reconcile` pass asserting the route materializes and
  disappears without touching a neighboring hand-added route.
