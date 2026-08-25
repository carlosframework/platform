# A static site gets a URL from the CLI alone — design

Issue #186 (first-route provisioning), narrowed to its static half.

`carlos deploy` in a fresh directory logs you in, resolves your account,
creates the app, takes the artifact and saves the project defaults — and
then stops. A static app has no instance records and no `-host`, so
`staticDeployHosts` refuses:

> this app has no instance records — a static site is served by the edge
> straight from its channel pointer … Name the hostname the site answers on

The member's answer to "what hostname?" is supposed to be the platform's
own: `<app>.<sqid>.<apps-domain>`. Every mechanism that serves that name
already exists. Nothing mints it.

## 1. What is already true

Measured on main at `a347034`, not assumed:

- **DNS costs nothing.** `*.oncarlos.com` synthesises at any depth — no
  intervening node exists in the zone — so `a.b.c.oncarlos.com` already
  answers `99.81.104.219`. A brand-new `<app>.<sqid>.oncarlos.com` resolves
  to the edge the moment it is typed. There is no per-account record to
  write and no DNS seam to build.
- **TLS costs nothing.** `internal/edge/wildcard.go` derives per-account
  wildcard parents `*.<sqid>.<apps-domain>` from the live route table and
  obtains them over DNS-01. A minted route makes its own parent appear.
- **The door already accepts the shape.** `handleAPIInstanceCreate`
  (`internal/console/apiinstances.go:495`) reads a `kind` field, validates
  the host as one DNS label plus the app's own manifest domain, and refuses
  a sibling app's apex with a 409. Its own comment anticipates this exact
  request: *"a `"kind":"static"` body cannot reach for a hostname outside
  the app's own domain"*. `provision.ValidateShape` has carried the static
  rails since #137.
- **The channel is no longer a trap.** Release pipelines v2 gives a fresh
  app a one-channel `edge` pipeline at create
  (`release.DefaultPipelineChannels`), and `deployTargets`
  (`deploy.go:534`) already resolves that entry channel when an app has no
  channels yet. `edge` holds for `0s`, so the first-stable-promote bake
  window that made `hello.bdn` unreachable for three days cannot recur on
  this path.

So the gap is one missing call, not a missing subsystem.

## 2. What the member sees

```
$ carlos deploy                       # zero-arg, fresh directory, ./dist
using console.carloku.com as paul@keymail.dev
created app mysite
minted mysite.bab.oncarlos.com (static, channel edge)
shipped mysite a1b2c3d
promoted mysite a1b2c3d -> edge
deploying https://mysite.bab.oncarlos.com
a static route re-checks its channel about every 60s, so the URL can take that long to flip
mysite.bab.oncarlos.com serving a1b2c3d
```

`carlos deploy -kind static ./dist` against a named app with no route
behaves identically. The mint is silent — one line in the same voice as
today's `attached <host>` from `attachUnclaimedHost` — because a deploy
that already auto-attaches a hostname you named should not interrogate you
about the one it can derive.

## 3. Mechanism

Two existing doors, called in order, before the ship:

1. **`POST /a/<sqid>/apps/<app>/instances/enable`** — only when the app has
   no manifest. Idempotent upsert; in signed-in mode the console pins
   `Domain = <sqid>.<apps-domain>` and refuses the operator fields
   (`-domain`, `-pool`, `-regions`). Writing this manifest is the app's
   opt-in to instance provisioning (§3.1 of the instance-provisioning
   spec), and "this app may hold names in the platform namespace" is
   exactly what we mean by it.
2. **`POST /a/<sqid>/apps/<app>/instances`** with

   ```json
   {"host": "<app>.<sqid>.<apps-domain>", "kind": "static", "channel": "<resolved>"}
   ```

Everything downstream is untouched: the provisioning reconciler mints a
`kind:static` route from the record, the edge serves that channel's tar,
and the wildcard parent follows.

### 3.1 The channel is explicit, always

This is the one rail that must not bend. With no channel in the body and
no channel on the manifest, the door defaults the record to **`stable`**
(`apiinstances.go:575`) — while a fresh app's pipeline entry is `edge`.
The record would then follow a channel nothing ever promotes to, and
**there is no door to change a record's channel afterwards**: `carlos
route -channel` on the box is reverted by the provisioning reconciler
within seconds of the next serial bump, and `PATCH /instances/{host}`
covers only `addrs` and `probe`. Repairing `hello.bdn` took a raw bucket
write.

So the mint sends the channel `deployTargets` resolved, and a test asserts
the body carries it. (The missing door is real and is fixed in its own
spec, `2026-08-23-record-channel-change-design.md`; this rail stands even
once that lands, because a record born on the wrong channel is still a
route that serves nothing until someone notices.)

### 3.2 Where it hooks into deploy

`staticDeployHosts`'s refusal becomes a **typed** `errNoStaticHost`,
following the `errAmbiguousChannel` precedent. The reason is recorded in
that precedent's own comment: matching on error text once turned the
no-instances refusal — which merely *mentions* `-channel` — into a ship and
promote after an unrelated question. Deploy acts on the type or not at all.

`runDeploy` catches it, resolves the channel, mints, and continues with
`hosts = [host]` and `channel = record.Channel`. The mint runs **before**
the ship, matching `attachUnclaimedHost`'s ordering: a route whose channel
pointer does not exist yet is inert, not broken, and the alternative — ship
first, mint after — leaves a published version with nothing serving it if
the mint fails.

Idempotency is free. After the first deploy the static record is in the
instance list, so `staticDeployHosts` resolves the host from it and the
mint is never reached again.

## 4. Refusals

Surfaced verbatim, never papered over: the 409 sibling apex ("`x` is app
`y`'s platform apex — create it as an instance of `y` instead"), the
instance-budget refusal, and every shape refusal `ValidateShape` owns. An
app that already has a non-static record is not on this path at all
(`staticOnlyRecords`), and an explicit `-host` keeps today's
`attachUnclaimedHost` behaviour unchanged.

One case needs a deliberate fallback: **a deployment with no
`PLATFORM_APPS_DOMAIN`** — a self-hosted box, tito's shape. The enable
door answers 503 naming console configuration. Deploy must not surface
that to somebody who only wanted a URL: it falls back to today's "name the
hostname with `-host`" refusal, which is the honest answer on a deployment
that has no platform namespace to mint from.

## 5. CLI surface

- `carlos instances create -kind static` exposes the kind the door already
  accepts (`instanceCreate` in `apimode.go:2026` gains a `kind`
  parameter; empty keeps today's instance default).
- `carlos deploy -host` changes meaning in its help text only: from
  "required for an app with no instances" to "serve on this hostname
  instead of the app's platform host".

No new verb. "Instances" remains odd vocabulary for a site with no
process; the member never types it, because deploy does. Recorded as a
naming debt, not fixed here.

## 6. What this deliberately does not touch

- **`deniedDomains` stays absolute.** The apps domain and everything under
  it remain unclaimable through `carlos domains attach`. That door is for
  hostnames the caller's own DNS controls; the platform namespace belongs
  to the instances door, exactly as its comment says.
- **The domains reconcile pass is unchanged.** Its apex mint is skipped by
  the existing `byHost` guard, and `routeFor`
  (`internal/provision/reconcile.go:71`) sets no `Platform` column — so the
  pass never gains removal authority over a record-minted route. Both
  checked against the code, not reasoned about.
- **Binary apps keep their dead-end.** #186's other half needs region,
  pool and upstream-shape decisions a static route does not have. Left
  open, and the issue says so.

## 7. Testing

Unit, in `deploy_test.go`:

- `deployTargets` returns `errNoStaticHost` (typed) for a static kind with
  no `-host` and no records; still returns it when records exist but are
  all non-static.
- The mint body carries both `kind: "static"` and the resolved channel.
- No mint when a static record already exists, and none when `-host` was
  given.
- The apps-domain-less deployment falls back to the `-host` refusal.

Console, in `apiinstances_test.go`:

- `kind: "static"` at the app's own apex is created, and the stored record
  round-trips its kind and channel.
- The same body at a sibling app's apex is 409.
- A host outside the manifest domain is 400.

End-to-end, through the existing fake-console harness: the three calls in
order, and the printed lines. Every test that shells out to the binary
builds its environment through `carlosTestEnv` with a scratch `cmd.Dir` —
the rule this repo paid for with 40 real accounts on the production
console.

Live: a throwaway static app deployed on flagship and verified with `curl
-sI --resolve` for `X-Carlos-Version`, using the binary built from this
branch.

## 8. Follow-ups filed, not fixed

- A record's channel is unchangeable through any door — the second half of
  tonight's work, spec'd separately.
- "Instance" is the wrong member-facing word for a static route.
