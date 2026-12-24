# Edge image resizing: right-sized images from every edge

**Date:** 2026-11-10, revision 5 (after three Astra spec rounds, a builder read, three Astra plan rounds and Paul's ruling R3, §18)
**Status:** approved by Paul 2026-11-10 (revision 4); revision 5 applies his ruling **(R3)** of the same day. Paul's rulings are marked **(R1)**, **(R2)**, **(R3)**.
Everything marked **(my call)** a reviewer or the plan may overturn cheaply.

Builds on the edge asset cache (`2026-10-24-edge-asset-cache-design.md`,
live and armed on every dev and flagship box since 2026-10-26) and replaces
stage 2 of the media roadmap (`2026-09-07-media-platform-roadmap-design.md`
§6, "Stage 2: image transforms") where §16 says so.

## 0. Intent

Apps on the flagship serve full-size originals and let the browser shrink
them. A social app on the flagship draws avatars at 24 to 56 CSS pixels
from uploads of up to 8 MiB. Every viewer downloads the original, and the
browser's one-step downscale makes the avatars look jagged (Paul,
2026-11-06 and 2026-11-10, with a screenshot).

Paul wants any app on CARLOS to be able to ask the edge for a resized copy
of one of its images, made once, cached on disk, and served to a visitor
whichever edge they reach (in v1 the boxes holding the app's route make and
keep the copies; other edges pass the request to them, **(R3)**), without the app running its own resizer and
without opening "a DDoS" (Paul, 2026-11-10). Two rulings follow from the
conversation:

- **(R1) The source is the app's own response.** The edge fetches the
  original from the app through the asset cache's fill path, resizes it,
  and caches the copy. It does not wait for media stage 1 (serving an app's
  store bucket). Paul chose this over the roadmap's bucket-only stage 2 on
  2026-11-10.
- **(R2) Two ways to ask.** Unsigned requests are limited to a small set of
  sizes the app's release declares, enough for URLs built in a browser.
  Requests signed with a per-app key may ask for anything within the
  platform's caps, so the app does not have to declare every size in
  advance. Paul chose "both" on 2026-11-10.
- **(R3) v1 resizes only on a box with the app's route.** `/.carlos/img/`
  is handled only by a box holding a local route row for the host: the
  home, plus replicas and pool members as the asset cache defines them.
  Every other edge sends the request to the home as an ordinary hop,
  exactly as today. Paul chose this narrower v1 on 2026-11-10, after the
  plan rounds found the far-edge source fill bypassing one serving gate
  after another (§18). Far-edge variant caching is a v2 note (§16).

Separately, Paul agreed that apps should keep durable files in object
storage rather than on a box's disk. That is its own piece of work and not
part of this design; nothing here depends on where the app keeps its
originals, only on the app serving them over HTTP.

## 1. Where things stand on `main` (32a59ad5)

- **The asset cache catches declared prefixes on every armed edge.** A
  release declares path prefixes (`assets.paths` in the release manifest,
  `carlos ship --assets`); the home box publishes them in its edges file;
  any armed edge serves caught `GET`/`HEAD` requests from its own disk,
  filling without the visitor's cookies (asset design §5.2) and keying by
  `(account, app, gen, host, path, raw query)` (§5.4). Disk is budgeted per
  box with a fair share per app (§7); purge is a new asset generation (§6).
  Code: `internal/edge/asset*.go`, `internal/assetcache`,
  `internal/host/assetpolicy.go`.
- **Unit-backed routes can catch.** Nothing in the publish rule
  (`internal/host/assetpolicy.go:311-376`) or the local catch
  (`internal/edge/assetcatch.go:271`) excludes `Backing == unit` or a
  named-unit stamp. The practical gate is `AssetGen`, which only the
  provision reconcile writes (`internal/provision/reconcile.go:1010-1014`).
  A provisioned row has one; a hand-added backed row with no record does not
  (`reconcile.go:806-807`) and never catches.
- **No image code anywhere.** No `image/*` import outside tests, no image
  library in `go.mod`. The build is CGO-free (`Makefile:26`).
  `carlos-edge.service` runs with `MemoryDenyWriteExecute=yes` (`:84`), so
  nothing that JIT-compiles can run inside the edge process.
- **A helper precedent exists.** `carlos-dbread@.service` is a
  socket-activated worker, one process per connection, that decodes tenant
  bytes as a `DynamicUser` with `PrivateNetwork`, `MemoryMax=512M`,
  `CPUQuota=100%`, `TasksMax=16`, `RuntimeMaxSec` (`carlos-dbread.socket`,
  `carlos-dbread@.service`, `internal/dbreads/limits.go:62-63`).
- **A per-app key precedent exists.** The relay derives a per-app key as
  HKDF(master, account‖app‖incarnation) (`internal/relay/keys.go:33-42`).
  The console seals it into the app's config bundle with
  `Binding{Account, App}` (`internal/console/relayenv.go`), which reaches
  exec instances (`<host>.config.env`, `internal/appconfig/syncexec.go`) and
  unit and named-unit tenants (`/etc/carlos/apps/<host>.env`,
  `internal/appconfig/sync.go`, `dropin.go`). The verifier holds only the
  masters and derives each app's key itself (`internal/relay/serve.go:34`).
  That needs a master on the verifier; §5 avoids one, because every box
  already holds `CARLOS_SECRETS_KEY`, the private half of the deployment's
  sealed-config key (`internal/appconfig/crypto.go:17-21`).
- **`/.carlos/` is the edge's own URL space** (the gate at
  `internal/edge/edge.go:2305`, the demo banner, the burst notice, HA drain).
- **Usage at the edge is requests and bytes only**
  (`internal/edge/usagemeter.go`). Work units elsewhere are separate meters
  (`scan_objects`, `scan_bytes`, `internal/usage/usage.go:39-43`).

## 2. Goals, non-goals, anti-goals

**Goals**

- G1. A page asks for one of the app's images at a size through a URL and
  gets a resized, re-encoded, metadata-free copy.
- G2. Each copy is made once per box that holds the app's route, then
  served from disk like any asset hit: no request to the app, no wake. A
  visitor on another edge reaches it over the ordinary backhaul **(R3)**.
- G3. Unsigned use needs one short declaration in the release. Signed use
  needs nothing beyond the app's key.
- G4. Only the app can make an edge do work outside its declared set, and
  per-box and per-app limits bound what even the app can make it do.
- G5. The format follows what the browser accepts: AVIF, WebP or JPEG.
- G6. The work is metered per app.

**Non-goals (v1)**

- Store-bucket sources (media stage 1), private or secret images.
- Video, audio, PDF pages, or any non-image transform.
- Smart crop, face detection, watermarks, filters, SVG rasterisation,
  animated output, upscaling.
- Expiring signed URLs.
- Pushing variants at deploy time. Pull-through only.
- A third-party image service or CDN (media roadmap §0).

**Anti-goals** (failure even if everything else works)

- An anonymous visitor makes a box decode or encode anything the app did
  not allow.
- One app's resizing slows another app's pages on the same box.
- A served copy keeps the original's EXIF, GPS or other metadata.
- A crafted image (decompression bomb, malformed file) crashes or stalls an
  edge.
- A response meant for one visitor is resized and served to another. The
  asset cache's cookie-free fill already rules this out; nothing here may
  weaken it.

## 3. The URL

    /.carlos/img/<options>/<source path>[?<source query>]

For example:

    /.carlos/img/w=80,h=80,fit=cover/media/3f9c2a…e1?mime=image/jpeg

**Options** are comma-separated `key=value` pairs, in this order, each at
most once:

| Key | Values | Default |
|---|---|---|
| `w` | integer 1 to 4096 | none |
| `h` | integer 1 to 4096 | none |
| `fit` | `inside`, `cover` | `inside` |
| `q` | integer 1 to 100 | per format (§7) |
| `f` | `auto`, `avif`, `webp`, `jpeg`, `png` | `auto` |
| `s` | signature (§5) | none |

At least one of `w` and `h` is required. A default spelled out (`fit=inside`,
`f=auto`), a key out of order, a repeated key, an unknown key, a leading
zero or any other spelling that is not the canonical form is refused with
400. So one variant has exactly one URL, and a signature covers exactly
one string. **(my call)**

**The source** is the rest of the path, starting with `/`, plus the raw
query. It must be canonical by the asset cache's rule (asset design §5.1:
empty `RawPath`, equal to its own `path.Clean`) and start with a prefix the
host publishes in `assets.paths`. The source query is kept byte for byte;
it is part of the source's identity, exactly as in an asset key.

**Why a path under `/.carlos/` and not a query parameter on the original
URL.** A parameter on the original URL would be forwarded to the app on
every miss and mix with the app's own parameters. A `/.carlos/` path is the
edge's own space: it is never forwarded to the app (§6, step 1), it is
same-origin with the page on every one of the app's hostnames including
custom domains, and it needs no CORS. It is the shape other edges use too
(`/cdn-cgi/image/…`). **(my call)**

## 4. Unsigned requests: the declared sizes

The release manifest's `assets` block gains an optional `sizes` list:

    "assets": {"paths": ["/media/"], "sizes": [48, 80, 112, 160]}

- `carlos ship --image-sizes 48,80,112,160` and `carlos deploy
  --image-sizes …` write it; `--no-image-sizes` ships none. The
  `.carlos/config` project defaults gain `"imageSizes": [48, 80, 112, 160]`,
  with the same precedence as the `assets` list (asset design §3.1). The
  console's ship door checks the grammar itself.
- Grammar: 1 to 8 integers, each 16 to 4096, no duplicates. `sizes` without
  `paths` is refused at ship: there is nothing to resize.
- The home reads the sizes from its served builds' manifests, as the union
  over the installed and serving builds (asset design §4.1), exactly as it
  reads `paths`. Nothing about sizes is published in the edges file
  **(R3)**.

An unsigned request is allowed only when **all** hold:

- `w` is absent or in `sizes`;
- `h` is absent, or in `sizes` and equal to `w` (a square, the avatar case);
- `q` is absent and `f` is absent (format comes from `Accept`).

`fit` is free. So the unsigned variants of one source number at most
`|sizes| × 2 (h absent or square) × 2 fits × 3 formats`, 96 for eight
sizes, plus the `h`-only forms. That bound is what makes an unsigned URL
safe to build in a browser. **(my call)**

Anything else without a valid signature is refused with 403 before the
source is fetched or decoded. A host whose serving builds declare no
`sizes` allows no unsigned requests at all.

## 5. Signed requests

**The key.** An app may have an image key: 32 random bytes and a random
key id (`kid`, 8 lowercase base32 characters), both drawn by the console
with `crypto/rand`. The app gets them as one value,
`CARLOS_IMAGE_KEY=<kid>.<base64url key>`, in its config bundle, sealed with
`Binding{Account, App}` like any config secret
(`internal/appconfig/crypto.go`). It therefore reaches exec instances and
unit and named-unit tenants through today's config delivery, and the app
picks it up on its next restart. Because the `kid` travels with the key, a
signer always has everything it needs, after any rotation **(astra R2-1)**.

**Where the key state lives** **(astra R2-2)**. The console's own app state
is authoritative: per app, at most two entries, current and previous, each
`{kid, sealed}`, where `sealed` is the key sealed to the deployment's
config key (`CARLOS_SECRETS_PUBKEY`, the same envelope and binding as
sealed config). Every change writes this state first, then fans it out to
every instance record of the app, the way an asset purge writes the
generation (asset design §6). Key changes and instance creation take the
same per-app lock: a mint, rotation or delete holds it from writing the
app state through its fan-out, and instance creation holds it while it
reads the app's key state **and** publishes the new record, not earlier at
`internal/console/apiinstances.go:2186` where the asset generation is
initialised **(astra R3 on R2-2)**. So no record can be published from
state older than the latest completed change. A fan-out still ends by
listing the app's records again as a check. The CLI reports per instance
which writes succeeded and retries the rest, as the asset purge does. A
test interleaves creation with rotation at each step.

**How the home learns it, with no new secret on any box** **(astra 2;
builder 2; R3)**. The entries flow record → route row like `AssetGen`, as
an additive `image_keys` column. Nothing is published in the edges file:
only a box with the route row handles `/.carlos/img/` (§6). Every box
already holds `CARLOS_SECRETS_KEY` to open sealed config, so the box opens
an envelope when it first sees it and keeps the key in memory under
`(account, app, kid, sha256(envelope))`. A key is used only for a host
whose current route row contains that exact envelope; anything else is a
miss and a fresh open **(astra R2-P1)**. No per-app read, no new polling, no
master to install or rotate. Anyone who could open these envelopes can
already open every app's sealed config, so this adds no new exposure.

Because keys and `kid`s are random, not derived or counted, a deleted and
recreated app never gets an old key back: its records hold no entry until
a key is minted, and the new key shares nothing with the old one.
Signatures made for the old app fail on the new one, including under the
previous-key grace, on boxes that have been running throughout
**(astra 2, R2-P1)**.

- **Opt-in, not backfilled.** `carlos images key <app>` mints the first key.
  Nothing is minted at release: a new config value for every app would
  restart every unit tenant at once (the 2026-11-03 wake-storm lesson).
  **(my call)**
- **Rotation.** `carlos images rotate-key <app>` mints a new key and `kid`,
  makes the current entry the previous one, and writes the app's config and
  records as above. URLs already in pages and databases keep working
  through one rotation; rotating twice retires the oldest.
- **Delete.** `carlos images key <app> --delete` removes both entries and
  the config value. Signed URLs stop working within about a minute on
  every box holding the route that can read the bucket, and within an hour
  on one that cannot, because it stops catching the host at the freshness
  bound (asset design §4.2, §6). The same two bounds apply to a key
  retired by rotation. A test deletes a key while the home's record reads
  fail **(astra R3-2)**. Delete is idempotent: with no key left it still
  clears the config value and every record.
- **Owned config environments (R3 P2-2).** An owned environment's bundle
  takes nothing from the default bundle
  (`internal/appconfig/environments.go`), so an instance bound to one
  would never receive `CARLOS_IMAGE_KEY`. v1 refuses to mint or rotate a
  key for an app with any instance bound to an owned environment, before
  changing anything, and names those instances. It refuses the same way
  for an app on a fleet with its own secrets key, whose boxes may not hold
  the deployment key the record entries are sealed to.

**The signature.**

    s = <kid> "." base64url_nopad( HMAC-SHA256(key,
          "carlos-img-v1" 0x0A <options without s> 0x0A
          <source path> 0x0A <raw source query>)[:16] )

None of the three fields can contain a newline (§3's grammar, a canonical
path, a raw query). The signature is not bound to the hostname, so a
signed path works on every hostname of the app; it is bound to the app by
the key. No expiry in v1. The docs ship the recipe in Go and JavaScript
with shared test vectors.

A valid signature allows any options in §3's ranges. The caps in §9 still
apply.

## 6. Serving a resize request

On an armed box that holds a local route row for the host (the home, or a
replica or pool member as the asset cache defines them), in the same place
the local asset catch runs (asset design §5.1), after the edge's existing
request protection, rate limits and plan throttle. Any other edge, armed
or not, has no image handler: the request takes the ordinary backhaul to
the home, exactly as today, through every existing gate on both boxes,
and is metered as hops are metered today **(R3)**. A box that is not armed
handles nothing, and the request reaches the app as today.

1. **Parse and authorise.** The path starts with `/.carlos/img/`. The host
   must be catching under every asset rule (gates, import gates, path rows,
   pools, the one-hour freshness bound; asset design §3.3, §4.2), and the
   policy's owner and generation must match the route the box serves the
   request with, else 404 (or 503 `busy` while the two snapshots
   disagree). Then options (400 if
   not canonical), source (404 if not under a published prefix), and
   authorisation (§4 or §5, else 403). Methods other than `GET` and `HEAD`
   get 405. Nothing under `/.carlos/img/` is ever forwarded to the app as
   a visitor request.
2. **Look up the variant.** The variant key is the source's asset key plus
   the canonical options without `s`, the **format class** and the engine
   version. The format class is computable before anything is decoded
   **(astra R2-3)**: an explicit `f` is its own class; `f=auto` resolves
   from `Accept` alone to `avif`, `webp` or `legacy`. `legacy` means "JPEG,
   or PNG if the source has transparency"; the admitted helper decides
   which and reports the actual media type, which the entry stores. A hit
   is answered like an asset hit (asset design §5.5), with
   `Carlos-Cache: hit`.
3. **Acquire the source** (below). Its response must be storable by the
   asset rules (200, a cacheable lifetime, no `Set-Cookie`, not HTML, at
   most 32 MiB) and still fresh when the transform starts. Otherwise the
   request is refused with 422 and `Carlos-Image: source-not-cacheable`, so
   a developer sees why. Sources need an explicit `Cache-Control` lifetime;
   the docs say so and the edge applies no default **(builder 4)**.
4. **Check eligibility without decoding** **(astra 1, 7)**. The edge reads
   only the source's `Cache-Control` and its first 64 bytes (magic number),
   and starts no helper for either:
   - `Cache-Control: no-transform` is refused with 422 and
     `Carlos-Image: no-transform`, on cached and signed requests alike.
   - A JPEG, PNG or WebP signature (plus any input format the engine adds,
     §8) goes on to step 5.
   - Anything else (SVG, GIF, unknown) is served as the source bytes
     unchanged, as an asset hit would be, with
     `Carlos-Image: passthrough`. The metadata guarantee (§7) covers
     resized output only, and the docs say passthrough bytes are the app's
     own.
5. **Admit, then transform** **(astra 1)**. Under single-flight per variant
   key (32 waiters, 10 s each, as for asset fills), the request takes a
   slot under §9's admission **before any helper starts**, and holds it
   until the helper process has exited. Everything that parses pixels
   happens inside that one job: dimension checks, animation detection,
   decode, resize, encode. The helper answers one of:
   - `resized`, with the output (step 6);
   - `passthrough` for an animated WebP: the edge serves the source bytes
     as in step 4;
   - `too-large` (over 40 megapixels or 16384 pixels a side, read from the
     header before decoding): 422 and `Carlos-Image: too-large`;
   - `invalid`, or the helper failed or hit a limit: 422 and
     `Carlos-Image: invalid`.

   If no slot is free within 2 s, or the app is over its rate (§9), the
   answer is **503 with `Retry-After: 2`, `Cache-Control: no-store` and
   `Carlos-Image: busy`**. The edge never serves the untouched source of a
   resizable image in place of a resized one: that would leak the metadata
   §7 strips, and it would give the source's bytes a lifetime the edge
   chose **(astra 3, 6)**. A busy edge shows a missing image briefly
   rather than a leaky one.
6. **Store and answer.** The helper's output is read through a bounded
   reader (§8) into a reservation taken before the first output byte
   (asset design §7) **(astra 5)**. The variant is stored in the asset
   cache under the app's share. Its absolute expiry is the source entry's
   expiry, and its `Age` is computed from it, so it can never be fresher
   than the bytes it was made from **(astra 6)**. It keeps the source's
   end-to-end headers (asset design §5.4) except `Content-Type`,
   `Content-Length`, `ETag`, `Last-Modified` and `Content-Disposition`,
   which describe the new bytes, gets a strong `ETag` from its sha256, and
   adds `Vary: Accept` when `f` was `auto`. Answered with
   `Carlos-Cache: miss` and `Carlos-Image: resized`.

**Acquiring the source** **(R3)**. Only the visitor's response is metered
(§10). Fetching the source is internal work and is never metered on its
own:

- **From this box's asset cache.** A stored, fresh source entry is read
  directly. Nothing is metered for the read.
- **Otherwise from the app**, exactly as an asset fill (asset design §5.2,
  no cookies, no client headers), into the asset cache, and not metered.

There is no far-edge source fill, no signed fill protocol for images and
no rollback fence: an edge without the route never transforms, so a home
rolled back below this release simply answers the ordinary hop as today.
Revision 4's `carlos-image-source-v1` fill, its 409, its acknowledgement
and the disarm-window fence are removed **(R3)**.

**The home's response crosses the backhaul intact** **(R3 P2-4)**. A far
edge passes a verified home's `Carlos-Image` header to the visitor, so the
diagnostics reach a visitor on any edge. The app's own `Carlos-Image` is
stripped wherever the edge passes an app's response through (proxied,
cached, page-cached or filled), so a `Carlos-Image` that arrives over a
verified hop was set by the home edge itself. (A home on an older release
has no image handler and does not strip it; the value is then only the
app's own claim about its own response.)

**Each box with the route makes its own copies** from its own copy of the
source. With the app as the source there is no bucket to write to. The
cost is at most one transform per variant per box that holds the route.
**(my call; R3)**

`HEAD` runs as `GET` and discards the body. Conditional requests and
`Range` are answered from a stored variant exactly as for an asset.

## 7. What a transform does

- Decodes the source, applies its EXIF orientation, then drops **all**
  metadata: EXIF, XMP, IPTC, comments. Every `resized` response is
  metadata-free; nothing else under `/.carlos/img/` claims to be
  (`passthrough` serves the app's own bytes, refusals carry no image).
- Colour must not visibly shift. Converting to sRGB and dropping the
  profile is acceptable; the spike (§8) picks the engine's way.
- Resizes with a high-quality filter (Lanczos or Catmull-Rom). Never
  upscales: `w` and `h` are clamped to the source's size, keeping the
  aspect ratio.
- `fit=inside`: the result fits within `w` × `h` (or the one given).
  `fit=cover`: the result fills `w` × `h` exactly, cropped from the centre;
  it needs both `w` and `h`, and `fit=cover` with only one is refused with
  400, since it would equal `inside` under a second URL **(builder 6)**.
- `Accept` is parsed as media ranges with quality values (RFC 9110
  §12.4.2, §12.5.1), across every `Accept` header line, the way the edge
  already parses `Accept-Encoding` (`internal/edge/compress.go:26`). A
  format is **acceptable** when its most specific matching range
  (`image/avif`, else `image/*`, else `*/*`) has a quality above zero; a
  missing `Accept` accepts everything. `image/avif;q=0` therefore rules
  AVIF out even when `image/*` is present **(astra R3-1)**. The same
  decision gives the format class for lookup (§6 step 2) and the helper's
  output. Tests cover explicit exclusions, wildcards and multiple header
  lines.
- `f=auto` picks AVIF when AVIF is acceptable and the engine met the
  spike's AVIF bar, else WebP when WebP is acceptable, else
  the `legacy` class: JPEG, or PNG when the source has transparency (the
  helper decides, §6 step 2). An explicit `f` ignores `Accept`. JPEG output
  from a transparent source (explicit `f=jpeg`) is flattened onto white.
- Default qualities are the engine's call, written down in the spike
  report (around WebP 80, AVIF 50, JPEG 82).

## 8. The engine and where it runs

**A separate process.** The edge never parses pixels itself: a crash, a
runaway allocation or a decoder bug must cost one job, not the edge. The
helper is a socket-activated, per-job unit modelled on `carlos-dbread@`:
`DynamicUser`, `PrivateNetwork`, no writable paths, `MemoryMax=512M`,
`CPUQuota=100%`, a small `TasksMax`, `Nice=10`, and a 10 s run limit. The
socket's `MaxConnections` equals the slot count, as a second fence behind
the edge's own admission (§9) **(astra 1)**. The media roadmap's §3 rule
(codec helpers transform bytes and nothing else) holds.

**The wire** **(astra 5)**. The edge writes a length-prefixed request
(canonical options, format class, source length) followed by the
source bytes. The helper answers a length-prefixed header (`resized`,
`passthrough`, `too-large` or `invalid`, plus the output's media type and
byte length) and then the output. The edge refuses, before reading the
body, a declared length over the output cap (16 MiB) or over the
reservation it can take; it stops reading at the declared length and
aborts on any byte past it, on a short read, or at the 10 s deadline. On
every abort it closes the socket (systemd ends the job), deletes the
partial file, releases the reservation and answers `invalid`. A test
helper that lies about its length, overruns it, stalls, and exits early
covers each path.

**Chosen by a spike, as the plan's first task** (roadmap ruling 5;
**builder 1**). The plan's task 0 is the spike and is a gate: everything
else (parser, signature, admission, the wire, variant keys, source fills)
is built engine-neutral against a stub helper, and only the engine task
waits on the report. The candidates stay the roadmap's:

1. Go, with wazero-hosted `libwebp`, `libavif` and `jpegli` (the
   `gen2brain/*` packages). CGO-free, ships inside the `carlos` binary;
   needs `MemoryDenyWriteExecute` off for the helper unit only, or
   wazero's interpreter.
2. `vips` as a fetched helper binary.
3. A Rust helper (`image` and `ravif`, or linking libvips).

The spike runs on a dev box of the smallest flagship size (`t4g.small`)
while it serves. It measures a 4000×3000 JPEG to 800-wide WebP and AVIF,
and a 1000×1000 JPEG to 80×80 WebP (the avatar case): per-job latency,
peak memory, throughput at the slot count of §9, behaviour on a
malformed-file corpus, and the edge's own p99 while it runs. The bar: WebP
under a second for the large case with edge p99 flat. AVIF is measured
separately; if it misses, `f=auto` never picks AVIF in v1. Of the
candidates that clear the bar, the one with the least to operate wins,
and the cross-compile gate (darwin and windows builds of `carlos`) must
still pass. The engine's version string is part of every variant key, so
an upgrade remakes variants lazily.

**Picked, 2026-12-14 (Paul):** candidate 3, the Rust helper, as an optional
part of a deployment: "Not all CARLOS deployments will need or want this."
`carlos` pins the program by its digest and does not contain it. Only a box
whose `host.env` asks for image resizing fetches it. The bar above is
measured on the first dev box that is armed, and AVIF stays on only if it
passes there.

## 9. Limits

Every bound below applies to signed requests too. Admission (slots and
buckets) is taken before any helper starts, for every helper job.

- **Before any work:** an unsigned request outside the declared set, or a
  bad signature, is refused before the source is fetched or read.
- **Per box:** `CARLOS_IMAGE_SLOTS` concurrent helper jobs, default half
  the vCPUs, at least 1 (1 on a `t4g.small`). At most 64 requests wait for
  a slot across the box; over that, 503 at once.
- **Per app:** when anyone else is waiting, an app holds at most half the
  slots (at least 1). Among one app's waiters, signed requests go first.
- **Per app, two buckets per box** **(builder 3)**: unsigned requests draw
  from one (default 2 jobs a second, burst 10), signed requests from
  another (default 5 a second, burst 20). Anonymous traffic across many
  source URLs can empty the unsigned bucket, never the signed one. Over a
  bucket: 503 as in §6 step 5.

  *2026-12-23 (discussion #2139):* these numbers are defaults a box can
  change. `CARLOS_IMAGE_RATE_UNSIGNED` and `CARLOS_IMAGE_RATE_SIGNED` in
  `host.env` are each `<jobs a second>/<burst>`, for example `20/60`: whole
  numbers from 1 to 1000, the burst at least the rate. One that cannot be
  read is logged when image resizing arms, and its default is used. A change
  takes a restart. The slots, the 64 waiting requests, the 2 s wait and the
  half share do not follow them. At most 32 of the 64 waiting requests may
  be one app's, whoever else waits, and one more of that app's is told busy
  at once. So a box with raised rates still has waiting places for its other
  apps.
- **Per job:** source at most 32 MiB and 40 megapixels, output at most
  4096 pixels a side and 16 MiB, 10 s, 512 MiB.
- **Disk:** variants count against the app's asset-cache share and are
  evicted with its other entries (asset design §7).

So the worst an anonymous visitor can do is spend the app's unsigned
bucket on one box at a time, each variant made once per box that holds the
route, and the
worst an app (or a leaked key) can do is spend its own share of slots and
disk. A refused or busy request costs a parse and a lookup.

## 10. Usage

- Every visitor response under `/.carlos/img/` (resized, hit, passthrough,
  refusal, busy) is metered once as the app's request and the bytes sent.
  A box with the route meters what it answers; a request that came over
  the ordinary backhaul is metered at the home as a hop, and the far edge
  does not meter it, exactly as for any backhauled request today
  **(R3)**. Source fills are internal and never metered on their own (§6)
  **(astra 4)**.
- Two new meters per app: `image_transforms` (helper jobs) and
  `image_transform_ms` (helper wall time). Prices and plan caps for them are
  not part of this design.

## 11. Purge and status

- `carlos assets purge <app>` already draws a new asset generation; variants
  are keyed under it, so they go with their sources. There is no separate
  image purge.
- `carlos assets status <app>` also prints the declared sizes of the
  serving builds and, per instance, the image key ids its record carries
  (or "no key"), which its home converges to.

## 12. CLI, console and docs

- `carlos ship` and `carlos deploy`: `--image-sizes`, `--no-image-sizes`;
  `.carlos/config` `imageSizes`.
- `carlos images key <app>` (and `--delete`), `carlos images rotate-key
  <app>`, each with a console door beside the asset purge door.
- `carlos images url <app> <source path> --w 80 [--h 80] [--fit cover]
  [--q …] [--f …]` prints the URL, signed when `CARLOS_IMAGE_KEY` is in the
  environment. For testing and docs; apps sign in their own code.
- A `docs/site` page, "Resizing images": the URL, the unsigned sizes, an
  avatar and a `srcset` example, the signing recipe in Go and JavaScript
  with test vectors, that sources need an explicit `Cache-Control`
  lifetime, the limits, and every `Carlos-Image` value.
- Every user-facing string goes through copy review before it is written.

## 13. Provider boundary

All core. Nothing here calls a cloud API. The full path (fill, transform,
hit, purge) runs in tests against `DirStore` with no AWS configuration. The
helper's engine is a dependency of the box image or the binary, not of a
provider.

## 14. Rollout

- **Named-unit asset generations first, if needed** **(builder 5)**. The
  plan's first look is whether named-unit routes on the flagship have an
  asset generation and catch (§1). If they do not, giving them one is a
  separate, earlier branch and release, because it changes every
  named-unit route's asset behaviour, not only image users', and touches
  `internal/provision`.
- **Arming.** `CARLOS_IMAGE_RESIZE=1` in `host.env`, only on a box with
  `CARLOS_ASSET_CACHE=1`, and only when the box's helper socket answers.
  Arming changes only how the box answers `/.carlos/img/` for routes it
  holds; nothing is published. Every far edge, armed or not, backhauls the
  request to the home as today **(R3)**. Every mixed-fleet combination is
  today's behaviour or the new one; a far edge on an older release does
  not know the `Carlos-Image` header and passes it through unchanged.
- **Order.** Release dormant; roll dev boxes, dev console, check, flagship
  boxes, flagship console. Arm a dev test app's home box, run the
  acceptance gate (§15) through it and through a far dev box, then the
  rest of dev. On flagship:
  the console box first (it homes most apps), then one small box to watch
  CPU and disk, then the rest one at a time.
- **Census.** Touching `internal/provision` and `internal/host` likely needs
  a plan14 overlay; the plan names which units.

## 15. Testing and the acceptance gate

- **Parser and signature:** a table of canonical and non-canonical option
  strings (including one-sided `fit=cover`); the same signature vectors
  pass in Go and JavaScript; current, previous and retired keys; a
  deleted and recreated app refuses every signature made for the old one,
  current or previous key, on a box running throughout; a signer that
  reads `CARLOS_IMAGE_KEY` after a rotation signs valid URLs; an instance
  created after a mint, after a rotation and during one publishes the same
  keys as the others.
- **Admission:** concurrent requests for malformed, passthrough and
  resizable sources never run more helper jobs than the slot count, and
  the waiting queue never exceeds its cap.
- **Abuse:** 10,000 distinct unsigned option strings against one source
  start zero helper jobs. Declared sizes across 10,000 distinct source
  URLs never empty the app's signed bucket. 10,000 distinct signed
  variants from one app at full speed leave a second app's page p99 on the
  same box within 10% of its baseline, and answer 503 once over the app's
  bucket.
- **Helper:** a malformed-file corpus, a decompression bomb, a file with
  EXIF GPS (absent from every `resized` output, and never served on the
  busy path), every EXIF orientation, transparency, an animated GIF and an
  animated WebP (passthrough), a job killed at its time and memory limits,
  and a test helper that overstates, overruns, stalls on and cuts short its
  output.
- **Integration** (in-process, `DirStore`): the home, and an unarmed and
  an armed far edge backhauling to it; a source that is not cacheable,
  carries `Set-Cookie`, or says `no-transform` is refused, cached or not;
  purge drops variants; variant expiry and `Age` follow the source,
  including a source that expires while waiting for a slot; `Vary: Accept`
  and per-format keys; through either far edge the home's response
  arrives with its `Carlos-Image` header intact, the request is metered
  once, at the home, as a hop, and the home's request protection blocks
  `/.carlos/img/w=80/media/.env`; an app's own `Carlos-Image` never
  reaches a visitor.
- **Dev acceptance:** a test app serving a 4000×3000 JPEG and a 1000×1000
  avatar under a declared prefix, through its home and through a far edge
  (over the ordinary backhaul): unsigned
  declared sizes, a signed odd size, a refused undeclared size, AVIF, WebP
  and JPEG by `Accept`, passthrough, purge, key rotation. And one
  **named-unit route** resizing through its home and a far edge.

## 16. Relation to the media roadmap

This replaces the roadmap's stage 2 in three places: the source is the
app's response, not the store bucket **(R1)**; free-form options are
allowed when signed, where the roadmap refused them everywhere (codex 5)
**(R2)**; and derivatives stay in the cache of each box holding the route
instead of being written back to the bucket **(R3)**. It keeps the roadmap's abuse-first stance,
metadata stripping, the engine spike and its bar, single-flight,
per-tenant fairness, the pixel caps and the 503 when busy.

**v2 note (R3):** far-edge variant caching (a far edge keeping the home's
resized copies, or making its own from a filled source) is left for a
later design. It must run every serving gate the home runs for the same
request, request protection included, before any cache read or fill.

When stage 1 lands, store objects become a second source for the same URL
family on `kind:media` hostnames, with the same engine, limits and
signatures; derivatives may then be written back to the bucket as the
roadmap describes.

## 17. Rulings and calls

**Paul, 2026-11-10:** R1 (source is the app's response through the asset
cache), R2 (unsigned declared sizes plus signed free options), R3 (v1
resizes only on a box with the app's route row; other edges backhaul
the request as an ordinary hop; no far-edge fill, fence or publication).

**My calls**, each marked where it appears: canonical options only (§3); the
`/.carlos/img/` URL shape (§3); the unsigned allowance shape (§4); random
per-app keys sealed through records rather than a derived master, opt-in,
with one-rotation grace (§5); 503 rather than any untouched source when
busy (§6); each box holding the route transforms for itself (§6); separate unsigned and
signed buckets and the default limits (§9); named-unit asset generations
as a separate earlier slice if missing (§14).

## 18. Review log

- **Revision 1 → 2.** Astra (GPT-6, `CODEX-FINDINGS-IMAGE-RESIZE.md`,
  verdict revise) and a builder read. All seven Astra findings accepted:
  1 admission before any helper, eligibility without decoding (§6, §8,
  §9); 2 random keys, so recreation never restores one (§5); 3 and 6 no
  untouched source on the busy path, expiry and `Age` from the source
  (§6); 4 source fills internal, 409 not a metered hop, one meter per
  visitor response (§6, §10); 5 framed, bounded helper output with a
  reservation (§6, §8); 7 `no-transform` honoured (§6). Builder questions
  settled: 1 spike is plan task 0 behind a stub helper (§8); 2 no new
  master (§5); 3 separate unsigned bucket (§9); 4 docs, no default
  lifetime (§6, §12); 5 separate earlier slice (§14); 6 one-sided cover
  refused (§7).
- **Revision 2 → 3.** Astra round 2 (`CODEX-FINDINGS-IMAGE-RESIZE-R2.md`,
  verdict revise): round-1 findings 1, 3, 5, 6, 7 resolved; 2 and 4 partly.
  All accepted: R2-P1 on finding 2, keys cached under owner, `kid` and
  envelope hash, `kid` random (§5); R2-P1 on finding 4, a disarm-before-
  rollback fence in the roll path plus an unmetered-503 backstop (§6);
  R2-1 `kid` delivered with the key in one value (§5); R2-2 app-level key
  state copied at instance creation, fan-out re-lists (§5); R2-3 format
  class computable before decoding, `legacy` resolved by the helper (§6,
  §7, §8).
- **Revision 3 → 4, after the last round.** Astra round 3
  (`CODEX-FINDINGS-IMAGE-RESIZE-R3.md`, verdict revise): every earlier
  finding resolved except the far-fill billing family (R1-4, carried) and
  the instance-creation race (R2-2). Both accepted. The billing family had
  run three rounds, so it is closed by refusing up front: no rollback below
  protocol support until a disarm has outlived the whole stale window,
  enforced in the roll verb (§6). The race is closed by one per-app lock
  across key changes and record publication (§5). New R3-1 (`Accept`
  quality values) and R3-2 (honest revocation bounds) accepted (§7, §5).
  No round 4, under the three-round limit.
- **Plan rounds 1 to 3, then revision 5.** Astra reviewed the two
  implementation plans over three rounds (`docs/superpowers/plans/
  CODEX-FINDINGS-IMAGE-RESIZE-PLANS.md`, `-R2.md`, `-R3.md`): 9 P1s and 3
  P2s, then 2 P1s and 3 P2s, then 1 P1 and 3 P2s. Rounds 2 and 3 each
  found the early dispatch of the far-edge source fill at the home missing
  a serving gate (tenant admission and name authority, then request
  protection): two rounds in one fault family. Under the round limit Paul
  chose option A on 2026-11-10, **(R3)**: only a box with the local route
  row resizes; every other edge sends the request as an ordinary hop
  through every existing gate. That removes the source fill, its 409 and
  acknowledgement, the rollback fence and disarm window, and the
  edges-file `img`, `sizes` and `imageKeys` publication. Round 3's P2s are
  folded in: owned config environments are refused at mint and rotation
  (§5), and the home's `Carlos-Image` crosses the backhaul intact while
  the app's own is stripped (§6). No further plan rounds; the build's
  per-task reviews check what follows.
