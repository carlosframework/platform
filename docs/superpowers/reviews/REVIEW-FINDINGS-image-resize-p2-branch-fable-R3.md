# Review findings: edge image resize plan 2, whole branch, round 3 of 3 (Fable)

Tip reviewed: `c243d686c`, as `git diff c871451e8 c243d686c` and the code it meets. No census section (Astra's).

Reading only: nothing was built or run, and no file was written. Two limits on what follows:

- **libjpeg-turbo citations are from memory.** I did not have its source this round either; `start_pass_phuff_decoder` (`jdphuff.c`) and `get_sos` (`jdmarker.c`) are cited as I remember 3.1.
- **Helper tests are still not in CI.** The new corpus rows and the Rust change are proven only by the docs-t1 runs the review log records (plan lines 434-435), which I could not repeat.

## P1

None.

## P2

None.

## P3

### P3-1. No fixture has the progression a real encoder writes

**Problem.** By reading, libjpeg's default progressive script passes the new check (traced below). But no corpus row would fail if a later edit broke that.

**Evidence.**
- `ac-refined.jpg` is a whole-band first scan at Al 1 and one refinement to 0 (`internal/imagehelper/corpus/gen/jpeg.go:604-617`).
- No row has first scans split into bands (1-5, 6-63) refined by one 1-63 scan, or a two-step refinement (Ah 2 Al 1, then Ah 1 Al 0).
- Every progressive row is this package's own encoder (`ownEncoded`, `corpus/gen/main_test.go:102-108`).

**Failure scenario.** An edit to `decode.rs:210` (say, tracking per band rather than per coefficient, or requiring Al 0 on a first scan) keeps every row green and refuses most progressive JPEGs on the web as `invalid`.

**Fix.** Embed one `jpegtran -progressive` output of `orient-1.jpg` as `arithmetic-source.jpg` is embedded, as a `resized` row; a mozjpeg one too if it is to hand.

**Fault family.** Test strength on the focus item (my round 1 P2-2 and round 2 P2-1), at P3 this time because the code is right.

### P3-2. A JPEG whose frame repeats a component id is refused

- `decode.rs:205` maps a scan's id to the first frame component with that id, so the others are never credited and `:229` refuses the file.
- As I remember `get_sos`, libjpeg-turbo takes the next unused match and decodes such files.
- This is stricter, never looser, and not new: round 2's code did the same.
- Such files break the spec and are rare; follow-up list or accept.

**Fault family.** Walk and libjpeg disagreeing, in the safe direction.

### P3-3. Whether the CI runner has node is still unconfirmed

Carried from round 2 P3-2: `TestImagesJSRecipeMatchesVectors` skips without node. The new vector is in (`internal/imageurl/testdata/sign-vectors.json:65-71`), but it only guards the JavaScript recipe where node exists.

## The focus items

**1. The progression check is libjpeg's rule or stricter, never looser.**

| scan | libjpeg-turbo | `jpeg_complete` (`decode.rs:203-215`) |
|---|---|---|
| Refinement, Al not Ah-1 | fatal error | refused |
| Refinement, Ah not the coefficient's bit (or never sent) | warning, so the decode fails | refused (`now == ah`; `NONE` is 255) |
| First scan of a coefficient at a bit above 0 | warning | refused |
| First scan of a coefficient already finished (bit 0) | silent, overwrites | refused: this is the fix |
| DC and AC in one scan, Ss above Se, Se above 63, AC scan with several components, AC before its DC | error or warning | not checked, and need not be: libjpeg fails each |
| Baseline component sent in two scans | silent | refused (each scan counts as 0-63, Ah 0) |

- **No valid file a real encoder writes fails.** libjpeg's default script passes step by step:
  - DC of all components, Ah 0 Al 1: unsent, now at 1.
  - Y 1-5 and Y 6-63, Ah 0 Al 2; chroma 1-63, Ah 0 Al 1: all unsent.
  - Y 1-63, Ah 2 Al 1: both bands are at 2.
  - DC, Ah 1 Al 0, then each component 1-63, Ah 1 Al 0: all at 1.
  - Tracking is per coefficient, so mozjpeg's other band splits pass the same way.
- **I found no sequence left that libjpeg decodes silently into another picture.** The one difference in component mapping (P3-2) always ends in a refusal.
- **Still taken, by the earlier ruling:** AC refinements that stop early.
- **No arithmetic or index fault:** `al + 1` is at most 16 in a `u8`, `k` is at most 63, and Ss above Se is an empty range.
- **The two invalid rows guard the new line.** `dc-sent-twice.jpg` (`jpeg.go:567-579`) and `ac-sent-twice.jpg` (`:597-603`) both send Ah 0 over a finished coefficient, which is libjpeg's silent case. The log records both answering `resized` under the old rule.

**2. `arithmetic-cut-short.jpg` guards the frame filter.**
- **Committed bytes match the generator** (`jpeg.go:634-646`). The source's scan data runs 0xcb to 0x116, 75 bytes; the fixture keeps the first 37 and then `FF D9` at 0xf0. Frame `FF C9` with ids 1, 2, 3; one scan naming all three.
- **The walk passes it with the filter out.** Every component is sent, there is one frame, it ends in EOI, and the kept data has no marker but a stuffed `FF 00`. So only `decode.rs:185-187` refuses it.
- **The silent decode is recorded, not something I could confirm by reading.** Plan line 435 has the helper answering `resized` with the check removed, and `djpeg` decoding without a word.
- **The row is wired in.** It is in `MANIFEST.tsv:24`, compared byte for byte (`ownEncoded`), and goes through both edges (`internal/edge/image_helper_e2e_test.go:199-205`). Four cases make eight jobs, under the bucket of ten (`:214`).

**3. The rest of round 2's fixes hold against their findings.**
- **Pins:** `PinnedMismatch` (`imagehelpertest/pin.go:26-40`) fails an unpublished file where the platform has a pin, unless dev is set, and dev does not excuse a wrong engine on the published file.
- **Stages:** both the off and install paths reap (`internal/host/imageensure.go:173`, `:215`); a failure is logged and stops nothing.
- **Corpus integrity:** `jpegShape` and `TestCommittedCutsAreHalfAScan` do what the log says.
- **Copy:** `docs/site/images.md:14`, `:157-159` and `:172-173` match the round 3 approved text.

## Round 2 findings

| finding | status |
|---|---|
| P2-1 arithmetic rows may not guard the frame filter | RESOLVED: run recorded, the weak row replaced by a real arithmetic file |
| P3-1 no belt if tmpfiles failed | RESOLVED (`internal/host/units/carlos-image.socket:35`) |
| P3-2 signing vector for the characters where JavaScript differs | RESOLVED for the vector; node on CI is P3-3 above |
| P3-3 `%` in a file name | RESOLVED |
| P3-4 `CheckPinned` silent on an unpinned file | RESOLVED: it now fails, and logs under dev |
| P3-5 stale words | RESOLVED (`decode.rs:78-82`, plan line 188) |

**READY**
