# App-reserved request headers and private paths at the edge

Status: rev 4, 2026-12-05. Discussion
[#1689](https://amadan.net/carlos/platform/-/discussion/1689). A builder
check read rev 1 and raised four questions; rev 2 settles them (marked
**(B1)** to **(B4)**). Rev 2 was approved by Paul on 2026-12-04. Rev 3
records what the build and Astra's first branch review changed (round 1:
`CODEX-FINDINGS-edge-reserved-rules.md`, NOT READY, 12 P1s, all accepted).
See "Rev 3 changes" and "Rev 4" at the end.

## Why

An app can have callers it trusts that reach it over its socket, and
headers or paths that only those callers may use. Titogo is the first
case. Its router strips `X-Tito-Auth-*` and a handful of signed headers
from every request it fronts, and answers 404 for `/__internal`. On an
account host, carlos-edge sends the request straight to the instance's
socket, so the router never sees it. Checked 2026-12-04:
`GET https://compose-from-canary.go.tito.io/__internal/canonical-host`
gets the instance's own `405 Allow: POST`.

That leaves the instance's Ed25519 signature checks as the only thing
between a visitor and the identity assertion, `/__internal/canonical-host`,
the sandbox mirror operations and the relayed Stripe webhook. If Ed25519
falls, that is cross-tenant admin with no foothold needed. Titogo has no
fix of its own short of a per-instance MAC on the router-to-instance hop,
and it would rather the edge enforce the boundary.

The feature is generic: any app may declare these rules. Titogo is the
first user, not a special case.

## Paul's rulings (2026-12-04, this session)

- **P1. The rules apply to every request the edge serves for the app,
  door callers included.** The door (`internal/edge/door.go`) keeps its
  2026-09-28 ruling that it grants nothing a public request from the box
  lacks. A private route for titogo's dormant cross-region hairpin and
  remote relay delivery (titogo PRO-6266) is a separate design, done when
  that work starts, and it is not a carve-out in these rules.
- **P2. The rules are an app-level setting, not part of a build.** They
  live in the bucket as one object per app, set from the `carlos` CLI.
  Each box copies them into its registry, and the edge reads them from
  there. Shipping them in `carlos.toml` was rejected because a rollback to
  an older build would drop them silently. Pushing them only into edge
  memory, the way protection settings travel, was rejected because every
  edge restart would leave a window with no rules. A per-instance record
  field was rejected because every instance would have to carry its own
  copy.

## Goals

1. An app declares reserved request headers: exact names and name
   prefixes. The edge deletes every matching header and trailer from
   every request it serves for the app.
2. An app declares private path prefixes. The edge answers 404 for any
   request it serves for the app whose normalized path falls under one.
3. The rules hold from an edge's first request after a restart, and on a
   new box from the first request any of the app's routes serves.
4. A change reaches every box within one host pass (about 6 minutes) and
   costs no S3 requests in the steady state.

## Non-goals

- A private route that skips these rules (P1).
- Response header rules, header rewriting, or anything other than delete
  and 404.
- Console UI. The CLI and the console API are enough for v1.
- Purging cached responses when rules change. Private paths are refused
  ahead of the cache lookup (§4), so a private path can't be served from
  the cache after the rules land. A cached response that was made from a
  request carrying a reserved header was the app's own choice of cache key
  before the rules existed.

## Anti-goals

- **Never fail open after a restart or on a fresh box.** If an edge
  serves a request for an app whose rules it has not loaded yet, the
  feature is broken, even if it works the rest of the time.
- **A failed or garbled read never removes rules.** Only a successful read
  that finds no object clears them.
- **No new per-box, per-pass S3 polling** (Paul, 2026-10-25).

## 1. The setting

The object is `apps/<acct>/<app>/edge-rules.json`, at
`release.AppPrefix(acct, app) + "edge-rules.json"`:

```json
{
  "schema": 1,
  "headers": ["X-Tito-Auth-*", "X-Tito-Partner-Brand", "X-Tito-Canonical-Sig"],
  "paths": ["/__internal"]
}
```

- **Header entries** are an HTTP token. A trailing `*` makes the entry a
  prefix. Matching folds case, and folds `_` to `-` the way
  `stripVisitorHeaders` does, because CGI, Rack and WSGI read both
  spellings as the same key.
- **Refused header entries:** an entry that would match framing or
  hop-by-hop headers (`Host`, `Content-Length`, `Content-Type`,
  `Transfer-Encoding`, `Connection`, `Upgrade`, `TE`, `Trailer`); an entry
  that would match anything the platform itself sets (`X-Forwarded-*`,
  `Forwarded`, `X-Real-IP`, `Carlos-*`, `X-Carlos-*` and the geo headers);
  and a prefix shorter than four characters before the `*`. Refusing them
  keeps an app from breaking its own traffic, or a platform header, by
  accident.
- **Path entries** start with `/`, are not `/` alone, and equal their own
  `path.Clean`. They are stored lower-cased.
- **Limits:** 32 header entries and 16 path entries, each at most 128
  bytes. Duplicates are refused.

One validator (`edgerules.Valid`, in a new small package both the console
and the host import) checks all of this. The console calls it at set time.
The host calls it again at read time, because a region box can write any
app's objects, so the console is not the only possible writer.

The key sits under the app's change scope (`release.ChangeScope` maps
`apps/<a>/<b>/*` to `apps/<a>/<b>`), so a write bumps the app's generation
without new index code.

**Who can write the object (B4).** Anything that can write under the
app's prefix can replace it, an empty list included, and so turn the rules
off without the console's check. That is accepted. Writing under
`apps/<a>/<b>/` is already enough to change the app's code and config,
which can switch off the signature checks the rules protect. Clearing the
rules gives such a writer nothing it lacked. App policy moved to
`control/` because it grants the app what its own writers must not grant
themselves (egress, sizes). These rules only take things away from the
app's own traffic.

## 2. Setting it

- **Console API:** `GET` and `PUT /api/cli/apps/{account}/{app}/edge-rules`,
  with ETag CAS on the write, authorized like the protection setting's
  `PUT .../telemetry` (`handleAPITelemetryPut`): Operate only, and an
  app's own token is refused (B4). `PUT` with an empty body,
  or with both lists empty, deletes the object.
- **CLI:** a `carlos` command to show, set and clear the rules for an app.
  The command name and every string it prints go through copy review
  before they are written. Working name: `carlos reserved`.
- `show` prints the rules as stored, and says that boxes pick up a change
  within about 6 minutes.

## 3. From the bucket to the edge

**Registry:** a new table `app_edge_rules(account, app, rules, read_at)`,
with `(account, app)` as the key. `rules` is the validated JSON, and an
empty rule set is a real row. A row means "this box has read this app's
rules". A missing row means "not read yet".

**Host pass:** the agent loop's pass beside `telemetryPass` walks the
distinct `(RouteAccount(rt), rt.App)` pairs among the box's routes. It
reads each app's object through a `release.ReadGate` over the app scope,
the same way `telemetryReads.read` does, and keeps the row in step:

| Read result | Row |
|---|---|
| Object present and valid | replaced with its rules |
| Object absent | replaced with empty rules |
| Object present but invalid, or schema ≠ 1 | left as it is, logged once per pass |
| Read error | left as it is, logged; scope marked failed, so it is retried next pass |
| App no longer has a route on this box | row deleted |

The account and app always come from the route, never from the object's
body. A pass never acts on one object because of what another one says.

**Rules no later than routes (B3).** The edge enforces this, in one
place, and the route writers are left alone. There are more than ten
writers across several processes, many through root's registry broker, so
gating each one would mean ten copies of the same rule.

- `Edge.Reload` already runs on the registry's 2-second poll. It loads the
  table into a map from `account/app` to compiled rules, and each upstream
  holds a pointer to its app's entry.
- A route whose `(account, app)` has no row is **pending**. The edge
  answers 503 with `Retry-After: 1` and `Cache-Control: no-store` for it,
  and logs it. It also calls a hook the host wires
  (`SetEdgeRulesMissing`, in the same process), which reads that app's
  object at once, outside the pass, and writes the row. The next reload
  then serves the route.
- The window is one store read plus at most one reload poll. It only
  opens for an app's **first** route on a box: a fresh box, an app's
  first instance there, or a move or failover onto it. A new alias or
  custom domain for an app the box already serves finds the row already
  there.
- While the store is unreachable, a pending app stays 503 (fail closed).
  On a box that was serving the app before, the row persists across
  restarts, so nothing changes for it.

**Which edges enforce (B1).** Enforcement, the 503 for pending apps
included, is on only when the host agent arms it
(`Edge.EnableEdgeRules`, the way `EnableAssetCache` is armed). Region
boxes and fleet boxes arm it. Edges with no host pass and no rules source
don't arm it and behave exactly as today:

- the devbox edge (`newDevboxEdge`);
- the standalone `carlos edge` (`edge.Run`).

A link home is a host-agent box. Its edge is armed, and requests arriving
over the link (`ServeLinked`, `host/link_client.go`) reach `ServeHTTP` and
are checked like any other (P1). Rev 2 listed it as unarmed. That was
wrong, and it was corrected during the build.

Rules apply to every route with an app, status-kind rows included (rev 3,
Astra R1 P1-6). Demo
traffic is answered before the check and is platform-run, so it is out of
scope. A hub's forward rows are checked on the hub, and the fleet box
behind them checks again with its own copy.

**Fleet boxes (B2).** Fleet boxes read the bucket through the store door,
and the door gives the same 404 for "absent" as for "refused"
(`internal/edge/storedoor.go`, `internal/fleetapi/fleetapi.go:204`). If
the §3 table read a refusal as "absent", it would clear the rules. The
fix is to give edge-rules objects the treatment app policy already gets:

- The store door marks a 404 with `Carlos-Store-Absent: 1` when the key is
  exactly `apps/<sqid>/<app>/edge-rules.json` for the box's own account
  and the store really doesn't have it. The box may already read that key
  (`aclRead` grants `apps/<sqid>/`), so the mark tells it nothing about a
  key it isn't entitled to.
- `fleetapi.notFound` treats that key like an app-policy key: a 404 is
  absent only when it is marked, and otherwise it is
  `release.ErrRefused`, which is a read error in the §3 table and never
  clears a row.
- **Version skew.** A fleet box newer than its hub gets unmarked 404s for
  apps that have no rules, and can never confirm "no rules". It writes an
  empty row marked unconfirmed, serves the app, and logs once per pass
  that its hub's store door is too old to confirm edge rules. A later
  marked read or a real object replaces the row. This is the one bounded
  fail-open case. It only lasts until the hub rolls, the hub ships in the
  same release, and an app with rules set still gets them from the first
  good read.

## 4. Enforcement in the edge

There is one check, in `(*Edge).ServeHTTP` right after
`planDisabledAdmit` (currently `internal/edge/edge.go:2717`). By that
point, everything that decides who serves the host has run: the backhaul
and HA forwards, the gate's login re-resolution, the door's scope, the
import gate and a lapse's disabled page. It runs ahead of the meter, the
guard, the password gate, held streams, the upgrade branch, the asset
cache, the shared cache, the rate limit, the activator and the proxy.

The check looks up the rules for the **final upstream's**
`(RouteAccount, App)`. That covers account hosts, custom domains, aliases
and path routes, whose target app may differ from the host's app.

1. **Private paths.** The check takes `r.URL.Path` (already
   percent-decoded, so `%5F%5Finternal` and `%2F` are covered), runs
   `path.Clean` on it and lower-cases it. If the result equals a private
   prefix, or continues it at a `/` boundary, the edge answers 404 with
   `Cache-Control: no-store` and returns. That means `/__internal` and
   `/__internal/x` match and `/__internals` doesn't. `//__internal/x`,
   `/x/../__internal/x` and `/__INTERNAL/x` all match. The 404 is not
   metered as app traffic, never wakes an instance, and is never cached.
2. **Reserved headers.** Every matching key is deleted from `r.Header`
   and `r.Trailer`. If the request has a body, it is wrapped so the
   trailers are stripped again at EOF, as `devboxTrailerBody` does. Trailer
   values only arrive at EOF.

Deleting is idempotent, so a request that hops from an ingress box to the
home box is checked on both. That is harmless, and the home box's check is
the one that matters.

Out of scope: the host's scheduled-work runner calls `edge.UnixProxy`
directly (`internal/host/schedule_wiring.go`). It is platform traffic, not
a visitor's, and does not pass through `ServeHTTP`.

## 5. Request budget

- **Steady state, change index armed:** zero S3 requests. Each app's
  object is read once per app-scope generation change (any write under
  `apps/<a>/<b>/`, including a deploy), plus the read gate's existing
  backstop.
- **Disarmed:** one GET per app per pass. That matches what telemetry
  already costs.
- **First route for an app on a box:** one GET.

A test counts the store calls for an unchanged app over several passes.

## 6. Tests

Witnesses go through production wiring, per the production-wired witness
rule:

- **Edge, end to end:** a real `Edge` serving a registry route to a unix
  socket app that echoes the headers it received. Cover reserved names and
  prefixes in mixed case and with `_` spellings, trailers, and a private
  path in each spelling above. Also cover a door caller, and a path route
  whose target app has rules when the host's app has none.
- **Restart:** an edge started over a registry that already holds the
  rules enforces them on its first request.
- **Fresh box:** an app's first route answers 503 until its row exists,
  the missing-rules hook fills it, and a failed read keeps the route at
  503.
- **Unarmed edges:** a devbox edge and a standalone edge serve as today,
  with no 503.
- **Fleet boxes:** a marked 404 clears a row, an unmarked 404 keeps the
  row, and the unconfirmed row in the version-skew case.
- **Pass table:** each row of the §3 table, including that an invalid
  object and a read error never clear a row.
- **Validator:** every refusal in §1.
- **Request budget:** the store-call count in §5.

## 7. Rollout

The feature has no switch, because it does nothing until an app sets
rules. Once it is released and rolled to dev, the witness on dev is an
echo app with rules set: `curl` with a reserved header shows it gone, and
`/__internal` returns 404. Titogo then sets its rules on flagship. The
flagship call `GET https://compose-from-canary.go.tito.io/__internal/canonical-host`
returning 404 is the done line.

**Who and when** (stopping rule 5): titogo is asking. The rules switch on
when titogo sets them, after the release that carries this ships to
flagship.

## Left to the builder

- The exact migration and column types (including the unconfirmed flag),
  and whether the pass is its own function or folds into `telemetryPass`'s
  route walk.
- Confirming that `classifyHold`, the backhaul and the HA forwards only
  forward a request before §4's check, and never answer it from the app.
  If one does, the check moves ahead of it.
- Confirming that the far asset catch can never serve a response for a
  private path. It caches only what the home served, and the home now
  answers 404.
- Whether the 404 reuses the edge's existing plain `unknown host` body or
  an empty one. No new visitor-facing copy.

## Rev 3 changes (build and Astra round 1)

- **Status routes are not exempt.** A status-kind row with an app and a
  backend proxies like any other route, so rules apply to every route with
  an app, on both the edge and the host pass (R1 P1-6).
- **Headers the edge generates are refused.** `Accept-Encoding` and
  `Last-Event-ID` join the framing set, because held-stream legs, asset
  fills and the transport add them. A rule for them could never hold. They
  use the approved framing message (R1 P1-5a).
- **Held streams close when rules change.** When an app's compiled rules
  change, including from loaded to pending, its held streams close through
  the existing path, and the client reconnects under the new rules
  (R1 P1-5b).
- **The far asset cache checks the owner's rules.** A far hit for a
  private path answers 404. If the owner's rules aren't loaded, the far
  box forwards to the home and does not serve from cache. The host pass
  also writes rows for far asset-owner apps (R1 P1-1).
- **The edge arms before anything can dispatch.** `EnableEdgeRules` runs
  before the tunnel and link loops start (R1 P1-2).
- **One read path, per app.** The pass and the missing-rules fetcher share
  one per-app operation. It holds a per-app lock across the read, the row
  write and the read gate's mark. A definitive invalid object is
  remembered per generation instead of being read on every pass. Objects
  are read with a 64 KiB cap, and strictly (no unknown fields, exactly
  one value). The normalized form is validated before a row is replaced
  (R1 P1-3, P1-8, P2).
- **The fleet version-skew exception is now bounded.** The store door
  marks every successful object reply with `Carlos-Store-Marks:
  edge-rules`. It never marks a refusal, so there is no oracle. A fleet box
  that has seen the mark treats an unmarked 404 as a refusal and fails
  closed. Only a box that has never seen the mark from its hub keeps the
  old-hub exception (R1 P1-7).
- **Registry freshness.** `ListEdgeRules` reads on a fresh connection, as
  `List` does, so the loaded rules agree with the fingerprint that
  triggered the reload (R1 P1-4).
- **Console door.** It reads the whole body under the cap, and an empty
  body clears. It writes through the app-setting lifetime path, so a PUT
  racing an unpublish can't recreate the app's prefix (R1 P1-10, P1-11).
- **Audit durability is out of scope.** It follows the platform-wide
  `s.audit` log-and-continue pattern. Declined in R1, and on the
  follow-up list.

## Rev 4: Paul's cut after Astra round 2 (2026-12-05)

Round 2 (`CODEX-FINDINGS-edge-reserved-rules-R2.md`) was NOT READY, with
findings at the same boundaries as round 1. That triggered stopping rule 2.
Paul chose to cut the risky paths. Where these rules conflict with "Rev 3
changes" above, these win.

- **No holding or far caching for apps with rules.** An app whose loaded
  rules are not empty is never held, and is never served from the far asset
  cache. Its requests always reach the box that serves it, through the
  normal admission path.
  - At every held leg that opens, one guard looks up the current upstream.
    If the app now has rules, or its rules are pending, the hold ends.
  - The far catch forwards an app with rules (or with missing or pending
    rules) to its home before any cache work. It checks again after a
    joined fill returns.
  - An app with an empty confirmed row keeps both optimizations.
- **Fleet boxes are out of v1.** A fleet box never arms the check, and
  runs no edge-rules pass or fetcher. The hub still checks the traffic it
  forwards.
  - The console refuses a rule set that isn't empty for an app with
    instances on a fleet, with approved copy `api.reserved.fleet`. Clearing
    is still allowed.
  - The store door's absence mark and capability header stay in place, but
    no reader uses them in v1. They switch on with the fleet follow-up.
  - Known limit: an app that gets fleet instances after its rules are set
    is not checked on those fleet boxes for their direct public routes.
    That is on the follow-up list.
- **Store-open recovery is out of scope.** If both pass loops exit at boot
  because the store won't open, that is the agent's existing behaviour, not
  this feature's.
- **Small fixes.**
  - The console captures the app's identity before reading the body.
  - Any body that isn't empty must be a JSON object.
  - Each pass read gets its own 10 s deadline.
  - Reads of a stored object are bounded in memory, including on
    DirStore.
  - The console GET validates the normalized rules the same way the host
    does.
  - The CLI checks the lists before sending them, and refuses positional
    arguments.

## Rev 4 additions after Astra round 3 (round 4 approved by Paul, 2026-12-05)

- **One invariant for deferred delivery.** A held leg or a far-cache
  delivery may serve only if both conditions hold:
  - the admitted route and app are still the current published upstream;
  - that app has confirmed, empty rules.

  One helper in `internal/edge` decides this. Every deferred delivery site
  calls it, and a guard test lists those sites:
  - each held leg, the first included;
  - right after a stream registers as held;
  - a far waiter after its wait;
  - the buffered far-fill leader.

  When the helper refuses, a held stream ends and a far request forwards
  to the home.

  Local waiters admitted in the same request are exempt. The test lists
  them with that reason.
- **Unconfirmed rows count as pending.** An armed edge doesn't treat an
  unconfirmed row as eligible for holding or far caching.
- **The hub never forwards a hold for an app with rules.** `classifyHold`
  strips the hold marker whenever the selected app's rules aren't confirmed
  empty. That covers fleet forward rows too.
- **Fleet boxes are recognised by role, not by store transport.** Any box
  that is on a fleet stays unarmed, whatever store it uses: door,
  directory or bucket. That includes a box with an invalid fleet identity.
- **One outstanding object read per app.** A read that timed out and is
  still running blocks the next read for that app until it exits.
- **The console's fleet refusal covers placement.** It checks the app's
  effective placement, so legacy route-only fleet instances count, and so
  does a fleet placement with no instances yet.
- **The console admits the app's identity in its gate.** Lifetime and link
  identity are captured in the read that admits the app, checked against
  the linked-door policy, and compared under the app lock.
- **The CLI encodes requests compactly.** It sends compact JSON with no
  HTML escaping. In direct-bucket mode it prints the approved usage text.

## Known limits (Paul, 2026-12-05, after Astra round 4: "ship with known limits")

A rules change applies to **new requests**. Every new request goes through
`edgeRulesAdmit` on the final upstream, and a box that sees an app's rules
change closes that app's own held streams. A delivery that was admitted
before the change can still finish in these cases (round 4 P1-1 to P1-4,
`CODEX-FINDINGS-edge-reserved-rules-R4.md`):

1. **A held leg after an alias or path-prefix move, or a tunnel change.**
   The leg reopens against the backend it was admitted to, not the one a
   fresh request would now select.
2. **A far-cache waiter or buffered leader.** The helper checks the app,
   but not the admitted far route. It doesn't confirm that the current
   asset block still covers the admitted primary, generation and path.
   So while a fill is pending:
   - if an alias moves between two instances of the same app, the waiter
     or leader can serve the old instance's entry;
   - if a newly published exact local route takes precedence while the
     old peer block is still fresh, the far path can serve even though
     routing no longer selects the far owner.
3. **The window inside a far response.** A warm far hit that passed its
   check can still write if a private-path rule is published between the
   check and the write: during protection, the cache lookup and the
   throttle. The same goes for a cold buffered leader whose cache
   reservation fails and writes directly.
4. **A hold forwarded by the hub to a fleet box.** A stream held on an
   unarmed fleet box can reopen legs after the hub publishes rules for the
   app. This is traffic that passes through the enforcing hub, so it goes
   beyond the v1 fleet exclusion above, which covers only direct fleet
   routes. New requests through the hub are still checked, and the marker
   is stripped for apps whose rules aren't confirmed empty. Only a hold
   admitted while the app's rules were confirmed empty can outlive a later
   change.

None of these lets a new request through. Each needs an in-flight
deferred delivery to overlap a rules or route change. For the first
consumer, an app that sets its rules once and doesn't run on fleets, they
don't affect the threat model. Closing them is on the follow-up list:
re-resolve held legs from the original request, carry the admitted far
identity through the wait, check again at the first write, and track or
refuse holds forwarded to unarmed boxes.
