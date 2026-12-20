Astra review — Tasks 3 and 4, round 2 of 3
Tip: `3b96ffd594031b24e5681d841037947335923493`

Read-only source review. No builds, tests, edits or subagents. Library evidence was inspected under `/tmp/imgovl/crates/`. Failure scenarios below are source-derived, not executed reproductions.

Round-one dispositions:

- **P1-1: Resolved.** Embedded WebP dimensions are checked before pixel decoding (`decode.rs:172–179`).
- **P1-2: Resolved.** PNG profile expansion is bounded to the reduced decoder allowance; the helper no longer clones the raw profile (`decode.rs:134–147`).
- **P1-3: Resolved.** libjpeg-turbo reports premature scan termination, and its warning return becomes a refusal (`decode.rs:87`; `turbojpeg-mp.c:280–285`).
- **P2-4: Partly.** Ink conversion now precedes resampling; applicable RGB profiles still follow it. Carried forward as R2-2.
- **P2-5: Resolved.** PNG gAMA and cHRM now produce conversion profiles (`colour.rs:31–56`). The new cICP path has a separate defect below.
- **P2-6: Resolved.** PNG parsing finishes before orientation is extracted (`decode.rs:151–152`).
- **P2-7: Resolved.** The process-kill timer now covers the exchange from startup (`contract_test.go:59–65`).
- **P2-8: Resolved.** AVIF boxes are inspected structurally, with positive detection cases (`rules_test.go:127–181`).

1. **P1 — Lossless WebP Huffman tables can exceed the memory budget**

   **Place:** `image-helper/src/decode.rs:175–179`.

   **Evidence:** In `image-webp-0.2.5/src/lossless/decoder/mod.rs:286–304`, an entropy-image value of 65535 selects 65,536 Huffman groups. Lines 307–323 build and retain all five trees of every group, including unused groups. In `src/lossless/decoder/huffman.rs:87–91`, a maximum code length of ten allocates a 1,024-entry `u16` primary table. These allocations do not consult `set_memory_limit`; `src/decoder.rs:551–555` explicitly acknowledges allocations outside that limit.

   **Failure scenario:** A tiny VP8L image can select group 65535 and supply compact descriptions of five valid trees per group. A complete tree with code lengths `1,2,3,4,5,6,7,8,9,10,10` suffices; repeated descriptions fit below the 32 MiB source cap. Primary tables alone require `65536 × 5 × 1024 × 2 = 640 MiB`, before group storage, source bytes or pixels. The image passes both dimension checks. In the intended unit, this becomes an OOM-killed job instead of a bounded refusal. Compressed ALPH uses the same lossless decoder (`src/extended.rs:284–288`).

   **Fix:** Enforce a cumulative allocation budget inside the lossless decoder, covering Huffman groups, tables and other auxiliary buffers before allocation. Alternatively, refuse the affected encoding features before entering that decoder. Add a small-dimension, many-group corpus case and assert bounded memory and a clean refusal.

   **Fault family:** The per-job memory budget must include compressed auxiliary structures, not only pixel dimensions and metadata chunks.

2. **P2 — RGB colour conversion still occurs after resampling**

   **Place:** `image-helper/src/transform.rs:34–38`.

   **Evidence:** `resize()` runs before `to_srgb()`. PNG gamma creates a non-sRGB transfer curve in `colour.rs:35–39`, but that curve is applied only to the resized samples. The plan’s round-one disposition says this order makes no visible difference for RGB; that assertion is false for nonlinear conversion. The gamma test uses a solid patch (`rules_test.go:344–350`), so it cannot detect the ordering error.

   **Failure scenario:** Two visually equivalent black-and-white sources, one linear RGB and one sRGB, downsample differently. Equal mixing produces approximately 128 in either source encoding. Converting the linear result afterward produces approximately 188, while the sRGB result remains approximately 128. The resized appearance therefore depends on the source’s encoding.

   **Fix:** Convert supported profiles into a common working colour space before resampling, using bounded buffers. Add equivalent linear/sRGB patterned fixtures whose downscaled outputs must agree.

   **Fault family:** Colour conversion and resampling must preserve the source’s appearance. This carries forward the unresolved profile-order portion of R1-P2-4.

3. **P2 — Valid grayscale ICC profiles are silently discarded**

   **Place:** `image-helper/src/decode.rs:153–158`; `image-helper/src/colour.rs:63–70`.

   **Evidence:** PNG grayscale samples are expanded to RGB/RGBA while retaining their grayscale profile. `to_srgb()` subsequently requests an RGB/RGBA source layout. The pinned `moxcms` explicitly rejects those layouts for grayscale profiles in `m92/moxcms-0.9.2/src/transform.rs:935–943`. The helper catches that error and returns the unchanged samples. Grayscale JPEGs have the same problem because decoding requests RGB (`decode.rs:85–87`).

   **Failure scenario:** A grayscale PNG carrying a valid linear-gray ICC profile and sample 128 is emitted as sRGB gray 128 rather than approximately 188. Its profile is removed, and the visibly darker result is answered `resized`.

   **Fix:** Preserve grayscale layout through profile conversion, or extract grayscale samples into bounded conversion buffers and use `Layout::Gray`/`GrayAlpha`. Add grayscale ICC fixtures with and without alpha.

   **Fault family:** Removing colour metadata requires converting the samples it describes; a supported profile must not be discarded because the helper supplied the wrong layout.

4. **P2 — Unsupported cICP values suppress usable PNG colour information**

   **Place:** `image-helper/src/colour.rs:16–26`.

   **Evidence:** Successful `try_into()` is treated as proof that cICP is usable. In the pinned `moxcms`, reserved and unspecified values also convert successfully (`src/cicp.rs:85–106,377–400`). `new_from_cicp()` ignores failure to construct colourimetry (`src/defaults.rs:249–252`; `src/profile.rs:1316–1324`). The helper nevertheless returns that incomplete profile immediately, bypassing iCCP, sRGB, gAMA and cHRM. A later transform failure returns unchanged pixels (`colour.rs:66–70`).

   **Failure scenario:** A PNG with a valid Display P3 ICC profile and an unsupported cICP primaries value loses the usable ICC conversion. Its P3 samples are emitted as untagged sRGB, visibly changing colour.

   **Fix:** Establish that the complete cICP description is supported before giving it precedence. Otherwise continue to the remaining colour declarations, or explicitly refuse the unsupported encoding. Add an unsupported-cICP fixture containing a valid fallback ICC profile.

   **Fault family:** Colour-declaration precedence must select a usable interpretation before metadata is removed.

Build assessment: the container digest and Cargo lock pin the base image and crate sources, including bundled libjpeg-turbo. APK packages, `cargo-audit` and its advisory database remain unpinned (`build.sh:26–29`). This limits reproducibility but does not invalidate verification of a published artifact’s digest.

Stopping-rule consequence: resource accounting and colour-before-resampling now have findings in two consecutive rounds. Under AGENTS.md rule 2, stop another patch cycle pending Paul’s choice: refuse the problematic cases, cut the relevant feature, or enforce each invariant centrally with a guard test. I recommend a cumulative decoder budget and one colour-normalization stage.

**NOT READY**