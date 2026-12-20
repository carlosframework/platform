Astra review — Tasks 3 and 4, round 1 of 3
Tip: `5e84e190db5a962d116c46e2b819b4c05bc0b75b`

Read-only source review. No builds, tests, edits or subagents. Library evidence below was inspected under `/tmp/imgovl/crates/`.

1. **P1 — WebP’s embedded dimensions bypass the pre-decode limit**

   **Place:** `image-helper/src/decode.rs:123–133`.

   **Evidence:** For extended WebP, `image-webp-0.2.5/src/decoder.rs:428–431` takes dimensions from VP8X. Its `read_image` fully decodes VP8 before comparing the embedded dimensions with that canvas (`:698–701`). The VP8 decoder allocates its planes from its own dimensions (`src/lossy/mod.rs:533–549`). Those allocations do not consult the configured memory limit.

   **Failure scenario:** A small VP8X canvas wrapping a 16383×16383 VP8 frame passes `judge()`, then allocates and processes approximately 268 megapixels before reporting inconsistent dimensions. The pixel planes alone occupy 384 MiB.

   **Fix:** Validate the embedded frame dimensions and their consistency with the canvas before invoking pixel decoding. Add a mismatched-canvas corpus case that proves rejection precedes allocation.

   **Fault family:** Untrusted dimensions must be bounded before pixel allocation or decoding.

2. **P1 — Compressed PNG profiles exceed the process memory budget**

   **Place:** `image-helper/src/decode.rs:96–117`.

   **Evidence:** The PNG reader permits 256 MiB of internal allocations. Its iCCP reader decompresses a profile against that allowance and retains it (`png-0.18.1/src/decoder/stream.rs:1726–1729`). Caller-owned pixel buffers are explicitly excluded from that allowance (`src/decoder/mod.rs:153–157`). The helper then clones the entire profile at `decode.rs:117` while the reader and pixels remain alive.

   **Failure scenario:** A solid 6000×6000 RGB PNG with a highly compressible 240 MiB iCCP payload fits the source and dimension limits. At the clone, two profile copies plus 108 million pixel bytes require approximately 583 MiB, before other allocations. The later colour-profile rejection cannot prevent this allocation.

   **Fix:** Bound decompressed profiles separately, before expansion, and avoid copying them while the decoder retains another copy. Budget metadata and pixels together. Add a compressed-profile bomb to the memory checks.

   **Fault family:** The per-job memory budget must include metadata expansion and simultaneous copies.

3. **P1 — Strict JPEG mode still accepts incomplete scans**

   **Place:** `image-helper/src/decode.rs:74–90`.

   **Evidence:** In `zune-jpeg-0.5.15/src/mcu.rs:643–648`, a second SOS produces `AnotherSos`. When the first scan already listed all components, `:265–267` returns success immediately, without consulting strict mode or checking that all rows were decoded. The output was allocated at full size and zero-filled (`src/decoder.rs:215–220`), so the helper’s length check passes.

   **Failure scenario:** A baseline JPEG whose first scan contains all components but ends after an early MCU row with another syntactically valid SOS returns an incomplete picture as `resized`. The untouched remainder can be cached as part of the image.

   **Fix:** Use a decoder or patched strict path that rejects premature scan termination and verifies complete pixel coverage. Add premature-SOS and premature-EOI cases alongside the existing physical-EOF truncation fixture.

   **Fault family:** A successful decode must establish image completeness before the result becomes cacheable.

4. **P2 — Resizing ink values before colour conversion changes visible colours**

   **Place:** `image-helper/src/transform.rs:34–42`.

   **Evidence:** Resizing happens before `inks_to_srgb`, whose unprofiled conversion multiplies each inverted colour component by inverted black (`:106–107`). These operations do not commute. The CMYK tests request the source’s original width and sample solid patch interiors (`internal/imagehelper/rules_test.go:243–247`).

   **Failure scenario:** Adjacent CMYK pixels stored as `(0,0,0,255)` and `(255,255,255,0)` both display black under the helper’s conversion. Averaging their ink values first produces approximately `(64,64,64)` in RGB: a visibly grey result from black source pixels.

   **Fix:** Convert inks and applicable profiles before resampling, using bounded buffers. Test downscaling across different ink mixtures that represent the same visible colour.

   **Fault family:** Colour conversion and resampling must preserve the source’s appearance.

5. **P2 — PNG gamma and chromaticities are discarded without conversion**

   **Place:** `image-helper/src/decode.rs:97–118`; `image-helper/src/transform.rs:40–43`.

   **Evidence:** The helper preserves only ICC and EXIF information. PNG exposes `source_gamma` and `source_chromaticities` (`png-0.18.1/src/common.rs:665–681`), while the selected `EXPAND` and `STRIP_16` transformations only expand channels and reduce depth (`:895–903`). No subsequent code handles those colour declarations.

   **Failure scenario:** An RGB PNG declaring linear samples through gAMA, without ICC, has its samples emitted unchanged as sRGB. A linear mid-grey sample around 128 should become approximately 188 in sRGB; instead the copy becomes visibly darker.

   **Fix:** Honour PNG colour declarations with the appropriate precedence and conversion before dropping them, or explicitly refuse unsupported colour encodings. Add a non-sRGB PNG colour fixture.

   **Fault family:** Removing colour metadata requires converting the samples it describes.

6. **P2 — PNG orientation after IDAT is never read**

   **Place:** `image-helper/src/decode.rs:102–118`.

   **Evidence:** `next_frame` finishes the image-data sequence, not the remaining chunks (`png-0.18.1/src/decoder/mod.rs:484–506`). The helper reads `info()` immediately afterward and never calls `finish()`, which consumes through IEND (`:588–601`). The library supports parsing eXIf there (`src/decoder/stream.rs:1673–1681`).

   **Failure scenario:** A PNG carrying orientation 6 in an eXIf chunk after IDAT is resized and cropped using the stored orientation, then emitted without the metadata needed to display it upright.

   **Fix:** Finish bounded chunk parsing before extracting orientation. Add equivalent before-IDAT and after-IDAT orientation fixtures and require identical upright output.

   **Fault family:** Orientation must be collected and applied before metadata is discarded.

7. **P2 — Contract-test deadlines do not cover the exchange**

   **Place:** `internal/imagehelper/contract_test.go:78–95`; `internal/imagehelper/memory_linux_test.go:29–39`.

   **Evidence:** Request writes, reply reads and reads through EOF all happen before `w.ends(...JobTimeout)`. The process starts without a deadline (`contract_test.go:44`). Cleanup cannot interrupt a test already blocked in those operations.

   **Failure scenario:** A helper that hangs before its reply blocks until the package-wide test timeout. A helper that takes longer than ten seconds and then exits can pass, because the ten-second wait starts afterward.

   **Fix:** Apply a deadline from process start across the whole exchange, kill and reap on expiry, and bound pipe I/O. Verify that deliberately stalled helpers fail promptly.

   **Fault family:** Timeout tests must bound the operation whose duration they claim to verify.

8. **P2 — The metadata test does not structurally inspect AVIF**

   **Place:** `internal/imagehelper/rules_test.go:90–118`.

   **Evidence:** `metadata()` parses JPEG, PNG and WebP structures but has no AVIF branch. AVIF receives only five substring searches.

   **Failure scenario:** Copying the Display P3 profile into an AVIF `colr` property of type `prof` can pass this test: neither that structure nor the profile requires any searched substring. The test therefore misses retention of source colour metadata.

   **Fix:** Inspect AVIF’s BMFF metadata structures, rejecting source profiles and metadata items while allowing required generated colour signalling. Include a contaminated AVIF fixture that proves the checker detects them.

   **Fault family:** Metadata-removal verification must detect retention structurally, independently of fixture wording.

Build assessment: the container digest and Cargo lock pin the base and Rust dependencies. APK packages and the advisory database remain unpinned. That limits build reproducibility; it does not defeat verification of the final published artifact’s digest.

**NOT READY**