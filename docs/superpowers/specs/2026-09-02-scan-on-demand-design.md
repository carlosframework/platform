# Scan on demand: design

**Status:** draft 2 (closes review 1).
**Builds on:** `2026-09-01-object-storage-virus-scanning-design.md` — the sweep,
the `Scanner` seam, verdict tags, enforcement. Landed and reviewed.

**It contradicts that spec in one place, deliberately.** Prior spec §4.1
records: *"No TCP option in v1: an unauthenticated scanning service reachable
over a network is a worse problem than the one being solved. **(decision)**"*.
§9 here reverses it. The reversal is argued there rather than assumed.

---

## 1. What is being asked

The shipped scanner answers "is this bucket clean?" on an hourly cycle. It does
not answer "is *this object* clean, now?" — the question an app has when
someone has just uploaded a file it is about to serve. The current docs tell
app authors to solve that themselves, which is the platform declining work it
is better placed to do.

**The delay is scheduling, not scanning.** `clamd` answers on a typical upload
in well under a second. So this is queueing and notification.

### 1.1 What can honestly be claimed

> Object `<key>` was scanned at `<T>` against `<engine>/<signature-db>` and
> found clean.

plus the sentence that makes the first one worth anything, unchanged:

> `N` objects in this store carry no verdict.

On-demand scanning shortens T. It does not make scanning synchronous with
upload: **CARLOS never sees the PUT**, and nothing here changes that.

---

## 2. Scope

In: a new service role; `carlos system antivirus`; a priority scan door and a
long-polling status door; a queue that survives restarts and cannot be starved
by one tenant; an opt-in signed webhook; metering, recorded and unpriced;
clamd over TCP on a services box.

Out (§12): synchronous scan on PUT, GuardDuty, Gotenberg as a capability,
pricing.

---

## 3. The service role

### 3.1 Why not `Instance`

`svcrole.go:34-36` describes `Instance` as *"the LEGACY app-token authority,
defined by observation of today's call sites rather than by its name."* A role
defined by what happens to call it is not one to hang a new API class on, and a
token minted to read logs must not silently gain the ability to spend
deployment CPU.

This is enforced, not merely intended:
`TestInstanceRoleMatchesTodaysAppTokenReach` (`svcroutes_test.go:262-300`) pins
`Instance` to exactly nine doors and fails with "widening the legacy role".

### 3.2 `svcrole.Service`

A fifth role: **an app, at runtime, asking a platform service to do work on its
behalf** — work the platform performs on the app's own data that costs the
deployment resources. Scanning is the first; PDF rendering is the next.

```go
Service Role = "service"
```

Also update `svcrole.go:41-44`, which describes `Admin` as "the union of the
three above".

### 3.3 There is no migration — this replaced draft 1's §3.3

Draft 1 flagged this as the document's biggest risk and proposed a
transitional `Allow(Service, Instance)`. Both the risk and the fallback were
wrong. How credentials actually work:

| kind | minted by | roles | rotatable |
|---|---|---|---|
| person (`kind=""`) | `carlos auth login` | none — never meets the role gate (`authcli.go:425`) | n/a |
| legacy app token (`kind="app"`) | a person, `POST .../instance-token` | `Instance`, **hardcoded** at `svcprincipal.go:124` | **no** (`svcprincipal.go:244-246`) |
| named service (`kind="service"`) | account **owner**, `POST /api/cli/services/{account}` | any role `svcrole.Parse`s (`apiservices.go:180`) | yes |

**Adding `Service` to the catalogue makes it mintable with no further change**
— the mint door, the mint form (`svcpage.go:176`) and `doorsFor` all read
`svcrole.All()`.

Nothing migrates. A legacy `kind='app'` token can never become `Service`, so an
app that wants on-demand scanning is issued a *new* credential:

```
carlos services create -account <a> -app <app> -role service
carlos secrets set -app <app> CARLOS_SCAN_TOKEN=<...>
```

which is the same delivery step it already performed for its instance token.
Per-app, opt-in, one command. **The `Allow(Service, Instance)` fallback is
deleted**: it cannot terminate (legacy tokens do not rotate into anything) and
it would fail the pinned test above — the exact widening §3.1 argues against.

### 3.4 Scope must be per-app at mint time

`NewServicePrincipal` permits `app == ""` (`svcprincipal.go:140-141`), and
`apiAccountAppBy` binds only when `p.App != ""` (`apicli.go:70`). An
account-scoped credential therefore reaches every app in the account.

**The mint door refuses account scope for role `Service`.** Without that,
§11.4 is false.

---

## 4. `carlos system antivirus`

### 4.1 Wiring versus policy

`CARLOS_STORE_SCANNER` conflates *there is a clamd at this address* with
*scanning is on*. Wiring belongs in the unit file. Policy does not: turning a
compliance control on should not mean editing a systemd unit and restarting the
control plane, and today the only way to know whether scanning is healthy is to
log into the box — which the no-infra-access rule says it must not be.

| what | where |
|---|---|
| `CARLOS_CLAMD_ADDR` (`host:port` or a socket path) | env, boot |
| `CARLOS_CLAMD_MAX_BYTES`, timeouts | env, boot |
| `CARLOS_SCAN_WEBHOOK_KEY` (§6.3) | env, boot |
| enabled / disabled, engine, at, by | **record** |

### 4.2 What replaces the env var, concretely

Draft 1 retired `CARLOS_STORE_SCANNER` without saying what took over. Six
places key off it. All of them change:

1. `storeScannerFor` (`main.go:755-758`) builds the Scanner whenever
   **`CARLOS_CLAMD_ADDR`** is set. This is safe because `NewClamAVScanner` does
   not ping (`clamav.go:56-70`) — a Scanner can be constructed from wiring
   alone. The `main.go:772` fatal when no store backend is configured stays.
2. `StartScanPass` (`scanpass.go:37-39`) loops whenever `Scanner != nil`, and
   **reads `system/antivirus.json` at the top of each tick**. Disabled means
   the tick does nothing — not that there is no goroutine. That is what makes
   `enable` restartless.
3. `scan grant` and `scan sweep` check the **record**, not the nil-ness of the
   Scanner, and 503 naming `carlos system antivirus enable`.
4. The `apiscan.go:14-20` rule is preserved verbatim for the disabled state:
   `request`, `revoke` and `enforce off` must keep working when scanning is
   off, or disabling strands every enforcing record.
5. `RunSweep`'s refusal (`sweep.go:163`) becomes a check against the record.
6. Error strings naming `CARLOS_STORE_SCANNER` (`apiscan.go:45`) name the
   command instead.

### 4.3 The record

`system/antivirus.json` — deployment-scoped, sibling in spirit to
`infraview.InventoryKey` (`internal/infraview/infraview.go:25`), but the helper
lives beside `release.FeaturesKey` (`internal/release/features.go:53`):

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
`objstore.Record` and `ScanSidecar` follow, for the same reason: this one
drives whether tenant bytes get read.

**Typed record per feature, not a generic settings map.** A map is
`features.json` by another name — uninterpreted and impossible to schema-pin.
`system/pdf.json` later is a new type and a new door, not a new magic string.

### 4.4 The doors, and the authority problem

```
carlos system antivirus status|enable|disable
```

**A deployment-wide door has no `{account}` segment**, so
`apiPrincipalAccount` (`apicli.go:176-187`) cannot resolve it. These need a
person-only resolver, registered with `svcrole.Set{}` (no service principal may
reach them) and added to `closedDoors` or `svcroutes_test.go:83+` fails on the
equality check.

Authority is then `storeOperator(addr)` — the `CARLOS_STORE_OPERATORS` address
list that already governs `store grant` (`apistore.go:520`) and every scan
operator verb (`apiscan.go:245, 333, 396, 514`). Draft 1 said "not `Admin`
alone", which confused a service role with person authority: operators are
addresses (`server.go:558-571`) and a service principal's actor is
`service:…`/`app:…` (`apicli.go:89-100`), which can never match one.

`status` answers "is scanning healthy" without SSH: engine version, whether it
answers at all, signature age, queue depth.

### 4.5 Two layers

Deployment enable does not scan anything. Per-app `store scan request` (member)
and `store scan grant` (operator) are unchanged. Collapsing the layers would
either scan every bucket the moment an operator enabled the engine, or make the
deployment switch meaningless.

**Per-app `store scan status` must surface the deployment state.** Otherwise a
record saying `enabled: clamav` reads as healthy while the deployment switch is
off and nothing runs — a new way for the status output to lie, which is the one
thing the shipped design was careful about.

---

## 5. The pull path

### 5.1 Request

```
POST /api/cli/apps/{account}/{app}/store/scan/object
{"key": "uploads/x.pdf"}
→ 202 {"state":"pending"}
→ 503 {"state":"unavailable","reason":"disabled"}
```

Role `Service`. It enqueues; it does not scan inline. Inline scanning would
hold a console goroutine for the duration and hand one tenant a trivial way to
occupy them all.

**Enqueue refuses while scanning is disabled**, or items accumulate forever
against a drain that will never run.

### 5.2 Read

```
GET .../store/scan/object?key=uploads/x.pdf&wait=15s
→ {"state":"clean","at":"...","engine":"clamav","signature":"..."}
→ {"state":"infected","signature":"Eicar-Test"}
→ {"state":"skipped","reason":"too_large"}
→ {"state":"pending"}
→ {"state":"unavailable","reason":"no_engine"|"disabled"}
```

**The console does the version comparison.** The tag records `etag@RFC3339`
(`sweep.go:52-54`). An app must not reconstruct that: it is an internal format,
and an app comparing it wrongly gets the laundering bug *as a correctness bug*
— upload v2 over a key whose v1 was tagged clean, read the stale tag, serve the
payload. The door compares and answers `pending` when the tag is absent **or**
stale.

This needs `HeadObject`, which `scanS3API` (`clamav.go:26-30`) does not have.
The seam widens; the permission is already there.

**`wait` long-polls**, capped at 30s. Waking is **in-process notification from
the drain**, not per-waiter polling of S3 — a polling waiter costs one
`GetObjectTagging` per second per waiter. Cap concurrent waiters **globally**
as well as per app; otherwise long-poll is a cheap way to occupy the console.

**`skipped` and `unavailable` are not `clean`.** Distinct states with reasons,
because an app treating them as success reproduces exactly the dishonesty the
two-number rule exists to prevent.

### 5.3 Pull is the source of truth

The tag on the object is the record; the status door reads it. Webhooks
accelerate this and never replace it (§6.4).

---

## 6. The push path

### 6.1 Why it is needed

Long-poll covers the app being inside a request. **Presigned direct-to-S3
uploads break that**: the browser PUTs straight to the bucket and the app is
never in a request at all. Common enough that designing without it is a
mistake.

### 6.2 Where a callback may go

Draft 1 said taking a path rather than a URL meant "the parameter that creates
the vulnerability does not exist". **That was overstated.** The host is still
tenant-influenced: the existing outbound fetcher picks the first ready
non-static route (`instances.go:86-97`), which can be a tenant's own custom
domain whose DNS they control. And Go's default client follows redirects — a
tenant server answering `302 → http://10.x/` converts a signed POST into a GET
against an internal address. The codebase already knows this hazard
(`sesevents.go:143-154` sets `CheckRedirect`).

So, all of:

- POST only to the **platform-assigned host** (`<app>.<sqid>.<AppsDomain>`),
  never a custom domain
- **https only**
- `CheckRedirect` **refuses every redirect**
- bounded timeout, `LimitReader` on the response body

**Path validation, stated as a rule** rather than an intention. Refuse:
absolute URLs (`https://evil/x`); protocol-relative `//evil/x` and `/\evil/x`;
anything not beginning with exactly one `/`; raw or percent-encoded CR/LF;
fragments; `..` segments; longer than 1KB. Then:

```go
u, err := url.Parse(p)      // must yield Scheme=="" Host=="" User==nil Opaque==""
target := url.URL{Scheme: "https", Host: appHost, Path: u.Path, RawQuery: u.RawQuery}
```

Built structurally — **never by string concatenation**.

### 6.3 Signing

An unsigned callback is a hole wearing a convenience's clothes: anyone who
learns the path POSTs `{"verdict":"clean"}` and the app serves a payload
believing the platform cleared it.

Draft 1 said the key would be delivered "the same way store credentials are".
**It cannot be**: a store secret exists only sealed in the app's `config.json`
and never console-side (`apistore.go:21`), whereas the console must *hold* the
key in order to sign.

- one boot secret, `CARLOS_SCAN_WEBHOOK_KEY`
- **per-app key derived at sign time**: `HMAC(master, acct+"/"+app)`. Nothing
  new is stored, and per-app isolation falls out — without it a single
  deployment-wide secret lets app A forge callbacks to app B
- the derived key is delivered sealed into the app's config
- `Carlos-Signature: t=<unix>,k=<keyid>,v1=<hex>` over `t + "." + body`;
  `keyid` allows master rotation
- the body carries account, app, key and object version, so a signature cannot
  be replayed onto a different object
- constant-time compare; documented skew window (5 minutes)

Considered and rejected: Gotenberg's replay-my-headers trick. Neat, and it
avoids a signing scheme, but it gives no body integrity, no replay protection,
and it puts a tenant secret in request logs.

### 6.4 Delivery is best effort

Retries with exponential backoff, a small bounded count, then stop. **No
dead-letter queue**: the verdict is durably on the object and the status door
always answers, so a dropped callback costs one poll rather than stranding a
file. That is the dividend of building pull first — retries can be lazy.

Callbacks are at-least-once; apps must be idempotent.

---

## 7. The queue

### 7.1 Location, and the contradiction draft 1 shipped

Draft 1 put items at `apps/<acct>/<app>/scan-queue/` *and* claimed the queue
phase would avoid full enumeration. Those are incompatible: S3 cannot list
`*/scan-queue/*`, so finding non-empty queues **is** the full
`ListDirs("apps/")` walk.

**Decision: keep items in the app prefix, and add an index.**

```
apps/<acct>/<app>/scan-queue/<ulid>.json
```

- the enqueue door adds `acct/app` to an **in-memory set of apps with pending
  items**; the drain lists only those prefixes
- the set is rebuilt by **one full enumeration at boot**, so the failure mode
  of losing it is a single startup cost, not a lost item
- items carry a **TTL**; expired ones are deleted rather than scanned

The alternative — a top-level `scan-queue/<acct>/<app>/` that one `ListDirs`
finds — was rejected because `PurgeApp` lists only the app prefix
(`trash.go:228-235`) and the name-claim gate (`server.go:2875+`) never sees
outside it. Queue items would survive app deletion and be invisible to both.

One object per item, not one queue object: distinct keys never collide, so an
enqueue needs no coordination. ULIDs sort by time, so a prefix listing is the
queue in order.

### 7.2 The drain is its own goroutine

Draft 1 put a queue phase "before the sweep on each tick" inside the existing
pass. **That cannot deliver seconds of latency.** `scanPass` sweeps apps
sequentially, each for the full budget (`scanpass.go:86-103`), and the prior
spec accepts ticks running back to back when N apps × budget exceeds the
interval. A queue phase behind that is starved for up to N × 60s.

The drain gets its **own goroutine and its own ticker** (30s). It never touches
the sidecar; the only state it shares with the sweep is object tags, which are
idempotent per version. The sweep keeps its hourly cycle and its budget.

### 7.3 Fairness

Round-robin across apps with a per-tick cap per app, not FIFO across the
deployment. FIFO lets one tenant enqueuing ten thousand objects delay every
other tenant's single urgent upload.

### 7.4 Amplification

A rate limit alone does not close this. At `svcWriteBurst` (120/min,
`authcli.go:139`) one app can enqueue ~172k items a day, each up to the size
ceiling.

- the drain calls `Verdict(version)` **before** `Scan`, exactly as `RunSweep`
  does (`sweep.go:227`), so a key already judged at that version costs a tag
  read and nothing else
- items are **deduplicated by key per tick**
- per-app token bucket on the door; exceeding it is a 429, not a silent drop —
  an app being throttled needs to know, because its upload flow depends on the
  answer

### 7.5 The purge race

"Inherits the purge machinery" inherits the hazard as well as the sweep.
`sweep.go:346-355`: any object written under a purged prefix makes the app name
permanently unclaimable, and an enqueue racing `PurgeApp` leaves an item
behind.

The drain deletes items whose `store.json` has gone, and this spec accepts the
same one-round-trip race `writeSidecar` already documents.

---

## 8. Metering

`usage.go:26-38` already carries `MeterBackhaulGB` recorded and explicitly
unpriced. Scanning follows that idiom — but **not into an existing object**.
`EdgeDay` is per-box (`edge.go:59-69`) and `StorageDay` is written once daily
by a sweep rather than incremented (`storage.go:13-18`); neither takes
increments from a door.

- a new `usage/scan/<date>.json`, CAS-merged the way `UpsertEdgeDay` does
  (`edge.go:108-139`)
- new meter names in `usage.go`, which are **frozen once merged** (`usage.go:4-5`)
- counts objects and bytes scanned **on demand**, per account per day
- ships unpriced

Sweep-driven scanning is **not** attributed to a tenant: the deployment
operator asked for it, not them. Only work an app requested is billed to it.

Counting from day one is the point — retrofitting attribution after apps depend
on the endpoint means guessing at history or starting the meter mid-flight.

---

## 9. Where clamd lives

### 9.1 The argument draft 1 made was wrong

Draft 1 said the console "shovels every tenant object through its own memory".
It does not: `clamd.go:173-175,187` streams 64KB chunks and the prior spec
mandates never buffering. The `MemoryMax` in the rollout plan is on **clamd's**
cgroup, protecting the console from clamd's ~1.5GB signature RSS — it is not
mitigation for a byte-shovelling smell, because there is not one.

### 9.2 The argument that actually holds

Moving clamd to a services box:

- **relocates the resident cost.** ~1.5GB of signatures and the scanning CPU
  leave a control-plane box, permanently, for a feature that is idle by
  default. That is the whole of the benefit.
- **costs doubled network traffic.** The console still fetches from S3 and
  streams onward (§9.4), so every byte now crosses the network twice.
- **does not remove tenant bytes from the console.** They still transit it.

So this is a resource-placement decision, not a data-flow one. It is worth
doing, and it is worth stating at that size.

### 9.3 Reversing the prior decision

Prior spec §4.1: *"No TCP option in v1: an unauthenticated scanning service
reachable over a network is a worse problem than the one being solved."*

That objection is correct and is not answered by wanting a services box. It is
answered by the network:

- **clamd has no authentication whatsoever.** Anything reaching the port can
  have it scan arbitrary bytes.
- so: a private interface only (Tailscale or equivalent), **never** a public
  port, and the services box firewalls the port to the console's address
- this is a hard constraint on the infra ask, not a recommendation

`internal/clamd` has a single `"unix"` literal (`clamd.go:130`); framing,
deadlines and reply parsing are transport-independent. `New` gains a network
parameter.

### 9.4 The console keeps fetching

Rather than giving the services box its own S3 read and tag permissions. It
moves bytes twice, and it keeps tenant-data credentials on exactly one box.
Revisit with numbers, not on principle.

---

## 10. Surface

```
carlos system antivirus status|enable|disable     operator, deployment-wide
carlos store scan request|status                  member, per app (shipped)
carlos store scan grant|revoke|sweep|enforce      operator, per app (shipped)
```

App-facing HTTP, role `Service`:

```
POST .../store/scan/object              request a scan
GET  .../store/scan/object?key=&wait=   read the verdict
```

`store scan status` gains queue depth for that app and the deployment-level
state (§4.5); `system antivirus status` gains it deployment-wide. "Why is my
scan slow" should be answerable without a log.

---

## 11. Security properties

Each is a test, not a hope.

1. No callback reaches a host the app was not assigned — for absolute URLs,
   `//host`, `/\host`, `@`-authority tricks, traversal, CRLF, and encoded
   variants of each.
2. No redirect is followed.
3. A tampered body fails verification; a signature from app A does not verify
   for app B; a stale timestamp is refused.
4. The app policy still has no `s3:PutObjectTagging` (`aws.go:152-165`).
5. A `Service` credential cannot be minted account-scoped (§3.4), and cannot
   act on another app.
6. A `Service` credential cannot reach `system antivirus`, `scan grant`,
   `revoke`, `sweep` or `enforce`.
7. Version comparison is console-side; a stale tag is never served as fresh.
8. Rate limits are enforced before enqueue, and re-requesting a judged key
   costs a tag read rather than a fetch.

---

## 12. Out of scope

- **Synchronous scan on PUT.** CARLOS does not see the PUT; giving it that
  means proxying tenant data through the control plane.
- **Gotenberg as a capability.** `Service` is designed so it can reuse the
  role; PDF rendering is its own brainstorm.
- **GuardDuty.** Still gated on the tagging-cost measurement.
- **Pricing.** Units recorded; a price sheet is a separate decision.

---

## 13. Testing

- callback host and path validation, per §11.1, as a table of hostile inputs
- redirects refused
- signature: tamper, cross-app, replay, skew
- `pending` returned for a stale tag, never the stale verdict
- one app flooding the queue does not delay another's item beyond one tick
- a dropped callback leaves the verdict readable through the status door
- `system antivirus disable` stops scanning **without a restart** and without
  touching per-app records — and per-app `scan status` then reports the
  deployment state rather than claiming health
- `request`, `revoke`, `enforce off` still work while disabled
- unknown `system/antivirus.json` schema refuses
- metering counts on-demand scans and does **not** count sweep scans
- an enqueue racing `PurgeApp` leaves no orphan that blocks the name

---

## 14. Risks

- **Tick cost.** The drain lists only indexed prefixes, so the 120× enumeration
  draft 1 implied does not occur — but the index is in memory, and the boot
  rebuild is a full enumeration. Measure it on a deployment with many apps.
- **Long-poll occupancy.** Bounded wait, global and per-app waiter caps.
- **The index is soft state.** Losing it loses latency, never items: the sweep
  still finds unscanned objects on its hourly cycle. That is the designed
  fallback and should be tested by killing the console mid-queue.
