# Edge image resize plan 2 — Astra whole-branch review, round 2 of 3

Reviewed `c871451e82fd468eb818a1a21309cefa04e70410`, verified against amadan, with `origin/main...c871451e8` and `b60de274b..c871451e8`. The merge base is `599bbe3f6`. Fetched main is `a68798bf2`.

Static review only. I read the changed code, its callers, the corpus structure and the relevant libjpeg-turbo 3.1.0 decoder sources. I ran no builds or tests. The JPEG counterexample below is established by tracing the code, without executing a constructed fixture.

**One P1 remains.** The socket ownership fix holds. The arithmetic JPEG refusal holds. A different progressive Huffman JPEG can still silently replace a completed picture with an incomplete one.

## P1

### P1-1 — A second initial DC scan can overwrite a complete picture without a warning

**Fault family — damaged sources accepted as complete.** Same as branch R1 Astra P1-1 and Fable P2-1, and Tasks 3–4 R1 P1-3 and R3 P1-1. This is the second consecutive branch round in this family. Stopping rule 2 applies.

**Problem.** `jpeg_complete` records the finest precision a coefficient has ever had. The decoder uses the coefficient left by the last scan that wrote it. Those differ when a progressive file repeats an initial scan after reaching full precision.

**Evidence.**

- `image-helper/src/decode.rs:188-200,214` takes the minimum `Al` seen for each coefficient. It never checks whether an initial scan repeats a coefficient already transmitted. Once DC has reached zero, a later initial scan at `Al=1` leaves the recorded value at zero.
- `image-helper/Cargo.toml:17` and `Cargo.lock:922-937` select the decoder wrapper and its native dependency. In libjpeg-turbo 3.1.0, [jdphuff.c:126-143](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdphuff.c#L126-L143) computes the expected `Ah` as zero both for a coefficient never seen and one previously completed at `Al=0`. Consequently a repeated initial scan with `Ah=0` generates no progression warning.
- [jdphuff.c:146-156](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdphuff.c#L146-L156) selects the initial DC decoder again. [Lines 318-345](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdphuff.c#L318-L345) assign the decoded DC value to the block, replacing its previous value. [jdapistd.c:64-92](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdapistd.c#L64-L92) consumes the scans before producing the output.
- `internal/imagehelper/corpus/gen/jpeg.go:350-385,393-395` supplies a particularly simple witness. The committed `progressive.jpg` has a 160×96 frame, three components with `0x11` sampling, flat blocks with zero AC coefficients and a two-bit zero DC difference code.

**Failure scenario.** Take that `progressive.jpg`. Immediately after its first DC scan and before its AC scans, insert a second DC scan for the same three components. Its header is:

```text
FF DA 00 0C 03 01 00 02 00 03 00 00 00 01
```

Give it 180 zero bytes of entropy data. There are 20×12 MCUs, three blocks per MCU and two bits per zero difference. Retain the original AC scans and EOI. There is no refinement of this second DC scan.

The first scan supplied the original picture at full DC precision. The second replaces every DC coefficient with zero at reduced precision. Its data is exactly long enough, so there is no premature-marker warning either. All AC coefficients are zero in this fixture. The resulting picture is uniform grey.

The helper's walk still credits the first scan's full precision. The decoder has no warning to turn into an error. `image-helper/src/decode.rs:86-102` therefore permits the overwritten picture, and `internal/edge/imageserve.go:248-262` can commit it.

This is a malformed progression with a visible change to the whole picture. It is within Paul's explicit closing condition for Tasks 3 and 4.

**Recommended fix, subject to Paul's ruling.** Enforce the progression invariant in one place. Each coefficient gets exactly one initial transmission. Every subsequent transmission must refine its current precision by one bit, with the appropriate `Ah/Al` pair. A completed coefficient cannot be initialized again. Retain the existing final DC and AC coverage requirements. Add the repeated-DC fixture above, its ordinary progressive control, and a repeated initial AC-band case. Check refusal and absence of a stored variant through both edges.

Under stopping rule 2, the choices for Paul are to refuse the ambiguous progression up front, remove progressive JPEG support, or enforce the progression invariant centrally with a guard test. I recommend the third. The existing per-coefficient state already provides the necessary storage.

## P2

### P2-1 — The acceptance tests still accept an unpinned binary when a platform pin exists

**Fault family — published engine identity.** Same as Astra R1 P2-2.

**Problem.** The new check proves that a recognized digest names the right engine. It does not prove that the binary under acceptance is the published file for the platform.

**Evidence.** `internal/imagehelper/imagehelpertest/pin.go:15-25,30-39` returns success whenever no pin matches the file's digest. `imagehelpertest/check_test.go:32-44` explicitly expects success for an unknown digest alongside two published pins. Both `internal/imagehelper/contract_test.go:126-141,211-219` and `internal/edge/image_helper_e2e_test.go:66-75` pass the complete list of pins.

The plan's review log at `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md:415` describes a stronger check than the code performs.

**Failure scenario.** A release job accidentally supplies yesterday's locally built helper while today's pins are present. Its digest matches neither pin. It reports its own consistent engine, passes the contract and two-edge checks, and leaves today's published helper untested. The test also fails to distinguish a matching digest for the other architecture from the intended platform's digest.

**Fix.** Select the expected platform pin. When it exists, require both the digest and engine to match it. Allow development builds when the platform has no pin, or through an explicit development-only mode outside published-file acceptance. Add cases for an unknown digest with published pins and a different platform's digest.

### P2-2 — The installer census still omits two possible sources of the fetched file

**Fault family — complete accounting of root inputs.** Same as Astra R1 P2-1.

**Problem.** The rewritten basis correctly accounts for the existing executable, group decision and currentness checks. It describes the replacement executable as fetched from the deployment bucket. The production store selector can also open a local file or fetch through the fleet door.

**Evidence.**

- `docs/superpowers/notes/census-claims-edge-image-resize-2.tsv:2,16` and the corresponding installer row in `internal/provision/testdata/plan14-root-reads-edge-image-resize-2.tsv:52` describe the bucket fetch.
- `internal/host/imageensure.go:55-64,198-208` supplies `openDeployStoreEnv` to `release.FetchToFile`.
- `internal/host/agent.go:5505-5517` selects S3, `CARLOS_DEPLOYMENT_DIR`, or a fleet door. Lines 5539-5546 obtain the tunnel endpoint and credential for that last case.
- `internal/release/store.go:458-460,568-577,634-650` opens the local deployment object's file under the configured directory. `internal/safefile/file_linux.go:15-41,52-96` walks without following directory symlinks, checks the regular single-link file and reopens its pinned descriptor. This is a different read from the installed executable's `OpenRootFile`.
- `internal/fleetapi/fleetapi.go:166-190` performs the alternative HTTP read. The helper key fits the existing fleet grant at `internal/edge/storedoor.go:792-803`.

**Failure scenario.** On a directory-backed deployment root opens a file outside `/var/lib/carlos-image` to obtain the executable. On a bucketless fleet box it obtains the bytes through the tunnel. A reviewer relying on the proposed basis would miss both input paths and their respective trust boundaries.

I found no digest bypass in these alternatives. `internal/release/fetch.go:24-45` applies the same bounded digest check to all three.

**Fix.** Describe the store selection, local object read and fleet-door read in the installer basis, including the distinction between the local store's file checks and installed-file ownership checks. Regenerate the overlay and card. The `imageEnsureCurrent` basis now holds independently.

### P2-3 — An interrupted fetch can leave a second kind of stage indefinitely

**Fault family — an unasked box retains no helper.** Same as Astra R1 P2-6 and Fable P3-1.

**Problem.** The two known executable names are now cleaned correctly. The writer used by the fetch creates another stage before either of those names exists.

**Evidence.** `internal/host/imageensure.go:150-176,194-208` removes `carlos-image` and `carlos-image.next`. `internal/release/fetch.go:24-45` delegates file creation to `safefile.Write`. On Linux, `internal/safefile/file_linux.go:145-175,183-198` creates `.carlos-write-<nonce>/data` and depends on deferred cleanup or successful rename. The existing host cleanup roots at `internal/host/stagingcleanup.go:11-29` do not include `/var/lib/carlos-image`.

**Failure scenario.** Power loss or a forced stop during download, or after the temporary file has been synced but before its rename, leaves a partial or complete helper in a private staging directory. Disarming and subsequent successful reuse leave those bytes in place. Repeated interrupted fetches accumulate them. These files are mode 0600 and are not executable, so this is a cleanup defect rather than an execution boundary failure.

**Fix.** Include this directory in appropriately guarded staging cleanup, or use the existing direct-child `safefile.ReapStages` after group and trusted-directory checks, with an age threshold and a guaranteed later cleanup opportunity. Cover an abandoned writer stage, an unrelated directory and a live stage. Account for the new directory enumeration in the census if the installer performs it.

### P2-4 — The corpus check can silently stop checking every committed fixture's contents

**Fault family — corpus integrity.** Same as Astra R1 P2-3.

**Problem.** The zero-length hole is closed. Structural coverage of the focus JPEGs still depends on an unrelated encoder comparison.

**Evidence.** `internal/imagehelper/corpus/gen/main_test.go:67-86` sets one `same` boolean from `orient-1.jpg` and `rgba.png`. A difference in either disables every committed-byte comparison. `internal/imagehelper/rules_test.go:19-41` checks the resulting files' status, without distinguishing the reason for an invalid response.

The progressive and split-scan witnesses are written by this repository's own code at `internal/imagehelper/corpus/gen/jpeg.go:350-390,465-545`. Their scan structure does not depend on the Go PNG encoder.

**Failure scenario.** A Go upgrade changes `rgba.png`. An invalid JPEG fixture is subsequently replaced by a nonempty truncated header. The corpus test skips the byte comparison, and the helper still returns `invalid`. The intended regression is no longer exercised.

The arithmetic fixtures deserve particular care. `jpeg.go:522-534` changes a frame marker while retaining Huffman-coded data. These are useful frame-rejection fixtures, but a decoder that wrongly permits the frame may reject the unrelated entropy mismatch anyway. They do not independently establish the original arithmetic truncation symptom.

**Fix.** Compare the repository-written JPEGs unconditionally. For standard-library-generated JPEGs, assert the relevant marker, component, scan and termination structure independently of the complete encoding. Include a direct guard for the frame allowlist, or an actual arithmetic-coded control whose refusal depends on it.

### P2-5 — The URL page still describes paths that the edge refuses, and the JavaScript recipe has a narrower input domain

**Fault family — URL signing interoperability.** Same as Astra R1 P2-8.

**Problem.** The decoded-path fix is correct for ordinary UTF-8 paths, including spaces, non-ASCII text and Go's reserved-character escape set. It is not correct to say the JavaScript recipe gives the same bytes as Go for every path the edge accepts.

**Evidence.**

- `internal/imageurl/options.go:52-67,195-208` requires an empty `RawPath` and excludes a literal `%` from the decoded source. It does not require valid UTF-8.
- `internal/edge/imageserve.go:102-122` applies those checks before verifying the signature.
- `docs/site/images.md:14,62,87-89,113-122` describes percent-encoding every other character and uses JavaScript strings and `TextEncoder`.
- `images_cli.go:300-313` also checks `CanonicalSource` before signing and splits the CLI source at its first `?`.

**Failure scenario.** A source called `/media/50%.jpg` looks permitted by the page. Both recipes encode the percent as `%25`, but the decoded source still contains `%`, so the edge answers 404. Conversely, an asset path containing a raw non-UTF-8 byte such as `/media/` followed by byte `FF` and `.jpg` can pass the edge's path check with canonical `%FF` escaping. Go can preserve that byte in its string. A JavaScript Unicode string cannot represent that byte independently of its UTF-8 encoding. A replacement character produces different signed and escaped bytes.

**Fix.** State the literal-percent exclusion explicitly in IMG-30 and describe the string recipes as accepting decoded UTF-8 paths. If every edge-accepted path must be supported by the JavaScript recipe, accept a byte buffer as well, using those same bytes for both the path portion of the MAC and escaping. Add a percent refusal and a byte-path case. The new space-and-accent vector should remain.

### P2-6 — The retry advice still guarantees outcomes the edge cannot guarantee

**Fault family — HTTP refusal semantics.** Same as Astra R1 P2-9.

**Problem.** The revised status codes distinguish size refusals from capacity correctly. The prose still says a timeout always repeats and a short retry after busy always works. It also describes only two causes of busy.

**Evidence.** `docs/site/images.md:157,170-171` makes those assertions. `internal/edge/imagehelper.go:69-104,170-179` distinguishes a job running out of time from a missing worker, a full reservation pool and an engine mismatch. `internal/edge/imageserve.go:93-100,207-220,227-229,248-256,270-291` also reports busy for upstream disagreement, unavailable sources, admission and storage failures. `image-helper/src/wire.rs:74-81` correctly makes oversized encoded output invalid.

**Failure scenario.** A worker misses its deadline under temporary contention. The same transform can finish on a later attempt. Conversely, while a helper and agent remain on different engines, repeated requests continue returning 503 beyond two seconds. A downstream operator following the page diagnoses rate exhaustion even though there is none.

**Fix.** Keep the corrected response codes and slot default. Explain that fixed size violations need a different source or request, that a transform can fail to finish in time, and that busy means the server could not complete the request now. Advise waiting at least `Retry-After` before trying again, without promising success. Update IMG-38 and IMG-39 together.

## P3

### P3-1 — The damaged-JPEG acceptance test describes the wrong failure mechanism

**Fault family — fixture descriptions.**

`internal/edge/image_helper_e2e_test.go:190-193` says both missing DC refinements would decode as a grey wash. The Huffman witness at `internal/imagehelper/corpus/gen/jpeg.go:494-519` has its initial DC scan intact and a refinement header without entropy data. Its purpose is to produce a decoder warning. The separate `dc-unrefined.jpg` at lines 536-545 loses the final bit of each DC value. The arithmetic witness is a relabelled Huffman file.

A maintainer could replace the wrong fixture while trying to preserve the stated symptom. Describe the respective frame refusal, premature marker and missing precision instead.

## Round 1 findings

### Astra

| Finding | Disposition | Verification |
|---|---|---|
| P1-1 — Shortened arithmetic JPEG | **RESOLVED** | `image-helper/src/decode.rs:175-189` accepts only SOF0, SOF1 and SOF2. Arithmetic and lossless frames are refused before decompression. The new P1 is a different progression error in the same family. |
| P1-2 — Agent-controlled socket parent | **RESOLVED** | `internal/host/bootstrap.go:141-145`, `units/carlos-image.socket:27-33` and `imagearm.go:20` agree on the root-owned sibling of `/run/carlos`. The agent retains group traversal and owns the 0600 socket. |
| P2-1 — Installer census reads | **PARTLY** | The existing-file read, group decision, systemctl operations and currentness checks are described accurately. The two alternative deployment-store reads remain unaccounted for. R2 P2-2. |
| P2-2 — Engine against the pin | **PARTLY** | A known digest with the wrong engine fails. An unknown digest passes even when published pins exist. R2 P2-1. |
| P2-3 — Empty corpus fixtures | **PARTLY** | `rules_test.go:23-32` and `corpus/gen/main_test.go:75-82` enforce the empty-file exception. The independent focus-fixture structure check remains missing. R2 P2-4. |
| P2-4 — Output correctness | **RESOLVED** | `rules_test.go:278-295` requires two resized, nonempty bodies of the requested type. I accept the recorded deferral of independent WebP and AVIF pixel decoding, with the qualification below. |
| P2-5 — Concurrent stderr access | **RESOLVED** | `contract_test.go:52-64,86-88` waits for `Cmd.Wait` before reading the buffer. `memory_linux_test.go:61-78` uses the same method. |
| P2-6 — Stale `.next` | **RESOLVED** | `imageensure.go:163-176,195-197` removes the named stage on disarm and reuse. `imageensure_test.go:119-139,234-247` exercises it. R2 P2-3 concerns the inner writer's separate stage. |
| P2-7 — Flagship availability | **RESOLVED** | `docs/site/images.md:5-8` now conditions availability on the deployment and server. No premature flagship promise. |
| P2-8 — Decoded signing path | **PARTLY** | The new vector, `internal/edge/image_local_test.go:255-276` and the two fences cover decoded spaces and UTF-8. The remaining domain and literal-percent issues are R2 P2-5. |
| P2-9 — Limits and retry advice | **PARTLY** | The corrected size codes and processor default hold. The remaining retry promises and incomplete busy explanation are R2 P2-6. |
| P3-1 — Transform summary | **RESOLVED** | `image-helper/src/transform.rs:1-5,23-46` now states and performs the colour conversion before resize. |

**Astra P2-4's declined half.** The reason is reasonable for this branch. `image-helper/src/transform.rs:30-45` shares colour conversion, geometry and orientation before the encoder is selected. `internal/edge/image_helper_e2e_test.go:125-145` checks dimensions for all three formats and upright quadrants for JPEG. Task 4 records an independent five-source comparison. The automated checks still cannot detect an encoder-specific blank or mirrored WebP or AVIF body, as `internal/imagehelper/imagehelpertest/check.go:33-53` only reads their dimensions. Retain that limitation on the follow-up list. I am not reopening it.

### Fable

| Finding | Disposition | Verification |
|---|---|---|
| P2-1 — Arithmetic-coded JPEG | **RESOLVED** | The allowlist at `decode.rs:175-189` closes the arithmetic zero-fill path. |
| P2-2 — Successive approximation coverage | **RESOLVED** | `corpus/gen/main.go:80-82` and `jpeg.go:494-519,536-545` provide a completed refinement, a missing payload and a missing scan. Their committed scan headers have the intended `01` and `10` approximation bytes. |
| P3-1 — Stale executable `.next` | **RESOLVED** | The named executable stage is removed on both paths. The separate abandoned writer stage is R2 P2-3. |
| P3-2 — Flagship availability | **RESOLVED** | IMG-29 no longer claims Carloku is armed. |
| P3-3 — Failed colour transformation | **RESOLVED** | `image-helper/src/colour.rs:123-137` separates a failed transform from the no-profile fallback. `main.rs:54-57` catches the panic and returns invalid. |

## Census

These decisions cover the 28 units and eight envelopes on `docs/superpowers/notes/census-proposal-edge-image-resize-2.md`, against the reviewed merge base. The overlay's effective dispositions are at `internal/provision/testdata/plan14-root-reads-edge-image-resize-2.tsv:28-55`, with coverage at lines 56-63.

The socket's new parent resolves the previous root boundary rejection. The remaining installer rejection concerns incomplete disclosure of reads. I found no new path by which an agent or isolated tenant can choose the socket's parent or replace the installed executable.

### Existing units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/edge/imagehelper.go:Edge.runImageJob` | APPROVE | Lines 69-104, 120-197 retain the bounded source read and worker exchange. The engine comparison at 170 precedes reservation at 179. Legacy serving behaviour, no new privileged input. |
| `internal/edge/imageserve.go:Edge.makeImage` | APPROVE | Lines 170-175, 200-262 carry the armed engine into the job and meter mismatches. Busy returns before commit. No additional read. |
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | Lines 532-550, 702-720 preserve only `imageSlots` after an ordinary settings refusal. Demo refusal, control preservation and automatic-unit group exclusion remain. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | Lines 141-145 add a fixed 0750 root:carlos directory directly below `/run`. Lines 777-790,823-824 retain the existing privileged application path. A,C,G,J4 disposition preserved. |
| `internal/host/claimunit.go:claimUnitContent` | APPROVE | Lines 181-201 restrict substitution to the image socket, using a decimal integer with a minimum of one. Existing E1/E3 control rendering is separate and unchanged. |
| `internal/host/claimunit.go:readClaimUnitSettings` | APPROVE | Lines 76-99,118-174 derive slots from the existing environment bytes and CPU count. Strict settings refusal remains effective for controlled keys. C,E3,G,J4 disposition preserved. |
| `internal/host/claimunit_template.go:const claimBoundTemplate` | APPROVE | Line 35 adds only the optional inaccessible directory. E2 authorities, executable sources and bind permissions remain unchanged. |
| `internal/host/demo_units/demo.conf:external` | APPROVE | Line 10 retains the previous inaccessible paths and adds the socket directory to the replacement list. No new readable bind, command or identity. |
| `internal/host/group_maintenance.go:preserveGroupUnits` | APPROVE | Lines 293-328 extend the fixed mask list. `Readlink` compares with `/dev/null`, retaining the existing removal and mask procedure. |
| `internal/host/imagearm.go:armEdgeImageResize` | APPROVE | Lines 20,62-70,84-128,131-174 use the new fixed path, checked dial, cancellable retry and platform engine comparison. Runs as the agent. The existing key opener remains unchanged. |
| `internal/host/systemapply.go:systemApplier.installUnits` | APPROVE | Lines 1613-1622,1648-1654,1699-1729 retain group permission and managed gating. The staged socket passes through the existing read and durable write with live settings. |
| `internal/host/units/carlos-dbread@.service:external` | APPROVE | Line 28 adds only `-/run/carlos-image` to the hidden paths. No change to execution or bind sources. |
| `internal/host/units/carlos-demo-build@.service:external` | APPROVE | Line 37 adds the same optional exclusion. The existing private `/run` and other sandbox restrictions remain. |
| `internal/host/units/carlos-edge.service:external` | APPROVE | Lines 19-23 add a fixed `Wants` dependency. Lines 70-79 retain the agent identity and write allowlist. The installer basis is judged separately. |
| `internal/host/units/carlos-inference-litestream.service:external` | APPROVE | Line 75 adds the socket directory to the existing inaccessible paths. The credentials bind and existing inference permissions remain unchanged. |
| `internal/host/units/carlos-inference.service:external` | APPROVE | Line 72 adds the optional exclusion alone. No new root read or authority. |
| `internal/host/units/carlos-instance-cmd@.service:external` | APPROVE | Line 96 hides the socket directory while retaining the existing command namespace. |
| `internal/host/units/carlos-instance-gen@.service:external` | APPROVE | Line 87 adds the optional exclusion alone. Existing generation, launch and termination inputs remain unchanged. |
| `internal/host/units/carlos-instance-probe.service:external` | APPROVE | Line 73 adds the matching exclusion to the probe's namespace. No bind or executable change. |
| `internal/host/units/carlos-instance-seed@.service:external` | APPROVE | Line 102 adds the exclusion while preserving the previous seed paths and commands. |
| `internal/host/units/carlos-instance-sidecar@.service:external` | APPROVE | Line 111 adds only the exclusion. No additional launch, termination or storage input. |
| `internal/host/units/carlos-instance-tty@.service:external` | APPROVE | Line 99 hides the directory. The tty socket and executable bindings are unchanged. |
| `internal/host/units/carlos-instance@.service:external` | APPROVE | Line 111 retains every previous hidden tree and adds the image directory. The instance's own writable paths and privileged stop remain unchanged. |
| `internal/host/systemunits.go:ensureSystemUnitsWithGuard` | APPROVE | Lines 99-160,219-226,268-288,301-346 account for the two added reads and fixed `NeedDaemonReload` probe. The group permit and managed gate precede repair. The installer, socket and worker are installed without arming the socket in this pass. |

### New units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/imageensure.go:imageEnsureCurrent` | APPROVE | Lines 74-93 compare the running and installed inodes using two following stats and reopen the environment. `internal/release/versions.go:35-42`, `internal/host/execsandboxfloor.go:20-40` and `sandboxenv_linux.go:14-32` support the rewritten description. Only the combined arming decision is compared. Legacy freshness check is appropriate. |
| `internal/host/units/carlos-image-ensure.service:external` | REJECT | Lines 26-41 launch the fixed root command with the described environment and restrictions. `internal/host/imageensure.go:55-64,198-208` also reaches the directory-backed store and fleet-door paths omitted from the basis. R2 P2-2. The existing executable's ownership, single-link and digest checks are now described correctly. |
| `internal/host/units/carlos-image.socket:external` | APPROVE | Lines 27-33 bind the fixed socket under root's directory, with `carlos` ownership, mode 0600 and the stated connection and trigger settings. `bootstrap.go:145` and `imagearm.go:20` agree. No agent-writable ancestor. Legacy disposition is appropriate. |
| `internal/host/units/carlos-image@.service:external` | APPROVE | Lines 31-71 run the fixed file as a dynamic user, bind it read-only, isolate network and IPC, hide the helper socket, cover temporary writable trees, and specify the memory, CPU, task, time and whole-group kill limits. No image decoding as root. Actual systemd enforcement remains the planned R3 live check. |

### Socket isolation cross-check

`internal/host/imageunits_test.go:106-119,311-325` checks the socket directives, parent placement and tmpfiles declaration. `internal/host/units_isolation_test.go:1309-1341` derives the affected namespace list from the embedded units and includes the claim and demo templates. Every changed pusher-hiding namespace carries the new exclusion. The root-image namespaces provide their own root and do not bind this host directory.

The agent runs as `carlos:carlos` and retains access through the root-owned 0750 parent to its own 0600 socket. The optional hidden-path entries do not grant an agent write access to that parent. The previously accepted flat-tenant limitation remains outside this ruling.

### Re-pinned envelopes

| Envelope | Verdict | Evidence and reason |
|---|---|---|
| `.` | APPROVE | `system.go:63-73` registers a fixed box verb and supplies a signal-aware context. `internal/host/imageensure.go:45-54` refuses command arguments. No caller-supplied path or verb is introduced. |
| `internal/edge` | APPROVE | `imagehelper.go:69-104,120-197`, `imageserve.go:170-175,238-262` and `imagearm.go:40-54` establish one immutable arming and reject a different engine before reservation. The helper's JPEG correctness defect is separate from this root-read disposition. |
| `internal/host` | REJECT | `imageensure.go:45-93,125-176,185-244` reaches the group identity, fixed settings, executable and store. `internal/execsandbox/file_linux.go:15-88` and `internal/release/fetch.go:24-45` enforce the installation checks. The store selection at `agent.go:5505-5517,5539-5546` is incompletely accounted for. R2 P2-2. |
| `internal/host/demo_units` | APPROVE | `demo.conf:10` is the only changed content. The new exclusion preserves the existing demo isolation and introduces no privileged input. |
| `internal/host/units` | REJECT | The socket and namespace changes hold, including `carlos-image.socket:27-33` and `carlos-image@.service:31-71`. The envelope also contains the installer whose root input basis remains incomplete at `carlos-image-ensure.service:30-31`. R2 P2-2. |
| `internal/imagehelper` | APPROVE | `pin.go:11-90` derives names, release URL and object key from constants, two supported platforms and validated lowercase digests. Empty pins return no helper. No I/O. The acceptance-test defect does not change the production pin. |
| `internal/imagewire` | APPROVE | `wire.go:72-84,108-134` requires a valid engine on resized replies without weakening the status or body checks. The stub changes are test support. |
| `internal/managedboot` | APPROVE | `units.go:55-59,94-100,192-210` classifies the installer and socket as maintenance. The worker template remains subject to managed workload admission. |

### Record-write layer

| Entry | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | `internal/provision/edge_image_resize_2_census_test.go:24-34` changes the digest only. `bootstrap.go:537-546,702-720` preserves a slot count and uses the existing unit writer. No record field or writer added. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | Inventory line 27 and `bootstrap.go:141-145` re-pin a fixed directory declaration. Existing record classification and kinds remain appropriate. |
| `internal/host/claimunit_template.go:const claimBoundTemplate` | APPROVE | Inventory line 28 and `claimunit_template.go:35` re-pin a namespace exclusion. No record change. |
| `internal/console/imagehelpermirror.go:Server.mirrorImageHelper` | APPROVE | Inventory lines 39-41 classify the single immutable artifact `Put` as `nonrecord / sel:Put`. `imagehelpermirror.go:19-50` checks the digest and concurrent winner. `runscmirror.go:18-32` obtains the verified sums. `internal/publicrelease/feed.go:122-161,192-206` verifies the signature, tag and asset bytes. `cmd/runsc-assets/main.go:182-225` checks the pinned bytes before publication. |
| Inventory composition | APPROVE | `edge_image_resize_2_census_test.go:23-42` copies `hostRetireFenceWriteCensusInventory`, re-pins exactly the three named entries and refuses an absent entry. `plan9_b8_census_test.go:369` invokes the resulting layer. Correct against the reviewed merge base. |

### Integration with fetched main

The round 1 integration request is satisfied on this tip. `internal/provision/testdata/plan14-root-reads-chain.tsv:423-425` preserves #1985, follows #2010 and ends at the card's declared seal `52e515ffa25cf50370f1be56f7018fb547075527e92572ffa7c62a457b57911d`.

Main has advanced again. Its chain now has four further entries at lines 425-428, ending with `import-config-env`. Its `internal/provision/plan9_b8_census_test.go:369` calls `importConfigEnvWriteCensusInventory`, which incorporates the intervening regional-store inventory. Preserve those entries and layer this branch over that inventory on integration. Regenerate the affected coverage and seal after main's current chain, including the shared root and host envelopes. The rulings above cover the submitted bytes.

## Stopping rule and recommendation

The repeated JPEG fault family requires Paul's decision before another fix. The published-pin, census-accounting, cleanup, corpus-integrity and documentation families also have remaining findings after round 1's changes. None of those P2s is independently a reason for another review round.

The recommended cut is to retain progressive support with a single progression validator and a guard fixture for a repeated initial scan. Round 3, if Paul selects that approach, should verify that invariant, the changed root and cleanup behaviour, and the regenerated census against the integrated base. The live systemd and performance acceptance items remain at their agreed rollout steps.

**NOT READY**
