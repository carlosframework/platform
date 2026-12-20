# Review findings: edge image resize plan 2, whole branch, round 2 of 3 (Fable)

Tip reviewed: `c871451e8`, as `git diff b60de274b c871451e8` and the code it meets. No census section (Astra's).

Reading only: nothing was built or run, and no file was written. Two things to know first:

- **Helper tests are not in CI.** Every helper test skips without `CARLOS_IMAGE_HELPER` (`internal/imagehelper/imagehelpertest/socket.go:29`) and no CI file sets it or runs cargo. So "CI green" covers neither the Rust changes (`decode.rs`, `colour.rs`) nor the five new corpus rows. I read the Rust for type and borrow errors and found none.
- **libjpeg-turbo citations are from memory.** I did not have its source this round (a filesystem search for a local copy ran past its timeout and I stopped it). Citations into it are by function name, from my round 1 reading of 3.1.0.

The worktree holds an untracked `REVIEW-FINDINGS-image-resize-p2-branch-astra-R2.md`; I did not read it.

## P1

None.

## P2

### P2-1. The two arithmetic rows may not guard the frame filter

**Problem.** The fix itself is right (`image-helper/src/decode.rs:177-179`, `:188`). But both arithmetic fixtures are Huffman-coded files with only the frame marker swapped (`internal/imagehelper/corpus/gen/main.go:83-84`, `withFrame` in `corpus/gen/jpeg.go`). With the filter removed, libjpeg-turbo would run its arithmetic decoder over Huffman bytes. That decoder warns `JWRN_ARITH_BAD_CODE` when a zero-run passes the last coefficient or a magnitude overflows, and any warning fails the decode. If either file trips that warning, its row answers `invalid` with or without the filter, and nothing fails when the filter is lost.

**Evidence.**
- The committed bytes are as the generator says: `arithmetic.jpg` is frame `c9` over one baseline Huffman scan; `arithmetic-refinement-lost.jpg` is frame `ca`, a DC scan, an empty DC refinement, and three AC scans of 30 zero bytes each.
- For the all-zero AC scans, `decode_mcu_AC_first` in `jdarith.c` starts from fresh statistics. Whether it reaches the spectral-overflow warning depends on the conditional-exchange path of `arith_decode`, which I could not settle by reading. I traced the first two decisions (0, then 1) and stopped.
- The review log's Task 9 row and commit `f11024196` do not record either row being seen to answer `resized` with the filter taken out. The log records that for earlier fixtures, and my round 1 fix asked for it here.

**Failure scenario.** A later edit widens the match back to `0xc0..=0xcf`. Both rows still read `invalid` because libjpeg warned on the noise. The round 1 hole (a real arithmetic file cut short and closed with `FF D9`, zero-filled silently) is open again with a green corpus.

**Not verified.** Whether either file actually warns. It may be that both decode silently and the rows are good guards; it needs one run.

**Fix.** With a real helper, take line 177-179 out once and run the two rows.
- If both answer `resized`, record that in the review log and this is closed.
- If either stays `invalid`, replace it with a genuinely arithmetic-coded file cut short and closed with an end marker (made once with `cjpeg -arithmetic`, bytes committed, exempted from the generator comparison in `TestCommittedCorpusIsWhole`), seen to answer `resized` without the filter.

**Fault family.** A test that passes with a broken implementation, on the focus item. This is the same family as my round 1 P2-2, so by the brief's rule it goes to Paul.

## P3

### P3-1. The socket directory has no fail-closed belt if tmpfiles did not make it

- `internal/host/systemapply.go:1784-1785` logs a failed `systemd-tmpfiles --create` and continues.
- Every template hides the directory with an optional entry (`-/run/carlos-image`), so a missing directory hides nothing.
- `internal/host/bootstrap.go:143-144` says what happens next: systemd makes it 0755 root on the socket's first start.
- Instances run as `User=carlos` (`units/carlos-instance@.service:40-41`) and the socket is 0600 carlos.

So an instance started while the directory is missing can later reach the helper outside the edge's admission, until a reboot. It needs a failed tmpfiles run, and the pusher has the same shape.

Fix: `DirectoryMode=0750` in `carlos-image.socket`. A systemd-made directory is then root:root 0750, the agent cannot dial, and the box does not arm. Or have image-ensure check the directory before `systemctl start`. Family: root controls every ancestor (Astra P1-2), residual.

### P3-2. The new signing vector does not cover the characters where JavaScript's built-ins differ from Go

`internal/imageurl/testdata/sign-vectors.json:61` has a space and an `é`. A recipe "simplified" to `encodeURI(sourcePath)` passes it and then breaks on `photo (1).jpg`, because the edge takes only Go's exact spelling (`SplitURL` wants an empty `RawPath`, `internal/imageurl/options.go:59`). Add a vector such as `/media/a (1)!*'~$&+,;=:@.jpg`. Also, `TestImagesJSRecipeMatchesVectors` skips when node is absent, so confirm the CI runner has it. Family: test strength.

### P3-3. A `%` in a file name cannot be resized, and the page now implies it can

`docs/site/images.md:14` says any other character is percent-encoded. Both recipes write `%25`, but the edge refuses any decoded source holding `%` (`CanonicalSource`, `internal/imageurl/options.go:200-201`, used at `internal/edge/imageserve.go:112`). On the same line, "a letter" means an ASCII letter. This needs approved copy, so follow-up list. Family: a docs statement against the code.

### P3-4. `CheckPinned` is silent when the file under test is no pin's

The review log says "unpinned, it says so and goes on". `internal/imagehelper/imagehelpertest/pin.go:19-40` says nothing. A release run that tests other bytes than the published pin passes without a word. Fix: `t.Logf` when the platform has a pin and the file is not it. Family: published engine identity.

### P3-5. Stale words

- `image-helper/src/decode.rs:78-80` still says no half picture gets past libjpeg "wherever the rest went". That is true of Huffman only; the new comment at `:148-152` has it right.
- Plan line 186 still gives the socket as `/run/carlos/image/helper.sock`.

## The three focus items

**1. `jpeg_complete`: I found no damaged JPEG left that libjpeg-turbo decodes whole and silently.**
- Only SOF0 to SOF2 pass. Arithmetic, lossless, differential and a second frame are refused before libjpeg sees them, and libjpeg picks arithmetic decoding from the frame marker alone.
- For Huffman files, every loss I could construct ends in a warning or in the walk. Scan cut at a marker, empty scan under a present header, and refinement with no first scan warn. So do restart intervals lost, including exactly eight. Whole scans lost, DC never refined (`:214`) and no end marker fall to the walk.
- The walk and libjpeg agree on where a scan ends (`FF FF`, `FF 00`, restarts), and the walk has no out-of-range index.
- AC refinements that stop early are still taken, by design.
- The three DC rows guard what they claim: reading the wrong nibble at `:195` fails `dc-unrefined.jpg`.

**2. The JavaScript recipe gives Go's bytes for every path a JavaScript string can hold.**
- I read Go 1.27.3's `net/url/encoding_table.go`: path mode keeps exactly `A-Za-z0-9` and `-._~$&+,/:;=@`. That is the recipe's class (`docs/site/images.md:100`).
- `%`, `!`, `*`, `'`, `(`, `)`, `?`, `#`, brackets and every byte from 0x80 up are escaped in both, as uppercase two-digit hex.
- Go's one exception (a path of exactly `*`) cannot be a source.
- A lone surrogate becomes U+FFFD in both the signature and the URL, so it is self-consistent.
- A path with bytes that are not UTF-8 cannot be written in JavaScript at all.
- `carlos images url` writes the same form (`images_cli.go:312`).

**3. The socket directory is hidden where it should be, and the agent can connect.**
- Every unit that hides `/run/carlos-control` on an active line hides `-/run/carlos-image`: the eleven named, plus the image worker and both inference units. The derived test enforces it (`internal/host/units_isolation_test.go:1331`).
- The rest never see it: gvisor and demo-snapshot units mount an empty `/run`, rootfs units have their image's `/run`, and `carlos-app@` is a dynamic user that cannot pass 0750 root:carlos.
- `carlos-edge.service` is carlos:carlos with no hide line, and connecting over a read-only mount is allowed.
- The path is fixed in the unit, `claimUnitContent` rewrites only `MaxConnections`, and `/run` is root's, so neither the agent nor a tenant can steer the bind or chown.
- An update applies tmpfiles before the edge restart, which stops every instance, so no instance from an old template outlives it.

Also checked and sound: `said()` (the `gone` channel is closed, so it cannot hang), the determinism test's classes (all four are wire classes), the `.next` removal and its two tests, the colour panic (caught at `main.rs:56`, no `panic=abort`), the page's limits and statuses against `imagewire/wire.go:33-37`, `slots.go:12-16` and `imageserve.go`. The merge of #1985 and #2010 touches no image path. Astra's declined half (decoding WebP and AVIF output in tests): the reason holds.

## Round 1 findings

| finding | status |
|---|---|
| P2-1 arithmetic JPEG cut short | RESOLVED in the code. The corpus proof I asked for is the open P2-1 above. |
| P2-2 DC precision and successive approximation untested | RESOLVED |
| P3-1 stale executable `.next` | RESOLVED |
| P3-2 "Carloku has it on" | RESOLVED |
| P3-3 colour fallback | RESOLVED |

**READY AFTER FIXES**
