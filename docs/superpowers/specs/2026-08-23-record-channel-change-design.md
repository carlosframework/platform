# Changing which channel a route follows — design

The second half of the `hello.bdn` incident (2026-08-22). The repair
needed a raw S3 write to an unsigned bucket object and a hand-bumped
serial, because no door exists.

## 1. The defect

A route's channel belongs to its instance record. That ruling is right and
is not in question: the provisioning reconciler converges `Channel` from
`apps/<sqid>/<app>/instances/<host>.json` on every pass, which is what
makes a route's channel durable across registry rebuilds and second boxes.

The consequence is that **nothing can change it**:

- `carlos route -channel` on the box refuses a provisioned row and says
  why (`cli.go:772`) — correctly, since the reconciler reverts it "within
  seconds of the next serial bump".
- `PATCH /a/<sqid>/apps/<app>/instances/{host}` carries `addrs` and
  `probe`, and its doc states the rest of the record is fixed at create:
  identity, policy, region.
- The console's instances page is read-only on this axis.

So a member who lands a route on the wrong channel — which the platform
makes easy, since an omitted channel defaults a record to `stable`
(`apiinstances.go:575`) — has a URL that serves nothing and no way back.
Tony's `hello` was unreachable for the three days it took to notice, and
the fix was performed with credentials no tenant has and no tenant should.

This is the CLAUDE.md rule verbatim: a day-to-day task with no API/CLI
command is a product gap.

## 2. The door

`POST /a/<sqid>/apps/<app>/instances/{host}/channel`, body
`{"channel": "<name>"}`.

Its own door rather than a new field on `PATCH /instances/{host}`. The
PATCH door is deliberately ungated — upstreams and probes are operational
fields any member may move — and channel is the one record column with
release-authority consequences. Widening PATCH would put a gated field
behind an ungated handler and make the authority story of that door
conditional on which key the body happened to carry. One door, one
authority story.

The write is `provision.UpdateRecord` under the etag the record was read
with, then `bumpSerial` and an audit line, in that order — the ordering
every console-mediated write in this codebase already uses. Boxes converge
the route's `Channel` column on the next pass, seconds later.

## 3. The gate

A channel move is not a promotion, but it can achieve one. This is the
hole worth naming precisely, because guarding the wrong end leaves it
open:

> An app has `edge` (no rules) and `production` (`promote_approvals: 2`).
> Promoting `v5` onto `production` needs two approvals. Instead, move the
> production route onto `edge`. Nobody approved anything, and the
> production URL now serves `v5`.

Guarding only the **destination** misses this entirely — the destination
is the unguarded channel. Guarding only the **source** lets a route be
walked onto a channel whose policy the mover never met. So:

**A channel move must clear the rules of BOTH ends, each at its
strictest.**

- passkey required if either the from-channel or the to-channel requires it;
- approvals = the maximum, across both channels, of that channel's
  `promote_approvals` and `change_approvals`.

`promote_approvals` is included deliberately even though this is not a
promotion: it is the number that expresses "this channel's URL only serves
what N people agreed to", and a move is exactly a way to change what that
URL serves.

For a **legacy app** (no `pipeline.json`) the rule collapses to the
console's existing one: either end on the `stable` rung needs a passkey —
the byte-identical 403 with `console_url` that the promote door already
returns — and `edge`/`beta` are free.

`canary/*` stays outside the pipeline exactly as the pipelines spec
reserves it: always allowed, no rules, no bake.

Mechanically this reuses what exists: `channelRules(pipe, channel)` for
each end, `proposeOverAPI` with the computed quorum when approvals are
required, and the passkey 403 naming the console when a passkey rule
stands alone with nothing to propose. The CLI proposes and never confirms,
per §4 of the pipelines spec.

### 3.1 The target must be a channel the app has

Refused otherwise, naming the app's channels — the same shape as the
promote door's refusal for a channel the pipeline does not list. A
pipelined app is a reason to govern its own channels, never a way to reach
one it left out.

### 3.2 Bake windows need nothing here

A route moved onto a channel whose head is inside its bake window simply
does not adopt until the window expires: `HoldFor` is enforced box-side,
against the box's own clock, and the ratchet is unchanged by anything this
door writes. No console-side bake check is added, and none should be —
duplicating that decision in a second place is how the two drift.

## 4. The proposal payload

`{host, from, to, etag}`. Execution re-reads the record and refuses with
the shared `staleProposal` error if the record moved underneath the
proposal — the pipelines-v2 rule that a proposal pins its exact payload,
and that a world which moved invalidates it. The etag is the pin; `from`
is what the audit line and the console summary read back to a confirmer,
so what they approve is stated in the terms they were shown.

`kindRouteChannel = "route-channel"` joins the three existing kinds in
`executePending`'s switch and in `pendingSummary`.

## 5. CLI

```
carlos instances set-channel -app <a> -host <h> -channel <c>
```

Mirrors `set-upstreams`, which is the existing verb for "change one field
of one record". Output names both ends:

```
moved mysite.bab.oncarlos.com from stable to edge
```

For a `kind:static` record it adds the note deploy already prints — a
static route re-checks its channel about every 60s, so the URL can take
that long to flip. A gated move prints the console URL and exits cleanly,
the shape `carlos deploy` uses for a proposed promote.

`carlos route`'s existing `vRecordOwned` refusal gains one line naming
this command. That refusal already explains why the box cannot do it; the
missing half was where the member should go instead.

## 6. Not in scope

- **`Environment`.** The same record-owned shape and the same missing
  door, but a different defect with its own issue (#196: binding a route
  to an environment does not re-materialize its delivered config). Adding
  the axis here without that fix would ship a door whose effect is
  silently partial.
- **Platform+Canary rows.** The domains reconciler derives and re-asserts
  those channels; `carlos route` already refuses them and this door
  refuses them for the same reason, with the same message.

## 7. Testing

Console:

- A move on a legacy app between `edge` and `beta` lands; either end on
  `stable` is the passkey 403 with `console_url`.
- A pipelined app with `promote_approvals: 2` on `production`: moving the
  production route to `edge` proposes with quorum 2 — the bypass in §3,
  asserted as a test, from the unguarded destination.
- The union takes the maximum: `change_approvals: 3` on the source with
  `promote_approvals: 1` on the target proposes with quorum 3.
- A target the pipeline does not name is refused, and the message lists
  the app's channels.
- A stale etag at execution returns `staleProposal`.
- The write bumps the serial and writes exactly one audit line.

CLI: `set-channel` sends host and channel; a 202 prints the console URL
and exits 0; a static record prints the recheck note. Tests that shell out
build their environment through `carlosTestEnv` with a scratch `cmd.Dir`.

Live: move a throwaway app's route between channels on flagship and
confirm with `carlos routes` and the `X-Carlos-Version` header that the
box converged.

## 8. What this closes

`hello.bdn` is repairable by its owner from a terminal, with no bucket
credentials — which was the whole complaint.
