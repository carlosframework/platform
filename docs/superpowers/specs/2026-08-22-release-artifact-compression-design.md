# Release artifact compression — design

**Date:** 2026-08-22
**Status:** DRAFT — not yet reviewed by Paul. Three decisions marked
**PAUL'S CALL** in §11 are his, not this document's.
**Scope:** `kind: binary` release artifacts only. No implementation in this
branch.

## 1. Problem

Release artifacts are uploaded and stored raw. Verified against a real
production release (`apps/bdn/hello/releases/0.1.0-2/linux-arm64`):
`ContentEncoding: null`, **22,359,006 bytes**.

A member iterating on a small app re-uploads all 22MB on every `carlos ship`.
On a domestic uplink that is the single largest term in their deploy loop —
larger than the build, larger than promote, larger than convergence (which
has been seconds since main `1fba18f`). It is also 22MB of egress the
platform pays for a second time on every customer-fleet adoption, because a
bucketless fleet box fetches its artifact through the edge's store door
(`internal/edge/storedoor.go`), not from S3 directly.

Measured on that exact production artifact (supplied with the brief):

| form | bytes | of raw |
|---|---:|---:|
| raw | 22,359,006 | 100% |
| gzip -9 | 12,001,284 | 54% |
| zstd -19 | 10,920,671 | 49% |
| zstd `--patch-from` previous release | 7,210,808 | 32% |

Separately, that binary is `not stripped` (`with debug_info`). That is an app
build-flag concern and out of scope for this design — but it is not
irrelevant to it, and §9 shows why it decides the delta question.

## 2. Measurements taken for this design

The numbers above compare *codecs*. They do not compare *levels*, and they
were taken with the reference `zstd` CLI, which is not what a Go
implementation would use. Both gaps mattered enough to close, so the
following were measured on this repo's own `GOOS=linux GOARCH=arm64` build of
the `carlos` binary (40,700,953 bytes unstripped — a fair stand-in for a
production Go artifact), using **`github.com/klauspost/compress` v1.18.0**,
the pure-Go library an implementation would actually link, single-threaded:

| codec / level | bytes | of raw | compress | decompress |
|---|---:|---:|---:|---:|
| zstd `SpeedFastest` | 19,524,143 | 48.0% | 0.12s | 0.067s |
| zstd `SpeedDefault` | 19,053,241 | 46.8% | 0.16s | 0.056s |
| zstd `SpeedBetterCompression` | 18,655,753 | 45.8% | 0.24s | 0.065s |
| zstd `SpeedBestCompression` | 18,023,587 | **44.3%** | 1.54s | 0.064s |
| **stdlib gzip `BestCompression`** | 19,330,510 | 47.5% | 2.38s | 0.142s |

Two facts fall straight out and drive §8:

- **zstd at its best pure-Go level strictly dominates stdlib gzip -9**: 3.2
  percentage points smaller, 1.5× faster to compress, **2.2× faster to
  decompress**. There is no axis on which gzip wins.
- **The reference CLI's `-19` is not reachable in pure Go.** klauspost's
  encoder tops out around reference level 11; `-19` cost 12.6s single-threaded
  for 41.6% on the same binary. Its decoder is fully spec-compliant, so a
  `-19` stream produced elsewhere still decodes — but a pure-Go writer cannot
  produce one, and §9 shows it should not want to.

Determinism was checked explicitly, because release objects are immutable and
a re-ship of identical input must remain an idempotent no-op: same library,
same level, two runs → **byte-identical**; and byte-identical across
`WithEncoderConcurrency(1)` and `(4)`. §7 says why the design does not
*depend* on that holding across library versions.

One more measurement, taken because it decides §9. The same binary built with
`-ldflags "-s -w"`:

| | bytes | of unstripped raw |
|---|---:|---:|
| stripped, raw | 28,508,322 | 70.0% |
| stripped + gzip -9 | 9,829,213 | 34.5% |
| stripped + zstd `SpeedBestCompression` | **8,543,648** | **30.0%** |

Stripping plus plain zstd lands at 30.0% — **below the 32% the delta buys**,
with no protocol, no base negotiation and no fallback path.

## 3. The crux

Artifacts live at `apps/<acct>/<app>/releases/<ver>/<target>` and are fetched,
`chmod 0755`'d and `exec`'d by boxes. Two rules this repo has already paid for
apply directly:

> When a storage shape changes, the consumer list is everything that PARSES
> the shape — not everything that calls the API.

> Wire-shape changes are additive: live pointers/manifests exist in
> production buckets; anything written before your change must still parse.

The naive change is a fleet-wide outage. If `carlos ship` starts writing zstd
bytes to that key while `Artifact.SHA256` keeps its current meaning — *the
hash of whatever was uploaded* — then an old box downloads the compressed
blob, hashes it, **matches**, calls `StageArtifact` (which writes the bytes
`0o755`, `internal/release/versions.go:124`), points the live symlink at
them, and `exec`s a zstd frame. Nothing in the trust chain catches it: the
signature is over the channel pointer, the pointer names the version, the
version's manifest names a hash, and the hash is correct. Every route on every
box that adopts that release dies with `exec format error`.

Everything in §5 and §6 exists to make that specific outcome unreachable, and
everything in §7 exists to make the fleet's readiness a thing an operator can
*check* rather than *believe*.

There is one further trap, worth stating on its own because it is
irreversible rather than merely bad:

> **The platform's own binary is a CARLOS release.** The console runs from
> `/opt/carlos/versions/<sha>/console` behind a `live/<host>` symlink, staged
> by the same `ensureStaged`. If the platform binary's release is ever shipped
> compressed while a box cannot decode it, that box can never stage the binary
> that would teach it to decode. It is wedged permanently, recoverable only by
> `update-platform-binary.sh` or by hand on the box — which is exactly the
> "no follow-up SSM session" rule broken. **The platform's own releases are
> the LAST thing to be compressed, never the first.** (§7, phase 4.)

## 4. The complete consumer list

This is the point of the document. Everything below either fetches bytes from
an artifact key, parses `release.Manifest`, or reports an artifact's size.
Read out of the code, not from memory. Line numbers are against `main`
`a347034`.

### 4a. Fetches artifact bytes

| # | Site | What it does with the bytes | Hashes them? | Handed compressed bytes today |
|---|---|---|---|---|
| C1 | `internal/release/adopt.go:1167` `ensureStaged` | `GetQualified` → `etagOf(body)` vs `art.SHA256` → `StageArtifact` (`versions.go:124`, `WriteFileAtomic` mode `0o755`) | yes, sha256 | **The dangerous one.** With today's `SHA256` semantics: hash matches, blob staged `+x`, symlink pointed, `exec format error` fleet-wide. With §5's semantics: hash mismatch → `download %s: sha256 mismatch (refusing to stage)` → `adoptHost` logs and does **not** `PointLive`. |
| C2 | `internal/release/materialize.go` `MaterializeHost` | not a second fetch path — it *is* `PassFilter` filtered to one host, so it reaches C1. Judges success by a live symlink that resolves | via C1 | inherits C1 exactly. On a refusal it returns "no adoptable head", which is the correct cold-wake error |
| C3 | `internal/edge/static.go:258` `ensureExtracted` | picks the artifact whose `File == "site.tar.gz"` (hardcoded), sha256+size checks, `extractSiteTar` (gzip+tar, symlink/escape hardened) | yes, sha256 | out of scope (§10) — but fails closed anyway: a renamed `File` yields "release has no site.tar.gz artifact"; a mismatched hash yields "refusing to extract". Both fall to `stale()`, which serves the last extracted tree |
| C4 | `internal/vet/vet.go:67` `Check` | fetches **every** artifact, sha256 + size vs manifest; with `-boot` and `kind: binary`, writes the platform artifact `0o755` to a temp dir and `exec`s it with `-socket` | yes, sha256 | reports `sha256 mismatch` **and** `size mismatch`; the boot check is gated on `len(problems) == 0`, so the compressed bytes are never written `+x` or exec'd. Loud, safe, and a false alarm an old `carlos vet` will keep raising |
| C5 | `internal/edge/storedoor.go:152` `serveObject` GET | pure byte pass-through: `store.Get` → hardcoded `Content-Type: application/octet-stream` + `Content-Length` → `w.Write(body)`. ACL grants `apps/<sqid>/**`, which includes every artifact key | no | **byte-blind, needs no change.** Never sets `Content-Encoding`, never parses a body, cannot tell a manifest from a binary. Compression halves what it streams — a direct edge-egress win |
| C6 | `internal/fleetapi/fleetapi.go:133` `Get` | the client half of C5: a bucketless fleet box's `release.Store`. `io.ReadAll` of the response, 404 → `os.ErrNotExist` | no | byte-blind, needs no change. **Worth stating plainly: on a bucketless customer box, C1's `GetQualified` and `GetManifest` physically execute as HTTPS round trips through C5/C6**, not S3 reads. Same interface, different backing |
| C7 | `internal/activator/backend_exec.go:299,551,755` | `exec.Command` on `<opt>/live/<host>` (spawn, seed/health probe, sidecar). `ensureLiveLink:456` only `os.Stat`s the link and calls the `Materialize` hook on a miss | no | **no ELF check, no magic-byte check, no size check anywhere.** It executes whatever C1 staged. This is why C1 has to be the gate: nothing downstream of it will ever notice |

### 4b. Parses the manifest but never touches artifact bytes

| # | Site | Reads | Compressed-artifact impact |
|---|---|---|---|
| C8 | `internal/release/release.go:616` `GetManifest` → `validateManifest:273` | the whole manifest, on **every** read by ship *and* adopt | the one shared gate. §5's new fields are validated here, so an unknown codec is refused identically at both ends — the `caps.ValidCapabilities` precedent, same call site, same reasoning |
| C9 | `internal/release/adopt.go:1207` `backfillManifest` | per-pass repair of the *live* version's staged sibling | never fetches artifact bytes; unaffected |
| C10 | `internal/release/versions.go:177/241` `StageManifest` / `ReadStagedManifest` | a **lossy** `json.MarshalIndent` re-marshal of the bucket manifest, written next to the staged binary | the sibling is only ever written from a manifest whose artifact the box actually staged. An old box never stages an encoded release, so a sibling can never carry a half-understood encoding. A new box's re-marshal carries the new fields through, being real struct fields |
| C11 | `internal/host/caps_pass.go:120` `stagedManifestOfLiveVersion` | the **only** reader of C10's sibling — builds `caps.Plan` for the capability converge pass. Three-state: `(nil,nil)` = leave drop-ins alone | unaffected; it reads capabilities, not artifacts |
| C12 | `internal/release/tag.go:128` `EnsureTag` | `GetManifest` in a loop over every iteration of a target, to compile a tag's changelog from `Notes`/`Label`/`Commit` | unaffected |
| C13 | `internal/console/view.go:817` `Versions()` and `cli.go:2335` `localReleases` | `GetManifest` per version for the releases tab / `carlos releases` | **`VersionView` carries no size field — artifact sizes are never surfaced on the releases tab today.** A manifest C8 refuses shows as an error row, which is the correct and visible outcome |
| C14 | `internal/console/server.go:2708` (promote), `server.go:3283` (canary create), `apicli.go:673` `handleAPIPromote` | `GetManifest` as a pure existence check; body discarded | unaffected — and §7 proposes promote as the enforcement point precisely because it already reads the manifest here |
| C15 | `cli.go:1515` `routeDaemonCheck` / `routeVersionCheck` | `GetManifest`, existence + `Kind` only | unaffected |

### 4c. Writes the manifest / uploads artifacts

| # | Site | What it does | Impact |
|---|---|---|---|
| C16 | `internal/release/release.go:544` `Ship` | fills each `Artifact.SHA256`/`Size` **from the bytes it is handed**, then `putImmutable` per artifact, manifest **last** (the commit record) | must learn to compress, and must compare *plaintext* identity in `putImmutable` — see §7's hazard note |
| C17 | `internal/release/release.go:597` `putImmutable` | create-only; on a CAS conflict, re-reads and compares **raw stored bytes**, refusing an overwrite with different content | **hazard.** Compressed bytes are only reproducible within one library version + level. A codec bump would turn an idempotent re-ship of identical input into "already exists with different content". §7 requires the comparison move to plaintext identity |
| C18 | `internal/console/apicli.go:1409` `handleAPIShip` | multipart. `sum := sha256.Sum256(b)` over **the bytes as uploaded**, `Size: int64(len(b))`, `File: name`, map key `name`. Bounded by `apiShipMaxBytes` (256MiB) and `apiShipMaxPartsBinary` (8) | the writer that matters. §6 makes an old console **structurally** unable to accept a compressed part |
| C19 | `internal/console/apicli.go:1277` `targetRe = ^[a-z0-9]+-[a-z0-9]+$` | validates each binary part's form name | **the flag-day guard.** No `.` in the character class, so `linux-arm64.zst` is refused `400 invalid artifact name` by every console built before this change. See §6 |
| C20 | `internal/console/apicli.go:1326` `shipArtifactsMatch` + the 200 short-circuit at `:1677` | idempotent re-ship: compares `File`, `SHA256`, `Size` of the *existing* manifest against the incoming artifacts, and answers 200 without writing when they match | preserved by §5, because `SHA256` stays the plaintext hash: identical input re-ships idempotently even across a codec-level change |
| C21 | `cli.go:1705` `runShip` (direct-bucket) | `os.ReadFile` for binaries; `edge.PackDir` for static. `addFile` hashes the bytes as read | the direct path pinfra's `ship-app.sh` uses; must compress in step with C18 or not at all |
| C22 | `cli.go:1959` `runShipAPI` → `apimode.go:2366` `ship` → `:2487` `writeFilePart` | streams the file from disk into a multipart part. **No client-side hashing at all** — the console computes everything | compression must produce a temp file to stream from. Precedent exists: the static branch already defers cleanup of a scratch tarball up to 256MiB |
| C23 | `apimode.go:2459` `checkCapabilitiesEcho` | refuses a *successful* ship whose response did not echo back the capability block | the exact pattern §6 reuses for `encoding` |

### 4d. Reports sizes, or lists keys, and parses nothing

| # | Site | Note |
|---|---|---|
| C24 | `internal/console/economicspass.go:135` `storagePass` | sums `SizeLister.ListSizes(AppPrefix(...))` — S3/dir **listing** metadata, never a `Get`. The one true storage-billing surface, and it is compression-agnostic: it reports what is actually stored, so members are billed less. Correct with no change |
| C25 | `internal/release/prune.go:36` `PruneEligible`, `:113` `DeleteVersion` | list + delete only; `DeleteVersion` never calls `Get`. Deletes the manifest key first, then the rest |
| C26 | `internal/release/retention.go`, `internal/host/retention.go:26` | reads/writes only the small `retention.json`; never a release manifest |
| C27 | `internal/release/trash.go:229` `PurgeApp` | list + delete |
| C28 | `internal/console/apiretention.go:36` `fillEligible` | `PruneEligible` + `VersionCandidates`, both list-based |
| C29 | `deploy.go` (`carlos deploy`) | orchestrates ship → promote → poll `X-Carlos-Version`; touches no bytes. **Behaviour on a stuck box is a feature:** the header never flips, so `carlos deploy` times out at the member's terminal instead of reporting success |

### 4e. Explicitly NOT consumers — checked, so nobody has to check again

- `internal/tunnelclient` — the *inverted* connection (edge → box-hosted
  service), the opposite direction from C6. Leaf package, no `release` import.
- `update.go` (`carlos update`) — the CLI's own self-update, from GitHub
  Releases + `apt.carlosframework.com/latest.txt`. Separate distribution
  channel, never touches `release.Store`.
- `internal/provision`'s `GetManifest`/`GetManifestETag` (`server.go:3342`,
  `apiinstances.go:107,1002`) — a **different type**, the instances manifest
  at `apps/<sqid>/<app>/instances.json`. A grep for "Manifest" false-positives
  here; it is not in scope.
- `internal/fleetapi` is not a fleet-*listing* API. It is C6.
- No Go files under `scripts/`.

### 4f. The storage layer carries no encoding channel — checked

`Store.Get` returns `([]byte, string, error)`. **There is no metadata channel
in the interface at all.** Grepped `internal/release/store.go`,
`internal/objstore`, `internal/s3compat`: `S3Store.Put` sets only
`Bucket`/`Key`/`Body`/`ContentLength`/`IfMatch`/`IfNoneMatch` — never
`ContentType`, `ContentEncoding` or `Metadata`. `DirStore` has no metadata
concept. `storedoor` hardcodes `application/octet-stream`.

This settles a design question outright rather than by preference:

> **The encoding cannot live in S3 `ContentEncoding`, and must live in the
> manifest.** Three of the five `Store` implementations could not carry it,
> and a fleet box reads through the one (C5/C6) that would have to invent it.

This is also already how `site.tar.gz` works — a gzip stream identified purely
by `Kind` and a fixed filename, out of band. The new field generalises an
existing convention rather than introducing one.

## 5. Manifest shape

Current payload keys: `schema, app, version, kind, built_by, built_at,
artifacts` (plus `commit`, `label`, `notes`, `capabilities`, all already
additive). The artifact entry today:

```go
type Artifact struct {
    File   string `json:"file"`
    SHA256 string `json:"sha256"`
    Size   int64  `json:"size"`
}
```

### 5a. The proposed change

Three additive fields on `Artifact`. **The artifacts map key is untouched** —
`adoptPlatform` (`adopt.go:26`, `runtime.GOOS + "-" + runtime.GOARCH`) looks
up `m.Artifacts["linux-arm64"]`, and that lookup must keep working byte for
byte.

```go
type Artifact struct {
    File   string `json:"file"`
    SHA256 string `json:"sha256"` // MEANING UNCHANGED (see 5b)
    Size   int64  `json:"size"`   // MEANING UNCHANGED (see 5b)

    // Encoding is how the bytes AT File's key are encoded. "" (absent) is
    // identity and is what every manifest ever written means. Additive
    // exactly as Capabilities was: omitempty, so an unencoded manifest still
    // marshals byte-identically to before, which is what keeps Ship's
    // idempotent re-ship of an old release working.
    Encoding string `json:"encoding,omitempty"` // "" | "zstd"

    // StoredSHA256 and StoredSize describe the bytes AS STORED — the
    // compressed frame. Present iff Encoding != "". They exist so a reader
    // can verify what it downloaded BEFORE handing it to a decompressor.
    StoredSHA256 string `json:"stored_sha256,omitempty"`
    StoredSize   int64  `json:"stored_size,omitempty"`
}
```

### 5b. The one semantic rule everything else hangs off

> **`SHA256` and `Size` describe the bytes the reader must end up with after
> applying `Encoding`** — the bytes that get written `0o755` and exec'd.

For `Encoding: ""` that is byte-for-byte today's meaning, so no existing
manifest changes meaning and no existing reader of an unencoded manifest
changes behaviour. For an encoded artifact it means `SHA256` is the hash of
the **plaintext**, not of the stored frame.

That choice is not a preference. It is the entire safety argument, and §5d
spells out why.

### 5c. Validation, in `validateManifest` (C8 — one gate, shared by ship and adopt)

- `Encoding` must be `""` or a codec this binary knows. **An unknown codec
  refuses the whole manifest**, exactly as an unknown capability does today.
  A binary that cannot decode the bytes must not pretend it can, and refusing
  at `GetManifest` means one refusal reaches both `carlos ship`'s terminal and
  every box's `ensureStaged` — with the box printing one line per pass and
  staging nothing, which is the documented `caps` behaviour and the safe one.
- `Encoding != ""` → `StoredSHA256` must be 64 hex chars and `StoredSize > 0`.
- `Encoding == ""` → `StoredSHA256`/`StoredSize` must be absent. An artifact
  claiming a stored hash with no encoding is malformed, not tolerable.
- `File` may now carry a codec suffix; `validArtifactFile` already permits
  `.` and is unchanged.

**The suffix is never the signal.** `File: "linux-arm64.zst"` is a human
convenience and a wire-protocol guard (§6). The `Encoding` *field* is the only
thing any reader may consult. A reader that sniffs the filename — or the
bytes' magic number — is a bug.

### 5d. What a CURRENT box does with a new manifest — the safety argument

This is the part that has to be airtight. Every row below is a pre-change
binary meeting an `Encoding: "zstd"` manifest.

| Consumer | Behaviour | Verdict |
|---|---|---|
| `GetManifest` / `validateManifest` (C8) | `encoding`, `stored_sha256`, `stored_size` are unknown top-level keys on `Artifact`. **Nothing on the manifest read path uses `DisallowUnknownFields`** (verified repo-wide: the only two hits are a comment in `caps.go:180` and the comment at `release.go:79` asserting this). `encoding/json` drops them. `file`/`sha256`/`size` are present and well-formed → **the manifest validates.** | parses — which is *why* the next row is load-bearing |
| `ensureStaged` (C1) | downloads the bytes at `File`; `etagOf(body)` is the hash of the **compressed frame**; `art.SHA256` is the hash of the **plaintext**. They differ. → `download %s: sha256 mismatch (refusing to stage)` | **REFUSES. Nothing compressed is ever staged, chmod'd or exec'd.** |
| `adoptHost` | `ensureStaged` errored: it logs per-route trouble rather than returning it (only foundation failures propagate) and **does not reach `PointLive`** | live symlink unchanged; the old version keeps serving |
| `StageArtifact` (C1) | never reached | — |
| activator `exec` (C7) | never reached; `live/<host>` still points at the previously staged binary | the app **stays up on its old version** |
| `carlos vet` (C4) | two problems: `sha256 mismatch`, `size mismatch`. Boot check is gated on `len(problems) == 0`, so the frame is never written `0o755` or exec'd | loud, safe |
| `static` (C3) | out of scope; would fail closed either way (see C3) | — |
| `storedoor` / `fleetapi` (C5/C6) | byte-blind pipes | unaffected |
| prune / retention / trash / economics (C24–C28) | key listings and object sizes | unaffected; economics correctly reports fewer bytes |
| staged sibling + caps pass (C10/C11) | only written from a manifest the box actually staged; an old box never stages one | unaffected |
| `shipArtifactsMatch` (C20) | compares plaintext `SHA256` — unchanged for identical input | idempotent re-ship preserved |
| `carlos deploy` (C29) | `X-Carlos-Version` never flips on the stuck box → **times out at the member's terminal** | the failure surfaces to the person who caused it |

**The failure mode is: that box stops adopting new releases, loudly in its
journal and visibly to `carlos deploy`, while every route it already serves
keeps running.** That is a stuck deploy, not an outage — and it is exactly
what "fail in the direction that changes nothing" means here.

Contrast the rejected alternative — keeping `SHA256` over the stored bytes
and adding a separate `plain_sha256`. An old box would then hash the frame,
**match**, stage it `+x`, point the symlink and exec it. Every route on that
box dies. The two designs differ by which of two hashes goes in a field an old
binary already reads, and that single choice is the difference between a
stuck deploy and a fleet-wide outage.

### 5e. Read algorithm for a new box (C1)

1. `m := GetManifest(...)` — validates, including the codec (§5c).
2. `art := m.Artifacts[adoptPlatform]` — unchanged lookup.
3. `body := GetQualified(ArtifactKey(acct, app, ver, art.File))`.
4. `art.Encoding == ""` → **today's path, unchanged**: `etagOf(body) ==
   art.SHA256` → `StageArtifact(body)`.
5. Otherwise:
   a. `len(body) == art.StoredSize` **and** `etagOf(body) ==
      art.StoredSHA256`, else refuse. *Nothing unverified is ever fed to a
      decompressor* — the decompression-bomb question is closed before it is
      opened, by a hash that came down the same signed pointer → immutable
      manifest chain as everything else.
   b. Decode with `WithDecoderConcurrency(1)` and a hard output ceiling of
      `art.Size` (`io.LimitReader(dec, art.Size+1)`); a stream that produces
      more than `art.Size` is a refusal, not a truncation. Second belt: the
      library's own `WithDecoderMaxMemory`.
   c. `len(plain) == art.Size` and `etagOf(plain) == art.SHA256`, else refuse.
   d. `StageArtifact(plain)` — unchanged, still `0o755`.

Peak staging memory goes from ~1× plaintext to ~1× plaintext + 1× frame +
one decoder window (≈8MB at the recommended level): ~33MB for today's 22MB
artifact, on boxes that are t4g.small at the smallest and t4g.xlarge on tito.
Not a constraint; stated so nobody has to re-derive it.

## 6. Writing: how the console door is made structurally safe

C18 computes the manifest from the bytes it receives. If an old console
received a compressed part it would hash the frame, write `sha256` over the
frame, write **no** `encoding` key — and produce exactly the outage manifest
§5d rejects, from a *new* CLI talking to an *old* console. This is the
`checkCapabilitiesEcho` failure (I3, 2026-08-03) with a worse blast radius,
and an echo check alone is not enough for it.

**It is closed structurally instead.** The multipart part carries the codec in
its name:

- CLI sends the binary part named `linux-arm64.zst` (`<target>.<codec-ext>`).
- **Every console built before this change refuses it**: `targetRe =
  ^[a-z0-9]+-[a-z0-9]+$` (C19) has no `.` in its class → `400 invalid
  artifact name linux-arm64.zst`. Not a convention; a regex already in
  production on both consoles.
- A new console splits the suffix: artifacts map key `linux-arm64`, `File:
  "linux-arm64.zst"`, `Encoding: "zstd"`. Only `.zst` is accepted.
- **The console decodes the part itself** and computes both hashes from what
  it decoded. It never accepts a client-declared hash, so there is no
  untrusted claim anywhere in the manifest. Decoding is bounded by
  `apiShipMaxBytes` and a `LimitReader`, same posture as §5e.
- The ship response echoes `encoding` per artifact, and the CLI **refuses a
  2xx that does not echo it** — the `checkCapabilitiesEcho` pattern, verbatim,
  as a second layer behind the regex.

The `apiShipMaxPartsBinary` (8) and `apiShipMaxBytes` (256MiB) limits are
unchanged; compression only moves further under them.

`Ship` (C16) does the same locally for the direct-bucket path. `runShipAPI`
(C22) streams from a temp file, as the static branch already does.

## 7. Phased rollout

The fleet is not two boxes. It includes customer-owned boxes that dial in,
whose upgrades the platform can **observe but never compel**. Every phase gate
below is therefore written as something an operator *runs*, not something an
operator *believes*.

### Phase 0 — make the gate observable (prerequisite; today it is not)

Checked against the code: every box, platform and customer, already
self-reports its running binary. `internal/host/agent.go:1789` `statusLoop`
runs every `status.SnapshotPeriod` (5 min, `internal/status/fleet.go:119`) on
every box; `agent.go:1933` sets `Probes.Release = version.Build`;
`CollectBox` folds it into `BoxMetrics.Release`
(`internal/status/snapshot.go:154`); `WriteBox` (`snapshot.go:529`) writes
`status/boxes/<label>.json`, or `fleets/<fleet>/status/boxes/<label>.json`
for a fleet box via `NewPrefixStore`.

**Reading it back fleet-wide is the gap.** Today:

- `carlos status -live` (`cli.go:2949`) prints `release=<sha>` per box — but
  opens S3 **directly with AWS credentials** and reads exactly one bucket. It
  cannot see customer fleets, which live in their own buckets
  (`registry.Fleet.Bucket`), and it is a direct-bucket tool of the class
  CLAUDE.md reserves for platform-internals work.
- `carlos fleets ls` → `apiFleetBox` (`apimode.go:2527`) carries `Label`,
  `Status`, `Tags` and **no version at all**, and is scoped to one account.
- The console's operator `/fleet` page shows `Metrics.Release`
  (`fleet.html:110`) — platform bucket only, browser only, no JSON door.
  `/a/{sqid}/fleets/{fleet}` shows it for one customer fleet at a time
  (`fleetdetail.html:40`), also browser only.
- `registry.ListFleets` (`internal/registry/fleets.go:215`) *is* fleet-wide,
  but **every** call site filters it to one account (`console/fleets.go:229`,
  `:821`, `console/accountfleet.go:152`).
- `internal/version/version.go` is six lines. `version.Build` is a git sha —
  **not orderable**, so "everyone at or above X" is not even expressible.

Under the CLAUDE.md rule that a missing command is a product gap rather than a
licence to drop to AWS, phase 0 builds the readout:

1. **`BoxMetrics.ArtifactEncodings []string`** — `json:"artifact_encodings,omitempty"`.
   The box declares *what it can decode*, not what version it is. This dodges
   the unorderable-sha problem entirely and is honest in a way a version
   comparison is not. Additive, absent-not-empty, on the exact precedent of
   `RouteVersions`/`Upstreams`/`Aliases` in that struct — and it is itself a
   wire-shape change, so `status/boxes/*.json` parsers are its consumer list:
   `status.LoadBoxes` (`fleet.go:150`), `console/view.go:733` `HostRows`,
   `console/fleets.go:996` `loadFleetPage`, `cli.go:2965` `printLiveBoxes`.
   `BuildFleet` copies `Box`'s fields by name and never names `Metrics`, so
   nothing reaches the public `fleet.json`.
2. **An operator door that enumerates every fleet across every account** —
   widen `ListFleets` behind the operator/service-role gate and join
   `status.LoadBoxes` per fleet bucket plus the platform's own. The per-fleet
   join to lift is `console/fleets.go:975-1037`.
3. **`carlos fleets readiness`** — console-API-backed (no AWS credentials),
   one row per box across every fleet and the platform's own: fleet, label,
   heartbeat age, `release`, `artifact_encodings`. Prints the not-ready list
   and the totals, and **exits non-zero if any row is not ready**, so it can
   be a scripted precondition rather than a squint at a table.

**Gate out of phase 0:** the command exists and answers for both platform
boxes *and* every registered customer fleet box.

### Phase 1 — teach every reader; write nothing

Land §5's fields, §5c's validation and §5e's decode path in C1 and C4.
Writers unchanged: **nothing in the system can produce an encoded artifact at
the end of this phase.** Boxes begin declaring `artifact_encodings:
["zstd"]`. Roll it everywhere.

**Gate out of phase 1 — all four, verified by `carlos fleets readiness`:**

1. Every row reports `zstd` in `artifact_encodings`.
2. Every row's heartbeat is younger than **30 minutes** (6 × `SnapshotPeriod`).
3. **Every registered `fleet_boxes` row has a heartbeat object at all.** A box
   that has never reported is not a passing box.
4. The row count equals registered fleet boxes plus the platform's own boxes,
   so a box that vanished from the listing cannot silently pass.

Rule 3 is the one that matters. **An absent box is a failing box, never a
passing one.** The one way this gate gets misread is by treating silence as
consent.

### Phase 2 — writers, opt-in, ops apps only

`carlos ship -compress zstd` and the console door (§6). **Default off.**
Exercise it on ops-account apps whose routes sit on the two platform boxes.
Explicitly **not** the platform's own binary releases (§3's wedge).

**Gate out of phase 2:** at least one compressed release promoted canary →
stable, adopted on both platform boxes, verified with `curl -sI --resolve`
against `X-Carlos-Version` reporting the shipped build over 2xx — with the
binary you built, against the thing you changed. Plus one compressed release
adopted by a **customer fleet box** through the store door (C5/C6), which is
the path with the least coverage and the most moving parts.

### Phase 3 — default on for member apps

`carlos ship` compresses `kind: binary` by default; `-compress none` is the
escape hatch. **Enforcement moves into the command**: promote refuses a
compressed release when a box that could adopt it is not ready, naming the
box and the fix, with `-force` for an operator who means it. Promote, not
ship, because promote is the moment bytes become something a box will fetch —
and C14 already reads the manifest there.

Be honest about what that check is and is not: it is point-in-time, and a box
can be enrolled or downgraded after it passes. **The guarantee is §5d's
fail-closed hash. The check is what makes the common case loud and early.**

**Gate out of phase 3:** phase 2 clean for a week; readiness still green.

### Phase 4 — the platform's own releases, last

Only once phases 1–3 have been stable across a full platform-binary roll. §3.

### Rollout hazard to fix in phase 2, not later

`putImmutable` (C17) compares **raw stored bytes** on a CAS conflict.
Compressed output is only reproducible within one library version and level —
measured deterministic today (§2), but a `klauspost/compress` bump is a
routine dependency update, and after one, re-shipping byte-identical input
would hit *"already exists with different content — refusing to overwrite an
immutable release object"* for a reason no caller could avoid. **The identity
comparison must move to the plaintext hash**, which is exactly what
`shipArtifactsMatch` (C20) already does on the console path — the direct path
simply has to reach the same verdict. Same class of bug as the `BuiltAt`
drift `handleAPIShip` already documents.

## 8. Codec: zstd, at `SpeedBestCompression`

**Recommendation: zstd, pure Go (`github.com/klauspost/compress`), at
`SpeedBestCompression`.**

- **It strictly dominates gzip.** §2: 44.3% vs 47.5%, 1.54s vs 2.38s to
  compress, and **0.064s vs 0.142s to decompress**. There is no axis on which
  stdlib gzip wins, so this is not a trade-off to weigh — it is a better
  option on every term.
- **Decompress speed and memory on the small ARM boxes** is the term that
  matters most, because it is paid on every box on every adoption, and zstd is
  where it is cheapest: ~2.2× faster than gzip, one 8MB window with
  `WithDecoderConcurrency(1)`, ~33MB peak staging for today's artifact (§5e).
- **Dependency footprint is real but small.** `klauspost/compress v1.18.0` is
  already in `go.sum` (via the module graph) but **not** currently linked —
  verified: `go list -deps ./...` returns zero `klauspost` packages today. So
  this is a genuinely new direct dependency. It is pure Go with **no cgo**, so
  the `GOOS=darwin` half of `.github/workflows/ci.yml` is unaffected, and
  `internal/host` keeps cross-compiling. It is the de-facto standard Go zstd
  implementation and is already a transitive dependency of things this repo
  builds against.
- **The level is `SpeedBestCompression`, not the reference CLI's `-19`.** §2:
  `-19` is unreachable in pure Go, and cost 12.6s single-threaded for 2.7
  further points on the same binary. For today's artifact that is well under a
  second of uplink bought with twelve seconds of the member's CPU, in the loop
  this design exists to shorten. If ship latency is ever a complaint,
  `SpeedBetterCompression` gives 45.8% in **0.24s** — a tenth of gzip's time,
  still smaller than gzip — and the level is not recorded anywhere, because
  zstd frames are self-describing, so it can be changed freely (subject to the
  §7 hazard).

**Does `internal/edge` already doing gzip argue for consistency? No — it
argues the opposite.** The edge compresses HTTP responses for **browsers**,
where the codec is negotiated by `Accept-Encoding` and gzip is what is
universally accepted; it is per-response, on the fly, ephemeral, and stdlib is
the right call there. Artifact compression is one-shot, at rest, between two
pieces of **our own** code, with no negotiation and no third party. They are
different problems that happen to share a verb. The edge's gzip means we
already have compression for the case where the peer is a browser, and none
for the case where the peer is us.

**Do not set S3 `ContentEncoding`.** §4f: three of five `Store`
implementations cannot carry it, `Store.Get` has no metadata channel, and a
fleet box reads through the one door that would have to invent one. Worse, a
`ContentEncoding` header invites some future HTTP client to transparently
decode — silently changing the bytes a hash is computed over. The manifest is
the only truth.

## 9. Delta compression: recommend NO

zstd `--patch-from` reaches 32% against 49% for plain zstd — 3.7MB better on
today's artifact, roughly 1.5 seconds on a 20 Mbps uplink. It does not earn
what it costs.

- **One delta cannot serve the fleet.** Box A holds `0.1.0-1`, box B holds
  `0.1.0-5`, a newly enrolled box holds nothing. A delta against a fixed base
  either needs a full fallback shipped alongside it — which uploads *more*
  than today and destroys the entire motivation — or it strands every box that
  lacks the base.
- **Retention can delete the base out from under it.** `prune.go`'s
  `DeleteVersion` (C25) exists and runs ambiently, with `KeepFloor = 20`. A
  delta whose base has been pruned is a release nobody can ever stage again —
  a new coupling between two subsystems that are, today, correctly ignorant of
  each other. Adding an interlock so retention must know which versions are
  somebody's delta base is a larger change than the compression itself.
- **It adds a second decode path on every box** — fetch base, verify base,
  apply patch, verify result — in the one function (C1) whose failure mode is
  the fleet.
- **`klauspost/compress` has no `--patch-from`.** It would mean cgo or shelling
  out to a `zstd` binary that is not installed on the boxes.
- **Stripping already beats it, for free.** §2: `-ldflags "-s -w"` plus plain
  zstd landed at **30.0%** of the unstripped raw on a comparable Go binary —
  better than the delta's 32%, with no base, no negotiation, no fallback, no
  retention interlock and no second decode path. The production artifact this
  design was measured against is `not stripped (with debug_info)`.

**Recommendation: no delta, now or later.** If someone wants the remaining
bytes, the honest place to get them is the build flags, not the wire protocol.
A cheap companion change worth its own line: **`carlos ship` should notice an
unstripped Go binary and print a one-line hint** (`-ldflags "-s -w"` — the
recipe `carlos`' own CLI releases already use) with the two sizes. That is a
few hours of work for a bigger win than the delta, and it costs the platform
nothing to be wrong about.

## 10. Out of scope

- **`kind: static`.** `site.tar.gz` is *already* gzip (`edge.PackDir`,
  `static.go:75`), so re-compressing gains little, and the filename is
  hardcoded in two places — `siteArtifactFile` (`static.go:38`) and the
  console door's exact-name check (`apicli.go:1603`) — which makes it a
  separate, harder change with a smaller payoff. Revisit after phase 3 if the
  numbers justify it.
- **Stripping app binaries.** An app build-flag concern (§9), except for the
  ship-time hint.
- **Compressing anything other than release artifacts.** Manifests, pointers,
  status snapshots and config are all small.
- **Retiring the `Encoding: ""` path.** It is the meaning of every manifest in
  every production bucket. It never goes away.

## 11. Decisions that are Paul's

Three, with a recommendation on each rather than an open question.

1. **Whether phase 0 is in this branch or its own.** It is a real feature
   (`ArtifactEncodings`, an operator-wide fleet door, a new CLI verb) that
   happens to be a prerequisite here, and it is useful on its own — "what is
   every box in the fleet actually running" is a question nobody can answer
   with one command today. **Recommendation: its own branch, landed first.**
   Phase 1 is safe to land alongside it (it writes nothing), but phase 2 must
   not begin until phase 0 is live.
2. **Where the readiness check is enforced, and how it is scoped.** Options:
   fleet-wide (simplest, but a stale customer box in an unrelated fleet blocks
   a platform app's promote), or scoped to boxes carrying a route for this app
   plus every box in a fleet attached to the app's account (tighter, more
   join). **Recommendation: the scoped form, at promote, with `-force`.**
   If that join proves fiddly, fleet-wide is an acceptable phase-3 starting
   point — it errs toward refusing.
3. **Whether compression is per-app opt-in before it is global default.** A
   per-app bucket flag (the `retention.json` / `instances.json` convention)
   would cap the blast radius of a mistake at one app, at the cost of one more
   piece of state and one more thing to forget. **Recommendation: no.** §5d's
   fail-closed hash already caps the blast radius at "that box stops adopting,
   loudly", the phase-2 gate covers the real exposure, and a flag nobody
   remembers to flip is how apps end up permanently uncompressed for no reason.

## 12. What does not change

- The artifacts map key (`linux-arm64`) and `adoptPlatform`'s lookup.
- The trust chain: signed channel pointer → immutable content-addressed
  manifest → per-artifact sha256 → bytes on disk. §5b keeps the last link
  pointing at exactly the same bytes it points at today — **the bytes that get
  exec'd**. Compression is inserted strictly *inside* the chain: it changes
  what is transmitted, never what is trusted, and adds one hash (§5e step 5a)
  so that even the transmitted form is verified before anything parses it.
- `Encoding: ""` behaviour, byte for byte, for every manifest ever written.
- Release immutability, `putImmutable`'s create-only claim, and idempotent
  re-ship (§7 keeps the last one working by moving the comparison to plaintext
  identity).
- Storage accounting (C24), retention (C25–C28), the store door (C5), the
  fleet API client (C6), the activator (C7), and the static path (C3).
- `apiShipMaxBytes`, `apiShipMaxPartsBinary`, `apiShipMaxPartsStatic`.

## 13. Follow-ups this design surfaced but does not solve

- `version.Build` is a git sha, so **no "at or above version X" statement
  about the fleet is expressible today**. §7 sidesteps it with a capability
  declaration, which is the better answer for this feature but not a general
  one. If a future change genuinely needs an ordered fleet-version floor, that
  is its own design.
- `carlos status -live` needs direct AWS credentials and reads one bucket —
  a standing violation of the no-infra rule that phase 0's door would let it
  be fixed against, separately.
- `carlos vet` could report the compression ratio alongside its checks, and
  should learn `StoredSize`/`StoredSHA256` in phase 1 regardless.
