# Edge image resize plan 2 — Astra whole-branch review, round 3 of 3

Reviewed `c243d686cb3389eeb90b0045fe3ded6852c1393c`, matching `origin/edge-image-resize-2` on amadan. The merge base and local `origin/main` are both `f9486915a9930393388ecfd7f2f383ec3a8664b7`. I reviewed the branch against that base and the changes since `c871451e8`, including the intervening merge of main.

Read-only review. I ran no builds or tests and changed no files. I read the relevant upstream libjpeg-turbo 3.1.0 and mozjpeg sources. The JPEG counterexample below follows from the decoder source. I have not executed it.

**One P1 remains.** The new coefficient progression check fixes the round-2 counterexamples. A malformed Huffman AC scan can nevertheless write a coefficient outside its declared spectral band without producing a decoder warning. The census is approved independently of that finding.

## P1

### P1-1 — A damaged progressive AC scan can silently write outside its declared band

**Fault family — damaged sources accepted as complete.** Same as Astra branch R1 P1-1, R2 P1-1 and Tasks 3–4 R1 P1-3 and R3 P1-1. The round budget is exhausted. This finding goes to Paul.

**Problem**

The new progression check validates the coefficient ranges declared in the scan headers. It assumes that the decoder writes only coefficients inside those ranges. libjpeg-turbo's initial progressive AC decoder does not enforce that assumption.

**Evidence**

- `image-helper/src/decode.rs:199-215` checks each coefficient from `Ss` through `Se` against its recorded approximation and updates that range.
- `image-helper/src/decode.rs:217-229` skips the entropy-coded data and accepts a completed set of declared ranges.
- `image-helper/src/decode.rs:88-104` then relies on libjpeg-turbo's return status to reject malformed entropy data.
- In libjpeg-turbo 3.1.0, [jdphuff.c:93-143](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdphuff.c#L93-L143) validates the scan parameters and progression using those same declared ranges.
- In [jdphuff.c:403-426](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdphuff.c#L403-L426), the initial AC decoder tests `k <= Se` at the start of the loop, reads a Huffman symbol, adds its zero run to `k`, and stores a nonzero coefficient at `jpeg_natural_order[k]`. There is no intervening `k <= Se` check or warning.
- [jdhuff.c:248-254](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdhuff.c#L248-L254) accepts all AC symbol values when constructing the Huffman table.
- [jutils.c:45-67](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jutils.c#L45-L67) gives the coefficient mapping. Zigzag positions 1 and 2 correspond to different spatial frequencies.

**Failure scenario**

Consider a progressive JPEG whose DC scan is complete, whose first luminance AC scan covers coefficients 2–63, and whose final luminance AC scan covers coefficient 1 alone. All other components are complete. Each coefficient has exactly one initial transmission, at full precision.

In the last scan, a damaged zero-run symbol can direct a nonzero value to coefficient 2. That coefficient is outside the scan and has already been completed by the preceding scan.

The helper records a valid transmission of coefficient 1. The decoder instead writes coefficient 2, exits the loop and proceeds to the next block. The entropy data can contain exactly the required number of symbols and magnitude bits throughout, so neither the premature-marker check nor the progression warning catches the discrepancy.

This can change the spatial detail across every block. The file contains a structurally invalid scan, yet the helper can return `resized` and `internal/edge/imageserve.go:248-262` can commit the resulting picture.

This is distinct from an undetectable change between two otherwise valid JPEG pictures. The decoded coefficient falls outside the range explicitly authorized by its scan header.

**What the new check gets right**

The per-coefficient approximation rule itself is correct. It distinguishes an unsent coefficient from one already completed at bit zero, where libjpeg-turbo's progression warning does not. It also permits a refinement covering multiple previously separate bands when each has reached the same approximation.

I found no incompatibility introduced by this rule with [libjpeg-turbo's default progression scripts](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jcparam.c#L523-L554) or [mozjpeg's ordinary and maximum-compression scripts](https://github.com/mozilla/mozjpeg/blob/master/jcparam.c#L929-L1000). The additional frame, component and scan-parameter checks performed by the decoder remain effective.

**Recommended decision**

Paul's condition at `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md:368` is still unmet.

The choices under stopping rule 2 are:

1. Refuse progressive JPEGs up front until the decoder can enforce the condition.
2. Remove progressive JPEG support from this rollout.
3. Enforce the spectral-band invariant where entropy symbols become coefficients, using a decoder that reports the violation, with a damaged split-band fixture and a valid control.

I recommend the third if retaining progressive JPEG support is required. Another scan-header check cannot establish where decoded entropy symbols actually write.

This is the final authorized round. No fourth review is implied.

## P2

### P2-1 — A quick successful restart can leave an abandoned fetch indefinitely

**Fault family — an unasked box retains no helper.** Same as Astra R1 P2-6 and R2 P2-3.

**Problem**

The new cleanup correctly identifies old abandoned stages. It provides no guaranteed cleanup opportunity after a stage becomes old enough.

**Evidence**

- `internal/host/imageensure.go:36-39,68` sets a ten-minute minimum age.
- `internal/host/imageensure.go:160-184,206-218` calls the reaper once during disarm or installation.
- `internal/safefile/reap_linux.go:50-74,157-159,169-202` requires both the directory and its data file to be older than the cutoff.
- `internal/host/units/carlos-image-ensure.service:27-34` defines a oneshot with `Restart=on-failure` and a 60-second retry.
- `internal/host/units/carlos-edge.service:19-23` requests the installer at agent start.
- `internal/host/stagingcleanup.go:11-29` does not include `/var/lib/carlos-image`.
- `internal/host/imageensure_test.go:509-563` establishes that a fresh stage survives the pass. It never advances to the later cleanup opportunity.

**Failure scenario**

A fetch is killed after writing its staging file. The installer restarts a minute later, or the machine boots again within ten minutes. The next install or disarm succeeds. The abandoned stage is too young to remove, and the successful oneshot has no further scheduled run.

A box that subsequently stays up without another agent restart retains the file indefinitely. A completely disarmed box can therefore retain a partial or complete helper in a private staging directory.

The file remains non-executable and protected. This is a cleanup defect, separate from the executable installation boundary.

**Fix**

Give stages that survive the age cutoff a guaranteed later cleanup opportunity. A periodic, guarded cleanup of the fixed helper directory would do that. Alternatively, establish exclusive ownership of all installer executions and remove abandoned stages under that exclusion without relying on elapsed age.

Add a test covering an interrupted fetch, an immediate successful recovery and eventual removal without a further installation or agent restart. Preserve the existing checks on ownership, links and unrelated entries.

The repeated fault family should be included in Paul's stopping-rule decision.

### P2-2 — Two repository-generated JPEGs still escape unconditional corpus comparison

**Fault family — corpus integrity.** Same as Astra R1 P2-3 and R2 P2-4.

**Problem**

The new `ownEncoded` list omits two JPEGs that the repository writes itself. One is the large progressive CMYK input used to prove the memory limit.

**Evidence**

- `internal/imagehelper/corpus/gen/main_test.go:68-93,99-108` compares an omitted JPEG only by `jpegShape` when either encoder sentinel differs.
- `internal/imagehelper/corpus/gen/main.go:72,75` generates `cmyk-profile.jpg` and `largest-inks.jpg` without the standard-library JPEG encoder.
- `internal/imagehelper/corpus/gen/jpeg.go:229-237` constructs the large image as 912 by 675 blocks and passes it to `flatJPEG`.
- `internal/imagehelper/corpus/gen/jpeg.go:242-260,346-391` constructs the printing profile and the repository's JPEG stream.
- `internal/imagehelper/corpus/gen/main_test.go:112-139` records marker numbers and scan headers. It discards frame dimensions, profile contents and entropy data.
- `internal/imagehelper/memory_linux_test.go:22-31` expects a successful resize below the memory ceiling without independently checking the source dimensions.

**Failure scenario**

On a Go version whose PNG encoder differs, replacing `largest-inks.jpg` with a much smaller progressive four-component picture having the same marker and scan sequence passes the structural comparison. The memory test can then pass with a substantially easier workload.

Likewise, an altered ICC body in `cmyk-profile.jpg` can retain the same structural description.

The new damaged-JPEG fixtures are covered properly. The remaining omission concerns the other independently encoded inputs.

**Fix**

Add `cmyk-profile.jpg` and `largest-inks.jpg` to `ownEncoded`. Prefer associating the comparison policy with each generator entry so future independently encoded files cannot be omitted from a second list. Also assert the large fixture's expected dimensions in the memory acceptance test.

## P3

### P3-1 — The socket directory comment still describes the old fallback permissions

**Fault family — stale operational guidance.** Related to Fable R2 P3-1 and P3-5.

`internal/host/bootstrap.go:141-145` says systemd would create the directory as 0755 if tmpfiles did not create it. `internal/host/units/carlos-image.socket:10-13,35` now specifies 0750.

Someone diagnosing a box that failed to arm after a tmpfiles failure would find conflicting explanations.

Update the bootstrap comment to describe the root-owned 0750 fallback and its missing group access.

### P3-2 — The damaged-JPEG test still calls the arithmetic fixture progressive

**Fault family — fixture descriptions.** Same as Astra R2 P3-1.

`internal/edge/image_helper_e2e_test.go:190-198` correctly distinguishes the individual refusal mechanisms, but introduces them all as progressive JPEGs.

`internal/imagehelper/corpus/gen/jpeg.go:619-645` describes the replacement arithmetic source as a single-scan frame `0xc9`, which is sequential arithmetic JPEG.

Change the opening description to “JPEGs damaged in ways the corpus names.” The detailed explanations can remain.

### P3-3 — The installer claim understates the oversized-object read by one byte

**Fault family — census precision.** Related to Astra R2 P2-2.

`docs/superpowers/notes/census-claims-edge-image-resize-2.tsv:2,16` and the installer basis at `internal/provision/testdata/plan14-root-reads-edge-image-resize-2.tsv:52` say `FetchToFile` reads at most 64 MiB.

`internal/release/fetch.go:17-19,30-38` reads up to the limit plus one byte to distinguish oversized objects.

The accepted size limit is correct. The extra byte introduces no additional source or authority, so this wording does not prevent census approval.

At the next census regeneration, describe the fetch as accepting at most 64 MiB and reading at most 64 MiB plus one byte.

## Round-2 dispositions

### Astra

| Finding | Disposition | Evidence |
|---|---|---|
| P1-1 — repeated initial DC scan | **RESOLVED** | `image-helper/src/decode.rs:197-215,229` distinguishes unsent from completed coefficients and requires one-bit refinements. `internal/imagehelper/corpus/gen/jpeg.go:562-617` and `internal/edge/image_helper_e2e_test.go:199-205` cover the repeated DC and AC declarations. R3 P1-1 concerns a separate discrepancy between declared and decoded ranges. |
| P2-1 — acceptance of an unpinned file | **RESOLVED** | `internal/imagehelper/imagehelpertest/pin.go:26-59` selects the running platform, requires its digest and engine where published, and logs an explicit development substitution. `check_test.go:32-49` covers both unknown and other-platform digests. Both acceptance callers supply the platform at `internal/imagehelper/contract_test.go:211-218` and `internal/edge/image_helper_e2e_test.go:66-74`. |
| P2-2 — missing deployment-store reads | **RESOLVED** | Claims lines 2 and 16 and overlay line 52 now name S3, the directory-backed store and the fleet door, including their different file checks. The new enumeration is also disclosed. See P3-3 for a size-bound wording correction. |
| P2-3 — abandoned writer stage | **PARTLY** | `internal/host/imageensure.go:167-184,212-218` reaps eligible stages on both paths. A successful recovery inside the age threshold can still leave one indefinitely. R3 P2-1. |
| P2-4 — corpus comparison disabled by encoder drift | **PARTLY** | `internal/imagehelper/corpus/gen/main_test.go:81-139,149-222` restores independent protection for the focus JPEGs and verifies the committed cuts. Two independently generated JPEGs remain outside the unconditional list. R3 P2-2. |
| P2-5 — literal percent and JavaScript path domain | **RESOLVED** | `docs/site/images.md:14,62,87-89,113-122` now excludes literal percent and describes UTF-8 byte encoding. The recipes agree for the documented string domain. The edge's broader byte-path acceptance remains unchanged at `internal/imageurl/options.go:195-208`. |
| P2-6 — retry guarantees | **RESOLVED** | `docs/site/images.md:157-159,172-173` distinguishes fixed size limits from a timeout, gives several causes of busy, and advises waiting without guaranteeing recovery. This agrees with `internal/edge/imagehelper.go:89-104,150-179` and `internal/edge/imageserve.go:207-256`. |
| P3-1 — damaged-JPEG test descriptions | **PARTLY** | `internal/edge/image_helper_e2e_test.go:190-198` now explains the refusal mechanisms correctly. Its opening description still groups the sequential arithmetic fixture with progressive files. R3 P3-2. |

### Fable

| Finding | Disposition | Evidence |
|---|---|---|
| P2-1 — arithmetic fixtures might pass with the frame check removed | **RESOLVED** | `internal/imagehelper/corpus/gen/jpeg.go:619-645` embeds a genuine arithmetic-coded source and cuts its scan. `main.go:83-84` retains the other proven witness. The plan's review log at lines 434-435 records the negative-control runs and replacement of the ineffective fixture. I relied on those recorded runs and verified the generator and refusal path by inspection. |
| P3-1 — socket directory fallback | **RESOLVED** | `internal/host/units/carlos-image.socket:31-38` adds `DirectoryMode=0750`. The intended accessible directory remains the tmpfiles declaration at `bootstrap.go:145`. |
| P3-2 — signing vector coverage | **RESOLVED** | `internal/imageurl/testdata/sign-vectors.json:65-71` exercises the characters that distinguish JavaScript's built-in escaping from Go's path escaping. `internal/docsite/images_recipe_test.go:24-31,158-188` compares the actual recipe against the Go-derived URL. Node availability on the CI runner remains unverified, and the test still skips when Node is absent. |
| P3-3 — literal percent and ASCII letters | **RESOLVED** | `docs/site/images.md:14` now states both restrictions. |
| P3-4 — silent unpinned replacement | **RESOLVED** | `internal/imagehelper/imagehelpertest/pin.go:32-36,50-59` fails an ordinary substitution and logs an explicitly permitted development one. |
| P3-5 — stale decoder and plan wording | **RESOLVED** | `image-helper/src/decode.rs:78-82,156-160` distinguishes Huffman and arithmetic decoding. The plan at line 188 names `/run/carlos-image/helper.sock`. The separate stale bootstrap comment is R3 P3-1. |

### Acceptance coverage

The distinction between the Go gate and real-helper acceptance remains important. `internal/imagehelper/imagehelpertest/socket.go:23-31` skips when `CARLOS_IMAGE_HELPER` is unset. `image-helper/build.sh:8-19` now describes this accurately.

The plan records real-helper runs on Linux. I did not independently repeat them or infer their result from ordinary CI.

## Census

**All 28 units and eight envelopes are approved at `c243d686cb3389eeb90b0045fe3ded6852c1393c`.** The record-write layer is also approved.

The card's existing and new dispositions correspond to `internal/provision/testdata/plan14-root-reads-edge-image-resize-2.tsv:28-55`, with the eight coverage entries at lines 56-63.

The installer now accounts for the previously omitted deployment-store alternatives and the directory listing introduced by stage cleanup. The remaining cleanup finding concerns when cleanup occurs. It does not establish a new source of privileged input.

### Existing units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/edge/imagehelper.go:Edge.runImageJob` | APPROVE | Lines 69-104 and 120-197 preserve the bounded cache-source read, deadline and worker cleanup. The engine comparison at 170 precedes reservation at 179. Existing legacy disposition holds. |
| `internal/edge/imageserve.go:Edge.makeImage` | APPROVE | Lines 202-262 pass the armed engine and meter a completed mismatched job. Busy returns before commit. No additional privileged input. |
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | Lines 531-548 and 702-720 preserve only the independently parsed slot count on ordinary settings failure. Demo refusal, control preservation and automatic-unit group exclusion remain. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | Lines 141-145 add the literal root-owned 0750 directory under `/run`, with group search for `carlos`. No caller-controlled name or new file contents. A,C,G,J4 disposition preserved. |
| `internal/host/claimunit.go:claimUnitContent` | APPROVE | Lines 181-200 confine substitution to the fixed socket unit and a decimal integer with minimum one. Existing E1/E3 rendering and permissions remain separate. |
| `internal/host/claimunit.go:readClaimUnitSettings` | APPROVE | Lines 76-111 and 118-174 derive the independent slot setting from the host environment bytes already read. The strict refusal path for controlled settings remains effective. C,E3,G,J4 disposition preserved. |
| `internal/host/claimunit_template.go:const claimBoundTemplate` | APPROVE | Line 35 adds an optional inaccessible directory. E2 executable sources, mounts and write permissions remain unchanged. |
| `internal/host/demo_units/demo.conf:external` | APPROVE | Line 10 preserves the existing replacement list and inserts the helper socket directory. No readable bind, command or identity added. |
| `internal/host/group_maintenance.go:preserveGroupUnits` | APPROVE | Lines 289-328 add the installer to the fixed automatic-unit list used for filtering and masking. The existing `/dev/null` comparison and mask procedure apply. |
| `internal/host/imagearm.go:armEdgeImageResize` | APPROVE | Lines 19-35,62-70,84-143 and 149-174 use the fixed socket, platform pin, checked dial, engine comparison and cancellable retry. The agent's existing key-opening path is unchanged. |
| `internal/host/systemapply.go:systemApplier.installUnits` | APPROVE | Lines 1648-1654 and 1681-1729 preserve managed admission and group filtering. The staged socket passes through the existing unit read and durable write using live settings. |
| `internal/host/units/carlos-dbread@.service:external` | APPROVE | Line 28 adds only the optional helper-directory exclusion. Existing executable and bind sources remain. |
| `internal/host/units/carlos-demo-build@.service:external` | APPROVE | Line 37 extends the inaccessible paths and retains the private runtime filesystem and other restrictions. |
| `internal/host/units/carlos-edge.service:external` | APPROVE | Lines 19-23 add a fixed installer dependency. Lines 70-79 retain the agent identity, capabilities and writable paths. The installer is assessed separately below. |
| `internal/host/units/carlos-inference-litestream.service:external` | APPROVE | Line 75 hides the helper directory without changing the existing credentials binding or execution authority. |
| `internal/host/units/carlos-inference.service:external` | APPROVE | Line 72 adds the optional exclusion alone. The gateway gains no new read or write authority. |
| `internal/host/units/carlos-instance-cmd@.service:external` | APPROVE | Line 96 extends the command instance's inaccessible paths. Existing launch and termination inputs remain. |
| `internal/host/units/carlos-instance-gen@.service:external` | APPROVE | Line 87 adds the socket exclusion without changing executable bindings or the generator's commands. |
| `internal/host/units/carlos-instance-probe.service:external` | APPROVE | Line 73 adds the matching exclusion to the probe namespace. No additional bind or executable source. |
| `internal/host/units/carlos-instance-seed@.service:external` | APPROVE | Line 102 adds the exclusion while preserving the previous seed paths and commands. |
| `internal/host/units/carlos-instance-sidecar@.service:external` | APPROVE | Line 111 adds only the inaccessible directory. Launch, termination and storage inputs are unchanged. |
| `internal/host/units/carlos-instance-tty@.service:external` | APPROVE | Line 99 hides the helper directory. The tty socket and executable bindings remain unchanged. |
| `internal/host/units/carlos-instance@.service:external` | APPROVE | Line 111 retains every previous hidden tree and adds the socket directory. The instance's writable paths and privileged stop remain unchanged. |
| `internal/host/systemunits.go:ensureSystemUnitsWithGuard` | APPROVE | Lines 99-160,219-226,268-288 and 301-346 account for the two additional reads and fixed `NeedDaemonReload` probe. Group permission and managed gating precede publication. The socket and installer do not enter the ordinary enable list. |

### New units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/imageensure.go:imageEnsureCurrent` | APPROVE | Lines 80-100 compare the running and installed executables using the two disclosed following stats, then reopen the host environment and compare the armed decision. `internal/release/versions.go:35-42`, `internal/host/execsandboxfloor.go:20-40` and `internal/host/sandboxenv_linux.go:14-32` establish the stated inputs. Frozen accepted-legacy is appropriate. |
| `internal/host/units/carlos-image-ensure.service:external` | APPROVE | Lines 21-41 launch the fixed root command with the declared environment, limits, restrictions and retry. `internal/host/imageensure.go:50-73,135-184,206-265` accounts for the group decision, directory checks, stage enumeration, existing executable, replacement and fixed socket operations. Claims lines 2 and 16 and overlay line 52 now describe all three store alternatives. Frozen accepted-legacy is appropriate. |
| `internal/host/units/carlos-image.socket:external` | APPROVE | Lines 30-38 bind the fixed socket in root's directory, set `carlos` ownership, mode 0600, fallback directory mode 0750, accepted connections and the rendered maximum. `bootstrap.go:145` and `imagearm.go:20` agree on the parent. Frozen accepted-legacy is appropriate. |
| `internal/host/units/carlos-image@.service:external` | APPROVE | Lines 31-71 run the fixed helper as a dynamic user, bind its executable read-only, isolate network and IPC, hide the helper socket, cover temporary writable trees and impose memory, CPU, task, runtime and whole-group termination limits. Frozen accepted-legacy is appropriate. |

### Installer and cleanup cross-check

The following paths support the installer approval.

| Boundary | Evidence and decision |
|---|---|
| Root configuration | `internal/host/execsandboxfloor.go:20-40` and `sandboxenv_linux.go:14-32` retain the fixed host environment, no-follow regular-file check and bounded read. |
| Group decision | `internal/host/group_maintenance.go:75-81`, `rootmanaged.go:29-48` and `imageensure.go:135-139` retain the positive managed-identity decision and group-marker refusal before installer mutation. |
| Installed file | `internal/execsandbox/file_linux.go:15-88` checks directory components and file metadata. `imageensure.go:252-265` hashes and changes mode using the same opened descriptor. |
| Abandoned stages | `internal/host/imageensure.go:167-184,209-215` calls the reaper only after the trusted-directory check. `internal/safefile/reap_linux.go:40-92,169-219` restricts enumeration to direct children and checks stage ownership, mode, age, names, data-file type, link count and inode identity before removal. |
| Deployment-store selection | `internal/host/agent.go:5505-5526,5539-5547` selects S3, the configured directory or the fleet door. `fleetidentity.go:56-98` supplies the validated fleet identity. All alternatives are now disclosed. |
| Directory-backed object | `internal/release/store.go:568-577,634-650` and `internal/safefile/file_linux.go:15-41,52-96` establish the local object read. The claim correctly distinguishes these checks from the installed executable's root-ownership requirement. |
| Fleet-door object | `internal/fleetapi/fleetapi.go:166-190` supplies the streaming read. The key shape is covered by `internal/edge/storedoor.go:793-803`. |
| Installation | `internal/release/fetch.go:24-44`, `internal/safefile/file_linux.go:145-198` and `internal/host/imageensure.go:220-245` enforce the bounded digest check before publishing the replacement, followed by the currentness check, rename and directory sync. |

The age-based cleanup gap in P2-1 leaves a protected file behind in one recovery sequence. It does not weaken any of the directory, identity or digest checks recorded above.

### Re-pinned envelopes

| Envelope | Verdict | Evidence and reason |
|---|---|---|
| `.` | APPROVE | `system.go:63-73` registers the fixed box verb and supplies a signal-aware context. `internal/host/imageensure.go:50-57` refuses arguments. No caller-supplied path or systemctl verb is introduced. |
| `internal/edge` | APPROVE | `imagehelper.go:69-104,120-197` and `imageserve.go:202-262` enforce the armed engine before reservation and commit. The JPEG correctness finding does not change this root-read disposition. |
| `internal/host` | APPROVE | `imageensure.go:50-100,135-265`, `imagearm.go:62-143`, the rendering, group and repair paths above, and the installer cross-check account for the changed functions and their inputs. The previous missing-store rejection is closed. |
| `internal/host/demo_units` | APPROVE | `demo.conf:10` is the sole changed content. It extends an existing exclusion and introduces no privileged input. |
| `internal/host/units` | APPROVE | `carlos-image-ensure.service:21-41`, `carlos-image.socket:30-38`, `carlos-image@.service:31-71`, the edge dependency and the individual namespace changes above have complete input coverage. The installer basis now includes the store alternatives and staging enumeration. |
| `internal/imagehelper` | APPROVE | `pin.go:11-90` derives the supported platforms, expected engine, asset names and object keys from build constants and validated digests. Empty pins return no helper. No I/O is added by the production package. |
| `internal/imagewire` | APPROVE | `wire.go:72-84,108-134` requires a valid engine on resized replies while preserving the status and body checks. The stub changes are test support. |
| `internal/managedboot` | APPROVE | `units.go:55-59,94-100,185-210` classifies the socket and installer as maintenance. The worker template remains subject to managed workload admission. |

### Record-write layer

| Entry | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | `internal/provision/edge_image_resize_2_census_test.go:24-34` changes the digest only. `bootstrap.go:537-546,702-720` preserves the independent slot count and uses the existing unit writer. No record field or writer added. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | Inventory line 27 and `bootstrap.go:141-145` re-pin a fixed runtime-directory declaration. Existing record classification and kinds remain appropriate. |
| `internal/host/claimunit_template.go:const claimBoundTemplate` | APPROVE | Inventory line 28 and `claimunit_template.go:35` re-pin a namespace exclusion. No record change. |
| `internal/console/imagehelpermirror.go:Server.mirrorImageHelper` | APPROVE | Inventory lines 39-41 classify the immutable artifact write as `nonrecord / sel:Put`. `imagehelpermirror.go:19-50` checks the release digest and rechecks a concurrent winner. `runscmirror.go:18-32` obtains and shares the release checksum manifest. The object contains the helper artifact, with no record fields. |
| Inventory composition | APPROVE | `edge_image_resize_2_census_test.go:23-42` copies `importConfigEnvWriteCensusInventory`, re-pins exactly the three named existing entries, refuses an absent entry and appends the single nonrecord write. `plan9_b8_census_test.go:369` invokes the resulting inventory. |

### Integration with main and seal

`internal/provision/testdata/plan14-root-reads-chain.tsv:428-430` preserves both `import-config-env` and the intervening `outcome-loops` entry. Both carry the same incoming seal. The new overlay then advances the chain as stated on the card.

| Seal | Value |
|---|---|
| Incoming | `e345d8a77865accfdebdd14e72591198a90ec16c912c9af92295d477a0078b5c` |
| Proposed | `34a8ae6d6ea7a4f08cc1e6151a8806a29e9f3653f461c461dfe6d61ca469aaf6` |

The inventory composition and chain ordering agree with the reviewed main. This is a source-review approval. I did not execute the census tests or independently regenerate the seal.

## Stopping rule and recommendation

Round 2 established that a repeated initial scan could overwrite a completed coefficient. Round 3 establishes that a legal sequence of scan headers can conceal an entropy-coded write outside a declared coefficient range.

The progression change resolves its intended finding. The broader damaged-JPEG condition remains open. The repeated cleanup and corpus-integrity families also have residual P2 findings.

The three authorized rounds are spent. I recommend holding the merge for Paul's decision on the JPEG acceptance boundary. The census approvals above stand for the reviewed tip. Any further change to a covered root input requires the corresponding census assessment under the existing rules.

**NOT READY**
