# Edge image resizing, plan 2 (the engine, the helper unit, docs and rollout) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> **Revised 2026-12-14.** Paul picked candidate 3: "Let's do the rust helper. Not all CARLOS deployments will need or want this." Tasks 3 to 7 and the rollout are rewritten for an optional Rust helper. The Go worker, the `imageengine` packages and `carlos system image-worker` are gone from the plan.

**Goal:** Build the image helper as its own small Rust program, deliver it only to the boxes that ask for it, make every transform follow spec §7 (orientation, no metadata, colour, no upscaling, fit, formats), prove it against a malformed-file and bomb corpus, document it in a "Resizing images" page, and roll it out dev first, each rollout step on Paul's go.

**Architecture:** The helper is `carlos-image`, a static Linux executable built from `image-helper/` in this repo. It speaks plan 1's wire itself: systemd starts one per connection to `carlos-image.socket` (`Accept=yes`), it reads one request, runs one job, writes one reply and exits. `carlos` does not contain it and never runs it as root. It is published once per version and pinned in `carlos` by sha256, as `runsc` is: each platform release carries the pinned files, the console mirrors them into the deployment's bucket with the rest of the release, and a root oneshot fetches and checks the file **only on a box whose `host.env` sets `CARLOS_IMAGE_RESIZE=1`**. A deployment that never sets it has no image program on any box. Nothing in `internal/edge` changes.

**Tech stack:** Rust, with one decoder a format (`png`, `image-webp`, and libjpeg-turbo through `turbojpeg`, which also writes JPEG), `fast_image_resize`, `moxcms` (colour profiles), `ravif`, `webp` (libwebp, for encoding only) and `serde_json`, linked statically against musl; Go for the pin, the delivery, the units and the contract tests; systemd socket activation.

**Spec:** `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`, revision 5 (revision 4 approved by Paul on 2026-11-10; revision 5 applies his ruling R3: only a box holding the app's route resizes). Read §0, §2 (anti-goals), §7, §8, §9, §12, §14 and §15. Plan 1 is `2026-11-10-edge-image-resize-plan-1-edge.md`; its Global Constraints, "Spec values, verbatim" and "Spec gaps settled" apply here unchanged.

**Branch:** `edge-image-resize-2`, cut from amadan `main` after plan 1 (`edge-image-resize-1`) has merged. Task 0 runs earlier, on the design branch or a scratch branch, and only its report is committed.

**Gate.** Task 0 is closed: the pick is made. The timings on a dev box are taken during the rollout (R4), as the trial's other purpose, choosing between engines, is gone.

## Global Constraints

Every task's requirements include this section and plan 1's.

- **Implementers are Opus subagents.** Astra reviews the tasks marked **RISKY** before the next task starts; Fable is a second reviewer on the branch. The finished branch gets one Astra and one Fable review. Briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`.
- **Three-round limit.** A review stops at the first round with no P1; at most three rounds per task and three for the branch; a fourth needs Paul's go. Two rounds in one fault family: stop and offer Paul AGENTS.md stopping rule 2's choices.
- **Targeted local runs; CI runs the full suite.** `go test ./internal/imagehelper/... -run 'TestName' -count=1` and the like, for changed packages only.
- **Cross-compile gate.** `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...` and `GOOS=linux GOARCH=arm64 go build ./...` before every push.
- **No image code in `carlos`.** The binary is within 0.3 MB of its ceiling in `.amadan/checks/cross`, and a deployment without the feature should not carry it.
- **CI has no Rust.** The helper is built and unit-tested in a container with a pinned digest, locally and at publication. CI tests the published, pinned file against the wire and the corpus.
- **The helper transforms bytes and nothing else** (media roadmap §3): no network, no files outside its own process, no reads of `/data`, `/etc/carlos` or `/run/carlos`.
- **Copy.** Every docs sentence is an IMG row in `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`, approved through `copy-review` before it is written. Neutral examples only (`shop.example.com`, `/media/`).
- **Spec values for this plan, verbatim.** Unit: `DynamicUser`, `PrivateNetwork`, no writable paths, `MemoryMax=512M`, `CPUQuota=100%`, a small `TasksMax`, `Nice=10`, a 10 s run limit; the socket's `MaxConnections` equals the slot count (`CARLOS_IMAGE_SLOTS`, default half the vCPUs, at least 1). Per job: source at most 32 MiB and 40 megapixels; refuse over 40 megapixels or 16384 pixels a side from the header, before decoding (`too-large`); output at most 4096 pixels a side and 16 MiB. Animated WebP: `passthrough`. Resize filter Lanczos or Catmull-Rom; never upscale (clamp `w` and `h` to the source, keeping the aspect ratio); `fit=inside` fits within `w` × `h`; `fit=cover` fills `w` × `h` exactly, cropped from the centre. Apply EXIF orientation, then drop all metadata (EXIF, XMP, IPTC, comments). Colour must not visibly shift; converting to sRGB and dropping the profile is acceptable. `legacy`: JPEG, or PNG when the source has transparency. Explicit `f=jpeg` from a transparent source is flattened onto white. Default qualities around WebP 80, AVIF 50, JPEG 82, as the spike report fixes them.
- **Spike values, verbatim** (spec §8): box of the smallest flagship size, `t4g.small`, while it serves; cases 4000×3000 JPEG to 800-wide WebP and AVIF, and 1000×1000 JPEG to 80×80 WebP; measure per-job latency, peak memory, throughput at the slot count of §9, behaviour on a malformed-file corpus, and the edge's own p99 while it runs. Bar: WebP under a second for the large case with edge p99 flat. AVIF measured separately; if it misses, `f=auto` never picks AVIF in v1. Of the candidates that clear the bar, the one with the least to operate wins, and the cross-compile gate must still pass.

## Review Focus

1. **A CMYK or YCCK JPEG** (common from print and design tools). A person expects a normal-looking resized image or a clean `invalid`, never inverted colours. Test: Task 4, `TestCMYKJpegKeepsItsColours`.
2. **A JPEG carrying a Display P3 ICC profile** (what phones produce). A person expects the resized copy to look the same next to the original in a browser, not washed out. Test: Task 4, `TestDisplayP3ConvertsToSRGB` (mean ΔE of a test patch under 2).
3. **A JPEG truncated mid-scan** (an upload cut short). A person expects `invalid`, not a half-grey image cached for a year. Test: Task 5, corpus row `truncated-scan.jpg`.
4. **A palette PNG with `tRNS` transparency** (an icon), asked through `legacy`. A person expects a PNG with the transparency kept. Test: Task 4, `TestLegacyKeepsTransparency`.
5. **A portrait phone photo (EXIF orientation 6) asked for `w=160,h=90,fit=cover`.** A person expects a 160×90 crop of the upright picture, not of the sideways sensor image. Test: Task 4, `TestOrientationAppliesBeforeCover`.

## Census impact

Expected; `make census-card` is authoritative.

- **New files under `internal/host/units`** (whole-file scope): `carlos-image.socket`, `carlos-image@.service`, `carlos-image-ensure.service`.
- **New root code:** `carlos system image-ensure` (reads `/etc/carlos/host.env` and the deployment bucket, writes under `/var/lib/carlos-image`, starts and stops one socket).
- **Changed units:** `internal/host/systemunits.go` and the per-box render of the socket's `MaxConnections`; `carlos-edge.service` wants `carlos-image-ensure.service`.
- **The helper itself** runs as a `DynamicUser` with no network and no files, so it makes no root decision. What vouches for it is the sha256 in `internal/imagehelper/pin.go`. Say so on the card: `checkRootExecInputs` looks up a unit's program by its file name and finds no such file in the repo.
- Overlay, card and verdicts as in plan 1, with the name `edge-image-resize-2`.

## Copy strings

Task 1 adds these rows to the copy record as `pending` and runs the copy review. All are in `docs/site/images.md` unless noted.

| id | where | what it says |
|---|---|---|
| IMG-29 | `docs/site/images.md`, `docs/site/nav.json` | the title "Resizing images", the nav label, and the opening paragraph: what the edge does, made once on each box that holds the app's route and reached from any edge, metadata removed |
| IMG-30 | | the URL shape and one worked example |
| IMG-31 | | the options table: each key, its values, its default, and that only the canonical spelling is accepted |
| IMG-32 | | declared sizes: `--image-sizes`, `imageSizes`, the 1 to 8, 16 to 4096 grammar, and what an unsigned URL may ask for |
| IMG-33 | | the avatar example and the `srcset` example |
| IMG-34 | | signing: `carlos images key`, `CARLOS_IMAGE_KEY`, and the prose and code comments around the Go and JavaScript recipes |
| IMG-35 | | rotation and deletion: one rotation of grace, and the minute and hour bounds |
| IMG-36 | | sources: an explicit `Cache-Control` lifetime is required, the edge applies no default, and `no-transform` is honoured |
| IMG-37 | | formats: `Accept` decides AVIF, WebP or JPEG/PNG, `Vary: Accept`; metadata is removed from resized images only; passthrough bytes are the app's own |
| IMG-38 | | the limits table |
| IMG-39 | | every `Carlos-Image` value and every status code, in one table |
| IMG-40 | `docs/site/cli.md` | one sentence under `### carlos images` linking to the new page |

## File structure

| File | Responsibility |
|---|---|
| `image-helper/` (create) | The Rust crate: `src/main.rs` (one connection), `wire.rs`, `options.rs`, `decode.rs`, `colour.rs`, `meta.rs`, `transform.rs`, `encode.rs`, its tests, `Cargo.lock`, and `build.sh`, whose header says how to build and test it. |
| `internal/imagehelper/corpus/gen`, `internal/imagehelper/testdata/corpus` (done) | The corpus and how it was made. |
| `internal/imagehelper/pin.go` (create) | The pin: the version and each platform's sha256, and what follows from them. |
| `internal/imagehelper/contract_test.go` (create) | The helper, as a process, against the wire and the corpus. |
| `cmd/runsc-assets` (modify) | Puts the pinned files in a release's artifact directory too. |
| `internal/console/imagehelpermirror.go` (create) | The console's copy into the deployment's bucket. |
| `internal/host/imageensure.go` (create), `systemunits.go`, `claimunit.go`, `imagearm.go` (modify) | Fetching, the units, arming. |
| `internal/host/units/carlos-image.socket`, `carlos-image@.service`, `carlos-image-ensure.service` (create), `carlos-edge.service` (modify) | The units. |
| `system.go`, `parity/*` (modify) | The `image-ensure` leaf. |
| `docs/site/images.md` (create), `docs/site/nav.json`, `docs/site/cli.md` (modify) | Docs. |
| `internal/docsite/images_recipe_test.go` (create) | Runs the docs' Go and JavaScript recipes against plan 1's vectors. |

---

### Task 0: The engine spike (a gate; the controller runs it)

**Output:** `docs/superpowers/reviews/2026-11-10-edge-image-resize-engine-spike.md`, committed. Scratch lives under `$TMPDIR/imgspike` on docs-t1 and `/var/tmp/imgspike` on the box, both removed at the end.

**Needs Paul's go before Step 4**, as one scoped approval: the dev account and region, the one dev box named, files under `/var/tmp/imgspike` only (no package installed system-wide), a scratch prefix in the dev release bucket for the transfer, about an hour of CPU load at one job at a time on a box serving dev tenants, and the cleanup in Step 9.

- [ ] **Step 1: Choose the box.** A dev box of instance type `t4g.small` (arm64, 2 vCPU, 2 GiB) that is serving: armed edge, its usual dev tenants, one of them a test app with a declared asset prefix the load generator can request. Find it with the dev AWS profile (`aws ec2 describe-instances --filters Name=instance-type,Values=t4g.small`) and `carlos system status` against the dev console. If no dev box of that type serves, stop: launching one is an infrastructure change that needs Paul's approval. Record the OS, kernel and `systemctl --version` in the report. §9's slot count on this box is 1.
  **Found (2026-12-14):** none fits. Dev's three `t4g.small` boxes are a PDF box, a demo box and a fleet drill box, and none homes an app with a cached asset. The nearest is `carlos-dev-ie` (`sophie-knitting`, `i-05498eada6f0afd23`, eu-west-1): a `t4g.medium`, with the same two CPUs as the small and 4 GiB of memory, not 2; Debian 13, about 4% CPU, home of `assetcheck` (asset cache on, `/assets/`) and of the dev console. Load comes from `carlos-dev-ie-b` (`i-046c7fe43620944bc`). The report says the box is a medium, and judges memory by the job's own 512 MiB limit against a small's 2 GiB.
- [ ] **Step 2: The corpus and the inputs.** Build Task 2's corpus generator first (it is engine-neutral; Task 2 commits it) and generate the corpus. For the cases, use a public-domain 4000×3000 photograph (record its source URL and licence in the report), re-encoded as a quality-90 baseline JPEG with no metadata, and a 1000×1000 centre crop of it. A synthetic image is not enough: encode time depends on content.
- [ ] **Step 3: Build each candidate as one CLI**, `imgspike <job> <in> <out>` where `<job>` is `large-webp` (800 wide), `large-avif` (800 wide), `avatar-webp` (80×80, `fit=cover`), or `corpus` (`w=80`, `legacy`), exiting 0 after writing the output, 3 for `too-large`, 4 for `invalid`. Build them on docs-t1 under `$TMPDIR/imgspike`:
  1. **Go with wazero codecs:** a scratch module requiring `github.com/gen2brain/webp`, `github.com/gen2brain/avif`, `github.com/gen2brain/jpegli` and `golang.org/x/image/draw` (Catmull-Rom). `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build`. Build it twice, once with wazero's compiler and once forced to its interpreter, and measure both: the compiler needs `MemoryDenyWriteExecute=no` on the helper unit, the interpreter does not.
  2. **vips as a fetched binary:** on the box, under `/var/tmp/imgspike/vips`, `apt-get download` the `libvips-tools` dependency closure and `dpkg -x` each package into that directory; a two-line wrapper runs `vips thumbnail` (and `vips copy` for format) with `LD_LIBRARY_PATH` set. If the closure will not run that way, record candidate 2 as "needs a system package" and ask Paul before installing anything.
  3. **A Rust helper:** `image` with `fast_image_resize` (Lanczos3), `ravif` for AVIF and `webp` (libwebp, statically built) for lossy WebP, cross-compiled to `aarch64-unknown-linux-musl`. If docs-t1 has no Rust toolchain, ask Paul before installing one (about 1 GB).
  Also build `imgspike loop --job <job> --for <d>` and `imgspike load --url <u> --rps 20 --for 5m` (a Go load generator printing p50, p95 and p99 of the total request time) for linux/arm64.
- [ ] **Step 4: Transfer** (after Paul's go). Upload the binaries, the inputs and the corpus to the dev release bucket's scratch prefix; pull them onto the box via SSM into `/var/tmp/imgspike`; delete the bucket copies.
- [ ] **Step 5: Run the jobs under the helper's limits.** Every job runs as `systemd-run --wait --pipe --collect -p DynamicUser=yes -p PrivateNetwork=yes -p MemoryMax=512M -p CPUQuota=100% -p Nice=10 -p RuntimeMaxSec=10 -p TasksMax=8 /var/tmp/imgspike/<candidate> <job> <in> <out>`, the closest a transient unit gets to the planned `carlos-image@.service`. Peak memory comes from `systemd-run --wait`'s "Memory peak" line (systemd 254 or later); on an older systemd the CLI reads its own cgroup's `memory.peak` and prints it.
- [ ] **Step 6: Take the four measurements, then the corpus check.**
  - **M1, per-job latency:** 50 runs of each of `large-webp`, `large-avif` and `avatar-webp` per candidate; report p50 and p95 wall time, process start included (the helper pays it on every job).
  - **M2, peak memory:** the largest peak over those runs, per case.
  - **M3, throughput at the slot count:** one job at a time back to back for 60 s, `large-webp` and then `avatar-webp`; report jobs per second.
  - **M4, the edge's own p99 under sustained load:** from another dev box in the same region, `imgspike load` against a small cached asset of the test app homed on the box under test. First 5 minutes with no spike load (baseline). Then one driver script on the box under test starts `imgspike loop --job large-webp --for 5m40s` (one job at a time, back to back), waits 20 s, signals the remote load generator to start its 5-minute window (both log wall-clock start and end), and the loop runs 20 s past the window's end, so transform load covers the whole window (P2-12). The report shows both logs' timestamps. Repeat the loaded window with `--job large-avif`; AVIF's verdict uses that run. Report p99 for baseline, WebP load and AVIF load.
  - **Corpus:** every corpus file through each candidate's `corpus` job under the same limits; record per file exit status, wall time and peak memory. A pass is: no job past 10 s or over 512 MiB without systemd ending it, and every malformed or bomb file ending as `too-large` or `invalid` (or a limit kill), never a resized output from a bomb.
- [ ] **Step 7: Judge.** A candidate clears the bar when: `large-webp` p95 is under 1 s; M4's p99 under WebP load is at most 1.10 times the baseline p99 (this plan's reading of "flat"; Paul may set another); M2 is under 512 MiB for every case; the corpus passes. AVIF is on in v1 for the pick when its `large-avif` p95 is also under 1 s, its own loaded window's p99 is at most 1.10 times the baseline, and its peak memory is under 512 MiB; otherwise `f=auto` never picks AVIF. Among the candidates that clear the bar, rank by what there is to operate: inside the `carlos` binary with no new box dependency first; then no `MemoryDenyWriteExecute` exception; then no fetched executable (which `TestCensusScopeIsTheRootBinary` cannot fingerprint); the cross-compile gate must pass in every case.
- [ ] **Step 8: Write the report:** environment; inputs and their sources; a table per candidate (M1 to M4, wazero compiler and interpreter as two rows); the corpus table; the verdict on each bar line; the pick and why; the engine version string the helper will report (it must match `[A-Za-z0-9._+-]{1,64}` and change whenever any codec version changes); the default qualities (start from WebP 80, AVIF 50, JPEG 82; change one only with a reason from the outputs); the AVIF verdict; whether the unit needs `MemoryDenyWriteExecute=no`; how the engine handles ICC profiles; any input formats beyond JPEG, PNG and WebP the engine decodes reliably. Commit it.
- [ ] **Step 9: Clean up:** `/var/tmp/imgspike` on the box, the bucket scratch prefix, `$TMPDIR/imgspike` on docs-t1. Report to Paul with the pick; Task 3 starts on his confirmation.

**Closed (2026-12-14).** Steps 1 to 3 ran, locally; the report has the numbers. Paul picked the Rust helper from them, so Steps 4 to 9 are not run: they would have compared engines on `carlos-dev-ie`. The bar (large WebP under a second, the edge's p99 within 10%) and the AVIF verdict are measured at R4, on the box that is armed there. The tools for it are `imgspike load` and `imgspike loop`, described in Step 3.

### Task 1: Copy rows for the docs, and review

- [x] **Step 1:** Add IMG-29 to IMG-40 to the copy record as `pending`; extend `imageResizeCopyIDs` in `approved_image_resize_copy_test.go` to IMG-40 (plan 1 added IMG-41 to IMG-54).
- [x] **Step 2:** Run `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [x] **Step 3:** Run the `copy-review` skill on the twelve rows. Apply edits verbatim, mark `approved`, save `2026-11-10-edge-image-resize-copy-approved-plan2.json`.
- [x] **Step 4:** Commit.

**Built (2026-12-18).** Paul approved the twelve rows and one more, IMG-55 (the page's line in the docs menu, which the plan had not counted), unchanged. Applied as one step with Task 8, so no row was ever `pending` in the record; the review's result is `2026-11-10-edge-image-resize-copy-approved-plan2.json`.

**Round 2 (2026-12-19).** The branch review (Task 9, round 1: Astra P2-7 to P2-9, Fable P3-2) found five rows untrue or incomplete: IMG-29 said Carloku had resizing on before rollout, IMG-30 and IMG-34 did not say the signature covers the path before percent-encoding, and IMG-38 and IMG-39 gave the wrong retry advice. Paul approved the five rewritten rows unchanged, IMG-34 now with a `sourcePath` comment line in each recipe; the result is `2026-11-10-edge-image-resize-copy-approved-plan2-r2.json`.

**Round 3 (2026-12-20).** The branch review's round 2 (Astra P2-5, P2-6; Fable P3-3): IMG-30 now says a path may hold no `%` and is encoded byte by byte in UTF-8, and IMG-38 and IMG-39 no longer promise that asking again works, and give busy's other causes. Paul approved the three unchanged; the result is `2026-11-10-edge-image-resize-copy-approved-plan2-r3.json`.

### Task 2: The corpus (done 2026-12-14)

`internal/imagehelper/corpus/gen` writes it with the standard library alone, and `MANIFEST.tsv` holds the status the helper answers for each file with `w=80`, class `legacy`. The committed files are the corpus; another Go release's encoders write other bytes. `TestCorpusIsReproducible`.

### Task 3: The helper's process and wire [RISKY (helper wire)]

**Files:** `image-helper/Cargo.toml`, `Cargo.lock`, `src/main.rs`, `src/wire.rs`, `src/options.rs`, `build.sh`; `internal/imagehelper/contract_test.go`.

**Interfaces** (all from plan 1; `internal/imagewire` is the authority):
- stdin and stdout are the connection. One frame in (4-byte big-endian length, at most 4096 bytes of JSON), then exactly `src_len` source bytes; one frame out, then exactly `len` bytes; then exit 0. Unknown JSON fields are ignored.
- `info` answers `{"status":"info","engine":"carlos-image-<version>","avif":<bool>,"inputs":["jpeg","png","webp"]}`. The engine string changes with every published version, as variant keys carry it.
- A request it refuses (version, op, options, class, `src_len` over 32 MiB or zero) is `invalid`, with the body unread. Options are parsed again here, strictly: canonical order, plan 1's ranges, no `s`.
- It never closes its side before it exits, reads the whole request before it replies, and exits right after the reply (`imagewire`'s package comment).
- From the end of the request on, a thread reads stdin: the end of input or any byte ends the process at once. A decode in progress is not waited for. This is simpler than a cancelled context and always within `WorkerExitGrace`.
- A panic is `invalid` while no reply byte has been written. An output over 16 MiB is `invalid`.
- It opens no file and no socket, reads no environment, and writes nothing to stderr but one line for a panic, without any source byte.

- [x] **Step 1: Contract tests in Go**, over the program named by `CARLOS_IMAGE_HELPER` (skipped when it is unset and no pinned file can be had, see Task 5), each one a process as systemd starts it: `TestHelperInfo`; `TestHelperRefusesBadRequests`; `TestHelperLeavesWithTheEdge` (input closed, or a stray byte, in the middle of a 39-megapixel job: gone within `WorkerExitGrace`, with no reply); `TestHelperLeavesOnAShortSource`. Every other test goes through `transform`, which checks that nothing follows the reply and that the process then exits 0 by itself.
- [x] **Step 2:** The crate, with Rust unit tests for the options grammar over `internal/imageurl`'s own test rows.
- [x] **Step 3:** `build.sh`: both architectures in a container named by digest: `cargo audit` (one advisory let through, an unmaintained macro of `rav1e`), the crate's tests, `cargo build --release --locked`, and a check that the file is static.
- [x] **Step 4:** Commit. Reviewed with Task 4.

### Task 4: What a transform does (spec §7) [RISKY (helper output: metadata, bombs)]

**Files:** `image-helper/src/decode.rs`, `src/colour.rs`, `src/meta.rs`, `src/transform.rs`, `src/encode.rs`; `internal/imagehelper/rules_test.go`, `memory_linux_test.go`.

Rules, in order: read dimensions and the animation flag from the header only, before any pixel decode: over 40 megapixels or over 16384 pixels a side is `too-large`; an animated WebP or PNG is `passthrough`. Decode, under the one memory cap; convert to sRGB at full size, in one step for every kind of picture, before anything else is done to it (a Display P3 or other matrix ICC profile converted, CMYK and YCCK through their own profile, or without one as browsers show them, the light each ink leaves; a PNG's cICP, gAMA and cHRM as well as its profile; an unknown profile treated as sRGB; a high dynamic range PNG is `invalid`) and drop the profile; compute the target with `TargetSize` on the upright source: clamp `w` and `h` to the source, keep the aspect ratio; `fit=inside` fits within the box (or the one dimension given); `fit=cover` scales to fill `w` × `h` and crops from the centre; and in every case the scale is also capped so neither output side exceeds 4096, including the side a one-dimension request infers (P2-10: a 1000×10000 source asked for `w=800` gives 410×4096); resize; turn the result upright by the EXIF orientation (the stored picture is resized to the turned target, which is the same thing and moves fewer pixels); encode with no metadata at the report's qualities (or `q`); `legacy` is PNG when any pixel is not fully opaque, else JPEG; explicit `f=jpeg` from a source with transparency is flattened onto white.

The spike found that the Rust JPEG reader takes a truncated scan for a good image, and review found that its strict mode still takes a scan that ends early at a marker. libjpeg-turbo reads JPEGs here instead, with any warning a refusal, as it warns of every scan that ends before its picture does. It is C inside the sandboxed process, as libwebp is.

- [x] **Step 1: Rules tests in Go**, over the program, so they also hold for the published file: `TestCorpusAnswersItsManifest`; `TestEveryResizedOutputIsMetadataFree`; `TestEveryOrientation`; `TestOrientationAppliesBeforeCover` (Review Focus 5); `TestSizes` (never upscaled, no side past 4096, inside and cover); `TestCMYKJpegKeepsItsColours` (Review Focus 1: untagged, YCCK, and with a press profile checked against LittleCMS); `TestInksAreMixedAsColours`; `TestDisplayP3ConvertsToSRGB` (Review Focus 2, by profile, by cHRM, and by a cICP it cannot use followed by a profile); `TestOneColourStep` (the same picture as sRGB, with gAMA, with cICP, as grey with a profile and as grey with cICP, gives the same small copy); `TestPNGGammaIsApplied`; `TestCutPicturesAreRefused` (Review Focus 3); `TestLegacyKeepsTransparency` (Review Focus 4); `TestSixteenBitPNG`; `TestJpegFromTransparentIsFlattenedOnWhite`; `TestExplicitFormats`; `TestOutputIsDeterministic` (same input, same bytes, so the `ETag` is stable); `TestTheLargestSourcesResizeUnderTheCap` and `TestHostileFilesEndAtTheCap` (Linux). JPEG and PNG outputs are decoded with the standard library; a WebP or AVIF output is checked by its header for size and by its chunks or boxes for metadata. Its pixels were compared with the PNG output's through other decoders on 2026-12-14, for five sources: the same colours, way up and transparency.
- [x] **Step 2:** Implement. [x] **Step 3:** Commit. [x] Astra reviewed Tasks 3 and 4 together (three rounds; see the review log).

Memory: the helper sets its own data limit to 480 MiB when it starts (`RLIMIT_DATA`, which counts every allocation, its C libraries' included), under the unit's 512. Peaks at the limit of 40 megapixels, output 4096 wide, arm64: 16-bit RGBA PNG 434 MiB (WebP and AVIF); progressive JPEG of four inks, the costliest kind, 453. Hostile files: Huffman tables that would take 640 MiB end at 472 in 0.4 s, with no reply; a 240 MiB profile is ignored (21); a picture larger than its canvas is `invalid` (21). The largest real sources thus have about 25 MiB to spare. Both files pass every test on their own architecture, except that on this Mac the amd64 file runs under emulation: Rosetta's own memory counts against the cap, and QEMU ignores the cap, so `TestTheLargestSourcesResizeUnderTheCap` and `TestHostileFilesEndAtTheCap` are first judged for amd64 when CI tests the pinned file (Task 5), which must run them.

Dependencies: nothing in `Cargo.lock` was younger than a week when it was locked.

### Task 5: The pin and the release files

**Files:** `internal/imagehelper/pin.go`, `pin_test.go`; `cmd/runsc-assets`; `internal/console/imagehelpermirror.go`; README "Releasing the platform" steps 4, 5 and 7.

- `pin.go` holds the version and the two files' sha256 as Go constants. The engine (`carlos-image-<version>`), the published URL (release `image-helper-v<version>` on carlosframework/releases) and the bucket key (`bootstrap/router/image-helper-<sha256>/carlos-image-<platform>`) follow from them. There is one file and no archive, so `runsc`'s lock file and its parser have nothing to do here.
- `cmd/runsc-assets` puts the two files in a release cut beside `runsc`'s ten, after checking them, so the runbook keeps one command. The README's counts change with them, in the commit that sets the pin.
- Until a version is published the version is empty, `Pin` answers "not published", and Task 6's units stay off.
- The console copies the two files into the deployment's bucket with the rest of a release, by the release's signed checksums, as `mirrorRunscRelease` does. That is one unused file per architecture, under 8 MB, for a deployment without the feature, and nothing on its boxes.
- [x] Tests: `TestPin`, `TestAnEmptyPinIsNotPublished`, `TestCutHoldsTheImageHelper`, `TestMirrorsTheImageHelper`. The console fetches a release's signed sums once for the runtime set and the helper (`mirrorBoxFiles`), and copies the helper the release names, not its own pin's, as it does the runtime.
- [x] Then the contract, rules and memory tests over the pinned file in CI (fetched by digest): `.amadan/checks/image-helper`, from R0 on. The memory tests were first judged on amd64 on 2026-12-18, natively on docs-t1 over a build of `image-helper/build.sh amd64` (podman standing in for Docker): both pass, the largest sources in 6.4 s.
- [x] Publishing needs Paul's go (R0). Published 2026-12-20 on Paul's go; see R0.

### Task 6: Delivery, units and arming [RISKY (root, helper wire)]

**Files:** `internal/host/imageensure.go`, `internal/host/units/carlos-image.socket`, `carlos-image@.service`, `carlos-image-ensure.service`, `carlos-edge.service` (one `Wants=`), `internal/host/systemunits.go`, `claimunit.go`, `imagearm.go`, `internal/managedboot/units.go`, `system.go`.

- **`carlos system image-ensure`**, a root oneshot (`carlos-image-ensure.service`), owns the box's state. `carlos-edge.service` wants it, so it runs at every start of the agent: after a boot, an update, a rollback and a changed `host.env`. The agent does not wait for it.
  - A box that asks (`CARLOS_IMAGE_RESIZE=1` and `CARLOS_ASSET_CACHE=1`, and a published pin): if `/var/lib/carlos-image/carlos-image` is not the pinned file, fetch that into a temporary file beside it, check its sha256, set 0755 and rename it into place; then start `carlos-image.socket`.
  - Any other box: stop the socket.
  - It never runs the file. `Restart=on-failure` every minute, as the bucket may not be reachable yet. `StateDirectory=carlos-image` makes the directory, so bootstrap and the adopt pass need not.
  - One path, replaced whole: a worker that is running keeps the file it started with, and a rollback fetches the old file again.
- **`carlos-image.socket`**: `ListenStream=/run/carlos-image/helper.sock` (root's directory, made by tmpfiles; branch review R1 P1-2), `SocketUser=carlos`, `SocketGroup=carlos`, `SocketMode=0600`, `Accept=yes`, `MaxConnections=` rendered to `imagewire.SlotsFrom` where the other per-box units are (`claimUnitContent`), and put right by the hourly adopt pass when the slots change. It has no `[Install]`: only `image-ensure` starts it.
- **`carlos-image@.service`**: `ExecStart=/var/lib/carlos-image/carlos-image`; `StandardInput=socket`, `StandardOutput=socket`, `StandardError=journal`; `carlos-dbread@.service`'s sandbox lines with `BindReadOnlyPaths=` that file alone and its whole current `InaccessiblePaths=` list; `MemoryDenyWriteExecute=yes`; `MemoryMax=512M`, `CPUQuota=100%`, `TasksMax=8`, `Nice=10`, `RuntimeMaxSec=10`; no writable path and no `PrivateTmp` use.
- **The agent keeps asking.** Plan 1's arming gives up after four questions, and at once when the socket is missing. The file may arrive after the agent starts, so a box that asks for resizing now asks every 5 s four times, then once a minute, until it is armed or the agent ends. An engine that is not the pinned one counts as no answer: just after an update the old file may still be there, and its pictures must not be stored under the new engine's name. It logs the first failure and the success. One admission per process still holds, as it arms once.

- [x] **Step 1: Write the failing tests.** `TestImageEnsureStopsTheSocketUnasked`, `TestImageEnsureInstallsOnlyThePinnedFile` (a wrong body leaves the old file), `TestImageEnsureLeavesAGoodFile`, `TestImageUnitsCarryTheSpecLimits`, `TestImageSocketMaxConnectionsIsTheSlotCount`, `TestAdoptPassRendersChangedSlots`, `TestArmingKeepsAskingForALateHelper`, `TestArmingWaitsForThePinnedEngine`. Also `TestImageEnsureUnaskedIsQuietWhenAlreadyOff`, `TestImageEnsureWithoutAPinIsOff`, `TestImageEnsureInstallsThePinnedFile`, `TestImageEnsureReplacesALink`, `TestImageEnsureRefusesAnUntrustedDirectory`, `TestImageUnitsAreInstalledAndClassified`, `TestArmingSlowsDownAfterItsFirstQuestions`, `TestArmingWithoutAPublishedHelperStaysOff` and `TestBoxImageHelperWantsThePin`.
- [x] **Step 2:** Implement. `image-ensure` joins the `system-box` parity row with `make parity-doc` and the docsite gate. Any unit count goes through `internal/systemd`.
- [ ] **Step 3:** The limits themselves (10 s, 512 MiB, `MaxConnections`, the slot freed only once the unit is gone) are checked under real systemd, in a privileged container with systemd as its first process if the units run there, else on the dev box at R3. Record which, and the four results. **At R3, on the dev box** (2026-12-18): this machine runs no Docker for agents, and the dev box is where the pinned file first runs anyway. R3 also checks one thing the tests cannot: that a `daemon-reload` puts a changed `MaxConnections` into effect on a socket that is already listening, without a restart, with a connection open across the reload. If it does not, the adopt pass must also restart the socket after a slot change. From review round 1 it also checks: a worker cannot write `/tmp`, `/var/tmp`, `/dev/shm` or anything else, and sees only its own file under `/var/lib`; a worker that ignores SIGTERM is gone at 10 s; a burst of short jobs past systemd's default trigger limit leaves the socket listening.
- [ ] **Step 4:** Commit, then Astra review (root units, census).

Built (2026-12-18), with the choices the text above leaves open:

- **Where each unit sits.** The three are in `systemUnitFiles`, so bootstrap, `system apply` and the adopt pass install them; none is in `ensureSystemArmed`, and neither the socket nor the installer has an `[Install]` section. On a managed box the socket and the installer are maintenance units and `carlos-image@.service` is gated on admission, the db-read worker's split. The worker is one of `units_isolation_test.go`'s tenant carriers, so the control channel and every own-uid path stay hidden from it.
- **`MaxConnections`.** `claimUnitContent` renders it from `imagewire.SlotsFrom`, reading `host.env` as systemd reads the agent's `EnvironmentFile` (`sandboxEnvironmentValues`). It is not one of the strictly parsed claim keys, so an odd value falls back to the default and never blocks the claim or control rendering. The shipped line is `MaxConnections=1`: a renderer that does not know the unit, such as an older updater installing this release, leaves a socket that admits fewer jobs than the edge expects, never more, until this binary's adopt pass renders it. The adopt pass rewrites it when the file differs, and also when systemd says the loaded unit is older than the file (`NeedDaemonReload=yes`), the lesson of the demo build slice.
- **The installer.** `Restart=on-failure` every 60 s, `After=network-online.target`, `UMask=0022`. Unasked, or on a build with no pin, it stops the socket only if it is not already stopped, and removes the file. Asked, it checks the directory as `runsc-ensure` does (root-owned, written by root alone), keeps a file that already hashes to the pin, and otherwise fetches into `carlos-image.next` with `release.FetchToFile` (size-limited, sha256-checked), sets 0755, renames it over the file and syncs the directory. A link where the file should be is replaced.
- **The worker** has `MemorySwapMax=0` beside `MemoryMax=512M`, so a job cannot slow down in swap past its limit.
- **Arming.** With no pin for the platform the agent says so once and asks nothing. Otherwise it asks every 5 s four times, then every minute, for as long as it runs; an engine other than `carlos-image-<pinned version>` is no answer. It logs the first failure and the arming.

### Task 7: Two-edge acceptance with the real helper

**Files:** `internal/edge/image_helper_e2e_test.go`.

Plan 1's `newBackhaulScene`, with the stub replaced by a socket that starts the pinned program per connection, behind plan 1's admission: `TestHelperE2EGPSNeverReachesAVisitor`, `TestHelperE2EOrientationAndFormats` (P1-9's `Accept` rows), `TestHelperE2EPassthroughs` (animated GIF, no job; animated WebP, one job), `TestHelperE2EBombsAreRefusedNotStored`. Linux only, as the pinned file is. Add test weights.

Built (2026-12-18). The socket is `imagehelpertest.Serve` (`internal/imagehelper/imagehelpertest`, a package only tests import): the program `CARLOS_IMAGE_HELPER` names, one process a connection with the connection as its stdin and stdout and an empty environment, killed at `JobTimeout`, and its live processes as the admission's worker count. It asks the helper what it is first, as the agent does, and the edges arm on that engine. The package also holds what Task 4's tests read outputs with (`Metadata`, `Size`, `Decode`, `Near`, `WantUpright`), moved from `rules_test.go` so both tests read them the same way. The four tests are on plan 1's two-edge scene (`imgAccept`), with the app serving corpus files; the bombs are `claims-65535.jpg`, `side-20000.png` and `42-megapixels.png` (`too-large`) and `truncated-scan.jpg` (`invalid`, Review Focus 3). Like the contract tests, they skip until CI fetches the pinned file (Task 5). On docs-t1, over an amd64 build, each takes about a second; their test weights go in with that fetch, as a row for a test CI skips would only misdeal the shards.

### Task 8: The "Resizing images" docs page

**Files:**
- Create: `docs/site/images.md`, `internal/docsite/images_recipe_test.go`
- Modify: `docs/site/nav.json`, `docs/site/cli.md` (IMG-40), `docs/site/anchors.json` if the docsite gates ask for it

**Interfaces:**
- Consumes: plan 1's `internal/imageurl/testdata/sign-vectors.json`.

The page, in order: what it is (IMG-29); the URL (IMG-30); options (IMG-31); declared sizes (IMG-32); an avatar `<img>` and a `srcset` example on `shop.example.com` (IMG-33); signing, with a Go recipe and a JavaScript recipe, each one self-contained function `signImageURL(keyValue, options, sourcePath, rawQuery)` using only the standard library (Go `crypto/hmac`, `crypto/sha256`, `encoding/base64`; JavaScript `node:crypto` `createHmac`) (IMG-34); rotation and deletion (IMG-35); sources and `Cache-Control` (IMG-36); formats and metadata (IMG-37); limits (IMG-38); `Carlos-Image` values and statuses (IMG-39).

- [x] **Step 1: Write the failing tests.** `TestImagesGoRecipeMatchesVectors`: extracts the page's `go` fence, writes it with a small `main` that reads the vectors file into a temp module, `go run`s it, and compares every `s`. `TestImagesJSRecipeMatchesVectors`: extracts the `js` fence and runs it with `node` against the same vectors; skips when `node` is not installed, as `internal/edge/pending_script_test.go` does. The existing docsite gates (`TestNavCoversEveryPage` or its current name, links, fences) cover the page and the nav entry.
- [x] **Step 2:** Run `go test ./internal/docsite/ -count=1`. Expected: FAIL.
- [x] **Step 3:** Write the page from the approved rows, verbatim. Add IMG-29 to IMG-40 to `imageResizeCopyBuilt`.
- [x] **Step 4:** Run `go test ./internal/docsite/ -count=1` and `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [x] **Step 5:** Commit.

**Built (2026-12-18).** The page is the approved rows in order, with the Go and JavaScript recipes between IMG-34 and IMG-35. IMG-34 is checked part by part, since its comment lines and error message sit inside the recipes. Each recipe returns the whole URL, and the tests compare it for every vector and check that a key with no dot is refused. `html` and `js` are now known fence languages.

### Task 9: Census, merge and CI

- [x] **Step 1:** `git fetch origin && git merge origin/main`.
- [x] **Step 2:** `make census-card`; reconcile with "Census impact".
- [x] **Step 3:** Write the CLAIMS file; `make census-propose NAME=edge-image-resize-2 CLAIMS=docs/superpowers/notes/census-claims-edge-image-resize-2.tsv`.
- [ ] **Step 4:** Run `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary|TestPlan9B8RecordWriteCensus' -count=1`, the cross-compiles, `go vet ./...`, `gofmt -l .`. Expected: PASS, clean.
- [ ] **Step 5:** Push; Astra reviews the census card and the branch, Fable the branch, at most three rounds; verdicts on #280.
- [ ] **Step 6:** Merge main again, green CI on the tip, merge per plan 1's Global Constraints; read `main`'s run.

---

## Rollout (controller tasks; each needs Paul's go)

Infrastructure and production changes need Paul's explicit go for each step below, asked with the box, the change, the traffic effect and the check. The standing order is dev first.

### R0: Publish the helper

- [x] Ask Paul. Build `image-helper` for both architectures with `build.sh`, run the contract and rules tests on each, and publish them as the release `image-helper-v<version>` on carlosframework/releases, not marked latest. Put their digests in `pin.go`. This comes before Task 5's last test and the merge. Done 2026-12-20, after the merge (27797a4), on Paul's go. Built from main: arm64 natively on the Mac (OrbStack, `build.sh arm64`), amd64 natively on docs-t1 (podman); each build ran the crate's tests and `cargo audit`. Each file then passed `./internal/imagehelper/...` and `./internal/edge -run 'Image|Helper'` on its own architecture (arm64 in a `linux/arm64` golang container: 25 top-level tests, none skipped), first unpinned and again with the pin set. Published as [`image-helper-v1.0.0`](https://github.com/carlosframework/releases/releases/tag/image-helper-v1.0.0), not latest (v0.65.0 stays latest), and checked by downloading both files from the public URL:

  | file | sha256 |
  |---|---|
  | `carlos-image-linux-amd64` | `c5b21ba0f8ab72505b0739bc7753548a2225635f87fc21d54632c2e89dbb83fc` |
  | `carlos-image-linux-arm64` | `dc472eddebd49836198683dc802981b8d978d77528d1c8be8c49f12fd27db49f` |

  `pin.go` pins version `1.0.0` and both digests; the README's release counts follow (ten runtime assets become twelve files in step 4, eighteen sums become twenty, twenty-four attachments twenty-six). Task 5's CI step is `.amadan/checks/image-helper`, chained after `gitleaks` on shard 8: it reads the pin from `pin.go`, fetches the runner's (arm64) file from the CI mirror (`carlos-ci-mirror-640012953448/image-helper/v1.0.0/`, public read on `image-helper/` only, added 2026-12-20 on Paul's choice of the mirror over the GitHub release), checks its digest and runs `./internal/imagehelper/...` and the edge's `Image|Helper` tests over it. A new helper version is uploaded there as well as to the release. Census for the pin: Astra approved the re-pinned `internal/imagehelper` envelope (`REVIEW-FINDINGS-image-helper-r0-astra-census.md`).

### R1: Release

- [ ] Ask Paul. Cut a release containing plans 1 and 2, everything dormant, by the platform release recipe. Push its tag to the GitHub mirror for the flagship's module refs.

### R2: Dev roll

- [ ] Ask Paul. Roll dev by the README's recipe: the console first, then `canary`, then `stable`. Check: `carlos system status` shows the release on every dev box; `carlos assets status <a dev app>` prints the `SIZES` and `KEYS` columns; no dev box has `carlos-image.socket` listening (none is armed).
- [ ] No image key is minted (`carlos images key`, `rotate-key`) until every console of the deployment, and every `carlos` that writes its bucket directly, runs the release. An older one drops `image_keys` from each record it updates, and that app's signed URLs get 403 until a ship or `carlos images key` puts them back (plan 1, branch review, Astra P1-1). After a console rollback, run `carlos images key` for each app with keys once the release is back.

### R3: Arm the dev test app's home

- [ ] Ask Paul, naming the box. On a dev test app's home box (one with `CARLOS_ASSET_CACHE=1`), set `CARLOS_IMAGE_RESIZE=1` in `host.env` and apply it through the path that applies host.env changes, accepting that box's known brief edge restart. Check: `carlos-image.socket` is listening with `MaxConnections` equal to the box's slots; a declared-size request on the box answers `Carlos-Image: resized`; the agent log says image resizing is armed. A box without the setting has an empty `/var/lib/carlos-image` and nothing listening. No far box needs arming (spec R3): R4 runs through an unarmed far box on the new release.

### R4: Dev acceptance (spec §15)

The test app serves, under a declared prefix with an explicit `Cache-Control` lifetime, a 4000×3000 JPEG with EXIF GPS and orientation 6, and a 1000×1000 avatar. Deploy it with `carlos deploy --assets /media/ --image-sizes 48,80,160`. Every check runs through the home box and through a far dev box in another region (`curl --resolve`), with `GET`s and the response headers recorded. Through the far box every answer carries the home's `Carlos-Image` and is metered at the home as a hop; the far box holds no variant.

- [ ] Unsigned declared sizes: `w=80,h=80,fit=cover` is `miss` and `resized`, then `hit`.
- [ ] A refused undeclared size: `w=81` unsigned is 403.
- [ ] A signed odd size: `carlos images key <app>`, restart the test app, `carlos images url <app> /media/photo.jpg --w 333` with `CARLOS_IMAGE_KEY` from its config: `resized`.
- [ ] Formats by `Accept` (P1-9): Chrome's value and `*/*` give AVIF when the spike enabled it, else WebP; `image/avif;q=0,image/webp` gives WebP; `image/avif;q=0,image/webp;q=0,image/jpeg` gives JPEG; every one carries `Vary: Accept`.
- [ ] The resized photo is upright and has no EXIF (`exiftool` or a hex check on the downloaded file).
- [ ] Passthrough: an SVG under the prefix is served unchanged with `Carlos-Image: passthrough`.
- [ ] Purge: `carlos assets purge <app>`; the next request, at the home or through the far box, is `miss`.
- [ ] Key rotation: `carlos images rotate-key <app>`; the old signed URL still works; a second rotation retires it (403) within the published bounds.
- [ ] **A named-unit route** resizing through its home and a far edge: pick a dev named-unit route that holds an asset generation and declares a prefix serving a JPEG or PNG (`carlos assets status` shows it); if none does, ask Paul which named-unit app to use and what image to serve. Declare sizes on it, then repeat the unsigned and signed checks through home and far.
- [ ] Request protection: `/.carlos/img/w=80/media/.env` through the far box and at the home gets the home's block page (or its watch-mode record), and no source is fetched.
- [ ] Usage: the dev console's usage for the test app shows `image_transforms` and `image_transform_ms`, and requests counted once per visitor response (the far box's at the home, as hops).
- [ ] **The bar (moved from Task 0).** 50 requests each of a 4000×3000 JPEG to 800 wide as WebP and as AVIF, and of a 1000×1000 JPEG to 80×80: p50 and p95 of the job, and its peak memory from the unit. Then `imgspike load` against a cached asset for 5 minutes alone and 5 minutes with jobs back to back. WebP passes under a second with the edge's p99 within 10% of the quiet run; AVIF stays on only if it passes the same test, else the next helper version answers `"avif":false`.
- [ ] Watch the home box's CPU and asset-cache disk for an hour; record both. Report the results to Paul.

### R5: The rest of dev

- [ ] On Paul's go, arm the remaining dev boxes one at a time, checking its socket listens and one of its local routes resizes.

### R6: Flagship

- [ ] Ask Paul. Roll the flagship in the same order, console first (the flagship consumes the release tag: bump its module refs and read the plan first). The rule about image keys in R2 holds here too.
- [ ] Arm the flagship console box first (it homes most apps); check as in R3.
- [ ] Then one small box, watching its CPU and disk for a day.
- [ ] Then the rest, one at a time, on Paul's go for the batch.
- [ ] Tell Paul it is live, so the first consumer (the social app's avatars) can declare sizes and switch its `<img>` tags.

## Review log

Round 1 of at most 3: Astra, against `3791cfaf` (`docs/superpowers/plans/CODEX-FINDINGS-IMAGE-RESIZE-PLANS.md`), reviewing both plans together, NOT READY with 9 P1s and 3 P2s. Every citation was checked against the code and held; none was declined. Plan 1's review log holds the rest.

| finding | fault family (invariant) | disposition |
|---|---|---|
| P1-7 worker and engine import cycle | every task builds; the graph is acyclic | Accepted. A leaf `internal/imageengine` holds `Engine`, `Result`, `Unavailable`, `ReadOrientation`, `HasMetadata`, `TargetSize` (exported); the worker takes the engine as an argument and the root command injects it (`image_engine.go`), so `internal/imagehelper` never imports an implementation. Task 2 builds with `Unavailable` before any engine exists. Architecture; Tasks 2, 3, 4, 7; `TestImportGraph`. |
| P1-8 worker exit not guaranteed (worker half) | spec §6 step 5: the slot is held until the helper exits | Accepted, the db-read precedent: `Serve` watches the connection for the whole job, cancels on EOF or a stray byte, and forces `Exit(3)` after `WorkerExitGrace` whatever the engine does. Task 2 (`TestWorkerExitsWhenTheEdgeGoesMidTransform`), Task 5 (a separate process), Task 6 (root runner: the slot frees only after the unit is gone). |
| P1-9 format tests contradict negotiation (plan 2 half) | lookup and output use the spec's format class | Accepted. Task 7 and R4 expect the engine's best acceptable format for browsers and `*/*`, and use explicit `q=0` exclusions for WebP and JPEG. |
| P2-10 output side cap missing from the geometry | every output within both caps | Accepted. `TargetSize` caps both output sides at 4096, inferred side included, after orientation; tall and wide corpus fixtures. Tasks 2 and 4. |
| P2-12 interference not measured under sustained load | the spike measures p99 under sustained load for each automatic format | Accepted. M4 runs a synchronised back-to-back transform loop that covers the whole 5-minute window with logged timestamps, once for WebP and once for AVIF; AVIF's verdict uses its own window. Task 0 Steps 3, 6 and 7. |

Round 2 of at most 3: Astra (`CODEX-FINDINGS-IMAGE-RESIZE-PLANS-R2.md`), NOT READY with 2 P1s and 3 P2s, all against plan 1; it marked plan 2's round-1 findings P1-7, P1-9 (plan 2 half), P2-10 and P2-12 resolved and P1-8 partly (the edge half). Plan 1's review log holds the round-2 rows; two touch this plan.

| finding | disposition here |
|---|---|
| R2 P1-1 worker exit (helper-exit family) | The worker side (EOF monitor and forced exit, Task 2) is unchanged; Task 6's root-runner check now runs against plan 1's draining admission (no release until zero `carlos-image@` units). |
| R2 P2-4 new commands missing from parity | Applied to this plan's own new command too: Task 2 adds `system image-worker` to the `system-box` parity row, regenerates the parity page and runs the parity and docsite gates. |

Round 3, the last allowed: Astra (`CODEX-FINDINGS-IMAGE-RESIZE-PLANS-R3.md`), NOT READY with 1 P1 and 3 P2s, all against plan 1. The P1 (source fills bypassing the home's request protection) was the second round running in one family; Paul chose option A on 2026-11-10 (spec revision 5, R3): only a box holding the app's route resizes, and other edges backhaul the request as an ordinary hop. No further Astra plan rounds. Plan 1's log holds the dispositions.

| change in this plan | why |
|---|---|
| Copy rows renumbered IMG-29 to IMG-40; IMG-29's page opening says copies are made on the boxes holding the route | Plan 1 dropped its fence rows (R3) |
| Plan 1 task references updated (wire Task 8, serving Task 10) | Plan 1 renumbered after the cut |
| R3 arms only the test app's home; R4 runs through an unarmed far box and checks the home's `Carlos-Image`, hop metering and the home's request protection on `/.carlos/img/w=80/media/.env`; R5 checks sockets and local resizing, not `img` publication; R6's rollback-fence runbook step removed | No far-edge image work, publication or fence remains (R3) |
| Spec reference moved to revision 5 | R3 |

**Revision after the pick (2026-12-14).** Paul chose the Rust helper, as an optional part of a deployment. Tasks 2 to 7 were rewritten; the rules of spec §7 and the corpus are unchanged. No new plan round: Tasks 3, 4 and 6 are RISKY and have their own reviews, and the branch has its own.

### Tasks 3 and 4

Round 1: Astra, against `5e84e190d` (`docs/superpowers/reviews/REVIEW-FINDINGS-image-resize-p2-t3-t4-astra-R1.md`), NOT READY with 3 P1s and 5 P2s. Each was checked against the libraries' sources and held; none was declined.

| finding | disposition |
|---|---|
| P1-1 a WebP's own picture larger than its canvas | Every picture chunk's size must be the canvas's before anything is decoded. `larger-than-its-canvas.webp`, `TestSmallFilesStaySmall`. |
| P1-2 a PNG profile that unpacks to hundreds of MiB | The PNG reader may hold 8 MiB besides the picture, text chunks are not read, and the profile is read in place, not copied. `TestSmallFilesStaySmall`. |
| P1-3 strict JPEG reading takes an incomplete scan | libjpeg-turbo in place of `zune-jpeg`, any warning a refusal, at most 100 scans. `early-end.jpg`, `early-second-scan.jpg`; `TestCutPicturesAreRefused` asks the same of WebP and PNG. |
| P2-4 inks mixed before they are colours | Inks become sRGB at full size, in the same memory. `TestInksAreMixedAsColours`. An RGB profile is still applied to the small copy: unlike inks, two RGB values that look alike are alike, so the order makes no visible difference. |
| P2-5 PNG gamma and chromaticities | cICP, iCCP, sRGB, then gAMA and cHRM; a high dynamic range PNG is refused. `TestPNGGammaIsApplied`, `display-p3-chrm.png`. |
| P2-6 PNG orientation after the picture | The file is read to its end first. `orient-6-after.png`. |
| P2-7 test deadlines | The worker is killed at `JobTimeout` from its start, so no read or write outlasts it. Checked with a program that never answers. |
| P2-8 AVIF metadata not looked at | `avifMetadata` walks the boxes, with `TestAVIFMetadataIsFound`. |

Found with them: an animated PNG lost its animation, and is now `passthrough` as an animated WebP is.

Round 2: Astra, against `3b96ffd59` (`REVIEW-FINDINGS-image-resize-p2-t3-t4-astra-R2.md`), NOT READY with 1 P1 and 3 P2s. It marked round 1's P1s, P2-5 to P2-8 resolved and P2-4 partly. Two fault families had findings two rounds running: memory a job may take (R1 P1-1 and P1-2, R2 P1-1, Huffman tables of a lossless WebP) and colour around resizing (R1 P2-4 and P2-5, R2 P2-2 to P2-4). By AGENTS.md stopping rule 2, Paul chose on 2026-12-15:

- **Memory: one hard limit.** The helper caps its own memory when it starts, for every allocation, its C libraries' included. A job that would pass the cap ends without a reply, which the edge answers as `invalid` (422), and the box is untouched. No more per-format checks. Guard test: hostile files under the cap, and the largest real sources still resized under it.
- **Colour: convert first, always.** One step turns every decoded picture into sRGB at full size, before it is resized: profiles, inks, grey, PNG colour chunks alike. Guard test: the same picture in different encodings gives the same small copy.

Done as ruled. The cap is `RLIMIT_DATA` at 480 MiB, set in `main.rs` before anything else; the per-format memory checks of round 1 went (WebP's own limit is no longer set; the PNG reader's 8 MiB and the canvas check stay, as they also refuse what is malformed). `colour::to_srgb` is the one colour step, called in `transform.rs` straight after decoding; decoders now hand over native samples (grey, grey with alpha, RGB, RGBA, inks) with their profile. Found on the way: `moxcms` 0.9.2's `update_rgb_colorimetry_from_cicp` answers `false` even when it worked, so the profile it set is looked at instead, and a grey PNG's cICP needs a grey profile.

| finding | disposition |
|---|---|
| R2 P1-1 Huffman tables of a lossless WebP | Ends at the cap. `TestHostileFilesEndAtTheCap`, which also checks the file reaches 400 MiB, so the guard is real. |
| R2 P2-2 RGB profiles applied after resizing | The one colour step. `TestOneColourStep`. |
| R2 P2-3 grey profiles discarded | Grey stays grey until the colour step, which takes a grey profile. `same-gray-profile.png`. |
| R2 P2-4 a cICP it cannot use hides the profile | The cICP is used only if it gives a profile that converts; else the iCCP. `display-p3-odd-cicp.png`. |
| R1 P2-4 (partly resolved) | Inks and RGB alike are converted before resizing. |

Round 3, the last: Astra, against `dd5c7206a` (`REVIEW-FINDINGS-image-resize-p2-t3-t4-astra-R3.md`), NOT READY with 1 P1 and 3 P2s. It marked every round-2 finding and round 1's P2-4 resolved. Each new finding was checked against the code and the libraries and held; all four are fixed. Each fixture was seen to fail with its fix taken out.

| finding | disposition |
|---|---|
| P1-1 a JPEG missing whole component scans | libjpeg takes an end marker after the first of several scans and fills the rest with grey. `jpeg_complete` walks the scans first: every component in a scan, and in a progressive file every coefficient, the DC ones to full precision. `no-colour-scans.jpg`, `progressive-no-colour-detail.jpg`; `scans-apart.jpg` is whole and still resized. Same family as round 1's P1-3 (a damaged source taken whole). |
| P2-2 grey PNG gamma ignored | The gamma profile is grey for a grey picture; cHRM is not read for grey. `same-gray-gamma-1.png`, `same-gray-alpha-gamma-1.png` in `TestOneColourStep`. |
| P2-3 narrow-range cICP read as full range | Refused, with high dynamic range (`invalid`). `narrow-range.png`, `high-dynamic-range.png`. |
| P2-4 the memory guard takes half a reply | A reply must be whole, and the helper must then exit cleanly. |
| build: APK packages, `cargo-audit` and its advisories unpinned | Noted; the published file is pinned by its sha256. |

The review's three rounds are spent with a P1 found in the last; a fourth needs Paul's go.

**Paul's ruling (2026-12-18): no fourth round.** Tasks 3 and 4 close on round 3's fixes. The whole-branch review (Task 9, Astra and Fable) carries one focus item for them: a damaged JPEG must be `invalid`, never resized whole. That means `jpeg_complete`'s scan walk (every component scanned; in a progressive file every coefficient, DC to full precision) and the corpus rows `truncated-scan.jpg`, `early-end.jpg`, `early-second-scan.jpg`, `no-colour-scans.jpg`, `progressive-no-colour-detail.jpg` and `scans-apart.jpg`.

### Task 6

Round 1: Astra, against `d014f6ffe` (`REVIEW-FINDINGS-image-resize-p2-t6-astra-R1.md`), NOT READY with 6 P1s and 4 P2s. Each was checked against the code; one P1 is declined, the rest are fixed.

| finding | disposition |
|---|---|
| P1-1 flat tenants can reach the socket | Declined, as the platform's open item rather than this task's: a flat tenant runs as the agent's own uid with `/run/carlos` writable, so it can already rewrite every co-resident tenant's files (`layoutleg.go`, "Why flat is not an admission default"), and the db-read socket has the same exposure. "No untrusted flat code" is #370, with Paul. Using up a box's resize slots is a lesser thing than that. |
| P1-2 writable temporary paths and host IPC | `TemporaryFileSystem=/tmp:ro /var/tmp:ro /dev/shm:ro /dev/mqueue:ro` and `PrivateIPC=yes`, as `carlos-demo-snapshot@.service` (also a `DynamicUser`) has them. The test checks these lines itself, beyond the db-read worker's. Write refusals are checked live at R3. |
| P1-3 a run in flight can undo a rollback | An edge start during a run joins it, so the run checks its inputs (the carlos it runs is still `/opt/carlos/carlos`, and host.env still asks what it asked) before it replaces the file and at its end, and fails if they changed; `Restart=on-failure` then runs the new carlos over the new host.env. The agent does not arm meanwhile, as the helper it finds is not its pinned engine. `TestImageEnsureFailsWhenItsInputsChange`. |
| P1-4 system apply installs a socket staged for another box | Install renders the socket from the box's host.env, as it does the control unit. The render replaces whatever `MaxConnections` line is there, and with no host.env read it writes the shipped 1, so staging and an older copier leave 1. `TestApplyRendersTheImageSocketForTheBox` (8 CPUs, 1, 6 and the default). |
| P1-5 the installer acts outside a group box's permit | The installer is one of the group-masked automatic units (`groupAutomaticUnits`), and run by hand on a group box it changes nothing. A group box has no image resizing. `TestImageEnsureChangesNothingOnAGroupBox`, `TestImageEnsureIsMaskedOnAGroupBox`. |
| P1-6 two code-health sites | The command's context comes from `system.go` (`signal.NotifyContext`, so a stop cancels the fetch); the arming's waits go through a seam, and the test checks the waits it asked for. |
| P2-1 the run limit begins a graceful stop | `KillMode=control-group`, `KillSignal=SIGKILL`. Live at R3. |
| P2-2 a refused claim line widens the socket | The slot count is read before, and apart from, the strict claim keys. With no host.env read the socket gets 1 rather than keeping what was installed: fewer jobs, never more. |
| P2-3 cleanup and reuse skip the root checks | Cleanup checks the directory first (none is nothing to clean). A file is reused only if `execsandbox.OpenRootFile` opens it (root's, one link, no link on the way), hashed and made executable on that descriptor. `TestImageEnsureReplacesAHardLink`, `TestImageEnsureCleansOnlyATrustedDirectory`. |
| P2-4 a burst can fail the socket for good | `TriggerLimitIntervalSec=0`; `MaxConnections` and the edge's admission bound the work. Live at R3. |


Round 2: Astra, against `cd8e663af` (`REVIEW-FINDINGS-image-resize-p2-t6-astra-R2.md`), NOT READY with 1 P1, 2 P2s and 1 P3. It marked R1 P1-2, P1-4, P1-6, P2-1, P2-3 and P2-4 resolved, P1-3, P1-5 and P2-2 partly, and P1-1 declined as directed. The P1 is R1 P1-3's family again, the agent and the helper's engine agreeing: a run can pass its check, and a rollback arm the old agent, before the run renames the new helper in. By AGENTS.md stopping rule 2, Paul chose on 2026-12-18:

- **State the invariant and enforce it in one place: a stored picture was made by the engine its key names.** Every resized reply names its engine (the wire refuses one without), and the edge stores a body only when that is the engine it armed on; any other is `busy` (503), with nothing stored or reserved. The installer's timing no longer matters to what is stored. Guard tests: `TestImageFromAnotherEngineIsNotStored` (edge, a stub answering as another engine) and `TestHelperNamesItsEngineOnEveryPicture` (the helper). The installer's own checks of R1 P1-3 stay: they shorten the time a box is listening when unasked, or not yet armed.

| finding | disposition |
|---|---|
| P1-1 a run can still rename after a rollback arms | Paul's ruling above. |
| P2-1 bootstrap drops the slot count with the settings it refuses | It keeps `imageSlots`. `TestBootstrapKeepsTheSlotsPastARefusedLine`. |
| P2-2 an older updater installs the installer unmasked on a group box | `ConditionPathExists=!/etc/carlos/group.json`, checked before systemd makes the state directory; a managed box has no `group.json` (`namedunitsfetch.go`). |
| P3-1 when the 10 s starts | The comment says the worker's limit starts with the worker, after the edge's. R3 measures the kill from activation. |

Round 3, the last: Astra, against `2b3ab54cd` (`REVIEW-FINDINGS-image-resize-p2-t6-astra-R3.md`), READY AFTER FIXES with 2 P2s and 1 P3. It marked round 2's P1-1, P2-1 and P3-1 resolved and P2-2 partly. Both P2s held against the code and are fixed without a fourth round (stopping rule 1). P2-2 is the third finding in the group-maintenance family (R1 P1-5, R2 P2-2), at P2; its fix removes the unit-file decision that R2's fix added, so the one decision left is root's verified one.

| finding | disposition |
|---|---|
| P2-1 a picture from another engine is not metered | A worker made it, so it is a job: the meter counts `errImageEngine` as it counts a store with no room. `TestEveryHelperJobIsMetered` gains an "other engine" row (503). |
| P2-2 a stray group marker skips maintenance on a managed box | The unit no longer decides by the marker (no `ConditionPathExists`), and `/var/lib/carlos-image` is no longer a `StateDirectory`: image-ensure makes it (0755, then the root-ownership check) only to install, after root's verified group decision (`groupMarkerPresent`, which ignores a stray marker on a verified managed box). So a group box, masked or installed unmasked by an older updater, still gets nothing made, and a managed box with a stray marker still cleans up. `ReadWritePaths=/var/lib` under `ProtectSystem=strict`. `TestImageEnsureMakesItsDirectoryOnlyToInstall`, `TestImageEnsureGroupDecisionIsRoots` (valid identity cleans; invalid or no identity changes nothing), and the unit test refuses any `*Directory=` and any line naming the marker. |
| P3-1 the mismatch test cannot see an aborted reservation | Done, being small: `TestHelperFromAnotherEngineReservesNothing` counts free-space samples, as `TestHelperDeclaredLengthOverCapIsRefusedBeforeReading` does, and wants none. |

### Task 9: the branch

Round 1: Astra, against `b60de274b` (`docs/superpowers/reviews/REVIEW-FINDINGS-image-resize-p2-branch-astra-R1.md`), NOT READY with 2 P1s, 9 P2s and 1 P3, and census rejections of `imageEnsureCurrent`, `carlos-image-ensure.service`, `carlos-image.socket` and the `internal/host` and `internal/host/units` envelopes. Fable (`REVIEW-FINDINGS-image-resize-p2-branch-fable-R1.md`), READY AFTER FIXES with 2 P2s and 3 P3s. Both found the focus item's hole: an arithmetic-coded JPEG. Each finding was checked against the code and held; one half of one is declined.

| finding | disposition |
|---|---|
| Astra P1-1, Fable P2-1: an arithmetic JPEG cut short is resized | `jpeg_complete` takes only Huffman-coded frames (0xc0 to 0xc2): libjpeg warns when a Huffman scan ends early, and the warning fails the decode, but fills an arithmetic one with zeros silently. Browsers show neither arithmetic nor lossless JPEGs. Corpus: `arithmetic.jpg` and `arithmetic-refinement-lost.jpg`, invalid; the latter also through both edges (`TestHelperE2EDamagedJPEGsAreRefusedNotStored`, its own test as the unsigned bucket holds ten jobs). |
| Fable P2-2: nothing tests DC precision or successive approximation | `dc-refined.jpg` (DC in two passes, resized; the Go decoder reads it pixel for pixel as `progressive.jpg`), `dc-refinement-lost.jpg` and `dc-unrefined.jpg` (invalid), the first also through both edges. |
| Astra P1-2: the socket's parent is the agent's | The socket is `/run/carlos-image/helper.sock`, in a directory tmpfiles makes 0750 root:carlos (the mailer's and pusher's shape), and every unit that hides the pusher's directory hides it too. `TestImageSocketDirectoryIsRoots`; the isolation test's list gains it. |
| Astra P2-1: the installer's claims | Rewritten: the existing-file read, the group decision and managed identity, the systemctl verbs, `.next` cleanup; `imageEnsureCurrent`'s two following stats, `CARLOS_OPT_DIR`, the host.env reopen and the one boolean compared. The overlay is regenerated on main's #1985 and #2010 and sealed after them; the record-write inventory layers on `hostRetireFenceWriteCensusInventory` and re-pins `tmpfilesConf` and `claimBoundTemplate`. |
| Astra P2-2: a release can pass and never arm | `imagehelpertest.CheckPinned`: where the platform has a published pin, the real helper's sha256 and its exact engine must be the pin's, in the contract test and the two-edge acceptance; unpinned, it says so and goes on. `TestPinnedMismatch` has the mismatch rows. |
| Astra P2-3: empty files pass | Only `empty.bin` may be empty, and it must be; `TestCommittedCorpusIsWhole` fails any other empty file without a helper, and compares every committed file with the generator's bytes where this Go's JPEG and PNG encoders agree with the ones that wrote the corpus (Go 1.27's do; 1.26's PNG does not). |
| Astra P2-4: output checks accept broken results | Determinism now wants resized, `image/<class>` and a body on both runs. Declined: decoding WebP and AVIF output in the tests. Go has no AVIF decoder, and `golang.org/x/image/webp` is not a dependency of this module; adding one for a test is out of this branch. The pixels each encoder is given are the same for every format (decode, sRGB, resize and turn are format-blind), and turning upright is checked pixel by pixel on JPEG output at both edges; WebP and AVIF output is checked for its size, type and lack of metadata, and the encoders are libwebp (`webp`) and rav1e (`ravif`). On the follow-up list. |
| Astra P2-5: stderr races the worker | `worker.said()` kills the worker and waits for it to be gone before reading stderr, in the contract and memory tests. |
| Astra P2-6, Fable P3-1: a stale `.next` | `off` removes `carlos-image` and `carlos-image.next`; a reused file removes a stale `.next`. Both tests seed one. |
| Astra P2-7, Fable P3-2: "Carloku has it on" | Copy round 2: IMG-29 without the sentence. |
| Astra P2-8: signing over the decoded path | Copy round 2 (IMG-30, IMG-34); the recipes escape the path as Go's `EscapedPath` does; a vector with a space and an é; `TestImageSignedOverTheDecodedPath` at the edge. |
| Astra P2-9: limits and retry advice | Copy round 2 (IMG-38, IMG-39): 422 is the picture, 503 is busy and worth a retry. |
| Astra P3-1: the transform summary's order | Done: "judge the size, decode, convert to sRGB, resize, turn upright, encode." |
| Fable P3-3: the colour fallback is wrong for RGB | Done: a transform that fails is a panic, which the helper answers as invalid, not a fallback. |

Follow-up list (P3s and the declined half): decode WebP output in the acceptance tests if `golang.org/x/image` joins the module.

Round 2: Astra, against `c871451e8` (`REVIEW-FINDINGS-image-resize-p2-branch-astra-R2.md`), NOT READY with 1 P1, 6 P2s and 1 P3; it marked round 1's two P1s resolved, P2-4 resolved with the declined half accepted, and approved every census unit and envelope but the installer (`carlos-image-ensure.service`, and with it `internal/host` and `internal/host/units`). Fable (`REVIEW-FINDINGS-image-resize-p2-branch-fable-R2.md`), READY AFTER FIXES with 1 P2 and 5 P3s. Astra's P1 is the damaged-JPEG family two branch rounds running, and Fable's P2 the family of its round-1 P2-2, so by stopping rule 2 Paul chose on 2026-12-19: **check the scans form a progression** (Astra's recommendation), and **run the arithmetic fixtures once with the frame check taken out, replacing any that stays invalid**.

| finding | disposition |
|---|---|
| Astra P1-1: a DC sent again over a finished picture | `jpeg_complete` now keeps the bit each coefficient is at, as libjpeg does: a first scan (Ah 0) may send only what was never sent, and a refinement must move a coefficient from Ah to Ah-1. `dc-sent-twice.jpg` (Astra's witness: Go's decoder reads every pixel of it differently from `progressive.jpg`) and `ac-sent-twice.jpg` are invalid, `ac-refined.jpg` (AC in two parts) resized, the two invalid ones also through both edges. Built once with the old rule, both answer `resized`. |
| Fable P2-1: the arithmetic rows may not guard the frame check | Run on docs-t1 with the check taken out: `arithmetic.jpg` answered `resized`; `arithmetic-refinement-lost.jpg` stayed `invalid`, so it is replaced by `arithmetic-cut-short.jpg`, a real arithmetic-coded file (`orient-1.jpg` through libjpeg-turbo 3.1.3's `jpegtran -arithmetic`, embedded in the generator) with its scan cut in half and its end marker kept, which `djpeg` decodes without a word and the helper without the check answers `resized`. (A progressive arithmetic file cut short was tried first; the walk refuses it whatever the frame check does, so it guards nothing.) |
| Astra P2-1: an unpinned file passes where a pin exists | `CheckPinned` takes this platform's pin: the file must be it, naming its engine, unless `CARLOS_IMAGE_HELPER_DEV=1`, which it logs (Fable P3-4). Rows for another platform's file, an unknown file, and dev not excusing a wrong engine. |
| Astra P2-2: the installer's claim omits two stores | The claims name S3, the `CARLOS_DEPLOYMENT_DIR` store (its safefile checks, unlike the installed file's) and the fleet door, all through `release.FetchToFile`'s digest check. Overlay resealed after main's `import-config-env`. |
| Astra P2-3: an interrupted fetch leaves the writer's stage | Both paths reap `safefile` stages older than 10 minutes (`safefile.ReapStages`); a failure is logged and the next run tries again. `TestImageEnsureReapsAnAbandonedFetch`: an old stage goes; a live one and a look-alike stay. |
| Astra P2-4: the corpus check switches off whole | This package's own JPEGs (`ownEncoded`) are compared byte for byte under every Go; the stdlib-made ones by their markers and scans (`jpegShape`), and the three cuts must be half of `metadata.jpg`'s scan (`TestCommittedCutsAreHalfAScan`). |
| Astra P2-5, Fable P3-3: `%` and non-UTF-8 paths | Copy round 3 (IMG-30): no `%` in the path, characters encoded byte by byte in UTF-8. A vector with `(1)!*'` (Fable P3-2). |
| Astra P2-6: retry advice | Copy round 3 (IMG-38, IMG-39). |
| Astra P3-1: the damaged-JPEG test's description | Rewritten. |
| Fable P3-1: no belt if tmpfiles failed | `DirectoryMode=0750` in the socket: a directory systemd makes is root:root 0750, the agent cannot dial, the box does not arm. |
| Fable P3-5: stale words | `decode.rs`'s comment on what libjpeg warns of; the plan's socket path. |

Fable's note that CI runs no helper test holds: `build.sh`'s comment said otherwise and now says to run them on Linux, which every round here has (docs-t1, amd64).

Round 3, the last: Astra, against `c243d686c` (`REVIEW-FINDINGS-image-resize-p2-branch-astra-R3.md`), NOT READY with 1 P1, 2 P2s and 3 P3s; it marked round 2's P1 resolved and approved all 28 census units, the eight envelopes and the record-write layer. Fable (`REVIEW-FINDINGS-image-resize-p2-branch-fable-R3.md`), READY with 3 P3s; it traced libjpeg's default progressive script through the new check and found nothing valid refused and nothing silent let through.

**Paul's ruling (2026-12-20) on Astra's P1: accepted as a known limit.** In libjpeg-turbo 3.1's `decode_mcu_AC_first` (`jdphuff.c`), a zero run can carry `k` past the scan's `Se` and the coefficient is still written (to `jpeg_natural_order[k]`, whose sixteen extra entries keep the store inside the block), with no warning. So a progressive AC scan whose coded symbols are arranged to balance exactly can write a coefficient outside its declared band, over one an earlier scan finished, and the walk of the headers cannot see it. A cut-short or half-arrived file, which the closing condition was about, is still refused: ordinary damage throws the symbol count off, and libjpeg warns at the marker or of extraneous bytes. Browsers decode the original with the same library, and only an app's own images are its sources. Checking where entropy symbols write is on the follow-up list.

| finding | disposition |
|---|---|
| Astra P1-1: a damaged AC scan writes outside its band | Accepted as a known limit (above). |
| Astra P2-1: a quick restart leaves a young stage for good | Both paths now take an exclusive, non-waiting `flock` on `/var/lib/carlos-image` (`lockImageDir`, opened `O_DIRECTORY|O_NOFOLLOW`) and, holding it, reap stages of any age (`ReapStages(dir, 0)`): only image-ensure writes there, and only under the lock. A run that finds the lock held fails before reaping, removing or fetching; Restart=on-failure runs it again. `TestImageEnsureReapsAnAbandonedFetch` now reaps a fresh stage; `TestImageEnsureWaitsForAnotherRun`. Census: `lockImageDir` is a new unit with its claim, and the installer's claim says so. |
| Astra P2-2: two own JPEGs outside the byte comparison | `cmyk-profile.jpg` and `largest-inks.jpg` are in `ownEncoded`; the memory test checks `largest-inks.jpg` is 7296 by 5400 CMYK. |
| Astra P3-1: the bootstrap comment's fallback mode | Now root:root 0750, the box does not arm. `tmpfilesConf` re-pinned. |
| Astra P3-2: the e2e test calls the arithmetic file progressive | "JPEGs damaged in ways the corpus names". |
| Astra P3-3: the fetch reads 64 MiB and one byte | The claims say so. |
| Fable P3-1: no real encoder's progression in the corpus | `libjpeg-progressive.jpg`, `orient-1.jpg` through `jpegtran -progressive` (libjpeg's default script), resized under both the new and the old rule. |
| Fable P3-2: a frame repeating a component id is refused | Stricter than libjpeg, never looser; such files break the standard. Follow-up list. |
| Fable P3-3: node on the CI runner | Checked on the next CI run's log. |

Follow-up list, as the branch closes: decode WebP output in the acceptance tests if `golang.org/x/image` joins the module; check where a progressive AC scan's entropy symbols write (R3 P1-1); take a frame whose component ids repeat as libjpeg does; an automatic check that every independently encoded corpus file is in `ownEncoded`. Unconfirmed: whether the ci-aws runner has node; `TestImagesJSRecipeMatchesVectors` skips without it, the CI log runs without `-v` so a skip leaves no trace, and ten other node-backed tests in the repo share the pattern (Fable R3 P3-3). Census re-verdict at 36e0f02f0: CENSUS APPROVED, seal `191ce901…` (`REVIEW-FINDINGS-image-resize-p2-branch-astra-R3-census.md`); CI passed at 36e0f02f0.
