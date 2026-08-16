# Route-scoped config delivery — design

2026-08-16. Closes #195, #196, #64.

Three issues filed from titogo, all from one runbook: deliver one sealed
credential to one service without hand-writing a file on the box. The
procedure is `carlos secrets set -environment relay`, then `carlos route
-host connect.go.tito.io -environment relay`, then `carlos env
exec-delivery -app titogo file`. Each of the three steps has a defect, and
they compose into an hour lost to a symptom that reads as a bad credential.

| # | Defect | Fix |
|---|--------|-----|
| #195 | `exec_delivery` is app-level, so opting one route in opts the whole fleet in | Read the flag from the route's bound environment bundle, inheriting the app default |
| #196 | Binding a route to an environment doesn't re-materialize its config for up to an hour | Fingerprint the in-scope route set in the agent's fast loop |
| #64 | A route's environment binding cannot be read back off-box | `carlos routes`, over a new account-scoped CLI API endpoint |

The three share a branch and nothing else: no file is touched by more than
one of them.

## 1. Environment-scoped `exec_delivery` (#195)

### 1.1 What the flag does today

`SyncExec` (`internal/appconfig/syncexec.go`) materializes a route's merged
config into `<dataDir>/<host>.config.env`. Two route shapes reach it:

- **socket-exec** (`execSyncable`): the activator spawns the process, so
  carlos owns it. In scope unconditionally, and bounced when the rendered
  file changes.
- **TCP-addr exec** (`execAddrCandidate`, issue #18): carlos proxies to
  `127.0.0.1:<port>` but neither spawns nor owns the process — titogo's
  router fleet. In scope only if the app opted in, and **never** bounced;
  the file carries `execAddrConfigHeader` saying so, and the app's own
  supervisor owns noticing it.

`Manifest.ExecDelivery` (`"exec_delivery": "file"`) is that opt-in. It is
read from the app's default bundle, `apps/<acct>/<app>/config.json`, alone.

The flag decides **whether a file is written for a route**. It has never
had anything to do with the file's *contents*: those come from
`LoadMerged`, the default bundle overlaid by whatever environment the route
is bound to, and that half has been per-route since it shipped.

### 1.2 The defect

Because the flag is read from one app-level object, it answers "does this
**app** get files" — one answer for every TCP-addr exec route of the app on
the box. titogo needed sealed Apple Wallet material delivered to
`connect.go.tito.io` alone; turning the flag on wrote a file for every
router route too. Harmless in practice (nothing reads them) but it is a
fleet-wide switch thrown to deliver one service's credential, and it has to
be explained every time someone reads the runbook.

### 1.3 The ruling this reverses

`appconfig.go:35-50` records the issue #18 design comment (2026-08-03):

> APP-LEVEL ONLY [...] a named environment's manifest is never a valid
> place for this field [...] The reader is the app's own supervisor, one
> program per app, not per-route or per-environment: per-route or
> per-environment opt-in would let half a fleet read config the other half
> silently ignores, the "config-that-lies" failure mode.

The premise — one supervisor program per app — is false in the deployment
that motivated the feature. The `titogo` app supervises the relay and the
router fleet through different units. Splitting delivery along the
environment binding is therefore not "half a fleet ignoring config": it is
the same axis the operator already chose when they bound the route, and the
same axis the secrets themselves are scoped on.

**Ruled 2026-08-16 (Paul):** environment scope is allowed; **route** scope
is still refused. A per-route flag would need a registry column and — per
the 2026-08-10 rule that a `Provisioned` route's Channel and Environment
belong to its instance record — a record field and reconcile convergence
too, three doors onto one bit. The environment bundle is one door onto a
scope that already exists.

### 1.4 Resolution

`checkOptedIn` is keyed on `(account, app, environment)` instead of
`(account, app)`. For a route bound to environment `e`:

| Bundle state | Verdict |
|--------------|---------|
| route bound to no environment | app default bundle's value (today's behaviour, unchanged) |
| `e.json` carries `exec_delivery` | that value decides |
| `e.json` is silent on it | **inherit** the app default |
| `e.json` absent, or unreadable | inherit / unresolved, as §1.6 |

Inheritance is what keeps this additive: every deployment carrying an
app-level `file` today delivers to exactly the same routes after the
upgrade. An operator narrows by turning the app-level flag off and setting
`file` on the one bundle.

`LoadMerged` is **not** changed: the merged manifest stays vars-only and
never carries `ExecDelivery` forward. The opt-in is resolved by
`checkOptedIn` reading the two bundles' fields directly, not by merging
them. Two reasons: the merged manifest is what gets *rendered into a file*,
and a delivery flag has no business appearing there; and `LoadMerged` is
shared with the unit path (`sync.go`), which has no opt-in concept at all.

### 1.5 CLI

```
carlos env exec-delivery -app <a> file|off                    (unchanged)
carlos env exec-delivery -app <a> -environment <e> file|inherit   (new)
```

At environment scope the spellings are `file` and `inherit`, and `off` is
**refused there by name**, with a message pointing at the app-level form.
In a bundle, clearing the field means "inherit"; a verb that spelled that
`off` would read as "stop delivering" while doing the opposite.

An explicit per-environment override-to-off has no caller today and is not
built. Leaving it out keeps the value space free for a `"none"` sentinel
later, which an older binary already handles correctly: its unknown-value
branch logs once and falls back to not-opted-in, which is what `none` would
mean.

`carlos env list -app <a> -environment <e>` prints the bundle's own
`exec-delivery:` line when the field is set, and says nothing when it is
not (inherit is the absence of a statement, and printing the inherited
value would make the bundle look like it holds one). `printEnvList`
already receives the field for a named bundle and suppresses it; the
suppression is what goes.

### 1.5.1 Console door

`carlos env exec-delivery` has an API mode, so the console's config door
moves with it (`internal/console/apiconfig.go`):

- **GET** currently emits `exec_delivery` only when `envName == ""`. It
  emits the named bundle's own field too, still omitting it when unset.
- **POST** currently refuses `exec_delivery` outright for a named bundle
  ("exec_delivery is app-level only"). It accepts `"file"` and a new
  `"inherit"` at environment scope, and refuses `"off"` there by name —
  the same refusal the CLI gives, worded once on the server so the
  operator reads the server's sentence rather than a paraphrase. The
  **mirror refusal** is enforced too: `"inherit"` with no environment is a
  400, because the default bundle has nothing above it to inherit from and
  silently treating the word as `"off"` would be the same class of quiet
  lie in the other direction.

The audit row records the caller's **own word** (`file` / `off` /
`inherit`) and the bundle it applied to. Both clearing words store `""`,
so a row rebuilt from the stored value would lose which scope was acted
on.

The two-CAS-writes shape of an apply-plus-exec_delivery request is
unchanged; the second write becomes `SetExecDeliveryAt` against the
bundle's own key.

### 1.6 Failure modes

Unchanged in kind from today, extended to the second bundle:

- **Env bundle fetch error** → `known: false`, the "unresolved, leaving
  this app's TCP-addr route file(s) as-is" branch. Not a determination; the
  file is untouched and the next pass retries.
- **Env bundle absent while a route is bound to it** → inherit the app
  default for the opt-in question. The route's *resolution* errors anyway
  (`LoadMerged` refuses a bound-but-absent bundle) and its file is left
  as-is, so the opt-in verdict never reaches a write in this case.
- **Unrecognized value in an env bundle** → same additive discipline as the
  default bundle: log once per `(acct, app, env)` per pass, treat as not
  opted in.

The once-per-pass logging discipline moves from per-`(acct, app)` to
per-`(acct, app, env)`, so a box with many routes on one app still logs
once per distinct bundle it consulted, never once per route.

### 1.7 Migration cost, stated

Turning the app-level flag off does **not** delete the router routes'
`*.config.env` files. That is the standing ruling at `syncexec.go:343-387`:
an un-opted route's file is frozen, warned about once per pass, and never
removed, because deleting it would silently change what the app's own
supervisor layers in at a moment carlos cannot announce. titogo's migration
therefore ends with a hand deletion of the router files once their
supervisor has stopped reading them, and a per-pass log line until then.
Existing behaviour; it lands on them because of this change, so the issue
and the runbook say so.

### 1.8 Fast loop

`ExecConfigApps` is unaffected: it is the route-*shape* half only and
deliberately does not consult the opt-in (consulting it would cost a bucket
read per app per tick, which is what the fast loop exists to avoid). The
generation object is per-app and already covers every bundle
(`applyEnvironment` touches it), so an environment bundle write already
signals correctly.

## 2. The fast loop watches the registry (#196)

### 2.1 The defect

`genPollPass` (`internal/host/agent.go:625`) decides "did anything change"
from bucket generation etags alone. A route's `environment` lives in the
box's own registry, so a binding change moves no etag and the fast loop
cannot see it. Delivery waits for `configSyncLoop`'s hourly floor.

Reproduced on `carlos-tito-ie` 2026-08-15: route bound at 06:11, file still
holding the default bundle at 06:18. The nudge that fixed it was re-writing
three identical secret values — which bumped `config-gen.json` and gave the
fast loop the etag movement it was waiting for.

The natural order of the documented flow is exactly the order that fails:
seal the values, then bind the route. Everything then *looks* right — the
bundle exists, the binding is right, `carlos secrets list` shows the keys —
and the process reads a file with none of them. The only symptom is the
app's own startup line saying the credential is missing, which reads as a
bad credential rather than an undelivered one.

### 2.2 Why not bump the generation from `carlos route`

The issue proposes it, and it is the wrong door. Since 2026-08-10 a
`Provisioned` route's Environment belongs to its **instance record**, and
the reconciler converges it from `apps/<sqid>/<app>/instances/<host>.json`
on every pass — `carlos route -environment` refuses such a row outright.
So the sanctioned way to change a route's environment does not go through
`carlos route` at all, and a fix there would miss it. It would also need
bucket write credentials in a box-local verb that has never had them.

The agent-side fix covers both doors, needs no new credential, and catches
any third door added later.

### 2.3 Fix

New in `internal/appconfig`, beside `ExecConfigApps` and `UnitConfigApps`
so the eligibility predicates cannot drift from the sweeps that use them:

```go
// ConfigRouteFingerprints returns one digest per delivery half over the
// registry-side facts that decide what config a route gets.
func ConfigRouteFingerprints(routes []registry.Route) (exec, unit string)
```

For each route passing that half's predicate (`execSyncable ||
execAddrCandidate` for exec; `syncable && Backing == BackingUnit` for
unit), contribute `host|account|app|environment`; sort; hash.

Set membership carries scope changes for free: a route entering or leaving
scope moves the digest exactly as a rebinding does, so a route that becomes
`ready`, gains a `Unit`, or is deleted also gets a prompt pass.

`genPollPass` keeps the two previous digests alongside its etag cache and
ORs a movement into that half's `changed` flag. First sight records
silently, matching the existing boot rule — a box coming up must not bounce
every instance it has because it has never seen the digest before;
`configSyncLoop`'s ~1min first pass owns boot convergence.

The opt-in is deliberately **not** in the fingerprint, for the reason
`ExecConfigApps` gives: it costs a bucket read per app per tick. An
`exec_delivery` change is a bundle write, which bumps the generation object
already.

Result: convergence goes from ≤1 hour to ~3s, through both doors. A
spurious digest movement costs one pass that writes nothing — `SyncExec`
and `Sync` both compare rendered bytes and act only on a real change, so it
can never cost a restart.

### 2.4 A consequence, recorded during implementation

Set membership carrying scope changes means a route **leaving and
re-entering** the registry now moves the digest, so the tick that re-adds
it is no longer silent. Two existing tests asserted that silence
(`TestGenPollPassDropsVanishedApps`, `TestGenPollPassPrunesUnitAppsToo`),
and their assertion moved to the **settled tick after** the re-add.

The ruling those tests encode is unchanged and still pinned directly: a
vanished app's etag cache entry is dropped, so a re-add is a first sight
rather than a comparison against a remembered etag. What is no longer
separately observable from those tests is the etag half's *silence*, since
the shape movement covers it either way. Firing there is correct on its own
terms — a route entering or leaving scope changes what belongs on disk, a
file to write or one to reap — and the pass it triggers resolves each case
properly rather than acting on the digest.

`genPollPass`'s signature took a `*genCache` (etags plus the two digests
plus a `shapeSeen` bool) rather than growing a second parameter. The bool is
not redundant with an empty digest: a box with no config-carrying routes has
a real, stable digest of the empty set.

## 3. `carlos routes` (#64)

### 3.1 The defect

After binding a route to an environment there is no way to confirm it.
`carlos route` is a setter, `carlos apps` is console-side, and the console
API exposes channels but not routes — so verifying the scope of a
credential delivery means `sqlite3 /data/registry.db` on the box. That is
the one step in titogo's whole secrets procedure that still needs box
access, in a flow whose selling point is that a developer needs no AWS
anything. It is also why #196 took an hour to see.

### 3.2 API

```
GET /api/cli/apps/{account}/{app}/routes
```

Registered in the existing CLI-API family (`internal/console/authcli.go`)
so it inherits `apiAccountApp`'s membership proof and the family's
byte-identical 404 verbatim: an unknown account, someone else's account, an
unclaimed app, and an app token probing a foreign path are one answer.

Served from the console's own registry — the same open-and-list
`instanceHealth` already does — filtered to
`rt.App == app && release.RouteAccount(rt) == acct`. That is the tenant
boundary the reconciler itself uses, and the account fallback is
`release.RouteAccount`'s, the same resolution every other read of a route's
account performs.

Response rows carry: `host`, `kind`, `upstream` (socket, then the
multi-upstream set, then the legacy addr, then `tunnel:<name>`), `app`,
`channel`, `environment`, `status`, `health`, `hibernate`, `unit`,
`backing`, `provisioned`. Sorted by host, because registry order is not
stable across passes.

`health` is `healthWord`, computed the same way the Running tab and
`carlos instances list` compute it, so the three cannot disagree. To make
that structural rather than a promise, the metrics half of
`instanceHealth` is **extracted** as `healthByHost(ctx, routeFor)` and both
doors call it. The tenant scoping stays in each caller, beside the reason
that caller's rows are the caller's to see; `healthByHost` does no check of
its own and carries a comment saying it must never be handed an unfiltered
registry listing (`OwnerAppMetrics`' allowlist is exactly the hosts and
units it is given).

A console with no `Registry` configured cannot know any route's state; it
answers with an explicit "this console serves no registry" rather than an
empty list, which would read as "you have no routes".

### 3.3 CLI

```
carlos routes -app <a> [-account <sqid|name>] [-match <substr>] [-console <origin>]
```

API mode only, like the instance record verbs: a routes listing is a
console-authorized read, and the box-local operator equivalent already
exists (§3.4). Columns:

```
HOST  KIND  UPSTREAM  CHANNEL  ENVIRONMENT  STATUS  HEALTH
```

This works for hand-added routes with no instance record — which is exactly
`connect.go.tito.io`, so adding an ENVIRONMENT column to `carlos instances
list` (record-backed) would not have closed this issue.

### 3.4 Box side

The bare `carlos instances` listing (`cli.go:260`) is already #64's
"registry mode": host, app, kind, channel, status, version, hibernate,
backing, unit. It gains one column, `ENV`. A second box-local verb
answering the same question is not built.

### 3.5 Limitation, stated not papered over

The console reads *its own box's* registry, so in a multi-box fleet the
other boxes' routes do not appear. This is the same blind spot
`instanceHealth` has today. `internal/fleetapi` is the eventual fix and is
unmerged (#145). The API doc comment says so, and the CLI prints the
caveat as a line **on every call**, not only when the list is empty — a
short answer on a fleet is not a complete one, and the reader has no way to
tell from the rows themselves.

## 4. Testing

TDD throughout, against the suites that already own these paths.

- `internal/appconfig/syncexec_test.go` — the §1.4 resolution matrix as a
  table: unbound/bound × default on/off × bundle on/inherit/absent/unknown,
  asserting which hosts get a file. Plus: the file's *contents* are
  unchanged by the flag's scope, and a bundle fetch error leaves an
  existing file byte-identical.
- `internal/appconfig/environments_test.go` — `SetExecDelivery` at
  environment scope round-trips, refuses `off`, refuses an invalid value,
  and bumps the generation object.
- `appconfig_cli_test.go` / `e2e_test.go` — `-environment` + `off` is
  refused by name; `-environment` + `inherit` clears the field.
- `internal/console/apiconfig_test.go` — GET emits a named bundle's own
  `exec_delivery` and omits it when unset; POST accepts `file`/`inherit`
  at environment scope and refuses `off` there with the server's own
  sentence.
- A new fingerprint test beside `genPollPass`'s existing tests: a rebinding
  moves the right half's digest and not the other's; first sight is silent;
  a route leaving scope moves the digest; an unrelated column (Version)
  does not.
- `internal/console/apiinstances_test.go` gate patterns applied to the new
  endpoint: non-member gets the 404, an app token bound elsewhere gets the
  404, a member sees only their own app's rows, a foreign-stamped row on
  the same box never appears.
- `carlosTestEnv` + a scratch `cmd.Dir` for anything shelling out to the
  binary (CLAUDE.md's rule; the fallback is the operator's real login).

Gate before any commit lands: `go build ./...`, `go vet ./...`,
`go test ./... -count=1`, `gofmt -l` clean on touched files.

## 5. Deploy

Ordinary: PR, merge, ship the platform binary to both boxes, promote,
adopt, restart the consoles for the API half. The agent half (§2) takes
effect on the next agent restart; the `exec_delivery` half (§1) takes
effect on the next pass after that.

No wire-shape migration: `exec_delivery` in an environment bundle is
additive to schema 1, an older binary parsing such a bundle ignores the
field entirely (it reads the flag from the default bundle only), and a
newer binary reading an older deployment sees no environment-scoped field
and inherits — which is today's behaviour exactly.
