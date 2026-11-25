# Release copy across consoles (#1389 item 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship the exact bytes a staging console tested to a production console: `carlos releases pull` copies a release out of one console, `carlos ship --from-release` ships it into another, and the target console refuses anything whose digests differ from the source's.

**Architecture:** Two read doors on the source console stream the stored manifest and each artifact. The CLI verifies every byte against the manifest on the way down and again before upload. The ship door gains an optional `expect_artifacts` meta field; the console hashes what arrives and stores nothing unless it matches. The target writes and signs its own manifest and pointers; only artifact digests come from the source.

**Tech Stack:** Go, `net/http` mux routes in `internal/console/routedecls.go`, `internal/release` store, `clireg` command tree.

**Spec:** `.superpowers/sdd/2026-11-25-1389/DESIGN.md` (binding). Code map: `.superpowers/sdd/2026-11-25-1389/RESEARCH.md`.

## Global Constraints

- No tenant names in code, tests or docs. Apps are `shop` (source) and `storefront` (target); hosts `example.com`; person `paul@keymail.dev` as the existing fixtures use.
- Locally run only targeted tests: `go test ./internal/console -run 'TestX' -count=1`, `go test . -run 'TestX' -count=1`. Full suites are CI's.
- Must cross-compile: `GOOS=darwin go build . && GOOS=windows go build .` before each commit that touches the root package. No linux-only calls (no `syscall` statx, no `/proc`) in root-package code.
- Tests are deterministic: no `time.Sleep`; wait on channels or fill semaphores directly.
- Production-wired witnesses: every test goes through the real `console.NewServer` routes and the real `runShip` / `runReleasesPull` / `runPromote` entry points (or the real `carlos` binary via `sharedCarlos`). No hand-rolled handlers standing in for the console.
- No new `svcrole`. Both read doors are `svcrole.Allow(svcrole.Publish, svcrole.Deploy)`; persons owner/member reach them as every `kindCLI` door.
- Trust model as DESIGN.md "Trust": the target computes its own digests, writes its own manifest (`built_by`, `built_at`) and signs its own pointers. The source manifest is input only for artifact digests and release settings.
- Wire changes are additive: `expect_artifacts` is optional; a request without it behaves exactly as today.
- New code goes in new files. `apimode.go` is over the file-lines cap; `runShip` must not exceed its `fatal` allowance (23) or 300 code lines. Run `make code-health` before handing off.
- New CLI commands return errors (`rawErr`), never `log.Fatal`.
- User-facing strings below are drafts: plain sentences, no em dashes, lowercase after a full stop as the surrounding CLI does. The controller runs the copy pass; keep each string in one place (a const or one `fmt.Errorf`) so the pass edits one line.
- `parity/parity.tsv` row and `docs/site/cli.md` entry land in the same task as the command (`make parity-doc` after editing the table).

## Review Focus

1. **A target console too old to know `expect_artifacts`** ignores it and stores whatever arrived. The CLI must still fail loudly by comparing the response's `artifacts` with the source manifest. Pinned by `TestCompareShippedArtifacts` (Task 4).
2. **A hostile or odd `File` name in a pulled manifest** (`../x`, `a/b`, `a\b`, `manifest.json`, empty). Pull and ship must refuse it before touching the filesystem. Pinned by `TestValidPulledFile` (Task 3), used by both commands.
3. **An interrupted pull** leaves files but no `manifest.json`. Pulling again into the same dir should finish the job, not fail. Pinned by `TestReleasesPullFinishesAnIncompleteDir` (Task 3).
4. **Target app name differs from source app name.** The copy must work and the target manifest names the target app. Pinned by using `shop` on A and `storefront` on B in the e2e (Task 4).
5. **A forged digest on a version the target already has** must be refused, not answered with the identical-reship 200. Pinned by `TestAPIShipExpectRefusesForgedOnExistingVersion` (Task 2).

---

### Task 1: Console read doors

**Files:**
- Create: `internal/console/apirelease_read.go`
- Modify: `internal/console/routedecls.go` (two entries beside `GET /api/cli/apps/{account}/{app}/releases`, ~line 597)
- Modify: `internal/console/server.go` (new `releaseReads` field; make it where `shipSem` is made, ~line 2044)
- Modify: `internal/console/deploydoors_test.go` (add both patterns to `deployDoors`)
- Test: `internal/console/apirelease_read_test.go`

**Interfaces:**
- Produces (wire):
  - `GET /api/cli/apps/{account}/{app}/releases/{version}/manifest` → 200, `Content-Type: application/json`, body = exact stored bytes of `release.ManifestKey(acct, app, version)`.
  - `GET /api/cli/apps/{account}/{app}/releases/{version}/artifacts/{file}` → 200, `Content-Type: application/octet-stream`, `Content-Length: <manifest size>`, `X-Content-SHA256: <manifest sha256>`, body streamed from `release.ArtifactKey(acct, app, version, file)`.
- Produces (Go): `func (s *Server) handleAPIReleaseManifest(w http.ResponseWriter, r *http.Request)`, `func (s *Server) handleAPIReleaseArtifact(w http.ResponseWriter, r *http.Request)`, `Server.releaseReads chan struct{}` (cap `releaseReadsMax = 4`).

Key logic, both handlers: `s.apiAccountApp(w, r)` first (app binding and 404s as today); `release.ValidVersion(version)` else 400 `invalid version`; `release.GetManifestRaw(ctx, s.cfg.Releases, acct.Sqid, app, version)`: `errors.Is(err, os.ErrNotExist)` → 404 `release not found`, other error → 502 `could not read the release` (log it). Manifest door: 30 s context, write raw bytes.

Artifact door: find the artifact whose `File == r.PathValue("file")` (compare to `File`, not the map key; rootfs is `rootfs.squashfs`), else 404 `file not in this release`. Take a `releaseReads` slot non-blocking; full → `retryAfter(w, 2*time.Second)` and 429 `too many release downloads at once. try again shortly`. Open with `release.OpenObjectStreaming`, set headers, `SetWriteDeadline(now + releaseReadDeadline)` with `const releaseReadDeadline = 75 * time.Minute` (rootfs ship's own bound), `io.Copy(w, io.LimitReader(body, a.Size))`; a short copy is logged only (the CLI's hash check refuses it). Context: `r.Context()` with `releaseReadDeadline`. No audit row (reads, like `GET .../releases`).

- [ ] **Step 1: Write the failing tests** in `apirelease_read_test.go`, all on `deployFixture` (app `hello`, v1 and v2, deploy token `tok`) unless noted. Note: the fixture's existing app name `hello` is fine; new apps are `shop`.
  - `TestAPIReleaseManifestReturnsStoredBytes`: GET `.../bab/hello/releases/v1/manifest` with the deploy token → 200, `application/json`, body `bytes.Equal` to the raw from `release.GetManifestRaw(ctx, fx.rel, "bab", "hello", "v1")`.
  - `TestAPIReleaseArtifactStreamsBytes`: GET `.../v1/artifacts/linux-arm64` → 200, body `"bin v1"`, `Content-Length` `6`, `X-Content-SHA256` = hex sha256 of `"bin v1"`.
  - `TestAPIReleaseArtifactRefusesWhatTheManifestDoesNotName`: table → status: `artifacts/manifest.json` 404; `artifacts/linux-amd64` 404; `artifacts/..%2Fv2%2Flinux-arm64` 404; `releases/v9/manifest` 404; `releases/v9/artifacts/linux-arm64` 404; `releases/..bad/manifest` 400.
  - `TestAPIReleaseReadRoles`: publish token (`NewServicePrincipalScoped(..., svcrole.Publish, nil, ...)`) → 200; operate token → refused (assert the same status `GET .../releases` gives an operate token, read it from that door in the test, do not hard-code); deploy token bound to `other` app on `.../other/releases/v1/manifest` → 404; the person token from `cliToken` → 200.
  - `TestAPIReleaseArtifactRootfs`: `rootfsShipFixture`, ship a rootfs release as `TestAPIShipRootfsHappy` does, GET `.../shop/releases/<v>/artifacts/rootfs.squashfs` → bytes equal to the image; GET `.../artifacts/rootfs-linux-arm64` → 404.
  - `TestAPIReleaseArtifactBusy`: fill `fx.srv.releaseReads` to capacity in the test, GET artifact → 429 with `Retry-After` set; drain one slot, GET → 200.
  - `TestDeployReachesExactlyItsDoors` (existing): add both patterns to `deployDoors` with a comment `// #1389: a pipeline copies a release it may ship.`

- [ ] **Step 2: Run, expect FAIL** `go test ./internal/console -run 'TestAPIRelease(Manifest|Artifact|Read)|TestDeployReachesExactlyItsDoors' -count=1` → 404s / deploy-doors mismatch.
- [ ] **Step 3: Implement** the two handlers, the field, the two `routeDecls` entries (`Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy)`) with a comment naming #1389 and the design path. If `TestParityTableCoversConsoleRoutes` names them, add rows; it is not expected to (no `/api/cli` rows exist today).
- [ ] **Step 4: Run, expect PASS** same command, plus `go test ./internal/console -run 'TestParity|TestDeployIsBoundToItsApp' -count=1`.
- [ ] **Step 5: Commit** `console: read doors for a release's manifest and artifacts` (body names #1389).

---

### Task 2: Ship door honours expected artifact digests

**Files:**
- Create: `internal/console/apiship_expect.go`
- Modify: `internal/console/apicli.go` (`shipMeta` field; two one-line calls in `handleAPIShip`)
- Modify: `internal/console/apiship_rootfs.go` (one call in `shipRootfsParts`)
- Test: `internal/console/apiship_expect_test.go`

**Interfaces:**
- Produces (wire): meta field `expect_artifacts`, object keyed by artifact key (`linux-arm64`…, `site.tar.gz`, `rootfs-linux-arm64`), each `{"sha256": "<64 lowercase hex>", "size": <int>}`.
- Produces (Go):
  - `type shipExpect struct { SHA256 string `json:"sha256"`; Size int64 `json:"size"` }`
  - `shipMeta.ExpectArtifacts map[string]shipExpect `json:"expect_artifacts,omitempty"``
  - `func checkShipExpectShape(kind string, expect map[string]shipExpect, rootfsSize int64) error` — nil when `expect == nil`.
  - `func checkShipExpected(expect map[string]shipExpect, got map[string]release.Artifact) error` — nil when `expect == nil`.

Placement (both before anything is written and before the `release.GetManifest` existing-version short-circuit, so a forged digest on an existing version is refused too):
- `checkShipExpectShape`: in `handleAPIShip` right after the rootfs/non-rootfs `upload.lower(...)` block, before `CheckShipKind`. Refuse with `refuseUnread(w, 400, err.Error())` (no part read yet).
- `checkShipExpected` binary/static: after the part loop's `len(files) == 0` check, before `s.store.AppFlags`; `jsonError(w, 400, err.Error())`.
- `checkShipExpected` rootfs: in `shipRootfsParts` after the trailing `mr.NextPart()` EOF check, against `map[string]release.Artifact{release.RootfsArtifactKey: {SHA256: sum, Size: meta.RootfsSize}}`; the deferred `os.RemoveAll(dir)` already clears the spool.

Rules and strings (`%s` is the artifact key):
- Shape: key must be a valid part name for the kind (`targetRe` for binary, `site.tar.gz` for static, `release.RootfsArtifactKey` for rootfs) else `expect_artifacts names %s, which a %s release cannot carry`; sha256 64 lowercase hex and size > 0 else `expect_artifacts for %s needs a sha256 of 64 hex characters and a size above zero`; more keys than the kind's part cap → the first rule's message for the extra key; rootfs: size must equal `rootfs_size` else `expect_artifacts says %d bytes for rootfs-linux-arm64 but rootfs_size says %d`.
- Match (keys checked in sorted order, first failure wins): expected but not sent → `%s was expected but not sent, so nothing was stored`; sent but not expected → `%s was sent but not expected, so nothing was stored`; differs → `%s does not match the release it was copied from, so nothing was stored`.

- [ ] **Step 1: Write the failing tests** (helpers `postShip`, `metaOf`, `shipPart`, `rootfsShipFixture`, `wantRefusedUnread`, `assertNothingWritten`, `assertScratchEmpty` exist). App `shop` throughout. "Nothing stored" means `release.GetManifest` returns `os.ErrNotExist` AND `fx.rel` has no object at `release.ArtifactKey("bab", "shop", ver, "linux-arm64")`.
  - `TestAPIShipExpectMatchingShips`: binary with correct expect → 201; stored artifact sha256/size equal the expect.
  - `TestAPIShipExpectRefusesForgedDigest`: expect sha256 of other bytes → 400, message contains `does not match the release it was copied from`; nothing stored.
  - `TestAPIShipExpectRefusesMissingAndExtraParts`: expect `linux-arm64`+`linux-amd64`, send only arm64 → 400 `linux-amd64 was expected but not sent`; expect only arm64, send both → 400 `linux-amd64 was sent but not expected`; nothing stored in both.
  - `TestAPIShipExpectRefusesForgedOnExistingVersion`: ship v1 without expect (201), re-ship identical bytes as v1 with a forged expect → 400 (not 200); stored manifest unchanged.
  - `TestAPIShipExpectStatic`: `site.tar.gz` correct → 201; forged → 400, nothing stored.
  - `TestAPIShipExpectRootfs`: correct → 201; forged sha → 400, `assertNothingWritten`, `assertScratchEmpty`; expect size ≠ `rootfs_size` → `wantRefusedUnread` 400 with the rootfs size message.
  - `TestAPIShipExpectMalformed`: table (bad hex, size 0, key `rootfs-linux-arm64` on a binary ship, key `../x`) → 400 with the shape messages, refused before any part is read (use `postShipUnread` byte count as the rootfs tests do).
- [ ] **Step 2: Run, expect FAIL** `go test ./internal/console -run 'TestAPIShipExpect' -count=1`.
- [ ] **Step 3: Implement** the type, field and two functions in `apiship_expect.go`; add the three one-line call sites.
- [ ] **Step 4: Run, expect PASS** `go test ./internal/console -run 'TestAPIShip' -count=1` (the whole ship family, to prove no-expect ships are unchanged).
- [ ] **Step 5: Commit** `console: ship refuses artifacts that differ from expect_artifacts`.

---

### Task 3: `carlos releases pull`

**Files:**
- Create: `release_pull.go`
- Modify: `commands.go` (`releasesCommand` children: `noHint(rawErr("pull", cust, runReleasesPull))`)
- Modify: `parity/parity.tsv` (row after `channels`: `releases-pull	releases	cli-only	releases pull				Copies a shipped release out of a console and checks every file against its digests.`), then `make parity-doc`
- Modify: `docs/site/cli.md` (`#### carlos releases pull` under `### carlos releases`, ~line 1012)
- Create: `release_copy_e2e_test.go` (shared fixture, Task 4 extends it)
- Test: `release_pull_test.go`

**Interfaces:**
- Consumes: Task 1 doors.
- Produces:
  - `func runReleasesPull(args []string) error`
  - `func pullRelease(ctx context.Context, sess *apiSession, a apiAcct, app, version, out string) (*release.Manifest, error)`
  - `func (s *apiSession) releaseManifestRaw(ctx context.Context, a apiAcct, app, version string) ([]byte, error)` (via `s.c.doStream`, body capped at `releaseManifestMaxBytes = 1 << 20`; non-2xx → `apiErrorFromBody`)
  - `func (s *apiSession) pullArtifact(ctx context.Context, a apiAcct, app, version string, art release.Artifact, dst string) error`
  - `func validPulledFile(name string) bool` — non-empty, `name == filepath.Base(name)`, no `/` or `\`, not `.`/`..`, not `manifest.json`, no `.partial` suffix.
  - Test fixture in `release_copy_e2e_test.go`: `type copyConsole struct { url, storeDir string; st *console.Store; rel release.Store; pub ... }` and `func newCopyConsole(t *testing.T, app string) copyConsole` (built as `TestE2ECLIThroughConsole` builds its console, plus `SeedScratchDir: filepath.Join(tmp, "seeds")`; creates `app` in `OpsAccountID` with owner `paul@keymail.dev`); `func (c copyConsole) token(t *testing.T, app string, role svcrole.Role) string` via `NewServicePrincipalScoped(OpsAccountID, "ci-"+role, app, role, []string{"canary", "edge"} for Deploy else nil, nil, ...)`; `func useConsole(t *testing.T, c copyConsole, token string)` sets `CARLOS_CONSOLE` and `CARLOS_SERVICE_TOKEN` with `t.Setenv`.

Behaviour of `pullRelease`, in order: if `<out>/manifest.json` exists → `%s already holds a release. pull into a new or empty directory`; `os.MkdirAll(out, 0o755)`; fetch manifest raw; unmarshal into `release.Manifest`; refuse if `m.Version != version`, no artifacts, any `File` fails `validPulledFile` (`the release names a file %q that cannot be written safely`), or two artifacts share a `File`; pull each artifact in sorted key order; write `manifest.json` last with the exact fetched bytes (`O_CREATE|O_EXCL`, 0o644), so a dir holding `manifest.json` is always complete.

`pullArtifact`: GET door, stream to `dst+".partial"` (`O_CREATE|O_TRUNC`) through `io.LimitReader(body, art.Size+1)` and sha256; mismatch or error → remove the partial, return `%s: got %d bytes with sha256 %s but the release says %d bytes with sha256 %s. the partial file was removed`; success → `os.Rename` over `dst` (overwrites a leftover from an interrupted pull). Context per artifact: `shipRootfsTimeout` for rootfs, `shipTimeout` otherwise.

`runReleasesPull`: flags `appFlag`, `accountFlags`, `consoleOption`, `--out` (required); positional version via `parseInterspersed`; usage `usage: carlos releases pull <version> --app <a> --out <dir> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]`; `resolveMode` nil session → `carlos releases pull reads from a console. set CARLOS_CONSOLE or run carlos login`; prints `pulled %s %s into %s: %d files, every digest matches`.

- [ ] **Step 1: Write the failing tests** (`release_pull_test.go`; each starts `useTempCredentials(t); clearDeploymentEnv(t)`; source is `newCopyConsole(t, "shop")`, seeded with `runShip` under a Publish token, version `v12`, label `fixing modals`):
  - `TestReleasesPullWritesManifestAndArtifacts`: `runReleasesPull([]string{"v12", "--app", "shop", "--out", dir})` with a Deploy token → nil; `dir/manifest.json` bytes equal `release.GetManifestRaw` from A; `dir/linux-arm64` bytes equal the shipped payload; no `*.partial` left.
  - `TestReleasesPullRefusesADirThatHoldsARelease`: pull twice into one dir → second error contains `already holds a release`.
  - `TestReleasesPullFinishesAnIncompleteDir`: pre-write junk at `dir/linux-arm64`, no manifest → pull succeeds, bytes correct.
  - `TestReleasesPullRemovesACorruptDownload`: after the ship, overwrite the artifact object on A's disk (`filepath.Join(a.storeDir, release.ArtifactKey(...))`, same length, one byte flipped) → error contains `the partial file was removed`; neither `linux-arm64`, `linux-arm64.partial` nor `manifest.json` in `dir`.
  - `TestReleasesPullNeedsAConsole`: no console env, bucket env set to a temp dir → error equals the bucket-mode string.
  - `TestValidPulledFile`: table, true for `linux-arm64`, `site.tar.gz`, `rootfs.squashfs`; false for `""`, `.`, `..`, `../x`, `a/b`, `a\b`, `manifest.json`, `linux-arm64.partial`.
- [ ] **Step 2: Run, expect FAIL** `go test . -run 'TestReleasesPull|TestValidPulledFile' -count=1`.
- [ ] **Step 3: Implement** `release_pull.go`, register the leaf, parity row + `make parity-doc`, and the cli.md entry: what it writes, that it checks every file, that the dir can be a CI artifact, one fenced example `carlos releases pull v12 --app shop --out ./release`.
- [ ] **Step 4: Run, expect PASS** same command plus `go test ./internal/docsite ./internal/parity -count=1`; then `GOOS=darwin go build . && GOOS=windows go build .`.
- [ ] **Step 5: Commit** `cli: carlos releases pull copies a release out of a console`.

---

### Task 4: `carlos ship --from-release` and the two-console witness

**Files:**
- Create: `ship_from_release.go`
- Modify: `cli.go` `runShip` (one flag, one branch; no new `log.Fatal`)
- Modify: `docs/site/cli.md` (`--from-release` paragraph under `### carlos ship`)
- Modify: `release_copy_e2e_test.go` (the witness tests)
- Test: `ship_from_release_test.go`

**Interfaces:**
- Consumes: Task 2 wire field; Task 3 `validPulledFile`, `copyConsole`, `newCopyConsole`, `useConsole`, `pullRelease`.
- Produces:
  - `type fromReleaseOpts struct { dir, app, console, acctRaw, acctIDRaw string; programChange bool; messageFlags mutationMessageFlags }` (match the types `accountFlags` returns)
  - `func runShipFromRelease(fs *flag.FlagSet, o fromReleaseOpts) error`
  - `func fromReleaseConflicts(fs *flag.FlagSet) error`
  - `func loadReleaseDir(dir string) (*release.Manifest, map[string]string, error)` (parts: artifact key → local path `dir/File`)
  - `func (s *apiSession) shipFromRelease(ctx context.Context, a apiAcct, app string, m *release.Manifest, parts map[string]string, programChange bool, message string) (apiShipResult, error)`
  - `func compareShippedArtifacts(want map[string]release.Artifact, body []byte) error`

`runShip` change: `fromRelease := fs.String("from-release", "", "a directory written by carlos releases pull. ships its files and settings unchanged")`. Branch right after `checkEnv, err := shipEnvRefusal(...)`, reusing that call's `log.Fatal`:
```go
if err == nil && *fromRelease != "" {
	if err = runShipFromRelease(fs, fromReleaseOpts{...}); err == nil {
		return
	}
}
if err != nil {
	log.Fatal(err)
}
```

`fromReleaseConflicts`: allowed flags are `from-release app account account-id console destination d message no-prompt program-change` (drop any that `runShip`'s FlagSet does not define); the first other flag set (via `fs.Visit`, sorted) → `--from-release ships the release's own settings, so it cannot be combined with --%s`; any positional arg → `--from-release ships the files in its directory, so it takes no file arguments`.

`loadReleaseDir`: read `dir/manifest.json` (missing → `%s has no manifest.json. run carlos releases pull first`); unmarshal; kind must be `binary`, `static` or `rootfs`; each `File` passes `validPulledFile`; hash each file (size + sha256) → mismatch `%s does not match manifest.json, so nothing was shipped`.

`runShipFromRelease`: `fromReleaseConflicts`, then `resolveMode`; nil session → `carlos ship --from-release ships through a console. set CARLOS_CONSOLE or run carlos login`; `loadReleaseDir` BEFORE any request; resolve account/app as `runShipAPI`'s caller does; `resolveMutationMessage`; ship; print `shipped %s %s from %s, every digest matches the source` or on NoOp `already shipped %s %s with identical content, nothing to do`.

`shipFromRelease` meta (one struct, `omitempty` as `apiSession.ship` and `shipRootfs` use): `version` = `m.Version`, `kind`, `label`, `notes`, `message`, `capabilities` (marshal of `m.Capabilities` when non-nil), `program_change` = `m.ProgramChange || programChange`, `swap`, `stateless`, `mail`, `assets` = `m.Assets`; rootfs adds `processes` (marshal of `m.Processes`), `hibernate`, `jit`, `rootfs_size` = `m.Artifacts[release.RootfsArtifactKey].Size`; always `expect_artifacts` from `m.Artifacts`. Parts in sorted key order via `writeFilePart`. Timeout `shipRootfsTimeout` for rootfs else `shipTimeout`. On 200/201: `checkCapabilitiesEcho(m.Capabilities, body)`, `checkStatelessEcho`, `checkMailEcho`, `checkSwapEcho`, then `compareShippedArtifacts(m.Artifacts, body)`; other statuses → `apiErrorFromBody` (so a 409 for different bytes under the same version surfaces as today).

`compareShippedArtifacts`: decode `{"artifacts": {key: {sha256, size}}}`; any key missing, extra or different → `the console stored %s with a different digest than the source release. do not promote this version`.

- [ ] **Step 1: Write the failing tests.**
  `release_copy_e2e_test.go` (A = `newCopyConsole(t, "shop")`, B = `newCopyConsole(t, "storefront")`; ship to A with `runShip` under A's Publish token with `--label "fixing modals" --notes "first cut" --swap hold`; pull with A's Deploy token via `runReleasesPull`):
  - `TestE2EReleaseCopyAcrossConsoles`: `useConsole(B, B Deploy token)`; `runShip([]string{"--from-release", dir, "--app", "storefront"})`; stdout contains `every digest matches the source`; B's `release.GetManifest(..., "storefront", "v12")` has `Artifacts` deep-equal (sha256, size, file) to A's, same label, notes, swap; B's `App == "storefront"`, `BuiltBy` starts `console-api`; `runPromote([]string{"--app", "storefront", "v12", "edge"})` succeeds and `release.Channel(ctx, B.rel, B.pub, release.OpsAccount, "storefront", "edge")` reads `v12` (B's own key signed it); a second `runShip --from-release` prints `already shipped`.
  - `TestE2EReleaseCopyRefusesATamperedFile`: flip one byte in `dir/linux-arm64`; `runShipFromRelease` (direct, to get the error) → error contains `does not match manifest.json`; B has no manifest for `v12` and no object at `release.ArtifactKey(..., "storefront", "v12", "linux-arm64")`.
  - `TestE2EReleaseCopyForgedExpectIsRefusedByTheConsole`: raw multipart POST (built with `mime/multipart` in the test) to B's `/api/cli/apps/bab/storefront/releases` with B's Deploy token: meta `{"version":"v12","kind":"binary","expect_artifacts":{"linux-arm64":{"sha256":<sha of other bytes>,"size":<len>}}}` and the pulled `linux-arm64` → 400; nothing stored on B.
  - `TestE2EReleaseCopyDifferentBytesUnderTheSameVersion`: ship other bytes to B as `v12` first; `runShipFromRelease` → error (409 path); B's `v12` manifest unchanged.
  - `TestE2EReleaseCopyRootfs`: seed A with a rootfs release through `release.ShipSpooled` (manifest with `Kind: release.KindRootfs`, a `web` process, `Hibernate: true`, artifact `rootfs-linux-arm64` → file `rootfs.squashfs` of 4 KiB); pull; ship `--from-release` to B; B's artifacts, processes and hibernate equal A's. If B's rootfs door needs more than `SeedScratchDir` to accept it, stop and report rather than stubbing.
  `ship_from_release_test.go`:
  - `TestShipFromReleaseRefusesOtherFlags`: with `sharedCarlos(t)` run `carlos ship --from-release <dir> --app shop --label x` and `... --app shop ./bin` → non-zero exit, stderr contains the two conflict messages.
  - `TestCompareShippedArtifacts`: table over response bodies: identical → nil; different sha → error; extra key → error; missing key → error; body with no `artifacts` (an old console) → error.
  - `TestLoadReleaseDirRefusesUnsafeNames`: a hand-written `manifest.json` naming `../x` → error before any file is read.
- [ ] **Step 2: Run, expect FAIL** `go test . -run 'TestE2EReleaseCopy|TestShipFromRelease|TestCompareShippedArtifacts|TestLoadReleaseDir' -count=1`.
- [ ] **Step 3: Implement** `ship_from_release.go` and the `runShip` change; cli.md paragraph under `### carlos ship` naming the allowed flags and that a different file stops the ship before upload.
- [ ] **Step 4: Run, expect PASS** same command, plus `go test . -run 'TestE2ECLIThroughConsole' -count=1`, `go test ./internal/docsite -count=1`, cross-compile darwin and windows, `make code-health`.
- [ ] **Step 5: Commit** `cli: carlos ship --from-release ships a pulled release unchanged`.

---

### Task 5: Docs: the CI recipe and the release-once line

**Files:**
- Modify: `docs/site/cli.md` (new `#### Staging tests X, production promotes X` after `#### Deploying one checkout to several places`, ~line 571)
- Modify: `docs/site/stateless-replicas.md` `## Deploys` first sentence

- [ ] **Step 1: Write the recipe.** Two CI jobs, one credential each: job 1 on the staging console (`CARLOS_CONSOLE=https://staging.example.com`, a deploy credential for `shop`) runs `carlos ship`, the tests, then `carlos releases pull v12 --app shop --out release`, and uploads `release/` as a CI artifact; job 2 on production (`CARLOS_CONSOLE=https://carlos.example.com`, its own deploy credential) downloads it and runs `carlos ship --from-release release --app shop` then `carlos promote --app shop v12 edge`. Say: the bytes are identical, each console writes and signs its own manifest, and production refuses a file that differs.
- [ ] **Step 2: Edit stateless-replicas.md** so the first `## Deploys` sentence reads: `A deploy runs the release command once per instance, not once per copy, then switches its copies one box at a time.`
- [ ] **Step 3: Run** `go test ./internal/docsite -count=1` → PASS (fenced verbs and `/docs` links resolve).
- [ ] **Step 4: Commit** `docs: promote a tested release from staging to production`.
