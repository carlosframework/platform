# Binary-app JIT opt-in Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos ship --jit` on a binary release makes root start that host's nested binary units (run, generation, sidecar, seed, cmd, tty) with `MemoryDenyWriteExecute=no`. Every other start keeps `yes`.

**Architecture:** `Manifest.JIT` stops being rootfs-only. The CLI and the console ship door carry it for binary releases. At every binary start, instance-control does the following, in order:
- reads the host's owner (registry account and app) once;
- finds the version the start binds (the validated `exe`, or the live link read once);
- reads `jit` from the manifest root staged for that owner's version;
- passes the unit through `jitOwnerGate`, which writes an owner-stamped `50-carlos-jit.conf` or strictly removes it, then reloads, before `systemctl start`;
- checks the effective property after the start.

The same gate runs before every egress `try-restart` of a binary unit. The mount is unchanged.

**Tech Stack:** Go, systemd drop-ins under `/run/systemd/system`, `internal/instancectl`, `internal/release`, `internal/console`, the root `carlos` package.

**Spec:** `docs/superpowers/specs/2026-12-15-binary-jit-design.md` rev 3, "The invariant", rules 1-4. R11 background: `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` §5.11.

**Review history:**
- Plan round 1 (Astra, `ae12d68fc`): NOT READY, 8 P1s, in `CODEX-FINDINGS-BINARY-JIT-PLAN-R1.md`. Paul then ruled spec rev 2, the app boundary.
- Plan round 2 (Astra, `1562cb734`): NOT READY, 4 P1s, in `CODEX-FINDINGS-BINARY-JIT-PLAN-R2.md`. Paul then ruled rev 3, option 1: the owner stamp and its gate.

Plan review is closed. Round 3 of 3 is the whole-branch review after the build (Task 6).

## Execution

- Subagent-driven development with Opus implementers. Tasks 3 and 4 each get their own review (root and termination).
- Task 1's copy review is already running. The strings are in `~/amadan.net/carlos/copy-binary-jit/copy-review/strings.json`, under IDs BJ-C1 to BJ-C4, BJ-C6, BJ-C7 and BJ-C9.
- BJ-C5 (a usage token) and BJ-C8 (log text) are not copy-reviewed.
- A task that needs copy uses the approved text when it lands. Until then it uses the draft and marks it with `// COPY: BJ-Cn`.

## Decisions

1. **The boundary is the app (rev 2).** Jit is granted only for the host's own app, and only from a root-staged binary manifest of that app that declares `jit`. A race inside one app is accepted. There is no pinning and no bind proof.
2. **The owner is read once (rev 3).** `hostOwner(host)` calls `HostApp` once per start. The resulting `jitOwner{Acct, App}` (raw registry values) is passed to `validateStagedExeFor`, to the manifest lookup, to the stamp and to the gate. `ValidateStagedExe`, the exported function claims use, keeps its own read.
3. **Which version a start binds.**
   - With `exe`: `x.Version`, once `validateStagedExeFor` has proven `x.Path` is the owner's `VersionPath`.
   - Without `exe`: one `release.LiveTarget(OptDir, host)`, accepted only when the target equals `VersionPath(OptDir, RouteAccount(owner.Acct), ver, owner.App)` exactly and is an existing regular file opened beneath `<opt>/versions` with no symlink component.
   - The mount stays the link in both cases.
   - Everything else is `jit=false`: absent, relative, foreign or dangling targets, no registry row, a missing, unreadable or rootfs-kind manifest. An unreadable manifest is logged.
4. **One gate, `jitOwnerGate` (rev 3, rule 4).** The drop-in bytes for a binary unit are `JITDropInFor(owner)`: the R11 body plus a `# owner <acct>/<app>` line. The bytes are constant per owner, so an unchanged rewrite is a no-op.
   - `jitOwnerGate(ctx, host, unit, owner, want, stale)` works on binary unit names only. It is the only code that writes or removes a binary unit's drop-in before systemd (re)starts that unit:
     - `wantJIT`: write `JITDropInFor(owner)`.
     - `wantNone`: remove the drop-in.
     - `wantKeep`: keep it only if its bytes are exactly `JITDropInFor(owner)`; anything else (another owner, unstamped, unreadable) is removed.
   - Removal is strict: anything but `ENOENT` is an error.
   - It reloads when a file changed, a reload is owed, or `stale` is set. A failed reload after a change marks the reload owed. The caller refuses on any error.
   - Starts call it with the start's decision (`wantJIT` or `wantNone`).
   - Egress calls `restartGate(ctx, host, unit)`. That function reads the owner fresh and is a no-op when no drop-in exists. It calls `wantKeep` before each `try-restart`.
   - An owner whose account or app holds a newline gets `wantNone`.
5. **The egress contract (rev 3).** When the gate finds a foreign drop-in, egress removes it, reloads, and then try-restarts. Skipping the restart was the alternative; it would leave the revoke owed while the old unit kept the revoked address, and a revoke must close the address. When the gate errors, the restart is skipped, the revoke is kept due and the failure is reported. That is exactly what a failed `try-restart` does today, so egress's contract does not change.
6. **The guard.** `TestBinaryUnitStartsPassTheJITOwnerGate` scans the package's non-test source. Every `Systemctl(..., "start"|"restart"|"try-restart", ...)` call (with or without `--no-block`) must sit in either:
   - a function in `jitGatedStarters`, which must call `jitOwnerGate` or `restartGate` before that call: `handleStart`, `startGen`, `handleSeed`, `startOneShot`, `restartRunning`;
   - or a function in `jitExemptStarters`, with a reason (rootfs, probe, gVisor and claim paths, enumerated in Task 3).

   Fixtures prove the rejections. `bindEgressFence` wires `Egress.RestartGate`, and a test pins that wiring.
7. **Demo box: 403 `demo.ErrPolicy`** for a jit release, before gVisor preparation or any layout, for native run, native generation and gVisor run. Probes never pass the gate.
8. **Lifecycle.** Stops and sweeps leave the drop-in, and the next start goes through the gate. Generation retirement (`removeGenFiles`) removes the per-generation file whether or not the number is reused, and marks the reload owed when it removed one. `genView` requires `MemoryDenyWriteExecute` to match the decision. After a post-start mismatch the reload is marked owed:
   - a generation whose stop is proven loses its files, the drop-in included, through `abandonGen`;
   - an unproven one keeps them;
   - standing units keep the drop-in.
9. **Visible.**
   - Binary start lines: `started <unit> from <version> memory.max=<n>`, plus ` jit` (`jitNote`).
   - Releases: an API `"jit": true` field (omitempty), the `carlos releases` KIND cell, and a console chip.

Out of scope: claim launches (`claimunit_effective` refuses any `MemoryDenyWriteExecute` but yes), `deploy`/`canary --jit`, non-nested `carlos-app@`, rootfs units (unchanged; they have no shared source). The hazard of retirement not stopping the old app's units is filed separately as an amadan discussion.

## Round 2 findings

| # | Disposition |
|---|---|
| P1-1 cross-app reassignment | Fixed by Paul's rev 3, option 1: decisions 2, 4, 5 and 6. Tests: `TestEgressRevokeRestartRemovesAForeignOwnersDropInFirst`, `TestStartPausedAcrossReassignmentStampsTheOwnerItRead`, and the guard. |
| P1-2 gen transcripts, fresh `Server` | Fixed. Every file is under Task 3 Fixtures, and the named tests are in its run. |
| P1-3 post-start fixtures | Fixed. Every file is under Task 4 Fixtures, and the named tests are in its run. |
| P1-4 `..v2` | Fixed. `versionUnder` rejects only `..` and a `../` prefix. `TestLiveTargetAcceptsDotDotVersionsAndRejectsTraversal`, and `..v2` through both start paths. |
| P2-5 dangling target | Fixed in decision 3, with a test that includes the ops mapping. |
| P2-6 tests that could not fail | Fixed. Warmed servers, a single reason to reload, the loaded map rebuilt on reload, positive controls, a probe-started assertion. `TestBinaryManifestJITAbsentMeansNo` is marked as a compatibility test. |
| P2-7 gen mismatch | Fixed. The disagreement is injected after submission; proven and unproven termination are asserted separately. |
| P2-8 guard fixture, manifest test | Fixed. Both are registered and run. |
| P2-9 demo cases | Fixed. Native run, native gen and gVisor run, refused before gVisor preparation. |
| P3-10 wording, scratch dir | Fixed. Decision 8 and Global Constraints. |

## Global Constraints

- Wire shapes are additive: `jit` is omitempty and absent means false. Root decides only from what root staged.
- Only `MemoryDenyWriteExecute` changes. No template changes; `internal/host/units_isolation_test.go` keeps asserting `yes`.
- Never on demo boxes or probes.
- A census card and the Astra branch review are required (Task 6).
- Lean verification: per task, `go test ./<pkg>/ -run '<names>' -count=1` with the names listed. No full suite, no `-race` loops. At most 10 mutation checks, numbered below.
- Leave `GOCACHE` at its default. `internal/instancectl` tests use unix sockets, so run them with the sandbox off. If a socket path is too long, use `TMPDIR=$HOME/.cache/binary-jit-405/t` (create it, remove it afterwards; never `/tmp`).
- `gofmt -l .` clean. `make code-health` passes: `handleAPIShip` (367), `apimode.go` (4104) and `runShip` (23 `log.Fatal`) must not grow.
- Commit subjects under 80 characters. A changed `carlos` flag is documented in `docs/site/cli.md`.

## Review Focus

1. A host reassigned while an old unit runs, then an egress revoke. Task 3, `TestEgressRevokeRestartRemovesAForeignOwnersDropInFirst`.
2. A start paused across a reassignment. Task 3, `TestStartPausedAcrossReassignmentStampsTheOwnerItRead`.
3. A live link that is dangling, foreign, relative or traversing, while a valid jit sibling exists. Task 3, `TestLiveLinkOutsideTheHostsAppGrantsNoJIT`.
4. A drop-in that cannot be removed. Task 3, `TestStartRefusedWhenTheDropInCannotBeRemoved`.
5. Instance-control restarted while systemd holds a stale loaded property and no file changed. Task 4, `TestFirstBinaryStartAfterAControlRestartReloads`.

---

### Task 1: UX pass and copy review (running)

- [ ] **Step 1: UX pass.** Mock the Releases-row chip in a scratch copy of `docs/console-mockup-kit/shell.html`, at 390 px and desktop, light and dark. Pick the chip class from `docs/console-styleguide.md`.
- [ ] **Step 2: Copy review.** Paul edits BJ-C1 to BJ-C4, BJ-C6, BJ-C7 and BJ-C9 in the running review; record the approved text in the deck. The drafts:
  - C1: `--jit` help.
  - C2: `ErrRootfsFieldsOnly` reads "processes and hibernate belong to rootfs releases only".
  - C3: `ErrJITKind` reads "jit belongs to binary and rootfs releases only".
  - C4: the console 409 on a re-ship with a different jit setting.
  - C5: `[--jit]` in the binary usage line (not reviewed).
  - C6: the KIND cell `binary jit` / `rootfs jit`.
  - C7: the chip, `JIT`.
  - C8: the log suffix ` jit` (not reviewed).
  - C9: the `cli.md` paragraph.

### Task 2: Manifest, CLI and console door

**Files:**
- Modify: `internal/release/rootfs.go:58-60,205-212`; `release.go:124-134` (doc comment); `stateless.go` (new `ValidateJIT`, called from `validateManifest`)
- Modify: `cli.go:2589,2640-2660,2715` and the direct-mode manifest; `ship_rootfs.go:85`; `ship_from_release.go:262-284`. The binary meta struct and `shipJIT` move from `apimode.go:5142-5215` into a new `ship_meta.go`, so `apimode.go` shrinks.
- Modify: `internal/console/apicli.go`:
  - `binaryMetaRefusal(meta) *doorRefusal` replaces 2492-2495;
  - `refuseReshipSettings(w, existing, meta, ver) bool` replaces 2711-2725 and adds jit;
  - `addReleaseSettingsEcho(body, m)` covers both success paths and adds `jit`.

  `handleAPIShip` gets shorter.
- Test: new `internal/release/jit_test.go`, `ship_jit_test.go` and `internal/console/apiship_jit_test.go`.
- Fixtures:
  - `internal/release/rootfs_test.go:171,200-210` (`TestValidateManifestRootfsRules`: binary+jit is no longer an error);
  - `ship_rootfs_test.go:116,147-149` (drop the binary `--jit` refusal row; the help becomes C1);
  - `internal/console/apiship_rootfs_test.go:649-661` (processes and hibernate are still a 400).

**Interfaces:** produces `release.ErrJITKind` and `release.ValidateJIT(m *Manifest) error`, which is nil unless `m.JIT` is set and the kind is neither `"binary"` nor rootfs. `shipKindRefusal(kind string, stateless, jit bool) error` takes over `shipStatelessRefusal`'s fatal site, so there is no new fatal.

- [ ] **Step 1: Write the failing tests**

```go
func TestValidateJITKinds(t *testing.T)          // validateManifest directly: binary+jit nil; rootfs+jit nil;
                                                  // static+jit errors.Is ErrJITKind; binary+Hibernate ErrRootfsFieldsOnly
func TestBinaryManifestJITAbsentMeansNo(t *testing.T) // compatibility test (passes before the change): omitempty, old bytes parse
func TestShipJITOnABinaryReleaseSendsIt(t *testing.T) // API meta "jit": true; direct mode stores m.JIT
func TestShipJITRefusedOnStaticAndFromRelease(t *testing.T) // C3; from-release flag conflict naming jit; nothing sent
func TestShipFromReleaseCarriesABinaryReleasesJIT(t *testing.T)
func TestAPIShipBinaryJITIsRecorded(t *testing.T) // stored JIT; body["jit"] on 201 and on the identical re-ship 200
func TestAPIShipStaticJITRefused(t *testing.T)    // 400 C3, nothing stored
func TestAPIShipBinaryReshipWithDifferentJITConflicts(t *testing.T) // 409 C4
```

- [ ] **Step 2: Run them and watch them fail.** Run `go test ./internal/release/ -run 'TestValidateJITKinds' -count=1`, then `go test . -run 'TestShipJIT|TestShipFromReleaseCarriesABinaryReleasesJIT' -count=1`, then `go test ./internal/console/ -run 'TestAPIShip.*JIT' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** `fromReleaseMetaFor` sets `JIT` for every kind.
- [ ] **Step 4: Run the tests.** Run Step 2's commands, then `go test ./internal/release/ -run 'TestValidateManifestRootfsRules|TestBinaryManifestJITAbsentMeansNo' -count=1`, then `go test . -run 'TestShipRootfs|TestShipFromRelease' -count=1`, then `go test ./internal/console/ -run 'TestAPIShip' -count=1`, then `make code-health`. Expected: PASS.
- [ ] **Step 5: Mutation check M1.** Remove the kind test from `binaryMetaRefusal`; `TestAPIShipStaticJITRefused` must fail.
- [ ] **Step 6: Commit.** `release, cli, console: accept jit on binary releases (#405)`

### Task 3: The owner, the decision and the gate

**Files:**
- Create: `internal/instancectl/binaryjit.go`, `jit_owner_guard_test.go`, `testdata/jit_owner_guard/{ungated.go,gatelate.go,unlisted.go}`, `binaryjit_linux_test.go`.
- Modify: `internal/release/versions.go`. `LiveTarget` sits beside `LiveVersion`. `versionUnder` (398-413) rejects only `rel == ".."` or a `../` prefix.
- Modify `internal/instancectl`:
  - `stagedexe.go`: `validateStagedExeFor`, with `validateStagedExe` kept as its wrapper;
  - `server.go`: `handleStart` 1011-1162 (owner, jit and `refuseJIT` before the gen dispatch and gVisor preparation), `handleSeed` 1203-1280;
  - `gen.go`: `startGen` 413-525, `genView` 341-357, `removeGenFiles` 203-240;
  - `cmd.go`: `startOneShot` 50-145;
  - `egress.go`: `RestartGate func(ctx, host, unit string) error` beside `RestartAllowed`, with host threaded through `reach` and `restartRunning` 698-848;
  - `edgefence.go`: `bindEgressFence` 229-250 sets `RestartGate = s.restartGate`;
  - `rootfs.go:81-86`: the `JITDropIn` comment becomes "...every start rewrites or removes it.";
  - `rootfs_removal_guard_test.go`: add `clearBinaryJITDropIn` to `rawRemovalOwners`, and register `testdata/removal_guard/binaryjit.go` in `TestRootfsRemovalGuardFixtures` with the expected diagnostic `removeJITDropIn outside the removal owners`.
- Fixtures:
  - `rootfs_test.go:2203-2204` (the pinned `JITDropIn` text);
  - `server_test.go:154`: `serveOnSocket` warms the service (`jitReloadedOnce = true`); only binaryjit tests build a fresh one;
  - `legacy_claim_cleanup_rev3_test.go:260-269`: an explicitly warmed `Server`, so its no-added-calls check holds;
  - the `genView` show appends `,MemoryDenyWriteExecute`. Update the full-command constants and every answer: `server_gen_test.go:24,31,40-48,85,97-103,123-128,872,893`, `size_identical_test.go:89,133-157`, `demo_policy_test.go:120-140`.

**Interfaces:**
- `func release.LiveTarget(optDir, host string) (target, ver string, err error)`
- `type jitOwner struct{ Acct, App string }`
- `func (s *Server) hostOwner(host string) (jitOwner, error)`
- `func JITDropInFor(o jitOwner) string`
- `func (s *Server) validateStagedExeFor(host string, o jitOwner, x StagedExe) error`
- `func (s *Server) resolveBinaryJIT(o jitOwner, host string, x StagedExe) (version string, jit bool)`
- `type jitWant int` with `wantNone`, `wantJIT` and `wantKeep`
- `func (s *Server) jitOwnerGate(ctx context.Context, host, unit string, o jitOwner, want jitWant, stale bool) (reloaded bool, err error)`
- `func (s *Server) restartGate(ctx context.Context, host, unit string) error`
- `func (s *Server) clearBinaryJITDropIn(unit string) (removed bool, err error)`: strict; refuses rootfs unit names; a removal marks the reload owed.
- `func (s *Server) refuseJIT(w http.ResponseWriter, host, unit string, jit bool) bool`

Per path (native family; for gVisor, `refuseJIT` only):

| Path | Order |
|---|---|
| `/start` run, sidecar, gen | `hostOwner` → `resolveBinaryJIT` → `refuseJIT` (before the gen dispatch and gVisor prep) |
| run, sidecar | `refuseStagedExe` (with the owner) → `refuseStart(ensureHostExeAt)` → gate → tier, egress, start |
| gen | `refuseStagedExe` → `refuseStart(ensureGenExeAt)` → `writeGenDropIn` → `genView` → gate(`stale=!applied`) → `genView` after a reload |
| `/seed`, `/cmd`, `/tty` | `hostOwner` → `refuseStagedExe` → resolve → `refuseJIT` → `refuseStart(ensure…)` → gate → start (cmd and tty under `oneShotLock`) |
| egress `restartRunning` | per unit: `RestartGate(ctx, host, unit)`; on error, no `try-restart`, `keepDue`, reported as failed |

- [ ] **Step 1: List the start sites.** Enumerate every `Systemctl` start, restart and try-restart call site in `internal/instancectl` (`grep -n '"start"\|"restart"\|"try-restart"'`). That list fills `jitGatedStarters` and `jitExemptStarters`, each exemption with its reason.
- [ ] **Step 2: Write the failing tests**

```go
func TestBinaryUnitStartsPassTheJITOwnerGate(t *testing.T) // the guard; fixtures: ungated.go "start without jitOwnerGate",
    // gatelate.go "jitOwnerGate after systemctl start", unlisted.go "start in a function neither gated nor exempt"
func TestBindEgressFenceWiresTheRestartGate(t *testing.T)
func TestEgressRevokeRestartRemovesAForeignOwnersDropInFirst(t *testing.T)
    // sidecar running in the host slice with JITDropInFor(A); HostApp now B; revoke: file gone and "daemon-reload"
    // before "try-restart <sidecar>"; the drop-in is a non-empty dir: no try-restart, revoke kept due, failure reported.
func TestEgressRestartKeepsTheCurrentOwnersDropIn(t *testing.T) // stamped B, host B: no removal, no reload
func TestStartPausedAcrossReassignmentStampsTheOwnerItRead(t *testing.T)
    // HostApp answers A then B: a jit start of A ends with JITDropInFor(A); HostApp called once; a later start
    // of B (non-jit) removes it, and (jit) rewrites it as JITDropInFor(B).
func TestUnstampedOrForeignDropInIsReplacedBeforeStart(t *testing.T) // a planted JITDropIn (rootfs bytes): rewritten, reloaded
func TestBinaryJITStartWritesTheDropInAndANonJITRemovesIt(t *testing.T)
    // run, sidecar, seed, gen, cmd, tty × jit × {exe, live link}, at onStart: bytes == JITDropInFor(owner) iff jit;
    // the mount is today's target.
func TestLiveTargetAcceptsDotDotVersionsAndRejectsTraversal(t *testing.T) // "..v2" → ver "..v2"; "../x" and ".." → ""
func TestDotDotVersionGetsJITThroughBothPaths(t *testing.T)
func TestLiveLinkOutsideTheHostsAppGrantsNoJIT(t *testing.T)
    // a jit manifest is ALSO staged at the host's own app for the same version (so only the equality decides);
    // foreign app or account; relative; dangling with a valid jit sibling; an invalid legacy account → ops path is
    // honoured; an ordinary account with the same app and version is not. Positive control: own target → jit.
func TestUnreadableOrRootfsManifestGrantsNoJIT(t *testing.T)
func TestBinaryJITComesOnlyFromTheStagedManifest(t *testing.T) // q jit=1 on non-jit: none; control: jit manifest: written
func TestReusedHostNeverInheritsAJITDropIn(t *testing.T) // run and gen 7 with planted foreign drop-ins: replaced before start
func TestStartRefusedWhenTheDropInCannotBeRemoved(t *testing.T) // per role: non-empty dir → 502, no "start <unit>"
func TestGenViewMDWEAloneForcesAReload(t *testing.T) // warmed, no file, no debt, tier and slice match, loaded MDWE "no": reload
func TestRemoveGenFilesTakesTheDropInAndOwesAReload(t *testing.T) // warmed (debt-free) server
func TestDemoBoxRefusesAJITBinaryRelease(t *testing.T) // native run, native gen, gVisor run: 403, ctl.joined()=="", no file
func TestBinaryProbeNeverGetsTheJITDropIn(t *testing.T) // asserts the probe unit's start ran; no drop-in for it
func TestClearBinaryJITDropInRefusesRootfsUnits(t *testing.T)
```

- [ ] **Step 3: Run them and watch them fail.** Run `go test ./internal/instancectl/ -run 'TestBinaryUnitStartsPass|TestBindEgressFence|TestEgressRevokeRestart|TestEgressRestartKeeps|TestStartPaused|TestUnstampedOrForeign|TestBinaryJIT|TestDotDot|TestLiveLinkOutside|TestUnreadableOrRootfs|TestReusedHost|TestStartRefusedWhen|TestGenViewMDWE|TestRemoveGenFilesTakes|TestDemoBoxRefusesAJIT|TestBinaryProbe|TestClearBinaryJIT' -count=1`, then `go test ./internal/release/ -run TestLiveTarget -count=1`. Expected: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run the tests.** Run Step 3's commands, then the existing tests this task touches: `-run 'TestRootfsRemovalGuardFixtures|TestRootfsFilesAreRemovedOnlyBehindTheProof|TestRootfsJIT|TestRootfsTTY|TestRootfsDropIn|TestGen|TestSweep|TestStopGen|TestNoSizeColumnIsByteIdenticalToMain|TestRev3|TestDemo|TestTheRunUnit|TestTheSeedUnit|TestSidecarStart|TestEgress|TestValidateStagedExe'`, then `go test ./internal/release/ -run 'TestLiveVersion|TestVersion' -count=1`. Expected: PASS.
- [ ] **Step 6: Mutation checks M2 to M7.** Each must fail the named test; restore after each.
  - M2: make the gate's removal best-effort → `TestStartRefusedWhen…`.
  - M3: drop the `VersionPath` equality → `TestLiveLinkOutside…`.
  - M4: remove `refuseJIT` → `TestDemoBoxRefuses…/gvisor`.
  - M5: compare the drop-in without the owner line → `TestEgressRevokeRestart…`.
  - M6: remove the `RestartGate` call → `TestEgressRevokeRestart…` and the guard.
  - M7: drop MDWE from `genView` → `TestGenViewMDWEAlone…`.
- [ ] **Step 7: Commit.** `instancectl: owner-stamped jit drop-in behind one gate (#405)`

### Task 4: Post-start check, seed, start line

**Files:**
- Modify: `internal/instancectl/binaryjit.go`; `rootfs.go` (`rootfsPlaced` 915-950 uses `checkMDWE`); `server.go` (run and sidecar post-start; `handleSeed` 1233-1280); `gen.go` (`startGen` post-start, log line); `cmd.go` (after the poll finds the invocation)
- Test: `internal/instancectl/binaryjit_linux_test.go`
- Fixtures:
  - The run, sidecar and gen post-start show becomes `binaryPostStartShow`. Answers are `InvocationID=…\nMemoryDenyWriteExecute=yes\n`.
  - The seed's result show appends `,MemoryDenyWriteExecute`. Its pre-start show is `show -p MemoryDenyWriteExecute --value`.
  - cmd and tty add that single-property show.
  - Files: `client_test.go:25-46`; `server_test.go:199-235,275-306,342-374,386-445` (the stale-seed controller answers the pre-start query with `yes`, not the result block); `server_gen_test.go:70-92,420-450`; `hardening_test.go:52-59`; `fleetsize_test.go:54-64`; `legacystart_live_test.go:37-54,65-90,121-134,180-193`; `egress_startpaths_test.go:112-126,194-205,336-363,465-471`; `egress_startpaths_linux_test.go:35-53`; `stagedexe_linux_test.go:103-116,184-193,214-220`; `claimunit_test.go:53-82` (`unitCtl`); `legacy_claim_cleanup_rev3_test.go:135-147,260-269`; `cmd_test.go:32-45,273-299` (`unitModel`); `cmd_stagedexe_linux_test.go:116-187` (`bindRecorder`: the combined sidecar answer and the command's single-property one); `size_identical_test.go:111-157`; `demo_policy_test.go:125-140`.
  - Explicit missing-property and failed-show tests stay as they are.

**Interfaces:**
- `const binaryPostStartShow = "show -p InvocationID,MemoryDenyWriteExecute"`
- `func checkMDWE(unit, got string, jit bool) error`: the existing `rootfsPlaced` message.
- `func (s *Server) binaryPlaced(ctx context.Context, w http.ResponseWriter, host, unit string, jit bool, abandon func(msg string)) (inv string, ok bool)`: on a failed show or a mismatch it marks the reload owed, then calls `abandon`. That is `abandonUnit` with a no-op remove for standing units, and `abandonGen` for a generation.
- `func jitNote(jit bool) string`

Seed: before each `systemctl start` (the first one and the stale-invocation retry), the single-property show must match. A mismatch marks the reload owed and answers 502, after the detached stop and empty-cgroup wait when an invocation exists. A failed or disagreeing final result show gets the same cleanup before its 502.

- [ ] **Step 1: Write the failing tests.** Use a loaded-state model: `fakeCtl.dynamic` answers MDWE from `loaded[unit]`. On each successful `daemon-reload`, `loaded` is rebuilt from disk for every unit, including units whose file or directory has gone.

```go
func TestBinaryJITMismatchStopsTheUnit(t *testing.T)
    // the disagreement is injected only after submission. Run, sidecar, cmd, tty: 502, "stop <unit>", reload owed, drop-in
    // kept. Gen with a proven kill: drop-in removed, owed. Gen with an unproven kill: statusGenUnproven, drop-in kept.
func TestSeedIsCheckedBeforeEachSubmission(t *testing.T) // first; stale-invocation retry; failed final show: stop and wait done
func TestFirstBinaryStartAfterAControlRestartReloads(t *testing.T) // fresh Server, no file change, loaded "no": reload first
func TestFailedReloadThenIdenticalJITRetryReloads(t *testing.T)   // warmed; reload fails → 502; identical retry reloads → 200
func TestStopsAndSweepsLeaveTheDropInAndTheNextStartReDecides(t *testing.T)
func TestBinaryStartLineNamesTheVersionAndJIT(t *testing.T)
```

- [ ] **Step 2: Run them and watch them fail.** Run `go test ./internal/instancectl/ -run 'TestBinaryJITMismatch|TestSeedIsChecked|TestFirstBinaryStart|TestFailedReloadThen|TestStopsAndSweeps|TestBinaryStartLine' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Run Step 2's command, Task 3 Step 5's list, and `-run 'TestClientStart|TestClientSeed|TestFleetSizeRootValidator|TestAKeepAlive|TestTheFence|TestAStuckJoin|TestOtherVerbs|TestEgress|TestDemoOrdinary|TestRev3|TestConcurrentCmdAndSidecar|TestTTY|TestCmd|TestSeed|TestStart|TestHardening|TestClaimUnit|TestNoSizeColumnIsByteIdenticalToMain|TestRootfsRemovalGuardFixtures|TestRootfsFilesAreRemovedOnlyBehindTheProof|TestBinaryUnitStartsPassTheJITOwnerGate'`. Then run `go test ./internal/host/ -run 'TestInstanceTemplatesShareOneNamespace|TestSameUIDAuditIsCoveredByTheTemplates' -count=1`. Expected: PASS.
- [ ] **Step 5: Mutation checks M8 and M9.**
  - M8: skip `binaryPlaced` on run → `TestBinaryJITMismatch…/run`.
  - M9: drop the retry's pre-start check → `TestSeedIsChecked…`.
- [ ] **Step 6: Commit.** `instancectl: check binary units' MDWE after start; log jit (#405)`

### Task 5: Releases show jit; docs

**Files:**
- Modify: `internal/console/view.go:483-515,1184` (`VersionView.JIT`); `apiversion.go:224-228`; `templates/app_releases.html:85-90`.
- Modify `cli.go`:
  - `releaseRow.JIT` (3414-3416);
  - `localReleases` (3436-3470);
  - the API copy at 3508-3510;
  - the KIND cell at 3522-3530 (C6).

  `apiRelease.JIT` moves with `releases()` from `apimode.go:1763-1790` into `releases_api.go`.
- Modify: `docs/site/cli.md`, `### carlos ship` (C9, with the example `carlos ship --app ocr --jit ocr-linux-arm64`). There is no binary runtime page; this section is the binary doc.
- Test: `internal/console/releasesview_test.go`, the console releases-list test, `releases_local_test.go`.

- [ ] **Step 1: Write the failing tests**

```go
func TestAPIReleasesListMarksJIT(t *testing.T)    // "jit": true on a jit row; no key otherwise
func TestReleasesTableMarksJIT(t *testing.T)      // API and direct mode: KIND == C6 for jit, "binary" otherwise
func TestAppReleasesShowsTheJITChip(t *testing.T) // chip shows even when VersionsShowKind is false
```

- [ ] **Step 2: Run them and watch them fail.** Run `go test ./internal/console/ -run 'TestAPIReleasesListMarksJIT|TestAppReleasesShowsTheJITChip' -count=1`, then `go test . -run TestReleasesTableMarksJIT -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Run Step 2's commands, then `go test ./internal/docsite/ -count=1`, then `make code-health`. Expected: PASS.
- [ ] **Step 5: Commit.** `releases, docs: show jit on releases; document ship --jit (#405)`

### Task 6: Census card and branch review brief

**Files:** create `docs/superpowers/notes/census-binary-jit-405-claims.tsv` and `docs/superpowers/plans/CODEX-REVIEW-BRIEF-BINARY-JIT-BRANCH-R3.md`. `census-propose` writes `internal/provision/testdata/plan14-root-reads-binary-jit-405.tsv` and `docs/superpowers/notes/census-proposal-binary-jit-405.md`, and modifies `internal/provision/testdata/plan14-root-reads-chain.tsv`.

- [ ] **Step 1: Print the card.** Run `make census-card`.
- [ ] **Step 2: Write the claims.** Name each added read and write:
  - `hostOwner` reads the registry once;
  - `resolveBinaryJIT` reads the root-written live link and staged manifest, only at the owner's `VersionPath`;
  - `release.LiveTarget` is new, and `versionUnder` changes;
  - `jitOwnerGate` and `clearBinaryJITDropIn` write and remove one file under `DropInDir`;
  - `restartGate` reads the registry and that file;
  - `removeGenFiles` removes the jit file;
  - `genView` adds one property.
- [ ] **Step 3: Propose.** Run `make census-propose NAME=binary-jit-405 CLAIMS=docs/superpowers/notes/census-binary-jit-405-claims.tsv`.
- [ ] **Step 4: Check the census.** Run `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1`. Expected: PASS.
- [ ] **Step 5: Write the branch brief** from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`:
  - **Round 3 of 3**, covering the diff `origin/main..<tip>` and the census card.
  - **History:** `CODEX-FINDINGS-BINARY-JIT-PLAN-R1.md` and `-R2.md`.
  - **Fixed, do not re-argue:** R11; rev 2, the app boundary (a race inside one app is out of scope); rev 3, option 1 (the owner stamp and one gate, covering starts and egress restarts; the retirement hazard is filed separately).
  - **Checks:** the app boundary through the gate and the guard; fail-closed starts and egress restarts; demo boxes and probes; the census units; test and gate completeness.
  - It ends with the round-3 instruction: say whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.
- [ ] **Step 6: Commit and record.** Commit the five files as `census, review: card and branch brief for binary jit (#405)`. Record the verdict on #280.

## Before handing off

- Run once: `go build ./...`, `go vet` on the changed packages, `gofmt -l .`, `make code-health`, `GOOS=darwin go build .` and `GOOS=windows go build .`.
- Rollout (Paul): a box on an older build refuses a binary manifest with `jit` and will not stage it. Roll every box before the console that accepts binary `--jit`, and before anyone ships a binary `--jit` release in direct mode (`carlos ship` straight to the bucket): direct mode writes the manifest without the console, so the console's rollout does not hold it back (Astra branch review R3 P2-8).
- Downgrade prerequisite (Astra branch review R3 P2-8; the hold, R4 P2): an older instance-control has no binary jit gate. On a box that has run this build, the older controller must not start or egress-restart any unit while a binary unit's jit drop-in remains, and the current controller must start or restart nothing from the cleanup until the older binary is in place. Standing binary units keep their drop-ins across a controller restart, so skipping this lets the older controller start or restart a unit with `MemoryDenyWriteExecute=no` without checking whose it is. Use a maintenance window. Before going below v0.63.0, check that all sign-in gates are clear (see [Sign-in gates](../../fleet-runbook.md#sign-in-gates)).

  Let idle instances hibernate before the hold where possible. If the edge restarts with a generation still running and the controller stopped, the edge can no longer prove that the generation stopped. On dev this delayed the edge restart by a minute and left the old process's leases in force. Affected instances can return 503 until the lease expires (up to 15 minutes by default, `internal/lease.LeaseTTL`). Allow for this in the window. Never break a lease to speed up the downgrade.

  Follow these steps in order.

  1. Hold the controller, then stop it. `systemctl mask` does not work here: both units' files are in `/etc/systemd/system`, where mask refuses to replace a unit file, and a `--runtime` mask in `/run/systemd/system` is outranked by `/etc`. Write a hold drop-in for each unit instead, a condition that fails while its own file exists:
     - `/run/systemd/system/carlos-instance-control.socket.d/90-downgrade-hold.conf`: `[Unit]` and `ConditionPathExists=!/run/systemd/system/carlos-instance-control.socket.d/90-downgrade-hold.conf`;
     - `/run/systemd/system/carlos-instance-control.service.d/90-downgrade-hold.conf`: the same, naming its own path.

     Run `systemctl daemon-reload` and check it succeeded. Then run `systemctl stop carlos-instance-control.socket carlos-instance-control.service` and check `systemctl is-active` reports both inactive. A stop is not a failure, so `Restart=on-failure` does not restart the service. With both holds loaded, systemd skips starts from the adopt pass, an apply or an operator. A skipped `systemctl start` can exit 0. Check that both units stay inactive and that `systemctl show <unit> -p ConditionResult` reports `no` after a start attempt on that unit. With the socket stopped, a connection cannot trigger activation. The socket path may still exist and return `ECONNREFUSED`. Each unit needs its own hold, because the service's `Requires=` on a socket skipped by its condition would not stop the service starting. Stopping the service also stops what `BindsTo=` it: demo snapshot disks and demo builds. Instance units, and egress revokes, get no controller until step 5.
  2. Remove every binary unit's jit drop-in: the `/run/systemd/system/<unit>.d/50-carlos-jit.conf` files whose bytes carry a `# owner ` line (`JITDropInFor`). Rootfs units' drop-ins have none and stay. The holds are not jit drop-ins and stay.
  3. Run `systemctl daemon-reload` and check it succeeded.
  4. Install the older binary. Its install asks for a controller restart (`carlos system apply` runs `systemctl restart carlos-instance-control.service`, `restartInstanceControl` in internal/host/systemapply.go), and its arming step starts sockets (`arm`). The holds skip both starts. Before releasing them, verify the installed version, check both units are still inactive and verify that no JIT drop-in still carries a `# owner ` line.
  5. Release the hold: remove both `90-downgrade-hold.conf` files, run `systemctl daemon-reload`, then `systemctl start carlos-instance-control.socket`. The older controller is socket-activated from here.

  After step 5 or the reboot below, check that the socket is active. Once the socket activates the service, get its PID with `systemctl show carlos-instance-control.service -p MainPID --value`. Check `sha256sum /proc/<MainPID>/exe` against the signed release hash. Give the controller time to run its first isolation probe, then wake an asleep non-JIT app and check for a successful response from the expected build. A 503 with `probe fail not yet run` in the edge journal means the probe is still pending. Retry after it runs. If the journal reports `LEASE HELD`, wait for the reported retry time. Verify affected apps before ending the window.

  Alternative to steps 2, 3 and 5: do step 1 (hold and stop), then step 4 (install the older binary), then reboot. The hold must come first here too: without it, the install's own controller restart would start the older controller while the jit drop-ins are still in `/run`, which is exactly what this prerequisite forbids. With it, no controller runs from step 1 until shutdown. The reboot then clears `/run`, taking the jit drop-ins and the holds together, so the first controller to run after it is the older one, on a `/run` that holds no jit drop-in. The holds vanishing at boot is what makes this safe rather than a gap: by then there is nothing left for them to protect, and no step 5 is needed.
- Branch description notes (copy both into the branch description on amadan, under "Rollout"): the forward order above, including direct-mode ships, and the downgrade prerequisite with its five steps (the controller hold first, released only after the older binary is installed) and the reboot alternative (hold, install, reboot; the hold first there too). Also say that binary jit is granted only to a start that names its staged build (spec rule 6). A live-link start runs with the protection on.
