# `carlos canary` — per-branch canary instances (and Woodstar's workflow on top)

**Status:** approved in conversation 2026-08-18 (Paul).
**Extends:** the pipelines design (2026-08-02) — this builds the `carlos
canary` verb that spec's §3 named and §9 deferred, and finally clears the
way to §8.4's "retiring canary.sh". Woodstar is the first consumer: its
devbox (the old canary host) was decommissioned 2026-08-18, so its
feature review currently has no deployed canary at all.

## 1. Why

The pipelines ladder starts at `canary/<name>` — "a specific change,
shipped from a worktree or a branch, disposable by default" — but the
verb that mints one was never built. Today a branch build reaches a URL
only by hand-composing ship + promote + instances create, nothing ever
cleans it up, and the one team with a real per-branch canary habit
(Woodstar) just lost its host. The platform owes members the bottom rung
of its own ladder.

Two rulings shape the design (Paul, 2026-08-18):

- **A canary is a single instance of the app you changed**, riding shared
  everything-else — not a private copy of the world. Most changes are
  client changes; canary the piece that changed.
- **The shared tier canaries ride is a persistent dev stack, not prod**:
  a branch build must not write through production services.

## 2. The verb

```
carlos canary up   -app <a> [-name <n>] [-ttl <dur>] [-environment <e>]
                   [-kind binary|static] [-target <os-arch>]
                   [-account <a>] [-console <origin>] <files-or-site-dir>
carlos canary down -app <a> [-name <n>] [-account <a>] [-console <origin>]
carlos canary list -app <a> [-account <a>] [-console <origin>]
```

Signed-in mode only (the instances doors are console-authorized writes).

**`up`** — one command from artifact to verified URL:

1. `<n>` defaults to the current git branch, sanitized to
   `[a-z0-9][a-z0-9-]*` (≤ 30 chars). Reserved names are refused:
   `dev`, `stable`, `beta`, `edge`, `main`, `prod`, and the app's own
   name.
2. Ships the artifact as the app (existing ship door; version = the
   worktree's short sha unless `-version` given) and promotes it to
   channel **`canary/<n>`** — the ladder's bottom rung, no gate in.
3. Mints (or updates) the canary **instance record**: host
   `<app>-<n>.<sqid>.<apps-domain>` (one label under the account's
   domain — TLS from the account wildcard the edge already holds),
   channel `canary/<n>`, environment from `-environment` if given, and
   **`expires_at` = now + ttl** (default `168h`). Re-`up` with the same
   name re-ships and **refreshes `expires_at`** — the TTL is idle-branch
   protection, not a deadline on active work.
4. Waits until the route serves the shipped version
   (`X-Carlos-Version` over 2xx, the `carlos deploy` wait) and prints
   the URL. The command does not exit 0 until the canary answers —
   do-and-verify inside the command; no box access assumed or needed.

**`down`** — deletes the instance record (the route retires through the
existing record-gone removal authority; parked data stays, per the
instances door's contract) and removes the `canary/<n>` channel pointer
when no other instance record references it. Releases-retention prunes
the now-unreferenced builds on its existing schedule.

**`list`** — the app's canary-channel instances: name, version, age,
TTL remaining, health slug, URL.

**Kinds:** exec (`kind:instance`) and `static` in v1. A `service`-kind
app is refused with the reason spelled out: a service route's process is
owned by a box unit, and nothing would run the canary. (Woodstar's
answer is §5b: teach the binary the exec contract.)

## 3. TTL and the reaper

One additive field on the provision record:

```go
// ExpiresAt, when set, marks this record as disposable: the provisioning
// reconciler deletes the record (and thereby retires the route) on the
// first pass after this instant. Only the canary door writes it. A
// POINTER (absent ≠ zero): every record already in a production bucket
// has no such key, and absent must mean "never expires".
ExpiresAt *time.Time `json:"expires_at,omitempty"`
```

Additive wire rule holds: records written before this change parse and
materialize byte-identically. `ValidateShape` accepts absent; when
present it requires the record's channel to be under `canary/` — an
expiring record on a non-canary channel is refused at the door and
dropped (logged, skipped) by reconcile, so nothing can ever give
production a shelf life.

**The reaper is the provisioning reconciler**, not a new loop: on each
pass, a record whose `expires_at` is past is deleted from the bucket
(logged, serial-bumped), and the existing removal phase — which already
owns "record gone → route retires", gated on `Provisioned` and scope —
does the rest. The reaper touches ONLY records carrying `expires_at`;
everything else keeps its existing authority story unchanged.

`down` and expiry converge on the same path (record deletion), so there
is exactly one teardown behavior to test.

## 4. Wiring — environments do the gluing

A canary that needs upstreams, credentials, or seed sources binds a
named environment (`-environment`), which stamps `Environment` on the
record — the same member-facing axis `carlos route` already owns (#206,
live). Config delivery renders the instance's env file exactly as it
does for any exec instance. No canary-specific config machinery exists;
if a bundle needs to differ per canary class, make another bundle.

The instances-create door today deliberately excludes `environment`; the
canary door sets it on the record it writes (same validation as
`carlos route -environment`). That exclusion was about the door's
narrow shape, not a rule against records carrying the axis at birth.

## 5. The Woodstar layer

**(a) The dev stack** — the old `dev.woodstar.app` role as CARLOS
tenancy: second instances of the existing seven apps,
`woodstar-<svc>-dev.bdm.oncarlos.com`, service-kind on loopback ports
**8461–8467**, channel **`edge`** — the ladder's own "merged to main"
rung, which is exactly what the shared dev stack is (main builds only;
`scripts/ship.sh` promotes main to `edge` by hand until build-on-merge
exists — pipelines §6 stays deferred), units in
`woodstarapp/woodstar-infrastructure`
(dev variants of the prod units: own data dir `/data/woodstar-dev`,
founder guards where state matters, dev atbridge per Woodstar's own
real-network-vs-atfake call). `dev.woodstar.app` attaches as an alias to
the dev relay's route — one label under `woodstar.app`, so the delegated
wildcard cert already covers it and **production passkeys work on dev**
(RP = apex). Dev's litestream replicates to
`s3://carlos-data-ie-271376211898/woodstar-dev/…`.

**(b) Relay learns the exec contract** — `--socket <path>` listener mode
and env-var defaults for its flags (`WOODSTAR_MEDIA_UPSTREAM`,
`WOODSTAR_INDEXER_UPSTREAM`, …, `WOODSTAR_DOMAIN`; flag beats env, env
beats default). Same recipe applies to any satellite the day it first
needs canarying — deliberately not done speculatively.

**(c) Seeding** — the relay gains a first-boot `seed` subcommand wired
as the app's exec seed argv. It reads `WOODSTAR_SEED_FROM` from the
instance's delivered env: unset → no-op (fresh canary); set to the dev
relay's litestream replica URL → restore a copy before first serve. Two
env bundles express the choice: `dev` (dev-satellite upstreams only) and
`dev-seeded` (same + `WOODSTAR_SEED_FROM`). Prod data never seeds a
canary.

**(d) `scripts/canary.sh` keeps its muscle memory:**

```sh
scripts/canary.sh up [--seed-dev]   # build this worktree's relay (linux-arm64),
                                    # carlos canary up -app woodstar-relay
                                    #   -environment dev|dev-seeded
scripts/canary.sh down
scripts/canary.sh list
```

Canary URLs are `woodstar-relay-<branch>.bdm.oncarlos.com`; review signs
in with a throwaway passkey (canaries live outside `woodstar.app`, so
prod passkeys deliberately cannot). Every `up` still ends with the
WebKit console check against the printed URL.

## 6. Testing

- Platform: full gate; verb tests (name sanitize + reserved refusals,
  TTL default/refresh, service-kind refusal text, down removes channel
  pointer only when unreferenced); record tests (additive parse golden,
  ValidateShape canary-channel-only rule); reaper tests (expired
  canary-record deleted, absent `expires_at` never touched, non-canary
  channel with `expires_at` dropped not deleted).
- Woodstar: socket-mode + env-default + seed-command unit tests; the
  live proof is one full cycle on the flagship — up, review, list,
  expiry (short `-ttl`), down.

## 7. Out of scope, named

- Service-kind canaries (no process owner; revisit if a real need
  appears).
- Build-on-merge / `edge` automation (pipelines §6 — still needs a CI
  story).
- A console canary panel (instances list already shows canary rows).
- Per-canary region/placement.
- Woodstar satellite canaries (the relay recipe applies when needed).
