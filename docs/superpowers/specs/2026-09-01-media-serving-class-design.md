# `kind:media` — serving an app's store through the edge — design

Issue #375, piece A. The brainstorm that produced it is the issue body;
this is the design its three open questions were blocking.

An app that holds a store (#55) gets a bucket and scoped credentials, and
then has three bad options for serving what its users upload: make the
bucket public (no hostname of its own, no cache control, no purge),
presign every URL (a fresh URL per request, so nothing caches), or proxy
the bytes through its own instance (the tenant's box becomes a one-region
CDN sharing CPU with the app).

CARLOS already owns the four expensive parts of the answer — multi-region
edges with latency steering, wildcard TLS minted from the route table, a
response cache with purge, and the signed-pointer discipline. What is
missing is a serving class that reads app-owned objects. This adds it,
for public and private files both.

## 1. Rulings this design rests on

Paul, 2026-08-31 and 2026-09-01. Each closes an open question in #375:

1. **Media serves public AND private files.** A public-only v1 was
   refused outright. Private is not deferrable, and it is what forces the
   whole authorization design.
2. **Private means a capability link** — signed, prefix-scoped, expiring.
   Not identity-bound. The app decides who gets a link, at mint time,
   using its own rules; the edge verifies a signature and knows nothing
   about viewers. Identity-bound behaviour sits on top: the app checks
   identity when it mints, and a short expiry bounds how stale that check
   goes. Revocation lags by the expiry, deliberately.
3. **The edge is granted read by a per-store bucket policy**, attached by
   the provisioner at grant time on one declared prefix of one bucket.
   Not by widening the host role, and not by delivering a credential.
4. **The signing key is ed25519, public half in the route record**, which
   the edge already syncs; the private half reaches the app sealed inside
   `config.json`, the path that already delivers its store secret. The
   edge holds no material that can mint a link, only material that can
   verify one.

## 2. What is already true

Measured on `main` at `d6cd0e9`, not assumed.

- **The edge cannot read a tenant's store bucket.**
  `infra/modules/region-host/main.tf:76` scopes the host role's S3 access
  to exactly two ARNs — the deployment bucket and this region's data
  bucket. Store buckets live in the same operator account, outside that
  policy. A new grant is required and its shape is most of §5.
- **The shared response cache cannot serve private objects as it stands.**
  `edge.go:994` builds the cache key from host + method + path +
  `RawQuery`, and the `GetFor` hit at `edge.go:1000` returns *before* the
  handler runs. Put a signature in the query and it becomes part of the
  key, so every link is its own entry and expiring links flood the LRU.
  Strip it from the key and a cache hit skips verification, serving
  private bytes to anyone who asks. There is no safe middle — §7 is the
  way out, and it is not a compromise between those two.
- **There is a precedent for the exit.** `Kind=="status"` is exempt from
  the shared cache in both directions (`edge.go:990`) and caches for
  itself, because an unbounded keyspace in a process-global LRU lets one
  tenant evict every other tenant's entries. `kind:media` has that
  problem plus an authorization one.
- **`newStaticHandler` is the shape to copy.**
  `internal/edge/static.go:127` takes the route, a store, an ed25519
  public key and a cache dir, and returns an `http.Handler`;
  `staticHandlerFor` (`edge.go:334`) builds it or a pre-config 404, and
  `edge.go:503` dispatches on `Kind`. A media route slots in beside it.
  Note that the edge already carries an ed25519 public key for verifying
  channel pointers — the mechanism in §4 is not new to this process.
- **The record already carries route class and its rails.**
  `provision.ValidKind` (`internal/provision/provision.go:337`) accepts
  `"" | instance | service | static`; `ValidateShape` refuses `addr`,
  `unit` and `hibernate` on a static route with typed messages. Media
  wants the identical three refusals.
- **The store record has room.** `objstore.Record`
  (`internal/objstore/objstore.go:62`) is three blocks for three actors —
  member declares, operator grants, console provisions — and carries a
  standing PARSER LIST warning: `release.PurgeApp` parses `grant` and
  `provisioned` out of these bytes with its own local struct. Additive
  changes are safe; those two key names are not free to move.
- **A wildcard cert covers exactly one label.** `wildcard.go` derives
  per-account parents `*.<sqid>.<apps-domain>` from the live route table,
  and its host match (`wildcard.go:231`) requires a host to be *exactly
  one label* under a current parent. This is load-bearing for §3.
- **Purge is instance-local by design.** `internal/edge/purge.go:9` binds
  the purge verb to an instance's own control socket and states why it is
  not network-reachable: "an externally reachable purge endpoint would
  let anyone manufacture wake storms by force-purging popular pages,
  exactly what this feature exists to prevent." A media route has no
  process and therefore no control socket, so §8 cannot use this door.
- **There is a precedent for streaming tenant-adjacent bytes.**
  `internal/edge/storedoor.go:58` argues the case in its header:
  "artifact bytes stream through the edge rather than being redirected to
  a presigned URL." That is the platform's own bucket, not a tenant's,
  but the mechanism and the reasoning already exist.

## 3. What the member sees

```
$ carlos media enable -app photos
declared media prefix media/ on photos' store
minted photos-media.bab.oncarlos.com (media)
granted the edge read on carlos-store-bab-photos/media/
delivered CARLOS_MEDIA_KEY to photos (sealed)

public   https://photos-media.bab.oncarlos.com/public/<path>
private  everything else under media/, by signed link
```

The hostname is `<app>-media.<sqid>.<apps-domain>`, one label, **not**
`media.<app>.<sqid>.<apps-domain>`. The nested form is two labels under
the account's wildcard parent, which the cert does not cover
(`wildcard.go:231`), so it would make `wildcard.go` derive a new parent
`*.<app>.<sqid>.<apps-domain>` and obtain a certificate *per app*. ACME
issuance is rate-limited per registered domain — a constraint this repo
already codes around (`edge.go:97` keeps strangers from burning the
quota) — so a fleet of media apps would spend that budget on certificates
nothing needed, and the limit it eventually hits stops *ordinary route
minting* too, not just media. Check the current limit before relying on
any specific headroom; the point is that the nested form spends the
budget at all. One label costs nothing: the account's existing wildcard
already covers it, and `*.oncarlos.com` synthesises the DNS answer at any
depth,
so the name resolves the moment it is typed.

**Public and private are told apart by path, not by configuration.**
`<prefix>public/` is served without a token; everything else under
`<prefix>` requires one. The alternative — a list of public prefixes in
`store.json` — is converged state that has to reach every edge and stay
in step, and every mistake in it is a private file served to the world.
A path convention is legible from the URL: you can see where a file lives
and know whether it is public. A member who wants a different split
chooses it when they upload.

The app mints links itself:

```
https://photos-media.bab.oncarlos.com/u/42/holiday.jpg
    ?t=v1.dS80Mi8.lq3k7z.<86 chars of base64url signature>
```

and for testing, the same token from the CLI when the key is in the local
env (`carlos env` puts it there; no infra access, per AGENTS.md):

```
$ carlos media sign -app photos u/42/holiday.jpg -ttl 15m
https://photos-media.bab.oncarlos.com/u/42/holiday.jpg?t=v1...
```

## 4. The capability link

**Wire format.** One query parameter, `t`, four dot-joined fields:

```
t = "v1" "." <prefix b64url> "." <exp base36> "." <sig b64url>
```

`prefix` is a path prefix within the route's media root, `""` meaning the
whole root. `exp` is a Unix second. The signature is ed25519 over the
exact ASCII bytes

```
"v1\n" <host> "\n" <prefix> "\n" <exp decimal>
```

Host is bound in even though the key is already per-route, so that two
routes of the same app can never replay each other's links; it costs one
line on each side.

**Verification, in order, before anything else happens:** parse; refuse
an unknown version; refuse `exp` in the past against the edge's clock,
with no skew allowance forward (the fleet is NTP-synced, and a lenient
window is a weaker expiry for no gain); check the signature against the
route's public key, then its previous key if one is set; refuse any path
carrying a `..` segment; check that the request path is under `prefix`.
Any failure is `403` with a body that names which check failed and nothing
about whether the object exists.

That `..` refusal is not belt-and-braces, it is the lock. A prefix check
is `HasPrefix`, and `u/42/../u/43/secret.jpg` starts with `u/42/` while
naming a file outside it — so a token scoped to one user's directory
would be good for the whole bucket. The handler cleans the path before
verification (§7 step 2) *and* verification refuses the segment, because
the failure mode of getting this wrong is silent and total. Verification
does no other normalization: two normalizers are one bug, so there is
exactly one place that cleans and one place that refuses.

The whole token measures about 104 characters, of which 86 are the
signature.

Requests under `<prefix>public/` skip all of this and never look at `t`.

**Prefix scope, not exact-key scope**, is what makes piece C work later
without a second mechanism: an HLS stream is a manifest plus hundreds of
segments, and signing each segment individually is why people fall back
to signed cookies. It is also what makes one token useful for a whole
album or a whole user's directory.

**Key rotation** mirrors the discipline `store.json` already uses for
access keys: the record carries `media_pubkey` and optional
`media_prev_pubkey`, verification accepts either, and `carlos media
rotate-key` mints the new pair, delivers it, and drops the previous half
one full token lifetime later.

**The private half is never on an edge.** It is delivered to the app as
`CARLOS_MEDIA_KEY` (the 32-byte seed, base64) through the sealed
`config.json` path — the same one that carries the store's secret key,
about which `objstore.Record`'s own comment says "The secret key is never
here; it exists only sealed inside config.json." The edge receives only
the public half, in the route record it already syncs.

The 64-byte signature costs about 86 characters of URL. Truncated HMAC
would cost 22, and would put a shared secret in the registry row that
every edge reads — material that mints links, not just verifies them.
Ruled against, §1.4.

## 5. The edge-read grant

`store.json` gains one additive block. `declared` gains the member's
choice of prefix; a new `media` block records the operator grant, beside
the existing `grant` and `provisioned` blocks and following their shape:

```json
"media": {
  "prefix": "media/",
  "pubkey": "<base64 ed25519 public key>",
  "prev_pubkey": "<base64, only during rotation>",
  "granted_at": "2026-09-01T10:00:00Z",
  "by": "paul@keymail.dev",
  "roles": ["arn:aws:iam::…:role/carlos-edge-eu-west-1", "…"]
}
```

`roles` records what authority was actually attached, so teardown removes
exactly what grant added and an audit does not have to infer it from AWS.
This is an additive key; `grant` and `provisioned` are untouched, which
is what the PARSER LIST warning in `objstore.go:54` requires.

**The mechanism.** Two new methods on `objstore.Provisioner`
(`internal/objstore/provisioner.go:12`), implemented by `awsProvisioner`
and `MemProvisioner` both:

```go
// EnsureMediaRead attaches a bucket policy granting exactly
// s3:GetObject to roleARNs on bucket/prefix*. Idempotent; it owns the
// whole policy document, so it must preserve any statement it did not
// write.
EnsureMediaRead(ctx context.Context, bucket, prefix string, roleARNs []string) error
// RevokeMediaRead removes only the statement EnsureMediaRead wrote.
RevokeMediaRead(ctx context.Context, bucket string) error
```

Called from `objstore.Grant`'s walk and `objstore.Teardown`'s, which are
already the idempotent, crash-safe doors for this lifecycle.

**The load-bearing IAM fact, to verify before building on it:** for S3
within a single AWS account, a resource-based policy alone is sufficient
— the principal does not also need an identity-policy grant. If that
holds, the host role at `region-host/main.tf:76` is never touched and the
blast radius #351 narrowed stays narrowed. If it does not hold, this
design needs the host role to name `arn:aws:s3:::<store-bucket-prefix>*`
as well, and that widening should be argued on its own rather than
smuggled in. **Task 1 of the plan is a live check against a real bucket,
before any code.**

**Where the role ARNs come from.** `objstore.Deployment`
(`walk.go:53`) already carries the deployment's backend coordinates and
is the natural home: a new `EdgeRoleARNs []string`, populated from the
same tofu outputs that name the region hosts. An empty set means media
grants are unavailable in this deployment, and `carlos media enable`
refuses with that sentence rather than attaching an empty policy.

**Writes never cross, and it is enforced twice**: the bucket policy
grants `s3:GetObject` and nothing else, and the handler serves `GET` and
`HEAD` and nothing else. Uploads stay direct-to-S3 on the app's own
delivered credentials, exactly as today.

## 6. The route record

`provision.ValidKind` accepts `"media"`. `ValidateShape` refuses the same
three fields on it that it already refuses on `static`, with messages in
the same voice — a media route serves objects and proxies to nothing, has
no process for a `unit` to own, and has nothing for `hibernate` to wake.
Three new fields, all `omitempty` with zero values that reproduce today's
behaviour, per the record's standing additive rule:

```go
// MediaPrefix is the bucket prefix this route serves, "" = "media/".
MediaPrefix string `json:"media_prefix,omitempty"`
// MediaPubKey is the base64 ed25519 public half that verifies capability
// tokens. Empty on a media route means every private path 403s — the
// route can exist, and its cert can be minted, before a key is delivered.
MediaPubKey string `json:"media_pubkey,omitempty"`
// MediaPrevPubKey is accepted alongside MediaPubKey during a rotation.
MediaPrevPubKey string `json:"media_prev_pubkey,omitempty"`
```

plus `MediaEpoch uint64` (§8). These reach `registry.Route` as columns and
travel to every edge on the existing route sync — the same path that
already carries `Channel`, `Steering` and the rest. The bucket name and
region are **not** on the record: the handler resolves them from the app's
`store.json` at build time, so there is one authority for where an app's
objects live.

The console door (`handleAPIInstanceCreate`,
`internal/console/apiinstances.go:469`) accepts `{"kind":"media"}` under
the same hostname rails it already applies — one DNS label plus the app's
own manifest domain, a sibling app's apex refused with 409 — and
additionally refuses a media route for an app with no provisioned store,
naming `carlos store grant` in the refusal.

**Steering** is left at `""` for now. Whether `kind:media` should default
to latency steering is the same open question `kind:static` has, blocked
on #286; a media route opts in with `-steering latency` like any other.

## 7. The handler

`mediaHandlerFor(rt registry.Route)` beside `staticHandlerFor`, returning
the pre-config 404 when the deployment has no media wiring — the same
cert-first shape, so a media route's certificate can be minted before the
bytes can flow.

**Order of operations on a request**, and the order is the design:

1. Method gate: `GET` or `HEAD`, else `405`.
2. Resolve the object key: `<media prefix>` + the cleaned request path.
   A path that escapes the prefix, or resolves to a directory, is `404`.
   There is no listing and no `index.html` — that is `kind:static`'s job,
   and a media route that answered directories would be a second, worse
   static server.
3. **Authorize**: public path, or a valid token per §4. Else `403`.
4. **Then** look in this route's own cache, keyed on
   `(bucket, object key, epoch)` — **not** on the query string.
5. On a miss, `GetObject` (or the byte range asked for), stream it out,
   and store it if it is small enough.

Steps 3 and 4 in that order are the whole resolution of the shared
cache's dilemma from §2. The signature is verified *before* any cached
read, so a cache hit cannot skip verification; and the cache key excludes
the token entirely, so a popular private file is one entry no matter how
many live links point at it, and expiring links cannot flood anything.
Neither property is available to `edge.go:994`'s key, which is why
`kind:media` caches for itself.

`cacheable` at `edge.go:990` becomes `Kind != "status" && Kind != "media"`
— behind a small `cachesForItself(kind)` helper, since that is now two
classes with one reason.

**The cache is bounded twice**, by entry count and by total bytes, and
admits only objects under a per-object ceiling; anything larger streams
through uncached. This is the `maxEntriesPerPath` discipline applied to a
keyspace that is a tenant's whole bucket.

**Conditional and range requests** are served from the object's own S3
metadata: `ETag` and `Last-Modified` pass through, `If-None-Match` and
`If-Modified-Since` answer `304`, `Range` answers `206`. `Content-Type`
comes from the stored object, with a conservative sniff fallback and
`X-Content-Type-Options: nosniff` always.

**`Cache-Control` differs by how the request was authorized.** A public
object gets `public, max-age=<route default>`. A token-fetched object gets
`private, max-age=<min(default, seconds left on the token)>` — never
`public`, so no shared cache downstream ever holds a private object, and
never outliving the token that fetched it, so a browser's copy expires no
later than the authority that obtained it.

## 8. Purge

A media route has no process, so it has no control socket, and
`purge.go`'s door is unavailable — deliberately, per its own header:
network-reachable purge is refused because it manufactures wake storms.

Instead, **purge is a generation counter on the record**. `MediaEpoch` is
part of the cache key; `carlos media purge -app photos` bumps it through
the console, the route sync carries the new value to every edge within a
serial bump, and every entry for that route is unreachable at once. No new
network door, no confused-deputy surface, and it works fleet-wide by a
path that is already load-bearing and already tested.

The cost is granularity: this purges a whole route, not one key.
Per-key purge is a follow-up, and piece B's derivatives will want it — the
epoch is not in the way of adding it later.

## 9. The object-storage spec amendment

`2026-08-10-object-storage-primitive-design.md:27` says "Control plane
only, never the data plane… permanently out of scope." This design
crosses that line on purpose, and the crossing is asymmetric, so the
sentence is amended rather than contradicted in silence: reads may cross
the data plane through the edge, under an operator-granted, prefix-scoped,
read-only grant; writes never do, and stay direct-to-S3 on the app's own
credentials. The reasoning the original sentence gives — a byte-proxy is a
hop, a SPOF and a pager — is exactly right about writes and exactly
backwards about reads, where being a cached hop in many regions is the
entire product.

## 10. Out of scope

Piece B (image transforms) and piece C (HLS) stay filed and unscheduled in
#375. Two things this design deliberately does **not** do, so that neither
arrives by accident: no transform parameters are read from the URL, and
the handler never writes to the bucket.

Also out: identity-bound authorization (§1.2), listing, directory indexes,
and per-key purge (§8).

## 11. Verification

Rolled to flagship, then live-checked, in this order:

1. A public object over the media host, cached — second fetch is a hit.
2. A private object with a valid token — `200`, `Cache-Control: private`
   with a `max-age` no longer than the token's remaining life.
3. The same private object with no token, a token for a different prefix,
   a tampered signature, and an expired token — `403` each, four times.
4. The same private object fetched twice with two *different* valid
   tokens — one cache entry, proving the key excludes the token.
5. `carlos media purge`, then a fetch — a miss.
6. A `PUT` to the media host — `405`, and nothing in the bucket.
