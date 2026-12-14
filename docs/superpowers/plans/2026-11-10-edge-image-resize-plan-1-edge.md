# Edge image resizing, plan 1 (edge and console, behind a stub helper) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Everything a box holding an app's route needs to answer `/.carlos/img/` requests (URL grammar, declared sizes, per-app keys and signatures, `Accept` negotiation, source acquisition from its own cache or the app, admission with proven worker exit, variant storage, meters, arming), with every other edge passing the request to that box as an ordinary hop that keeps its `Carlos-Image` header; built and tested against a stub helper that speaks the plan's wire protocol, dormant until a box sets `CARLOS_IMAGE_RESIZE=1` and has a helper socket.

**Architecture:** Two new leaf packages hold the pure parts: `internal/imageurl` (the §3 option grammar, the §4 unsigned allowance, the §5 signature, the §7 `Accept` decision) and `internal/imagewire` (the §8 framing and a stub helper for tests). The release manifest's `assets` block gains `sizes`; instance records and route rows gain `image_keys`. The console owns each app's key state in one bucket object and gives records keys only under the existing per-app record lock. `internal/edge` gains one image handler, on the local asset catch's spot, run only by a box holding the route row (spec R3); an admission controller that owns worker-exit accounting; and a helper client. Far edges get no image handler: the request takes today's backhaul, and only the client-boundary scrubs change so the home's `Carlos-Image` survives the hop while an app's own never reaches a visitor. `internal/host` arms it. Nothing is published in the edges file; there is no source-fill protocol and no rollback fence.

**Tech Stack:** Go 1.26 stdlib (`crypto/hmac`, `crypto/sha256`, `crypto/rand`, `encoding/base32`, `encoding/base64`, `net`), `internal/assetcache`, `internal/appconfig` sealing, `internal/registry` (SQLite), the release store (`DirStore` in tests).

**Spec:** `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`, revision 5 (revision 4 approved by Paul on 2026-11-10; revision 5 applies his ruling R3 of the same day). Read §0, §3 to §11 and §13 to §15 before starting. Builds on the edge asset cache (`2026-10-24-edge-asset-cache-design.md` and its three plans); read that spec's §4.1, §4.2, §5.1 to §5.5, §6 and §7. Where this plan and the spec disagree, the spec wins and the plan is the bug.

**Branch:** `edge-image-resize-1`, cut from amadan `main` after `design-edge-image-resize` (the spec and both plans) has merged. (2026-12-13: Tasks 0 to 2 were built on `design-edge-image-resize` itself, so that branch carries them; it was brought up to date with `main` at that date.) Plan 2 (`2026-11-10-edge-image-resize-plan-2-engine.md`) Task 0, the engine spike, can run at the same time; its later tasks need this plan merged.

**What a user gets, and when it switches on (stopping rules 5 and 6).** The first consumer is the social app on the flagship whose avatars are drawn at 24 to 56 CSS pixels from originals of up to 8 MiB (Paul, 2026-11-06 and 2026-11-10). This plan's merge is observable on its own: `carlos ship --image-sizes`, `carlos images key|rotate-key|url` and the new `carlos assets status` columns work against any console built from it. Resizing switches on after plan 2 merges, through plan 2's rollout tasks, each on Paul's go. Spec §14's "named-unit asset generations first" slice is **not** needed: named-unit routes on the flagship already hold an asset generation (checked 2026-11-10). Only §15's named-unit acceptance check remains, in plan 2.

## Global Constraints

Every task's requirements include this section.

**Process**
- **Implementers are Opus subagents**, one fresh subagent per task, brief carrying this section, the task, and the spec sections it names.
- **Review.** A task marked **RISKY** gets an Astra review (`codex -m gpt-6-astra -c model_reasoning_effort="high"`, stdin from `/dev/null`) before the next task starts; a task marked **RISKY+F** also gets Fable (`claude -p --model claude-fable-5-2`) as a second reviewer. The finished branch gets one Astra and one Fable review. Briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`.
- **Three-round limit.** A review stops at the first round with no P1. At most three rounds per task and three for the branch; a fourth needs Paul's go, asked with what rounds 1 to 3 found. Two rounds in one fault family: stop and offer Paul the three choices of AGENTS.md stopping rule 2. Every brief carries the round history.
- **Targeted local runs; CI runs the full suite.** `go test ./internal/<pkg>/ -run 'TestName' -count=1` for the changed packages only. Never `make test`, never a whole `internal/edge`, `internal/console`, `internal/host` or root package locally. `go build ./...`, `go vet ./...` and `gofmt -l .` run locally. Leave `GOCACHE` at its default; run go with the sandbox off if the toolchain reports a read-only file system.
- **Cross-compile gate before every push:** `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...` and `GOOS=linux GOARCH=arm64 go build ./...` (CI's `cross` check gained linux-arm64). `internal/host` is linked into the CLI; nothing in this plan may assume Linux outside a `_linux.go` file.
- **Amadan tasks.** One amadan task per plan task on the branch, advanced as each closes.
- **Merge main first.** Before the branch review and again before merging: `git fetch origin && git merge origin/main`, re-run the census, push, wait for CI on that tip. Merge with `git merge-base --is-ancestor origin/main HEAD && amadan branch merge carlos/platform edge-image-resize-1 -squash -expect <tip> -message "..."` with a subject under 80 characters. Never a bare `amadan branch merge`.
- **Test weights.** A new top-level test in `internal/edge`, `internal/console`, `internal/host` or the root package that takes a second or more gets a row in `.amadan/test-weights.tsv`.
- **New host and edge unit tests call `t.Parallel()`** unless they touch env, cwd, umask or package variables.
- **Writing Go here (AGENTS.md, 2026-11-17).** `make code-health` before every push that touches Go: no function past 300 code lines or file past 3,000 (`cli.go`, `apimode.go`, `internal/registry/registry.go`, `internal/provision/reconcile.go` and `internal/edge/edge.go` are already near or over, so new code goes in new files; `runDeploy` is capped at its current length); new CLI commands return errors through `rawErr` (`commands.go`), never `log.Fatal`; a new `context.Background` in `internal/host` raises `host-context` and needs a reason; tests wait on a signal, never `time.Sleep`; errors compared with `errors.Is`/`errors.As`.
- **Race.** `internal/edge` runs under `-race` on `main` (`make race`). Tests capture logs with `captureLog` and track their goroutines; never a shared `bytes.Buffer`.
- **UX pass (AGENTS.md, 2026-11-11).** Task 14's human-readable CLI output (IMG-12 to IMG-15, IMG-18, IMG-25) gets a UX pass before it is built. Its copy was approved on 2026-11-10, before the rule; a row the pass changes goes back through `copy-review`.

**Copy**
- No user-facing string (CLI output, refusal text, docs prose) reaches code or docs until it is `approved` in `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md` through the `copy-review` skill (Task 0). Error fragments, log lines, diagnostics and JSON keys are not copy rows. No em dashes in rows. A full stop and a new sentence, continuing in lower case, as the asset cache rows do.
- New refusal sentences stay out of `internal/console/apicli.go` and `apiinstances.go` (`movesLegacyFiles`); put them in `apiship_assets.go` and the new `apiimages.go`.
- **No tenant names.** Fixtures and docs use `shop`, `shop.example.com`, `example.com`, account sqid `abc`, regions `ie` and `uk`.

**Wire and storage**
- **Additive only.** Every new JSON field is `omitempty`. A manifest, record, route row or usage day written before this plan parses byte-identically, and one written by this plan parses on an older binary.
- **Production-wired acceptance.** Task 15 drives two real `Edge`s over one `DirStore` through `newBackhaulScene` (`internal/edge/backhaul_e2e_test.go`), with real `assetcache.Store`s and the stub helper on a real unix socket. Unit tests in other tasks may use fakes and say "not acceptance" in their doc comment.

**Spec values, verbatim** (tests assert these exact values)
- URL: `/.carlos/img/<options>/<source path>[?<source query>]`. Options comma-separated `key=value`, in the order `w`, `h`, `fit`, `q`, `f`, `s`, each at most once. `w`, `h`: integer 1 to 4096. `fit`: `inside` (default) or `cover`. `q`: integer 1 to 100. `f`: `auto` (default), `avif`, `webp`, `jpeg`, `png`. At least one of `w`, `h`. A default spelled out, out of order, repeated, unknown, a leading zero, or any non-canonical spelling: 400. `fit=cover` without both `w` and `h`: 400.
- Source: canonical by the asset rule (empty `RawPath`, equal to its own `path.Clean`), under a declared `assets.paths` prefix the box's own policy holds for the host, else 404. Raw query kept byte for byte.
- Declared sizes: manifest `"assets": {"paths": [...], "sizes": [...]}`; 1 to 8 integers, each 16 to 4096, no duplicates; `sizes` without `paths` refused at ship. `.carlos/config` key `imageSizes`. Flags `--image-sizes 48,80,112,160` and `--no-image-sizes`.
- Unsigned allowed only when: `w` absent or in `sizes`; `h` absent, or in `sizes` and equal to `w` (and, with `w` absent, `h` in `sizes`: see "Spec gaps settled"); `q` absent; `f` absent. Else 403 without a valid signature. No `sizes` declared by the served builds: no unsigned requests.
- Key: 32 random bytes and a `kid` of 8 lowercase base32 characters, both `crypto/rand`. App config value `CARLOS_IMAGE_KEY=<kid>.<base64url key>`. Console state per app: at most two entries, current and previous, each `{kid, sealed}`, sealed to `CARLOS_SECRETS_PUBKEY` with `Binding{Account, App}`.
- Signature: `s = <kid> "." base64url_nopad( HMAC-SHA256(key, "carlos-img-v1" 0x0A <options without s> 0x0A <source path> 0x0A <raw source query>)[:16] )`. Not bound to the hostname. No expiry.
- Key cache identity: `(account, app, kid, sha256(envelope))`; a key is used only for a host whose current route row contains that exact envelope.
- **Who resizes (R3):** only an armed box holding a local route row for the host (the home, replicas and pool members as the asset cache defines them). Any other edge, armed or not, backhauls the request as an ordinary hop through every existing gate, metered at the home as a hop. Far edges neither cache variants nor fill sources.
- Methods other than `GET`, `HEAD`: 405. `HEAD` runs as `GET` and discards the body.
- Source must be storable by the asset rules (200, a cacheable lifetime, no `Set-Cookie`, not HTML, at most 32 MiB) and still fresh when the transform starts, else 422 `Carlos-Image: source-not-cacheable`. `Cache-Control: no-transform`: 422 `Carlos-Image: no-transform`. Eligibility reads only `Cache-Control` and the first 64 bytes; JPEG, PNG and WebP go on, anything else is `Carlos-Image: passthrough`.
- Helper replies: `resized`, `passthrough`, `too-large` (over 40 megapixels or 16384 pixels a side: 422 `Carlos-Image: too-large`), `invalid` (422 `Carlos-Image: invalid`).
- Busy: no slot within 2 s, or over the app's bucket: **503 with `Retry-After: 2`, `Cache-Control: no-store` and `Carlos-Image: busy`**. Never the untouched source of a resizable image.
- Single-flight per variant key: 32 waiters, 10 s each (the asset cache's `assetMaxWaiters`, `assetWaitTimeout`).
- Stored variant: expiry is the source entry's expiry, `Age` from it; keeps the source's end-to-end headers except `Content-Type`, `Content-Length`, `ETag`, `Last-Modified`, `Content-Disposition`; strong `ETag` from its sha256; `Vary: Accept` when `f` was `auto`; answered `Carlos-Cache: miss` and `Carlos-Image: resized`; a hit is `Carlos-Cache: hit`.
- Variant key: the source's asset key plus the canonical options without `s`, the format class, and the engine version. Format class: explicit `f` is its own class; `f=auto` resolves from `Accept` alone to `avif`, `webp` or `legacy`.
- `Accept`: media ranges with quality values across every `Accept` line (RFC 9110 §12.4.2, §12.5.1); a format is acceptable when its most specific matching range (`image/avif`, else `image/*`, else `*/*`) has q above zero; no `Accept` accepts everything. `f=auto` picks AVIF when acceptable and the engine met the spike's AVIF bar, else WebP when acceptable, else `legacy`.
- Wire: request length-prefixed (canonical options, format class, source length) then the source bytes; reply length-prefixed header (`resized`, `passthrough`, `too-large`, `invalid`, media type, byte length) then the output. Output cap 16 MiB. Job limit 10 s.
- Admission: `CARLOS_IMAGE_SLOTS` concurrent helper jobs per box, default half the vCPUs, at least 1. At most 64 requests wait for a slot across the box; over that, 503 at once. When anyone else waits, an app holds at most half the slots (at least 1). Among one app's waiters, signed first. Buckets per app per box: unsigned 2 jobs a second, burst 10; signed 5 a second, burst 20.
- Per job: source at most 32 MiB and 40 megapixels, output at most 4096 pixels a side and 16 MiB, 10 s, 512 MiB.
- Meters: `image_transforms` (helper jobs) and `image_transform_ms` (helper wall time), per app. Every visitor response under `/.carlos/img/` is metered once: by the box with the route for what it answers, and at the home as a hop for a backhauled request.
- Arming: `CARLOS_IMAGE_RESIZE=1` in `host.env`, only with `CARLOS_ASSET_CACHE=1`, and only when the helper socket answers. Nothing is published.
- Response header name: `Carlos-Image`, values `resized`, `passthrough`, `source-not-cacheable`, `no-transform`, `too-large`, `invalid`, `busy`. A home's value crosses the backhaul intact; an app's own is stripped wherever the edge passes an app's response through.

## Spec gaps settled by this plan

Each is the plan's call unless marked **(Paul)**. Reviewers may overturn them. Revision 5 settled what revision 4 left open about far edges; the gaps below are what remains.
1. **Who handles `/.carlos/img/` (R3).** An armed box with a local route row for the host handles every `/.carlos/img/` request for it, answering 404 when the host does not catch. A box that is not armed handles nothing: with the route, the request reaches the app as today; without it, it is backhauled as today. Both asset catches never catch a path under `/.carlos/img/`, even for an app that declares `/.carlos/` as an asset folder.
2. **`h` without `w` when unsigned.** §4's rule reads "`h` ... in `sizes` and equal to `w`", but its count includes "the `h`-only forms". Settled: with `w` absent, `h` must be in `sizes`; with both present, `w` in `sizes` and `h == w`.
3. **Where the console keeps key state, and how a record gets keys (R1 P1-1).** One bucket object per app, `apps/<acct>/<app>/image-keys.json`, written only by the console under `s.lockApp`. A record is **created without keys**, on every path: some creations prepare a body, release the lock and publish it later (`finishCopiesClaimCreate`, `allocRecordLocked` on create and on recovery replay), and a prepared body must not change. Keys reach a record only through `provision.SetRecordImageKeys`, called by `applyImageKeysLocked` with the state read under the same lock hold. So no record can ever carry key state older than the latest completed change; one that misses its keys holds none, and signed URLs fail closed (403) on that instance until a converge gives them. Convergence: every publication path calls `applyImageKeysLocked` right after its write, the key doors' fan-out ends with a re-list, and the ship door converges the app.
4. **Retrying a partial key change (R1 P1-4).** `carlos images key <app>` on an app that already has a key re-converges the existing state everywhere (config value, every record) and prints the current `kid`; it never rotates. The console holds no private key, so the retry never needs plaintext: the state keeps the envelope and the fingerprint it was sealed to, and the config value is that same envelope reapplied as a sealed `appconfig.Var`. A delete is idempotent: with no state left it still unsets the config value and clears every record, and answers success.
5. **(Paul) Apps whose instances cannot receive the key (R3 P2-2).** Mint and rotation are refused, before anything changes, for an app with any instance bound to an owned config environment (an owned bundle takes nothing from the default bundle, `internal/appconfig/environments.go`), naming those instances; and for an app whose config sealer (`s.sealKeyFor`) is not the deployment key or does not seal bound (v2) envelopes (a fleet with its own secrets key). Unsigned declared sizes still work for both. Ensure-on-an-existing-key and delete are never refused. For every other app one envelope serves both the record entry and the config value.
6. **`--no-image-sizes` is on `carlos deploy` only**, as `--no-assets` is: `carlos ship` reads no saved defaults, so the flag would do nothing there.
7. **`carlos images url` prints a root-relative URL** (`/.carlos/img/...`), valid on every hostname of the app. `<app>` is used to read the serving builds' declared sizes from the status door, so an unsigned URL outside them gets a notice.
8. **A helper connection that closes before the edge finished writing the request** (systemd's socket at `MaxConnections`) is busy (503), not `invalid`. One that closes after the request was written and before a reply header is `invalid`.
9. **Refusals 400, 403, 404, 405** carry no `Carlos-Image` header and the plain status text as body. The spec lists `Carlos-Image` values only for 422, 503 and served answers.
10. **Engine version and AVIF availability** reach the edge through an `info` operation on the wire at arming, so plan 1 is engine-neutral. Bucket rates are constants in v1 (no env override); only `CARLOS_IMAGE_SLOTS` is configurable.
11. **Variant keys reuse `assetcache.Key`** with `Path = "img:v1|<options>|<class>|<engine>|<source path>"`. A real asset path always starts with `/`, so no variant key equals an asset key, and `Gen` stays the asset generation, so purge and the sweep drop variants with their sources (spec §11).
12. **Worker exit and admission, in one place (R1 P1-8, R2 P1-1, R3 P2-3).** The worker reads its connection for the whole job and, on EOF or any byte past the request, cancels and exits after a grace (`os.Exit`), whatever the engine is doing (plan 2). The edge never closes first: to abort it half-closes (`CloseWrite`). `runImageJob` owns the job's `release(proven bool)` callback: after the reply, or after an abort, it reads to EOF, calls `release` exactly once with whether EOF came within `imagewire.WorkerExitGrace` plus 1 s, and only then closes the connection. A failed dial is unproven, whatever its error, since it can fail after connecting (Paul, 2026-12-14); only a job that tried no dial is proven without seeing its connection end. `imageAdmission` owns the accounting and never compares against a count: an unproven exit keeps its slot held and puts admission into **draining** (no new job, 503 `busy`) until `systemctl` reports **zero** `carlos-image@` units, the `internal/dbreads/admission.go` rule; at zero every uncertain slot is released. Admission also starts draining, so a previous agent's workers drain first.
13. **A policy and route snapshot that disagree (R1 P1-2)** answer 503 `busy` on the image handler (they converge within seconds) and are never forwarded to the app.
14. **Two scrub lists (R3 P2-4).** `Carlos-Image` does **not** join `clientScrubVocabulary`, which the backhaul's response scrub uses, so a verified home's value reaches the visitor. A second list, `appScrubVocabulary` (`clientScrubVocabulary` plus `Carlos-Image`), is what every boundary that passes an **app's** response uses: the proxy's `responseModifier`, `assetStoredHeader` (which the page cache calls too) and `assetInformationalScrub` where it wraps an app proxy (the activator is reached through `up.proxy`, so it is covered there). On `main` the scrub helpers are shared by the app and backhaul boundaries (`stripAssetTrailers` by `responseModifier` and `scrubBackhaulResponse`; `assetInformationalScrub` wraps app proxies and the backhaul; `assetResultWriter` wraps `farForward`), so Task 11 gives them the list as a parameter rather than adding a site. `scrub_guard_test.go` checks every app-boundary site iterates `appScrubVocabulary` and every backhaul site `clientScrubVocabulary`. A home on an older release does not strip its app's `Carlos-Image`; that value is only the app's own claim about its own response (spec §6).

15. **The source path meets the app's edge rules (2026-12-13).** `edgeRulesAdmit` checks `PrivatePath` and the reserved request headers against `r.URL.Path`, which for an image request is `/.carlos/img/...`, so the source path itself is never checked. The image handler answers 404 for a source path that `up.rules.PrivatePath` matches (before any lookup), and the headless source fill drops the app's reserved request headers as the ordinary path does. Plan's call; it keeps R3's "every existing gate" true for the source.

## Review Focus

1. **A real browser's `Accept`.** Chrome sends `image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8`; Safari 17 `image/webp,image/avif,image/jxl,image/heic,image/heic-sequence,video/*;q=0.8,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5`; curl `*/*`; a crawler often none. A person expects AVIF, AVIF, the engine's best, and the engine's best. Test: Task 3, `TestFormatClassForRealBrowsers`.
2. **The helper socket refusing a connection** because the previous job has not been reaped yet. A person expects a brief 503 `busy`, never a cached or 422 `invalid`. Test: Task 8, `TestHelperRefusedConnectionIsBusy`, and Task 10, `TestRefusedHelperAnswersBusyAndStoresNothing`.
3. **A `HEAD` that arrives first for a variant.** A person expects the resized output's headers and length, and a stored variant the next `GET` hits. Test: Task 10, `TestHeadFirstStoresTheVariant`.
4. **The same signed URL on an alias or a custom domain of the app.** A person expects it to work (the signature is not host-bound) and to make that hostname's own variant. Test: Task 10, `TestSignedPathWorksOnAnAlias`.
5. **A source the asset cache holds with a gzip copy** (an SVG or a JPEG served with `Vary: Accept-Encoding`). A person expects the transform and the passthrough to use the identity bytes, never the gzip copy, and a passthrough to keep gzip negotiation as an asset hit would. Test: Task 10, `TestTransformReadsTheIdentityBody`.

## Census impact

Expected; `make census-card` is authoritative and Task 16 reconciles it.
- **Root-read census (`TestPlan14RootReadCensus`).** One overlay through the #369 process: CLAIMS file `docs/superpowers/notes/census-claims-edge-image-resize-1.tsv`, `make census-propose NAME=edge-image-resize-1 CLAIMS=<file>`, card `docs/superpowers/notes/census-proposal-edge-image-resize-1.md`.
  - **No root unit gains a read.** Revision 5 removed the rollback fence, so `systemApplier.install`, `carlos-edge.service` and every root verb are untouched.
  - **Changed units, re-frozen with their dispositions:** `internal/host/assetmanifests.go` `assetManifestCache.paths` and the new `assetManifestCache.declared` (authority, `F,J1`, the same `release.GetManifest` read); `internal/host/assetpolicy.go` `assetPolicy.decide`, `assetPolicy.buildSnapshot` (sizes in the box's own snapshot; nothing new published); `internal/host/cachearm.go` `armEdgeCaches` (arming; it moved out of `runAgent`); `internal/provision/reconcile.go` `RouteFor`, `convergeOwned`; `internal/registry/registry.go` `Registry.Fingerprint`, `Registry.SnapshotFingerprint`, `upsertRoute`, `scanRoute`; `internal/edge/edge.go` `Edge.ServeHTTP` (the local image hook); `internal/edge/assetcatch.go` `Edge.localAssetCatch`, `Edge.farAssetCatch` (the `/.carlos/img/` exclusion); the app-boundary scrub sites (`internal/edge/cookiescope.go` `Edge.responseModifier`, `assetStoredHeader` in `assetadmit.go`, which the page cache also calls (`pagerecord.go`), and the shared helpers in `assetcatch.go` that Task 11 parameterises: `stripVocabularyExcept`, `stripAssetResponseHeaders`, `stripAssetTrailers`, `assetInformationalScrub`, `assetResultWriter`).
  - **New units** in `internal/edge/image*.go`, `internal/host/imagearm.go`, `internal/imageurl`, `internal/imagewire`: `new`, written `legacy` / `accepted-legacy`.
  - **Envelopes re-pinned:** `.`, `internal/release`, `internal/provision`, `internal/registry`, `internal/host`, `internal/edge`, `internal/usage`, and the new `internal/imageurl`, `internal/imagewire`. Task 16 checks the list against `git diff --stat origin/main -- '*.go' ':!*_test.go'`.
- **Record-write census (`TestPlan9B8RecordWriteCensus`).** New `provision.SetRecordImageKeys` (class `record-writer`, `key:updateRecord`), the console's `imageKeysFanOut` and `applyImageKeysLocked` (record-writer, naming `RecordsPrefix` and `SetRecordImageKeys`), and the CLI clients `apiSession.imagesKey`, `apiSession.imagesRotateKey` (`key-site`, `lit:images`). Re-digest every publication path Task 6 changes (each gains an `applyImageKeysLocked` call after its write; none changes the body it writes). New layer `edgeImageResize1WriteCensusInventory()` on whichever inventory the test calls at the merge (`emailUndeclareWriteCensusInventory` on 2026-12-13; `edge_rules_census_test.go` is a close template), in `internal/provision/edge_image_resize_1_census_test.go`, with a one-line review comment per unit as `edge_page_cache_1_census_test.go` does.
- Reviewer: Astra (the author family is Claude). Verdicts recorded on #280 with the tip.

## Copy strings

Task 0 drafts every row as `pending` in `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md` and runs the copy review. The draft text lives in the record, not here. Plan 2 adds IMG-29 onward.

| id | where | what it says |
|---|---|---|
| IMG-1 | `cli.go`, `deploy.go` | `--image-sizes` flag help |
| IMG-2 | `deploy.go` | `--no-image-sizes` flag help |
| IMG-3 | `internal/release/assets.go` | sizes list empty or over 8 |
| IMG-4 | `internal/release/assets.go` | a size outside 16 to 4096 |
| IMG-5 | `internal/release/assets.go` | a size listed twice |
| IMG-6 | `cli.go` (`imageSizesFlag.Set`) | a size that is not a whole number |
| IMG-7 | `internal/release/assets.go` | sizes declared with no asset folders |
| IMG-8 | `deploy.go` | `--image-sizes` and `--no-image-sizes` together |
| IMG-9 | `deploy.go` | saved `imageSizes` ignored for a static deploy |
| IMG-10 | `internal/console/apiship_assets.go` | a re-ship of a version with different sizes refused |
| IMG-11 | `apimode.go` (`checkAssetsEcho`) | the console stored the release without the sizes: it predates them; nothing promoted |
| IMG-12 | `images_cli.go` | key ready: names the `kid`, says the app reads `CARLOS_IMAGE_KEY` after its next restart |
| IMG-13 | `images_cli.go` | rotated: new `kid`, previous `kid` still accepted until the next rotation |
| IMG-14 | `images_cli.go` | deleted: signed URLs stop within about a minute, within an hour on a box that cannot read the bucket |
| IMG-15 | `images_cli.go` | partly applied: names what was not updated and the command that finishes it |
| IMG-16 | `internal/console/apiimages.go` | rotate with no key: run `carlos images key` first (a delete with no key succeeds and finishes any partial delete) |
| IMG-17 | `internal/console/apiimages.go` | an app on a fleet with its own secrets key cannot have an image key yet (gap 5, Paul) |
| IMG-18 | `images_cli.go` | `url` notice: unsigned and outside the declared sizes, so it will be refused; sign it or declare the size |
| IMG-19 | `images_cli.go` | `url`: `CARLOS_IMAGE_KEY` is not `<kid>.<key>` |
| IMG-20 | `images_cli.go` | `url`: neither `--w` nor `--h` given |
| IMG-21 | `images_cli.go` | `url`: `--fit cover` needs both `--w` and `--h` |
| IMG-22 | `images_cli.go` | `url`: a value out of range, naming the flag and its range |
| IMG-23 | `images_cli.go` | `url`: the source path is not a clean path starting with `/` |
| IMG-24 | `apimode_images.go` | this console predates `carlos images` |
| IMG-25 | `assets_cli.go` | status column heads `SIZES` and `KEYS`, and the `no key` cell |
| IMG-26 | `docs/site/cli.md` | `### carlos images` section |
| IMG-27 | `docs/site/cli.md` | the `--image-sizes` paragraphs under `carlos ship` and `carlos deploy` |
| IMG-28 | `internal/console/apiimages.go` | mint or rotation refused: these instances read an owned config environment, which cannot receive the key yet; names them (gap 5, Paul) |
| IMG-42 to IMG-44 | `images_cli.go` | Task 14: the key was there already; a partly applied delete; instances the console could not list |
| IMG-45 to IMG-54 | `images_cli.go` | Task 14: the usage, the flags' help, and the direct bucket mode refusal |

## File structure

| File | Responsibility |
|---|---|
| `internal/imageurl/options.go` (create) | `Options`, `ParseOptions`, `Canonical`, `WithoutSig`, `SplitURL`, `UnsignedAllowed`. |
| `internal/imageurl/sign.go` (create) | `Key`, `NewKey`, `ParseKeyValue`, `Sign`, `Verify`, `ValidKid`; `testdata/sign-vectors.json`. |
| `internal/imageurl/accept.go` (create) | `Class`, `Acceptable`, `FormatClass`. |
| `internal/imagewire/wire.go`, `slots.go` (create) | `Request`, `Reply`, framing, limits, `ValidEngine`, `WorkerExitGrace`, `SlotsFrom`. |
| `internal/imagewire/imagewiretest/stub.go` (create) | The stub helper and its behaviours. |
| `internal/release/assets.go`, `release.go` (modify) | `Assets.Sizes`, `ValidImageSizes`. |
| `cli.go`, `deploy.go`, `config.go`, `apimode.go` (modify) | Flags, saved default, meta, echo. |
| `internal/console/apiship_assets.go` (modify) | Ship-door sizes check, re-ship compare, echo, key convergence. |
| `internal/provision/imagekeys.go` (create), `provision.go`, `reconcile.go` (modify) | `ImageKey`, `Record.ImageKeys`, `SetRecordImageKeys`, encode/decode, convergence. |
| `internal/registry/registry.go` (modify) | Column `image_keys`, `SetImageKeys`, Fingerprint. |
| `internal/console/apiimages.go` (create), the record publication paths, `routedecls.go` (modify) | Key state, doors, fan-out, `applyImageKeysLocked`. |
| `internal/host/assetmanifests.go`, `assetpolicy.go` (modify), `internal/edge/assettypes.go` (modify) | The box's own sizes for a host, from its served builds. |
| `internal/edge/imagekeys.go` (create) | Key cache over the route row's entries, and authorisation. |
| `internal/edge/imageadmit.go` (create) | Slots, shares, buckets, queue, worker-exit accounting. |
| `internal/edge/imagehelper.go` (create) | Helper client: dial, job, bounded read into a reservation, exit proof. |
| `internal/edge/imageserve.go`, `imagesource.go`, `imagearm.go` (create), `edge.go`, `assetcatch.go`, `assetadmit.go`, `cookiescope.go`, the page cache's scrub (modify) | The handler, source acquisition, arming, the two scrub lists, exclusions. |
| `internal/usage/edge.go`, `usage.go`, `internal/edge/usagemeter.go`, `internal/console/economicspass.go` (modify) | Meters. |
| `internal/host/imagearm.go` (create), `agent.go` (modify) | Arming. |
| `images_cli.go` (create), `assets_cli.go`, `commands.go`, `parity/parity.tsv`, `docs/site/cli.md` (modify) | CLI and docs. |
| `approved_image_resize_copy_test.go`, `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md` (create) | Copy gate and record. |

---

### Task 0: Copy record, gate and review

**Files:**
- Create: `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`, `approved_image_resize_copy_test.go`

**Interfaces:**
- Produces: `imageResizeCopyBuilt []string`, extended by each task that writes a row; `imageResizeCopyIDs` pinned to IMG-1 to IMG-28 (plan 2 extends it).

- [ ] **Step 1:** Write the record in the page cache record's format (one table per heading, columns `id | file | text | status`), rows IMG-1 to IMG-28 drafted from the spec and the table above, every row `pending`. Neutral examples only.
- [ ] **Step 2:** Write `TestImageResizeCopyInventory` and `TestImageResizeCopyBuiltRowsAreApprovedAndPresent`, copying `approved_page_cache_copy_test.go`'s shape (`parseCopyTable`, the `IMG-[0-9]+` pattern, the em dash rule). `imageResizeCopyBuilt` starts empty.
- [ ] **Step 3:** Run `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [ ] **Step 4:** Run the `copy-review` skill on the 28 rows. Apply Paul's edits verbatim, mark rows `approved`, save the approved JSON beside the record (`2026-11-10-edge-image-resize-copy-approved.json`). A row he defers stays `pending`, and the task that builds it waits.
- [ ] **Step 5:** Commit.

### Task 1: Option grammar, canonical form and the unsigned allowance

**Files:**
- Create: `internal/imageurl/options.go`, `internal/imageurl/options_test.go`

**Interfaces:**
- Produces:
  - `const Prefix = "/.carlos/img/"`
  - `type Options struct { W, H, Q int; Fit, F, Sig string }` (zero or `""` means absent; `Fit` is `""` or `"cover"`, `F` is `""`, `"avif"`, `"webp"`, `"jpeg"` or `"png"`)
  - `func SplitURL(u *url.URL) (opts, source string, ok bool)`: false unless `u.RawPath == ""` (the asset rule, P2-11) and `u.Path` starts with `Prefix`; `opts` is the next segment, `source` the rest beginning with `/`; ok false when either is empty. The handlers call only this, never a string form
  - `func ParseOptions(seg string) (Options, error)`: the §3 grammar; the error is a diagnostic
  - `func (o Options) Canonical() string` and `func (o Options) WithoutSig() string` (the signed string)
  - `func CanonicalSource(p string) bool` (the asset rule on the source path alone: no `%`, equal to its `path.Clean` with a trailing slash restored)
  - `func UnsignedAllowed(o Options, sizes []int) bool`

- [ ] **Step 1: Write the failing tests.** `TestParseOptionsTable`: accepts `w=80`, `h=80`, `w=80,h=80`, `w=80,h=80,fit=cover`, `w=4096,q=100,f=png`, `w=1,h=1,fit=cover,q=1,f=avif,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAAA`; refuses `""`, `fit=cover`, `w=80,fit=cover`, `h=80,fit=cover`, `w=80,fit=inside`, `w=80,f=auto`, `h=80,w=80`, `w=80,w=80`, `w=080`, `w=0`, `w=4097`, `q=0`, `q=101`, `w=80,x=1`, `w=80,`, `,w=80`, `w=+80`, `w=8 0`, `W=80`, `w=80,f=gif`, `w=80,s=`, `w=80,s=x,q=5`. `TestCanonicalRoundTrips` (every accepted string re-canonicalises to itself). `TestWithoutSigDropsOnlyS`. `TestSplitURL` over requests built with `httptest.NewRequest` (`/.carlos/img/w=80/media/a.jpg` gives `w=80`, `/media/a.jpg`; `/.carlos/img/w=80`, `/.carlos/img//media/a`, `/.carlos/img/w=80/media/%61.jpg` and `/.carlos/img/w%3D80/media/a.jpg` are not ok). `TestCanonicalSource` (`/media/a.jpg` yes; `//media/a`, `/media/./a`, `/media/../a`, `/media/%61` no). `TestUnsignedAllowedTable` with `sizes=[48,80]`: `w=80` yes; `h=80` yes; `w=80,h=80` yes; `w=80,h=80,fit=cover` yes; `w=80,h=48` no; `w=81` no; `w=80,q=50` no; `w=80,f=webp` no; any request with `sizes=nil` no.
- [ ] **Step 2:** Run `go test ./internal/imageurl/ -run 'TestParseOptions|TestCanonical|TestWithoutSig|TestSplitURL|TestUnsignedAllowed' -count=1`. Expected: FAIL (package missing).
- [ ] **Step 3:** Implement. Parse by splitting on `,` then `=`; reject anything a canonical re-render would not reproduce byte for byte (that one rule covers order, repeats, leading zeros, spelled defaults). `s` is validated only for shape here (`<8 base32>.<22 base64url>`); Task 2 owns its meaning.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 2: The signature and its shared vectors [RISKY+F (signature)]

**Files:**
- Create: `internal/imageurl/sign.go`, `internal/imageurl/sign_test.go`, `internal/imageurl/testdata/sign-vectors.json`

**Interfaces:**
- Consumes: `Options.WithoutSig` (Task 1).
- Produces:
  - `type Key struct { Kid string; Secret []byte }`
  - `func NewKey() (Key, error)`: 5 random bytes encoded lowercase base32 without padding (8 characters, alphabet `abcdefghijklmnopqrstuvwxyz234567`), and 32 random bytes, both from `crypto/rand`
  - `func (k Key) Value() string` (`<kid>.<base64url key>`, base64url without padding) and `func ParseKeyValue(v string) (Key, error)` (its inverse; refuses a bad `kid`, a secret that is not 32 bytes, padding, whitespace)
  - `func ValidKid(s string) bool`
  - `func Sign(k Key, optionsWithoutSig, sourcePath, rawQuery string) string`: the spec's formula, the MAC truncated to 16 bytes, base64url without padding (22 characters), prefixed `<kid>.`
  - `func Verify(keys []Key, optionsWithoutSig, sourcePath, rawQuery, s string) bool`: finds the key whose `Kid` matches, compares with `hmac.Equal`; false for an unknown `kid`, a bad shape, or any field containing `\n`

- [ ] **Step 1: Write the failing tests.** `TestSignMatchesVectors` reads `sign-vectors.json` (at least six vectors: square avatar, `h` only, a raw query with `&` and `%2F`, an empty query, `q=90,f=png`, a source with a trailing slash; every positive vector's `options` must round-trip unchanged through `ParseOptions` and `Canonical`, checked by `TestVectorsAreCanonical`) and checks `Sign` equals each `s`. Compute the expected values once, independently of `Sign`: a short Python script under `$TMPDIR` run with `python3 -I` (`hmac.new(key, msg, 'sha256').digest()[:16]`, `base64.urlsafe_b64encode(...).rstrip(b'=')`), with the command recorded in the commit message and the script deleted. Each vector is `{"key":"<kid>.<base64url key>","options":"...","source":"...","query":"...","s":"..."}`; plan 2's docs recipes run against the same file. `TestVerifyAcceptsCurrentAndPrevious`; `TestVerifyRefusesRetiredKey`; `TestVerifyRefusesEachChangedField` (options, source, query, one flipped signature bit, a different `kid`); `TestRawQueryIsByteExact` (`a=%2F` and `a=/` sign differently); `TestNewKeyShape` (two calls differ; `ValidKid`; 32 bytes); `TestParseKeyValueRoundTrips` and `TestParseKeyValueRefusesTable`.
- [ ] **Step 2:** Run `go test ./internal/imageurl/ -run 'TestSign|TestVerify|TestVectorsAreCanonical|TestRawQuery|TestNewKey|TestParseKeyValue' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. The MAC input is `"carlos-img-v1\n" + optionsWithoutSig + "\n" + sourcePath + "\n" + rawQuery`, exactly.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra and Fable review (signature family).

### Task 3: `Accept` negotiation and the format class

**Files:**
- Create: `internal/imageurl/accept.go`, `internal/imageurl/accept_test.go`

**Interfaces:**
- Produces:
  - `type Class string`; `const ClassAVIF Class = "avif"`, `ClassWebP = "webp"`, `ClassJPEG = "jpeg"`, `ClassPNG = "png"`, `ClassLegacy = "legacy"`
  - `func Acceptable(h http.Header, mediaType string) bool` (`mediaType` is `image/avif` or `image/webp`)
  - `func FormatClass(o Options, h http.Header, avifOK bool) Class`: explicit `F` is its own class; else AVIF when `avifOK` and acceptable, else WebP when acceptable, else `ClassLegacy`

- [ ] **Step 1: Write the failing tests.** `TestAcceptableTable`: no `Accept` header accepts both; `image/avif` alone; `image/*`; `*/*`; `image/avif;q=0, image/*` refuses AVIF and accepts WebP; `image/*;q=0, image/avif` accepts AVIF only; `text/html` accepts neither; `IMAGE/AVIF` (case); `image/avif;q=0.000`; `image/avif;q=abc` (a malformed q ignores that range); two `Accept` lines, one carrying `image/webp`; `image/avif;level=1;q=0.5` (parameters other than q ignored). `TestFormatClassForRealBrowsers` (Review Focus 1) with the Chrome, Safari 17, curl and empty values above, each with `avifOK` true and false. `TestExplicitFormatIgnoresAccept`.
- [ ] **Step 2:** Run `go test ./internal/imageurl/ -run 'TestAcceptable|TestFormatClass|TestExplicitFormat' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement, following the header-line handling of `internal/edge/compress.go:26` (`acceptsGzip`), but with media-range specificity: `image/avif`, else `image/*`, else `*/*`.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 4: Declared sizes: manifest, ship, deploy, console door and the saved default

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** `internal/release/assets.go`, `config.go` and `apiship_assets.go` are unchanged. More ship paths now carry the `assets` block, and each needs sizes: `shipAssetsBlock` (`cli.go`) is called from `cli.go`, `apimode.go` and `apimode_rootfs.go`; `checkAssetsEcho` from `apimode.go`, `apimode_rootfs.go` and the new `ship_from_release.go` (`fromReleaseMeta.Assets`, `checkFromReleaseAnswer` need the IMG-11 echo check too); the console's `refuseAssetsConflict` from `apicli.go` and `apiship_rootfs.go`. The direct-mode paths `directShipAssetGens` (`cli.go`, `ship_rootfs.go`) carry them too. The API meta is a positional struct ending in `shipMail`; sizes ride inside its `assets` block, so it gains no field. `deployImageSizes`, `imageSizesFlag` and the `apiSession` code go in a new file (`image_sizes.go`): `apimode.go` and `runDeploy` are at their code-health caps. Add tests for the rootfs and from-release paths beside the plain ship.

**Files:**
- Modify: `internal/release/assets.go` (`Assets`, a new `ValidImageSizes`), `internal/release/release.go` (`validateManifest`), `cli.go` (`runShip`, direct-mode manifest, API meta), `deploy.go` (`deployAssets` beside a new `deployImageSizes`), `config.go` (`cliConfig`, `loadConfig`, `overlayDestination`), `apimode.go` (`apiSession.shipImageSizes`, meta, `checkAssetsEcho`), `internal/console/apiship_assets.go` (`refuseBadAssets`, `shipAssetsMatch`, `addAssetsEcho`)
- Test: `internal/release/assets_test.go`, `ship_assets_test.go`, `deploy_assets_test.go`, `config_test.go`, `internal/console/apiship_assets_test.go`

**Interfaces:**
- Produces:
  - `Assets.Sizes []int \`json:"sizes,omitempty"\``
  - `func ValidImageSizes(sizes []int, paths []string) error` (nil for nil; errors IMG-3, IMG-4, IMG-5, IMG-7)
  - `type imageSizesFlag []int` (root; `Set` parses `48,80`, error IMG-6)
  - `cliConfig.ImageSizes []int \`json:"imageSizes,omitempty"\``
  - `func deployImageSizes(flagSet bool, flag []int, none bool, saved []int, kind string) (sizes []int, notice string, err error)` (rules as `deployAssets`: IMG-8, IMG-9)
  - `apiSession.shipImageSizes []int`, sent inside meta `assets` as `sizes`
  - `checkAssetsEcho` gains a sizes argument and refuses with IMG-11 when sizes were sent and not echoed

- [ ] **Step 1: Write the failing tests.** `TestValidImageSizesTable` (accepts `[16]`, `[4096]`, eight distinct; refuses `[]` as a present-but-empty list from a flag, nine entries, `15`, `4097`, `0`, a duplicate, sizes with no paths). `TestManifestWithoutSizesIsByteIdentical` (the golden from `golden_test.go`). `TestShipDirectModeEmbedsSizes`; `TestShipRefusesBadSizesBeforeUpload`; `TestAPISessionShipCarriesSizesInMeta`. Console: `TestAPIShipCarriesSizesIntoTheManifest`, `TestAPIShipRefusesBadSizes` (a CLI that skipped the check), `TestAPIShipRefusesSizesWithoutPaths`, `TestAPIShipRefusesResizingAReship` (IMG-10, 409), `TestAPIShipEchoesSizes`. `TestDeployImageSizesResolution` (table as `TestDeployAssetsResolution`). `TestConfigLoadsImageSizes` and `TestConfigRewritesPreserveImageSizes`. `TestOlderConsoleWithoutSizesEchoIsRefused` (IMG-11).
- [ ] **Step 2:** Run `go test ./internal/release/ -run 'TestValidImageSizes|TestManifestWithoutSizes' -count=1`, `go test . -run 'TestShip.*Sizes|TestAPISessionShipCarriesSizes|TestDeployImageSizes|TestConfig.*ImageSizes|TestOlderConsoleWithoutSizes' -count=1` and `go test ./internal/console/ -run 'TestAPIShip.*Sizes|TestAPIShipRefusesResizing' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. `validateManifest` calls `ValidImageSizes` beside `ValidAssetPaths`. `offerSaveProjectDefaults` offers to save `imageSizes` when the run used `--image-sizes`. Add IMG-1 to IMG-11 to `imageResizeCopyBuilt`.
- [ ] **Step 4:** Run the three commands. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 5: Image keys on records and route rows

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** The column recipe comment still says six places, and there are more: `internal/registry/forward.go` (`forwardShape`, the `ForwardColumn` list and `InertForward`, where `image_keys` is classed `forbidden` as `PagesOff` is, or `TestForwardShapeClassesEveryField` fails); `Fingerprint`'s explicit SELECT list plus a tagged `if != ""` fold as `pages_off` does; `snapshotWhenSetCols` for `SnapshotFingerprint` (else every box re-snapshots); `remote_dispatch.go`'s `remoteRequest` field and dispatch case. `SetPages` (registry and `reconcile.go`) is the closer precedent than `SetAssets`; `shapeMismatch` already ignores asset and page columns. `appconfig.CheckEnvelope` now accepts v1, CSB2 and CSB3: `ValidImageKeys` requires a bound envelope, CSB2 or CSB3, by its prefix: `appconfig` imports `provision`, so provision cannot call `EnvelopeVersionOf`; the console checks each state entry with `CheckEnvelope` and requires `EnvelopeVersionOf` to be CSB2 (the version the config door takes) before it trusts or writes key state (Task 6). Built this way in 5aadf742a. `registry.go` and `reconcile.go` are over 3,000 lines: new functions go in `internal/registry/imagekeys.go` and the provision file.

**Files:**
- Create: `internal/provision/imagekeys.go`, `internal/provision/imagekeys_test.go`
- Modify: `internal/provision/provision.go` (`Record`), `internal/provision/reconcile.go` (`RouteFor`, `convergeOwned`, the shape-mismatch check), `internal/registry/registry.go` (the six-edit column recipe in the comment above `routeCols`, `SetImageKeys`, `Fingerprint`, `SnapshotFingerprint`, `upsertRoute`), `internal/registry/remote_dispatch.go` if it lists columns
- Test: `internal/registry/registry_test.go`, `internal/provision/reconcile_test.go`

**Interfaces:**
- Produces:
  - `type ImageKey struct { Kid string \`json:"kid"\`; Sealed string \`json:"sealed"\` }`
  - `Record.ImageKeys []ImageKey \`json:"image_keys,omitempty"\`` (current first, at most two)
  - `func ValidImageKeys(keys []ImageKey) error` (at most 2, `imageurl.ValidKid`, distinct kids, `appconfig.CheckEnvelope` on each `Sealed`)
  - `func EncodeImageKeys(keys []ImageKey) string` (canonical JSON, `""` for none) and `func DecodeImageKeys(s string) ([]ImageKey, error)`
  - `func SetRecordImageKeys(ctx context.Context, s release.Store, acct, app, host string, keys []ImageKey) error` (on `updateRecord`; `errRecordUnchanged` when equal; not-found verbatim)
  - `Route.ImageKeys string` (the encoded list); `func (r *Registry) SetImageKeys(host, keys string) error`

- [ ] **Step 1: Write the failing tests.** `TestRecordWireShapeIsAdditive` gains the field. `TestValidImageKeysTable`. `TestEncodeImageKeysIsCanonical`. `TestSetRecordImageKeysRoundTrip` and `TestSetRecordImageKeysUnchangedWritesNothing`. `TestUpsertRoundTripsAllColumns` covers `image_keys`. `TestFingerprintSeesImageKeys`. `TestRouteForCarriesImageKeys`; `TestReconcileConvergesImageKeys` (a record whose keys change converges the row through `convergeOwned`); `TestShapeMismatchIgnoresImageKeys`; `TestOldRegistryWithoutTheColumnMigrates`.
- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestRecordWireShape|TestValidImageKeys|TestEncodeImageKeys|TestSetRecordImageKeys|TestRouteForCarriesImageKeys|TestReconcileConvergesImageKeys|TestShapeMismatchIgnoresImageKeys' -count=1` and `go test ./internal/registry/ -run 'TestUpsertRoundTripsAllColumns|TestFingerprintSeesImageKeys|TestOldRegistryWithoutTheColumn' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement on the `AssetGen` pattern: the column, `SetImageKeys`, `convergeOwned` calling it beside `SetAssets`, `Fingerprint` hashing the column only when non-empty (so a registry that never sets it fingerprints as before, as `pages_off` does).
- [ ] **Step 4:** Run both commands. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 6: Console key state, doors and fan-out [RISKY+F (keys)]

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** Every named site still exists. Record creation now also runs through funnels, which are the better hook points: `createRecordMarked`/`createRecordMarkedLocked` (`hostsused.go`), `createRecordWithLifetime`/`createRecordWithLifetimeLocked`, and `createSeedRecord` (`apiinstanceseed.go`, now also reached from the seed-file door `seedfile.go`); `demo_publish.go`, `demo_claim_seed.go` and `domainattach.go` go through them. `sizedCreateRecord` (`apiprocesssize.go`) edits a body before publication at `hostsused.go` and `copiespublication.go`; it must not add keys. Read-modify-write writers that keep `ImageKeys` by carrying the body (`replicadeploy.go`, `apifleetseeds.go`, `seedfile.go`, `instancelabel.go`) need no call but the witness must see them unchanged. The doors also need: an entry in `linkedPolicies` (`linkedpolicy.go`), written `linkedRefuse`; a `route ...` entry in `claim_invariant_fixtures_test.go` beside `testdata/claim-routes.txt`; kind `kindCLI` (refuses team credentials, as `config/effective` does); and the app-setting write path `appSettingMutation`/`appSettingMutationAs` (`claim_route_writes.go`), which takes `lockApp` and admits the app's lifetime and link, instead of a bare `defer s.lockApp(...)()`. App deletion is `purgeSweep` (`release/trash.go`), which removes every key under `apps/<acct>/<app>/` but the kept ones, so `image-keys.json` goes; `TestDeletedAppLosesItsImageKeyState` pins that. The record-lock witness is `witnessRecordWritesLocked` in `record_write_lock_test.go`.

**Built (2026-12-13, round 1 review):** On a host-claim console (`Config.HostClaim`) the three doors answer the `claimUnsupported` 409 (`msgImageKeysClaimUnsupported`) and the ship skips the convergence. Host claims are shelved and off by default; their create and recovery paths publish records through the claim mutation boundary, which has no permitted way to add keys after publication yet, so they are not hooked. Paul settled this on 2026-12-14: v1 leaves these consoles out, with the refusal IMG-41. The ship converges keys whenever the app has key state (declared assets or not); with none it stops after that one read, and a partial delete is finished by the delete door. A create costs one more S3 read (the key state under the app lock). Ensure with existing state still refuses an app that is now on a fleet (IMG-17). The retry for a partial mint or rotation is the ensure door, for a partial delete the delete door, never a second rotation; Task 14's IMG-15 `<command>` must say so.

**Files:**
- Create: `internal/console/apiimages.go`, `internal/console/apiimages_test.go`, `internal/console/image_keys_witness_test.go`
- Modify: `internal/console/routedecls.go` (three routes beside the asset doors); every console path that publishes an instance or sidecar record body, each gaining an `applyImageKeysLocked` call **after** its write and before it releases `s.lockApp`, its body untouched: `finishClaimCreate` (covers the plain claim create and `finishCopiesClaimCreate`), `allocRecordLocked` (lifetimes create and every recovery replay in `lifetimes_recovery.go`), `domainattach.go`, `hostsused.go`, `replicacoordinator.go` (both sites), `apiinstanceseed.go`, `apiinstanceimport.go`, `claim_first_route.go`; `internal/console/apiship_assets.go` (`mintShippedAssets` also converges image keys); `internal/console/testdata/claim-routes.txt`, the route census and invariant fixtures. The list is the code's today; the witness in Step 1 is what makes it complete.

**Interfaces:**
- Consumes: `imageurl.NewKey`, `Key.Value` (Task 2); `provision.ImageKey`, `SetRecordImageKeys`, `ValidImageKeys` (Task 5); `appconfig.Apply`, `appconfig.Sealer.Seal`; `s.sealKeyFor`.
- Produces:
  - Bucket object `apps/<acct>/<app>/image-keys.json`: `{"v":1,"keys":[{"kid":"...","sealed":"...","sealed_to":"<key fingerprint>","created_at":"..."}]}`, current first, at most two, CAS-written
  - `func (s *Server) applyImageKeysLocked(ctx context.Context, acct, app, host string) error`: the caller holds `s.lockApp(acct, app)`; reads the state and calls `provision.SetRecordImageKeys` with it (nil state: empty list). The **only** console code that gives a record keys
  - `func (s *Server) imageKeysFanOut(ctx context.Context, acct, app string) (results []imageKeyResult, complete bool)`: under the lock, `applyImageKeysLocked` for every record under `provision.RecordsPrefix`, continuing past failures, then one more listing that applies any record not yet seen
  - `POST /api/cli/apps/{account}/{app}/images/key` (ensure: mint if none, else converge), `DELETE /api/cli/apps/{account}/{app}/images/key` (idempotent), `POST /api/cli/apps/{account}/{app}/images/rotate-key`, each `Allow: svcrole.Allow(svcrole.Operate)`; reply `{"kid","previous_kid","config":{"ok","error"},"instances":[{"host","ok","error"}],"complete"}`
  - Each door: `defer s.lockApp(acct, app)()`; read state; compute; write state first; apply the config value; fan out; bump the serial; audit once. The config value is `appconfig.Var{Kind: "secret", Envelope: <current entry's sealed>, SealedTo: <its sealed_to>}` applied with `appconfig.Apply` to the default bundle, or `CARLOS_IMAGE_KEY` unset when there is no current entry. Nothing after the mint needs plaintext (P1-4).

Minting: `imageurl.NewKey`, then `v, err := sealer.Seal(Binding{acct, app}, []byte(key.Value()))` with the app's sealer, which must be the deployment key's and bound (gap 5, IMG-17 otherwise); and before that, mint and rotation list the app's records and `appconfig.EnvironmentOwners`, and refuse with IMG-28, naming every instance whose `Environment` is owned, before anything is drawn or written; the state entry stores `v.Envelope` as `sealed` and `v.SealedTo` as `sealed_to`, and the plaintext is dropped. The edge checks the `kid` inside the envelope against the entry's.

- [ ] **Step 1: Write the failing tests** (`newConsoleFixture`).
  - `TestImagesKeyMintsAndFansOut` (three instances: state has one entry; every record has it; the default bundle's `CARLOS_IMAGE_KEY` envelope equals the state's; serial bumped).
  - `TestImagesKeyTwiceConvergesWithoutRotating` (gap 4).
  - `TestKeyRetryAfterConfigFailureInAFreshConsole` (P1-4: the state write succeeds, the config write fails; a new `Server` over the same store, with no private key anywhere, runs `images key`: the config value is the state's envelope, no new `kid`).
  - `TestImagesRotateKeepsOnePrevious` and `TestRotateTwiceRetiresTheOldest`.
  - `TestImagesDeleteRemovesStateRecordsAndConfig` and `TestDeleteTwiceSucceedsAndFinishesAPartialDelete` (the first delete's second record write fails; the second delete, with no state left, clears it and answers complete).
  - `TestRotateWithNoKeyIsRefused` (IMG-16).
  - `TestFleetAppWithOwnKeyIsRefused` (IMG-17).
  - `TestOwnedEnvironmentRefusesMintAndRotationFirst` (R3 P2-2: an app with one instance on an owned environment; mint and rotation answer IMG-28 naming that instance, and the state, every record and every bundle are unchanged; ensure-on-an-existing-key and delete still succeed).
  - `TestRenderedConfigCarriesTheKey` (the resolved configuration an ordinary-environment instance receives through `appconfig`'s merge, not the raw default bundle, holds `CARLOS_IMAGE_KEY` after a mint and the new value after a rotation).
  - `TestFanOutReportsPartialAndKeyRetryCompletes` (a store wrapper fails the second record's write).
  - `TestEveryCreatedRecordIsKeyless` (the witness, `image_keys_witness_test.go`, installed in every console fixture beside `witnessRecordWritesLocked`: any console write that creates a record body carrying `image_keys`, or changes `image_keys` from anywhere but `applyImageKeysLocked`, fails the test, naming the key and the caller).
  - `TestEveryCreatedRecordEndsWithTheStateKeys` (the same witness, at the end of each fixture request: every record of an app with key state that the request created holds the state's keys, or the request reported the instance's key write as failed).
  - Rotation and deletion in each gap of a creation that publishes later: `TestRotationDuringThePrivateStorageGap` (pause `finishCopiesClaimCreate` before it reacquires the lock; rotate twice; let it finish: the published record ends with the current keys, never K0, and at no write did it carry a retired one); `TestDeletionDuringThePrivateStorageGap`; `TestRotationBeforeAllocationRecovery` (begin an allocation, rotate, then run `lifetimes_recovery`'s replay: the record ends with the current keys).
  - `TestCreationInterleavedWithRotationAtEachStep`: a store wrapper pauses a rotation after each of its writes (state, config, each record, the re-list) while an instance create runs from another goroutine; after both finish every record holds the state's keys (spec §5).
  - `TestShipConvergesImageKeys` (a record whose key write failed gets them at the next ship).
  - `TestDeletedAppLosesItsImageKeyState` (delete the app; recreate it; its records hold no entry; the bucket object is gone, through whatever prefix delete app deletion uses, which this test pins).
  - `TestSignerReadingTheKeyAfterRotationSignsValidURLs` (open the bundle's `CARLOS_IMAGE_KEY` with the test key, `imageurl.ParseKeyValue`, sign; `imageurl.Verify` against the opened record entries passes).
  - Route census, `TestEveryCLIDoorNamesItsRoles`, `witnessRecordWritesLocked` stays clean.
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'TestImages|TestKeyRetry|TestRotat|TestDelete|TestFleetAppWithOwnKey|TestOwnedEnvironment|TestRenderedConfig|TestFanOut|TestEveryCreatedRecord|TestCreationInterleaved|TestShipConvergesImageKeys|TestDeletedAppLoses|TestSignerReading|TestClaimConsoleRouteCensus|TestEveryCLIDoorNamesItsRoles' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Add IMG-16, IMG-17 and IMG-28 to `imageResizeCopyBuilt`.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra and Fable review (key family).

### Task 7: The box's own sizes and keys, and authorisation [RISKY+F (keys, signature)]

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** `appconfig.Open` is gone and `TestBoxOpenersUseLoadedKeys` forbids a replacement: the opener is `appconfig.OpenKeys(keys, appconfig.Binding{Account, App}, sealed, "")` with `keys` from `appconfig.LoadKeys(getenv)` (in `internal/host`, `loadKeysAt` in `configguard.go`, as `movespass.go` does). `assetpolicy.go` has only a comment change. The edges-file goldens gained `route_account`, `route_app`, `path_front` and `path_target`; `TestEdgesFileUnchangedBySizes` compares against the current golden. `pathHosts` now makes `For(host)` refuse every path-routed host on every box.

**Built (2026-12-14):** The host tests and `TestDeletedKeyStopsWithinTheFreshnessBound` are in `internal/host/assetsizes_test.go`: the bound is `assetPolicy.For`'s, so it is tested over the real policy, and Task 10 adds the request-level case. `ImageKeyOpener` is built in `internal/host/imagekeyopener.go` (`newImageKeyOpener(getenv)`), so its key handling is reviewed here; Task 13 passes it to the edge. `imageKeyCache` keeps a failed open as it keeps a key (the outcome cannot change while the process runs), so a bad envelope costs one open and one log line. `retain` takes `liveImageKeyIDs(routes)`; Task 10 calls both from the asset sweep.

**For Tasks 10 and 13 (Task 7 review):** (a) Task 10 takes keys from the row only for a host `For` answers, and tests it at the request: with record reads failing and the deleted key still on the row, a signed request that worked at minute 60 is refused at minute 61. (b) Call `keys` only when `o.Sig != ""`; it decodes the column and takes a process-wide lock. (c) The sweep skips `retain` when its routes read failed. (d) Task 13 does not arm when `newImageKeyOpener` returns an error (a secrets key that does not parse).

**Files:**
- Create: `internal/edge/imagekeys.go`, `internal/edge/imagekeys_test.go`
- Modify: `internal/host/assetmanifests.go` (keep `release.Assets` per build, not paths alone; `paths` keeps its signature), `internal/host/assetpolicy.go` (`assetPolicy.decide` and the snapshot carry sizes), `internal/edge/assettypes.go` (`HostAssets.Sizes`)
- Test: `internal/host/assetpolicy_test.go`

Nothing is published (R3): the edges file, `homeMap` and `internal/edgesfile` are untouched. The box reads sizes from its own served builds' manifests through its policy, and keys from the route row it serves the request with.

**Interfaces:**
- Consumes: `Route.ImageKeys`, `provision.DecodeImageKeys` (Task 5); `release.Assets.Sizes` (Task 4); `imageurl.Verify`, `ParseKeyValue`, `UnsignedAllowed` (Tasks 1, 2).
- Produces:
  - `func (c *assetManifestCache) declared(ctx context.Context, acct, app, version string) (release.Assets, bool)`
  - `edge.HostAssets` gains `Sizes []int`: the sorted union of `Sizes` over the installed and serving builds, as `Paths` is; filled by `assetPolicy.decide` into the snapshot `For` answers from, and never written to the edges file (`Publish` ignores it; a test pins the edges-file bytes unchanged)
  - `type ImageKeyOpener func(account, app, sealed string) ([]byte, error)` (internal/host passes `appconfig.Open` with the box's `CARLOS_SECRETS_KEY`, parsed as `movespass.go` does)
  - `type imageKeyCache struct` with `func newImageKeyCache(open ImageKeyOpener) *imageKeyCache`, `func (c *imageKeyCache) keys(rt registry.Route) []imageurl.Key` (decodes `rt.ImageKeys`; one key per entry; cache id `account|app|kid|hex(sha256(sealed))` from the route's owner; a failed open, or a plaintext whose `kid` differs from the entry's, is skipped and logged once per id), and `func (c *imageKeyCache) retain(live map[string]bool)` (drops ids no current route row holds; called from the asset sweep)
  - `func authoriseImage(o imageurl.Options, source, rawQuery string, sizes []int, keys []imageurl.Key) (signed, ok bool)`: a valid `s` allows any options; otherwise `UnsignedAllowed(o, sizes)` with `o.Sig == ""`; a present but invalid `s` is refused even if the options are declared

- [ ] **Step 1: Write the failing tests.** Host: `TestPolicySizesAreTheUnionOfInstalledAndServing`; `TestPolicySizesForAnAliasAreItsPrimarys`; `TestEdgesFileUnchangedBySizes` (a writer pass with sizes declared produces the same bytes as before this plan, against the existing golden). Edge: `TestKeyCacheOpensOncePerEnvelope` (counting opener); `TestKeyCacheUsesOnlyTheRowsEnvelopes` (a cached key whose envelope the row no longer holds is not returned, spec §5); `TestKeyCacheSkipsAMismatchedKid`; `TestKeyCacheRetainDropsUnheld`; `TestAuthoriseTable` (declared unsigned; undeclared unsigned; signed odd size with current key; with previous key; with a retired key; a bad signature on declared options refused); `TestRecreatedAppRefusesOldSignatures` (a box that keeps running: the old app's current and previous envelopes are replaced on the row by a new app's single new envelope under the same account and app; every old signature fails); `TestDeletedKeyStopsWithinTheFreshnessBound` (the home's record reads fail after the delete: signed requests keep working until the policy's authority time is over an hour old, then the host is not caught at all, spec §5).
- [ ] **Step 2:** Run `go test ./internal/host/ -run 'TestPolicySizes|TestEdgesFileUnchangedBySizes' -count=1` and `go test ./internal/edge/ -run 'TestKeyCache|TestAuthorise|TestRecreatedAppRefuses|TestDeletedKeyStops' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both commands. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra and Fable review (key and signature families).

### Task 8: The helper wire, the helper client and the stub helper [RISKY (helper wire)]

**Built (2026-12-14):** Where the text below is open, the code settles it so:
- **The end of the connection is the worker's exit**, so a worker never shuts down or closes its side before exiting, reads its whole request before it replies, and exits right after the reply (package doc of `internal/imagewire`; plan 2 Task 2 must keep all three). `runImageJob` takes any reply as whole only once the connection has ended after it (after `Len` bytes for resized, at once for the others); a worker that lingers past the exit grace fails the job and reports unproven. There is one exit deadline per job, the grace and a second from the first wait for the end, shared by that check and the release.
- **One judge of a worker's exit (Paul, 2026-12-14, after two rounds in this family).** `imageWorker` (`internal/edge/imageworker.go`) owns the connection and is the only code that decides `proven`: true only when no dial was tried, or its own read saw the connection end by the exit deadline. Every failed dial is unproven, whatever its error, and so drains admission until `systemctl` reports zero workers. A reply counts as whole by the same observation. `TestOneJudgeOfAWorkersExit` guards it. Task 9 takes `proven` from nowhere else.
- **Busy, beyond a failed dial and a write that fails because the worker closed:** a connection reset while the reply is read (Linux resets one closed with input unread, so a small request refused by systemd is known not to have been read); a source that has left the store (no worker is started) or cannot be read from disk; and a store with no fill slot (`assetcache.ErrBusy`). `busy` comes with an `err` for the log and an empty `rep`.
- **Invalid with an `err`** is every protocol fault, the deadline, and a body the store has no room for. `invalid` with no `err` is the worker's own answer.
- The reply's media type must be the class's own (`legacy`: JPEG or PNG).
- `imagewiretest.ServeRefusing(t, dir)` replaces the `Refuse` behaviour, which cannot be chosen after reading a request. Added: `OverCap`, `SlowExit`, `IgnoreEOF`, `Linger`, `Garbage`, `WrongType`.

**Files:**
- Create: `internal/imagewire/wire.go`, `internal/imagewire/wire_test.go`, `internal/imagewire/imagewiretest/stub.go`, `internal/edge/imagehelper.go`, `internal/edge/imagehelper_test.go`

**Interfaces:**
- Produces in `internal/imagewire`:
  - `const MaxHeader = 4096`, `MaxOutput = 16 << 20`, `MaxSource = 32 << 20`, `JobTimeout = 10 * time.Second`, `WorkerExitGrace = time.Second` (how long a worker may outlive its edge connection before it forces its own exit; plan 2 Task 2 implements it, `awaitImageExit` waits for it)
  - `type Request struct { V int \`json:"v"\`; Op string \`json:"op"\`; Options string \`json:"options,omitempty"\`; Class string \`json:"class,omitempty"\`; SrcLen int64 \`json:"src_len,omitempty"\` }`, ops `"transform"` and `"info"`
  - `type Reply struct { Status string \`json:"status"\`; Type string \`json:"type,omitempty"\`; Len int64 \`json:"len,omitempty"\`; Engine string \`json:"engine,omitempty"\`; AVIF bool \`json:"avif,omitempty"\`; Inputs []string \`json:"inputs,omitempty"\` }`, statuses `resized`, `passthrough`, `too-large`, `invalid`, `info`
  - Frame: a 4-byte big-endian length (at most `MaxHeader`), then that many bytes of JSON. `func WriteRequest(w io.Writer, q Request, src io.Reader) error`, `func ReadRequest(r io.Reader) (Request, error)` (the caller then reads exactly `SrcLen`), `func WriteReply(w io.Writer, p Reply, out io.Reader) error`, `func ReadReply(r io.Reader) (Reply, error)`
  - `func ValidEngine(v string) bool` (`[A-Za-z0-9._+-]{1,64}`)
- Produces in `imagewiretest`: `func Serve(t testing.TB, dir string, behave func(Request, []byte) Behaviour) (sock string, jobs *atomic.Int64)`; `Behaviour` values `Resize` (output `stub:<options>:<class>`, type from the class, `legacy` giving `image/png` when the source starts with the PNG magic else `image/jpeg`), `Passthrough`, `TooLarge`, `Invalid`, `Overstate` (declares more than it sends, then closes), `Overrun` (sends past `Len`), `Stall` (never answers), `ExitEarly` (closes after reading the request), `Refuse` (closes before reading the request); the `info` op answers `{"status":"info","engine":"stub-1","avif":true,"inputs":["jpeg","png","webp"]}`. Socket paths stay short (`os.MkdirTemp` under `$TMPDIR` with a short name), as `startGenApp` does.
- Produces in `internal/edge`: `type imageHelper interface { dial(ctx context.Context) (net.Conn, error) }`, `type unixHelper string` (the socket path), and `func (e *Edge) runImageJob(ctx context.Context, h imageHelper, src *assetcache.Entry, opts string, class imageurl.Class, vk assetcache.Key, store *assetcache.Store, release func(proven bool)) (rep imagewire.Reply, fill *assetcache.Fill, busy bool, err error)` (R3 P2-3: the job owns the admission release). It writes the request and the source's **identity** body; reads the reply header; for `resized`, refuses a `Len` over `MaxOutput` before reading, takes `store.Reserve(vk, Len)` before the first output byte, and copies exactly `Len` bytes through a reader that fails on a short read and on any byte past `Len`, all under a `JobTimeout` deadline. On every abort it half-closes (`CloseWrite`), calls `fill.Abort()` and returns `invalid`; a connection closed before the request was fully written returns `busy`. The edge never sends anything after the request. **Termination, on every path:** after the reply (or the abort), `proven := awaitImageExit(conn, imagewire.WorkerExitGrace)`, then `release(proven)` exactly once, then `conn.Close()`. A dial that fails returns `busy` and calls `release(false)`. The caller never touches the connection or the slot.
  - `func awaitImageExit(conn net.Conn, grace time.Duration) (exited bool)`: reads to EOF; true on EOF within `grace + 1s`

- [ ] **Step 1: Write the failing tests.** `TestFrameRoundTrips`; `TestFrameRefusesOversizedHeader`. Edge (stub over a real socket, "not acceptance"): `TestHelperResizedIsReadIntoAReservation`; `TestHelperOverstatedLengthAborts`; `TestHelperOverrunAborts`; `TestHelperStallAbortsAtTheDeadline` (the edge reads the deadline from `var imageJobTimeout = imagewire.JobTimeout`, so the test can shorten it); `TestHelperExitEarlyIsInvalid`; `TestHelperRefusedConnectionIsBusy` (Review Focus 2); `TestHelperDeclaredLengthOverCapIsRefusedBeforeReading`; `TestHelperDeclaredLengthOverReservationIsInvalid`; each abort test asserts `store.Stats().Reserved == 0` and no file left in the store directory; `TestAbortHalfClosesAndWaitsForEOF` (the stub delays its exit after EOF: the slot is released only after the stub's socket closes); `TestNoEOFReportsUnproven` (a stub that ignores EOF: `release` is called once with `false`, and the connection is closed afterwards); `TestReleaseCalledExactlyOnceOnEveryPath` (resized, passthrough, too-large, invalid, each abort, busy before the request, a failed dial: one call each, the connection closed after it).
- [ ] **Step 2:** Run `go test ./internal/imagewire/... -count=1` and `go test ./internal/edge/ -run 'TestHelper|TestAbortHalfClosesAndWaitsForEOF|TestNoEOFReportsUnproven|TestReleaseCalledExactlyOnce' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same commands. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra review.

### Task 9: Admission and worker-exit accounting [RISKY (admission)]

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** Unit counting goes through `internal/systemd` (`systemd.Command(systemd.Systemctl, "list-units", ...)`, as `internal/dbreads/dbreads_linux.go` does, with an `_other.go` stub); `TestSystemctlCallsAreBounded` guards it. The `units` function lives in `internal/host/imagearm_linux.go` and is injected; `internal/edge` never execs.

**Built 2026-12-14 (this paragraph wins over the text below where they differ):** As below, with these points settled. An admitted request's token is spent even if it is then told busy. Only requests wait for a slot that arrived before the box began to drain; they keep their place, and are served if the drain ends within their 2 s. A count of zero frees only the slots that were uncertain a whole poll interval before it, since systemd may not yet have started the worker of a connection given up later than that; the others wait for the next count. **A process makes one admission and never stops or replaces it (Paul, 2026-12-14, after review round 2):** a job that has its slot but no worker yet is in no count, so two admissions would each admit jobs to the box's slots. Task 10's `EnableImageResize` enforces it; changing the slot count takes an edge restart. Each count is bounded to 5 s. `units` must report every unit it cannot rule out, and return an error rather than a short count.

**Files:**
- Create: `internal/edge/imageadmit.go`, `internal/edge/imageadmit_test.go`, `internal/imagewire/slots.go`, `internal/imagewire/slots_test.go`

**Interfaces:**
- Produces:
  - `const imageMaxWaiting = 64`, `imageSlotWait = 2 * time.Second`; bucket constants `imageUnsignedRate = 2`, `imageUnsignedBurst = 10`, `imageSignedRate = 5`, `imageSignedBurst = 20`
  - `type imageAdmission struct`; `func newImageAdmission(slots int, now func() time.Time, units func(context.Context) (int, error)) *imageAdmission` (`units` counts `carlos-image@` units active, activating or deactivating, through `systemctl list-units`, as `dbreads` does)
  - `func (a *imageAdmission) acquire(ctx context.Context, app string, signed bool) (release func(proven bool), ok bool)`: refuses at once while draining; otherwise takes one token from the app's bucket for its kind (none: false at once); then a slot, waiting at most `imageSlotWait` among at most `imageMaxWaiting` waiters (the 65th: false at once). A free slot goes to the oldest eligible waiter; an app is eligible while it holds fewer than `slots` when nobody else waits, else fewer than `max(1, slots/2)`; within one app, signed waiters before unsigned. `release(true)` frees the slot. `release(false)` keeps the slot held and starts draining. While draining, a loop polls `units` every 500 ms and, only when it reports **zero**, frees every held-uncertain slot and stops draining; an error from `units` keeps draining. No other count is ever compared. Admission starts draining when created. `release` is idempotent.
  - In `internal/imagewire/slots.go` (create): `func SlotsFrom(getenv func(string) string, ncpu int) int` (`CARLOS_IMAGE_SLOTS` when a positive integer, else `max(1, ncpu/2)`). Exported there because `internal/host` uses it twice: for `ImageResizeConfig.Slots` (Task 13) and for the socket's `MaxConnections` (plan 2 Task 6)

- [x] **Step 1: Write the failing tests** (fake clock). `TestSlotsNeverExceeded` (200 goroutines across 3 apps, a counter of concurrent holders never above `slots`); `TestWaitingNeverExceeds64`; `TestBusyAfterTwoSeconds`; `TestAppCappedAtHalfWhenOthersWait` (slots 4: app A holds 2, app B waits, A's third waiter does not get the next free slot, B does); `TestAppMayUseAllSlotsAlone`; `TestOneSlotBoxStillServesEveryApp` (slots 1: the cap is 1); `TestSignedBeforeUnsignedWithinAnApp`; `TestUnsignedBucketBurstAndRate` (10 at once, then 2 per second); `TestSignedBucketIndependent` (the unsigned bucket empty, signed still admitted); `TestBucketsArePerApp`; `TestUnprovenExitDrainsUntilZeroUnits` (R2 P1-1: slots 2; job A releases unproven while its worker still runs; job B is running, then finishes proven, while a fake `units` reports 1 throughout: A's slot stays held, no new job is admitted, and nothing is freed until `units` reports 0); `TestMatchingCountNeverReleases` (one unproven job, `units` reports exactly 1 while another job starts and stops: still held); `TestUnitsErrorKeepsDraining`; `TestStartsDrainingUntilZero` (a fresh admission admits nothing until `units` has reported 0 once); `TestJobHandsExitProofToAdmission` (R3 P2-3: `runImageJob` against the stub with admission's `release` passed in; a stub that exits on EOF frees the slot; one that ignores EOF drains admission until a fake `units` reports 0); in `internal/imagewire`, `TestSlotsFrom` (unset, `0`, `-1`, `abc`, `3`; ncpu 2 gives 1, 8 gives 4).
- [x] **Step 2:** Run `go test ./internal/edge/ -run 'TestSlotsNever|TestWaitingNever|TestBusyAfter|TestAppCapped|TestAppMayUse|TestOneSlotBox|TestSignedBefore|TestUnsignedBucket|TestSignedBucket|TestBucketsArePerApp|TestUnprovenExit|TestMatchingCount|TestUnitsError|TestStartsDraining|TestJobHandsExitProof' -count=1 -race` and `go test ./internal/imagewire/ -run 'TestSlotsFrom' -count=1`. Expected: FAIL.
- [x] **Step 3:** Implement with one mutex and a FIFO of waiters, each with its own channel.
- [x] **Step 4:** Run the same command. Expected: PASS.
- [x] **Step 5:** Commit, then Astra review.

### Task 10: Serving on a box with the route: parse, authorise, look up, acquire, admit, transform, store [RISKY (source fill, cache)]

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** The local asset hook is now `if !pinned && e.serveAssetLocal(...)` (`ServeLinked` is new); the image hook takes the same `!pinned` guard, immediately before it. What runs ahead of it for a held host grew (`acceptIngress` replaced `acceptHop`; `serveNameOwner` backhauls an alias a peer owns; `frontForwardHA` sends a non-holder HA replica to the lease holder; `edgeRulesAdmit`; `serveAssetFillForHop`), so only the lease holder of an HA host and the owner of an alias resize; the tests cover both. Every 503 goes through `Unavailable(w, "<site>", body, 2)` (`unavailable_guard_test.go` bans other constant 503s) with unique sites `image-busy` and `image-upstream-mismatch`, `Carlos-Image` and `Cache-Control: no-store` set first. `deferred_guard_test.go` inventories `serveAssetEntry` callers: add the image handler's calls as admitted locally. `leadAssetFill` takes a fourth `farOwner *registry.Route`; the local fill passes `nil`. `farAssetCatch` already excludes `isGeoPath`; the `/.carlos/img/` exclusion follows it. Gap 15: a source matching `up.rules.PrivatePath` is 404 before any lookup (`TestImagePrivateSourceIs404`), and the source fill drops the reserved request headers (`TestImageSourceFillDropsReservedHeaders`). The variant's own `Carlos-Image: resized` is set after `assetStoredHeader` runs, since that helper strips it once Task 11 lands.

**Built 2026-12-14 (this paragraph wins over the text of this task where they differ):**
- **Who answers.** A route served over a tunnel or a fleet's channel (`up.viaTunnel`, a forward row) is not answered here, 404 included: it goes on to the box that serves the app, which answers if it is armed. This is R3's rule (the home resizes); the 404 below would have turned a fleet app's images off at the hub.
- **No `Img`.** Revision 5 dropped it. A host with neither sizes nor keys answers 403, as any undeclared size does.
- **The source path meets the gates that judge by path, in the gates themselves** (round 1 review). `imageSourcePath` gives the source inside any image URL, however it is spelled, and three shared checks use it on every box the request passes: `edgeRulesAdmit` (gap 15's private paths) and `guardServed` (the hard and probe checks, the cool-down included; a demo's traffic uses it too) judge the URL's path and then the source's, and `rateAdmit` picks the path rule by the source's alone. A box in front of a tunnel or a channel needs this most, since the box behind it judges neither the guard nor the rate limit. The handler adds only that a source under `/.carlos/` is 404 whatever the app declares (the fill would otherwise ask the app for the platform's own paths), and that a request marked `carlos_hold=1` is, as it is never an asset. **A new check that judges a request by its path must use `imageSourcePath` too.**
- **Where the hook is.** Right after the password gate, ahead of the hold and upgrade branches, not beside `serveAssetLocal`: either branch would pass an image URL to the app.
- **A source fill ends at its deadline** even when the app has sent no headers. An asset's goes on for the visitor who is reading it; a source's has no reader.
- **The reserved headers** are already off the request when the handler runs (`edgeRulesAdmit`), so the source fill needs nothing of its own; `TestImageSourceFillDropsReservedHeaders` pins it.
- **Every refusal is `Cache-Control: no-store`**, not the 503s alone: each depends on the keys, sizes, routes or load of the moment. The 503s are marked answered, so a busy box is not filed as the app's fault.
- **One outcome per variant.** The variant flight shares the outcome (`flight[imageOutcome]`; `assetFlight` is now `flight[assetcache.Entry]`), refusals included, so a source that cannot be resized costs one job however many ask at once. The work is detached from the visitor who started it; each part has its own limit.
- **Not storable against failed.** `runAssetFill` joins `errAssetUnstorable` to its error when the response itself cannot be stored, headers too large for an entry included: that is 422. Anything else that leaves no entry (no room, the rate limit, the deadline, a body that breaks off, any 5xx or 429, which is also how an app that cannot be reached looks) is 503 busy.
- **`Carlos-Image` is set when an entry is served** (`serveImageEntry`), not stored, so an app's own value never stands, even in an entry stored by an older release.
- **The variant also drops** `Content-MD5`, `Digest`, `Content-Digest` and `Repr-Digest`, which describe the source's bytes.
- **`ImageResizeConfig` also has `Units`** (Task 9) and requires every field; a config that lacks one does not use up the one arming.
- `TestTooLargeAnswers422` and `TestInvalidAnswers422AndStoresNothing` are `TestHelperRefusalsStoreNothing`.

**Files:**
- Create: `internal/edge/imageserve.go`, `internal/edge/imagesource.go` (local half), `internal/edge/imagearm.go`, `internal/edge/image_local_test.go`
- Modify: `internal/edge/edge.go` (`ServeHTTP`: `e.serveImageLocal` right after `admitGate`; the `images` field), `internal/edge/assetcatch.go` (`localAssetCatch` and `farAssetCatch` never catch a path under `imageurl.Prefix`)

**Interfaces:**
- Consumes: Tasks 1 to 3 and 7 to 9; `assetAdmit`, `assetStoredHeader`, `serveAssetEntry`, `assetFlight`, `assetKey`, `assetPrefixMatch`, `localAssetCatch`, `rateAdmit`, `planThrottleAdmit`.
- Produces:
  - `const imageHeader = "Carlos-Image"`
  - `type imageState struct { admit *imageAdmission; keys *imageKeyCache; helper imageHelper; engine imagewire.Reply; flight assetFlight }` on `Edge.images atomic.Pointer[imageState]`
  - `func (e *Edge) EnableImageResize(c ImageResizeConfig)` with `type ImageResizeConfig struct { Helper string; Slots int; Open ImageKeyOpener; Engine imagewire.Reply }` (an empty `Helper` or a nil asset state leaves it off; a second call in a process changes nothing, makes no admission and logs, tested by `TestImageResizeArmsOnce`, Task 9's "Built"). There is no far-edge counterpart: only this local hook calls the core
  - `func variantKey(src assetcache.Key, opts string, class imageurl.Class, engine string) assetcache.Key` (gap 11)
  - `func (e *Edge) serveImageLocal(w http.ResponseWriter, r *http.Request, host string, up upstream) bool`: false unless armed and the path starts with `imageurl.Prefix`; otherwise answers every case
  - `func (e *Edge) serveImage(w http.ResponseWriter, r *http.Request, in imageInput, acquire func(ctx context.Context, srcKey assetcache.Key) (*assetcache.Entry, imageSourceResult))` with `type imageInput struct { host string; a HostAssets; opts imageurl.Options; source, rawQuery string; signed bool }`: the core after authorisation (variant lookup, flight, acquire, eligibility, admission, job, store, answer); keys come from `e.images.keys.keys(up.route)` and sizes from `a.Sizes`
  - `func (e *Edge) acquireSourceLocal(ctx context.Context, r *http.Request, up upstream, k assetcache.Key) (*assetcache.Entry, imageSourceResult)`: a fresh stored entry, else a headless fill from the app through the asset fill's admission, `Reserve`, trailer veto and commit rules, joining the **source** key's asset flight so asset and image requests share it, through `rateAdmit` without writing a response (a refusal is `busy`)
  - `type imageSourceResult int` with `sourceOK`, `sourceNotCacheable`, `sourceBusy`

The order follows spec §6: 405 for a method other than `GET` and `HEAD` (with `Allow: GET, HEAD`); 404 when the host does not catch (`localAssetCatch`'s route checks and `For(host)`, without its prefix match, which is applied to the source path below) or its answer lacks `Img`; `assetUpstreamMatches(a, up)` false is 503 `busy`, before any key, lookup or acquisition, never forwarded (P1-2); 400 for options; 404 for a non-canonical source or one under no published prefix; 403 for authorisation; `planThrottleAdmit`; a variant hit is answered by `serveAssetEntry` with `hit`; otherwise the variant's flight; **source** (`acquire`: busy is 503, not storable is 422 `source-not-cacheable`); `no-transform` in the source's stored `Cache-Control` is 422; the first 64 identity bytes decide: JPEG `FF D8 FF`, PNG `89 50 4E 47 0D 0A 1A 0A`, WebP `RIFF????WEBP` (and any input the engine's `Inputs` adds) go on, anything else is passthrough (the source entry through `serveAssetEntry`, with `Carlos-Image: passthrough`); **admission** (`imageAdmission.acquire`; refused is 503 busy); the source must still be fresh now, else 422 `source-not-cacheable`; the job; meters (Task 12); commit with `Lifetime` and `Expires` copied from the source entry; answer from the committed entry with `Carlos-Cache: miss` and `Carlos-Image: resized`. The job's slot is passed to `runImageJob` as its `release`, which calls it with the exit proof (gap 12, Task 8). A `HEAD` runs the same path and writes no body. The variant's stored header is the source's stored header minus `Content-Type`, `Content-Length`, `ETag`, `Last-Modified`, `Content-Disposition` and any `Carlos-Image`, plus the helper's `Content-Type`, `ETag: "<hex sha256>"`, `Carlos-Image: resized`, and `Vary: Accept` when `f` was absent. The variant commit never keeps a gzip copy.

- [x] **Step 1: Write the failing tests** (one `Edge`, a registry route, a fake `LocalAssets`, a real store, the stub helper; "not acceptance").
  - `TestUnarmedEdgeForwardsImagePathsAsToday`.
  - `TestImageRefusalsTable`: `POST` 405 with `Allow: GET, HEAD`; host not catching 404; host catching without `Img` 404; bad options 400; one-sided cover 400; source outside the prefixes 404; non-canonical source 404; undeclared unsigned 403; a bad signature 403. Each starts zero helper jobs and makes no upstream request.
  - `TestDeclaredSizeMissThenHit` (`miss` and `resized`, then `hit`; one helper job; one upstream request).
  - `TestSignedOddSize`.
  - `TestVaryAcceptAndPerFormatKeys` (P1-9; the stub advertises AVIF): Chrome and curl `Accept` both give `avif` and share one entry; `image/avif;q=0,image/webp` gives `webp`; `image/avif;q=0,image/webp;q=0,image/jpeg` gives `legacy`: three jobs, three entries, each `Vary: Accept`; with the engine's `avif` false, Chrome gives `webp`; an explicit `f=webp` has no `Vary: Accept`.
  - `TestUpstreamMismatchIsBusyWarmAndCold` (P1-2: the policy's owner and the route snapshot disagree; with the variant cached and with the source cold: 503 `busy`, no hit served, no upstream request, nothing stored under either owner).
  - `TestSourceNotCacheableTable`: `Set-Cookie`, no `Cache-Control`, `private`, 404, HTML, 33 MiB; each 422 `source-not-cacheable`, zero jobs.
  - `TestNoTransformRefusedCachedOrNot` (the source cold, then the source already cached by an asset request).
  - `TestPassthroughForSvgGifAndUnknown` (zero jobs; source bytes; `Carlos-Image: passthrough`).
  - `TestHelperAnswersPassthroughServesTheSource`, `TestTooLargeAnswers422`, `TestInvalidAnswers422AndStoresNothing`.
  - `TestBusyIsNoStoreAndNeverTheSource` (slots held: 503, `Retry-After: 2`, `Cache-Control: no-store`, `Carlos-Image: busy`, no image bytes).
  - `TestRefusedHelperAnswersBusyAndStoresNothing` (Review Focus 2).
  - `TestVariantExpiryAndAgeFollowTheSource` and `TestSourceExpiringWhileWaitingIsRefused` (a fake clock passes the source's expiry while the request waits for a slot: 422 `source-not-cacheable`).
  - `TestHeadFirstStoresTheVariant` (Review Focus 3); `TestConditionalAndRangeFromTheVariant`.
  - `TestSignedPathWorksOnAnAlias` (Review Focus 4).
  - `TestTransformReadsTheIdentityBody` (Review Focus 5: the stub records the bytes it was sent).
  - `TestSingleFlightSharesTheVariant` (20 concurrent: one job).
  - `TestAppSetCarlosImageIsStripped` (the app sets `Carlos-Image: resized` on the source; a passthrough answer says `passthrough`).
  - `TestPurgeDropsVariants` (a new generation: the variant misses and the sweep deletes the old one).
  - `TestAssetCatchNeverTakesTheImagePrefix` (an app declaring `/.carlos/` as an asset folder).
- [x] **Step 2:** Run `go test ./internal/edge/ -run 'TestUnarmedEdgeForwardsImage|TestImageRefusals|TestDeclaredSizeMiss|TestSignedOddSize|TestVaryAccept|TestUpstreamMismatch|TestSourceNotCacheable|TestNoTransform|TestPassthrough|TestHelperAnswers|TestTooLarge|TestInvalidAnswers|TestBusyIs|TestRefusedHelper|TestVariantExpiry|TestSourceExpiring|TestHeadFirst|TestConditionalAndRange|TestSignedPathWorks|TestTransformReads|TestSingleFlightShares|TestAppSetCarlosImage|TestPurgeDropsVariants|TestAssetCatchNeverTakes' -count=1`. Expected: FAIL.
- [x] **Step 3:** Implement.
- [x] **Step 4:** Run the same command, and the existing `go test ./internal/edge/ -run 'TestLocal|TestServeAssetEntry|TestClientScrub' -count=1`. Expected: PASS.
- [x] **Step 5:** Commit, then Astra review.

### Task 11: Other edges: the ordinary backhaul keeps the home's diagnostics [RISKY (client-boundary scrubs, metering)]

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** There is no separate page-cache scrub (`pagerecord.go` calls `assetStoredHeader`) and no activator scrub (it is reached through `up.proxy`). The helpers are shared, so the work is to give `stripVocabularyExcept` and its callers (`stripAssetResponseHeaders`, `stripAssetTrailers`, `assetInformationalScrub`, `assetResultWriter`) the vocabulary as an argument and pass `appScrubVocabulary` at the app sites (`responseModifier` in `cookiescope.go`, `assetInformationalScrub` around app proxies in `edge.go` and `assetScrubbedProxy`, the fill trailer tee) and `clientScrubVocabulary` at the backhaul sites (`scrubBackhaulResponse`, `assetInformationalScrub` around the backhaul, `assetResultWriter` around `farForward`). `scrub_guard_test.go`'s `vocabularySites` table gains a boundary column. `stripAppHolder` (`forwardha.go`) is the precedent for one header stripped at the app boundary. Backhaul admission can now shed (`backhaulAdmit`) with a 503 that carries no `Carlos-Image`; the tests expect that, not `busy`.

**Built 2026-12-14 (this paragraph wins over the text of this task, and gap 14, where they differ):**
- **The list is an argument of `stripVocabularyExcept` alone.** The one place the two lists differ is the final headers of a backhauled response (`scrubBackhaulResponse`), which keep the home's `Carlos-Image`. An edge never says it in a trailer or a 1xx, so `stripAssetTrailers`, `assetInformationalScrub`, `assetResultWriter` and a far asset fill strip the app's list wherever they run, the backhaul included, and needed no parameter and no boundary column in the guard.
- **A stored entry is not trusted either** (round 1 review): `serveAssetEntry` takes none of these names from the entry, since one stored by an older release still has the app's. `serveImageEntry` sets its own on the response first.
- **`Carlos-Cache` does not cross the backhaul**, as before this task: the spec promises `Carlos-Image` alone (§6), and the far edge sets `Carlos-Cache` only on what it catches.
- **A response through a tunnel** keeps its box's `Carlos-Image` (Paul, 2026-12-14): the hub passes it on for a path under the image prefix, from a fleet's or a link's box (`boxResponseModifier`, the forward, fleet, replica and link arms). A `-tunnel` client may be the app itself, so that arm strips it as before. **A linked home does not resize in v1:** its requests are pinned to the app and skip the image handler as they skip the asset catch, so a page's resize URL reaches the app there.

**Files:**
- Modify: `internal/edge/assetcatch.go` (`appScrubVocabulary`), `internal/edge/cookiescope.go` (`Edge.responseModifier` strips `appScrubVocabulary`), `internal/edge/assetadmit.go` (`assetStoredHeader` drops `Carlos-Image`), the page cache's stored-header scrub and the activator's response path (each strips `appScrubVocabulary`), `internal/edge/scrub_guard_test.go`
- Create: `internal/edge/image_backhaul_e2e_test.go`

No new request path: a far edge has no image handler (R3), so `/.carlos/img/` for a host this box does not hold takes the lookup-miss branch, passes `serveAssetFar` (which never catches the prefix, Task 10) and `backhaul` exactly as today, and the home runs every gate on the hop. What changes is which headers each boundary strips (gap 14).

**Interfaces:**
- Consumes: Task 10's handler on the home.
- Produces: `var appScrubVocabulary = append(slices.Clone(clientScrubVocabulary), imageHeader)`; every site that passes an **app's** response toward a client or a store iterates it; `scrubBackhaulResponse` keeps iterating `clientScrubVocabulary`, so a verified home's `Carlos-Image` reaches the visitor.

- [ ] **Step 1: Write the failing tests** on `newBackhaulScene` (two real edges, real stores, the stub helper on the home's socket; acceptance).
  - `TestImageThroughAnUnarmedFarEdge` and `TestImageThroughAnArmedFarEdge`: each far edge sends a declared-size request to the armed home. The visitor gets the resized bytes with `Carlos-Image: resized` and `Carlos-Cache` as the home set them; a 403, a 422 `source-not-cacheable` and a 503 `busy` also arrive with the home's `Carlos-Image` (or none, for the 403); the far store holds no variant and no source; the home's meter records exactly one request, as a hop (`HopRequests` 1), with the bytes the visitor received; the far edge's meter records nothing for it; the far edge started no helper job.
  - `TestHomeProtectionBlocksAnImagePath`: with the home's protection mode blocking hard rules (and the far edge's in `watch`), `/.carlos/img/w=80/media/.env` through each far edge and directly at the home is answered by the home's block page; no source is read or filled and no helper job starts.
  - `TestAppCarlosImageNeverReachesAVisitor`: the app sets `Carlos-Image: resized` on an ordinary page, on an asset fill, on a page-cached page and on a source the image handler passes through; the header is absent (or the edge's own value) directly at the home and through both far edges.
  - `scrub_guard_test.go`: every app-boundary site iterates `appScrubVocabulary`, every backhaul and client-boundary site `clientScrubVocabulary`, and `Carlos-Image` is in the first and not the second.
- [ ] **Step 2:** Run `go test ./internal/edge/ -run 'TestImageThroughAn|TestHomeProtectionBlocksAnImagePath|TestAppCarlosImageNeverReaches|TestScrub' -count=1` with the sandbox off. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same command, then the existing scrub and page cache tests: `go test ./internal/edge/ -run 'TestClientScrub|TestPage|TestAppSetAck|TestLocal' -count=1`. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra review.

### Task 12: Meters

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** `UsageMeter.Record` is `Record(rt, instance, requests, bytes, hopped)` and takes the owner from `release.RouteAccount(rt)`/`row.SetOwner`; `RecordImageTransform` does the same. Image meters are per app only and do not join the new per-instance family (`usage.EdgeFlush.Instances`); plan's call. `economics.PriceAccount` counts any positive meter as usage except the two backhaul meters, so both image meters join that skip list, or an account with only image usage flips `FreeTierPos`; `TestEconomicsCarriesImageMetersUnpriced` checks it.

**Built 2026-12-14:** A job is one worker that took an image, so a refused connection and a worker that went before reading the whole request are none; an output the store had no room for is one. Its time includes waiting for the worker to exit. An account with no jobs gets no image meters in its statement.

**Files:**
- Modify: `internal/usage/edge.go` (`EdgeRow`, the merge in `AddFlush`), `internal/usage/usage.go` (constants), `internal/edge/usagemeter.go`, `internal/edge/imageserve.go` (the call), `internal/console/economicspass.go` (the row-to-meters loop)
- Test: `internal/usage/edge_test.go`, `internal/edge/usagemeter_test.go`, `internal/console/economicspass_test.go`

**Interfaces:**
- Produces: `EdgeRow.ImageTransforms int64 \`json:"image_transforms,omitempty"\``, `EdgeRow.ImageTransformMS int64 \`json:"image_transform_ms,omitempty"\``; `const MeterImageTransforms = "image_transforms"`, `MeterImageTransformMS = "image_transform_ms"`; `func (u *UsageMeter) RecordImageTransform(rt registry.Route, d time.Duration)` (one job, its wall time in whole milliseconds, rounded up, against the route's owner).

Every helper job counts, whatever it answered (`resized`, `passthrough`, `too-large`, `invalid`, or aborted). Neither meter is priced.

- [ ] **Step 1: Write the failing tests.** `TestEdgeRowImageFieldsAreAdditive` (a day object without them parses; with them zero it marshals byte-identically). `TestAddFlushSumsImageMeters`. `TestRecordImageTransform`. `TestEveryHelperJobIsMetered` (resized, too-large, invalid, an aborted overrun). `TestEconomicsCarriesImageMetersUnpriced` (the meters reach the account's map; `economics.PriceAccount`'s output is unchanged by them).
- [ ] **Step 2:** Run `go test ./internal/usage/ -run 'TestEdgeRowImage|TestAddFlushSumsImage' -count=1`, `go test ./internal/edge/ -run 'TestRecordImageTransform|TestEveryHelperJobIsMetered' -count=1`, `go test ./internal/console/ -run 'TestEconomicsCarriesImageMeters' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the three commands. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 13: Arming on the box

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** `runAgent` no longer calls `armEdgeAssetCache`: `agent.go` calls `armEdgeCaches` (`internal/host/cachearm.go`) after `armEdgeRules`, and the asset store opens inside `e.OnServing(...)` after the listeners bind (#421). Image arming sits in that closure after `store != nil`, behind `ArmUnlessStopping`, and `edgeCacheTarget` gains `EnableImageResize`. The `info` dial runs off the serving path with its own 2 s deadline.

**Built 2026-12-14 (this paragraph wins over the text of this task where they differ):**
- `armEdgeImageResize(getenv, h imageHelper, enable, handoff) bool`. `imageHelper` is the socket, the count of workers (`ImageResizeConfig.Units`: live `carlos-image@` units) and the wait between two questions; `boxImageHelper()` is the box's. The opener is made inside, from the box's keys, so a secrets key that does not parse leaves images off (Task 7 review, note d).
- **The helper is asked up to four times, 5 s apart.** An agent that has just restarted may find every connection held by the last one's workers, and one refusal must not turn images off until the next restart. A socket that does not exist is not asked again. `info` takes the answer of a worker slow to exit, since admission starts by draining.
- **For plan 2:** the units are `carlos-image@*.service`, and the socket must exist before the agent serves: an agent that finds none stays off until it restarts.
- On macOS the `internal/host` tests do not compile on main either (`claimsOffEnv` and others are in Linux-only test files); CI runs them.

**Files:**
- Create: `internal/host/imagearm.go`, `internal/host/imagearm_test.go`
- Modify: `internal/host/agent.go` (`runAgent`: the ready hook, after `armEdgeAssetCache`, calls `armEdgeImageResize`)

**Interfaces:**
- Consumes: `Edge.EnableImageResize` (Task 10), `imagewire` `info` op (Task 8), `imagewire.SlotsFrom` (Task 9).
- Produces:
  - `const imageHelperSocket = "/run/carlos/image/helper.sock"`
  - `func imageResizeArmed(getenv func(string) string) bool` (`CARLOS_IMAGE_RESIZE == "1"` and `CARLOS_ASSET_CACHE == "1"`)
  - `func armEdgeImageResize(e *edge.Edge, getenv func(string) string, sock string, open edge.ImageKeyOpener, logf func(string, ...any)) bool`: armed and the asset store open; slots from `imagewire.SlotsFrom(getenv, runtime.NumCPU())`; the socket answers the `info` op within 2 s with a valid engine; then `EnableImageResize`. Any failure logs once and leaves images off, so plan 1 alone, with no helper unit, stays dormant even when armed.

- [x] **Step 1: Write the failing tests.** `TestImageResizeArmedNeedsBothSwitches`; `TestArmingWithoutASocketStaysOff` (`EnableImageResize` not called; `/.carlos/img/` on a local route reaches the app as today); `TestArmingWithAStubSocketEnables` (the stub's engine reaches the edge); `TestArmingRefusesABadEngineString`.
- [x] **Step 2:** Run `go test ./internal/host/ -run 'TestImageResizeArmed|TestArmingWithout|TestArmingWithAStub|TestArmingRefuses' -count=1`. Expected: FAIL.
- [x] **Step 3:** Implement.
- [x] **Step 4:** Run the same command. Expected: PASS.
- [x] **Step 5:** Commit.

### Task 14: CLI verbs, status columns, parity and docs

**Main since 2026-11-10 (checked 2026-12-13 after merging 372 commits; this paragraph wins over the text below where they differ):** The UX pass is done: Paul approved IMG-12 to IMG-15 as labelled lines on 2026-12-14 (copy record), printed through a tabwriter. Two cases they do not cover go to copy review before this task builds them: `images key` on an app that already has a key (nothing is "new"), and a partly applied delete (there is no kid to show). `images_cli.go` returns errors through `rawErr`, not the `log.Fatal` `assets_cli.go` uses. `parity.tsv` columns are `id area status cli console package mcp note`; `make parity-doc` now regenerates `parity/cli.tsv` first (commit it). The parity tests live in `internal/parity` and `internal/console`, not the root: Step 2's commands are `go test . -run 'TestImages|TestAssetsStatusPrintsSizes|TestCLIProjection' -count=1`, `go test ./internal/parity/ -count=1`, `go test ./internal/console/ -run 'TestParity' -count=1` and `go test ./internal/docsite/ -count=1`.

**Built 2026-12-14 (this paragraph wins over the text of this task where they differ):**
- **Thirteen more rows, IMG-42 to IMG-54, approved unedited the same day.** `images key` on an app that has a key says `unchanged` (the door's `created`), a partly applied delete names the delete that finishes it, and a change that could not list the instances says so.
- **The client calls are in `apimode_images.go`**, not `apimode.go`, which is at its line ratchet. IMG-24 moved with them.
- **`images url` prints the URL alone on stdout.** The unsigned notice (IMG-18) goes to stderr, and only when the console says no instance would answer the URL. A console that cannot be asked is reported there and does not fail the command.
- **A partly applied change exits 1.** The usage exits 2.

**Files:**
- Create: `images_cli.go`, `images_cli_test.go`
- Modify: `commands.go` (the `images` node), `apimode.go` (`imagesKey`, `imagesRotateKey`), `assets_cli.go` (`printAssetsStatus`), `internal/console/apiassets.go` (`assetStatusView` gains `sizes`, from the serving build's manifest, and `image_kids`, from the instance's record), `parity/parity.tsv` (rows `images-key`, `images-rotate-key`, `images-url`), `docs/site/cli.md`, `docs/parity.md` via `make parity-doc`

**Interfaces:**
- Consumes: the doors (Task 6), `imageurl` (Tasks 1 to 3).
- Produces: `func imagesCommand() *clireg.Node` with leaves `key` (flag `--delete`), `rotate-key`, `url` (flags `--w`, `--h`, `--fit`, `--q`, `--f`, and the source path argument, query included); `func (s *apiSession) imagesKey(ctx context.Context, a apiAcct, app string, del bool, messages ...string) (apiImagesResult, error)`, `func (s *apiSession) imagesRotateKey(ctx context.Context, a apiAcct, app string, messages ...string) (apiImagesResult, error)`.

`carlos images url` builds `Options` from the flags (refusals IMG-20 to IMG-23), canonicalises, signs when `CARLOS_IMAGE_KEY` parses (IMG-19 when set and malformed), prints `/.carlos/img/<options>/<source>`, and, unsigned, prints IMG-18 when the status door says the serving builds do not declare the size.

- [ ] **Step 1: Write the failing tests.** `TestImagesKeyPrintsTheKid` (IMG-12); `TestImagesRotatePrintsBothKids` (IMG-13); `TestImagesDeletePrintsTheBounds` (IMG-14); `TestImagesPartialNamesWhatToRun` (IMG-15); `TestImagesOlderConsole` (404 maps to IMG-24); `TestImagesURLUnsigned`, `TestImagesURLSignedMatchesVectors` (with `CARLOS_IMAGE_KEY` from a vector, the printed `s` equals it), `TestImagesURLRefusals` (IMG-19 to IMG-23), `TestImagesURLUndeclaredNotice` (IMG-18); `TestAssetsStatusPrintsSizesAndKeys` (IMG-25, including `no key`). The docsite and parity gates (`TestCLICommandsAreDocumented`, `TestFencedCarlosCommandsAreReal`, `TestParityCLIPaths`, `TestParityTableCoversConsoleRoutes`, `TestParityPageIsCurrent`).
- [ ] **Step 2:** Run `go test . -run 'TestImages|TestAssetsStatusPrintsSizes|TestParity' -count=1` and `go test ./internal/docsite/ -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement on `assets_cli.go`'s pattern; write IMG-26 and IMG-27 into `docs/site/cli.md`; run `make parity-doc`. Add IMG-12 to IMG-15, IMG-18 to IMG-27 to `imageResizeCopyBuilt`.
- [ ] **Step 4:** Run both commands and `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 15: Two-edge acceptance with the stub helper

**Built 2026-12-14 (this paragraph wins over the text of this task where they differ):**
- The two-edge tests use `newAssetE2E`, whose home holds a real asset route, not `newBackhaulScene` directly. The four abuse tests run on one edge in process, since what they bound is per box.
- **The spec's 10% is not measured here.** A p99 within 10% cannot be told from a CI machine's own stalls. `TestImageE2EOneAppCannotSlowAnother` pins what makes it true (the flood is told busy, its jobs stay within its bucket) and that no page of the other app waits as long as half a slot wait. Plan 2's acceptance on a real box measures the 10%.
- A visitor through a far edge gets `Carlos-Image` but no `Carlos-Cache`: a far edge drops the home's, as for an asset it does not catch.
- At most `assetMaxWaiters` (64) requests wait on one variant; the rest are told busy at once, for a source that is passed through too.
- `TestReadyHookKeepsTheBindFast` (Task 13) lists `boxImageHelper`.

**Files:**
- Create: `internal/edge/image_e2e_test.go`
- Modify: `internal/edge/backhaul_e2e_test.go` (scene routes gain `ImageKeys`), `.amadan/test-weights.tsv`

- [x] **Step 1: Write the tests** on `newBackhaulScene`, real stores on both edges, the stub helper on a real socket on the home (the far edge is armed too, to prove it does no image work). Each says it is acceptance.
  - `TestImageE2EHomeAndFar`: unsigned declared sizes, a signed odd size and a refused undeclared size, directly at the home and through the far edge (every job runs on the home); AVIF, WebP and legacy by `Accept`; passthrough; purge; a key rotation (the previous key still works, a second rotation retires it).
  - `TestImageE2ESourceRefusalsCachedOrNot`: not cacheable, `Set-Cookie`, `no-transform`, each with the source cold and warm, through both edges.
  - `TestImageE2EMeteredOnceAsAHop`: through the far edge, every answer (resized, hit, passthrough, each refusal, busy) is one request at the home, as a hop, with the bytes the visitor received, and nothing at the far edge (spec §15 integration).
  - `TestImageE2EExpiryFollowsTheSource`, including a source expiring while the request waits for a slot.
  - `TestImageE2ENoUnsignedWorkOutsideTheSet`: 10,000 distinct unsigned option strings against one source start zero helper jobs and no upstream request.
  - `TestImageE2EDeclaredSizesNeverEmptyTheSignedBucket`: declared sizes across 10,000 distinct source URLs; signed requests from the same app are still admitted.
  - `TestImageE2EOneAppCannotSlowAnother`: app A sends 10,000 distinct signed variants at full speed (stub helper sleeping 20 ms per job); app B's ordinary page p99 on the same box stays within 10% of its baseline, and A gets 503 once over its bucket (spec §15 abuse).
  - `TestImageE2EAdmissionUnderMixedLoad`: concurrent malformed, passthrough and resizable requests never run more helper jobs than the slot count, and waiting never exceeds 64.
  - `TestImageCodeImportsNoAWSSDK` (spec §13, in the way of `asset_boundary_test.go`): `go list -deps` of `internal/imageurl` and `internal/imagewire`, and the parsed imports of `internal/edge/image*.go` (not `_test.go`), name no `github.com/aws/` package. The scene above is the no-AWS-configuration run.
- [x] **Step 2:** Run `go test ./internal/edge/ -run 'TestImageE2E|TestImageCodeImportsNoAWSSDK' -count=1` with the sandbox off. Expected: PASS. Add weights for each test over a second.
- [x] **Step 3:** Commit.

### Task 16: Census, merge and CI

**Files:**
- Create: `docs/superpowers/notes/census-claims-edge-image-resize-1.tsv`, `docs/superpowers/notes/census-proposal-edge-image-resize-1.md` (written by `make census-propose`), `internal/provision/testdata/plan14-root-reads-edge-image-resize-1.tsv`, `internal/provision/edge_image_resize_1_census_test.go`
- Modify: `internal/provision/plan9_b8_census_test.go` (call the new inventory; it calls `emailUndeclareWriteCensusInventory` as of 2026-12-13)

- [ ] **Step 1:** `git fetch origin && git merge origin/main`.
- [ ] **Step 2:** `make census-card`. Compare with "Census impact"; any unit not listed there is explained in its claim or fixed.
- [ ] **Step 3:** Write the CLAIMS file, run `make census-propose NAME=edge-image-resize-1 CLAIMS=docs/superpowers/notes/census-claims-edge-image-resize-1.tsv`, write the record-write inventory layer.
- [ ] **Step 4:** Run `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestPlan9B8RecordWriteCensus|TestPlan9B8CensusRejectsNewSites|TestCensusScopeIsTheRootBinary' -count=1`. Expected: PASS. Run the cross-compiles, `go vet -tags rootrunner,carlos_cutover_witness ./...` (as `make test` does), `gofmt -l .` and `make code-health`. Expected: clean. The census card follows AGENTS.md's current claim rules, including `moved from <file>:<unit>; ` for a moved unit.
- [ ] **Step 5:** Commit and push; brief Astra for the census card and the branch review together, and Fable for the branch; record census verdicts on #280.
- [ ] **Step 6:** After the review rounds (at most three), merge main again, push, wait for green CI on the tip, merge per Global Constraints. Then read `main`'s CI run.

## Review log

Round 1 of at most 3: Astra, against `3791cfaf` (`docs/superpowers/plans/CODEX-FINDINGS-IMAGE-RESIZE-PLANS.md`), NOT READY with 9 P1s and 3 P2s across both plans. Every citation was checked against the code and held; none was declined. Findings 7, 10 and 12 are plan 2's and are logged there; 8 and 9 touch both plans.

| finding | fault family (invariant) | disposition |
|---|---|---|
| P1-1 prepared creations publish retired keys | spec §5: no record from key state older than the latest completed change | Accepted, fixed for the family, not the one path: records are created keyless on every path, and only `applyImageKeysLocked` (under `s.lockApp`, state read in the same hold) gives a record keys, after its publication, so a prepared body published late (`finishCopiesClaimCreate`, `allocRecordLocked` and its recovery replays) can never carry retired keys; a miss fails closed. A witness in every console fixture refuses any keyed create and any key write from elsewhere. Gap 5; Task 6 (rotation and deletion in the private-storage gap and before allocation recovery); Task 7's publication test. |
| P1-2 local handler omits the upstream identity check | asset-cache ownership isolation | Accepted. `assetUpstreamMatches` is required before keys, lookup or acquisition; disagreement is 503 `busy`, never forwarded. Gap 17; Task 11 order and `TestUpstreamMismatchIsBusyWarmAndCold` (warm and cold). The far side already requires the home's match (Task 12). |
| P1-3 agent-writable state can remove the fence | spec §6: rollback refused through the whole drain window | Accepted, refused up front with root-owned state: `ExecStartPre=-+` on `carlos-edge.service` runs `carlos system image-fence note` as root at every agent start and records arming and the disarm time in `/opt/carlos/system/router/image-fence.json`; the agent can only read it, and arms images only with a fresh note for its own start. The apply reads no agent-writable path. Gap 10; Tasks 14 and 15; Census impact. |
| P1-4 retry needs plaintext the console cannot recover | key state recovers every partial fan-out without plaintext or rotation | Accepted. State stores the envelope and `sealed_to`; the config value is that envelope reapplied as a sealed `appconfig.Var`; delete is idempotent with no state. Gaps 6 and 7; Task 6 (`TestKeyRetryAfterConfigFailureInAFreshConsole`, `TestDeleteTwiceSucceedsAndFinishesAPartialDelete`). |
| P1-5 backhaul scrubber strips image-source acks | spec §6: acknowledged fills reach verification; metered once | Accepted. `backhaulProxy` takes a `backhaulMode` with an image-source keep set; `scrub_guard_test.go` updated. Gap 3; Task 12 (`TestBackhaulImageSourceModeKeepsOnlyItsAck`). |
| P1-6 ordinary-hop returns precede the 409 hook | spec §6: an image-source request never falls back to ordinary-hop handling | Accepted for every exit: the source fill is dispatched immediately after `acceptHop`, before every ordinary return and before the meter, on every box of this release; every return of the handler is one of three answers, checked by a `go/ast` test. Gap 16; Task 12 (removed route on two real edges, plus regional deny, import gate, disabled plan, HA forward). |
| P1-8 two seconds after close is not proof of exit (edge half) | spec §6 step 5: the slot is held until the helper exits | Accepted, the db-read precedent: the edge half-closes and holds the slot until EOF, else until the `carlos-image@` unit count shows the job gone. Gap 15; Tasks 9 (`awaitImageExit`, `WorkerExitGrace`) and 11. The worker half is plan 2 Task 2. |
| P1-9 format tests contradict negotiation (plan 1 half) | lookup and output use the spec's format class | Accepted. Browsers and curl expect AVIF (the stub advertises it); WebP and legacy are exercised with `image/avif;q=0,image/webp` and `image/avif;q=0,image/webp;q=0,image/jpeg`. Task 11. |
| P2-11 the canonical-source check cannot see `RawPath` | spec §3: the asset rule | Accepted. `SplitURL(*url.URL)` refuses a non-empty `RawPath`; tests use real encoded requests. Task 1. |

Round 2 of at most 3: Astra (`CODEX-FINDINGS-IMAGE-RESIZE-PLANS-R2.md`), NOT READY with 2 P1s and 3 P2s; it marked round-1 P1-1 to P1-3, P1-5 to P1-7, P1-9 and both plan-1 P2s resolved, and P1-4 and P1-8 partly. Every citation checked and held; none declined. Round 3 is the last; each fix below closes its family outright.

| finding | fault family (invariant) | disposition |
|---|---|---|
| R2 P1-1 the unit-count fallback does not prove exit (second round in the helper-exit family; stopping rule 2) | spec §6 step 5: the slot is held until the helper exits | Accepted, refused up front and enforced in one place: `imageAdmission` owns both accounting and termination; an exit without EOF keeps its slot and drains admission (no new job) until `systemctl` reports zero `carlos-image@` units, as `dbreads/admission.go` does; no other count is compared; admission also drains at start. Gap 15; Tasks 9, 10 (`TestUnprovenExitDrainsUntilZeroUnits`, `TestMatchingCountNeverReleases`) and 11. |
| R2 P1-2 early dispatch bypasses serving-authority checks | internal fills cannot bypass the checks that decide whether this box may serve the host | Accepted for every gate, not two: one non-writing `servingRefusal` built from the decision halves of all serving-authority gates between `acceptHop` and the local catch (listed in gap 16), each writing gate refactored onto its half, run before any cache read or source work, every refusal the bodyless unmetered 409; a parity table test and an AST guard against uncovered gates; two-edge tests with admission closed and with a held or superseded alias. Gap 16; Task 12. |
| R2 P2-3 deletion copy contradicts idempotent recovery (carried from R1 P1-4) | a partial deletion completes without minting a key | Accepted. IMG-16 is rotation only; deletion with no key succeeds. Copy table; Task 6 already tests it. |
| R2 P2-4 the fence command is missing from parity | every new command lands with registry, parity and docs | Accepted. `system image-fence note` joins the `system-box` parity row with `make parity-doc` and the docsite gate in Task 14; plan 2 Task 2 does the same for `system image-worker`. |
| R2 P2-5 a shared vector is non-canonical | shared positive vectors are canonical URLs | Accepted. The vector is `q=90,f=png`, and `TestVectorsAreCanonical` round-trips every positive vector. Task 2. |

Round 3, the last allowed: Astra (`CODEX-FINDINGS-IMAGE-RESIZE-PLANS-R3.md`, committed `809d3b14`), NOT READY with 1 P1 and 3 P2s; it marked round 2's P1-1, P2-3, P2-4 and P2-5 resolved and P1-2 partly. Every citation checked and held. The P1 was the second round running in the internal-fill serving-gate family (stopping rule 2), so the coordinator took it to Paul, who chose **option A** on 2026-11-10: a narrower v1 where only a box holding the local route row resizes (spec revision 5, ruling R3). No further Astra plan rounds; the build's per-task reviews check what follows. Task numbers in the round 1 and 2 rows above are the pre-revision ones; this plan was renumbered after the cut (old 7 and 8 became 7, old 9 to 11 became 8 to 10, old 12 was replaced by 11, old 13 and 14 became 12 and 13, old 15 was removed, old 16 to 18 became 14 to 16).

| finding | fault family (invariant) | disposition |
|---|---|---|
| R3 P1-1 source fills bypass the home's request protection (second round in the family) | internal fills preserve every serving gate the ordinary path runs | Closed by cutting the feature that produced it (Paul's option A, R3). There is no internal source fill: a far edge has no image handler and sends the request as an ordinary hop, which meets every gate on the home, request protection included. Removed: the early dispatch, `servingRefusal` and its guard, the `carlos-image-source-v1` signatures, the 409 path, the backhaul image-source mode. New Task 11 tests the home's protection blocking `/.carlos/img/w=80/media/.env` through an unarmed and an armed far edge. |
| R3 P2-2 default-bundle writes do not reach owned environments | key delivery agrees with real config delivery | Accepted. Mint and rotation refuse, before any change, an app with instances on an owned environment, naming them (IMG-28), alongside the fleet-key refusal (IMG-17); ensure and delete are never refused. `TestOwnedEnvironmentRefusesMintAndRotationFirst` and `TestRenderedConfigCarriesTheKey` test the resolved configuration, not the raw bundle. Gap 5; Task 6. |
| R3 P2-3 the helper interface does not carry exit proof | the slot is held until exit is proven, through the task interfaces | Accepted. `runImageJob` takes the admission `release` callback, proves exit by EOF, calls `release(proven)` exactly once on every path, then closes the connection; the targeted command names the exit tests; `TestJobHandsExitProofToAdmission` tests the handoff. Gap 12; Tasks 8 and 9. |
| R3 P2-4 ordinary backhaul strips image diagnostics | the mixed-fleet path keeps the `Carlos-Image` contract | Accepted, now the only far-edge path. `Carlos-Image` stays out of `clientScrubVocabulary`, so a verified home's value crosses the backhaul; a second list, `appScrubVocabulary`, strips the app's own at every app-response boundary, checked by `scrub_guard_test.go`. Gap 14; Task 11. |

**Removed by the cut (R3), with their copy, census and parity rows:** the far-edge image handler and source fill (old Task 12), the rollback fence (old Task 15), root's arming record and `carlos system image-fence note` with its `carlos-edge.service` line and parity row (old Task 14), the protocol marker, and the edges-file `img`, `sizes` and `imageKeys` publication with its golden and parsers (old Task 7). Copy rows IMG-28 to IMG-30 (fence) were dropped and IMG-28 reused for the owned-environment refusal; plan 2's rows are renumbered from IMG-29.

**Risk markings after the cut:** RISKY+F on Tasks 2, 6, 7 (signature and keys); RISKY on Tasks 8, 9, 10, 11 (helper wire, admission and exit, source fill and cache, client-boundary scrubs and metering). Task 5 (record and row column), 12 (meters), 13 (arming) and 14 (CLI) are covered by the branch review. No task touches root.

### Branch review

Round 1 of at most 3, against `b692ea02c`: Astra (`REVIEW-FINDINGS-image-resize-p1-branch-astra-R1.md`), NOT READY with 1 P1 and 3 P2s, and every census unit, envelope and record-write entry approved; Fable (`REVIEW-FINDINGS-image-resize-p1-branch-fable-R1.md`), READY AFTER FIXES with 3 P2s.

| finding | fault family (invariant) | disposition |
|---|---|---|
| Astra P1-1 the previous console drops `image_keys` from a record it updates | a mixed fleet keeps the key state | The facts hold; declined as a code change. Every field ever added to `Record` behaves so, no edit here reaches a console already running, and the spec's mixed-fleet promise (§6) is about edges. It fails closed: signed URLs get 403, declared sizes keep working, a deleted key cannot come back, and the key state still holds the key, so a ship or `carlos images key` puts it back. Fable read the same path and called it sound (its P3). The order that avoids it is now a step of the rollout (plan 2, R2 and R6): no key is minted until every console runs the release, and a console rolled back and forward again is followed by `carlos images key` for each app with keys. Keeping unknown fields through a record update is on the follow-up list. The round 1 brief asked for more than the spec does. |
| Astra P2-1 image counters follow a host to its next owner | a job is counted to the app that ran it | Accepted. `SetOwner` zeroes them with the rate-limit counters, in memory and in the stored hour: the last app's jobs of that hour are dropped rather than given to the next one. Counts kept per owner would need a new stored key for a meter nobody is charged for. `TestImageJobsStartAgainWithANewOwner`. |
| Astra P2-2 the unsigned notice counts unknown instances as refusals | a command says only what is true | Accepted. Unknown sizes or a truncated list say nothing about a size; a quality, a format or an uneven box is refused whatever the sizes are. `TestImagesURLUndeclaredNotice`. |
| Astra P2-3 the mixed-load test proves neither bound | acceptance evidence | Accepted. `TestImageE2EAFullQueueIsBusyAtOnce` fills the queue from 64 apps and asks for one more. The mixed-load test now claims only what it measures. That a slot outlasts its worker's connection is `TestJobHandsExitProofToAdmission`, `TestNoEOFReportsUnproven` and `TestUnprovenExitDrainsUntilZeroUnits`. |
| Fable P2-1 `images url` prints the resolved account and app on stdout, and may prompt | a command says only what is true | Accepted. The check writes to stderr and refuses several accounts or apps instead of asking. `--account-id` is checked before the URL is printed (Fable P3). `TestImagesURLCommand`. |
| Fable P2-2 arming dials the helper differently from the jobs | arming proves what serving uses | Accepted. Both dial through `unixdial.Checked`. `TestArmingRefusesASocketJobsWouldRefuse`. |
| Fable P2-3 a test rests on a 200 ms deadline | tests wait on a signal, not the clock | Accepted. The answer and the exit have their own bounds, and the test shortens only the exit's, which is meant to run out. |

Round 2 of at most 3, against `10a6b0ca6`: Astra (`REVIEW-FINDINGS-image-resize-p1-branch-astra-R2.md`), READY AFTER FIXES: no P1, round 1's P1-1 withdrawn, the six fixes closed or corrected, the revised census approved. Its 2 P2s are in tests and end the review (stopping rule 1).

| finding | fault family (invariant) | disposition |
|---|---|---|
| R2 P2-1 the full-queue test leans on short clock windows | tests wait on a signal, not the clock | Accepted. The 64 waiters are placed in the queue and do not expire, and "without waiting" is that no 65th is ever seen in it, which holds at any speed. It fails with the limit removed. |
| R2 P2-2 no case proves the URL check never prompts | a test fails when its rule is broken | Accepted. Standard input counts its reads, and none is allowed. It fails without `noPrompt`. |
