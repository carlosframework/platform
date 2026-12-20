# Review findings: edge image resize plan 2, whole branch, round 1 of 3 (Fable)

Tip reviewed: `b60de274bb84fb85c221de274a2b252492e6a805`, as `git diff origin/main...b60de274b`. Brief: `REVIEW-BRIEF-image-resize-p2-branch-R1.md`. No census section (Astra's).

How this was done: reading only. Nothing was built or run. For the focus item I read the sources of the two crates `Cargo.lock` pins (`turbojpeg` 1.5.1 and `turbojpeg-sys` 1.2.0, which carries libjpeg-turbo 3.1.0), fetched from crates.io into a scratch directory, checked against the lock file's checksums, and deleted afterwards. Citations into libjpeg-turbo are to that copy.

One thing to know before reading: while I was reviewing, the worktree gained uncommitted changes (`decode.rs`, `imageensure.go`, the corpus generator, four new corpus files, and an untracked Astra findings file). I did not read Astra's findings. Every citation below is to the tip, checked with `git show b60de274b:<path>`. The uncommitted changes appear to address P2-1, P2-2 and P3-1; I have not reviewed them.

## P1

None.

## P2

### P2-1. An arithmetic-coded JPEG that is cut short and still ends with an end marker is resized, not refused (the focus item)

**Problem.** The guarantee "a damaged JPEG is `invalid`" rests on two things: `jpeg_complete` checks that every scan is present, and libjpeg-turbo warns when a scan's data runs out, with any warning failing the decode. The second holds only for Huffman-coded files. For arithmetic-coded files libjpeg-turbo treats running out of data as legal and feeds the decoder zeros, with no warning. `jpeg_complete` lets arithmetic frames through, so nothing catches the cut.

**Evidence.**

- `image-helper/src/decode.rs:170` takes every frame marker `0xc0..=0xcf` except the three table markers, so `0xc9` (sequential, arithmetic) and `0xca` (progressive, arithmetic) pass; line 179 even lists `0xca` as a progressive kind. Lines 193 to 200 skip scan data to the next marker without judging its length, and line 205 passes the file once every component has a scan.
- `decode.rs:78-80` states the assumption: "It warns of a scan that ends before its picture does ... So no half picture gets past this."
- libjpeg-turbo `src/jdarith.c:126-144`: on a marker in the middle of a scan, `cinfo->unread_marker = data; data = 0;`, under the comment "Different from the Huffman decoder, hitting a marker while processing the compressed data segment is legal in arithmetic coding. The convention is to supply zero data then until decoding is complete." There is no `WARNMS` on that path. The Huffman path does warn (`src/jdhuff.c:368`, `JWRN_HIT_MARKER`).
- The encoder side confirms that the decoder cannot tell: `src/jcarith.c:214-216` drops trailing zero bytes from every valid stream.
- Arithmetic decoding is compiled in: `WITH_ARITH_DEC` defaults to `TRUE` (`libjpeg-turbo/CMakeLists.txt:231-233`), `turbojpeg-sys`'s `build.rs` passes no flag to turn it off, and `src/jdmarker.c:1009-1017` accepts SOF9 and SOF10.
- The wrapper fails only on a non-zero result (`turbojpeg-1.5.1/src/decompress.rs:355`), which a warning-free decode does not give.
- The corpus has no arithmetic file. `early-end.jpg` and `early-second-scan.jpg` are Huffman-coded (`corpus/gen/main.go:82-83`).

**Failure scenario.** An arithmetic-coded JPEG whose scan data stops part-way and is followed by `FF D9` (a file "repaired" by a tool that appends an end marker, or a crafted one). `jpeg_complete` returns true. libjpeg-turbo decodes the rest from zeros: for smooth content the adaptive decoder repeats its most likely symbols, so the remaining blocks come out as a smear of the last colours, without a warning. The helper answers `resized`, and the edge stores that copy for the source's lifetime. A plain cut with no end marker is still refused, by `jpeg_complete` (`decode.rs:153`).

What is not verified: I did not run it. Whether a particular cut file decodes without tripping `JWRN_ARITH_BAD_CODE` depends on its content; for some cuts the decoder runs a zero-run past the last coefficient and does warn. The code path that makes a silent decode possible is verified; a concrete file should confirm it (see the fix).

**Why P2 and not P1.** Earlier rounds ranked this family P1 (tasks 3 and 4, R1 P1-3 and R3 P1-1), and this is a counterexample to the condition those tasks closed on. I rank it P2 because the encoding is rare, browsers generally cannot show the original either, the harm is confined to the app's own picture, and the fix is three lines. If Paul reads the closing condition as absolute, treat it as P1.

**Fix.** In `jpeg_complete`, refuse every frame that is not SOF0, SOF1 or SOF2 (`0xc0..=0xc2`), and set `progressive` from `0xc2` alone. Correct the comment at `decode.rs:78-80`. Add a corpus row for a valid arithmetic-coded JPEG expecting `invalid` (made once with `cjpeg -arithmetic` and committed, since the generator cannot write one); it must be seen to answer `resized` with the fix taken out, which also settles the unverified part above.

**Fault family.** A damaged source taken whole (same as tasks 3 and 4 R1 P1-3, R3 P1-1).

### P2-2. Nothing tests "the DC ones to full precision", or any JPEG that uses successive approximation

**Problem.** The focus item names the rule that in a progressive file the DC coefficients must be scanned to full precision. No corpus file exercises it, and no corpus file uses successive approximation at all, which every real progressive JPEG does.

**Evidence.** The generator's only progressive writer, `flatJPEG`, writes the DC scan with `Ah/Al = 0` and each AC scan with `Ah/Al = 0` (`corpus/gen/jpeg.go:375-384` at the tip: `append(scan, 0, 0, 0)` and `[]byte{1, c+1, 0, 1, 63, 0}`). `progressive.jpg`, `progressive-no-colour-detail.jpg` and `largest-inks.jpg` all come from scans of that kind. The rule itself is `c[0] == 0` at `decode.rs:205`, fed by `a & 15` at line 186.

**Failure scenario.** Two broken implementations pass every test. (a) Remove `c[0] == 0`: a progressive file that lost its DC refinement scan is resized with halved DC precision, visibly banded, and the corpus does not notice. (b) Read the high nibble instead of the low one at line 186: every real-world progressive JPEG (first DC scan at `Al=1`, refined later with `Ah=1, Al=0`) is refused as `invalid`, and the corpus still passes because all its files use zero for both.

**Fix.** Two corpus rows: a progressive file whose DC is sent at `Al=1` and then refined (`resized`), and the same file without the refinement scan (`invalid`). See each fail with the check altered, as the plan's review log records for the other fixtures.

**Fault family.** A test that passes with a broken implementation (brief item 8), on the focus item.

## P3

### P3-1. An unasked box can keep an executable `carlos-image.next`

`install` writes the fetched file to `carlos-image.next`, makes it 0755 (`internal/host/imageensure.go:197-202`) and relies on a deferred `os.Remove`. A power cut or a kill between the chmod and the rename leaves it. `off` removes only `carlos-image` (`imageensure.go:163`), so if host.env then stops asking, the box keeps a full, executable copy of the helper, against "no file is left". Nothing runs it: the unit's `ExecStart` names the other path. Fix: `off` removes both names, and `install` removes a stale `.next` when the file in place is already the pinned one. Family: an unasked box is as it was.

### P3-2. The docs page will say "Carloku has it on" from R1, and that is true only after R6

`docs/site/images.md:8` (IMG-29, approved): "Carloku has it on." The docs site is synced from the release tag at every release (`README.md:260`, "so the site shows only released behaviour"). The plan cuts the release at R1 with everything dormant (plan line 247) and arms the flagship at R6 (line 282). Between the two, a reader on Carloku who follows the page gets their own app's 404 for every `/.carlos/img/` URL. Fix: a line in R1 to leave `images.md`, its nav entry and the `cli.md` link out of the site sync until R6's "tell Paul it is live" step, or move that sync into R6. No copy changes. Family: a docs statement true of the code but not yet of the deployment.

### P3-3. The colour step's fallback is wrong for RGB and RGBA if a transform ever fails

`image-helper/src/colour.rs:123-130`: when `t.transform` returns an error, the loop falls into the no-profile fallback, whose last arm writes `[s[0], s[0], s[0], s[1]]`. For RGBA that is silently wrong colours; for RGB it panics on the slice length (caught, so `invalid`). I found no way to reach it, since the buffers are always sized to the layouts, so this is clarity only: make a failed transform an explicit `invalid` instead of sharing the fallback meant for pictures with no profile. Family: the right colour or a clean refusal.

## What I checked and found sound

- **Huffman-coded damage (focus item).** Every way I could construct of losing scan data in a Huffman file ends in a libjpeg warning, which fails the decode: a scan cut at a marker (`jdhuff.c:368`), a refinement scan without its first scan or out of order (`JWRN_BOGUS_PROGRESSION`), restart intervals removed (`JWRN_MUST_RESYNC`), bytes left over after a scan (`JWRN_EXTRANEOUS_DATA`), no end marker (`jpeg_complete`). Missing whole scans are caught by the walk. The walk has no out-of-range index and returns false on every short read.
- **Item 1.** With `CARLOS_IMAGE_RESIZE` unset the agent returns before asking anything (`imagearm.go:85`), image-ensure stops the socket and removes the helper, and on a group box it returns before touching anything (`imageensure.go:126`).
- **Item 2.** Fetch is size-limited and sha256-checked before the rename; reuse goes through `OpenRootFile`; the directory is checked before any write or removal; the engine check at the store (`imagehelper.go:170`) makes the installer's timing irrelevant to what is stored.
- **Item 3.** The unit's lines match the spec values in the plan.
- **Item 5.** The cut refuses bytes that are not the pin's; the mirror keys by the release's signed sum and refuses other bytes; `TestMirrorsTheImageHelper` and `TestCutHoldsTheImageHelper` test refusals as well as the good path.
- **Item 6.** The limits, statuses, rates and option ranges on the page match the constants in `imageadmit.go`, `imageserve.go`, `options.rs` and `decode.rs`. The page's worked signature is the first row of `sign-vectors.json`, and the recipe tests run the page's own fences.
- **Item 7.** The two things main gained that touch this path already carry their image rule: door traffic never reads or fills the image store (`imageserve.go`, `lruBypassed`), and the sign-in gate runs before `serveImageLocal` (`edge.go:2672` before `3080`).

Note, not a finding: every helper test skips until `CARLOS_IMAGE_HELPER` names a file, so CI at this tip runs none of them. The plan has this open under Task 5 and R0.

## Verdict

**READY AFTER FIXES**
