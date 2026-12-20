Astra review — Tasks 3 and 4, round 3 of 3
Tip: `dd5c7206a06aabf6f09ba9419734bc7715d9066e`

Read-only source review. No builds, tests, edits or subagents. Failure scenarios below are source-derived, not executed reproductions. Library evidence was inspected under `/tmp/imgovl/crates/`. Reported memory peaks were not independently reproduced; the supplied library tree contained no `rlimit` source. Concurrent working-tree changes are outside this review.

Prior findings:

- **R2 P1-1: Resolved under the chosen hard-cap policy.** `main.rs:37–39` sets the limit before reading requests; the Huffman allocations are ordinary heap allocations.
- **R2 P2-2: Resolved.** `transform.rs:31` converts before resizing at `:40`.
- **R2 P2-3: Resolved.** JPEG and PNG preserve grayscale layouts through conversion (`decode.rs:93,162–163`; `colour.rs:92–93`). The gAMA defect below is a separate profile-construction path.
- **R2 P2-4: Resolved.** Unsupported cICP primaries or transfer curves fall through to usable ICC information (`colour.rs:30–43`).
- **R1 P2-4: Resolved.** Both ink and RGB conversion precede resampling.

1. **P1 — JPEGs missing entire component scans can still become cacheable pictures**

   **Place:** `image-helper/src/decode.rs:78–99`.

   **Evidence:** The helper trusts successful TurboJPEG decompression without checking component coverage. In the pinned `turbojpeg-sys-1.2.0/libjpeg-turbo/src/`:

   - `jdinput.c:152–156` permits separate component scans.
   - `jdinput.c:356–368` accepts EOI without checking that every component appeared.
   - `jdapistd.c:64–92` ends input collection at that EOI.
   - `jddctmgr.c:239–250` deliberately leaves unseen components’ multiplier tables zero; `:42–45` explains that this produces neutral samples.
   - `turbojpeg-mp.c:280–286` returns success unless an error or warning occurred. Missing component coverage produces neither on this path.

   These files were read under `/tmp/imgovl/crates/dl-turbojpeg-sys/`.

   **Failure scenario:** A three-component sequential JPEG contains a complete non-interleaved luminance scan, followed by EOI before either chroma scan. Decoding succeeds with fabricated neutral chroma. The helper answers `resized`, allowing a damaged, desaturated picture to be cached. The existing early-marker fixtures interrupt a scan; they do not omit complete component scans.

   **Fix:** Require component coverage appropriate to the JPEG coding mode before accepting the decoded picture, through decoder validation or a bounded structural check. Add a complete-first-scan/missing-later-components fixture that must return `invalid`.

   **Fault family:** Successful decoding must establish image completeness before the result becomes cacheable.

2. **P2 — Grayscale PNG gamma is discarded without conversion**

   **Place:** `image-helper/src/colour.rs:49–74,90–123`.

   **Evidence:** The gAMA path constructs an RGB profile and supplies `gray_trc`, but never changes `color_space` to `Gray`. Unlike the cICP path at `:33–35`, it therefore passes an RGB profile with `Layout::Gray` or `GrayAlpha`. The pinned `moxcms-0.9.2/src/transform.rs:801–810` explicitly rejects that combination. `colour.rs:99` discards the error, and `:117–123` expands the original gray samples unchanged.

   **Failure scenario:** A grayscale PNG with gAMA=1 and sample 128 is emitted as sRGB 128 instead of approximately 188. This affects grayscale with alpha too. The new guard covers grayscale ICC and cICP, but its gAMA fixture is RGB (`internal/imagehelper/corpus/gen/main.go:91–94`).

   **Fix:** Construct the gamma-derived profile for the actual grayscale layout, including its gray transfer curve. Extend `TestOneColourStep` with grayscale and grayscale-alpha gAMA fixtures.

   **Fault family:** Removing colour declarations requires converting the samples they describe.

3. **P2 — Narrow-range PNG cICP is silently interpreted as full-range**

   **Place:** `image-helper/src/colour.rs:22–37`.

   **Evidence:** Line 27 hardcodes `full_range: true`, ignoring `is_video_full_range_image`. The pinned PNG reader accepts and preserves both range values (`png-0.18.1/src/decoder/stream.rs:1553–1565,1581–1585`); its API explicitly distinguishes full and narrow range (`src/common.rs:586–595`). The helper performs no range expansion before invoking the colour transform.

   **Failure scenario:** An otherwise supported narrow-range sRGB PNG uses samples 16 and 235 for black and white. The helper processes them as full-range values and removes their declaration, producing lifted blacks and dimmed whites while answering `resized`.

   **Fix:** Normalize narrow-range colour samples before colour conversion, preserving alpha, or explicitly refuse that encoding. Merely copying the flag into the profile is insufficient without confirming that the transform applies it. Add a narrow-range fixture with black, white and intermediate samples.

   **Fault family:** Colour-declaration interpretation must preserve the declared sample range.

4. **P2 — The largest-source memory guard accepts incomplete successful replies**

   **Place:** `internal/imagehelper/memory_linux_test.go:22–29,60–77`.

   **Evidence:** `peakMiB` reads a reply header, then discards the remaining stream with `io.Copy`. It never compares the received byte count with `rep.Len` or checks the process exit code. The caller treats `StatusResized` plus an acceptable peak as success.

   **Failure scenario:** A helper writes a `resized` header, writes only part of its image, then aborts below the memory limit. This test passes even though the edge rejects the result. It therefore does not prove that the largest sources successfully resize under the cap.

   **Fix:** For `resized`, require exactly the declared body, no trailing bytes, and exit zero. Preserve the separate allowance for hostile jobs that end without a reply.

   **Fault family:** Resource guard tests must establish successful completion, not merely a success header.

Build assessment: the container digest and Cargo lock pin the base image and crate sources. APK packages, `cargo-audit` and its advisory database remain unpinned (`image-helper/build.sh:20–31`). This limits reproducibility but does not invalidate verification of the published artifact’s digest.

Round 3 exhausts this review’s budget. A fourth round requires Paul’s authorization.

**NOT READY**