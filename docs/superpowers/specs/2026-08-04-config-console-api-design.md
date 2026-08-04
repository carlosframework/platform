# Config through the console API, and config that converges — issues #43 and #44

**Date:** 2026-08-04 · **Status:** approved (Paul, via issues #43/#44 — "aiming
today to be able to do all day-to-day app related admin via API commands") ·
**Slice:** 1

## Problem

Two halves of the same gap, found in one deploy (seapointish, #43/#44):

1. **#43** — `carlos env`/`carlos secrets` still open the deployment bucket
   directly. Every config path in `appconfig_cli.go` calls `openStore()`
   unconditionally; there is no credential-first mode resolution there at
   all, unlike ship/promote (spec 2026-08-03-cli-console-api-design.md, which
   listed env/secrets as out of scope in §7). So "give Vicky deploy access"
   still means giving her AWS credentials the moment her app needs a secret.
2. **#44** — a config write sits in the bucket for up to ~70 minutes before
   an instance sees it (`configSyncLoop` is hourly + jitter), and the only
   lever to apply it sooner is `systemctl restart carlos-edge` over SSM —
   restarting the whole box's TLS terminator to deliver one app's variable.
   Canary releases already solved this exact complaint with
   `canaryAdoptLoop`; config has no equivalent, and no CLI verb either.

## Decisions

1. **Config gets console doors, same gate as the release doors.** Secrets
   are sealed client-side with `CARLOS_SECRETS_PUBKEY` before they leave the
   operator's machine — the console relays an opaque envelope, strictly less
   sensitive than the artifacts it already accepts. Only the box holding
   `CARLOS_SECRETS_KEY` can ever decrypt; the console gains no new secret.
2. **The console may serve the secrets PUBLIC key** (`Config.SecretsPub`,
   from `CARLOS_SECRETS_PUBKEY` in the console's env; optional). It is
   public material by design ("can be held widely — it only encrypts"), and
   serving it is what makes `carlos auth login` sufficient for
   `secrets set` with no other setup. CLI resolution: env var wins, console
   fallback, neither → a fatal that names both fixes.
3. **Convergence is a generation object, not a faster full sweep.** Every
   successful config write (default bundle, environment bundle,
   exec-delivery flag) also touches `apps/<acct>/<app>/config-gen.json`.
   The agent polls that one small object per exec-config app every ~3s
   (mirroring `canaryAdoptLoop`) and runs `SyncExec` only when an etag
   changes. `SyncExec` already bounces only on real content change, so a
   spurious touch is one wasted read, never a bounce.
4. **`carlos env sync` is the escape hatch** — a generation touch, remote
   (console door) or direct (bucket). It targets the app, never the box's
   shared edge service.
5. **Direct-bucket mode is byte-identical to today** when
   `CARLOS_DEPLOYMENT_BUCKET`/`_DIR` is set — same credential-first
   resolution, same `-console`-alongside-store-env refusal as ship/promote.
   Old CLIs keep working; they just don't bump the generation, and the
   hourly loop remains the floor for them.

## §1 Wire shape: the generation object (additive)

`apps/<acct>/<app>/config-gen.json`, sibling of `config.json`:

```json
{"schema": 1, "touched_at": "2026-08-04T12:00:00Z", "nonce": "<16 hex bytes>"}
```

One per app, covering ALL its bundles (default + every environment): the
consumer (`SyncExec`) resolves per-(app, environment) itself, so the signal
only needs app granularity. Change detection is by ETAG, not content —
`touched_at`/`nonce` exist for humans debugging, and to guarantee distinct
bytes per touch. Written via CAS read-modify-write; a CAS conflict on the
touch means someone else just touched it, which is success (the signal
fired), never an error. Absent gen object = app last written by an older
CLI: legal forever, hourly convergence still applies. Bump failure after a
successful manifest write is logged, never returned — the write DID land;
the cost is hourly-instead-of-seconds, not wrongness.

Consumer audit (the rule this repo has paid for three times): listers of
`apps/` are `domains/reconcile.go` (attributes keys by path segments; a new
sibling file under an app prefix it already attributes is inert) and
`release/qualified.go`'s key parsers (never read config keys). The gen
object only ever exists alongside `config.json`, so it can't mint an app
where none existed.

## §2 API surface (server)

Three doors under `registerCLIRoutes`, all bearer, all through the same
`apiAccountApp` gate (byte-identical 404 for unknown account / unknown app /
someone else's account), write limiter `s.cli.write` keyed by address on the
mutating two. No signing-key check — config manifests aren't signed.

- `GET /api/cli/apps/{account}/{app}/config[?environment=<name>]`

  ```json
  {"bundle": "default",
   "exec_delivery": "file",
   "secrets_pubkey": "<b64>",
   "environments": ["staging"],
   "vars": [{"key": "PORT", "kind": "env", "value": "8080"},
            {"key": "BANK_KEY", "kind": "secret"}]}
  ```

  `vars` sorted by key; secret values structurally absent (the console
  couldn't read them if it wanted to). `exec_delivery` only for the default
  bundle, omitted when unset. `secrets_pubkey` omitted when the console has
  no `SecretsPub`. `environments` always present (possibly empty) — powers
  `carlos env environments` without a fourth door.

- `PUT /api/cli/apps/{account}/{app}/config`

  ```json
  {"environment": "",
   "set": {"PORT": {"kind": "env", "value": "8080"},
           "BANK_KEY": {"kind": "secret", "envelope": "<b64>"}},
   "unset": ["OLD_KEY"],
   "exec_delivery": "file"}
  ```

  Refusals, cheap-first after the gate: empty request (no set, no unset, no
  exec_delivery) → 400; `environment` `"default"` or invalid → 400; bad var
  name/value (`ValidVarName`/`ValidVarValue`) → 400; malformed envelope
  (`CheckEnvelope` — structural: base64, eph point parses, minimum length;
  refused NOW because a garbage envelope otherwise stalls the app's whole
  config at render time, hours later and out of sight) → 400; secret var
  with `value` or env var with `envelope` → 400; `exec_delivery` alongside
  a named environment → 400 (app-level only, same rule as the CLI);
  `exec_delivery` not `"file"`/`"off"` → 400; unset-only against a bundle
  that doesn't exist → 409 (same refusal `applyAt` makes — a phantom bundle
  satisfies route existence rails); CAS conflict → 409 "config changed
  concurrently — try again"; store failure → 502, bucket never described in
  bucket terms. Success: `{"result": "ok", "removed": N}` — N actual
  removals, not the argument count (2026-08-02 review, MINOR 9, applies on
  the wire too). Values never audited, never logged: audit detail is counts
  and bundle, e.g. `config: 2 set, 1 unset (default) (cli)`; exec-delivery
  audits as `exec-delivery file (cli)`.

- `POST /api/cli/apps/{account}/{app}/config/sync` — body `{}`. Touches the
  generation. `{"result": "requested"}`. Audited (`config-sync`): it makes
  instances restart, which an operator reading audit rows must be able to
  see.

The console's box role already covers `apps/<sqid>/<app>/config*` writes —
the same store credentials the ship door verified live on tito (spec
2026-08-03 §4).

## §3 CLI

Every `env`/`secrets` subcommand gains `-console` and the exact
`resolveMode` split ship/promote use: store env set → direct, unchanged;
credential → API mode with the `using <console> as <addr>` line; both →
refused. New subcommand `carlos env sync -app <a>` (both modes; direct mode
touches the gen object itself). `secrets set` in API mode seals with
`CARLOS_SECRETS_PUBKEY` if set, else the console's served pubkey, else a
fatal naming both fixes. `secrets genkey` is local-only either way (mints a
keypair, touches no store).

## §4 Agent

`configGenLoop`, beside `canaryAdoptLoop`: gated on `CARLOS_SECRETS_KEY`
exactly like `configSyncLoop` (no key → SyncExec can't run → polling would
signal no one). Every 3s + jitter(1s): list routes, take the distinct
(account, app) pairs of exec-config-shaped routes
(`appconfig.ExecConfigApps` — the exported union of `execSyncable` and
`execAddrCandidate` shapes, so the loop's eligibility can never drift from
SyncExec's), read each gen object's etag. First sight of an app records
silently (boot must not re-bounce the world; `configSyncLoop`'s ~1min first
pass owns boot convergence). Any etag change — including absent→present —
triggers ONE `SyncExec` pass for the tick, not one per app. Absent stays
absent silently. Hourly `configSyncLoop` stays as the floor (old CLIs,
missed ticks, #27's boot-retry gap).

Unit-backed apps join the same fast path (amended 2026-08-04, approved).
The poll set is the UNION of `appconfig.ExecConfigApps` and the new
`appconfig.UnitConfigApps`, read once per app (one generation object per
app however its routes are backed), and `genPollPass` reports two bools:
`execChanged` runs `SyncExec` as before; `unitChanged` touches
`<dataDir>/config-sync-requested`, which a new `carlos-adopt.path`
(`PathChanged=/data/config-sync-requested`) relays into a root pass that
does the unit half — `appconfig.Sync` into `/etc/carlos/apps` plus
try-restart. No new privileged code: the agent still writes nothing under
`/etc` and restarts no unit; it only asks. An app holding both route shapes
sets both halves off the one read.

The relay's target is `carlos-config-sync.service`, a new oneshot running
`carlos adopt -config-only` — deliberately NOT `carlos-adopt.service`
(2026-08-04 review, finding 1). That unit's `RunAdopt` also runs
`release.Pass` and `NagExpiredCanaries`, so pointing a per-config-write
trigger at it would let one app's `carlos env set` stage and cut over a
DIFFERENT app's pending release seconds later, and would fire the canary-TTL
nag per config write instead of hourly — breaking the "the nag belongs to
the hourly root pass alone" split `release/adopt.go` and `RunAdopt` both
depend on. `-config-only` returns immediately after the config half; release
adoption stays entirely on `carlos-adopt.timer`. The new service carries
`StartLimitIntervalSec=0` (a path-triggered unit must not latch into
start-limit-hit after a burst of writes and then ignore every later trigger)
and no `[Install]` section (the path unit is its only starter).

Liveness is probed like the timer's: `configPathActive()` asks
`systemctl is-active carlos-adopt.path` each status tick, published as
`config_path_running` on the box snapshot and per-box in the fleet feed and
boxes table. Same failure mode as the timer's (enabled ≠ armed) and the same
argument for publishing it — an unarmed path unit degrades silently, which
is exactly what the status page exists to catch. Not rolled up into a
fleet-wide field: worst-of aggregates exist only where the page shows a
tile.

Three consequences, all accepted:

- A `PathChanged` event landing while `carlos-config-sync.service` is
  mid-run can be lost (systemd does not queue it). The next config write
  re-touches the marker, the exec half converged in-process regardless, and
  `carlos-adopt.timer` delivers within the hour.
- The loop stays gated on `CARLOS_SECRETS_KEY`, so a box whose AGENT lacks
  the key gets no fast path for its unit apps either, even though the root
  pass that would run holds its own key. In practice both units read the
  same `/etc/carlos/host.env`; the timer floor stands regardless.
- DEPLOY PREREQUISITE: the unit half is inert until a box gets a unit
  refresh installing `carlos-adopt.path` + `carlos-config-sync.service` and
  then `systemctl enable --now carlos-adopt.path` (the .service needs
  install only — no enable, no start). Shipping the binary alone changes
  nothing: the agent writes the marker, nothing watches it, and unit-backed
  config keeps the hourly floor. `config_path_running` is how an operator
  sees which boxes still need that step.

Cardinality note: unlike canary channels this polls every exec-config app,
but one small GET per app per 3s against the store the canary loop already
hits every 2s is the same order of cost the platform has already accepted;
the read is the cheapest object in the bucket.

## §5 Out of scope (recorded, deliberate)

- ~~Unit-backed route fast convergence (root adopt path owns it).~~ Closed
  by the §4 amendment above: a root pass still owns the delivery, the agent
  just asks it to run now — and it is the config-only pass, never release
  adoption.
- `#27` (configSyncLoop boot retry) — narrowed by this spec (the gen loop
  re-arms convergence on the next write) but not fixed by it.
- Browser console config UI — CLI-only surface today, same as ledgers.
- Notifying/redelivering on secrets ROTATION (`genkey` re-runs) — key
  distribution is host.env territory.

## §6 Testing

- appconfig: gen bumped by every write path (apply / applyEnvironment /
  SetExecDelivery); CAS-conflict touch is success; CheckEnvelope
  accepts Seal's output and refuses truncation/garbage/valid-b64-wrong-shape.
- console: refusal matrix per §2 (gate 404s byte-identical, every 400/409),
  round-trips (env, sealed secret opaque end-to-end, environments,
  exec-delivery), secrets_pubkey presence/absence, sync door touches gen,
  audit rows carry counts never values.
- CLI: mode resolution reuse (matrix already pinned by apimode_test.go);
  API-branch output parity with direct mode; secrets pubkey resolution
  order (env → console → fatal).
- agent: the per-tick decision extracted as a pure-ish helper
  (`genPollPass`) and tested (first-sight silent, change triggers, absent
  stays silent, one sync per tick; and per half — unit movement requests the
  root pass only, exec movement syncs only, a both-shapes app sets both off
  ONE read, cache pruning covers the union); the loop itself stays untested
  by convention like adoptLoop/statusLoop. `UnitConfigApps` mirrors
  `ExecConfigApps`' own test; the bootstrap unit-list and arm-the-timers
  tests cover `carlos-adopt.path` being installed, enabled AND started, and
  the staging-dir test pins the relay's target (`carlos-config-sync.service`,
  never `carlos-adopt.service`), its `-config-only` ExecStart, its
  `StartLimitIntervalSec=0` and its lack of `[Install]`. A host test pins
  that every probed unit name is one bootstrap installs and arms; a status
  test pins `config_path_running` travelling Probes → Box → FleetBox, and
  that a pre-#44 snapshot without the key still parses as null.
- CLI wire: `?exact=sqid` and `?environment=` TOGETHER on a config read —
  both as the raw query string and as the two values the server parses —
  pinned at the client seam and end-to-end from `env list -account-id`.
- e2e (auth_e2e_test.go pattern): login → env set → list → secrets set
  (console-served pubkey) → list names → unset → sync → gen object moved.
