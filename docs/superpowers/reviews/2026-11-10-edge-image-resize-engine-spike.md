# Edge image resize: the engine spike

Plan 2 Task 0. **Status: local results only.** The pick waits for the run on `carlos-dev-ie`, which needs Paul's go.

## Local run, 2026-12-14

An arm64 Linux container (Debian 13) on an Apple laptop, held to 1 CPU and 512 MiB. These cores are several times faster than a `t4g`'s, so the figures rank the candidates and say nothing about the one-second bar. Wall time includes the process start.

**Inputs.** `large.jpg` is the centre 4000×3000 of NASA photo JB5_0814 ("Artemis II Crew Recovery", NASA / James Blair, images.nasa.gov, not copyrighted), re-encoded as a quality-90 baseline JPEG with no metadata, 1.7 MB. `avatar.jpg` is the centre 1000×1000 of the same photo. The corpus is `internal/imagehelper/testdata/corpus`.

| candidate | large WebP p50 | large AVIF p50 | avatar WebP p50 | peak memory, large WebP / AVIF | size |
|---|---|---|---|---|---|
| 1, Go, codecs translated to Go (`wasm2go`), WebP method 4 | 343 ms | 274 ms | 14 ms | 64 / 104 MiB | in `carlos`: +2.7 MB for WebP, +17.4 MB for AVIF |
| 1, the same, WebP method 2 | 236 ms | | 13 ms | 64 MiB | |
| 1, Go, AVIF through wazero's compiler | | 1,168 ms | | | |
| 2, vips 8.16.1 from a folder | 134 ms | none | 26 ms | not measured | 157 MB in 133 Debian packages |
| 3, Rust, WebP method 4, AVIF speed 10 | 106 ms | 153 ms | 7 ms | 45 / 45 MiB | one 2.8 MB file with both |

- **Candidate 1 is not what the plan expected.** `gen2brain/webp` v0.6.4 is WebAssembly translated to plain Go, and `gen2brain/avif` v0.6.0 is with the `wasm2go` tag. Nothing compiles at run time, so the unit needs no `MemoryDenyWriteExecute` exception. Both need the `nodynamic` tag, or they look for a system library first. It reads JPEG and PNG with the standard library and halves a large JPEG's planes before the Catmull-Rom pass, which took the large case from 473 to 343 ms.
- **The `carlos` binary has no room.** main's CI measured linux/arm64 at 69,796,002 bytes on `34434d3a0`, against a ceiling of 70,000,000 in `.amadan/checks/cross`. WebP alone goes over it.
- **Candidate 2** needs an AV1 encoder plugin that its packages only recommend, and it took the truncated scan and the bad checksum for good images.
- **Candidate 3's** JPEG reader took the truncated scan too, so it would need a stricter one. It is a second executable to build, sign, fetch and fingerprint (plan 2, Census impact).
- Candidate 1 gave every corpus file its manifest status except `animated.webp`, whose rule is Task 4's.
- **The largest source** (39 megapixels) to 800 wide: candidate 1 495 ms and 134 MiB, candidate 3 230 ms and 133 MiB.
- The three WebP outputs look the same side by side at full size.

## On the box

Not run.

## The pick

**Candidate 3, the Rust helper (Paul, 2026-12-14):** "Let's do the rust helper. Not all CARLOS deployments will need or want this." So it is an optional part of a deployment, not something every box carries.
