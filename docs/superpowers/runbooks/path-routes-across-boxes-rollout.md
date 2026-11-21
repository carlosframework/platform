# Path routes across boxes: rollout

This runbook rolls the release that lets a path prefix reach a target on
another box (#186, spec
`docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`).
There is no feature switch and no capability gate (spec §8). Safety comes
from doing three things in order, on each deployment, dev first:

1. Check that no published map already names a cross-box target.
2. Roll the release to every box.
3. Only then let anything publish a cross-box map.

## What changes when the release lands

Today a prefix whose target is homed on another box than the hostname
derives no row anywhere, and its requests reach the hostname's own route.
After the roll, that same map starts sending those requests to the target.
Nobody is expected to rely on the old fall-through (`ti.to` is not behind
the edge, and the Rastrillo hub scaffold has not shipped), and step 1
proves it.

## Step 1: the pre-roll check (read-only)

Run `scripts/pathmapcheck` from the release checkout against each control
bucket. It only lists and reads objects; it never writes.

```sh
AWS_PROFILE=kass    go run ./scripts/pathmapcheck -bucket carlos-dev-640012953448      -region eu-west-1
AWS_PROFILE=keymail go run ./scripts/pathmapcheck -bucket carlos-flagship-271376211898 -region eu-west-1
```

It reads every published claim under `domains/` and keeps the ones with a
path map. For each front and each target it lists every box that serves it:
each edges file under `control/edges/` is asked on its own, the way an edge
reads it. One host can have several boxes. Statics and public address routes
are on every box, and a region HA route is on two. It prints one line per
map, with the front's boxes and, for each flagged prefix, the target's:

```
hub.example.com (box-a, box-b): 3 prefixes, 1 cross-box, e.g. /paulca -> t1.example.com (box-a)
```

and ends with `OK` (exit 0) or `FAIL` (exit 1). `FAIL` means at least one
of these:

- a target is missing from at least one box that serves its front. After
  the roll that box would hop the prefix's requests to another box. A box
  that serves the target but not the front does not matter;
- a front or a target that no box serves (`no home`);
- a claim or edges file could not be listed, read or decoded. Its key is
  printed after `unreadable:`. An unreadable claim might be a cross-box
  map, so the check does not pass over it.

Record both outputs on the branch and on #186. On `FAIL`, stop: tell Paul
which maps and keys it named, and wait for his go before rolling. A
transient read error is worth one re-run first; a second `FAIL` goes to
Paul.

Any other deployment that takes this release (Tito's, for example) needs
the same check against its own bucket before it upgrades. Tell its
operator.

## Step 2: the full roll

Roll the release by the release and roll recipes, with Paul's GO, dev first
and then flagship. The roll is finished only when every box of the
deployment runs the new version. A box left on an old version can answer a
cross-box hop for a region HA target with a 503 (spec §8, accepted with the
cut of the capability gate), so a pinned or forgotten box must be rolled or
reported.

When step 1 passes, every box that serves a front also serves each of its
targets, so every box answers those prefixes locally and none hops. That
holds until step 3, so mixed versions during the roll cannot route a
request across boxes. A map published or changed after step 1 is not
covered: if one may have moved before the roll starts, run the check again.

After the dev roll, run the dev witness (spec §9): a hub on one dev box and
a tenant on another; `curl https://<hub>/<slug>/api/version` through each
box's ingress returns the tenant's `X-Carlos-Version`. Record it on #186.

## Step 3: cross-box maps may be published

Only after step 2 has finished on a deployment may anything publish a map
with a cross-box target there. The first publisher is the Rastrillo hub
scaffold. Tell the Rastrillo session when a deployment is ready, and make
sure its docs say it needs this release on every box.

The scaffold's version poll (its step 6) must allow at least a minute
before it marks a tenant `failed`. A brand-new tenant on another box is
reachable through the hub only once its box has republished its edges file
and the hub's box has polled it: up to about 35 seconds (spec §6).

## What behaves differently across boxes

- **No response cache for cross-box tenant pages** (spec §7.2, rev 5.1).
  A request that reaches a target on a box that does not serve the front is
  never looked up in or stored to the response cache. Every cacheable page
  of a tenant reached across boxes reaches the app, so a hibernating tenant
  wakes for it. Same-box path routes cache exactly as before, and purge is
  unchanged.
- **The password gate** refuses a login POST whose `next` path selects a
  target that is not a local target route (spec §7.3).
- **Door calls** never select across boxes (spec §7.4).
- **Regional names** never select by path (spec §7.1).
