# Scan on demand: design

**Status:** draft 4 (closes reviews 1, 2 and 3).
**Builds on:** `2026-09-01-object-storage-virus-scanning-design.md` — the sweep,
the `Scanner` seam, verdict tags, enforcement. Landed and reviewed.

**It contradicts that spec in one place, deliberately.** Prior spec §4.1
records: *"No TCP option in v1: an unauthenticated scanning service reachable
over a network is a worse problem than the one being solved. **(decision)**"*.
§9 reverses it, and argues the reversal rather than assuming it.

---

## 1. What is being asked

The shipped scanner answers "is this bucket clean?" hourly. It does not answer
"is *this object* clean, now?" — the question an app has when someone has just
uploaded a file it is about to serve. The current docs tell app authors to
solve that themselves, which is the platform declining work it is better placed
to do.

**The delay is scheduling, not scanning.** `clamd` answers on a typical upload
in well under a second. So this is queueing and notification.

### 1.1 What can honestly be claimed

> Object `<key>` was scanned at `<T>` against `<engine>/<signature-db>` and
> found clean.

plus the sentence that makes the first one worth anything:

> `N` objects in this store carry no verdict.

On-demand scanning shortens T. It does not make scanning synchronous with
upload: **CARLOS never sees the PUT**.

---

## 2. Scope

In: `svcrole.Service`; `carlos system antivirus`; a priority scan door and a
long-polling status door; a queue; an opt-in signed webhook; metering, recorded
and unpriced; clamd over TCP on a services box.

Out (§12): synchronous scan on PUT, GuardDuty, Gotenberg as a capability,
pricing.

---

## 3. The service role

### 3.1 Why not `Instance`

`svcrole.go:34-36` calls `Instance` *"the LEGACY app-token authority, defined by
observation of today's call sites rather than by its name."* A role defined by
what happens to call it is not one to hang a new API class on, and a token
minted to read logs must not silently gain the ability to spend deployment CPU.

Enforced, not merely intended:
`TestInstanceRoleMatchesTodaysAppTokenReach` (`svcroutes_test.go:262-291`) pins
`Instance` to exactly nine doors and fails with "widening the legacy role".

### 3.2 `svcrole.Service`

**An app, at runtime, asking a platform service to do work on its behalf** —
work the platform performs on the app's own data that costs the deployment
resources. Scanning is the first; PDF rendering is next.

```go
Service Role = "service"
```

Also update `svcrole.go:41-44` ("the union of the three above") and the CLI's
hardcoded role list in `services.go:164` — "mintable with no further change" is
true of the API, not of the CLI's usage string.

**`Allow` unconditionally adds `Admin`** (`svcrole.go:109`), so an Admin
credential reaches the new doors by construction, and Admin *can* be
account-scoped. That is within one account, not a tenant-boundary hole, but
§11.5's property is scoped to role `Service` and must say so.

### 3.3 There is no migration

Draft 1 called this the document's biggest risk and proposed
`Allow(Service, Instance)`. Both were wrong.

| kind | minted by | roles | rotatable |
|---|---|---|---|
| person (`kind=""`) | `carlos auth login` | none — never meets the role gate (`authcli.go:425`) | n/a |
| legacy app token (`kind="app"`) | a person, `POST .../instance-token` | `Instance`, hardcoded (`svcprincipal.go:124`) | **no** (`svcprincipal.go:244-246`) |
| named service (`kind="service"`) | account **owner** (`apiservices.go:102-112,143`) | any role `svcrole.Parse`s (`apiservices.go:180`) | yes |

Adding `Service` to the catalogue makes it mintable: the mint door, the mint
form (`svcpage.go:176`) and `doorsFor` all read `svcrole.All()`.

Nothing migrates. A `kind='app'` token can never become `Service`, so an app
that wants on-demand scanning is issued a *new* credential:

```
carlos services create -account <a> -app <app> -role service
carlos secrets set -app <app> CARLOS_SCAN_TOKEN=<...>
```

the same delivery step it already performed for its instance token.
**`Allow(Service, Instance)` is deleted**: it cannot terminate (legacy tokens
do not rotate into anything) and it would fail the pinned test above — the
exact widening §3.1 argues against.

### 3.4 Scope must be per-app, enforced in one place

`NewServicePrincipal` permits `app == ""` (`svcprincipal.go:140-141`) and
`apiAccountAppBy` binds only when `p.App != ""` (`apicli.go:70`), so an
account-scoped credential reaches every app in its account.

There are **two** mint doors — the API (`apiservices.go:211`) and the browser
form (`svcpage.go:299`, which explicitly offers "an account-wide credential").
So the refusal goes in **`NewServicePrincipal`** (`svcprincipal.go:166-172`,
beside the existing role parse), not in a handler, or one door forgets it. It
needs a named sentinel — `ErrAccountScopedService` — because the API door
today matches only `ErrServiceNameTaken` (`apiservices.go:211-215`) and turns
anything else into a generic failure. Both doors then surface the same 400.

---

## 4. `carlos system antivirus`

### 4.1 Wiring versus policy

`CARLOS_STORE_SCANNER` conflates *there is a clamd at this address* with
*scanning is on*. Wiring belongs in the unit file; policy does not. Turning a
compliance control on should not mean editing a systemd unit and restarting the
control plane, and today the only way to know whether scanning is healthy is to
log into the box — which the no-infra-access rule forbids.

| what | where |
|---|---|
| `CARLOS_CLAMD_ADDR` — `host:port`, or a path when it begins `/` | env, boot |
| `CARLOS_CLAMD_MAX_BYTES` | env, boot |
| `CARLOS_SCAN_WEBHOOK_KEY` (+ `_PREVIOUS`, §6.3) | env, boot |
| enabled / disabled, engine, at, by | **record** |

There is no clamd timeout variable today (`clamd.Timeouts{}` defaults,
`clamav.go:71`); this spec does not add one.

### 4.2 What replaces the env var

**Every place that keys off `CARLOS_STORE_SCANNER` or a nil Scanner:**

1. `storeScannerFor` (`main.go:755-758`) builds the Scanner whenever
   `CARLOS_CLAMD_ADDR` (or the retained `CARLOS_CLAMD_SOCKET` alias) is set.
   Safe because `NewClamAVScanner` does not ping (`clamav.go:56-70`).
   `main.go:772`'s fatal when no store backend is configured stays.
2. `StartScanPass` (`scanpass.go:37-39`) loops whenever `Scanner != nil` and
   **reads `system/antivirus.json` at the top of each tick**. Disabled means the
   tick does nothing — not that there is no goroutine. That is what makes
   `enable` restartless. A per-tick GET of one small object is negligible
   against the enumeration the tick already does.
3. `scan grant` (`apiscan.go:251`) and `scan sweep` (`scanpass.go:198`) check
   the **record**, and 503 naming `carlos system antivirus enable`.
4. `RunSweep`'s refusal (`sweep.go:163`) checks the record.
5. `apiscan.go:71-81` — the `engine_error` branch — reports *disabled* as its
   own state, distinct from *unreachable*.
6. `apiscan.go:45`'s message names the command, not the variable.

**Still correctly branching on wiring, and unchanged:** `appsettings.go:838-840`
and `walk.go:466` (Teardown must release an engine that exists regardless of
policy), `apiscan.go:351` (revoke's best-effort `EnsureDisabled`),
`apiscan.go:419` (enforce-on needs an engine to name a tag).

**Comments and message strings naming the variable, which are reworded rather
than rewired:** `objstore.go:86`, `scanner.go:89`, `server.go:522-523`, and
`main.go:772`'s message.

Two documents change with this: `docs/site/cli.md:474-488`, which lists the
variables, and **`docs/superpowers/plans/2026-09-01-carloku-scanning-rollout.md`**,
whose step 4 sets `CARLOS_STORE_SCANNER=clamav` and whose rollback is "unset it
and restart". Step 4 becomes `CARLOS_CLAMD_ADDR` plus `carlos system antivirus
enable`; the rollback becomes `carlos system antivirus disable`, which needs no
restart — the feature's own selling point.

**`enable` refuses with 503 when no Scanner is wired**, or the record can claim
enabled with nothing behind it.

### 4.2.1 Migration — an upgrade must not silently stop scanning

Today `CARLOS_STORE_SCANNER=clamav` is the only gate. After this change the
pass reads a record that **exists on no current deployment**, so every tick
would do nothing, and an operator who did not touch the unit file would get a
nil Scanner as well. That is precisely the failure `main.go:751-753,766-768`
refuses to allow: *"a typo that silently disabled scanning would leave an
operator believing a compliance control is on when nothing is running."*

**Draft 3 answered this with a boot `log.Fatal` on the retired variable. That
was worse than the problem.** Console env is unit-file managed, and a console
that fails to start is left *down*: the box's adopt pass repoints the symlink
on rollback but does not restart the unit. An operator who ships the build
before editing env gets a dead control plane and has to edit a unit file on the
box — the exact access §4.1 says this design should remove the need for. The
other order (edit env first) requires restarting the *old* binary, which then
sees no engine and stops scanning anyway. One order costs a scanning outage;
the other costs a console outage.

So the migration preserves behaviour instead of demanding attention:

- `CARLOS_STORE_SCANNER=clamav` is accepted as a **deprecated alias for
  wiring**, logged loudly on every boot. Any other value stays fatal, which is
  today's behaviour for an unknown engine.
- `CARLOS_CLAMD_SOCKET` is retained as an alias for `CARLOS_CLAMD_ADDR`;
  setting both to different values is fatal.
- **the record is seeded enabled, once, when the retired variable is set and
  `system/antivirus.json` is absent**, stamped `by: "migration from
  CARLOS_STORE_SCANNER"`. Draft 3 refused to seed on the grounds that
  auto-enabling a control that reads tenant bytes is the wrong default. That
  reasoning does not apply to a *migration*: the operator already enabled it,
  explicitly, and per-app grants still gate every byte. Refusing to seed does
  not withhold consent — it silently withdraws consent already given, which is
  the failure `main.go:751-753` exists to prevent.
- seeding is idempotent: it happens only when no record exists, so an operator
  who later runs `disable` is not overridden on the next restart.
- boot warns when a Scanner is wired and no record exists, and `system
  antivirus status` reports "engine wired, no record" as its own state.

### 4.3 The record

`system/antivirus.json`, deployment-scoped — sibling in spirit to
`infraview.InventoryKey` (`internal/infraview/infraview.go:25`), with the
helper beside `release.FeaturesKey` (`internal/release/features.go:53`):

```go
// package release
func SystemKey(name string) string { return "system/" + name + ".json" }

type AntivirusSettings struct {
    Schema  int       `json:"schema"`
    Enabled bool      `json:"enabled"`
    Engine  string    `json:"engine"`
    At      time.Time `json:"at"`
    By      string    `json:"by"`
}
```

CAS read/write, schema pinned, unknown schema refuses — the rules
`objstore.Record` and `ScanSidecar` follow, and for the same reason: this one
decides whether tenant bytes get read.

**A typed record per feature, not a generic map.** A map is `features.json` by
another name: uninterpreted and unpinnable. `system/pdf.json` later is a new
type and a new door, not a new magic string.

### 4.4 The doors

```
carlos system antivirus status|enable|disable
```

A deployment-wide door has **no `{account}` segment**, so `apiPrincipalAccount`
(`apicli.go:176-187`) cannot resolve it. Precedent exists: `GET /api/cli/apps`
(`authcli.go:471`) is already a no-`{account}` door. These need a person-only
resolver, registered `svcrole.Set{}` so no service principal reaches them, and
added to `closedDoors` (`svcroutes_test.go:83`) or
`TestEveryCLIDoorNamesItsRoles` (`svcroutes_test.go:140-172`) fails.

Authority is `storeOperator(addr)` — the `CARLOS_STORE_OPERATORS` list that
already governs `store grant` (`apistore.go:520`) and every scan operator verb.
Draft 1's "not `Admin` alone" confused a service role with person authority:
operators are addresses (`server.go:558-571`), a service actor is
`service:`/`app:` (`apicli.go:89-100`), and the two can never match.

`status` answers "is scanning healthy" without SSH: engine version, whether it
answers, signature age, queue depth.

### 4.5 Two layers

Deployment enable scans nothing by itself. Per-app `store scan request`
(member) and `store scan grant` (operator) are unchanged.

**Per-app `store scan status` must surface the deployment state**, or a record
saying `enabled: clamav` reads as healthy while nothing runs — a new way for
the status output to lie. Note `apiscan_test.go:254` asserts `engine ==
"clamav"` on a fixture with a Scanner and no record; that fixture must write an
enabled record.

---

## 5. The pull path

### 5.1 Request

```
POST /api/cli/apps/{account}/{app}/store/scan/object
{"key": "uploads/x.pdf", "callback_path": "/hooks/scan"}   // callback_path optional
→ 202 {"state":"pending"}
→ 409 {"state":"unavailable","reason":"not_requested"|"encrypted"|"not_enabled"}
→ 503 {"state":"unavailable","reason":"disabled"|"no_engine"}
→ 429 on rate limit
```

Role `Service`. It enqueues; it does not scan inline. Inline scanning would
hold a console goroutine for the duration and hand one tenant a trivial way to
occupy them all.

### 5.1.1 The consent chain applies here too

**This was the hole in draft 2.** The landed sweep refuses to read tenant bytes
without the member's attestation (`sweep.go:151-160`), skips stores attested
encrypted (`:147-149`), and `scan grant` refuses without a request
(`apiscan.go:268-285`) on the stated ground that *an operator must not be able
to start that on their own*. Draft 2's enqueue checked only the deployment
switch — so an app's own credential could make the console fetch and scan
objects in a store that was never requested, never granted, or attested
client-encrypted. A new door straight through the property the whole feature
exists to protect.

Both the enqueue **and the drain** refuse unless all of:

- `rec != nil && rec.Provisioned != nil` → else `not_granted`, the state
  `apiscan.go:263-266` already names
- the app is not in the trash — `release.ReadAppTombstone`, which the sweep
  checks at `sweep.go:135-141` → else the drain deletes the items
- `rec.Scanning != nil && rec.Scanning.Requested != nil` → else `not_requested`
- `!rec.Scanning.Requested.Encrypted` → else `encrypted`
- `rec.Scanning.Enabled != nil` → else `not_enabled`
- the deployment record is enabled → else `disabled`

Draft 3 omitted the first two. The trash one matters specifically for the
drain: `HasAppIn` filters `deleted_at = 0` (`store.go:1208`) so a trashed app
404s at the door, but items enqueued *before* `TrashApp` sit under the prefix
for the 30-day cooloff with `store.json` intact and `Enabled` non-nil. Without
the tombstone check the drain would read bytes from a store the sweep
deliberately will not touch.

The drain re-checks all of it because the record can change between enqueue and
drain, and the drain is where bytes are actually read. It also applies
`RunSweep`'s engine-drift refusal (`sweep.go:175-178`).

**On a read error — not an absence — the drain keeps the items and the index
entry, logs, and retries next tick.** `objstore.Get` returns `(nil, "", nil)`
for absent and an error for failure; §7.5's "delete when `store.json` is gone"
must never be implemented as "delete on any error", or a transient bucket
failure discards a tenant's queue.

### 5.2 Read

```
GET .../store/scan/object?key=uploads/x.pdf&wait=15s
→ {"state":"clean","at":"...","engine":"clamav","signature":"..."}
→ {"state":"infected","signature":"Eicar-Test"}
→ {"state":"skipped","reason":"too_large"}
→ {"state":"pending"}
→ {"state":"gone"}                       // object does not exist
→ {"state":"unavailable","reason":"..."} // as §5.1
```

**The console does the version comparison, and the token never leaves it.** The
tag records `etag@RFC3339` (`sweep.go:49-51`). An app must not reconstruct
that: it is an internal format, and an app comparing it wrongly gets the
laundering bug *as a correctness bug* — upload v2 over a key whose v1 was
tagged clean, read the stale tag, serve the payload.

Draft 2 said "the seam widens" for `HeadObject`. That understates it:
`scanS3API` (`clamav.go:25-29`) is the **scanner's private** seam, and the door
reaches the scanner only through `Scanner` (`scanner.go`), which cannot ask
about one key. So `Scanner` gains:

```go
// Status answers what is known about the CURRENT version of one object, and
// returns the object as a listing page would have described it so a caller
// can go on to Scan it without a HeadObject of its own.
//
// Verdict is the recorded one when a tag matches the current version,
// VerdictUnknown when the tag is absent or stale. ErrObjectGone when the
// object is not there.
Status(ctx context.Context, bucket, key string) (Verdict, ScanObject, error)
```

**The `ScanObject` return is not decoration.** Draft 3 had `Status` return a
verdict alone, and §7.4 has the drain call `Status` before `Scan` — but `Scan`
takes `(bucket, key, version, size)` (`scanner.go:42`) and the drain has no
listing page. Without the object it would need its own `HeadObject`, which is
exactly what keeping the version token inside the scanner forbids. Draft 2 had
the same hole under a different name.

`memscanner.go` and `scanner_contract_test.go` follow. `MemScanner` has no
object model, so it gains a seeding call — `PutObject(bucket, key, etag string,
modified time.Time, size int64)` — and the contract test asserts an absent
object gives `ErrObjectGone`.

**`wait` long-polls**, capped at 30s, woken by **in-process notification from
the drain** — a polling waiter costs one tag read per second per waiter. Cap
concurrent waiters **globally** as well as per app.

**`skipped`, `gone` and `unavailable` are not `clean`.** Distinct states with
reasons, because an app treating them as success reproduces the dishonesty the
two-number rule exists to prevent.

### 5.2.1 When a verdict is reached but cannot be recorded

`clamavScanner.tag` returns success **without writing** in two landed cases:
an object already carrying eight foreign tags (`clamav.go:306-308`, the ten-tag
cap) and a pre-write tag read that is denied or gone (`clamav.go:289-291`).
Both were deliberate — they stop one object stalling a whole sweep — and the
sweep tolerates them because it re-lists every 24h.

**A queue item does not.** The drain would get a real verdict from `Scan`, send
`clean` in the callback, delete the item — and `Status` would keep answering
`pending` forever, because the tag is not there. The app's declared source of
truth (§5.3) would never arrive, and the two answers it did get would disagree.

So `Scan` reports whether the verdict was persisted, and when it was not:

- the drain **keeps the queue item**, writing the verdict into it and marking
  it terminal rather than deleting it
- the status door falls back to a terminal queue item when no tag is present,
  and answers `{"state":"clean","recorded":false}` — the verdict, plus the fact
  that nothing durable holds it
- the item is collected by TTL like any other

Retrying does not help in either case, so the item is terminal rather than
pending. `recorded:false` is the honest answer: this object was scanned, and
the next sweep will scan it again because nothing on it says so.

### 5.3 Pull is the source of truth

The tag on the object is the record; the status door reads it. Webhooks
accelerate that and never replace it (§6.4).

---

## 6. The push path

### 6.1 Why

Long-poll covers the app being inside a request. **Presigned direct-to-S3
uploads break that**: the browser PUTs straight to the bucket and the app is
never in a request. Common enough that designing without it is a mistake.

### 6.2 Where a callback may go

Draft 1 claimed taking a path rather than a URL meant the vulnerability "does
not exist". **Overstated.** The host is still tenant-influenced: the outbound
fetcher picks the first ready non-static route (`instances.go:88-97`), which can
be a tenant's custom domain whose DNS they control. And Go follows redirects by
default — a tenant server answering `302 → http://10.x/` turns a signed POST
into a GET at an internal address. The codebase already knows this
(`sesevents.go:143-158`).

So, all of:

- POST only to the **platform-assigned host**, `<app>.<sqid>.<AppsDomain>`
  (`apiinstances.go:566,1250`) — never a custom domain. **An app that has only
  its own domain gets no callbacks**; it uses long-poll. Said plainly in the
  docs.
- **https only**
- `CheckRedirect` **refuses every redirect**
- bounded timeout, `LimitReader` on the response

**Path validation as a rule.** Refuse: absolute URLs; protocol-relative
`//evil/x` and `/\evil/x`; anything not beginning with exactly one `/`; raw or
percent-encoded CR/LF; fragments; `..` segments; over 1KB. Then:

```go
u, err := url.Parse(p)   // must yield Scheme=="" Host=="" User==nil Opaque==""
target := url.URL{Scheme: "https", Host: appHost, Path: u.Path, RawQuery: u.RawQuery}
```

Built structurally — **never string concatenation**.

### 6.3 Signing

An unsigned callback is a hole wearing a convenience's clothes: anyone who
learns the path POSTs `{"verdict":"clean"}` and the app serves a payload
believing the platform cleared it.

**What can and cannot be reused from store credentials.** Draft 2 said the key
"cannot be delivered the same way". That was wrong about delivery and right
about retention. Delivery is exactly the store path — `appconfig.Seal` against
`CARLOS_SECRETS_PUBKEY` then one `appconfig.Apply`, which bumps the serial and
reconverges the fleet (`walk.go:602-640`). What cannot be reused is *keeping
nothing*: the console must be able to sign later, and a sealed value it cannot
open is no use to it.

- one boot master, `CARLOS_SCAN_WEBHOOK_KEY`
- **per-app key derived at sign time**: `HMAC(master, sqid + "/" + app)`.
  Nothing extra is stored and per-app isolation falls out — without it a single
  deployment secret lets app A forge callbacks to app B. The delimiter is
  injection-safe: a sqid is `^[a-z]{3,16}$` (`qualified.go:56`) and an app is
  `^[a-z][a-z0-9-]{0,31}$` (`release.go:242`), so neither can contain `/`.
- **written by `store scan grant`**, gated by `storeSealKey`
  (`apistore.go:425`) — one config write on an operator verb, never per enqueue
- header `Carlos-Signature: t=<unix>,v1=<keyid>:<hex>[,v1=<keyid>:<hex>]` over
  `t + "." + body`. Each signature carries its own key id; draft 3's single
  `k=` could not label two of them, and an app does not need the id anyway — it
  holds one derived key and tries it against each `v1`.
- **rotation carries two masters.** `CARLOS_SCAN_WEBHOOK_KEY_PREVIOUS` is
  accepted; the console signs under **each** master and the app accepts if
  either verifies. Without that window every app is broken between the
  console's rotation and its own re-seal.

**What rotation actually does, stated because it is not free.**
`appconfig.Apply` bumps the generation, and the box's Sync **restarts the app
unit** on a bundle change (`sync.go:33,42,331`). So:

- `rotate-webhook-key` restarts every scanning-enabled app on the deployment.
  It paces the re-seal rather than doing them at once, and says so before it
  starts.
- `store scan grant` restarts the tenant's app as a side effect, because that
  is where the key is written. The docs sentence for `grant` says so.
- **"done" means sealed, not converged.** The console cannot see when a host
  has picked up the new bundle — `server.go:566-569` makes exactly this point
  for store rotation. So dropping `_PREVIOUS` is a separate operator step after
  convergence, not something `rotate-webhook-key` does. Dropping it early
  degrades to one lost callback per stale host, which is survivable because
  pull is the source of truth — but it should be a choice, not a surprise.
- `rotate-webhook-key` is idempotent and re-runnable after a partial failure,
  and is also the backfill for apps granted before this ships.
- constant-time compare; skew window 5 minutes
- the body carries account, app, key, the **bare ETag** *and* the opaque
  version. Draft 2 carried only the version, contradicting §5.2's rule that
  apps must not interpret it — the app has the ETag from its own PUT response
  and can match on that.

Considered and rejected: Gotenberg's replay-my-headers trick. Neat, avoids a
signing scheme, but gives no body integrity, no replay protection, and puts a
tenant secret in request logs.

### 6.4 Delivery is best effort

Retries with exponential backoff, a small bounded count, then stop. **No
dead-letter queue**: the verdict is durably on the object and the status door
always answers, so a dropped callback costs one poll rather than stranding a
file. That is the dividend of building pull first.

Callbacks are at-least-once; apps must be idempotent.

---

## 7. The queue

### 7.1 Location and index

Items live in the app prefix:

```
apps/<acct>/<app>/scan-queue/<ulid>.json
```

One object per item, not one queue object: distinct keys never collide, so an
enqueue needs no coordination. ULIDs sort by time, so a listing is the queue in
order.

A top-level `scan-queue/<acct>/<app>/` was rejected: `PurgeApp` lists only the
app prefix (`trash.go:229-238`) and the name-claim gate (`server.go:2875+`)
never looks outside it, so items would survive app deletion invisibly.

But S3 cannot list `*/scan-queue/*`, so finding non-empty queues would be the
full `ListDirs("apps/")` walk. Hence an index — and draft 2 left its removal
rule unstated, which is a stranding race:

> drain lists (empty) → enqueue writes the item → enqueue marks the app →
> drain removes the mark. The item is now in S3 with nothing pointing at it.

**The rule, stated:**

```go
type queueIndex struct {
    mu  sync.Mutex
    gen map[string]uint64 // "acct/app" → generation
}
```

- enqueue: **write the object first**, then `gen[key]++` under the mutex, and
  only then answer 202 — a 202 sent between the two invites a client to stop
  retrying an item nothing points at
- drain: read `observed := gen[key]`, list and drain, then remove the entry
  **only if `gen[key] == observed` AND the pass fully drained the app** —
  listing not truncated, every listed item resolved, no errors
- a crash between the object write and the increment strands that item until
  the next console start
- **boot rebuilds the index with one full enumeration**, and in the same pass
  deletes items past their TTL — the only thing that collects a stranded item,
  so it is not optional

**The "fully drained" half is what draft 3 got wrong.** §7.3 caps work per app
per tick, so on a flooded app the drain deliberately leaves items behind; with
generation-equality as the only condition it would then delete the entry
pointing at them. The same happens when the drain aborts mid-app on an engine
error — the `RunSweep` posture at `sweep.go:222-240` that the drain inherits —
or when `Status` errors on one item. Those items would sit until the next boot,
and the callback and long-poll wake would be lost for every capped item, on
precisely the app the cap exists for.

### 7.2 The drain is its own goroutine

Draft 1 put a queue phase inside the existing pass. That cannot deliver seconds
of latency: `scanPass` sweeps apps sequentially, each for a full budget
(`scanpass.go:86-103`), and the prior spec accepts ticks running back to back.
A queue phase behind that starves for up to N × 60s.

Its own goroutine, its own ticker (30s). It never touches the sidecar; the only
state shared with the sweep is object tags, idempotent per version.

### 7.3 Fairness

Round-robin across apps with a per-tick cap per app, not FIFO across the
deployment. FIFO lets one tenant's ten thousand objects delay every other
tenant's single urgent upload.

### 7.4 Amplification

A rate limit alone does not close this: at `svcWriteBurst` (120/min,
`authcli.go:140`) one app can enqueue ~172k items a day, each up to the size
ceiling.

- the drain calls `Status` **before** `Scan`, as `RunSweep` calls `Verdict`
  first (`sweep.go:215`), so a key already judged at its current version costs
  a tag read and nothing else
- items **deduplicated by key per tick**
- per-app token bucket — the existing `svcWrite` limiter, keyed on principal
  name (`svcprincipal.go:375-380`), not a new one. Exceeding it is a 429, never
  a silent drop: an app being throttled needs to know, because its upload flow
  depends on the answer

### 7.5 Deletion and the purge race

The drain deletes an item when it has been scanned, when its TTL has passed,
when `store.json` is gone, when **the app is in the trash** (§5.1.1), and when
the record no longer permits scanning (`Scanning.Enabled == nil`, or the
attestation is encrypted) — otherwise those items sit until TTL doing nothing.
An item whose verdict could not be recorded is kept, terminal, per §5.2.1.

Deletion is driven by **absence**, never by error. See §5.1.1.

"Inherits the purge machinery" inherits the hazard too: `sweep.go:346-355` —
any object written under a purged prefix makes the app name permanently
unclaimable, and an enqueue racing `PurgeApp` leaves one behind. The orphan
persists for **up to one drain tick**, during which `claimApp` refuses the
name. This spec accepts that, the way `writeSidecar` accepts its
one-round-trip race; §13's test asserts "not longer than one tick", not "never".

---

## 8. Metering

`usage.go:26-38` carries `MeterBackhaulGB` recorded and explicitly unpriced.
Scanning follows that idiom — but not into an existing object. `EdgeDay` is
per-box (`edge.go:41-46`) and `StorageDay` is written once daily by a sweep
rather than incremented (`storage.go:13-18`); neither takes increments from a
door.

- a new `usage/scan/<date>.json`, CAS-merged the way `UpsertEdgeDay` does
  (`edge.go:85-116`)
- **folded once per drain tick, not per object** — each fold is a GET plus a
  conditional PUT of a deployment-wide object
- new meter names in `usage.go`, **frozen once merged** (`usage.go:4-5`)
- counts objects and bytes scanned **on demand**, per account per day
- unpriced

Sweep-driven scanning is **not** attributed to a tenant: the operator asked for
it, not them.

---

## 9. Where clamd lives

### 9.1 Draft 1's argument was wrong

It said the console "shovels every tenant object through its own memory". It
does not: `clamd.go:76-79,173-187` streams 64KB chunks and never buffers. The
`MemoryMax` in the rollout plan is on **clamd's** cgroup, protecting the
console from clamd's ~1.5GB signature RSS — not mitigation for a
byte-shovelling smell, because there is not one.

### 9.2 The argument that holds

Moving clamd to a services box **relocates the resident cost** — ~1.5GB of
signatures and the scanning CPU leave a control-plane box, permanently, for a
feature idle by default. That is the whole benefit. It **costs doubled network
traffic**, since the console still fetches from S3 and streams onward (§9.4),
and it **does not remove tenant bytes from the console**; they still transit
it.

A resource-placement decision, worth doing, worth stating at that size.

### 9.3 Reversing the prior decision

Prior spec §4.1: *"No TCP option in v1: an unauthenticated scanning service
reachable over a network is a worse problem than the one being solved."*

That objection is right and is not answered by wanting a services box. It is
answered by the network:

- **clamd has no authentication whatsoever**
- private interface only (Tailscale or equivalent), **never** a public port,
  and the services box firewalls the port to the console's address
- a hard constraint on the infra ask, not a recommendation

`internal/clamd` has one `"unix"` literal (`clamd.go:130`); framing, deadlines
and parsing are transport-independent. `New` gains a network parameter, and
`CARLOS_CLAMD_ADDR` beginning with `/` means unix.

### 9.4 The console keeps fetching

Rather than giving the services box S3 read and tag permissions. Bytes move
twice; tenant-data credentials stay on one box. Revisit with numbers.

---

## 10. Surface

```
carlos system antivirus status|enable|disable|rotate-webhook-key
carlos store scan request|status                  member, per app (shipped)
carlos store scan grant|revoke|sweep|enforce      operator, per app (shipped)
```

App-facing HTTP, role `Service`:

```
POST .../store/scan/object              request a scan
GET  .../store/scan/object?key=&wait=   read the verdict
```

`store scan status` gains queue depth and the deployment state (§4.5);
`system antivirus status` gains queue depth deployment-wide.

---

## 11. Security properties

Each is a test.

1. No callback reaches a host the app was not assigned — absolute URLs,
   `//host`, `/\host`, `@`-authority, traversal, CRLF, and encoded variants.
2. No redirect is followed.
3. A tampered body fails; app A's signature does not verify for app B; a stale
   timestamp is refused; both masters verify during rotation.
4. The app policy still has no `s3:PutObjectTagging` (`aws.go:152-165`).
5. A role-`Service` credential cannot be minted account-scoped (§3.4) and
   cannot act on another app. (Admin reaches these doors by construction,
   §3.2 — this property is about `Service`.)
6. A `Service` credential cannot reach `system antivirus`, `scan grant`,
   `revoke`, `sweep` or `enforce`.
7. Version comparison is inside the scanner; no door or app sees the token.
8. Enqueue and drain both enforce the consent chain (§5.1.1).
9. Rate limits precede enqueue; a re-request of a judged key costs a tag read.
10. A verdict that could not be persisted is reported as `recorded:false`,
    never as `pending` and never as a silent success (§5.2.1).

---

## 12. Out of scope

Synchronous scan on PUT (CARLOS does not see the PUT); Gotenberg as a
capability (the role is designed to be reused, the rendering service is its own
brainstorm); GuardDuty (gated on the tagging measurement); pricing.

---

## 13. Testing

- callback host and path validation as a table of hostile inputs; redirects
  refused
- signature: tamper, cross-app, replay, skew, two-master rotation
- `pending` for a stale tag, never the stale verdict; `gone` for a missing key
- **the consent chain**: enqueue and drain both refuse `not_requested`,
  `encrypted`, `not_enabled`, `disabled`, and engine drift
- one app flooding the queue does not delay another's item beyond one tick
- a dropped callback leaves the verdict readable through the status door
- `system antivirus disable` stops scanning without a restart and without
  touching per-app records — and per-app `scan status` then reports the
  deployment state rather than claiming health
- `request`, `revoke`, `enforce off` still work while disabled
- boot fatals when `CARLOS_STORE_SCANNER` is set (§4.2.1)
- unknown `system/antivirus.json` schema refuses
- metering counts on-demand scans and not sweep scans
- **the index**: no item strands while the process stays up (enqueue racing a
  drain's removal); **an app flooded past the per-tick cap is fully drained
  across successive ticks** — the test that would have caught review 3's
  blocker; an item written before a crash is drained after restart; TTL'd items
  are collected by the boot rebuild
- an enqueue racing `PurgeApp` leaves no orphan for longer than one drain tick
- a verdict reached but not persisted answers `recorded:false`, not `pending`
  (§5.2.1), for both the ten-tag and denied-tag-read cases
- boot warns when a Scanner is wired with no record; `enable` 503s when no
  Scanner is wired
- boot seeds the record once from the retired variable, and does **not**
  override an existing record (§4.2.1)
- the drain keeps items and the index entry on a record **read error**, and
  deletes only on absence

---

## 14. Risks

- **The index is soft state, and losing an entry loses the callback.** The
  fallback is the ordinary sweep, which re-sweeps a completed bucket only every
  `ScanInterval` — **24h by default** (`scanpass.go:31,171`), not hourly. The
  object gets a verdict eventually and a polling app sees it; the webhook is
  simply not sent, and the queue item is collected at the next boot. Test by
  killing the console mid-queue.
- **Boot rebuild cost.** One full enumeration at start on a deployment with
  many apps. Measure it.
- **Long-poll occupancy.** Bounded wait, global and per-app waiter caps.
