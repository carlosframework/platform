# Exec-backend config delivery — design

**Date:** 2026-08-02
**Status:** Approved (design approved in-session; merge-and-deploy-to-dev
authorized; production rollout queued for operator approval)

Extends `carlos env` / `carlos secrets` (spec
`2026-08-02-app-config-secrets-design.md`, shipped as `68d0662`) to
exec-backed routes — the instance-fleet shape — closing the limitation
recorded in that spec's §8. App-level config currently reaches only
unit-backed routes (`carlos-app@<host>`, `EnvironmentFile=
/etc/carlos/apps/%i.env`); exec-backed routes (`Backing == ""`, the fleet
default) get their environment from the activator at spawn and receive
nothing from the bucket.

## 1. Scope

- Routes the **activator spawns**: `Kind == "instance"`, `Backing == ""`,
  with a **Socket upstream** — plus the unit-path `syncable` exclusions
  (no platform-minted aliases, `Status` empty or `"ready"`, `App` set).
  These are the Eleven-shaped instances — the activator execs
  `live/<host>` and composes the child's environment.
- **Out of scope:** routes with an `Addr` upstream (proxy-only — the
  process behind them is externally managed, e.g. titogo's router fleet;
  there is nothing for the activator to configure or bounce). Sidecar
  processes (their env file is a separate, activator-owned contract).
  Unit-backed routes (already served by the root adopt path; unchanged).
- Same manifest, same CLI, same crypto, same bucket object as the unit
  path — only the materialization target and delivery loop are new.

## 2. Ownership model: a second file, never a merge-in-place

New file namespace: **`<DataDir>/<host>.config.env`** (production:
`/data/<host>.config.env`), `0600`, owned by the agent (edge) user.

- Written **solely** by config sync. Nothing else creates these files, so
  sync owns the whole lifecycle by construction — the hand-staged-file
  migration hazard that shaped the unit path does not exist here.
- Convergence: manifest exists → file converges to `RenderEnv` output
  (including to empty, when every var is unset). Manifest object **absent**
  → the file is **removed** if present (unlike the unit path, absence
  cannot mean "hand-staged": only sync writes this namespace, so a file
  with no manifest is a leftover, and leaving it would keep dead config
  flowing into spawns).
- Reap: `<host>.config.env` for hosts with zero route rows is deleted,
  under the same guards the unit path got post-review: an **empty route
  list never reaps** (registry.Open auto-creates empty DBs), and stale
  `*.config.env.tmp` files are removed. Atomic write via tmp+rename.
- The instance's own **`<DataDir>/<host>.env` is never touched** — not
  read by sync, not merged into, not reaped. It remains the box-local,
  instance-owned file carrying `CARLOS_ADMIN_TOKEN` and hand-staged vars.

**Accepted risk — no tenant isolation on disk.** Every exec-backed
instance on a box runs as the same agent uid and shares the same `/data`
directory, so `0600` only keeps *other users* out — it does not stop one
instance from reading another instance's `.config.env` (or `.env`, or any
other tenant's files). Any app process on the box can read every other
app's rendered config, secrets included. This matches the pre-existing
exposure of `<host>.env`, which already carries `CARLOS_ADMIN_TOKEN` under
the same shared-uid model — `.config.env` doesn't newly weaken anything.
Accepted for v1. Unit-backed routes don't have this property: each
`carlos-app@<host>.service` can in principle be sandboxed per-unit, so
that path has room to add real isolation later that the exec path
structurally cannot.

## 3. Spawn-time merge, instance file wins

`ExecBackend`'s spawn path composes the child environment as:

1. base: `readEnvFile(<host>.config.env)` — optional, like today's file
2. overlay: `readEnvFile(<host>.env)` — optional, exactly today's file
3. `childEnv(merged)` where **the overlay (instance file) wins every
   conflict**.

Consequences, both deliberate: `CARLOS_ADMIN_TOKEN` can never be
clobbered from the bucket (it lives only in the instance file), and a
box-local override in `<host>.env` beats central config. Operators
migrate a var to the bucket by deleting it from `<host>.env`. The token
lookup paths (`NextDue` etc.) keep reading `<host>.env` only — the token
is not config.

## 4. Delivery: an edge-side sync loop

A new **in-process loop in `carlos agent`** (`configSyncLoop`, shaped
after `adoptLoop`: first pass ~1 minute after boot, then hourly +
jitter):

- Gated on `CARLOS_SECRETS_KEY` — inert until configured, one log line,
  the same convention as every other optional loop. The edge already
  receives `host.env` via its unit's `EnvironmentFile`; **no unit changes,
  no new privileges** — `/data` is already inside the edge sandbox's
  `ReadWritePaths`.
- Resolves once per distinct `(Account, App, Environment)` among in-scope
  routes, renders once, converges every in-scope route's `.config.env`.
  The grouping and the resolution mirror the unit-path `Sync` exactly
  (pipelines design §4a): the default bundle is read once per
  `(Account, App)` via `getIfExists`, and a route with a **bound**
  environment resolves through `LoadMerged` — the default bundle overlaid
  by the named bundle, environment winning per key. Two exec instances of
  one app bound to different environments therefore get different files
  in the same pass.
- **Three-state resolution**, with this path's own file semantics for the
  middle state:
  - *resolved* — converge the file, bounce on change.
  - *never configured* (`Environment == ""` and the app has no
    `config.json` object at all) — **remove** the file. Legitimate here,
    where the unit path skips, because sync owns the `*.config.env`
    namespace outright: nothing hand-staged can live in it, so a file
    with no manifest behind it is a leftover feeding dead config into
    spawns. Subject to the mass-removal guard below.
  - *resolution failed* (bucket fetch error, or a bound environment
    missing from the bucket — `LoadMerged` treats that as an error, not
    an empty overlay) — leave the file **exactly as-is**, log loudly per
    route, every pass, and do not bounce.

  Error and absence are not merely different on this path, they are
  opposite: absence removes. Folding a missing bundle into absence would
  strip a live instance's entire config, and bounce it onto the stripped
  file, because an operator deleted a bundle.
- A mass-removal guard sits in front of the *absent* state: when more
  than one resolvable group exists and **every** one of them resolved
  absent, no removals happen this pass (the shape a mangled registry
  account column produces, where every bucket key 404s at once).
- No key-loss guard, deliberately — the unit path's `lostKeys` /
  `defaultMissing` refusal exists because `/etc/carlos/apps` files may be
  hand-staged, and has no counterpart here for the ownership reason
  above. §2's accepted risk is the same argument.
- Die-free per group, like `release.Pass` and the unit-path `Sync`.
- The root adopt path (`carlos adopt`) is **not** taught about exec
  routes; the two writers never share a namespace. (The root one-shot
  also can't bounce the edge's children — placement follows capability.)

## 5. Bounce on change

When a route's `.config.env` **content changes** and the activator has a
**running** instance for that host, the sync asks the activator to stop
it (a new small `Service` method wrapping the existing stop machinery).
The next request — or the schedule wake — respawns it through the normal
wake path, which now composes the fresh env. Semantics match the unit
path's restart-on-change: converged within one pass fleet-wide.

- Not running / hibernated → no bounce; the file is picked up at next
  wake. No instance is ever *started* just to receive config.
- Bounce is best-effort and logged; a bounce failure never aborts the
  sweep.
- Activator disabled (no hibernate bucket) → no exec children exist to
  bounce; the loop still materializes files so spawns pick them up when
  the activator is enabled.

## 6. Non-goals

- Rewriting or merging `<host>.env` in place (rejected: fragile ownership
  tracking; the token lives there).
- Fetch-at-spawn from the bucket (rejected: bucket latency/availability
  in the wake path, no on-disk artifact to debug).
- Per-sidecar config, addr-route delivery, and key rotation/rewrap — all
  unchanged from the parent spec's §6/§8.

The pipelines `environments/` reconciliation is **no longer** a non-goal
here: §4's resolution *is* that reconciliation for the exec path. The
unit path was reconciled first, in the environments slice itself (main's
`Sync`); this spec's implementation follows it, deliberately mirroring
its grouping and three-state resolution so the two halves of delivery
never drift apart on what a route's config *is* — only on what a file
absence *means*, which is a property of who owns the namespace.

## 7. Companion track: issue #14 prep (kass backing stamp)

- Stage `fix-kass-backing.sh` (surgical
  `UPDATE routes SET backing='unit' WHERE host='home.kass.training'` +
  verify select) to the flagship bucket's `ops/` prefix for the
  operator's one-command morning run. A registry-row `carlos add` upsert
  is explicitly the wrong tool (it would reset the route's
  `canary/rehearsal` channel mid-bake).
- Find where the registry rebuild path dropped `Backing` and fix it to
  carry the column through, with a regression test.
- Amend the parent spec's §8 to record that the exec limitation is
  addressed by this design.

## 8. Testing

- **Merge precedence** (the load-bearing test): a var in both files
  resolves to the instance file's value; `CARLOS_ADMIN_TOKEN` present in
  `<host>.env` and (maliciously) in the bucket manifest still yields the
  instance file's token in the child env.
- Lifecycle: converge on set; converge-to-empty on full unset; **file
  removed when the manifest object is deleted**; reap on route removal;
  empty-registry guard holds; `.tmp` hygiene.
- Bounce: content change + running instance → exactly one stop; unchanged
  content → no stop; not-running → no stop, file still written.
- Inert: no `CARLOS_SECRETS_KEY` → loop exits after one log line, no
  files touched.
- Scope filter: addr-upstream and unit-backed routes are untouched by the
  exec sweep.
- **Live proof on dev** (merge-and-deploy-to-dev authorized): dev's
  `helloworld` is exec-backed — `carlos env set`/`secrets set`, watch the
  agent loop materialize `/data/helloworld.dev.oncarlos.com.config.env`
  and bounce, verify the child's real environment via
  `/proc/<pid>/environ`, then unset/cleanup. Production rollout queued
  for operator approval.
