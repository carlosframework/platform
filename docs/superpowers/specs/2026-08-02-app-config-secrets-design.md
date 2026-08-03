# App config and secrets — `carlos env` / `carlos secrets`

Apps deployed on the platform get runtime config today by an operator
hand-staging a plaintext file, `/etc/carlos/apps/<app>.env`, directly onto
each host (`carlos-app@.service` already reads it via
`EnvironmentFile=-/etc/carlos/apps/%i.env`). There is no CLI for it, no
bucket-backed record of what an app's config even is, and secret values sit
on disk protected only by file permissions. This spec gives operators a
`carlos env`/`carlos secrets` CLI, backed by the deployment bucket — the
same "no control-plane server, bucket is source of truth" model `ship`/
`promote` already use — with secret values encrypted at rest and in
transit.

## 1. Scope

**App-level only.** This covers per-app runtime config and secrets — the
`heroku config:set` analog. It does **not** cover host/platform bootstrap
config (`host.env`, `CARLOS_RELEASE_KEY`, the deployment bucket
credentials): that stays exactly as it works today, manually staged by
whoever provisions a host. The two are different trust boundaries — bucket
content is fleet-wide and self-service per app; `host.env` is host
bring-up, done once per box by someone with SSH/SSM access.

One set of values per app, shared across every channel it runs (canary,
stable, whatever else). Per-channel overrides (a canary pointed at a
staging DB while stable points at prod) are a real future need but not a
v1 requirement — nothing here forecloses adding a per-channel layer later,
it's just not designed in now.

## 2. CLI

```
carlos env set     -app <a> KEY=value [KEY2=value2 ...]
carlos env unset    -app <a> KEY
carlos env list      -app <a>

carlos secrets set   -app <a> KEY=value [KEY2=value2 ...]
carlos secrets unset -app <a> KEY
carlos secrets list  -app <a>
carlos secrets genkey
```

`env` values are plain config — not sensitive, always shown in full by
`list`. `secrets` values are sealed client-side before upload; `secrets
list` prints key names only, values are never re-displayed by the CLI once
set (the same convention Heroku/Fly config-var tooling uses — if you need
the value again, read it from wherever you got it, not from carlos).

`carlos secrets genkey` mints the new `CARLOS_SECRETS_KEY` /
`CARLOS_SECRETS_PUBKEY` pair (see §4). This is a **new, separate verb**
from the existing `carlos genkey`, which keeps minting the unrelated
release *signing* key exactly as it does today — overloading that verb for
a differently-shaped key (encryption, not signing) would make its output
ambiguous.

## 3. Storage

One manifest per app, `apps/<acct>/<app>/config.json` in the deployment
bucket — account-scoped like every other app key `internal/release`
already writes (`AppPrefix(acct, app)`; app names are unique only within
an account, not globally) — holding both env and secret entries together
so materialization is a single fetch:

```json
{
  "schema": 1,
  "app": "keymail",
  "vars": {
    "LOG_LEVEL":  {"kind": "env",    "value": "debug"},
    "SES_SECRET": {"kind": "secret", "envelope": "<base64 ephPub‖iv‖ciphertext>"}
  }
}
```

Writes are read-modify-write through the same `Store` abstraction and
If-Match/CAS pattern `internal/release.Promote` already uses for channel
pointers: a `set`/`unset` reads the current manifest, applies the change,
and writes back conditioned on the object being unchanged since the read.
A racing concurrent edit surfaces as `ErrCASConflict` (already defined in
`internal/release`) and the CLI reports it and exits non-zero rather than
silently clobbering the other write. This lives in a new `internal/
appconfig` package, parallel to `internal/release`, not inside it — config
manifests and release manifests are different objects with different
shapes, sharing only the underlying `Store`.

## 4. Crypto

A new keypair, distinct from `CARLOS_RELEASE_KEY`/`CARLOS_RELEASE_PUBKEY`:

- `CARLOS_SECRETS_KEY` — private, **decrypts**. Must be present in every
  host's `host.env` in the deployment (the adopt pass needs it to
  materialize `.env` files). This is the sensitive half.
- `CARLOS_SECRETS_PUBKEY` — public, **encrypts**. Safe to hold widely —
  even checked into a repo — since it grants only the ability to add new
  secrets, not to read existing ones.

This is the mirror image of the release signing key's sensitivity split
(there, the *private* half stays off every host and only the *public*
half is fleet-wide; here, the *private* half has to be on every host and
the *public* half is the safe-to-share one) — worth calling out explicitly
since it's easy to reach for the same shape as the release key and get the
sensitivity backwards.

The envelope format mirrors the framework's planned crypto core (`Seal`/
`Open`: ECDH-P256 ephemeral → HKDF-SHA256 → AES-GCM, wire shape
`ephPub(65) ‖ iv(12) ‖ ciphertext`), but is **reimplemented as a small
internal primitive inside `platform`**, not imported from the `rastrillo`
repo. Platform is the substrate the framework is built on top of; a
platform → framework import would run the dependency backwards. Given the
primitive is fully specified already (§6 of the framework design doc), this
is copying a well-defined ~100-line shape, not inventing new crypto.

`carlos env` values are never encrypted — plaintext in the manifest and in
`list` output, matching that they're config, not secrets.

## 5. Distribution and materialization

No new poller — but specifically the **root-run** one. The platform
already runs release adoption through two paths: an in-process loop inside
`carlos agent` (`carlos-edge.service`), and a root `carlos adopt` one-shot
fired hourly by `carlos-adopt.timer`. They are not redundant by accident —
`carlos-edge.service` runs as an unprivileged user under
`ProtectSystem=strict` with `ReadWritePaths=/data /run/carlos` only, so it
cannot write `/opt/carlos` (the version store) or `/etc/carlos/apps`
(per-route env files) at all; `carlos-adopt.service` runs as root
specifically because a pass needs to. Config sync has the exact same
filesystem-write shape as release staging, so it belongs on the same side
of that split: **the root `carlos adopt` path only**, never the in-process
loop inside the sandboxed edge unit (adding it there would just log
permission errors hourly for no effect). Config isn't versioned or
channeled, so it doesn't need the ~2s canary-speed path either — the
hourly root cadence is enough.

Each `carlos adopt` pass resolves every distinct `(Account, App)` among the
box's routes once, fetches `apps/<acct>/<app>/config.json`, and decrypts
its `kind:"secret"` entries with `CARLOS_SECRETS_KEY` (sourced from
`host.env`, alongside `CARLOS_RELEASE_PUBKEY` — both are read by
`carlos-adopt.service`'s existing `EnvironmentFile=-/etc/carlos/host.env`,
no unit change needed). A box with `CARLOS_SECRETS_KEY` unset simply skips
config sync — inert until configured, the same convention every other
optional loop in this codebase already follows.

**Important: the env file the systemd unit reads is keyed by *route host*,
not by app.** `carlos-app@.service`'s `EnvironmentFile=-/etc/carlos/apps/
%i.env` — `%i` is a route's `Host`, the same value that names its
`live/<host>` symlink. Since one app can run several simultaneous routes
on a box (e.g. a `stable` route and a `canary/*` route are two different
hosts, per `release.Pass`'s existing per-route convergence), the *same*
decrypted config is materialized once per route: for every route on the
box whose `App` matches, the adopt pass computes `/etc/carlos/apps/
<route.Host>.env`'s content and, if it differs from what's on disk,
rewrites it (root-owned, 0600, same as today's hand-staged file) and
restarts that route's `carlos-app@<route.Host>.service` — the same
restart path already used when a new release is adopted for that route.
Unchanged routes get neither a write nor a restart. No change to the
systemd unit itself; `EnvironmentFile=-/etc/carlos/apps/%i.env` already
exists and already does the right thing once the file is real.

## 6. Non-goals

- Per-channel config/secret overrides (§1).
- Host/platform bootstrap secrets — `host.env` stays manually staged (§1).
- Any AWS-specific secret backend (SSM Parameter Store, Secrets Manager).
  Tying this to an AWS service would cut against the platform's
  self-hostable, bucket-is-source-of-truth design.
- Any authorization layer beyond bucket-write IAM. Matches how `ship`/
  `promote` work today — whoever holds bucket-write credentials for a
  deployment can set any app's config in it; there's no additional
  mechanical access control being added here.

## 7. Testing

- Golden envelope test vectors for the seal/open primitive, so the format
  can't silently drift once real secrets depend on it (no JS twin exists
  on the platform side, unlike the framework crypto core, but the
  vector-based test is worth having regardless).
- A CAS-conflict test: two concurrent `set` calls against the same app,
  the second must fail with `ErrCASConflict` rather than silently losing
  the first write.
- An adopt-pass integration test asserting both halves of §5: a config
  change produces the right `.env` file content and a restart; an
  unchanged config produces neither.

## 8. Post-review amendments (2026-08-02)

Recorded after the whole-branch review, before merge:

- **Exec-backed routes are out of scope for materialization (for now).**
  §5 reasons entirely from `carlos-app@.service`'s `EnvironmentFile`, but
  a route with `Backing == ""` (the default, and the Eleven shape most of
  the fleet has) runs as an exec child of the agent and reads
  `/data/<host>.env` — a file the activator owns and that also carries
  `CARLOS_ADMIN_TOKEN`, so it must be *merged into*, never overwritten.
  Until that's designed, `Sync` skips exec-backed routes with a log line
  rather than writing a file nothing reads. Extending config sync to the
  exec backend is explicitly future work.
  *Addressed 2026-08-02 by `2026-08-02-exec-config-delivery-design.md`:
  exec delivery ships via a sync-owned `/data/<host>.config.env` layered
  under the instance's own env file at spawn.*
- **Sync runs before release adoption in the pass**, so a newly adopted
  route's first start already sees its env file and a pass carrying both
  a release and a config change never starts the new binary against stale
  config.
- **An empty route list never reaps.** `registry.Open` silently creates an
  empty database when handed a wrong path or an unmounted `/data`, so zero
  routes is an easily reachable error state, not authority to delete
  anything.
- **Values are validated at set time** (shared predicate with `RenderEnv`):
  systemd's EnvironmentFile parser mangles backslashes and quotes, and a
  value that only failed at render time would stall the whole app's config
  on every host with nothing for the operator to inspect — `secrets list`
  deliberately never shows values.
- **A manifest with `schema > 1` is refused, not downgraded** — on read
  and on write-back.
- **Key rotation stance (v1):** there is none. Values are write-only by
  design, so rotating the keypair means re-entering every secret of every
  app from its source of record. Acceptable for v1; a future
  `carlos secrets rewrap -old-key` is the obvious escape hatch.
- **Relationship to the pipelines spec:** the same-day pipelines design
  (§4 of `2026-08-02-pipelines-design.md`) sketches a second config plane
  — `environments/<acct>/<app>/<name>.json` bundles, materialized by the
  activator at spawn, with secrets *referenced* rather than inlined. This
  spec ships one inlined-(sealed)-set-per-app materialized by the adopt
  pass, which is deliberately simpler and exists today. When a pipelines
  slice implements environments, `apps/<acct>/<app>/config.json` (schema 1)
  is the object it must subsume or layer beneath (e.g. as the default
  bundle); that reconciliation is deferred to that slice, and nothing about
  this feature's bucket layout or CLI is final beyond schema 1.
