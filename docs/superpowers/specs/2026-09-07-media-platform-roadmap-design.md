# Media on CARLOS: a staged roadmap

**Date:** 2026-09-07, revision 2
**Status:** draft, awaiting Paul's rulings on the numbered decisions in §7.
Brainstormed with Claude from discussions #107, #112 and #113 and the
requirements the Meet session sent on 2026-09-07. Revision 1 was reviewed
independently by GPT-6 via Codex; its 27 findings are in
`CODEX-FINDINGS-MEDIA.md` beside this file, unedited. Revision 2 accepts
them, in whole or in part, and marks each place it changed **(codex N)**.
§10 names the two parts it declines and why.

This is a roadmap, not an implementation spec. Each stage below gets its
own design and plan when it is picked up. The roadmap exists so the first
stage is built with the later ones in view, so nobody builds a stage out
of order, and so the security properties are named before any URL shape
is.

## 0. The goal in one sentence

Any app on CARLOS can serve, transform, stream and relay media at the
performance people expect from a CDN or a media API, with nothing to
install and no third-party service in the path, and every object can be
public, secret or private.

"No third party" is not taste. Suite ruling 6 forbids egress that is a
property of the product, and a media CDN, an image API or a TURN service
that every app dials by default is exactly that. The platform is the one
recipient a team has already chosen, so media handled by the platform is
not egress at all. That distinction is what makes this a platform feature
rather than a per-app settings field, and the plan keeps that language
throughout.

## 1. Where things stand, measured on `main`

Discussion #107 recorded most of this on 2026-08-31. Re-checked today,
and corrected where the review found the citations wrong.

- **Apps already have object storage**, bucket-per-app, credentials
  delivered sealed through `config.json` (object-storage spec §5). Reads
  and writes go app-to-S3 directly. The spec says at line 27 that a
  byte-proxy in the data path is "permanently out of scope". Reads must
  cross that line for a CDN to exist. Writes never will.
- **The store already scans.** `internal/objstore` has a ClamAV scanner,
  a resumable sweep that tags every object with a verdict, a scan queue
  of one object per item under the app's own prefix, and a `Deny` on
  `GetObject` for objects tagged infected, written into the store user's
  policy (`internal/objstore/aws.go:211`). There is no upload hook by
  design; the sweep counts what it has not seen. Any new reader of the
  bucket must carry the same deny, or it is a bypass. **(codex 4, 26)**
- **The edge cannot read a store bucket.** The region host role is scoped
  to the deployment bucket and its own region's data bucket
  (`infra/modules/region-host/main.tf:106`, residency argument in the
  header at line 6). A new grant is most of the serving design.
- **The shared response cache is unsafe for anything authorised.** The
  key is host, method, path and query; a hit returns before any handler
  runs (`internal/edge/edge.go:1300`). `kind:status` already opts out
  and caches for itself because an unbounded keyspace in a
  process-global LRU lets one tenant evict every other. Media has that
  problem and an authorisation one.
- **Purge is local to one box.** The purge listener is a unix socket on
  the host it runs on, and the `Carlos-Purge` response header acts on
  the edge that saw the response. Nothing distributes an invalidation
  across regions today. **(codex 9)**
- **Range and conditional handling come from `http.ServeFile`** for
  `kind:static`, and only there. A streaming S3 handler has to build its
  own HTTP mapping, and S3 `GetObject` serves one range per request.
  **(codex 7)**
- **The edge is identity-free by design** (`internal/edge/edge.go:1`).
  It never reads a cookie. Suite identity is a home-minted Ed25519
  assertion, audience-bound, single-use, two minutes long, delivered by
  auto-POST; it cannot be replayed per image. Suite doctrine ruling 3
  says authorisation is never cached at any scope, and leak item 11
  names a cacheable personalised response at the platform edge as a
  cross-person leak.
- **The doctrine's visibilities are rungs, not the three words here.**
  Ruling 15: an item is `private`, `granted` or `team`, and may
  orthogonally carry a read-only link. `team` is not public; it still
  needs authenticated delivery. §2 maps to that honestly. **(codex 11)**
- **Doctrine §8 says the recipient of any egress is the app's choice,
  never the team's.** A team-pasted relay URL is not admissible; only an
  app-named provider with per-team opt-in and disclosure in the README's
  first paragraph is. **(codex 12)**
- **Wildcard certificates cover exactly two labels** under the apps
  domain (`internal/edge/wildcard.go:186`), so a media hostname must be
  `media-<app>.<sqid>.<apps domain>`, not a third label. **(codex 24)**
- **The fleet is small ARM.** Four production regions on Graviton
  `t4g.small`, one `t4g.medium`, burstable at a 20% per-vCPU baseline
  with the same two vCPUs on both sizes; the medium adds memory, not
  CPU. No GPU, no ffmpeg, no package installs at bootstrap. Remote hosts
  are Raspberry Pis. **(codex 20)**
- **The Go tree is pure and CI keeps it so** (`.amadan/ci.d/20-cross@5`
  sets `CGO_ENABLED=0` deliberately). That rule exists so the CLI
  cross-compiles for the Macs people run it on. It constrains the tree,
  not the box, and §3 sets the rule for native helpers.
- **There is no generic media job queue.** The scan queue is the one
  bucket-backed queue in the tree and its header explains where jobs
  must live so app deletion finds them. Stage 3 reuses that shape rather
  than inventing a second one. **(codex 19)**
- **UDP is a stated non-goal of the capabilities spec** (line 931). A
  relay is therefore a platform service next to the edge, not an app
  capability.
- **A tunnel-backed host cannot carry `Connection: Upgrade`** and an app
  cannot learn or constrain its host type (remote-host-pi design, lines
  63 and 140).
- **Real demand exists.** Docs ships an "insert image" menu item disabled.
  Meet is being designed now and needs STUN for calls to connect across
  most home and mobile networks. Woodstar runs its own media service as
  a tenant app, the shape this plan makes unnecessary.
- **Apps already hold immutable keys.** rastrillo's blob store is
  content-addressed and presigns locally. A content-addressed key can be
  cached forever, and a sealed (E2EE) blob is opaque bytes the platform
  can serve but never transform.

## 2. Public, secret, private

Three words, three delivery mechanisms. They are how bytes reach a
browser, not a new authorisation model: the app still decides who may
see what, from its own grants, and the doctrine's rungs map onto them
as the last row of the table says. **(codex 11)**

| Visibility | Who can fetch | What the edge checks | Bytes cached | Served from |
|---|---|---|---|---|
| **public** | anyone with the URL | nothing | by object key, long-lived | media host |
| **secret** | anyone holding a valid capability | the capability's signature, scope and expiry | by object key, once per object | media host |
| **private** | a person the app admits, now | asks the app on every request | by object key, after the app says yes | the app's own origin |
| *doctrine* | `private`, `granted`, `team` rungs all deliver as **private**; a read-only link delivers as **secret**; nothing in the doctrine is **public** unless the app has its own rule making an item world-readable | | | |

**Visibility is a property of the object, never of the URL.** The media
prefix has three disjoint namespaces, `public/`, `secret/` and
`private/`, and the app writes an object into exactly one. The edge maps
the visibility door in the URL onto the matching namespace and reads
nowhere else, so rewriting `/v/x` to `/p/x` reads `public/x`, which does
not exist. Moving an object between visibilities is a server-side copy
and a purge. Derivatives and renditions live under the same namespace
as their source. Stage 1's acceptance test tries every substitution
against a cold and a warm cache. **(codex 1)**

**Public** is a plain URL on the media host. Content-addressed keys get
immutable caching. Mutable keys get whatever the app says with
`Cache-Control` on the object, defaulting to a short lifetime, and the
app can purge.

**Secret** is the doctrine's read-only link and what S3 presign, Mux and
Cloudinary do: a bearer capability, signed by the app, naming an object
or a prefix, expiring. Anyone holding it can fetch; the bytes are the
same for every holder, so a popular file is cached once and revocation
lags by the expiry. **The capability is a path segment, not a query
string**, so a playlist's relative references to its segments resolve
under the same capability and every child request is authorised
without rewriting. **(codex 6)** What the signature covers is defined
in stage 1, not left to the implementer. **(codex 5)**

**Private** is identity-bound, and the only way to honour ruling 3 is to
not decide at the edge. On every request the edge asks the app: "may
this request read this key?" The app answers from its own grants and
session, in a millisecond, and the edge serves from its byte cache or
fetches the object. This is the shape of nginx `auth_request`, with
three properties the review forced into the open:

- **Private media is served on the app's own origin**, under a reserved
  path the edge intercepts before proxying, because that is the only
  place the app's session cookie reaches. A separate media host never
  sees a host-only cookie, a custom domain cannot set one for the apps
  domain, and cross-site cookies are blocked by every current browser
  regardless of `SameSite=None`. The cost is user content on the app's
  origin, and the mitigations in stage 1 (nosniff, a CSP sandbox on
  every response, attachment disposition for anything not image, audio,
  video, font or PDF, and no inline SVG or HTML ever) are what make that
  acceptable. **(codex 2)**
- **The check never touches a cache**: it travels through the activator
  into the instance's own socket, the path scheduled ticks already use,
  not through the public route. It fails closed on timeout, redirect,
  or anything but a 200. It runs before `HEAD`, before a 304, before a
  range is answered and before a cache hit is admitted. **(codex 3)**
- **Private responses carry `Cache-Control: private, no-store`**, so no
  browser or intermediary reuses one without asking again. Secret
  responses carry a `max-age` no longer than the capability's remaining
  life. The edge's own byte cache is internal and never a substitute
  for either. **(codex 3)**

The costs: the app's instance is in the hot path for private media, one
small request per fetch, and a hibernating instance wakes for it; the
app must expose the check endpoint, which rastrillo provides once for
every app; the edge stays identity-free, forwarding a cookie it never
reads. The edge never caches the app's answer. A bounded positive cache
on the answer for tenants outside the suite is a later per-app knob, off
by default. **(decision 1 in §7)**

Media publication is never evidence for anything else. A sibling app
seeing an object under `public/` learns nothing about whether it may
ingest the source item; custody keys on the app's grants, as the
doctrine says. **(codex 11)**

## 3. Native helpers and media services: the rule

Images and video are the two places where pure Go is not fast enough on
a `t4g.small`. The answer is not a cgo dependency. Two classes, with
different rules: **(codex 16, 22)**

**Codec helpers** transform bytes and nothing else.

- The Go tree stays `CGO_ENABLED=0`. A helper is a separate program in
  whatever language wins the benchmark: Rust, C, C++, Go with wazero,
  or an existing tool such as `vips` or `ffmpeg`. Every candidate,
  including a Go one, runs as its own process. Nothing decodes inside
  the edge.
- A helper is built and shipped as its own artifact, linux/arm64 only,
  with an authenticated manifest naming its version, hash and the
  libraries and codecs it carries. A box with the role that needs it
  fetches it at bootstrap and at each promotion, and can roll back the
  way it rolls back the platform binary. It never enters the CLI build.
- A platform unit spawns it under a hardened systemd scope with no
  network, a read-only filesystem apart from scratch, and memory,
  CPU, wall-time, scratch-space and process limits. It talks over
  stdin/stdout or a unix socket, and the Go side owns the protocol, so
  `vips` today and a Rust helper tomorrow answer the same calls.

**Media services** are network-facing long-running units: the relay in
stage 4a, an SFU in 4b, a live packager. They are platform units like
the edge, with their own units, ports and hardening, and the no-network
rule above does not apply to them. LiveKit, if chosen, is a media
service, not a helper.

This is the answer to "could we build some dependencies in Rust or C for
throughput": yes, as codec helpers, and the spikes in stages 2 and 3
decide whether the first ones are ours or borrowed.

## 4. The stages and how they depend on each other

Six pieces of work. The dependency graph replaces a single sequence;
anything with no arrow into it can start now. **(codex 27)**

    stage 1  serving class  ──▶  stage 2  image transforms
         │                 └──▶  stage 3  audio/video on demand  ◀──┐
         │                                                           │
         └──────────────────▶  stage 5  app-facing helpers           │
                                                                     │
    stage 4a  STUN + TURN  ──▶  stage 4b  SFU, recording, live  ─────┘

| Stage | Delivers | Needs from the platform | Size |
|---|---|---|---|
| 1 | `kind:media`: serving class with the three visibilities | edge read grant with the scan deny, signed capabilities, streaming handler, isolated cache, distributed purge, hostnames, CLI | one spec, one plan |
| 2 | image transforms behind preset URLs | a codec helper, limits, derivative identity and write-back | one spec, one spike first |
| 3 | audio and video on demand: renditions, ladders, posters, waveforms | a media worker, a job queue under the app prefix, ffmpeg helper | one spec, one infra change |
| 4a | STUN and TURN | UDP ingress, a relay unit, per-app per-region credentials as config, limits | one spec, one infra change; **can start now** |
| 4b | SFU, recording, live streaming | a media service, a bigger box, a live serving extension | one spec, decide build vs host |
| 5 | uploads, rastrillo helpers, accounting, residency disclosure | small pieces spread across 1 to 4 | folded into each stage's plan |

### Stage 1: `kind:media`, the serving class

A fourth route kind that serves an app's store bucket through the edge,
cached, with the three visibilities of §2. This is piece A of #107 with
its open questions answered.

**What an app sees.** `carlos media enable` writes an additive `media`
block into `store.json` (prefix, namespaces, allowed regions, key ids)
and mints `media-<app>.<sqid>.<apps domain>`, one label so the account
wildcard already covers it. **(codex 24)** The app writes objects under
`<prefix>/public/`, `<prefix>/secret/` or `<prefix>/private/` with the
store credentials it already has, and forms URLs:

    https://media-docs.abc.oncarlos.com/p/<key>                        public
    https://media-docs.abc.oncarlos.com/s/<capability>/<key or rest>   secret
    https://docs.abc.oncarlos.com/_carlos/media/<key>                  private, on the app's origin

The capability is one URL-safe base64 path segment encoding the signed
claims and the signature. Everything after it is resolved against the
scope the claims name, so `.../s/<cap>/videos/abc/index.m3u8` and the
`720p/seg001.m4s` it references are both authorised by the same
capability. The cache key strips the capability and keys on the object.

**What a capability signs.** Domain separator (`carlos-media-v1`), the
app's store identity, the key id, the scope as either an exact key or a
prefix that is matched only at a `/` boundary after percent-decoding
and normalising the path with no `..`, the expiry, and in stage 2 the
transform presets allowed. Maximum life is a platform constant (seven
days by default). Rotation is a second key id with an overlap; emergency
revocation removes a key id from the route record and every edge stops
honouring it on its next sync. The capability never appears in edge
logs, and every media response carries `Referrer-Policy: no-referrer`.
**(codex 5)**

**How the edge is granted read.** The provisioner gains a bucket-policy
operation. At enable it attaches a statement letting each allowed
region's host role `GetObject` on the three namespaces of that one
bucket, **with the same `s3:ExistingObjectTag` deny the store user
carries**, so an object the scanner has tagged infected is unreadable
through media exactly as it is through the app's credentials. Enable
and disable are a reconciled walk like the store grant, with partial
completion, store revocation and route replacement handled, and disable
also retires cached bytes. Adopted and non-AWS stores are refused in
version one. **(codex 4, 25, decision 2)**

**Signing keys.** An Ed25519 pair per app, minted at enable. The public
half goes in the route record, which every edge already syncs. The
private half reaches the app as `CARLOS_MEDIA_SIGNING_KEY` through the
sealed `config.json` path that already carries store keys. The edge
holds no secret. **(decision 3)**

**The handler.** `mediaHandlerFor` streams: one S3 `GetObject` per
request with a single normalised range, the body copied through, never
buffered. It defines its own HTTP mapping rather than borrowing
`http.ServeFile`'s: single-range only, multi-range answered with the
whole object, `If-Range` against the ETag, `If-None-Match` before
bytes, `HEAD` answered from metadata, 416 on unsatisfiable. Every cache
entry is bound to the object's ETag and published only after a complete
fill, so a range from one version is never stitched to metadata from
another. **(codex 7)** Response headers set on every media response,
whatever the object carries: `X-Content-Type-Options: nosniff`,
`Content-Security-Policy: sandbox`, `Referrer-Policy: no-referrer`, a
`Content-Type` from the object's metadata with a small allow-list
fallback, `Content-Disposition: attachment` for anything that is not an
image, audio, video, font or PDF, and a real CORS policy for the app's
own hostnames with `Vary: Origin`, because `Cross-Origin-Resource-Policy`
is not CORS and an HLS player in JavaScript needs the latter.
**(codex 23)**

**Its own cache.** `kind:media` is exempt from the shared LRU in both
directions and keeps a disk cache under `/data/media-cache/` that stores
objects as fixed-size blocks (1 MiB), so overlapping ranges share
storage. Isolation is per box: a total disk budget with filesystem
headroom, a fair share per route within it, eviction that takes first
from whichever route is furthest over its share, an account-level cap
across routes, and a bound on concurrent fills. The fleet-wide figure
is accounting, not a limit any one box can enforce. **(codex 8)**

**Purge, distributed.** A purge is a record appended to a log in the
platform bucket, sequence-numbered per app. Every edge tails the log
and applies it, so a box that was down catches up on reconnect, and an
in-flight fill cannot repopulate an entry the purge already covers
because entries carry the generation they were filled under. The API
and CLI answer "accepted" and separately report completion per region.
The existing `Carlos-Purge` header and the local socket stay as fast
paths on the box that sees them. Purge cannot withdraw bytes a browser
already holds, which is why private responses are `no-store`. A scan
verdict turning infected files a purge for the key and its derivatives.
**(codex 4, 9)**

**Residency, enforced.** The `media` block names the regions allowed to
serve and cache the app's media. The bucket policy grants only those
regions' host roles, and the handler on any other edge answers 421 with
the right host, so a client addressing a foreign edge directly cannot
fill a cache there. Default at enable: the regions the app's routes are
already placed in, shown back by `carlos media status` and on the media
docs page. Processing residency is the same list: stage 3's worker only
touches buckets in its own region. **(codex 10, decision 4)**

**Store spec amendment.** Line 27 of the object-storage spec gains one
sentence: reads may cross the data plane through `kind:media`; writes
never do. Uploads stay app-to-S3 on the app's credentials.

**What stage 1 must prove** (its gate, §9) is the attacks in §2 and this
section failing, not only playback succeeding. **(codex 27)**

**Not in stage 1:** transforms, transcoding, uploads through the edge,
per-viewer analytics, signed cookies, bandwidth quotas, dashboards
beyond a bytes-served counter, multipart upload helpers.

### Stage 2: image transforms

`/p/<key>?t=thumb`, `/s/<cap>/<key>?t=thumb` and the private form, where
`thumb` is a preset the app declared. A transform is synchronous, pure
CPU in a codec helper, and its result is written back to the app's
bucket so the second region never redoes the first's work.

**Abuse surface first.** A public transform URL is CPU amplification on
the box that terminates TLS for every tenant. From the first commit,
transform parameters are a **named preset** the app declared, or for
secret objects the presets the capability names, or for private objects
the presets the app's check endpoint approves. Free-form parameters are
refused everywhere. **(codex 5)** On top of that: single-flight per
derived identity, a per-box concurrency cap with per-tenant fair
admission so one tenant cannot hold every slot, a queue that turns into
503 after a short wait, a source pixel-count cap, output dimension caps,
and a per-route derivative byte budget. **(codex 17)**

**Derivative identity.** A derivative is named by the source key, the
source ETag, the normalised preset, the resolved output format and the
helper version, so replacing `photos/cat.jpg` cannot serve yesterday's
thumbnail and a transform in flight during a purge cannot publish stale
output. `f_auto` picks AVIF, WebP or JPEG from `Accept`, and the
response says `Vary: Accept`. **(codex 17)**

**The engine, decided by a spike.** Three candidates, all run as separate
processes under the §3 rule. First, a Go helper embedding wazero-hosted
`libwebp`, `libavif` and `jpegli` (the `gen2brain/*` packages), which
keeps the build pure Go end to end. Second, `vips` as a fetched helper.
Third, our own Rust helper using the `image` and `ravif` crates or
linking libvips, persistent over a unix socket. The spike measures a
4000×3000 JPEG to an 800-wide WebP and AVIF on a `t4g.small` that is
also serving: thumbnail latency, peak memory, sustained throughput
under eight concurrent requests, behaviour on malformed input, and the
serving latency of the box while it runs. Under a second for WebP with
serving latency flat is the bar, and the candidate that clears it with
the least to operate wins. **(codex 16, decision 5)**

**What a transform does.** Resize, crop modes, format, quality, and
always strips metadata. EXIF GPS in a public photo is a privacy leak the
platform should not require every app to remember. Animated GIF and
WebP are passed through untransformed in version one. Sealed blobs are
refused with 415.

**Derivatives** land in the tenant's bucket under
`<namespace>/derived/<source key>/<identity>.<fmt>`, written by the
region host role under a second bucket-policy statement scoped to
`derived/`, and count against the tenant's storage. Purging a source
key removes its derivatives. This is a decision, not an accident.
**(decision 6)**

**Not in stage 2:** face detection, smart crop, watermarks, uploads,
SVG rasterisation, anything needing a model.

### Stage 3: audio and video on demand

Stage 1 already plays a well-formed MP4 or MP3 progressively: `Range`
passes through and the browser's `<video>` seeks. For a short clip or a
voice note that is the whole feature and it ships in stage 1. Stage 3 is
for what progressive cannot do, and it has two products the review
insisted be kept apart. **(codex 21)**

- **A single rendition, fast.** Probe the input; if it is H.264 and AAC
  in MP4 with sane keyframe spacing, remux to CMAF and one HLS playlist
  in seconds. If it is WebM from a browser recording, re-encode one
  rendition at the source's size. This is what a phone upload in Docs
  or a recorded call needs first.
- **An adaptive ladder, slower.** Re-encode to three rungs (1080p, 720p,
  360p, capped at the source's height), CMAF, one multivariant playlist.
  Remuxing cannot make lower rungs; this always encodes. AV1 and DASH
  are one flag away and off.

Both products also write posters at three timestamps for video, and a
waveform JSON and duration for audio. Everything is served by stage 1
under one prefix-scoped capability or one private door, which is why
the capability is a path segment.

**The media worker.** A platform unit, `carlos-media.service`, on one box
per region that has media-enabled buckets. Jobs live where the scan
queue lives and for the same reason: under the app's own prefix,
`apps/<acct>/<app>/media-jobs/<id>.json`, one object per job, so app
deletion finds them and the name-claim gate sees them. **(codex 19)**

- **Submission** is a console door, `POST
  /a/<sqid>/apps/<app>/media/jobs`, reached from the app through a
  rastrillo helper with the app's route-scoped credential, and from
  `carlos media transcode <key>`. The door derives the source and
  destination scope itself; the app names a key, never a path. Delivered
  store credentials never gain the right to write job records.
  **(codex 18)**
- **Authority.** The worker reads the source through the media bucket
  policy and writes renditions under `derived/` through the same second
  statement stage 2 adds, on the bucket in its own region only.
- **Leases, not claims.** A worker takes a lease with an expiry and a
  fencing token; publication of a rendition set is atomic and carries
  the token, so an expired lease's late write is refused. Bounded
  retries, cancellation, a terminal failure state, and app deletion
  cancelling work and fencing late writes. **(codex 18)**
- **Completion** reaches the app as a once-timer filed through the
  schedule runner, which already delivers to instances across hosts,
  and as a result record the app can poll. **(codex 18)**
- **Limits from the first job**: admitted source size and duration,
  concurrent jobs per box, memory and scratch caps on the ffmpeg helper,
  and measurement of serving latency, I/O and CPU credit consumption
  under sustained encoding before any promise about co-location is
  made. **(codex 20)**

**Which box.** A `t4g.medium` has the same two burstable vCPUs as a
`t4g.small`; it is not a transcoding box. Version one runs the worker
on the Ireland medium with hard admission limits and the measurements
above, and the honest expectation is that the first tenant wanting
ladders moves it to a dedicated `c7g.large`. Encode throughput is the
first sustained bottleneck; host memory and scratch pressure fail
earlier if left unbounded, which is why the limits come first.
**(codex 20, decision 7)**

**Not in stage 3:** caption generation, DRM, per-viewer watermarking,
server-side ad insertion, live packaging. Caption files the app supplies
are just objects.

### Stage 4: real time

Meet's requirements, in the order Meet needs them. Stage 4a depends on
nothing above and starts when Paul says so. **(codex 27)**

**4a. STUN and TURN.** A STUN listener the platform runs is what lets a
WebRTC app connect across most home and mobile networks without an
egress exception; TURN is the same listener relaying, and it is what
turns "one call in ten cannot connect" into "calls connect". Both are
UDP. The capabilities spec's non-goal stands: UDP is not something an
app binds. The platform runs `carlos-relay.service` on every region
box, built on `pion/turn`, pure Go, in the same binary as the edge, a
§3 media service.

- **Ingress.** UDP 3478 and a relay allocation range (49152 to 65535)
  opened in the region security group and configured as the allocator's
  only range; TCP 3478 and TLS 5349 for networks that block UDP. The
  relay advertises the box's public Elastic IP. TURN over TLS on 443
  would need a second address on the box because 443 is the edge's;
  version one does not provide it and the docs say a 443-only network
  is the remaining case that fails. **(codex 15)**
- **Credentials, scoped.** No box holds a fleet-wide secret and no app
  holds another app's. Each region has a relay master key. At `carlos
  relay enable` the instance receives, sealed through `config.json`,
  one derived key per allowed region: `HKDF(region master, account,
  app)`, as `CARLOS_RELAY_KEYS` alongside `CARLOS_RELAY_URLS`. The app
  mints TURN REST credentials per call, `username =
  expiry:account:app`, `credential = HMAC(derived key, username)`, with
  a maximum life the platform sets (one hour). The relay re-derives the
  key from the username and its own region master, so verification is
  local, per-app, and a compromised box yields one region's master and
  nothing durable about any other. Rotation is a new region master and
  a re-render of every enabled app's config; disable removes the app
  from the derivation allow-list the relay syncs from route records.
  An issuance API returning short-lived credentials is the alternative
  if offline minting is ever the wrong trade. **(codex 13, decision 8)**
- **Policy and limits.** Peer permissions refuse loopback, link-local,
  RFC 1918, the VPC's ranges and the relay's own addresses. Allocations,
  allocation rate, bandwidth and lifetimes are bounded per app, per
  account and per box. Established allocations end when their
  credential expires or the app is disabled. These are operational
  limits in 4a; commercial quotas wait for measurement. **(codex 14)**
- **Placement.** `CARLOS_RELAY_URLS` lists the allowed regions with the
  instance's own first. The browser gathers candidates from all of them
  and ICE nominates a working pair by its own procedures; that is not a
  lowest-latency guarantee and the roadmap does not claim one.
  Client-aware relay selection is a separate later decision.
  **(codex 15)**
- **Metering.** Bytes received by the relay, bytes sent by it, and
  inter-region bytes are three meters, per app, because they are billed
  differently; the unit-economics spec gets the definitions. **(codex 26)**
- **Custody language.** A platform relay is not egress under ruling 6:
  the recipient is the operator the team already trusts with its pages.
  A third-party relay is egress, and under doctrine §8 which third
  party is the app's decision, never the team's.

**4b. SFU, recording, live streaming.** An SFU lifts the four-participant
cap, changes the privacy story from peer-to-peer to server-in-the-path,
and is where recording becomes possible. It is a media service,
`carlos-sfu.service`, with a bigger box behind it. Two ways to get one:
build a minimal SFU on `pion/webrtc`, or run LiveKit's open-source
server as a media service and front its API. That choice waits until 4a
has shipped and a tenant has asked for six people in a room. Recording
is the SFU writing per-track or composite files into the app's bucket
and filing a stage 3 single-rendition job, so a recorded call becomes a
playable asset with no new serving code. Live streaming to many viewers
is a **distinct long-running workload**: the SFU or a WHIP ingest feeds
a live packager, and LL-HLS needs partial segments, blocking playlist
reloads and delivery directives that an object reader does not supply,
so it is a named serving extension with its own latency contract, not
a reuse of stage 1 unchanged. **(codex 22, decision 9)**

**Signalling stays the app's.** Offers, answers and candidates ride the
app's own HTTP. §8 answers #113.

### Stage 5: what makes it usable from an app

Each of these is small and belongs in the plan of the stage that first
needs it. None of them is in stage 1's gate. **(codex 27)**

- **Direct browser uploads.** Apps already presign PUTs, but a browser
  cannot PUT to the bucket until the bucket has a CORS rule, and S3 CORS
  is bucket-wide with no prefix selector. `carlos media enable`
  therefore owns the bucket's CORS configuration for the app's
  hostnames, merging with nothing (a store with CORS already set is
  refused until the operator clears it), exposing `ETag` and the
  multipart headers, and removing it at disable. Multipart upload for
  anything over 100 MB is a rastrillo helper. **(codex 23)**
- **rastrillo helpers.** One package, `rastrillo/media`: a URL builder
  for the three doors, a capability signer that reads
  `CARLOS_MEDIA_SIGNING_KEY`, the private-check handler that answers the
  edge's subrequest from the app's grants, a presigned-upload helper
  with CORS-correct headers, a job filer, and a TURN credential minter.
  Docs' disabled "insert image" is the first consumer.
- **Accounting.** Bytes served and cached in stage 1 as one counter;
  transform seconds, transcode minutes and the three relay meters when
  their stages land; on the console's app page and in `carlos media
  status`. Quotas come after measurement, not before.
- **Scanning.** Nothing to hook: the sweep already tags what it finds,
  and the media grant carries the deny. The one addition is the verdict
  purge in stage 1.
- **Residency disclosure.** One paragraph on the media docs page and in
  `carlos media status` naming the allowed regions.
- **Docs page.** `docs/site/media.md`, and `docs/site/cli.md` headings for
  every new verb, because the docsite gate fails otherwise.

## 5. What apps might want that is deliberately not here

Named so nobody wonders whether it was forgotten.

- **Signed cookies** instead of path capabilities. Not needed while
  capabilities are prefix-scoped; revisit if a tenant needs a whole site
  of secret media.
- **A media-session cookie on the media host** for private media. Blocked
  by third-party cookie blocking on custom domains; the app-origin path
  in §2 is the answer.
- **Per-viewer watermarking or DRM.** Different product, different buyer.
- **AI on media**: captions, transcription, moderation, smart crop. Each
  is a model-provider egress under ruling 6 and a per-app opt-in there,
  not a platform primitive.
- **A platform upload door** through the edge. Writes never cross the
  data plane; uploads stay app-to-S3.
- **Peer-to-peer file transfer** over the relay. TURN would carry it, but
  it is an app protocol, not a platform one.
- **A GPU tier.** Nothing in stages 1 to 4 needs one on a fleet this size.

## 6. What must be true before an app can build on this

The review's last question was what an app hits in its first month. The
answers are all inside stage 1 and 5, and are the reason stage 1's gate
is a security gate, but they are worth listing plainly:

- a way to put a private image on a page that works on a custom domain
  in Safari (the app-origin door);
- a way to hand a video player one URL and have every segment load (the
  path capability);
- a way to replace an object and not serve the old bytes (ETag-bound
  cache, distributed purge);
- a way to know which regions hold copies (the media block);
- an upload that does not fail at the last byte of a phone video (CORS
  ownership, multipart helper);
- a helper package so none of the above is hand-rolled per app.

## 7. Decisions Paul is asked to make

Recommendations are stated; anything else is a cheap reversal now and an
expensive one after stage 1 ships.

1. **Private means ask-the-app, per request, never cached, served on the
   app's own origin under a reserved path.** The only reading that
   honours suite ruling 3 and the only delivery that reaches a session
   cookie on a custom domain. Recommended.
2. **Edge read is granted by bucket policy on the three media
   namespaces**, per allowed region host role, carrying the infected
   deny, attached and removed by a reconciled walk. Recommended over
   widening the host role fleet-wide.
3. **Ed25519 per app for capabilities**, public half in the route record,
   private half as env through sealed `config.json`, key id in the
   capability for rotation, seven-day maximum life. Recommended over a
   shared HMAC secret in the registry.
4. **Allowed regions are explicit in the media block and enforced** in
   the bucket policy and the handler; default is the regions the app's
   routes are placed in. Recommended over inheriting steering.
5. **The transform engine is chosen by a measured spike** among a Go
   wazero helper, `vips`, and a Rust helper, all as separate processes,
   bar set at one second for a WebP thumbnail with serving latency flat
   under concurrency on a `t4g.small`. Recommended to run before the
   stage 2 spec.
6. **Derivatives and renditions land in the tenant's bucket** under
   `derived/` in the source's namespace, counted as the tenant's
   storage, removed with their source. Recommended.
7. **The media worker starts on the Ireland `t4g.medium` behind hard
   admission limits**, with the stated expectation that ladders move it
   to a `c7g.large`. Recommended, as the cheapest honest start.
8. **Relay credentials are per-region HKDF-derived per app**, verified
   locally, no fleet-wide secret anywhere. Recommended over a shared
   account secret on every box and over an issuance API for version one.
9. **The SFU build-versus-host choice waits** until 4a has shipped and a
   tenant asks for a bigger room. Recommended.
10. **Native helpers are allowed under the §3 rule**, as separate
    processes only, with codec helpers and media services as distinct
    classes. Recommended.
11. **Order.** Stage 1 and stage 4a start independently. Stage 2 and the
    stage 3 single-rendition product follow stage 1. The ladder and
    stage 4b follow measurement. Recommended.

## 8. Answers to #112 and #113

**#112.** Direction A: the platform runs the relay. STUN and TURN are
stage 4a, an SFU is 4b, and 4a can start now. UDP ingress is something
the platform will carry, as a platform unit on the region boxes, never
as an app-bindable port. A platform relay is not egress; a third-party
one is.

One correction to Meet's interim plan: under doctrine §8 the recipient
of an egress is the app's decision, never the team's, so a settings
field where a team pastes any TURN URL is not admissible. What is
admissible until 4a ships is either no relay, with the disclosed floor
of calls that connect without one, or an app-named provider that a team
can switch on, disclosed in the README's first paragraph. Meet should
pick one of those two, not the free-text field. **(codex 12)**

**#113.** Confirmed as a standing constraint: no `Connection: Upgrade`
over a tunnel-backed host, and no app-visible placement signal or
placement constraint exists or is planned before extended CONNECT.
SSE plus POST for signalling is the right default, and its volume is
small enough that the socket's elegance buys nothing. When rastrillo
grows a WebSocket helper for presence, Meet can adopt it on cloud hosts
and keep SSE as the fallback, which it would need anyway.

## 9. What each stage must prove before the next starts

The gates are attacks failing, then playback working. **(codex 27)**

- **Stage 1**, on flagship: `/p/` of a private key is 404 cold and warm;
  a capability with the expiry edited, the scope widened past a `/`
  boundary, or the key id revoked is refused; a private fetch is refused
  the request after the app revokes the grant, on a warm cache; an
  object tagged infected is unreadable through media and its cached
  copy is gone within a purge round; a purge issued while a fill is in
  flight leaves no stale entry; an edge outside the allowed regions
  refuses to fill. Then: a public hit served from a second region's
  cache, an HLS playlist and its segments loading under one capability,
  and a 2 GB MP4 seeking in a browser through a `t4g.small` without the
  box paging.
- **Stage 2**: the spike's numbers, then 9,999 distinct transform URLs
  against a public object producing zero decodes, and one tenant's
  burst leaving another's thumbnails under a second.
- **Stage 3**: a 1080p H.264 phone recording of two minutes uploaded
  through Docs and playing in Safari as a single HLS rendition within
  thirty seconds, with serving latency on the same box flat; a WebM
  browser recording of the same length playable within three minutes;
  the ladder measured, not promised.
- **Stage 4a**: a Meet call between two symmetric-NAT networks connecting
  through the Ireland relay with a credential that expires in an hour;
  a credential minted for one app refused for another; a relay
  permission to a private address refused; the three meters moving on
  the account's usage line; a 443-only network failing the way the docs
  say it will.

## 10. Findings not accepted

- **Codex 12, the part asking for a doctrine amendment** to allow
  team-selected external relays. Not requested; the roadmap instead
  corrects Meet's interim plan to what §8 already allows.
- **Codex 15, TURN over TLS on 443.** Acknowledged as a real gap and
  documented as such; a second address per box is deferred until a
  tenant reports a 443-only network, because it changes the fleet's
  networking for every box to serve a case nobody has hit yet.

## 11. Amendments to existing specs

- `2026-08-10-object-storage-primitive-design.md:27`: reads may cross the
  data plane through `kind:media`; writes never do.
- `2026-08-03-app-capabilities-design.md:931`: UDP remains a non-goal
  for apps; the platform's own relay unit is the exception and is
  specified in stage 4a.
- `2026-08-11-unit-economics-design.md`: a media section, at stage 1
  for served bytes and at 4a for the three relay meters.
- `infra/modules/region-host/main.tf:6` header: residency by
  construction now has a named exception, the per-region media bucket
  policy, and the exception is itself region-scoped.
