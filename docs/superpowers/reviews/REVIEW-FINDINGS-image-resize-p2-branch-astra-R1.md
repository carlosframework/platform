# Edge image resize plan 2 — Astra whole-branch review, round 1 of 3

Reviewed `origin/main...b60de274bb84fb85c221de274a2b252492e6a805` after fetching origin. The merge base is `4912f51f7`, fetched main is `832af3902`. Static review only. I inspected the committed JPEG markers and the source of the checksum-matched decoder dependency. I ran no builds or tests.

## P1

### P1-1 — A shortened arithmetic JPEG can still produce a cached picture

**Fault family — damaged sources accepted as complete, Tasks 3–4 R1 P1-3 and R3 P1-1.** At `image-helper/src/decode.rs:170-205` SOF10 is progressive. The walk credits each coefficient with the precision declared by the scan header before skipping its data. Lines 78–101 rely on the decoder warning if the scan ends early.

Consider a progressive arithmetic JPEG without restart intervals. All AC bands have arrived and the last scan refines DC from bit 1 to bit 0. If that scan loses its payload but retains its header and EOI, the walk records full DC precision. The decoder supplies zeros at the marker and continues taking refinement decisions for every block. This path can complete without warning even when the missing bits would have changed the picture. The helper can then return `resized` and the edge commits it at `internal/edge/imageserve.go:248-262`.

`image-helper/Cargo.toml:17` and `image-helper/Cargo.lock:922-937` select [turbojpeg-sys 1.2.0](https://static.crates.io/crates/turbojpeg-sys/turbojpeg-sys-1.2.0.crate). Its `build.rs:154-180` leaves [arithmetic decoding enabled](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/CMakeLists.txt#L231-L234). See the bundled [marker handling](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdarith.c#L122-L146) and [DC refinement loop](https://github.com/libjpeg-turbo/libjpeg-turbo/blob/3.1.0/src/jdarith.c#L402-L428).

The six focus rows match their descriptions at `internal/imagehelper/corpus/gen/main.go:76-83` and `internal/imagehelper/testdata/corpus/MANIFEST.tsv:17-23`. The truncated scan lacks EOI. The two early endings interrupt Huffman data at byte 740. The missing-colour files omit two components or their AC scans, and the complete split file has three scans. None exercises arithmetic coding or a DC refinement.

**Fix.** Refuse arithmetic frames before decoding. A narrow allowlist of supported Huffman frame types makes that policy explicit. Add a shortened arithmetic refinement case and a complete Huffman progressive control with a real DC refinement. Check that the damaged case gives 422 and no variant through both edges.

### P1-2 — The socket’s parent fails the root census boundary

**Fault family — root must control every ancestor of a path it resolves for privileged ownership changes.** `internal/host/units/carlos-image.socket:24-27` asks systemd to bind and assign ownership under `/run/carlos/image`. Bootstrap gives `/run/carlos` to the agent (`internal/host/bootstrap.go:46,84-87`), whose unit explicitly keeps it writable (`internal/host/units/carlos-edge.service:70,79`). On socket start, [systemd 257 resolves the socket pathname for its ownership operation](https://github.com/systemd/systemd/blob/v257/src/core/socket.c#L1867-L1886). If the agent changes the parent entry, the fixed string no longer establishes which object root acts on. The census explicitly includes agent-controlled names. This finding concerns root’s path resolution, independently of the accepted flat-tenant connection policy.

**Fix.** Give the socket a dedicated root-controlled parent directly under `/run`, retain agent access to the socket, and hide the new directory in the same tenant views that hide the current path. Update `internal/host/imagearm.go:20` and guard the ancestor ownership and visibility in addition to the directive checks at `internal/host/imageunits_test.go:106-119`.

## P2

### P2-1 — The installer claims omit a read and overstate the currentness check

**Fault family — complete accounting of root inputs.** `docs/superpowers/notes/census-claims-edge-image-resize-2.tsv:2,15-16` describes the bucket and destination but omits the read of an existing executable. On a cache hit root opens it, hashes up to the limit plus one and changes mode on the same descriptor (`internal/host/imageensure.go:61-62,185-188,221-234`). The currentness claim also says nothing is opened or followed. The stats resolve the running executable and the configured install path, and the environment reader opens the file again (`internal/host/imageensure.go:74-93`, `internal/release/versions.go:35-42`, `internal/host/execsandboxfloor.go:20-40`). A slots-only edit leaves the compared boolean unchanged. The final check can also report staleness after publication.

**Fix.** Record the existing-file read, single-link and ownership checks, managed identity and group decision, and fixed systemctl probes in the installer basis. Describe the two stats, opt-directory override, protected environment reopen and precise boolean comparison in the currentness basis. Regenerate the overlay and card.

### P2-2 — A release can pass the helper tests yet never arm

**Fault family — published engine identity.** `internal/imagehelper/contract_test.go:101-130` checks a prefix and agreement between two replies. `internal/edge/image_helper_e2e_test.go:63-71` arms on whatever the binary says. If the file’s compiled version (`image-helper/src/main.rs:23-24`) differs from the Go version but its digest is correctly pinned, these tests pass and production keeps retrying at `internal/host/imagearm.go:102-118`.

**Fix.** For a published platform pin, check the exact engine and file digest against that pin in the real-helper acceptance path. Keep the unpinned development path. Include a mismatch case.

### P2-3 — Empty files silently remove JPEG regression coverage

**Fault family — corpus integrity.** `internal/imagehelper/rules_test.go:19-27` returns success for every zero-length file. `internal/imagehelper/corpus/gen/main_test.go:19-48` compares two generations, then checks only committed names and manifest text. An accidentally emptied `early-second-scan.jpg` therefore passes both checks without reaching the decoder.

**Fix.** Exempt only `empty.bin`, assert that it is empty, and fail any other empty committed fixture even without a helper. Check the focus fixtures’ scan structure independently of encoder-specific bytes.

### P2-4 — The real-helper output checks accept broken results

**Fault family — output correctness.** At `internal/edge/image_helper_e2e_test.go:132-137` only JPEG pixels are examined. `internal/imagehelper/imagehelpertest/check.go:33-53` reads WebP dimensions or searches for AVIF’s `ispe`. A blank or mirrored 80×48 picture passes. At `internal/imagehelper/rules_test.go:272-279` two identical refusals also pass as deterministic output because both bodies are empty.

**Fix.** Decode the delivered WebP and AVIF fixtures with independent test decoders and check the upright quadrants. Require both determinism runs to return resized, the requested type and nonempty bodies before comparing bytes.

### P2-5 — A failed helper can race its own diagnostics

**Fault family — reliable process tests.** `internal/imagehelper/contract_test.go:35-37,52-54,77-80` lets os/exec copy stderr into a bytes.Buffer while the test reads it on a reply error. A helper that logs and closes stdout can leave that copy in progress. `internal/imagehelper/memory_linux_test.go:61-65` does the same on a malformed reply. Waiting in cleanup comes too late.

**Fix.** On a read error, terminate the worker if needed and wait for `gone` before reading stderr, or use a synchronized capture.

### P2-6 — Disarming can leave a staged executable behind

**Fault family — an unasked box retains no helper.** `internal/host/imageensure.go:197-209` makes `carlos-image.next` executable before rename. A power loss there skips deferred removal. If the next boot is disarmed, `off` removes only the final name at lines 157-167. The same stale stage survives a later successful reuse at lines 185-188.

**Fix.** After the group and trusted-directory checks, clean up the known stale stage on disarm and reuse, serialized with installation. Seed the stage in the off and reuse tests and verify that unrelated files are untouched.

### P2-7 — The page promises flagship availability before rollout

**Fault family — published availability.** `docs/site/images.md:8` says Carloku has resizing on. `internal/imagehelper/pin.go:11-15,41-46` currently publishes nothing, and even with R0 complete the release ships dormant. Flagship activation follows dev acceptance (`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md:245-258,282-285`). Until then the example URL can reach the app unchanged (`internal/edge/imageserve.go:67-71`).

**Fix.** Use conditional availability wording in IMG-29 until rollout is confirmed. Update the approved row and page together.

### P2-8 — The signing instructions omit the decoded path requirement

**Fault family — URL signing interoperability.** `docs/site/images.md:12-14,62,85-87,108-113` invites callers to use the path as written and uses it verbatim in both the MAC and URL. For `/media/my%20photo.jpg` the edge verifies the decoded space, so a signature over the escaped text fails. Noncanonical escapes can instead fail the path gate (`internal/imageurl/options.go:52-67,195-208`, `internal/edge/imageserve.go:102-122`).

**Fix.** Explain decoded source path versus raw query in IMG-30 and IMG-34. Sign the decoded path and serialize it canonically for the URL. Add a space or Unicode vector that goes through URL parsing and edge verification as well as both recipes.

### P2-9 — The limits paragraph gives the wrong retry advice

**Fault family — HTTP refusal semantics.** `docs/site/images.md:139-146,156-160` says exceeding a limit gives retryable 503, even for the adjacent size and time limits. A 42-megapixel source returns 422 too-large. An encoded body over 16 MiB returns 422 invalid (`image-helper/src/wire.rs:74-81`, `internal/edge/imageserve.go:248-256,283-291`). Retrying either unchanged will not help. The displayed processor formula is also a configurable default (`internal/imagewire/slots.go:9-16`).

**Fix.** In IMG-38 distinguish busy admission from input, output and transform refusals, label the slot default and align the approved page and answers table.

## P3

### P3-1 — The transform summary reverses the colour and resize steps

**Fault family — maintainability of the colour invariant.** A maintainer following `image-helper/src/transform.rs:1-2` would resize before conversion. Lines 30-40 correctly do the opposite. Update the module summary to put sRGB conversion immediately after decode.

## Census

Verdicts apply to the pinned diff and the dispositions in `internal/provision/testdata/plan14-root-reads-edge-image-resize-2.tsv:16-36`. The seven envelope decisions include the code reached through the changed functions.

### Units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/edge/imagehelper.go:Edge.runImageJob` | APPROVE | Lines 69-104, 139-197 retain the bounded cache read and socket exchange. The engine check precedes reservation. Legacy serving only. |
| `internal/edge/imageserve.go:Edge.makeImage` | APPROVE | Lines 170-175, 200-262 use the armed engine for key and job, meter mismatches and return busy before commit. No additional read. |
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | Lines 526-550, 697-715 retain only slots after a non-demo settings error. The demo refusal, control preservation and group skip remain. |
| `internal/host/claimunit.go:claimUnitContent` | APPROVE | Lines 181-201 confine the integer substitution to the socket. E1/E3 control permissions and retry paths are unchanged. |
| `internal/host/claimunit.go:readClaimUnitSettings` | APPROVE | Lines 76-99, 118-174 use the already-read bytes and CPU count. C/E3/G/J4 validation and retry preparation remain separate. |
| `internal/host/group_maintenance.go:preserveGroupUnits` | APPROVE | Lines 293-328 extend the fixed mask list. Readlink compares with /dev/null without following the target. |
| `internal/host/imagearm.go:armEdgeImageResize` | APPROVE | Lines 62-70, 84-128, 131-174 retain the agent’s opener and checked dial. Retries are cancellable and only the pinned engine arms. |
| `internal/host/systemapply.go:systemApplier.installUnits` | APPROVE | Lines 1613-1622, 1648-1654, 1681-1729 retain permits and managed gating. The staged socket is rendered with live settings through existing reads. |
| `internal/host/units/carlos-edge.service:external` | APPROVE | Lines 18-23 add a static Wants dependency. Existing identity, environment and commands remain intact. The socket has its own ruling below. |
| `internal/host/systemunits.go:ensureSystemUnitsWithGuard` | APPROVE | Lines 99-142, 219-226, 268-288, 301-346 account for embedded and installed socket reads plus the fixed reload probe. Repair remains guarded and does not arm the socket. |
| `internal/host/imageensure.go:imageEnsureCurrent` | REJECT | Lines 74-93 support a legacy freshness check, but the stated no-open/no-follow basis conflicts with the two stats and environment reopen. See P2-1. |
| `internal/host/units/carlos-image-ensure.service:external` | REJECT | Lines 26-41 launch the fixed root command with host.env. Its existing-helper read is missing from the proposed installer basis. See P2-1 and `internal/host/imageensure.go:221-234`. |
| `internal/host/units/carlos-image.socket:external` | REJECT | Lines 24-30 give the right numeric limits but the agent controls an ancestor of the privileged socket path. P1-2 prevents legacy acceptance. |
| `internal/host/units/carlos-image@.service:external` | APPROVE | Lines 31-71 bind the fixed helper read-only, use a dynamic identity, isolate network and IPC, and set memory, CPU, task and whole-group kill limits. No root image decoding. Live enforcement remains an R3 check. |

### Re-pinned envelopes

| Envelope | Verdict | Evidence and reason |
|---|---|---|
| `.` | APPROVE | `system.go:63-73` supplies a signal context and forwards arguments to the fixed box verb. `internal/host/imageensure.go:45-54` refuses arguments. No caller-selected file or command. The installer reads are ruled on under host. |
| `internal/edge` | APPROVE | `imagehelper.go:69-104,120-197`, `imageserve.go:170-175,238-262`, `imagearm.go:40-54`. One immutable arming supplies the key and comparison. Mismatches cannot reserve or commit. |
| `internal/host` | REJECT | `imageensure.go:45-93,125-167,176-234` reaches the group decision, host settings, fixed systemctl verbs, existing-file hash and bounded store fetch. `internal/execsandbox/file_linux.go:15-88` and `internal/release/fetch.go:24-45` enforce ownership and digest. P2-1 leaves the reads incompletely described and P1-2 affects the socket started at line 136. Rendering, masks and agent retries are covered above. |
| `internal/host/units` | REJECT | `carlos-edge.service:23` reaches `carlos-image-ensure.service:30-36` and `carlos-image.socket:24-27`. The listener path fails P1-2 and the installer claim needs P2-1. The worker limits at `carlos-image@.service:31-71` stand. |
| `internal/imagehelper` | APPROVE | `pin.go:11-90` derives names, release URL and object key from constants, two allowed platforms and validated lowercase digests. Empty pins return no helper. No I/O. |
| `internal/imagewire` | APPROVE | `wire.go:72-84,108-134` requires a valid engine on resized replies without relaxing size or status checks. The stub is test support. |
| `internal/managedboot` | APPROVE | `units.go:55-59,94-100,192-205` exempts the installer and listener only. The worker template still receives the admission condition. |

### Record writes and integration

- **APPROVE** `bootstrapWithGroup` re-pin. `internal/provision/edge_image_resize_2_census_test.go:20-33` changes the existing digest only. `internal/host/bootstrap.go:532-542,697-715` adds no record field or writer.
- **APPROVE** `Server.mirrorImageHelper` as `nonrecord / sel:Put`. `internal/provision/edge_image_resize_2_census_test.go:34-36` inventories the one object write. `internal/console/runscmirror.go:18-32` supplies verified sums, `internal/publicrelease/feed.go:122-161,192-206` checks signature, tag and bytes, and `internal/console/imagehelpermirror.go:19-50` checks the digest and concurrent winner. The cut checks each file before creation at `cmd/runsc-assets/main.go:182-225`.
- **APPROVE** the layer against the reviewed merge base at `internal/provision/plan9_b8_census_test.go:369`. Integration with fetched main still requires preserving #1985. Both sides replace line 369 and append at `internal/provision/testdata/plan14-root-reads-chain.tsv:423`. Layer the branch inventory on main’s `hostRetireFenceWriteCensusInventory` (`internal/provision/host_retire_fence_census_test.go:5-11` on main), then regenerate the overlay, including the shared host envelope, and seal after main’s entry. These verdicts cover the reviewed bytes only.

**NOT READY**
