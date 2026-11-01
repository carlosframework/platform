# Durability step 3a implementation plan: the publish classifier and sealed escrow

**Status: rev 3.1, Astra R3 final: one P1 fixed within Paul's ruling, P2s fixed; no round 4; ready to build once the design branch merges.**

Rev 3, 2026-10-31. Astra round 1 (against cdeccd08) was NOT READY: 8 P1, 2 P2 (`CODEX-PLAN-DURABILITY-3A-R1.md`). Round 2 (against 5f4aa7a5) was NOT READY: R1's P1-4 and P1-8 recurred, which is stopping rule 2, plus one new P1 and two P2s (`CODEX-PLAN-DURABILITY-3A-R2.md`). Paul ruled on both recurring families on 2026-10-31 (below). Round 3 (against 14cfdaeb, `CODEX-PLAN-DURABILITY-3A-R3.md`) was NOT READY on one P1, fixed in rev 3.1 within Paul's one-lock ruling, and four P2s, fixed. The tables at the end map every finding of the three rounds.

### Paul's rulings, 2026-10-31 (stopping rule 2)

- **Rollback (family: sealed cutover must exclude every plaintext publisher).** No downgrade latch, no `release.SealedFloor`, no console downgrade check, no root-side change: rollback works as today. The invariant is enforced in one place, at the only new reader: the off-account copier (§5.5, step 7) refuses to copy any raw secret item (`<host>.env`, `instance.key`, `report.token`, `<host>.config.env`, sidecar envs). 3a delivers the predicate it uses, `pubclass.IsRawSecretItem`, and a detector that alerts when a manifest gains a raw secret item after sealing, so a rolled-back box is noticed. The parked-path refusals stay.
- **Fleet key (family: a sealing key must stay available for every ciphertext it protects).** One lock: creating an instance takes the same account lock as fleet secrets-key replacement, whether `PlanCatalog` is set or nil. The conservative membership refusal stays. Rev 3.1 applies the same lock to lifetime recovery, which also creates instance records (Astra R3 finding 1), within Paul's 2026-10-31 one-lock ruling.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** No release from 3a on writes `<host>.env`, `instance.key` or `report.token` to the bucket unsealed, born-HA hosts included (#477), a box rolled back to an older release that does is reported, and a box that has lost an instance's env file puts the sealed copy back instead of minting new secrets.

**Architecture:** One classifier in a leaf package under `internal/layout` decides what a publication may carry, and hands out the only value that can stage a sealed item. `hostfiles` gains sealed platform items (an `appconfig` v2 envelope plus a keyed digest of the plaintext). Region HA's publisher switches to them. Every other activator host gets an escrow publication at the same place (`<hibernate prefix>/files/0/`), published from the launch's one capture of the env and by a 30 s round-robin sweep. No release from 3a on writes a raw secret: the parked claim and moves paths refuse before their first write. A box rolled back to an older release could write one again; a detector on every newer box that reads the manifest alerts, and the copier never copies one (Paul's ruling).

**Tech Stack:** Go 1.26, `internal/hostfiles`, `internal/appconfig` (P-256 ECDH, AES-GCM, `golang.org/x/crypto/hkdf`), `golang.org/x/tools/go/packages` for the guards.

**Spec:** `docs/superpowers/specs/2026-10-23-durability-design.md` rev 4.2 (8895c85d): §3.1 items 7, 9, 16; §5.3; §5.4 (first two bullets); §6 step 3; §7; §9 rows "Files publication and `.env` escrow"; §10; §11. Issue #477.

### This is plan 3a of two

§6 step 3 is one slice in the spec. It has two halves that share no code: the instance half (classifier, sealing, escrow) and the box half (host-env fixed mode, box secrets, fence, `restore-box`, rehearsal). This plan is the instance half, written in full. The box half needs it: a rebuilt box whose instances mint fresh secrets has not been restored, so the rehearsal is only meaningful once 3a is live.

**3a stops new raw writes and nothing more.** Raw secret objects already in the bucket (dev's two born-HA hosts; flagship has none) stay where they are, still readable by the manifest versions retained for the restore window. #477 stays open until they are gone.

**Plan 3b (outline).** `carlos system host-env write|seed --fixed <ref>`: fixed mode stamps the box's own reference instead of `group` (`internal/hostenv/hostenv.go:335`), reads `/carlos/<deployment>/box/<ref>/*` with a fixed-mode allowlist (`CARLOS_TUNNEL_HOST`, `CARLOS_FLEET`, address overrides, data, opt and deployment directories, relay settings), and both modes drop `CARLOS_HOST_CLAIM*` from `Required` (`hostenv.go:36-48`) and make `CARLOS_REGION_HA` optional. Sealed box secrets at `control/box-secrets/<ref>/<name>.sealed` (alert webhook, heartbeat URL only), sealed to the deployment key, with an operator verb to set them. `carlos system fence <old ref> [--manual "<what>"]` and `fence retire`: the record `control/fences/<old ref>.json` (`{ref, iid, kind, evidence, by, at}`); the AWS adapter (`internal/fence/awsfence.go`, through `internal/rootaws`) puts the inline `carlos-fence` deny-all on the old instance role conditioned on `ec2:SourceInstanceARN`, records a `SimulatePrincipalPolicy` `explicitDeny`, and stops the instance when its region answers. A minimal `carlos system restore-box --from <old ref>` for fixed boxes: refuses a group box, a missing fence and the old reference; masks `carlos-edge` and the snapshot publisher; restores host.env (fixed mode), box secrets, the registry from its snapshot (platform box) or box-wide replica (fleet box), and the members the box replicates today; then unmasks and starts the edge, and hibernating instances bring their sealed env back on first wake through 3a. The rehearsal launches a throwaway dev fixed box (account 640012953448, profile `kass`, the root-runner pattern: SSM agent in user-data, always terminated), puts two instances on it, fences it, and restores it onto a second throwaway instance, timed. Neither touches `carlos-dev-*` boxes in service. **Outside both plans:** an operator-run, restartable migration removes the historical raw secret objects once every manifest version naming them has aged out of the retained restore window (7 days of noncurrent versions in the data buckets), after checking that each host's current manifest holds verified sealed replacements. It closes #477. 3b is written once 3a merges (stopping rule 4).

**Readiness checklist for step 7.** The copier (§5.5) is ready only when (a) it refuses to copy any object that a files manifest version names through an item for which `pubclass.IsRawSecretItem` holds (Paul, 2026-10-31), with its own test over that predicate's table; and (b) until the operator migration has run, it treats every historical raw object as refused. §6 step 7 already makes it wait for step 3; Task 8 records both lines in the spec.

### Choices this plan makes (spec §10 and gaps)

1. **The classifier is a leaf package, `internal/layout/pubclass`.** `internal/layout` imports `internal/activator` (`plan.go:16`, `pass.go`), so a function in package `layout` cannot be called from `activator/hafiles.go` without a cycle. The leaf package holds the per-host names `layout` already owns (`artifactNames`, `NestedPlatformNames`, `fixedSuffixes`) and `layout` builds its plans from it. `hostfiles` may import it (its imports, `controlname`, `instancectl`, `instancekey`, reach neither `hostfiles` nor `activator`).
2. **The sealing key is the box's own `CARLOS_SECRETS_KEY`.** `sealKeyFor(acct, app)` is console code (`internal/console/apiconfig.go:279`). On a box, the private key in host.env is the deployment key on a platform box and the fleet's key on a fleet box (fleet secrets key design, ea01d831): exactly what `sealKeyFor` picks for every app the box can render. The envelope is `appconfig.SealBound` (`internal/appconfig/crypto.go:168`) bound to `{release.RouteAccount(rt), rt.App}`, called from one funnel that the module's sealing guard admits by name (Task 2).
3. **New item names, not resealed old ones.** Sealed items are `env.sealed`, `instance.key.sealed` and `report.token.sealed` in the manifest's `Platform` map. A box rolled back to an older release (rollback works as today) finds no `host.env` item and defers its mint (`hasecrets.go:86`); with a kept local env it may publish the env raw again, which the detector reports (Task 5).
4. **A keyed digest, not a plaintext hash.** `Entry.PlainMAC` is HMAC-SHA256 under a key derived from the sealing key. It lets a publisher skip an unchanged item (sealing is randomized) and lets an acknowledgement compare without a GET. Only holders of the key can compute it, the same set that can open the envelope.
5. **Eligible is not ready.** A host is *eligible* for escrow from its row alone (an exec or rootfs row this box launches, not HA, not a replica, not a sidecar, not a hold, with a hibernate prefix). It is *ready* when this box also has a files store and a sealing key. An eligible host that is not ready never restores, never mints, and never makes its first launch. Its scheduled ticks only read.
6. **The ledger is a publication baseline, never recovery or mint evidence.** `<data>/.escrow/<host>.json` (the last committed manifest's body and ETag, HA's `filesBaselineFile` shape, `hafiles.go:116`) keeps an unchanged sweep at zero requests across restarts. Before restoring a missing file or deciding to mint, the box reads the bucket manifest (one GET), and after a supersession it reads again and decides again.
7. **The launch publishes its own capture.** An escrowed launch reads `<host>.env` once (`captureLaunchEnv`, `hasecrets.go:134`), publishes and acknowledges those exact bytes, and launches with the map parsed from them, as HA already does.
8. **Change detection (§10):** before every launch, and a 30 s sweep. The sweep decides "changed" from a stat stamp and reads only changed files. It resumes from a round-robin cursor, runs 8 publishes at a time, and publishes at most 256 hosts per sweep. At today's 252 hosts on IE every change is escrowed within one sweep, so within a minute (Task 4 states the arithmetic). Past 256 changed hosts in one sweep the bound becomes 30 s for every further 256.
9. **Absence never deletes an escrow.** A non-HA env file or trio file that is missing is restored, never published as gone. HA keeps its own rule (an absent env deletes the item), unchanged.
10. **"The per-host inventory object" in §6 step 3 is the files manifest** at `<hibernate prefix>/files/0/manifest.json`. The database inventory (`dbs.json`, §5.1) is step 4's.
11. **The file inventory lands now with no production caller.** `layout.Inventory` is §5.3's rule, and the classifier's guard tests are stated over it. Its first caller is step 6. It is a function, not a feature behind a switch.
12. **First launch held, later launches not.** A failed escrow write fails a launch only while the host has never been escrowed (§5.4). After that a failure is logged and retried.
13. **The raw-secret predicate is the copier's, delivered now.** `pubclass.IsRawSecretItem` names, by a name and where it sits (a platform item, an entry under the files directory, or an entry under the inventory root), every item that would carry a secret raw, following the classifier's reserved locations, so an app's own `*.env` files are never raw. 3a's own detector uses it; the step 7 copier's readiness checklist cites it, and that copier refuses to copy any object such an item names.

## Global Constraints

- Spec §5.4: "A secret is sealed to a key only if every holder of that key may already hold the secret."
- Sealed with `appconfig.SealBound` "(bound to account and app)". Never `Seal` or `SealUnbound`.
- `<host>.env`, `instance.key`, `report.token` are never written to a bucket as plain bytes by 3a's release or later (§3.1 item 16); the copier never copies one an older release wrote (Paul, 2026-10-31). `<host>.config.env` and `<host>-sidecar.env` are never published at all.
- "A box mints a key or token only after the bucket says there is no escrow for the host" (§5.4). The bucket, read at that moment; not the ledger.
- Non-HA hosts keep the local-copy rule (HA A1): a restore writes only into a missing file, never over one.
- "escrowed within a minute and before any launch that reads it" (§10).
- §9: files publication and `.env` escrow cost "0 while unchanged (a local digest decides); 1 PUT per changed file plus 1 manifest PUT per pass that changed; 1 GET before a first mint". No new per-box poll of S3.
- No raw object is deleted by 3a.
- `hostfiles.MaxFileBytes` stays 64 MiB; no item read is larger than 1 MiB (`haEnvReadLimit`, `hafiles.go:37`).
- Wire-shape changes are additive: every manifest written before this plan still parses and restores (AGENTS.md).
- Core packages import no AWS SDK. Nothing in this plan calls AWS beyond the existing `release.Store` (§7).
- Cross-compile gate: any new file using Linux-only calls gets `//go:build linux` and a `!linux` sibling. Run `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before pushing.
- Tests: only touched packages locally, with `-run`; CI runs the full gate. Leave `GOCACHE` at its default. Scratch only under `mktemp -d -p "$TMPDIR"`, removed by name.
- Copy: no em dashes; a full stop and a new sentence. User-facing strings go through a Luna pass (Task 8). Error fragments and log lines are diagnostics and are out of copy scope (Paul, 2026-10-16); the console's 409 text in Task 6 is user-facing and is in it.
- One amadan task per plan task on the branch, advanced as it closes.
- Review per stopping rule 3: Tasks 3, 4, 5 and 6 (what leaves the box, when a secret may be minted, the parked-path refusals, a console key gate and its lock) get their own Opus review. The rest is covered by the whole-branch Astra review. Plan review: round 1 NOT READY (8 P1, 2 P2); round 2 NOT READY (3 P1, 2 P2; stopping rule 2 on two families, ruled by Paul); round 3, the last, NOT READY on one P1 inside Paul's one-lock ruling and four P2s, all fixed in rev 3.1. No round 4.
- The build branch is cut from `main` after `design-carloku-durability` merges (stopping rule 4).

## Review Focus

1. **A box is rolled back to a release before 3a and keeps an HA host's env** (rollback works as today). Expected: it may publish the env raw; the next newer box to read that manifest alerts once, and no S3 request is added for it. Test: Task 5 `TestARawItemAfterSealingIsReported`.
2. **An operator deletes `<host>.env` to reset a token.** Expected: the escrow brings the last value back, and an edited file is escrowed rather than reverted. Test: Task 4 `TestEditedEnvIsEscrowedNotReverted`; the docs paragraph (Task 8) says so.
3. **A layout migration moves the env file while the sweep runs.** Expected: the escrow is never deleted because a file was briefly absent. Test: Task 4 `TestAbsentEnvNeverDeletesTheEscrow`.
4. **Two boxes publish one host's escrow** (the source of an offline move before its retire). Expected: compare-and-swap refuses the stale writer, which reads the bucket, decides again, and on a second conflict stops with an alert. Test: Task 4 `TestSupersededEscrowReopensOnce`.
5. **A tenant plants a symlink, a FIFO or a 2 GiB file at `<host>.env` or `<host>/instance.key`** in a nested directory. Expected: the read refuses without following, blocking or reading past 1 MiB; nothing is published for that item. Test: Task 4 `TestEscrowReadRefusesLinkFIFOAndOversize` (linux).
6. **A sealed HA item is deleted while a raw entry of the same name is still in the manifest** (a host first published by an older box). Expected: a restore never brings the raw one back. Test: Task 3 `TestDeletedSealedTrioDoesNotResurrectTheRawEntry`.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/layout/pubclass/pubclass.go` (new) | `Class`, `Layout`, `Of`, `FilesDirSkip`, `SealedRel`, `SealedPath`, `SealedRels`, `ErrSecretPath`, `IsRawSecretItem` |
| `internal/layout/pubclass/names.go` (new) | per-host platform names moved from `layout/plan.go` and `layout/extras.go` |
| `internal/layout/pubclass/pubclass_test.go` (new) | the classification table |
| `internal/layout/pubclass/publication_guard_test.go` (new) + `testdata/publication_guard/` | the per-call guard (Task 7) |
| `internal/layout/plan.go`, `extras.go` | build from `pubclass`; `platformNames` gains `.escrow` |
| `internal/layout/inventory.go` (new) + `inventory_test.go`, `pubclass_guard_test.go` (new) | §5.3's inventory; exhaustiveness |
| `internal/activator/seedplace.go` | `SeedMarkerSuffix` becomes `pubclass.SeedMarkerSuffix` |
| `internal/hostfiles/manifest.go`, `sealed.go` (new) + `sealed_test.go` | `Entry.Sealed`, `Entry.PlainMAC`; `ItemSealer`, `StageSealed`, `ReadSealed`, `SealedAcknowledged`, `DropRawSecrets` |
| `internal/console/sealkey_guard_test.go` | one allowlist row for the escrow funnel |
| `internal/activator/hafiles.go`, `hasecrets.go`, `hawake.go`, `backend_exec.go` | HA sealed (#477); `EscrowKey` |
| `internal/activator/escrow.go` (new) + `escrow_test.go`, `escrow_linux_test.go` | non-HA escrow |
| `internal/activator/admintoken.go`, `instancekey.go` | `mintGuard` names its variable |
| `internal/host/agent.go`, `escrow_loop.go` (new), `schedule_wiring.go` | wiring, the sweep loop, scheduled ticks |
| `internal/hostfiles/refuse.go` (new, `unix`) + `refuse_other.go`, `rawsecrets.go` (new) + tests | `RefuseSecretsAt` over an open descriptor; `RawAfterSealed`, the detector |
| `internal/host/movesfiles.go`, `relocationflush.go`, `claimfilesseed_stage.go` | parked paths refuse secrets before their first write |
| `internal/console/fleetsecretskey.go`, `apiinstances.go` + tests | no key replacement while the fleet has an instance; one account lock for create and replacement |
| `docs/site/cli.md` | one paragraph under "What an instance is started with" |

---

### Task 1: The publish classifier and the file inventory

**Files:**
- Create: `internal/layout/pubclass/pubclass.go`, `names.go`, `pubclass_test.go`; `internal/layout/inventory.go`, `inventory_test.go`, `pubclass_guard_test.go`
- Modify: `internal/layout/extras.go:93-125` (`fixedSuffixes`, `fixedShapeHost` become `pubclass.FixedSuffixes`, `pubclass.FixedShapeHost`), `internal/layout/plan.go:98-238` (`artifactNames` stays; `flatFiles`, `nestedFiles`, `shadowName`, `filesMarkerName`, `NestedPlatformNames`, `IsNestedPlatformName` build from `pubclass`), `internal/activator/seedplace.go:30`

**Interfaces:**
- Produces (package `pubclass`, importing only `controlname`, `instancectl`, `instancekey`):
  ```go
  type Class uint8
  const (App Class = iota + 1; Sealed; Regenerated; Replicated; Never)
  func (c Class) String() string // "app", "sealed", "regenerated", "replicated", "never"
  type Layout uint8
  const (Flat Layout = iota + 1; Nested)
  // Of classifies rel, a clean slash path relative to the host's inventory
  // root: the instance directory (Nested) or the data directory (Flat).
  func Of(l Layout, host, rel string, isDir bool) Class
  // FilesDirSkip is a hostfiles skip for a sync rooted at <root>/<host>:
  // true for every path whose class as host+"/"+rel is not App.
  func FilesDirSkip(l Layout, host string) func(rel string, isDir bool) bool
  // SealedRel is a path Of classified Sealed, with its hostfiles item name.
  // Its fields are unexported: SealedPath is the only way to make one, so
  // hostfiles.StageSealed can only be handed a classifier verdict.
  type SealedRel struct{ /* rel, item */ }
  func (r SealedRel) Rel() string
  func (r SealedRel) Item() string // "env.sealed", "instance.key.sealed", "report.token.sealed"
  func SealedPath(l Layout, host, rel string) (SealedRel, bool) // ok only when Of(...) == Sealed
  // SealedRels is the three sealed paths: <host>.env, <host>/instance.key,
  // <host>/report.token, relative to the inventory root (the same in both layouts).
  func SealedRels(l Layout, host string) []SealedRel
  // ErrSecretPath is a refusal to publish a path whose class is Sealed, Regenerated or Never.
  var ErrSecretPath = errors.New("pubclass: a secret or platform path would be published")
  // ItemContext says where a name sits in a publication, so the predicate
  // follows the classifier's reserved locations and never an app's filename.
  type ItemContext struct{ /* kind, layout, host */ }
  func PlatformItems() ItemContext                         // a manifest's Platform map
  func FilesDirEntries() ItemContext                       // Entries of a publication rooted at <host>/
  func InventoryEntries(l Layout, host string) ItemContext // Entries rooted at the inventory root (step 6's box-level sets)
  // IsRawSecretItem reports whether name, in context c, would carry a secret
  // raw. Platform items: only "host.env" (hostfiles.EnvItem; a hostfiles test
  // pins the two equal). Files-directory entries: only "instance.key" and
  // "report.token" at the root (Of's rule 2). Inventory entries: a path Of
  // classifies Sealed or Regenerated. Paul's ruling: the step 7 copier
  // refuses every object such an item names.
  func IsRawSecretItem(c ItemContext, name string) bool
  func FileBases(host string) map[string]string // artifact name -> base name, "socket" excluded
  func NestedPlatformNames(host string) map[string]bool
  func IsNestedPlatformName(host, name string) bool
  const SeedMarkerSuffix = ".seed"
  const FilesMarkerName = ".files-gen"
  func ShadowName(host string) string // ".activator-<host>.db-litestream"
  var FixedSuffixes = []string{".db.corrupt", ".config.env", "-sidecar.env", ".db-wal", ".db-shm", ".db", ".env"}
  func FixedShapeHost(name string) (string, bool) // moved unchanged from extras.go:105
  ```
- Produces (package `layout`):
  ```go
  type InventoryEntry struct { Rel string; Dir bool; Class pubclass.Class }
  // Inventory is §5.3's file inventory: every top-level entry of the host's
  // inventory root it owns (nested: every entry of the instance directory;
  // flat: every entry of dataDir the longest-host rule gives it), sorted by Rel.
  func Inventory(dataDir, host string, l pubclass.Layout, hosts []string) ([]InventoryEntry, error)
  ```
  `layout.NestedPlatformNames` and `layout.IsNestedPlatformName` stay as one-line wrappers (the offline move's sealer calls them).

**The rule `Of` implements** (spec §5.3). The first rule that matches decides, and every platform-name rule comes before the nested App fallback:
1. A first element with a platform fixed per-host shape of another host (`FixedShapeHost` returns a host other than `host`): Never.
2. `<host>.env`, `<host>/instance.key`, `<host>/report.token` (the trio only at the files directory's root): Sealed.
3. `<host>.config.env`, `<host>-sidecar.env`: Regenerated.
4. `<host>.db`, `<host>.db-wal`, `<host>.db-shm`, `<host>.db.corrupt`, `ShadowName(host)` and `<host>.db-litestream` (directories, with everything beneath): Replicated.
5. Nested only: a first element in `NestedPlatformNames(host)` or for which `IsNestedPlatformName(host, ...)` holds (launch descriptors carry `Env`, `prepare.go:338`): Never.
6. Any other first element beginning `<host>.` or `.activator-<host>`, and any other dot name at the root: Never.
7. `<host>/` and everything beneath it, and `<host>-<x>` with `x` not `sidecar.env`: App.
8. Anything else: Never in Flat (the inventory never gives it to this host); App in Nested (the app's own entry in its instance directory).

Names inside the files directory are never classified by extension: an app's `Gemfile.lock` is App. Sockets and other non-regular files are the walker's to skip.

- [ ] **Step 1: Write the failing tests**

```go
// pubclass_test.go
func TestOfClassifiesEveryPlatformName(t *testing.T) {
	const h = "shop.example.com"
	for _, l := range []Layout{Flat, Nested} {
		for rel, want := range map[string]Class{
			h + ".env": Sealed, h + "/instance.key": Sealed, h + "/report.token": Sealed,
			h + ".config.env": Regenerated, h + "-sidecar.env": Regenerated,
			h + ".db": Replicated, h + ".db-wal": Replicated, h + ".db-shm": Replicated,
			h + ".db.corrupt": Replicated, ".activator-" + h + ".db-litestream/0001": Replicated,
			h + ".db-litestream/x": Replicated,
			h + ".db.gen": Never, h + ".db.seed": Never, h + ".db.release.files.json": Never,
			h + ".restore/a": Never, h + ".anything": Never,
			h + "/a.txt": App, h + "/sub/instance.key": App, h + "/Gemfile.lock": App,
			h + "-blobs/x/y": App,
			"other.example.com.env": Never,
		} {
			if got := Of(l, h, rel, false); got != want {
				t.Errorf("%v %s: %v, want %v", l, rel, got, want)
			}
		}
	}
	// Astra R1 P1-6: these reach rule 5 before the nested fallback.
	for _, rel := range []string{".files-gen", "launch.run.json", "launch.seed.json", "launch.gen.7.json", h + instancekey.AdoptionSuffix} {
		if got := Of(Nested, h, rel, false); got != Never {
			t.Errorf("nested %s: %v, want never", rel, got)
		}
	}
	if got := Of(Nested, h, "notes.txt", false); got != App {
		t.Errorf("nested notes.txt: %v, want app", got)
	}
	if got := Of(Flat, h, "blobs/x", false); got != Never {
		t.Errorf("flat blobs/x: %v, want never (not the host's)", got)
	}
}

func TestSealedPathIsTheOnlyWayToASealedRel(t *testing.T) {
	const h = "shop.example.com"
	if r, ok := SealedPath(Nested, h, h+".env"); !ok || r.Item() != "env.sealed" || r.Rel() != h+".env" {
		t.Fatalf("env: %+v %v", r, ok)
	}
	for _, rel := range []string{h + ".config.env", h + "/a.txt", "launch.run.json"} {
		if _, ok := SealedPath(Nested, h, rel); ok {
			t.Errorf("%s made a SealedRel", rel)
		}
	}
}

func TestFilesDirSkipLeavesOnlyAppFiles(t *testing.T)
//   skip("instance.key")=true, skip("report.token")=true, skip("a.txt")=false,
//   skip("sub/instance.key")=false, skip("sub", true)=false.
func TestIsRawSecretItem(t *testing.T)
//   PlatformItems: "host.env" true; "env.sealed", "instance.key.sealed", "report.token.sealed",
//   "wake.json", hostfiles.CutoverItem's name ("sealed.cutover") false.
//   FilesDirEntries: "instance.key", "report.token" true; "sub/instance.key", "host.env",
//   "shop.example.com.env", "config/production.env" false (app files).
//   InventoryEntries(Nested, h): h+".env", h+"/instance.key", h+".config.env", h+"-sidecar.env"
//   true; h+"/x.env", h+"-blobs/a.env", "notes.env", h+".db" false.
```

```go
// layout/pubclass_guard_test.go (package layout): exhaustiveness.
func TestEveryArtifactAndFixedShapeIsNotApp(t *testing.T) {
	wantArtifacts := []string{"db", "db-wal", "db-shm", "env", "sidecar-env", "config-env", "socket", "litestream-shadow", "corrupt"}
	wantSuffixes := []string{".db.corrupt", ".config.env", "-sidecar.env", ".db-wal", ".db-shm", ".db", ".env"}
	if !slices.Equal(artifactNames, wantArtifacts) || !slices.Equal(pubclass.FixedSuffixes, wantSuffixes) {
		t.Fatalf("artifactNames %q or FixedSuffixes %q changed: classify the new name in pubclass, then list it here", artifactNames, pubclass.FixedSuffixes)
	}
	const h = "shop.example.com"
	for _, l := range []pubclass.Layout{pubclass.Flat, pubclass.Nested} {
		for name, base := range pubclass.FileBases(h) {
			if c := pubclass.Of(l, h, base, name == "litestream-shadow"); c == pubclass.App {
				t.Errorf("%v: artifact %s (%s) is app", l, name, base)
			}
		}
		for _, s := range pubclass.FixedSuffixes {
			if c := pubclass.Of(l, h, h+s, false); c == pubclass.App {
				t.Errorf("%v: %s%s is app", l, h, s)
			}
		}
	}
	for name := range NestedPlatformNames(h) {
		if c := pubclass.Of(pubclass.Nested, h, name, false); c == pubclass.App {
			t.Errorf("nested platform name %s is app", name)
		}
	}
}
```

```go
// layout/inventory_test.go
func TestInventoryFlatGivesEachNameToTheLongestHost(t *testing.T)
//   data holds a.b.example.com.env, a.b.example.com-x.env, a.b.example.com/,
//   a.b.example.com-blobs/, blobs/, registry.db. Inventory(.., "a.b.example.com", Flat,
//   ["a.b.example.com", "a.b.example.com-x"]) == [{a.b.example.com Dir App},
//   {a.b.example.com-blobs Dir App}, {a.b.example.com.env Sealed}].
func TestInventoryNestedListsTheWholeInstanceDirectory(t *testing.T)
//   instance dir holds <h>/, <h>.env, <h>.config.env, <h>.db, .files-gen, launch.run.json, notes.txt:
//   classes app, sealed, regenerated, replicated, never, never, app.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/layout/pubclass/ ./internal/layout/ -run 'TestOf|TestSealedPath|TestFilesDirSkip|TestIsRawSecretItem|TestEveryArtifact|TestInventory' -count=1`
Expected: FAIL, `undefined: Of` / `undefined: pubclass` / `undefined: Inventory`.

- [ ] **Step 3: Implement `names.go`, `pubclass.go`, `inventory.go`; rebuild `plan.go`'s and `extras.go`'s name helpers on `pubclass`; make `activator.SeedMarkerSuffix = pubclass.SeedMarkerSuffix`**

`Inventory` reads `provision.InstanceDir(dataDir, host)` (nested) or `dataDir` (flat) with `os.ReadDir`, and uses `hostEntries`/`knownHosts` (`extras.go:135`, `:156`) for flat ownership. A missing directory is an empty inventory.

- [ ] **Step 4: Run them, and the package's existing plan and journal tests**

Run: `go test ./internal/layout/... ./internal/activator/ -run 'TestOf|TestSealedPath|TestFilesDirSkip|TestIsRawSecretItem|TestEveryArtifact|TestInventory|TestPlanFor|TestJournal|TestNestedPlatformNames|TestSeed|TestExtras|TestFixedShape' -count=1`
Expected: `ok` for each package. `PlanFor`'s artifact paths are byte-identical (the journal's on-disk contract, `plan.go:93-97`).

- [ ] **Step 5: Commit**

```bash
git add internal/layout internal/activator/seedplace.go
git commit -m "durability 3a: one publish classifier and the file inventory (pubclass)"
```

---

### Task 2: Sealed platform items in hostfiles

**Files:**
- Create: `internal/hostfiles/sealed.go`, `internal/hostfiles/sealed_test.go`
- Modify: `internal/hostfiles/manifest.go:33-42` (two fields), `internal/console/sealkey_guard_test.go:89-111` (one allowlist row)

**Interfaces:**
- Consumes: Task 1 `pubclass.SealedRel`; `appconfig.SealBound` (`crypto.go:168`), `appconfig.Open` (`crypto.go:258`), `appconfig.Binding` (`crypto.go:73`); `Publisher.put` (`publisher.go:164`), `fetch` (`restore.go:324`), `checkEntry` (`restore.go:301`).
- Produces:
  ```go
  // Entry, additive:
  Sealed   string `json:"sealed,omitempty"`    // "v2": Object holds an appconfig v2 envelope of the item
  PlainMAC string `json:"plain_mac,omitempty"` // ItemSealer.MAC of the plaintext

  const SealedEnvItem = "env.sealed" // pubclass's item names are these three; a test pins them equal

  // ItemSealer seals and opens one host's sealed items. Named apart from
  // appconfig.Sealer, which the module's sealing guard reserves for sealKeyFor.
  type ItemSealer struct{ /* pub, priv, binding, host, macKey */ }
  func NewItemSealer(priv *ecdh.PrivateKey, b appconfig.Binding, host string) (*ItemSealer, error)
  // MAC is hex HMAC-SHA256 under HKDF(priv bytes, info "carlos/hostfiles/sealed-mac/v1")
  // over length-prefixed account, app, host and item, then plain.
  func (s *ItemSealer) MAC(item string, plain []byte) string
  // seal is the escrow's one sealing funnel: the only caller of
  // appconfig.SealBound outside appconfig and the CLI (sealkey_guard_test.go row).
  func (s *ItemSealer) seal(plain []byte) ([]byte, error)
  // StageSealed seals plain and stages it as r.Item(); a no-op when the
  // item's PlainMAC already matches. It also stages CutoverItem when the
  // manifest lacks it (Task 5). Only a classifier verdict can be passed.
  func (p *Publisher) StageSealed(ctx context.Context, r pubclass.SealedRel, plain []byte, s *ItemSealer) error
  func ReadSealed(ctx context.Context, st release.Store, prefix string, m Manifest, item string, origins []string, s *ItemSealer) ([]byte, error)
  // SealedAcknowledged: m holds item, live, sealed, with PlainMAC == s.MAC(item, plain). No read.
  func SealedAcknowledged(m Manifest, item string, plain []byte, s *ItemSealer) bool
  // DropRawSecrets stages, in the manifest only, the end of raw secret
  // items an older publisher wrote: the EnvItem platform item is dropped and
  // each named live Entry is tombstoned. No object is read or deleted.
  func (p *Publisher) DropRawSecrets(paths []string) error
  ```
  `Entry.SHA256` and `Size` stay the envelope's, so `checkEntry` and `fetch` verify the object exactly as today.

**Sealing guard row** (`sealkey_guard_test.go`, in `sealGuardAllowed`, with this comment): `"(*" + sgModule + "/internal/hostfiles.ItemSealer).seal": {sgSealBound}`, "an instance's escrowed secrets, sealed on the box to the box's own CARLOS_SECRETS_KEY: the deployment key on a platform box, the fleet's on a fleet box (durability §5.4, plan 3a choice 2)". Nothing else in `hostfiles` names a guarded function.

- [ ] **Step 1: Write the failing tests** (with a `countingStore` over `release.NewDirStore`, as `countingGets` at `hostfiles_test.go:854` does)

```go
func TestStageSealedRoundTripsAndNeverStoresPlaintext(t *testing.T)
//   plain := "CARLOS_ADMIN_TOKEN=tok-5f2e9c\n"; StageSealed(env SealedRel), Commit.
//   ReadSealed == plain; no stored object contains "tok-5f2e9c";
//   m.Platform[SealedEnvItem].Sealed == "v2".
func TestStageSealedUnchangedWritesNothing(t *testing.T)
//   second StageSealed with the same plain: 0 Puts, Dirty() false.
func TestReadSealedRefusesAnotherAppAndAnotherKey(t *testing.T)
func TestSealedAcknowledgedComparesTheMAC(t *testing.T)
//   true for the staged plain after commit; false for other bytes; false for a raw EnvItem.
func TestItemNamesMatchTheClassifier(t *testing.T)
//   the three pubclass.SealedRels(..).Item() values are SealedEnvItem and the two trio names.
func TestDropRawSecretsTouchesNoObject(t *testing.T)
//   raw EnvItem and raw "instance.key" in the manifest: DropRawSecrets(["instance.key","report.token"]),
//   Commit: EnvItem gone, Entries["instance.key"].Deleted; 0 Deletes; both old objects still Get.
func TestManifestWithSealedItemsStillValidates(t *testing.T)
//   decode, checkManifest and ValidateManifest (manifestcheck.go:10) accept it.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/hostfiles/ -run 'Sealed|DropRaw|ItemNames' -count=1`
Expected: FAIL, `undefined: SealedEnvItem`.

- [ ] **Step 3: Implement `sealed.go`, the two `Entry` fields, and the guard row**

- [ ] **Step 4: Run the package's tests and the sealing guard**

Run: `go test ./internal/hostfiles/ -count=1` then `go test ./internal/console/ -run TestOnlySealKeyForBuildsSealers -count=1`
Expected: `ok` for both. Then drop the new row locally and run the guard again. Expected: FAIL naming `ItemSealer).seal`. Restore the row.

- [ ] **Step 5: Commit**

```bash
git add internal/hostfiles internal/console/sealkey_guard_test.go
git commit -m "durability 3a: sealed platform items in hostfiles"
```

---

### Task 3: Region HA publishes and restores sealed items (#477)

Per-task Opus review.

**Files:**
- Modify: `internal/activator/backend_exec.go:336` (new field), `internal/activator/hafiles.go:40-56, 83-86, 267-281, 290-326, 335-361, 371-410`, `internal/activator/hasecrets.go:255-267`, `internal/activator/hawake.go:586-646`, `internal/host/agent.go:479-485`
- Test: `internal/activator/hafiles_test.go`, `hasecrets_test.go`, `hawake_test.go`, `harelease_test.go`

**Interfaces:**
- Consumes: Task 1 `pubclass.FilesDirSkip`, `pubclass.SealedRels`; Task 2 everything.
- Produces:
  ```go
  // ExecBackend:
  // EscrowKey is CARLOS_SECRETS_KEY parsed: what this box seals an
  // instance's secrets to (its public half) and opens them with. Nil: HA
  // publication refuses, and escrow is not ready (Task 4).
  EscrowKey *ecdh.PrivateKey
  func (b *ExecBackend) sealerFor(rt registry.Route) (*hostfiles.ItemSealer, error) // binding {release.RouteAccount(rt), rt.App}
  ```
  `hostFiles` gains `seal *hostfiles.ItemSealer` and `skip func(string, bool) bool`, both set in `newHostFiles` (skip from `pubclass.FilesDirSkip(pubclass.Nested, host)`). `newHostFiles` returns an error when `sealerFor` fails; its callers (`stageWakeFiles`, `stageKeptFiles`, `openHostFiles`, `haSecretsReady`) log or return it as they do an open failure today.

**What changes:**
- `haTrio`, `trioOnly`, `snapshotSkip` (`hafiles.go:44-53`) are removed. The platform pass syncs no tree. `stageItemsLocked` stages each of `pubclass.SealedRels(pubclass.Nested, host)`: the bytes read beneath their directory with `instancefs.ReadBeneathLimitOrAbsent(..., haEnvReadLimit)` through `StageSealed`, or, when absent, `StagePlatformDelete` of the sealed item (HA's absent rule, `hafiles.go:393`). Then the wake state, as today.
- `syncFiles` (`hafiles.go:371`) loses its `skip` parameter and passes `f.skip` itself, so no caller forwards a skip (Astra R2 finding 4). `publishSnapshot` and `Final` call `syncFiles(ctx)`. `Final` today syncs with `nil` (`hafiles.go:341`), which publishes the trio raw at every release.
- A publisher whose opened manifest holds raw secrets calls `DropRawSecrets([]string{"instance.key", "report.token"})` in its first commit. Manifest only: no object is deleted (3a stops new raw writes and nothing more).
- `envAcknowledged` (`hasecrets.go:255`) is `hostfiles.SealedAcknowledged(m, hostfiles.SealedEnvItem, env, f.seal)`.
- `restoreFilesClean` (`hawake.go:586`): the env file comes from `SealedEnvItem` through `ReadSealed` when present, else from a raw `EnvItem` (a manifest an older box wrote) as today. Each sealed trio item present is written into `<host>.restore/<base>` with `instancefs.WriteAtomic(..., 0o600)` before the rename at `:615`, replacing a raw entry of the same name. A raw trio entry is written only when the manifest has no sealed item of that name *and* has never dropped it (a tombstone means it was dropped).
- `internal/host/agent.go`, after `eb.FilesStore = fs` (`:483`): parse `CARLOS_SECRETS_KEY` with `appconfig.ParsePrivateKey` as `movespass.go:397` does; on failure log `agent: escrow: CARLOS_SECRETS_KEY does not parse; HA publication and escrow refuse on this box` and leave `EscrowKey` nil.

- [ ] **Step 1: Write the failing tests** (rewrite the raw assertions in `TestTrioPublishedWithinOneSecond`, `hafiles_test.go:16`, and those in `hasecrets_test.go`, `hawake_test.go`, `harelease_test.go` that read `hostfiles.EnvItem` or `Entries["instance.key"]`)

```go
func TestTrioPublishedWithinOneSecond(t *testing.T)
//   within 2 s m.Platform has SealedEnvItem, "instance.key.sealed" and WakeItem; m.Entries has
//   no "instance.key"; ReadSealed(SealedEnvItem) == the env bytes; no object under the prefix
//   contains the token "tok-5f2e9c" written into the env.
func TestFinalNeverPublishesTheTrioRaw(t *testing.T)
//   files dir holds a.txt, instance.key, report.token; Final; live Entries == {"a.txt"}.
func TestFirstSealedCommitDropsRawSecretsAndDeletesNothing(t *testing.T)
//   seed an old-shape manifest (StagePlatform(EnvItem), Stage("instance.key")); PublishPlatformNow:
//   EnvItem absent, Entries["instance.key"].Deleted, sealed items present, both old objects still Get.
func TestDeletedSealedTrioDoesNotResurrectTheRawEntry(t *testing.T)
//   old-shape manifest, a sealed commit, then instance.key removed and published (sealed item
//   deleted); restoreFilesClean writes no instance.key.
func TestRestoreFromASealedManifest(t *testing.T)
//   publish, remove the env and files dir, restoreFilesClean: plaintext back, mode 0600.
func TestRestoreFromAnOlderRawManifest(t *testing.T)
//   a manifest with only raw EnvItem and raw trio entries restores both as today.
func TestHAPublicationRefusesWithoutAKey(t *testing.T)
//   EscrowKey nil: openHostFiles errors; nothing is written under the prefix.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/activator/ -run 'TestTrioPublished|TestFinalNever|TestFirstSealedCommit|TestDeletedSealedTrio|TestRestoreFrom|TestHAPublicationRefuses' -count=1`
Expected: FAIL (`b.EscrowKey undefined`, then raw items still published).

- [ ] **Step 3: Implement the changes above**

- [ ] **Step 4: Run the HA tests of the package**

Run: `go test ./internal/activator/ -run 'HA|Trio|Files|Secrets|Restore|Release|Keep|Snapshot|Final|Sealed' -count=1` then `go test ./internal/host/ -run 'Agent|Wiring' -count=1`
Expected: `ok` for both.

- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/host/agent.go
git commit -m "durability 3a: born-HA hosts publish their secrets sealed (#477)"
```

---

### Task 4: Escrow for every other activator host

Per-task Opus review.

**Files:**
- Create: `internal/activator/escrow.go`, `escrow_test.go`, `escrow_linux_test.go`; `internal/host/escrow_loop.go`
- Modify: `internal/activator/hasecrets.go:76, 86-120, 134-180, 300-347`, `internal/activator/admintoken.go:151, 218`, `internal/activator/instancekey.go:279-290, 439, 522`, `internal/host/schedule_wiring.go:186-241`, `internal/host/agent.go:953`, `internal/layout/extras.go:337` (`.escrow`)

**Interfaces:**
- Consumes: Task 3 `EscrowKey`, `sealerFor`; Task 2 everything; Task 1 `pubclass.SealedRels`.
- Produces:
  ```go
  // hasecrets.go: the producer names what it would mint.
  type mintGuard func(name string) error // "CARLOS_ADMIN_TOKEN" or InstanceKeyVar
  // mintGuardFor replaces haMintGuard. HA: as today (name ignored).
  // Eligible and ready: reads the bucket manifest now (never the ledger) and
  // refuses, wrapping ErrInstanceKeyDeferred, when its sealed env holds name.
  // Eligible and not ready: always refuses (ErrEscrowNotReady). Not eligible: nil.
  func (b *ExecBackend) mintGuardFor(ctx context.Context, rt registry.Route) (mintGuard, error)

  // escrow.go
  var ErrEscrowNotReady = errors.New("activator: this box cannot read or write the instance's sealed copy (no files store or no CARLOS_SECRETS_KEY)")
  const EscrowEvery = 30 * time.Second
  const (escrowSweepCap = 256; escrowSweepWorkers = 8)
  // escrowEligible: from the row and the box's layout facts alone (choice 5).
  func (b *ExecBackend) escrowEligible(rt registry.Route) bool
  // escrowReady: FilesStore and EscrowKey set, and sealerFor(rt) succeeds.
  func (b *ExecBackend) escrowReady(rt registry.Route) error
  // publishEscrow stages env (bytes the caller captured; nil: read the file)
  // and the trio read from disk, and commits. An absent file stages nothing
  // (choice 9). exists: the host has a committed escrow after the call.
  func (b *ExecBackend) publishEscrow(ctx context.Context, rt registry.Route, env []byte) (exists bool, err error)
  // restoreEscrowIfMissing reads the bucket manifest (one GET), then writes
  // each sealed item whose local file is absent. A present file is never touched.
  func (b *ExecBackend) restoreEscrowIfMissing(ctx context.Context, rt registry.Route, p instancePaths) error
  func (a *Service) EscrowSweep(ctx context.Context, rows []registry.Route) EscrowSweepReport
  type EscrowSweepReport struct{ Published, Unchanged, Deferred int; Failing []string }
  // SecretsEscrowed: HA, or eligible (ready or not). Scheduled ticks only read for these.
  func (a *Service) SecretsEscrowed(ctx context.Context, rt registry.Route) (bool, error)
  func escrowLedgerPath(dataDir, host string) string // <dataDir>/.escrow/<host>.json, dir 0700, file 0600
  // SplitBackend forwards EscrowSweep and SecretsEscrowed to its exec half
  // through a capability interface, as haScheduledTokener does (hasecrets.go:300).

  // internal/host/escrow_loop.go
  func escrowLoop(ctx context.Context, reg *registry.Registry, svc *activator.Service)
  ```
  Per host, `ExecBackend` keeps `escrows map[string]*escrowState` under one mutex: the open publisher, the sealer and the last stat stamp (size, mtime, ctime, inode) of each sealed file. The sweep's publisher opens from the ledger (`hostfiles.OpenBaseline`, no read); a missing or unreadable ledger opens with `hostfiles.Open` (one GET). The ledger is written after each commit; if that write fails, the host's state is dropped, so its next operation opens from the bucket.

**Readiness (Astra P1-1).** For an eligible host that is not ready:
- `restoreEscrowIfMissing` returns `ErrEscrowNotReady`, and the launch fails;
- `mintGuardFor`'s guard refuses every mint with `ErrEscrowNotReady` (launch producers and `BackfillInstanceKey`);
- the launch fails when the host has no ledger (it may have an escrow this box cannot see); with a ledger and a complete local env it launches and logs;
- `SecretsEscrowed` is true, so a scheduled tick only reads (below).

**Bucket authority (Astra P1-2).** Unchanged sweeps never read the bucket. A missing file or a mint decision always reads the bucket manifest first (`hostfiles.Load`). A launch's publish that meets `ErrSuperseded` reads the bucket again and starts the launch preparation over from the restore, once; a second supersession fails the launch with `ALERT: <host>: escrow: another writer publishes this host's escrow`. If the re-read shows an escrowed variable that differs from one this launch just minted, the launch fails and the local file is left for an operator: the bucket's copy came first. An escrow that does not open with this box's key (`ReadSealed` fails) refuses restore and mint exactly as not ready does.

**One capture (Astra P1-3).** An escrowed launch goes through `launchEnvLayer`'s capture: `captureLaunchEnv` (`hasecrets.go:134`) reads the own env once; `publishEscrow(ctx, rt, c.own)` stages exactly those bytes; after the commit `SealedAcknowledged(m, SealedEnvItem, c.own, seal)` must hold or the launch fails; the launch is handed `c.env`, parsed from the same bytes. A later edit is the next sweep's.

**The sweep (Astra P2-10).** `EscrowSweep` visits eligible rows in host order starting after a cursor (the last host it published), wrapping round. A host whose stat stamps are unchanged costs no read. Up to `escrowSweepWorkers` publishes run at once, and a sweep publishes at most `escrowSweepCap` hosts; the rest count as deferred and come first next time. The deadline: a change is seen at most 30 s after it happens. At today's 252 hosts on IE, a sweep where every host changed (the first after a roll) is 252 publishes of at most 4 requests each. At 8 in flight and about 50 ms a request, that is about 6 s. So every change is escrowed within about 36 s, under the minute. The bound holds up to 256 changed hosts in one sweep. Beyond that, each further 256 add one sweep (30 s), and the plan says so in the docs rather than raising the cap.

**Wiring:**
- `ensureAdminTokenFor` (`hasecrets.go:114`) calls `restoreEscrowIfMissing` first for an eligible row. Every launch path goes through it (`prepare.go:93`, `backend_exec.go:1111`, `:2228`, `backend_rootfs.go:157`, `claim_snapshot.go:115`).
- `ensureInstanceKeyAt` (`instancekey.go:287`) and `ensureAdminToken`'s guard call (`admintoken.go:218`) pass their variable name. `BackfillInstanceKey` (`instancekey.go:266`) gets `mintGuardFor` through `ensureInstanceKeyAt`.
- `launchEnvLayer` (`hasecrets.go:161`): an eligible row takes the capture path above.
- `haScheduledToken` (`hasecrets.go:307`) becomes `escrowedScheduledToken`, true for HA or eligible rows, so `fillScheduledToken` (`:336`) fills the token after the wake. `scheduleHostHA` (`schedule_wiring.go:227`) becomes `scheduleHostEscrowed` over `svc.SecretsEscrowed`: a scheduled tick only reads the token for such a host and never calls `activator.EnsureAdminToken` (`:206`).
- `escrowLoop` runs `svc.EscrowSweep(ctx, reg.List())` every `activator.EscrowEvery`, started beside `configSyncLoop` (`agent.go:953`).
- `.escrow` joins `platformNames` (`extras.go:337`).

- [ ] **Step 1: Write the failing tests**

```go
// escrow_test.go (flat and nested subtests where the layout matters)
func TestEscrowPublishesSealedEnvAndTrio(t *testing.T)
func TestUnchangedEscrowMakesNoRequestAfterARestart(t *testing.T)
//   publish; a new ExecBackend on the same DataDir and store; a sweep: 0 Gets, 0 Puts.
func TestEscrowEligibilitySkipsWhatItMustNot(t *testing.T)
//   escrowEligible is false for an HA row, a replica, a sidecar, a hold, a fenced layout.
func TestNotReadyRefusesRestoreMintAndFirstLaunch(t *testing.T)
//   the bucket holds an escrow for the host; EscrowKey nil (and, a second case, FilesStore nil);
//   the local env is gone. Through the real Service wake: the launch fails with ErrEscrowNotReady
//   and no env file exists. BackfillInstanceKey on an env without a key: ErrEscrowNotReady,
//   file unchanged. scheduleToken(host): "" and no file.
func TestEscrowSurvivesALostEnvAcrossWakes(t *testing.T)
//   production wiring: a real wake mints and escrows; delete <host>.env and <host>/instance.key,
//   wake again: both byte-identical, and the second launch's CARLOS_ADMIN_TOKEN is the first's.
func TestCrashBetweenCommitAndLedgerRestoresTheBucketVersion(t *testing.T)
//   commit B with the ledger write failing (ledger still A); delete the env; launch:
//   the env restored is B's.
func TestStaleLedgerNeverAuthorizesAMint(t *testing.T)
//   ledger A has no CARLOS_INSTANCE_KEY; bucket B has one; the local env lacks it:
//   ensureInstanceKeyFor refuses (ErrInstanceKeyDeferred) and writes nothing.
func TestLaunchPublishesItsOwnCapture(t *testing.T)
//   a hook replaces <host>.env with token B between capture and publication: the escrow
//   commits token A, the launch env holds A, and the next sweep escrows B.
func TestRestoreNeverOverwritesALocalEnv(t *testing.T)
func TestNoMintWhileTheEscrowHoldsTheSecret(t *testing.T)
func TestMintAllowedWhenTheEscrowLacksTheSecret(t *testing.T)
func TestFirstLaunchHeldWhenTheEscrowCannotBeWritten(t *testing.T)
//   store fails every Put, no ledger: launch errors; with a ledger: launch proceeds and logs.
func TestEditedEnvIsEscrowedNotReverted(t *testing.T)
func TestAbsentEnvNeverDeletesTheEscrow(t *testing.T)
func TestSupersededEscrowReopensOnce(t *testing.T)
//   two backends publish one host: the stale one re-reads, decides again and commits once;
//   a second conflict fails with Failing naming the host.
func TestSweepBurstOf252MeetsTheDeadline(t *testing.T)
//   252 changed hosts, a store with 50 ms latency per request: one sweep publishes all 252
//   in under 30 s of fake-clock time.
func TestSweepNeverStarvesLaterHosts(t *testing.T)
//   cap 4 (test override): hosts 1-4 change before every sweep; hosts 5-8 changed once;
//   all of 5-8 are published within two sweeps.
func TestAFleetBoxSealsToItsOwnKey(t *testing.T)

// escrow_linux_test.go
func TestEscrowReadRefusesLinkFIFOAndOversize(t *testing.T)

// internal/host/schedule_wiring_test.go
func TestScheduledTickNeverMintsForAnEscrowedHost(t *testing.T)
//   eligible host, ready and not ready, with an escrow and no local env: "" and no file.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/activator/ -run 'Escrow|Mint|NotReady|Crash|StaleLedger|Capture|FirstLaunch|AbsentEnv|EditedEnv|Superseded|Sweep|FleetBox|RestoreNever' -count=1` and `go test ./internal/host/ -run TestScheduledTickNeverMints -count=1`
Expected: FAIL, `undefined: EscrowEvery` / `b.publishEscrow undefined`.

- [ ] **Step 3: Implement `escrow.go`, the guard signature change, the wiring above and `escrow_loop.go`**

Reads use `instancefs.ReadBeneathLimitOrAbsent` beneath the files directory and beneath `p.dataDir` for both layouts, limit `haEnvReadLimit`.

- [ ] **Step 4: Run the touched packages' tests**

Run: `go test ./internal/activator/ -run 'Escrow|Mint|Token|InstanceKey|Backfill|Scheduled|Secrets|HA|Sweep' -count=1`, `go test ./internal/host/ -run 'Schedule|Escrow|InstanceKey' -count=1`, `go test ./internal/layout/ -run 'Unattributed|Extras' -count=1`
Expected: `ok` for each.

- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/host internal/layout/extras.go
git commit -m "durability 3a: sealed escrow for every activator host; mint only on the bucket's word"
```

---

### Task 5: No new plaintext publisher, and a detector for an old one

Per-task Opus review.

**Files:**
- Create: `internal/hostfiles/refuse.go` (`//go:build unix`), `refuse_other.go` (`//go:build !unix`, an "unsupported" error, as `dir_other.go` does), `refuse_test.go`; `internal/hostfiles/rawsecrets.go` + `rawsecrets_test.go`
- Modify: `internal/host/movesfiles.go:231-310, 1039-1145`, `internal/host/relocationflush.go:48-130`, `internal/host/claimfilesseed_stage.go:115-145`, `internal/activator/hafiles.go` and `escrow.go` (detector calls), `internal/activator/backend_exec.go` (one callback field), `internal/host/agent.go` (its wiring)

No root code changes in this task, and none for rollback anywhere in 3a (Paul, 2026-10-31).

**Interfaces:**
- Consumes: Task 1 `pubclass.Of`, `pubclass.ErrSecretPath`, `pubclass.IsRawSecretItem`; `hostfiles`' own no-follow walk (`handleOf`, `dir_unix.go:41`; `walkDir`, `walk_unix.go:28`).
- Produces:
  ```go
  // RefuseSecretsAt walks beneath dir, the descriptor the caller already
  // opened and will publish from, with the same no-follow walk SyncDirAt
  // uses, and returns an error wrapping pubclass.ErrSecretPath naming the
  // first path whose class as host+"/"+rel is not App. It never reopens
  // anything by pathname, reads no file's contents and writes nothing.
  func RefuseSecretsAt(ctx context.Context, dir *os.File, l pubclass.Layout, host string) error
  // CutoverItem is the platform item "sealed.cutover" (plaintext, non-secret:
  // {"v":1}). StageSealed stages it when absent, so the first sealed commit
  // carries it, and no code of 3a's release deletes it. An older publisher
  // keeps it: Commit writes back every Platform item it decoded and stages
  // a delete only for the EnvItem (hafiles.go:394).
  const CutoverItem = "sealed.cutover"
  // RawAfterSealed lists, sorted, the live items of m for which
  // pubclass.IsRawSecretItem holds (Platform with PlatformItems, Entries with
  // FilesDirEntries), when m holds CutoverItem. A sealed publisher drops
  // every raw secret item in its first commit (DropRawSecrets), so any such
  // item was written after the cutover, by a box on an older release. A
  // manifest without CutoverItem answers nil.
  func RawAfterSealed(m Manifest) []string
  // ExecBackend:
  // OnRawSecret is told, once per host and manifest revision, of a manifest
  // RawAfterSealed answers for. agent.go wires it to alerting.Page
  // (critical): no S3 request is added.
  OnRawSecret func(host string, seq int64, items []string)
  ```

**The parked paths** (rev 2's refusals, kept; now descriptor-compatible). Each refuses before its first write, with an error wrapping `pubclass.ErrSecretPath`, and none is converted:
- `buildPrepared` (`movesfiles.go:231`, behind `CARLOS_MOVES_PHASE1`): refuses when `wantEnv` (the env is Sealed class), and runs `RefuseSecretsAt` over `root.Open(".")`, a descriptor derived from the `os.Root` it already opened at `:265`, before `hostfiles.NewPrepared`. The `StagePlatform(EnvItem)` at `:301` is removed: with the refusal it can never run. Its walk checks `pubclass.Of(...) == pubclass.App` before each `Prepared.Stage` (`:295`).
- `movesFiles.Establish` (`movesfiles.go:1039`, host claims): refuses whenever an env file is present, before its first bucket write; the `StagePlatform(EnvItem)` at `:1140` is removed.
- `ReleaseFlushFiles.Flush` (`relocationflush.go:48`, host claims): refuses a present env, and runs `RefuseSecretsAt` over the `root` it opened at `:70` (an `*os.File`) before `hostfiles.Seed` at `:76`; the `StagePlatform(EnvItem)` at `:99` is removed.
- the claim files seed (`claimfilesseed_stage.go:120`, its `root *os.File`): `RefuseSecretsAt` over that `root` before `hostfiles.Seed` at `:141`.

**The detector.** It reads only manifests a box already holds: after each manifest read the box makes anyway (HA `openHostFiles`, `restoreFilesClean`, `stageKeptFiles`; the escrow's bucket-authority reads), on each held baseline before a commit, and on each escrowed host's held baseline in every sweep. Any newer box that reads a manifest a rolled-back box wrote into reports it. The alert's subject is a diagnostic, out of copy scope.

- [ ] **Step 1: Write the failing tests**

```go
// hostfiles/refuse_test.go
func TestRefuseSecretsAtUsesTheOpenDescriptor(t *testing.T)
//   open the files dir, then rename it away and put a clean directory at its path:
//   RefuseSecretsAt still finds instance.key in the opened tree (identity, not pathname).
func TestRefuseSecretsAtNamesTheFirstSecretAndWritesNothing(t *testing.T)
// hostfiles/rawsecrets_test.go
func TestRawAfterSealed(t *testing.T)
//   only raw items (an old manifest): nil. Cutover and a live raw "host.env": ["host.env"].
//   Cutover and a tombstoned raw "instance.key": nil. Cutover and an app entry "sub/x.env": nil.
func TestCutoverEvidenceSurvivesDeletingEverySealedItem(t *testing.T)
//   seal all three items; delete every one (StagePlatformDelete, as HA's absent rule does);
//   commit; then an old-shape publish (StagePlatform(EnvItem)) through a publisher opened on
//   that manifest: CutoverItem is still present and RawAfterSealed == ["host.env"].
// activator
func TestARawItemAfterSealingIsReported(t *testing.T)
//   an HA host's manifest sealed, then a raw EnvItem staged by an old-shape publisher;
//   the next openHostFiles calls OnRawSecret once with ["host.env"]; a counting store sees
//   no request beyond the open's own read.
// host, under the switches (CARLOS_MOVES_PHASE1 set; claims writes enabled through the
// existing fixtures), each with a counting store:
func TestPreparedManifestRefusesSecretsBeforeAnyWrite(t *testing.T)
//   wantEnv, and a tree holding instance.key: errors.Is(err, pubclass.ErrSecretPath), 0 Puts.
func TestEstablishRefusesAPresentEnvBeforeAnyWrite(t *testing.T)
func TestReleaseFlushRefusesSecretsBeforeAnyWrite(t *testing.T)
func TestClaimFilesSeedRefusesSecretsBeforeAnyWrite(t *testing.T)
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/hostfiles/ -run 'RefuseSecretsAt|RawAfterSealed' -count=1`, `go test ./internal/activator/ -run TestARawItemAfterSealing -count=1`, `go test ./internal/host/ -run 'RefusesSecrets|RefusesAPresentEnv' -count=1`
Expected: FAIL, `undefined: RefuseSecretsAt` / `undefined: RawAfterSealed`.

- [ ] **Step 3: Implement `RefuseSecretsAt`, `RawAfterSealed`, the detector calls and the four refusals**

- [ ] **Step 4: Run the touched tests and the existing moves and claim tests**

Run: `go test ./internal/host/ -run 'Moves|Relocation|ClaimFiles|Refuses' -count=1`, `go test ./internal/hostfiles/ -count=1`, `go test ./internal/activator/ -run 'HA|Raw' -count=1`
Expected: `ok` for each. The moves and claim tests that asserted a raw `EnvItem` in a prepared or released manifest (`movesfiles_test.go`, `relocationflush_*_test.go`, `relocationinstall*_test.go`) now assert the refusal; list each changed test in the commit message.

- [ ] **Step 5: Commit**

```bash
git add internal/hostfiles internal/host internal/activator
git commit -m "durability 3a: parked paths refuse secrets; detect a raw item written after sealing"
```

---

### Task 6: One lock for a fleet's key and its instances

Per-task Opus review.

**Files:**
- Modify: `internal/console/fleetsecretskey.go:101-150` (the check inside the lock it already holds, and a test seam), `internal/console/apiinstances.go:2254-2256` (the create door's lock), `internal/console/lifetimes_recovery.go:76-84` (recovery's lock)
- Test: `internal/console/fleetsecretskey_test.go`, `internal/console/fleetsecrets_race_test.go` (new), `internal/console/recordcreators_guard_test.go` (new)

**The one lock.** `lockAccount(acct.Sqid)` (`applocks.go:55`) is the lock. Key replacement already holds it from `fleetsecretskey.go:101` to the unlock at `:150`, across the sealed-values check (`:124`), the new membership check, the owner record (`:135`) and the registry commit (`:140`). Instance creation takes it at `apiinstances.go:2256`, where `defer s.planLock(acct)()` becomes `defer s.lockAccount(acct.Sqid)()`, unconditionally. `planLock` takes nothing when `PlanCatalog` is nil (`plancaps.go:227`); with plans on it already took exactly this lock, so every path below it (`createFrom`, `createImport`, `createRecordMarked` at `hostsused.go:562`, `createRecordWithLifetime` at `lifetimes_create.go:45`, `finishClaimCreate` at `claim_create.go:117`) already runs under it on a plans deployment, and the lock order stays account, then app, then hostname (`applocks.go:60`). Lifetime recovery takes it too (Astra R3 finding 1, within Paul's 2026-10-31 one-lock ruling): in `recoverLifetimes`, the pending-allocations loop (`lifetimes_recovery.go:76-84`) takes `s.lockAccount(a.Account)` around each `s.withAppHost(...)`, so the account lock comes before the app and hostname locks there as everywhere. That loop is how `recoverAllocationLocked` (`:161`) reaches `allocRecordLocked` (`:227`, `:233`; the record write is `lifetimes_create.go:431`). The cost: instance creates in one account are serialized on deployments without plans, as they already are with plans.

**The record-creator sweep** (`grep -rn 'allocRecordLocked(\|createRecordLocked(\|CreateRecord(\|createRecordWithLifetime\(Locked\)\?(\|createRecordMarked(' internal cmd *.go`, non-test files, at 7f28c1c7; there is no `createRecordLocked`):

| Creator | Reached from | Under the account lock |
|---|---|---|
| `provision.CreateRecord` (`provision.go:982`) via `createRecordMarked` (`hostsused.go:587`) | the create door (`apiinstances.go:2364`) and its seed doors (`apiinstanceseed.go:89`) | yes: the door's lock, `apiinstances.go:2256` |
| `createRecordWithLifetime` (`lifetimes_create.go:45`) → `createRecordWithLifetimeLocked` (`:63`) → `allocRecordLocked` (`:150`, `:426`) | the create door (`apiinstances.go:2358`) and its seed doors (`apiinstanceseed.go:86`) | yes: the door's lock |
| `finishClaimCreate` (`claim_create.go:117`) | the create door's claim branch (`apiinstances.go:2350`) | yes: the door's lock |
| `allocRecordLocked` from `recoverAllocationLocked` (`lifetimes_recovery.go:227`, `:233`) | `recoverLifetimes`' allocation loop (`:80`) | yes: taken there by rev 3.1 |
| the same, from `purgeHostLocked` (`lifetimes_purge.go:109`) | the purge of a trashed app (`ownership.go:601`, `expirypass.go:241`, `lifetimes_purge.go:233`) | not needed: `allocationAppAlive` (`lifetimes_recovery.go:179`) answers false for a trashed app, and the allocation is cancelled before any `allocRecordLocked`; `TestPurgeRecoveryWritesNoRecord` pins it |
| `provision.CreateRecord` at `domainattach.go:260` and `createRecordWithLifetimeLocked` at `domainattach.go:682` | domain attach's first route | not needed: both write `Kind: "static"` records, which have no escrow; the door already holds `planLock` (`domainattach.go:214`) |
| `provision.CreateRecordReplica` (`replica.go:83`) | no production caller | not needed today; the guard below fails if one appears |

`TestEveryInstanceRecordCreatorIsUnderTheAccountLock` (console, `go/packages`) pins the table: every non-test call of those creators must be in a function listed here, and a new one fails until it is listed.

**Interfaces:**
- Consumes: `fleetPlacedApps` (`fleetsecretskey.go:309`), `provision.ListRecordsStrict` (`provision.go:3101`), `instanceCreateHook` (`apiinstances.go:78`).
- Produces:
  ```go
  // fleetHasInstances lists, sorted, the fleet's placed apps that have any
  // instance record, or any record that cannot be read: their instances'
  // escrows are sealed to the current key. Conservative: it does not look
  // for the escrows themselves. Called under the account lock.
  func (s *Server) fleetHasInstances(ctx context.Context, acct *Account, fleet string) ([]string, error)
  // fleetKeyHook, a test seam like instanceCreateHook: called with
  // "after-membership-check" while the account lock is held.
  var fleetKeyHook atomic.Pointer[func(stage string)]
  ```
  A non-empty answer refuses the replacement with 409 before any write. The text (user-facing, Task 8 copy list): `"%s already has a different secrets key, and these apps have instances on it: %s. their sealed copies open only with the current key, so it cannot be replaced while they exist. keep the current key, or delete those instances first"`. An error answers `notRecorded(http.StatusBadGateway)`. A first key (`row.SecretsKeyFP == ""`) is unaffected.

**A box that changes key** (an owner who installs a new key on a box despite the console): an escrow sealed to the old key no longer opens. Restore and mint fail closed (Task 4); even with the local files present, it never reseals them under the new key, and the operator must put the old key back and remove any trio conflict marker at `<data>/.escrow/<host>.conflict` (`TestABoxThatChangesKeyFailsClosed`; controller ruling, 2026-11-01).

- [ ] **Step 1: Write the failing tests**

```go
func TestFleetKeyReplacementRefusedWhileAnInstanceIsPlaced(t *testing.T)
//   a fleet app with one instance record and an escrow object, and no sealed config values:
//   replacement answers 409 naming the app; the row's key and the owner record are unchanged.
func TestFleetKeyReplacementAllowedWithNoInstances(t *testing.T)
func TestFleetKeyReplacementRefusedWhenARecordCannotBeRead(t *testing.T) // 409, conservative

// fleetsecrets_race_test.go, PlanCatalog == nil throughout
// Each witness waits with waitForWaiter(t, &s.acctLocks, sqid) (restore_test.go:144) until
// the contender is queued on the account lock, and only then releases the parked operation.
func TestCreateParkedAfterItsRecordWriteBlocksReplacement(t *testing.T)
//   instanceCreateHook parks a create at "after-record-write"; start a replacement;
//   waitForWaiter; release the create: the replacement answers 409 naming the app.
func TestReplacementParkedAfterItsCheckBlocksCreate(t *testing.T)
//   fleetKeyHook parks a replacement at "after-membership-check" (no instances yet); start a
//   create; waitForWaiter; the create has not reached "after-record-write"; release: the
//   replacement commits key B, then the create writes its record.
func TestReplacementParkedAfterItsCheckBlocksRecovery(t *testing.T)
//   a pending allocation with no bucket record (a create that failed after its slot);
//   fleetKeyHook parks a replacement at "after-membership-check"; run recoverLifetimes;
//   waitForWaiter; no record exists; release: the replacement commits, then recovery writes it.
func TestPurgeRecoveryWritesNoRecord(t *testing.T)
//   a trashed app with a pending allocation: purgeHostLocked settles it and writes no record.
func TestEveryInstanceRecordCreatorIsUnderTheAccountLock(t *testing.T)
func TestABoxThatChangesKeyResealsItsEscrow(t *testing.T) // activator: escrow under key A, EscrowKey B, a sweep: ReadSealed opens with B
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/console/ -run 'TestFleetKeyReplacement|TestCreateParked|TestReplacementParked|TestPurgeRecovery|TestEveryInstanceRecordCreator' -count=1`, `go test ./internal/activator/ -run TestABoxThatChangesKey -count=1`
Expected: FAIL: the first answers 200; the race witnesses see the create's or recovery's record written while the replacement is parked.

- [ ] **Step 3: Implement `fleetHasInstances`, the seam, the refusal and the two lock changes**

- [ ] **Step 4: Run the fleet key and instance create tests**

Run: `go test ./internal/console/ -run 'FleetSecretsKey|FleetKey|InstanceCreate|InstancesCreate|PlanCap|Seed|Import|Race|Lifetime|Recovery|Purge' -count=1`
Expected: `ok`.

- [ ] **Step 5: Commit**

```bash
git add internal/console internal/activator
git commit -m "durability 3a: one account lock for instance create and fleet key replacement"
```

---

### Task 7: The publication guard, per call

**Files:**
- Create: `internal/layout/pubclass/publication_guard_test.go`, fixtures under `internal/layout/pubclass/testdata/publication_guard/`

**Interfaces:**
- Consumes: the pattern of `internal/activator/binary_launch_guard_test.go` (`golang.org/x/tools/go/packages` with types, fixtures laid over a package).

**The rule.** Load `github.com/carlosframework/platform/...` (non-test files, linux/amd64). A *staging function* is `(*hostfiles.Publisher)` or `(*hostfiles.Prepared)` `Stage` or `StagePlatform`, `(*hostfiles.Publisher).StageSealed`, or `hostfiles.SyncDir`, `SyncDirAt`, `Seed`, `Publish` or `Run`. Outside package `hostfiles`:
- **Interface dispatch.** A call of an interface method named `Stage`, `StagePlatform` or `StageSealed`, on any interface that `*hostfiles.Publisher` or `*hostfiles.Prepared` implements (`types.Implements`), `hostfiles.PlatformStager` (`relay.go:12`) and local interfaces alike, is a call of the matching staging method and is checked by the rules below. A `hostfiles.PlatformRelay` built outside `hostfiles` is checked as a `StagePlatform` of its `Name` field.
- **Callable aliases.** A variable, field or parameter of function type that is ever assigned or passed a staging function is an alias. An alias is accepted only when every assignment to it in the module is the same staging function (as `activator.syncFilesAt = hostfiles.SyncDirAt`, `hafiles.go:56`); a call through it is checked as a call of that function. An alias with any other assignment (mixed), and a function-typed parameter that receives a staging function at any call site (unknown), are reported. Method values of staging functions are aliases too.
- **Stage** (either type): the path argument is a local variable `x`; a `pubclass.Of(...)` call in the same function receives `x`, and its result is compared with `pubclass.App` in an `if` whose mismatch branch returns, continues or breaks; that `if` dominates the call (it precedes it in the same block or an enclosing one, and the call is not reachable around it); and `x` is not assigned between the check and the call (`x` has exactly one assignment, its definition, which precedes the check).
- **StageSealed:** typed (its argument is a `pubclass.SealedRel`, which only `pubclass.SealedPath` makes).
- **StagePlatform** (either type): its name argument is the constant `hostfiles.WakeItem` or `instancekey.AdoptionItem`. Nothing else, `hostfiles.EnvItem` above all.
- **SyncDir, SyncDirAt, Seed, Publish, Run:** the skip argument is a `pubclass.FilesDirSkip(...)` call, or a field or variable whose every assignment in the module is one (as `hostFiles.skip`, set only in `newHostFiles`; `syncFiles` passes the field and takes no skip parameter, Task 3); or the root argument is a local variable passed to an error-checked `hostfiles.RefuseSecretsAt` that dominates the call, with no assignment to it between. A literal `nil`, a skip parameter forwarded from the caller, or a variable that can hold anything else, is reported.

No hand-kept list of sites and no exemptions.

Fixtures, each reported with its function name: `clean.go` (passes); `unclassified.go` (a second `Stage` on an unchecked path in a function whose first `Stage` is classified); `ignored.go` (`pubclass.Of` called, its result discarded, then `Stage`); `nilvar.go` (`var skip func(string, bool) bool`, never assigned, passed to `SyncDirAt`); `prepared.go` (`(*hostfiles.Prepared).Stage` on an unchecked path, and `StagePlatform(hostfiles.EnvItem)`); `reassign.go` (`x` checked as App, then `x = host + ".env"`, then `Stage(x)`); `mixedalias.go` (`var stage = hostfiles.SyncDirAt` and, elsewhere, `stage = mySync`); `wrapper.go` (a function taking `skip func(string, bool) bool` and forwarding it to `SyncDirAt`); `iface.go` (a publisher assigned to a local `interface{ StagePlatform(context.Context, string, []byte) error }` and to `hostfiles.PlatformStager`, each then called with `hostfiles.EnvItem`).

- [ ] **Step 1: Write the guard and its fixtures**

- [ ] **Step 2: Run it**

Run: `go test ./internal/layout/pubclass/ -run TestEveryStagingOperationIsClassified -count=1`
Expected: `ok` (the tree passes, every fixture is reported as named). Then remove the `pubclass.Of` check before `Prepared.Stage` in `buildPrepared` locally and run again. Expected: FAIL naming `host.buildPrepared`. Restore it.

- [ ] **Step 3: Commit**

```bash
git add internal/layout/pubclass
git commit -m "durability 3a: guard each staging operation through the classifier"
```

---

### Task 8: Docs, census, gate and the dev check

**Files:**
- Modify: `docs/site/cli.md` (after the variables table under "What an instance is started with", about line 1088)
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-DURABILITY-3A.md`, the census overlay and card (`make census-propose` writes them)

- [ ] **Step 1: Draft the copy, then the Luna pass**

Two strings go to Luna (apply its changes, mark them approved by delegation, serve Paul only what Luna flags): the fleet key refusal (Task 6) and this docs paragraph:

> The box keeps a sealed copy of each instance's `<host>.env`, and of the `instance.key` and `report.token` an app keeps at the top of its own directory, in the region's data bucket. It is sealed to the box's secrets key and bound to your app, so only a box that can already read your app's secrets can open it. When a box starts an instance whose `<host>.env` is missing, it puts the sealed copy back first, so the instance keeps its `CARLOS_ADMIN_TOKEN` and `CARLOS_INSTANCE_KEY` instead of getting new ones. A file that is there is never replaced. To change a value, edit the file, and the box seals the new contents within a minute. Deleting the file does not reset it. A box without its secrets key will not start an instance that has a sealed copy.

Run: `go test ./internal/docsite/ -count=1`
Expected: `ok`.

Also record Paul's 2026-10-31 ruling in the spec, as rev 4.3: in §5.5, beside "It never copies `lock.json`", a line that the copier never copies an object a files manifest names through a raw secret item (`pubclass.IsRawSecretItem`); and in §6 step 7's row, the readiness checklist of this plan's "Readiness checklist for step 7".

- [ ] **Step 2: Cross-compile and gofmt**

Run: `gofmt -l internal/ && GOOS=darwin GOARCH=arm64 go build ./... && GOOS=windows GOARCH=amd64 go build ./... && GOOS=linux GOARCH=arm64 go build ./...`
Expected: no output.

- [ ] **Step 3: The census card**

Run: `make census-card`, write a CLAIMS file (one line per changed unit: `<file>:<unit><TAB><what changed>`; 3a adds no root read; the agent-side reads are the escrow ledger under `<data>/.escrow/` and the sealed items in the files manifest), then `make census-propose NAME=durability-step3a CLAIMS=<file>`.
Expected: the proposal writes `testdata/plan14-root-reads-durability-step3a.tsv` and `docs/superpowers/notes/census-proposal-durability-step3a.md`, and reports the census clean. The reviewer is Astra, briefed from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`; the verdict goes on #280 with the tip.

- [ ] **Step 4: Push, describe, CI**

Push the branch to amadan, `amadan branch describe carlos/platform durability-step3a -body -` (what changes; Paul's 2026-10-31 rulings; that an HA region's boxes roll together; that a rolled-back box can write raw HA items again and the detector reports it; how it was tested), then `amadan ci status carlos/platform -branch durability-step3a`.
Expected: exit 0.

- [ ] **Step 5: Whole-branch Astra review** (three rounds at most; stop at the first round with no P1)

- [ ] **Step 6: After merge, release and roll dev first, then check on dev** (read only, profile `kass`)

Run: `aws s3 cp --profile kass s3://<dev data bucket>/<hibernate prefix>/<HA host>/files/0/manifest.json -` for `hapair-a1` and `hacheck-ha1`.
Expected: `platform` holds `env.sealed` and `instance.key.sealed`, no `host.env`; `entries` holds no live `instance.key` or `report.token`. The old raw objects are still there (3a deletes nothing).

Run the same for the standing `wakecheck` instance.
Expected: a manifest with `env.sealed`, and a second sweep 30 s later leaves `seq` unchanged.

Then the visible check, with the wakecheck instance asleep: on its box, remove its `<host>.env` (the one write, on a dev box), wake it with a request, and compare `CARLOS_ADMIN_TOKEN` in the restored file with the value before. Expected: identical.

Post the evidence on #477 with what is left: the historical raw objects, removed by the operator migration after the restore window (3b's outline). #477 stays open.

---

## Self-review notes

- Spec coverage for this half: §3.1 item 16 (Tasks 1, 3, 5, 7; the copier's half by Paul's ruling, step 7), §5.3's classifier and inventory (Task 1), §5.4's instance bullet including born-HA hosts and the mint rule (Tasks 3, 4), §9's escrow row (choices 6, 8; Task 4 tests), §7 (no AWS). Host-env modes, box secrets, the fence, `restore-box`, the rehearsal and the raw-object migration are outside 3a.
- Not in this slice, by the spec's order: app files for non-HA hosts and sibling trees (step 6), `dbs.json` (step 4), alerts (step 5).

## Round 1 dispositions

| # | Finding | Answer in rev 2 |
|---|---|---|
| P1-1 | A missing key disables mint protection | Choice 5 and Task 4 "Readiness": eligibility is the row's, readiness the box's; an eligible host that is not ready refuses restore, every mint and its first launch, and its ticks only read. `TestNotReadyRefusesRestoreMintAndFirstLaunch` goes through the wake, `BackfillInstanceKey` and `scheduleToken` with an escrow in the bucket |
| P1-2 | The ledger can restore stale secrets | Choice 6 and Task 4 "Bucket authority": unchanged sweeps stay ledger-only; a missing file or a mint decision reads the bucket first; supersession re-reads and decides again, once. `TestCrashBetweenCommitAndLedgerRestoresTheBucketVersion`, `TestStaleLedgerNeverAuthorizesAMint` |
| P1-3 | First launch can use different secrets from its first escrow | Choice 7 and Task 4 "One capture": one read, those bytes published and acknowledged, the launch map parsed from them. `TestLaunchPublishesItsOwnCapture` |
| P1-4 | Legacy publishers can still upload plaintext | Rev 2 added a root latch and a console downgrade check; round 2 found them incomplete (R2 finding 1), and Paul replaced them on 2026-10-31: see the round 2 table. The four parked-path refusals stay (Task 5) |
| P1-5 | Raw-object cleanup is incomplete and breaks retained restores | Cut. `RetireRaw` and `DeleteObjects` are gone; 3a deletes nothing. `DropRawSecrets` edits the current manifest only, so a deleted sealed item cannot resurrect a raw one (`TestDeletedSealedTrioDoesNotResurrectTheRawEntry`). The operator migration after the restore window is in 3b's outline; #477 stays open; the copier's readiness waits on it |
| P1-6 | The classifier's ordered rules fail its tests | Rules 5 and 6 (platform names, `<host>.` and dot names) come before the nested App fallback (rule 8); launch descriptors added to the test |
| P1-7 | The sealing guard rejects the implementation | One row for `(*hostfiles.ItemSealer).seal` → `SealBound` in `sealkey_guard_test.go`; the guard runs in Task 2 Step 4, and is watched to fail without the row. The type is named apart from `appconfig.Sealer` |
| P1-8 | Fleet key replacement can orphan escrows | Task 6: replacement refused while any placed app has an instance record, or one that cannot be read. Round 2 found it unserialized with create (R2 finding 2); see the round 2 table |
| P2-9 | The guard does not tie each call to its classification | Task 7: per-operation rules for both publisher types, `StageSealed` typed on `pubclass.SealedRel`, skips traced through variables, no exemptions; Astra's four fixtures |
| P2-10 | The sweep misses the deadline and can starve hosts | Choice 8 and Task 4 "The sweep": round-robin cursor, 8 in flight, 256 per sweep; 252 hosts in about 6 s, so within the minute. `TestSweepBurstOf252MeetsTheDeadline`, `TestSweepNeverStarvesLaterHosts`. Past 256 changed hosts in one sweep the bound grows by 30 s per 256, stated rather than raising the cap |

## Round 2 dispositions

Stopping rule 2 applied to R1's P1-4 and P1-8, which recurred. Paul ruled on both on 2026-10-31 (the rulings at the top).

| # | Finding | Answer in rev 3 |
|---|---|---|
| 1 (P1, recurs R1 P1-4) | The latch misses the first upgrade and recovery's executor | Cut by Paul's ruling: no latch, no `release.SealedFloor`, no `sealedDowngradeBlocked`, no root-side change; rollback works as today. The invariant moves to the only new reader: the step 7 copier refuses every raw secret item (`pubclass.IsRawSecretItem`, Task 1, with its table test; the readiness checklist cites it; Task 8 records it in the spec). `RawAfterSealed` and `OnRawSecret` (Task 5) alert, with no S3 request added, when a manifest gains a raw secret item after sealing. The parked-path refusals stay |
| 2 (P1, recurs R1 P1-8) | Instance create races fleet key replacement | One lock (Paul's ruling): `apiinstances.go:2256` takes `lockAccount` unconditionally, the lock replacement holds from `fleetsecretskey.go:101` to `:150`; the code points below it are named in Task 6. The membership refusal stays. Two deterministic witnesses with `PlanCatalog == nil`, one per order, through `instanceCreateHook` and a new `fleetKeyHook` |
| 3 (P1) | `RefuseSecretsIn` takes `*os.Root`; the callers hold `*os.File` | `hostfiles.RefuseSecretsAt(ctx, dir *os.File, ...)` walks beneath the caller's open descriptor with hostfiles' own no-follow walk and never reopens a pathname; `buildPrepared` derives its descriptor with `root.Open(".")`. `TestRefuseSecretsAtUsesTheOpenDescriptor` swaps the path under it |
| 4 (P2, recurs R1 P2-9) | The guard admits reassignment, mixed aliases and a forwarded skip | Task 7: dominance and single-assignment value flow for `Stage`; mixed and unknown callable aliases (variables, fields, parameters, method values) are reported; `syncFiles` takes no skip and passes `f.skip` (Task 3). Fixtures `reassign.go`, `mixedalias.go`, `wrapper.go` added |
| 5 (P2) | The console treats an unparseable source release as pre-sealed | Gone with the latch: there is no release comparison left in 3a |

## Round 3 dispositions

Round 3 was the final round (stopping rule 1). Its one P1 was in the fault family Paul ruled on (R1 P1-8, R2 finding 2), so it is fixed inside that ruling, not re-decided.

| # | Finding | Answer in rev 3.1 |
|---|---|---|
| 1 (P1, continues R1 P1-8 and R2 finding 2) | Lifetime recovery creates records without the account lock | Within Paul's 2026-10-31 one-lock ruling: `recoverLifetimes`' allocation loop takes `lockAccount` before the app and hostname locks (Task 6). The record-creator sweep is in Task 6, each creator placed under the lock or justified, and pinned by `TestEveryInstanceRecordCreatorIsUnderTheAccountLock`. Witness `TestReplacementParkedAfterItsCheckBlocksRecovery` |
| 2 (P2, continues R1 P2-9) | Interface calls escape the guard | Task 7: interface methods named `Stage`, `StagePlatform`, `StageSealed` on any interface the publishers implement, `hostfiles.PlatformStager` included, are staging calls; `PlatformRelay.Name` is checked; fixture `iface.go` |
| 3 (P2) | The predicate rejects legitimate app files | `IsRawSecretItem(c ItemContext, name)`: platform items, files-directory entries and inventory entries are told apart and follow the classifier's reserved locations; `<host>/x.env` and an app entry `host.env` are not raw (Task 1 table) |
| 4 (P2) | Deleting sealed items erases the detector's evidence | `hostfiles.CutoverItem`, staged with the first sealed item and kept by older publishers; `RawAfterSealed` keys on it. `TestCutoverEvidenceSurvivesDeletingEverySealedItem` (Task 5) |
| 5 (P2) | The race witnesses are not deterministic | Each witness waits with `waitForWaiter` (`restore_test.go:144`) until the contender is queued on the account lock before it releases the parked operation (Task 6) |
