# Edge image resizing, plan 2 (the engine, the helper unit, docs and rollout) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pick the image engine by a measured spike, run it as a socket-activated per-job helper behind plan 1's wire, make every transform follow spec §7 (orientation, no metadata, colour, no upscaling, fit, formats), prove it against a malformed-file and bomb corpus, document it in a "Resizing images" page, and roll it out dev first, each rollout step on Paul's go.

**Architecture:** The helper is `carlos system image-worker`, started by systemd once per connection to `carlos-image.socket` (`Accept=yes`), modelled on `carlos-dbread.socket` and `carlos-dbread@.service`. It reads one plan-1 request from its connection, runs one job through an `Engine`, writes one reply and exits; it watches the connection for the whole job and exits within a grace of the edge going away, whatever the engine is doing (the db-read worker's rule). The packages form one direction only: `internal/imageengine` (a leaf: the `Engine` interface, `Result`, the metadata and orientation helpers) is imported by the worker `internal/imageworker` and by the engine implementation `internal/imageengine/wasm`; the root command injects the implementation into the worker, so the worker never imports it (P1-7). The engine is whichever candidate the spike (Task 0) picks; Task 3 is written for candidate 1 (Go with wazero-hosted codecs, inside the `carlos` binary) and says what changes for the other two. Nothing in `internal/edge` changes: plan 1's edge already speaks the wire and learns the engine's version and AVIF verdict through the `info` operation.

**Tech Stack:** Go 1.26; for candidate 1 `github.com/gen2brain/webp`, `github.com/gen2brain/avif`, `github.com/gen2brain/jpegli` (wazero), `golang.org/x/image/draw`; systemd socket activation; `internal/imagewire` and `internal/imageurl` from plan 1.

**Spec:** `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`, revision 5 (revision 4 approved by Paul on 2026-11-10; revision 5 applies his ruling R3: only a box holding the app's route resizes). Read §0, §2 (anti-goals), §7, §8, §9, §12, §14 and §15. Plan 1 is `2026-11-10-edge-image-resize-plan-1-edge.md`; its Global Constraints, "Spec values, verbatim" and "Spec gaps settled" apply here unchanged.

**Branch:** `edge-image-resize-2`, cut from amadan `main` after plan 1 (`edge-image-resize-1`) has merged. Task 0 runs earlier, on the design branch or a scratch branch, and only its report is committed.

**Gate.** Task 0 is a gate. Tasks 1 and 2 may start once it is underway (they are engine-neutral); Task 3 onward waits until the spike report is committed and Paul has confirmed the pick. If no candidate clears the bar, stop and report to Paul with the numbers; nothing after Task 2 is built.

## Global Constraints

Every task's requirements include this section and plan 1's.

- **Implementers are Opus subagents.** Astra reviews the tasks marked **RISKY** before the next task starts; Fable is a second reviewer on the branch. The finished branch gets one Astra and one Fable review. Briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`.
- **Three-round limit.** A review stops at the first round with no P1; at most three rounds per task and three for the branch; a fourth needs Paul's go. Two rounds in one fault family: stop and offer Paul AGENTS.md stopping rule 2's choices.
- **Targeted local runs; CI runs the full suite.** `go test ./internal/imageworker/... -run 'TestName' -count=1` and the like, for changed packages only.
- **Cross-compile gate.** `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...` and `GOOS=linux GOARCH=arm64 go build ./...` before every push. The worker's socket entry point is `worker_linux.go` with a `worker_other.go` stub; the engine package itself must build everywhere (candidate 1 does: wazero is pure Go).
- **CGO-free.** Releases and the census build with `CGO_ENABLED=0`; `TestCensusScopeIsTheRootBinary` refuses cgo in the root binary.
- **The helper transforms bytes and nothing else** (media roadmap §3): no network, no files outside its own process, no reads of `/data`, `/etc/carlos` or `/run/carlos`.
- **Copy.** Every docs sentence is an IMG row in `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`, approved through `copy-review` before it is written. Neutral examples only (`shop.example.com`, `/media/`).
- **Spec values for this plan, verbatim.** Unit: `DynamicUser`, `PrivateNetwork`, no writable paths, `MemoryMax=512M`, `CPUQuota=100%`, a small `TasksMax`, `Nice=10`, a 10 s run limit; the socket's `MaxConnections` equals the slot count (`CARLOS_IMAGE_SLOTS`, default half the vCPUs, at least 1). Per job: source at most 32 MiB and 40 megapixels; refuse over 40 megapixels or 16384 pixels a side from the header, before decoding (`too-large`); output at most 4096 pixels a side and 16 MiB. Animated WebP: `passthrough`. Resize filter Lanczos or Catmull-Rom; never upscale (clamp `w` and `h` to the source, keeping the aspect ratio); `fit=inside` fits within `w` × `h`; `fit=cover` fills `w` × `h` exactly, cropped from the centre. Apply EXIF orientation, then drop all metadata (EXIF, XMP, IPTC, comments). Colour must not visibly shift; converting to sRGB and dropping the profile is acceptable. `legacy`: JPEG, or PNG when the source has transparency. Explicit `f=jpeg` from a transparent source is flattened onto white. Default qualities around WebP 80, AVIF 50, JPEG 82, as the spike report fixes them.
- **Spike values, verbatim** (spec §8): box of the smallest flagship size, `t4g.small`, while it serves; cases 4000×3000 JPEG to 800-wide WebP and AVIF, and 1000×1000 JPEG to 80×80 WebP; measure per-job latency, peak memory, throughput at the slot count of §9, behaviour on a malformed-file corpus, and the edge's own p99 while it runs. Bar: WebP under a second for the large case with edge p99 flat. AVIF measured separately; if it misses, `f=auto` never picks AVIF in v1. Of the candidates that clear the bar, the one with the least to operate wins, and the cross-compile gate must still pass.

## Review Focus

1. **A CMYK or YCCK JPEG** (common from print and design tools). A person expects a normal-looking resized image or a clean `invalid`, never inverted colours. Test: Task 4, `TestCMYKJpegKeepsItsColours`.
2. **A JPEG carrying a Display P3 ICC profile** (what phones produce). A person expects the resized copy to look the same next to the original in a browser, not washed out. Test: Task 4, `TestDisplayP3ConvertsToSRGB` (mean ΔE of a test patch under 2).
3. **A JPEG truncated mid-scan** (an upload cut short). A person expects `invalid`, not a half-grey image cached for a year. Test: Task 5, corpus row `truncated-scan.jpg`.
4. **A palette PNG with `tRNS` transparency** (an icon), asked through `legacy`. A person expects a PNG with the transparency kept. Test: Task 4, `TestPaletteTransparencyStaysPNG`.
5. **A portrait phone photo (EXIF orientation 6) asked for `w=160,h=90,fit=cover`.** A person expects a 160×90 crop of the upright picture, not of the sideways sensor image. Test: Task 4, `TestOrientationAppliesBeforeCover`.

## Census impact

Expected; `make census-card` is authoritative.
- **New files under `internal/host/units`** (whole-file scope): `carlos-image.socket`, `carlos-image@.service`.
- **Changed units:** `internal/host/systemunits.go` (`ensureSystemArmed`, `systemUnitFiles`, `ensureSystemUnitsWithGuard`'s arming condition); a new `imageSocketWanted(hostEnv string) (bool, string)` in `internal/host/imageunits.go` reading root-owned `/etc/carlos/host.env` the way `dbReadsSocketWanted` does; the per-box render of the socket's `MaxConnections` (beside `claimUnitContent`'s slice render in `internal/host/claimunit.go`); `system.go` `systemCommand` (the `image-worker` leaf).
- **New envelopes:** `internal/imageengine` (the leaf), `internal/imageworker`, and `internal/imageengine/wasm` (Task 3). Re-pinned: `.` (`system.go`, `image_engine.go`, `go.mod`), `internal/host`.
- **Exec'd files:** `TestCensusScopeIsTheRootBinary` requires a fingerprint for every file a unit's `Exec` line runs. Candidate 1's `ExecStart=/opt/carlos/carlos system image-worker` runs the already-fingerprinted binary. Candidates 2 and 3 would exec a fetched binary with no source in this repo: that is part of their operating cost in the spike's ranking, and choosing either needs a census design first (ask Paul).
- Overlay `plan14-root-reads-edge-image-resize-2.tsv` through `make census-propose NAME=edge-image-resize-2 CLAIMS=docs/superpowers/notes/census-claims-edge-image-resize-2.tsv`; card `docs/superpowers/notes/census-proposal-edge-image-resize-2.md`; Astra reviews; verdicts on #280.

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
| `docs/superpowers/reviews/2026-11-10-edge-image-resize-engine-spike.md` (create, Task 0) | The spike report: numbers, the pick, the engine version, default qualities, the AVIF verdict. |
| `internal/imageworker/corpus/gen/main.go` (create) | Generates the corpus deterministically (stdlib only). |
| `internal/imageworker/testdata/corpus/*`, `MANIFEST.tsv` (create) | The corpus and each file's expected status. |
| `internal/imageengine/engine.go`, `meta.go` (create) | The leaf: `Engine`, `Result`, `Unavailable`, `ReadOrientation`, `HasMetadata`, `TargetSize`. |
| `internal/imageworker/worker.go`, `worker_linux.go`, `worker_other.go` (create) | `Serve` (one job over the wire, EOF monitor, forced exit) and `RunWorker` (`carlos system image-worker`), taking the engine as an argument. |
| `image_engine.go` (create, root) | `newImageEngine()`: `imageengine.Unavailable{}` until Task 3, then the picked engine. |
| `internal/imageengine/wasm/` (create, candidate 1) | Decode, orient, resize, encode. |
| `internal/host/units/carlos-image.socket`, `carlos-image@.service` (create) | The helper's units. |
| `internal/host/imageunits.go` (create), `systemunits.go`, `claimunit.go` (modify) | Arming and rendering the units. |
| `system.go` (modify) | The `image-worker` leaf. |
| `docs/site/images.md` (create), `docs/site/nav.json`, `docs/site/cli.md` (modify) | Docs. |
| `internal/docsite/images_recipe_test.go` (create) | Runs the docs' Go and JavaScript recipes against plan 1's vectors. |

---

### Task 0: The engine spike (a gate; the controller runs it)

**Output:** `docs/superpowers/reviews/2026-11-10-edge-image-resize-engine-spike.md`, committed. Scratch lives under `$TMPDIR/imgspike` on docs-t1 and `/var/tmp/imgspike` on the box, both removed at the end.

**Needs Paul's go before Step 4**, as one scoped approval: the dev account and region, the one dev box named, files under `/var/tmp/imgspike` only (no package installed system-wide), a scratch prefix in the dev release bucket for the transfer, about an hour of CPU load at one job at a time on a box serving dev tenants, and the cleanup in Step 9.

- [ ] **Step 1: Choose the box.** A dev box of instance type `t4g.small` (arm64, 2 vCPU, 2 GiB) that is serving: armed edge, its usual dev tenants, one of them a test app with a declared asset prefix the load generator can request. Find it with the dev AWS profile (`aws ec2 describe-instances --filters Name=instance-type,Values=t4g.small`) and `carlos system status` against the dev console. If no dev box of that type serves, stop: launching one is an infrastructure change that needs Paul's approval. Record the OS, kernel and `systemctl --version` in the report. §9's slot count on this box is 1.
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

### Task 1: Copy rows for the docs, and review

- [ ] **Step 1:** Add IMG-29 to IMG-40 to the copy record as `pending`; extend `imageResizeCopyIDs` in `approved_image_resize_copy_test.go` to IMG-1 to IMG-40.
- [ ] **Step 2:** Run `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [ ] **Step 3:** Run the `copy-review` skill on the twelve rows. Apply edits verbatim, mark `approved`, save `2026-11-10-edge-image-resize-copy-approved-plan2.json`.
- [ ] **Step 4:** Commit.

### Task 2: The corpus, the engine interface and the worker [RISKY (helper wire)]

**Files:**
- Create: `internal/imageengine/engine.go`, `internal/imageengine/meta.go`, `internal/imageengine/meta_test.go`, `internal/imageworker/worker.go`, `internal/imageworker/worker_linux.go`, `internal/imageworker/worker_other.go`, `internal/imageworker/worker_test.go`, `internal/imageworker/corpus/gen/main.go`, `internal/imageworker/testdata/corpus/` (generated, committed), `internal/imageworker/testdata/corpus/MANIFEST.tsv`, `image_engine.go` (root)
- Modify: `system.go` (`raw("image-worker", box, func(args []string) { imageworker.RunWorker(args, newImageEngine()) })` beside `db-worker`), `parity/parity.tsv`, `docs/parity.md`

**Interfaces:**
- Consumes: `imagewire.ReadRequest`, `WriteReply`, `MaxSource`, `MaxOutput`, `ValidEngine`, `WorkerExitGrace` (plan 1 Task 8); `imageurl.ParseOptions`, `imageurl.Class` (plan 1 Tasks 1, 3).
- Produces in `internal/imageengine` (imports only `imagewire`, `imageurl` and the standard library):
  - `type Engine interface { Info() imagewire.Reply; Transform(ctx context.Context, src []byte, o imageurl.Options, class imageurl.Class) (Result, error) }`
  - `type Result struct { Status string; Type string; Out []byte }` (status one of `resized`, `passthrough`, `too-large`, `invalid`)
  - `type Unavailable struct{}`: `Info()` answers an empty engine string (plan 1's arming refuses it, so a box with the worker but no engine stays off) and `Transform` answers `invalid`
  - `func ReadOrientation(src []byte) int` and `func HasMetadata(img []byte) bool` (JPEG APP1 EXIF and XMP, APP13 IPTC, COM; PNG `eXIf`, `iTXt`, `tEXt`, `zTXt`; WebP `EXIF`, `XMP `), exported for the engine and every test that checks output is metadata-free
  - `func TargetSize(srcW, srcH int, o imageurl.Options) (outW, outH, cropW, cropH int)`: the §7 geometry on the upright source, including the output-side cap (Task 4)
- Produces in `internal/imageworker` (imports `imageengine`, never an implementation):
  - `type Options struct { Grace time.Duration; Exit func(int) }` (defaults `imagewire.WorkerExitGrace` and `os.Exit`)
  - `func Serve(conn io.ReadWriter, eng imageengine.Engine, opt Options) error`: one request; `info` answers `eng.Info()`; `transform` refuses a `SrcLen` over `MaxSource` or a malformed request with `invalid` before reading the body, reads exactly `SrcLen`, then starts one goroutine reading `conn`: EOF or any further byte cancels the job's context and, if `Serve` has not returned `Grace` later, calls `Exit(3)` (P1-8, `internal/dbreads/worker.go`'s monitor). It parses `Options` again (a failure is `invalid`), calls `Transform` with that context, answers `invalid` for an output over `MaxOutput` or a `Type` other than `image/avif`, `image/webp`, `image/jpeg`, `image/png`, and writes the reply. A panic in the engine is recovered into `invalid`.
  - `func RunWorker(args []string, eng imageengine.Engine)`: on Linux, `Serve` over the socket systemd passes as stdin and stdout (an `io.ReadWriter` joining the two), then exit 0; elsewhere it prints that the worker runs only on Linux and exits 2.
  - The corpus generator writes, deterministically and with the stdlib only: JPEGs at every EXIF orientation 1 to 8 (an asymmetric test pattern); a JPEG carrying EXIF GPS, XMP, IPTC and a comment; a CMYK JPEG; a JPEG with a Display P3 ICC profile and a known patch; a progressive JPEG; truncated JPEGs (mid-header, mid-scan); a JPEG whose SOF claims 65535×65535; a PNG declaring 20000×20000 (a decompression bomb, tiny on disk); a PNG at 7000×6000 (42 megapixels, under the side cap, over the pixel cap); a 1000×10000 and a 10000×1000 PNG (the output-side cap, P2-10); a palette PNG with `tRNS`; an RGBA PNG; a 16-bit PNG; a PNG with a bad CRC; an animated GIF; a lossless WebP and an animated WebP (RIFF `VP8L` and `ANIM`/`ANMF` chunks assembled by hand, per RFC 9649); a WebP with a chunk length past the file's end; an SVG; zero bytes; 64 random bytes. `MANIFEST.tsv` holds `file<TAB>expected` where expected is `resized`, `passthrough`, `too-large` or `invalid` from the worker's point of view.

- [ ] **Step 1: Write the failing tests** (a fake `Engine` in the test; no codec yet). `TestServeInfo`; `TestServeTransformRoundTrip`; `TestServeRefusesOversizedSource` (no body read); `TestServeRefusesBadOptions`; `TestServeRefusesOversizedOutput`; `TestServeRefusesAnUnknownType`; `TestServeRecoversAnEnginePanic`; `TestServeAgainstTheWireClient` (`imagewire.WriteRequest` and `ReadReply` over a `net.Pipe`); `TestWorkerExitsWhenTheEdgeGoesMidTransform` (P1-8, the shape of `dbreads`' `TestWorkerExitsWhenTheAgentGoesMidRestore`: a fake engine that ignores its context blocks; the test closes its end; the `Exit` hook fires within `Grace`); `TestWorkerCancelsTheContextOnAStrayByte`; in `internal/imageengine`, `TestReadOrientationTable` (the eight corpus orientations), `TestHasMetadataTable`, `TestUnavailableIsRefusedByArming` (its `Info().Engine` fails `imagewire.ValidEngine`); `TestCorpusIsReproducible`; `TestImportGraph` (`go list -deps` of `internal/imageworker` names no package under `internal/imageengine/` other than `internal/imageengine` itself).
- [ ] **Step 2:** Run `go test ./internal/imageworker/ ./internal/imageengine/ -run 'TestServe|TestWorker|TestReadOrientation|TestHasMetadata|TestUnavailable|TestCorpusIsReproducible|TestImportGraph' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. `newImageEngine()` in the root returns `imageengine.Unavailable{}`. Add `system image-worker` to the `system-box` row of `parity/parity.tsv` beside `system db-worker`, run `make parity-doc`, and add whatever `docs/site/cli.md` entry the docsite gate requires for box-local leaves (R2 P2-4); `make parity-doc` regenerates `parity/cli.tsv` too (commit it); run `go test . -run 'TestCLIProjection' -count=1` and `go test ./internal/parity/ ./internal/docsite/ -count=1`. The root `image-worker` leaf adds no `log.Fatal` or `os.Exit` (the ratchet's `fatal` count covers the root package); the worker's forced exit lives in `internal/imageworker`.
- [ ] **Step 4:** Run the same command, `go build ./...` and the cross-compiles. Expected: PASS, clean.
- [ ] **Step 5:** Commit, then Astra review.

### Task 3: The engine (candidate 1; see the end of this task for 2 and 3)

**Files:**
- Create: `internal/imageengine/wasm/engine.go`, `decode.go`, `resize.go`, `encode.go`, `engine_test.go`
- Modify: `go.mod`, `go.sum`, `image_engine.go` (root: `newImageEngine()` returns `wasm.New()`)

**Interfaces:**
- Consumes: `imageengine.Engine`, `Result`, `ReadOrientation`, `TargetSize` (Task 2); the spike report's version string, qualities and AVIF verdict. Imports `internal/imageengine`, never `internal/imageworker`.
- Produces: `func New() *Engine`; `Info()` returns `{"status":"info","engine":"<the report's string>","avif":<the report's verdict>,"inputs":["jpeg","png","webp", ...the report's extras]}`; `Transform` decoding JPEG (`gen2brain/jpegli`, or `image/jpeg` where the report found it equal), PNG (`image/png`) and WebP (`gen2brain/webp`), resizing with `golang.org/x/image/draw.CatmullRom`, encoding AVIF, WebP, JPEG and PNG.

- [ ] **Step 1: Write the failing tests.** `TestInfoMatchesTheReport`; `TestLargeToWebP800` and `TestAvatarToWebP80` (dimensions, `image/webp`, decodes); `TestExplicitFormats` (each `f`); `TestLegacyChoosesJPEGOrPNG` (opaque source: JPEG; RGBA source: PNG); `TestAVIFWhenTheReportSaysSo`; `TestOutputIsDeterministic` (same input, same bytes, so the edge's strong `ETag` is stable).
- [ ] **Step 2:** Run `go test ./internal/imageengine/... -run 'TestInfo|TestLarge|TestAvatar|TestExplicitFormats|TestLegacy|TestAVIF|TestOutputIsDeterministic' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Use wazero's compiler or interpreter as the report decided.
- [ ] **Step 4:** Run the same command and the cross-compiles. Expected: PASS, clean.
- [ ] **Step 5:** Commit.

**If the spike picked candidate 2 (vips) or 3 (Rust)**, the controller replaces this task before building it, in the same review budget: the engine becomes an executable fetched at install time (its pinned URL and sha256 in `internal/host`, installed under `/opt/carlos/image/`), the root's `newImageEngine()` returns an `imageengine.Engine` that execs it per job inside the unit with the source and output in the unit's private `/tmp` (so the unit gains `PrivateTmp=yes` as its one writable path), the census needs the fetched file fingerprinted (ask Paul before building, Census impact above), and Tasks 4 and 5 run unchanged against `Serve`.

### Task 4: What a transform does (spec §7) [RISKY (helper output: metadata, bombs)]

**Files:**
- Modify: `internal/imageengine/wasm/*.go`
- Test: `internal/imageengine/wasm/rules_test.go`

**Interfaces:**
- Consumes: Task 3's `Engine`; `imageengine.HasMetadata`, `ReadOrientation`, `TargetSize` (Task 2).

Rules, in order: read dimensions and the animation flag from the header only, before any pixel decode: over 40 megapixels or over 16384 pixels a side is `too-large`; an animated WebP is `passthrough`. Decode; apply the EXIF orientation; convert to sRGB (a Display P3 or other matrix ICC profile converted, CMYK and YCCK converted, an unknown profile treated as sRGB) and drop the profile; compute the target with `TargetSize` on the upright source: clamp `w` and `h` to the source, keep the aspect ratio; `fit=inside` fits within the box (or the one dimension given); `fit=cover` scales to fill `w` × `h` and crops from the centre; and in every case the scale is also capped so neither output side exceeds 4096, including the side a one-dimension request infers (P2-10: a 1000×10000 source asked for `w=800` gives 410×4096); resize; encode with no metadata at the report's qualities (or `q`); `legacy` is PNG when any pixel is not fully opaque, else JPEG; explicit `f=jpeg` from a source with transparency is flattened onto white.

- [ ] **Step 1: Write the failing tests** over the corpus. `TestEveryResizedOutputIsMetadataFree` (every `resized` corpus result: `HasMetadata` false; the GPS file's output contains none of its GPS bytes); `TestEveryOrientation` (orientations 1 to 8: the test pattern's marked corner is top-left in every output); `TestOrientationAppliesBeforeCover` (Review Focus 5); `TestNeverUpscales` (a 16×16 source asked for `w=80`: 16×16); `TestOutputSidesNeverExceed4096` (the tall and wide corpus PNGs with `w=800`, `h=800`, and after orientation 6: no side over 4096); `TestTargetSizeTable` in `internal/imageengine`; `TestFitInsideAndCoverTable` (landscape and portrait sources, both fits, one and two dimensions); `TestCMYKJpegKeepsItsColours` (Review Focus 1: mean ΔE under 2 against the pattern's known sRGB values); `TestDisplayP3ConvertsToSRGB` (Review Focus 2); `TestPaletteTransparencyStaysPNG` (Review Focus 4); `TestSixteenBitPNG`; `TestJpegFromTransparentIsFlattenedOnWhite`; `TestAnimatedWebPIsPassthrough`; `TestAnimatedGIFNeverReachesTheEngine` (a note test: the edge passes GIF through by magic, plan 1 Task 10; the engine answers `invalid` if it is ever sent one); `TestPixelCapsReadFromTheHeader` (the 65535×65535 JPEG and the 20000×20000 PNG answer `too-large` with peak heap under 64 MiB, measured with `runtime.ReadMemStats`).
- [ ] **Step 2:** Run `go test ./internal/imageengine/... -run 'TestEveryResized|TestEveryOrientation|TestOrientationApplies|TestNeverUpscales|TestOutputSidesNeverExceed|TestTargetSize|TestFitInside|TestCMYK|TestDisplayP3|TestPalette|TestSixteenBit|TestJpegFromTransparent|TestAnimated|TestPixelCaps' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit, then Astra review.

### Task 5: The corpus through the worker, as a separate process

**Files:**
- Create: `image_worker_corpus_linux_test.go` (root package, so it can use `buildCarlos` from `auth_e2e_test.go`)

- [ ] **Step 1: Write the tests.** `TestCorpusThroughTheWorkerProcess`: for each row of `internal/imageworker/testdata/corpus/MANIFEST.tsv`, start `carlos system image-worker` (the `buildCarlos` binary, built once) with stdin and stdout pipes, send the plan-1 request (`w=80`, class `legacy`), and assert the reply status equals the manifest's, within 10 s, with the process exited afterwards. The truncated JPEGs (Review Focus 3) must be `invalid`. `TestWorkerExitsAfterOneJob`. `TestWorkerProcessExitsWhenTheEdgeGoes` (P1-8, a separate process: a job on the bomb-sized but valid 40-megapixel source, the pipe closed after the request; the process is gone within `WorkerExitGrace` plus 1 s). `TestWorkerReadsNothingButStdin` (the process's open files during a job, from `/proc/<pid>/fd`: stdin, stdout, stderr, and nothing under `/data`, `/etc/carlos` or `/run/carlos`).
- [ ] **Step 2:** Run `go test . -run 'TestCorpusThroughTheWorkerProcess|TestWorkerExitsAfterOneJob|TestWorkerProcessExitsWhenTheEdgeGoes|TestWorkerReadsNothingButStdin' -count=1`. Expected: PASS, or a failure that becomes a fix in Task 4 with its own test. Add test weights.
- [ ] **Step 3:** Commit.

### Task 6: The helper's units and arming [RISKY (root, helper wire)]

**Main since 2026-11-10 (checked 2026-12-13):** `systemUnitFiles`, `ensureSystemArmed` and the units embed glob hold. The mailer and pusher units (`carlos-mailer.socket`, `carlos-mailer-arm.path`) are a newer socket, service and arm-path pattern; follow `dbReadSocketUnit`'s arming unless the mailer pattern is simpler, and say which in the commit. Any unit count goes through `internal/systemd` (`TestSystemctlCallsAreBounded`).

**Files:**
- Create: `internal/host/units/carlos-image.socket`, `internal/host/units/carlos-image@.service`, `internal/host/imageunits.go`, `internal/host/imageunits_test.go`
- Modify: `internal/host/systemunits.go` (`ensureSystemArmed` and `systemUnitFiles` gain the two units; arming follows `dbReadSocketUnit`'s condition with `imageSocketWanted`), `internal/host/claimunit.go` (render `MaxConnections` per box, beside the demo slice render)

**Interfaces:**
- Consumes: plan 1's `imageResizeArmed`, `imageHelperSocket` (`/run/carlos/image/helper.sock`) and `imagewire.SlotsFrom`.
- Produces:
  - `carlos-image.socket`: `ListenStream=/run/carlos/image/helper.sock`, `SocketUser=carlos`, `SocketGroup=carlos`, `SocketMode=0600`, `Accept=yes`, `MaxConnections=` rendered to the box's slot count (`CARLOS_IMAGE_SLOTS` from host.env, else half the vCPUs, at least 1). Under `/run/carlos`, like `carlos-dbread.socket`. (2026-12-13: not every tenant unit hides `/run/carlos`; `carlos-app@.service` hides only `/opt/carlos`. What keeps tenants off the socket is that they run as `DynamicUser` and the socket is `0600` owned by `carlos`; `TestImageUnitsCarryTheSpecLimits` asserts both lines.)
  - `carlos-image@.service`: `ExecStart=/opt/carlos/carlos system image-worker`, `StandardInput=socket`, `StandardOutput=socket`, `StandardError=journal`, `DynamicUser=yes`, `PrivateNetwork=yes`, `RestrictAddressFamilies=AF_UNIX`, `TemporaryFileSystem=/data:ro /var/lib:ro /opt/carlos:ro /run/carlos:ro`, `BindReadOnlyPaths=/opt/carlos/carlos`, `InaccessiblePaths=` with `carlos-dbread@.service`'s full current list (`/etc/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/run/carlos-pusher -/etc/carlos-pusher -/etc/carlos-inference -/var/lib/carlos-inference -/run/carlos-inference`; `TestOwnUIDPathsHiddenFromEveryTenantTemplate` fails a unit that hides one without the rest), `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `ProtectProc=invisible`, `ProcSubset=pid`, the `Protect*`, `Restrict*`, `LockPersonality`, `NoNewPrivileges`, empty `CapabilityBoundingSet=`, `SystemCallFilter=@system-service`, `SystemCallArchitectures=native` lines of `carlos-dbread@.service`; `MemoryDenyWriteExecute=` as the spike report decided; `MemoryMax=512M`, `CPUQuota=100%`, `TasksMax=8`, `Nice=10`, `RuntimeMaxSec=10`. No `ReadWritePaths`, no `PrivateTmp` writes needed for candidate 1.
  - `func imageSocketWanted(hostEnv string) (bool, string)`: true when host.env sets `CARLOS_IMAGE_RESIZE=1` and `CARLOS_ASSET_CACHE=1` (parsed as `dbReadsSocketWanted` parses), so the socket listens only on an armed box.

- [ ] **Step 1: Write the failing tests.** `TestImageUnitsCarryTheSpecLimits` (parses the embedded unit files: every line listed above present, `MemoryMax=512M`, `CPUQuota=100%`, `Nice=10`, `RuntimeMaxSec=10`, `DynamicUser=yes`, `PrivateNetwork=yes`, no `ReadWritePaths`); `TestImageSocketMaxConnectionsIsTheSlotCount` (host.env with `CARLOS_IMAGE_SLOTS=3`: 3; unset on 2 vCPU: 1; on 8 vCPU: 4); `TestImageSocketWantedTable`; `TestEnsureSystemUnitsArmsTheImageSocketOnlyWhenWanted` (the `ensureSystemUnits` fixtures with a fake systemctl); `TestUnarmedBoxHasNoImageListener`.
- [ ] **Step 2:** Run `go test ./internal/host/ -run 'TestImageUnits|TestImageSocket|TestEnsureSystemUnitsArmsTheImageSocket|TestUnarmedBoxHasNoImageListener' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same command. Expected: PASS. On the root runner (a throwaway arm64 box in dev, the established place for root unit tests), install the two units with a test socket path and check, with plan 1's admission draining rule (an unproven exit admits nothing until zero `carlos-image@` units): a job over 10 s is ended by systemd and the edge sees `invalid`; a job allocating past 512 MiB is ended and the edge sees `invalid`; with `MaxConnections` reached, a further connection is closed at once and plan 1's edge answers 503 busy; a visitor cancelling mid-transform frees the slot only after the unit is gone (`systemctl list-units 'carlos-image@*'` empty when the edge's admission reports the slot free). Record the four results in the task's commit message.
- [ ] **Step 5:** Commit, then Astra review (root units, census).

### Task 7: Two-edge acceptance with the real worker

**Files:**
- Create: `internal/edge/image_engine_e2e_test.go` (it imports `internal/imageworker` and `internal/imageengine/wasm` in test code only; neither imports `internal/edge`)

- [ ] **Step 1: Write the tests** on plan 1's `newBackhaulScene` setup, replacing the stub helper with a test socket server that runs `imageworker.Serve` with `wasm.New()` per connection (the test passes the engine in; `Exit` is a hook that records instead of exiting), one connection per job, behind plan 1's admission.
  - `TestEngineE2EGPSNeverReachesAVisitor`: the GPS corpus file as the source: every `resized` response through home and far edge is metadata-free; with every slot held, the response is 503 `busy` with no image bytes, never the source.
  - `TestEngineE2EOrientationAndFormats` (P1-9): an orientation-6 source, upright in every output. Chrome, Safari and curl `Accept` all give the engine's best acceptable format: AVIF when the report enabled it, else WebP. `image/avif;q=0,image/webp` gives WebP; `image/avif;q=0,image/webp;q=0,image/jpeg` gives JPEG.
  - `TestEngineE2EPassthroughs`: an animated GIF (edge passthrough by magic, no job) and an animated WebP (helper passthrough, one job), each served as the source bytes with `Carlos-Image: passthrough`.
  - `TestEngineE2EBombsAreRefusedNotStored`: the corpus bombs answer 422 `too-large` and store no variant.
- [ ] **Step 2:** Run `go test ./internal/edge/ -run 'TestEngineE2E' -count=1` with the sandbox off. Expected: PASS. Add test weights.
- [ ] **Step 3:** Commit.

### Task 8: The "Resizing images" docs page

**Files:**
- Create: `docs/site/images.md`, `internal/docsite/images_recipe_test.go`
- Modify: `docs/site/nav.json`, `docs/site/cli.md` (IMG-40), `docs/site/anchors.json` if the docsite gates ask for it

**Interfaces:**
- Consumes: plan 1's `internal/imageurl/testdata/sign-vectors.json`.

The page, in order: what it is (IMG-29); the URL (IMG-30); options (IMG-31); declared sizes (IMG-32); an avatar `<img>` and a `srcset` example on `shop.example.com` (IMG-33); signing, with a Go recipe and a JavaScript recipe, each one self-contained function `signImageURL(keyValue, options, sourcePath, rawQuery)` using only the standard library (Go `crypto/hmac`, `crypto/sha256`, `encoding/base64`; JavaScript `node:crypto` `createHmac`) (IMG-34); rotation and deletion (IMG-35); sources and `Cache-Control` (IMG-36); formats and metadata (IMG-37); limits (IMG-38); `Carlos-Image` values and statuses (IMG-39).

- [ ] **Step 1: Write the failing tests.** `TestImagesGoRecipeMatchesVectors`: extracts the page's `go` fence, writes it with a small `main` that reads the vectors file into a temp module, `go run`s it, and compares every `s`. `TestImagesJSRecipeMatchesVectors`: extracts the `js` fence and runs it with `node` against the same vectors; skips when `node` is not installed, as `internal/edge/pending_script_test.go` does. The existing docsite gates (`TestNavCoversEveryPage` or its current name, links, fences) cover the page and the nav entry.
- [ ] **Step 2:** Run `go test ./internal/docsite/ -count=1`. Expected: FAIL.
- [ ] **Step 3:** Write the page from the approved rows, verbatim. Add IMG-29 to IMG-40 to `imageResizeCopyBuilt`.
- [ ] **Step 4:** Run `go test ./internal/docsite/ -count=1` and `go test . -run 'TestImageResizeCopy' -count=1`. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 9: Census, merge and CI

- [ ] **Step 1:** `git fetch origin && git merge origin/main`.
- [ ] **Step 2:** `make census-card`; reconcile with "Census impact".
- [ ] **Step 3:** Write the CLAIMS file; `make census-propose NAME=edge-image-resize-2 CLAIMS=docs/superpowers/notes/census-claims-edge-image-resize-2.tsv`.
- [ ] **Step 4:** Run `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary|TestPlan9B8RecordWriteCensus' -count=1`, the cross-compiles, `go vet ./...`, `gofmt -l .`. Expected: PASS, clean.
- [ ] **Step 5:** Push; Astra reviews the census card and the branch, Fable the branch, at most three rounds; verdicts on #280.
- [ ] **Step 6:** Merge main again, green CI on the tip, merge per plan 1's Global Constraints; read `main`'s run.

---

## Rollout (controller tasks; each needs Paul's go)

Infrastructure and production changes need Paul's explicit go for each step below, asked with the box, the change, the traffic effect and the check. The standing order is dev first.

### R1: Release

- [ ] Ask Paul. Cut a release containing plans 1 and 2, everything dormant, by the platform release recipe. Push its tag to the GitHub mirror for the flagship's module refs.

### R2: Dev roll

- [ ] Ask Paul. Roll dev boxes, then the dev console, by the standing roll recipe. Check: `carlos system status` shows the release on every dev box; `carlos assets status <a dev app>` prints the `SIZES` and `KEYS` columns; no dev box has `carlos-image.socket` listening (none is armed).
- [ ] No image key is minted (`carlos images key`, `rotate-key`) until every console of the deployment, and every `carlos` that writes its bucket directly, runs the release. An older one drops `image_keys` from each record it updates, and that app's signed URLs get 403 until a ship or `carlos images key` puts them back (plan 1, branch review, Astra P1-1). After a console rollback, run `carlos images key` for each app with keys once the release is back.

### R3: Arm the dev test app's home

- [ ] Ask Paul, naming the box. On a dev test app's home box (one with `CARLOS_ASSET_CACHE=1`), set `CARLOS_IMAGE_RESIZE=1` in `host.env` and apply it through the path that applies host.env changes, accepting that box's known brief edge restart. Check: `carlos-image.socket` is listening with `MaxConnections` equal to the box's slots; a declared-size request on the box answers `Carlos-Image: resized`; the agent log has no image arming failure. No far box needs arming (spec R3): R4 runs through an unarmed far box on the new release.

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
- [ ] Watch the home box's CPU and asset-cache disk for an hour; record both. Report the results to Paul.

### R5: The rest of dev

- [ ] On Paul's go, arm the remaining dev boxes one at a time, checking its socket listens and one of its local routes resizes.

### R6: Flagship

- [ ] Ask Paul. Roll flagship boxes, then the flagship console (the flagship consumes the release tag: bump its module refs and read the plan first). The rule about image keys in R2 holds here too.
- [ ] Arm the flagship console box first (it homes most apps); check as in R3.
- [ ] Then one small box, watching its CPU and disk for a day.
- [ ] Then the rest, one at a time, on Paul's go for the batch.
- [ ] Tell Paul it is live, so the first consumer (the social app's avatars) can declare sizes and switch its `<img>` tags.

## Review log

Round 1 of at most 3: Astra, against `3791cfaf` (`docs/superpowers/plans/CODEX-FINDINGS-IMAGE-RESIZE-PLANS.md`), reviewing both plans together, NOT READY with 9 P1s and 3 P2s. Every citation was checked against the code and held; none was declined. Plan 1's review log holds the rest.

| finding | fault family (invariant) | disposition |
|---|---|---|
| P1-7 worker and engine import cycle | every task builds; the graph is acyclic | Accepted. A leaf `internal/imageengine` holds `Engine`, `Result`, `Unavailable`, `ReadOrientation`, `HasMetadata`, `TargetSize` (exported); the worker takes the engine as an argument and the root command injects it (`image_engine.go`), so `internal/imageworker` never imports an implementation. Task 2 builds with `Unavailable` before any engine exists. Architecture; Tasks 2, 3, 4, 7; `TestImportGraph`. |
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

