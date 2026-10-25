# Rootfs apps, Plan 1: Ship Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A developer can turn an arm64 OCI image or a directory into a rootfs release on their own machine (`carlos ship --rootfs`), check it locally with Docker or Podman (`carlos ship --check`), and upload it through the console, which accepts kind `rootfs`, caps the image at 2 GiB, and refuses a release whose kind or hibernation differs from the app's existing releases. Nothing on a box changes.

**Architecture:** `release.Manifest` gains kind `rootfs`, `Processes` and `Hibernate`, validated by one rule shared by ship and adopt; an old box's rule refuses the kind, and every box finds no `GOOS-GOARCH` artifact, so nothing stages (spec C2). A new package, `internal/rootfsimage`, reads an OCI layout, a `docker save` or `podman save` archive, or a plain directory into an in-memory `Tree` over an on-disk spool, flattens layers with whiteouts, adds the mount points, and writes squashfs in pure Go (`github.com/KarpelesLab/squashfs`). The CLI merges the image's `Env` and `WorkingDir` into the declared processes, fills in `console` for Rails, Laravel and Django, resolves every command inside the image, and either runs the tree in a local container (`--check`) or ships it. The console spools the rootfs part to its scratch disk and writes it with one streaming create-only put (`release.ShipSpooled`).

**Tech Stack:** Go 1.26; `archive/tar`, `compress/gzip`, `github.com/klauspost/compress/zstd` (already in go.mod), `debug/elf`; `github.com/KarpelesLab/squashfs` v1.2.0 (new, MIT, no default dependencies); the `docker` or `podman` CLI on the developer's machine, for `--check` and image names only.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5: §5.0, §5.1, §5.2 (the manifest half), §5.8, §5.10 (the `console` fill-in), §5.11 (the JIT opt-in, R11), §7 C2, C10, §11. Index and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`. Copy deck: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`.

**Build target:** `main` at 64a002c8. Every file:line below was read there.

## Review dispositions (Astra R1)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the code at the build target first.

- **Finding 9: accepted.** Checked: `shipSem` admits two ships at once (`internal/console/server.go:1396`), the direct-mode ship (`cli.go:2365`) never reaches the console, and `release.WithAppMutation` (`app_mutation.go:12-17`) is a plain call when host claims are off, so nothing serialises two first ships. An in-process console lock cannot cover direct mode or a second console, so first-kind establishment now uses the store's create-only put, the pattern the trash marker already uses (`claimRawTrashApp`, `trash.go:41-55`): the app's first ship writes `apps/<acct>/<app>/kind.json` create-only, and a ship that loses the race reads the winner's marker and is refused. Both publication paths (`claimRawShip`, `claimRawShipSpooled`) re-run the kind check and establish the marker before their first artifact write, so the door's pre-body check is advisory and publication is authoritative. Concurrent mixed-kind tests at the release layer and through the real ship door. The "known race, accepted" bullet of the self-review is gone. Contract deviation 10, Tasks 3 and 8, rows RFS-1-C80 to C83.
- **R11 (Paul's ruling, spec rev 5 §5.11, C10): taken in.** `Manifest.JIT bool \`json:"jit,omitempty"\``, valid only on rootfs releases (Task 2); carried by a `--jit` flag on `carlos ship --rootfs` (Task 9), the ship door's meta (Task 8), and a `--check` warning when a process runs Node, Bun or Deno without it (Tasks 7 and 11). A flag, not a key in the processes file, for two reasons: `--hibernate` is the same kind of release-wide switch and is a flag, and the processes file is the processes object itself, decoded strictly with process names as its keys, so a `jit` key there would read as a worker named `jit` (a valid worker name). Unlike hibernation, `jit` is per release (§5.11): it is not fixed at the first ship and is not part of the kind marker. Contract deviation 11; rows RFS-1-C13, C29 and C34 changed, RFS-1-C84 and C85 added.

String IDs added: RFS-1-C80, C81, C82, C83, C84, C85. Changed: RFS-1-C13, C29, C34. The series deck (`2026-10-24-rootfs-apps-copy.md`) needs the same rows before Plan 1 Task 1's review.

### Cross-plan changes

- **Plan 2** (R11): reads `release.Manifest.JIT` from the root-staged manifest; the field name is `JIT`, JSON `jit`. Nothing else in Plan 1 changes for Plan 2.
- **Plan 4**: `release.AppKind` and `AppKindInfo` are unchanged, so Plan 4's doors read the same function. `KindConflictError` and `HibernateConflictError` gain a `FirstShip bool` field; a Plan 4 door that formats or matches them by text must use `Error()`, never a restated sentence. Plan 4's docs mention `carlos ship --jit` (R11).
- **The index** shared contract: add `JIT bool \`json:"jit,omitempty"\`` to the manifest's new fields (already in R11), and the new bucket key `release.AppKindMarkerKey(acct, app) = "apps/<acct>/<app>/kind.json"` (body `release.AppKindMarker`), written create-only by the first ship and removed only by the app's purge.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, each checked against the plans and the code first.

- **Finding 2: accepted (Plan 1 half).** Checked: `AppKind` reads manifests only, so a first ship's marker is invisible to Plan 4's instance create until the manifest lands. Plan 1 adds `EstablishedKind` (AppKind plus the marker) and exports `EstablishFirstKind`; Plan 4 builds the boundary. Tests `TestEstablishedKindHonoursAnUnpublishedFirstShip`, `TestEstablishFirstKindThenShipSpooledWritesTheMarkerOnce` (Task 3). Deviation 12.
- **Finding 3: accepted (Plan 1 half).** Checked: Task 8 step 8 returns from `shipRootfsParts` before the binary path's `release.Ship` (`apicli.go:2264`), where Plan 4 had put its refusal. Task 8 now names the slot inside `shipRootfsParts`, after the re-ship short circuit and before `ShipSpooled`; Plan 4 Task 5 fills it.
- **Finding 5: accepted.** Checked: the deck holds 39 three-digit ids (RFS-4-C100 to C138) and two `struck` rows, and `parseCopyTable` accepts only `pending` and `approved` (`approved_moves_copy_test.go:197`). The id pattern now takes canonical two- and three-digit ids; the parser learns `struck` through `parseCopyTableStatuses`, for the rootfs deck only; a struck row is never reviewed, built or checked as applied; `TestRootfsCopyDeckParses` reads the real deck. The deck's two struck rows were wrong to be struck now: RFS-1-C15 is written by Task 8 until Plan 5 Task 2a replaces it, and RFS-3-C28 by Plan 3 Task 12 until Plan 6 Task 16 does, so both are `pending` again and the later plans set `struck` when they remove the string.
- **Finding 6: accepted (Plan 1 half).** Checked: Plan 2 Task 3 makes today's `ensureStaged` stage a rootfs image on linux-arm64, and its no-build message names `rootfs-<platform>`, so `TestAdoptStagesNothingFromARootfsOnlyManifest` would fail on a box and on any other platform. It is replaced by `TestTheOldStageRuleFindsNoBuildInARootfsManifest`, over a frozen copy of 64a002c8's pick (`legacyStagePick64a002c8`), checked against `git show`. The current binary-row refusal is Plan 2 Task 3's, at the adopt pass.

String IDs added: none. Changed: RFS-1-C15 (deck status `struck` back to `pending`; text unchanged).

## Contract deviations

None renames or changes a contract name. These are additions the later plans must know about:

1. **`release.ValidWorkerName` also refuses the reserved names** `web`, `release`, `console` and `seed`. All four match the worker pattern; `seed` is reserved so spec §5.5's seed process can land later without an app already having a worker by that name.
2. **`Process.Env` carries the image's own environment.** Flattening loses the OCI config, and Rails images set `PATH`, `BUNDLE_PATH`, `RAILS_ENV` and friends with `ENV`. `carlos ship` merges the config's `Env` into every process's `Env` (the declared value wins) and fills an empty `WorkingDir` from the config's `WorkingDir`. Plans 2 and 3 read `Process.Env` and `Process.WorkingDir` as the whole story: no second source of image config exists. The image's `ENTRYPOINT`, `CMD` and `USER` are not carried; a command is the whole argv.
3. **A rootfs manifest refuses `Capabilities`** in v1: unit-shape capabilities (ports, runtime dir, host role) mean nothing to the rootfs templates, and silently ignoring them is config that lies. Plan 5 lifts this for `egress` only.
4. **New shared constants** in `internal/release/rootfs.go`: `MaxRootfsBytes` (2 GiB, the console's `apiShipMaxBytesRootfs` is set from it), `RootfsHealthTimeout` (120 s, the contract's health bound; `--check` uses it and Plans 2 and 3 should too), `DefaultReleaseTimeoutSec` (600) and `MaxReleaseTimeoutSec` (21600, pinned equal to `runs.MaxTimeout` by a test because `internal/runs` imports `internal/release`).
5. **An app's kind and hibernation are read from its release manifests by one exported reader, `release.AppKind`** (index decision 9). `AppKind(ctx, s, acct, app) (AppKindInfo, error)` answers the newest readable, valid manifest among the app's 20 newest (`VersionCandidates`): its `Kind`, `Version` and `Hibernate`; `Kind == ""` means the app has no release. `release.CheckShipKind` is `AppKind` plus the comparison (and the marker, deviation 10), and Plan 4's console doors (instance create, placement, the first-rootfs-ship refusal) call `EstablishedKind`, which is `AppKind` plus the same marker (deviation 12), so the ship door and the console can never disagree, even while a first ship's publication is incomplete. No app-level column is added. Plan 3's record carries the per-instance copy (spec §5.0).
6. **`--check` runs every process as uid and gid 65534.** Plan 2 answers the box half (its deviation 6): every rootfs unit runs as `User=carlos`, the box's own unprivileged service uid, which is not root, not the image's `USER`, and not in the image's `/etc/passwd`. 65534 is the local stand-in with the same three properties; the number differs because the carlos uid is box-specific (index decision 10).
7. **Hardlinks** come out of the squashfs writer as separate inodes that share one copy of the data, not as one inode with two names (a limit of the library, `CloneInode`). Content and size are what an app sees; `st_ino` identity is not kept. The round-trip test pins the shared data.
8. **`carlos ship` also adds `/etc` and an empty `/etc/resolv.conf`** (Plan 2 deviation 4, index decision 6). The rootfs unit binds root's resolver copy onto `/etc/resolv.conf`, and a file bind needs its target in the read-only image. `AddMountPoints` creates `etc` (0755, 0:0) if missing and `etc/resolv.conf` (an empty regular file, 0644, 0:0) if missing; an existing regular file is kept (the bind hides it); a symlink or any other type at `etc/resolv.conf` is replaced by the empty file, because the box binds its own resolver there whatever the image says. Plan 2's other half of its deviation 4 (a process's `working_dir` and `PATH` from the OCI config) is already deviation 2: `ApplyImageConfig` fills both.
9. **The memory limit is the 1 GiB tier** (`cgroup.TierChildren`, Paul's ruling R9 in the index): `--check` limits memory to `cgroup.TierChildren.MemoryMax`, the tier Plan 2 gives every rootfs row by default.
10. **An app's first ship writes a kind marker** (Astra R1 finding 9). `release.AppKindMarkerKey(acct, app) = "apps/<acct>/<app>/kind.json"`, body `release.AppKindMarker{Schema, Account, App, Kind, Hibernate, Version, CreatedAt}`, written create-only (`Put` with `ifMatch ""`) by the ship that finds the app with no other release and no marker, and never rewritten. It is what makes first-kind establishment atomic across the console door, the direct-mode ship and a second console. The key sits under `apps/<acct>/<app>/`, so the claim boundary already classifies it as the app-scoped `apps` family (`internal/hostops/mutation_classifier.go:110-111`) and the app's purge deletes it with the prefix (`trash.go:272`); no classifier family is added. `AppKind` keeps reading manifests only (deviation 5 is unchanged); `CheckShipKind` reads the marker when the app has no other release. A marker whose ship never published (the ship failed after the marker and before its manifest) still fixes the app's kind; the refusal names it as the app's "first ship", never as a release (RFS-1-C80 to C83), and shipping that kind again works.
11. **The JIT opt-in** (Paul's ruling R11, spec §5.11). `Manifest.JIT bool \`json:"jit,omitempty"\``, rootfs only (`ErrRootfsFieldsOnly` otherwise, RFS-1-C13), set by `carlos ship --rootfs --jit`. It is per release: a later release may turn it on or off, so `CheckShipKind` and the kind marker ignore it. A re-ship of a version with a different `jit` is a version conflict (RFS-1-C29). `--check` cannot test it (a local runtime does not apply `MemoryDenyWriteExecute`), so it warns (RFS-1-C85) when a process runs Node, Bun or Deno and `jit` is not set (`rootfsimage.JITProgram`, Task 7).
12. **Two marker-aware names for Plan 4** (Astra R2 finding 2). `release.EstablishedKind(ctx, s, acct, app) (AppKindInfo, error)` is `AppKind`, falling back to the kind marker when no release is readable, so a door honours a first ship whose marker is written and whose manifest is not. `release.EstablishFirstKind(ctx, s, acct string, m *Manifest) error` is `establishShipKind` exported, so the console can fix an app's first kind inside its own per-app lock before the slow `ShipSpooled`. The boundary itself (the console's `lockApp` around first-kind establishment and instance creation) is Plan 4's, Tasks 3 and 5.

## Global Constraints

- Every user-facing string (CLI output, refusals, flag help, console messages) is copy-reviewed by Paul before it is written into code. The deck is `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`; its gate is `approved_rootfs_copy_test.go` (Task 1). A task uses only approved rows from this plan's table (RFS-1-C01 to RFS-1-C85) and adds their ids to `rootfsCopyBuilt` in the same commit. The deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review), and the texts in this plan's table and tests are the approved texts.
- A deck string appears in Go as one string literal, or one `fmt.Sprintf`/`fmt.Errorf`/`errors.New` format, equal to the row with `%s`/`%d`/`%q` where the row has a `<placeholder>`, no trailing newline inside the literal.
- Copy voice: no em dashes (a full stop and a new sentence, lower case after it). Neutral names only: `shop`, `example.com`, `bab` for the ops account in tests. Never a tenant's name, in tests too.
- Wire shapes are additive (AGENTS.md): the new manifest fields and meta keys are `omitempty`; a binary or static manifest marshals byte for byte as before.
- Artifact key `rootfs-linux-arm64`, file `rootfs.squashfs`, never `linux-arm64` on a rootfs manifest (contract).
- Process names: `web` exactly one, `release` at most one, `console` at most one, workers `^[a-z][a-z0-9-]{0,15}$`, at most 4 (contract).
- Mount points `carlos ship` adds if absent: `/data`, `/run/carlos`, `/opt/carlos`, `/tmp`, `/dev`, `/proc`, `/sys` (contract), and the file `/etc/resolv.conf`, empty (deviation 8).
- Rootfs upload cap 2 GiB for the rootfs part (`apiShipMaxBytesRootfs`); the 256 MiB cap (`apiShipMaxBytes`, `internal/console/apicli.go:1647`) still bounds binary and static ships.
- CI cross-compiles darwin, windows and linux/arm64 (`.amadan/ci.d/20-cross@5`): Unix-only syscalls need a `//go:build unix` file and a `!unix` stub. The linux/arm64 binary must stay under 52,000,000 bytes (`20-cross@5:84`); Task 12 measures it.
- Local tests: only the packages a task touches, with `-run` (`go test ./internal/<pkg>/ -run TestX -count=1`), under `nice`. Leave `GOCACHE` at its default; if the sandbox makes the cache read-only, run go commands with the sandbox off. Socket tests want a short `TMPDIR` (`TMPDIR=/tmp/g`). The local gate may need `GOFLAGS=-buildvcs=false`. Adding the squashfs module (Task 6) needs network to `proxy.golang.org` and `sum.golang.org`.
- Tests that run the carlos binary build their env with `carlosTestEnv` (`e2e_test.go:84`) and set `cmd.Dir` to a scratch dir (AGENTS.md).
- Censuses: new Put-family sites join the record-write census; new file reads in production code join the root-read census overlay; `go.mod` changes move the root envelope. Task 12 does the overlay and the proposal on amadan #280. Never bless a digest without reading the unit.
- One amadan task per plan task on the branch, advanced as each task closes.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Gate before the plan's last commit: `go build ./...`, `go vet ./...`, `gofmt -l .` empty, `make test`, and `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`, `GOOS=linux GOARCH=arm64 go build ./...`.

## Review Focus

1. A Docker 25+ `docker save` archive holds both `index.json` and `manifest.json`, and buildx puts an attestation manifest (platform `unknown/unknown`) beside the image in the index. The reader must pick the linux/arm64 image manifest, never the attestation, and never refuse the archive as "more than one image". Test in Task 4 (`TestOpenArchivePicksTheArm64ImageOverItsAttestation`).
2. A layer that writes beneath a symlinked directory (`lib -> usr/lib`, then `lib/libshop.so`) must land the file at `usr/lib/libshop.so`, as an extracting runtime would, and a symlink pointing above the root (`../../../etc`) is clamped to the root, never followed out of it. Test in Task 4 (`TestFlattenFollowsASymlinkedParentInsideTheRoot`).
3. A binary ship, or a `carlos deploy` of a binary, to an app whose releases are rootfs must be refused with the kind sentence before a byte of the artifact is read, not with a 413 or after a 256 MiB upload. Test in Task 8 (`TestAPIShipRefusesABinaryReleaseToARootfsAppBeforeTheBody`).
4. Shipping the same source twice under the same version must be a no-op (200), not a 409: the squashfs bytes are deterministic. Tests in Task 6 (`TestWriteSquashfsIsDeterministic`) and Task 8 (`TestAPIShipRootfsReshipIsANoOp`).
5. A failure or Ctrl-C at any point of `--check` must leave no container, volume or image behind on the developer's machine. Test in Task 11 (`TestRootfsCheckCleansUpOnEveryPath`).

---

## File structure

| path | responsibility |
|---|---|
| `approved_rootfs_copy_test.go` | the series' copy gate: inventory, approval before use, applied text, no em dash |
| `internal/release/rootfs.go` | `KindRootfs`, the artifact key and file, `Process`, process names, `ValidWorkerName`, `ValidateProcesses`, `DecodeProcesses`, `ProcessesEqual`, the shared constants, `validateRootfsShape` |
| `internal/release/release.go` | `Manifest.Processes`, `Manifest.Hibernate`, `Manifest.JIT`; `validateManifest` accepts rootfs and calls `validateRootfsShape`; `claimRawShip` calls `establishShipKind` before its first artifact write |
| `internal/release/rootfs_ship.go` | `AppKind`, `AppKindInfo`, `CheckShipKind` and its two error types; the kind marker (`AppKindMarker`, `AppKindMarkerKey`, `readAppKindMarker`, `establishShipKind`); `ShipSpooled`'s body `claimRawShipSpooled`; `putImmutableFrom`; `IsRootfsArtifactKey` |
| `internal/release/claim_app_writes.go` | `ShipSpooled` under the app mutation |
| `internal/hostops/mutation_boundary_putfrom.go` | a create-only rootfs artifact put streams through the claim boundary |
| `internal/runs/runs_test.go` | `MaxReleaseTimeoutSec` is the run maximum |
| `internal/rootfsimage/tree.go` | `Tree`, `Entry`, `ImageConfig`; lookups, the spool, `Newest`, symlink-aware path resolution |
| `internal/rootfsimage/flatten.go` | applying one layer's tar stream: whiteouts, opaque dirs, hardlinks, skipped device files |
| `internal/rootfsimage/oci.go` | OCI layout directories: index, manifest and config selection, digests |
| `internal/rootfsimage/archive.go` | `docker save`/`podman save` archives, OCI-in-tar and the legacy `manifest.json` form |
| `internal/rootfsimage/dir.go`, `dir_unix.go`, `dir_other.go` | plain directory sources; refused off Unix |
| `internal/rootfsimage/mounts.go` | `MountPoints`, `MountFiles`, `AddMountPoints` |
| `internal/rootfsimage/progarch.go` | the program-architecture scan for directory sources |
| `internal/rootfsimage/squashfs.go` | `WriteSquashfs` over the library |
| `internal/rootfsimage/processes.go` | `ApplyImageConfig`, `ResolveCommands`, `JITProgram` |
| `internal/rootfsimage/framework.go` | `FillConsole` |
| `internal/rootfsimage/tar.go` | `Tree.WriteTar`, for importing the tree into a local runtime |
| `internal/rootfsimage/errors.go` | the package's refusal types, each carrying its deck sentence |
| `internal/console/apicli.go` | the named `shipMeta`, the lowered body limit, kind and temporary refusals, the kind check before the body, the hand-off to the rootfs branch |
| `internal/console/apiship_rootfs.go` | `apiShipMaxBytesRootfs`, `shipBody`, `Server.shipRootfsParts` |
| `cli.go` | the rootfs flags on `carlos ship` and the branch into `runShipRootfs`; `mintDirectVersion` extracted |
| `ship_rootfs.go` | `runShipRootfs`, `readProcessesFile`, `buildRootfs`, the direct-mode ship |
| `apimode_rootfs.go` | `apiSession.shipRootfs` |
| `ship_runtime.go` | `containerRuntime`: finding docker or podman, `save`, `importTree`, the image-name source |
| `ship_check.go` | `runRootfsCheck`: volumes, release, web, workers, the report, cleanup |
| `ship_check_probe.go` | the in-container probe mode and `checkProbeBinary` |
| `main.go` | `__rootfs-check-probe` before the dispatch switch, as `__registry-child` is (`main.go:36`) |
| `internal/provision/rootfs_apps_1_census_test.go` | record-write census entries |
| `internal/provision/testdata/plan14-root-reads-rootfs-apps-1.tsv` | the root-read overlay |
| `docs/superpowers/notes/census-proposal-rootfs-apps-1.md` | the proposal for the census owner |

---

## String table (RFS-1)

Placeholders: `<app>` an app name; `<name>` a process name; `<var>` an environment variable name; `<n>`, `<max>`, `<code>`, `<status>` numbers; `<kind>` `binary` or `static`; `<version>` a release version; `<dir>`, `<path>`, `<target>` paths; `<file>` a file path; `<flag>` a flag name without dashes; `<command>` a command as typed; `<framework>` Rails, Laravel or Django; `<size>`, `<memory>` a size such as `612.4MB`; `<platform>` such as `linux/amd64`; `<platforms>` a comma-separated list; `<type>` file or symlink; `<source>` what the person passed to `--rootfs`; `<image>` an image name; `<runtime>` docker or podman; `<reason>` the underlying error; `<duration>` such as `3.2s`; `<seconds>` a whole number; `<ports>` port numbers, comma-separated; `<arch>` such as `amd64`; `<program>` a program name such as `node`. A row's `\n` is a line break inside one literal.

| id | file | text | status |
|---|---|---|---|
| RFS-1-C01 | internal/release/rootfs.go | the processes declare no web process. a rootfs release needs exactly one, named web | approved |
| RFS-1-C02 | internal/release/rootfs.go | <name> is not a process name. use web, release, console, or a worker name: lower-case letters, digits and hyphens, up to 16 characters, starting with a letter | approved |
| RFS-1-C03 | internal/release/rootfs.go | <name> is reserved, so no process can use that name | approved |
| RFS-1-C04 | internal/release/rootfs.go | a rootfs release can declare at most 4 worker processes, and this one declares <n> | approved |
| RFS-1-C05 | internal/release/rootfs.go | the <name> process needs a command: a list of words whose first word is not empty | approved |
| RFS-1-C06 | internal/release/rootfs.go | the <name> process sets <var> in env, which is not a variable name | approved |
| RFS-1-C07 | internal/release/rootfs.go | the <name> process sets <var> in env. names that start with CARLOS_ belong to the platform | approved |
| RFS-1-C08 | internal/release/rootfs.go | the <name> process's working_dir must be an absolute path, and <dir> is not | approved |
| RFS-1-C09 | internal/release/rootfs.go | only the release process takes timeout_sec | approved |
| RFS-1-C10 | internal/release/rootfs.go | the release process's timeout_sec must be between 1 and <max> seconds | approved |
| RFS-1-C11 | internal/release/rootfs.go | the <name> process contains a NUL byte, which no command or variable can hold | approved |
| RFS-1-C12 | internal/release/rootfs.go | the processes are <n> bytes, over the limit of <max> | approved |
| RFS-1-C13 | internal/release/rootfs.go | processes, hibernate and jit belong to rootfs releases only | approved |
| RFS-1-C14 | internal/release/rootfs.go | a rootfs release carries one artifact, rootfs-linux-arm64, and nothing else | approved |
| RFS-1-C15 | internal/release/rootfs.go | a rootfs release cannot declare capabilities | approved |
| RFS-1-C16 | internal/release/rootfs.go | malformed processes block. want the processes object: web, any workers, release and console | approved |
| RFS-1-C17 | internal/release/rootfs.go | processes: null. a rootfs release needs its processes, starting with web | approved |
| RFS-1-C18 | internal/release/rootfs_ship.go | <app> ships <kind> releases (<version> is one), so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create | approved |
| RFS-1-C19 | internal/release/rootfs_ship.go | <app> ships rootfs releases (<version> is one), so it cannot take a <kind> release. ship that release to another app | approved |
| RFS-1-C20 | internal/release/rootfs_ship.go | <app>'s rootfs releases are always on (<version> is one), so this release cannot opt into hibernation. ship it without --hibernate, or use a new app | approved |
| RFS-1-C21 | internal/release/rootfs_ship.go | <app>'s rootfs releases hibernate (<version> is one), so this release must too. ship it with --hibernate, or use a new app | approved |
| RFS-1-C22 | internal/console/apicli.go | invalid kind (want "binary", "static" or "rootfs") | approved |
| RFS-1-C23 | internal/console/apicli.go (a fragment of the temporary-app refusal) | ship a rootfs release to it | approved |
| RFS-1-C24 | internal/console/apiship_rootfs.go | <app> is a control-plane app, so its releases are binaries only | approved |
| RFS-1-C25 | internal/console/apiship_rootfs.go | the request does not say how large the rootfs image is, so nothing was read. update carlos and ship again | approved |
| RFS-1-C26 | internal/console/apiship_rootfs.go | the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again | approved |
| RFS-1-C27 | internal/console/apiship_rootfs.go | a rootfs release ships exactly one file part, named "rootfs-linux-arm64" | approved |
| RFS-1-C28 | internal/console/apiship_rootfs.go | the rootfs part does not match the size the request declared, so nothing was shipped | approved |
| RFS-1-C29 | internal/console/apiship_rootfs.go | version <version> was already shipped with different processes, hibernation or jit. versions are immutable, so ship under a new version | approved |
| RFS-1-C30 | cli.go | an OCI image (a layout directory, a docker save archive or a local image name) or a directory, shipped as a rootfs release | approved |
| RFS-1-C31 | cli.go | JSON file holding the rootfs release's processes: web, any workers, release and console | approved |
| RFS-1-C32 | cli.go | let this rootfs app hibernate when idle. rootfs apps are always on unless their first release opts in | approved |
| RFS-1-C33 | cli.go | run the rootfs image here with Docker or Podman, the way a box would, and ship nothing | approved |
| RFS-1-C34 | ship_rootfs.go | usage: carlos ship --app <a> --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] [--version <sha>] [--label <one line>] [--notes <text> \| --notes-file <file>] [--swap hold] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]\n       carlos ship --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] --check | approved |
| RFS-1-C35 | ship_rootfs.go | --rootfs cannot be combined with --<flag> | approved |
| RFS-1-C36 | ship_rootfs.go | --rootfs takes the image or directory as its value, so leave the other arguments off | approved |
| RFS-1-C37 | ship_rootfs.go | --rootfs needs --processes, a JSON file holding the release's processes | approved |
| RFS-1-C38 | ship_rootfs.go | --<flag> works only with --rootfs | approved |
| RFS-1-C39 | ship_rootfs.go | --processes <file>: <reason> | approved |
| RFS-1-C40 | ship_rootfs.go | filled in console: <command>, because this looks like a <framework> app. declare console in --processes to choose another | approved |
| RFS-1-C41 | ship_rootfs.go | left out <n> device files, sockets and pipes: a rootfs image cannot carry them | approved |
| RFS-1-C42 | ship_rootfs.go | built the rootfs image: <size>, <n> files. | approved |
| RFS-1-C43 | ship_rootfs.go | the rootfs image is <size>, over the 2 GiB one release can carry. make the image smaller and ship again | approved |
| RFS-1-C44 | apimode_rootfs.go | this console does not take rootfs releases yet. update the console, then ship again | approved |
| RFS-1-C45 | internal/rootfsimage/errors.go | this image is built for <platform>, and boxes run linux/arm64. rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64 | approved |
| RFS-1-C46 | internal/rootfsimage/errors.go | this image has no linux/arm64 variant (it has <platforms>). rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64 | approved |
| RFS-1-C47 | internal/rootfsimage/errors.go | <path> is a program built for <platform>, and boxes run linux/arm64. build the directory's programs for linux/arm64 | approved |
| RFS-1-C48 | internal/rootfsimage/errors.go | the <name> process runs <command>, which the image does not have. commands are looked up in the process's PATH, or from its working_dir when they contain a slash | approved |
| RFS-1-C49 | ship_runtime.go | <source> is not a file, a directory or a local image | approved |
| RFS-1-C50 | internal/rootfsimage/errors.go | <source> is not an OCI image, a docker save archive or a directory | approved |
| RFS-1-C51 | internal/rootfsimage/errors.go | the image has an entry outside its root (<path>), so it was not shipped | approved |
| RFS-1-C52 | internal/rootfsimage/errors.go | the image has <path> as a <type>, and boxes mount a directory there. remove it from the image | approved |
| RFS-1-C53 | internal/rootfsimage/errors.go | the image links <path> to <target>, which is not a file in the image | approved |
| RFS-1-C54 | internal/rootfsimage/errors.go | the image sets <var> in its environment. names that start with CARLOS_ belong to the platform, so remove it from the image | approved |
| RFS-1-C55 | internal/rootfsimage/errors.go | the source holds <n> images. keep one image and ship that | approved |
| RFS-1-C56 | internal/rootfsimage/dir_other.go | a directory can be shipped as a rootfs only from Linux or macOS, which keep file modes. ship an OCI image instead | approved |
| RFS-1-C57 | ship_runtime.go | --check runs the image with Docker or Podman, and neither is installed here | approved |
| RFS-1-C58 | ship_runtime.go | <source> is not a file or a directory, and there is no Docker or Podman here to export it as an image | approved |
| RFS-1-C59 | ship_runtime.go | could not export <image> with <runtime>: <reason> | approved |
| RFS-1-C60 | ship_check.go | checking the image with <runtime>: read-only root, <memory> of memory, <seconds> s for web to answer | approved |
| RFS-1-C61 | ship_check.go | this machine is <arch>, so the arm64 image runs under emulation and starts slower than on a box | approved |
| RFS-1-C62 | ship_check.go | the arm64 image cannot run here. install emulation for arm64 (qemu and binfmt), or run the check on an arm64 machine | approved |
| RFS-1-C63 | ship_check.go | release finished in <duration> | approved |
| RFS-1-C64 | ship_check.go | release exited with status <code>. its last lines: | approved |
| RFS-1-C65 | ship_check.go | release did not finish within <duration> | approved |
| RFS-1-C66 | ship_check.go | web answered GET / with <status> after <duration> | approved |
| RFS-1-C67 | ship_check.go | web did not answer GET / on CARLOS_SOCKET within <duration> | approved |
| RFS-1-C68 | ship_check.go | web listens on port <ports> instead of the socket. serve HTTP on the unix socket at CARLOS_SOCKET | approved |
| RFS-1-C69 | ship_check.go | web answered GET / with <status>. health needs an answer below 500 | approved |
| RFS-1-C70 | ship_check.go | <name> exited with status <code>. its last lines: | approved |
| RFS-1-C71 | ship_check.go | <name> ran out of memory. a rootfs instance's tier allows <memory> | approved |
| RFS-1-C72 | ship_check.go | <name> tried to write outside its instance directory. the root is read-only, so write under <dir> or /tmp | approved |
| RFS-1-C73 | ship_check.go | <name> is still running after <duration> | approved |
| RFS-1-C74 | ship_check.go | the image passed the local check. a box also applies its egress fence and its own limits, so this is a convenience, not a guarantee | approved |
| RFS-1-C75 | ship_check.go | the image failed the local check | approved |
| RFS-1-C76 | ship_check_probe.go | --check needs a linux build of carlos to probe the socket from inside the container, and this one is a development build. use a released carlos, or set CARLOS_CHECK_PROBE to a linux carlos binary | approved |
| RFS-1-C77 | ship_check_probe.go | could not fetch the linux build of carlos for the check: <reason> | approved |
| RFS-1-C78 | internal/rootfsimage/errors.go | the image data <digest> does not match its digest, so it was not shipped | approved |
| RFS-1-C79 | internal/console/apicli.go | could not check this app's releases. nothing was shipped. try again | approved |
| RFS-1-C80 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made it an app for <kind> releases, so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create | approved |
| RFS-1-C81 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made it an app for rootfs releases, so it cannot take a <kind> release. ship that release to another app | approved |
| RFS-1-C82 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made its rootfs releases always on, so this release cannot opt into hibernation. ship it without --hibernate, or use a new app | approved |
| RFS-1-C83 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made its rootfs releases hibernate, so this release must too. ship it with --hibernate, or use a new app | approved |
| RFS-1-C84 | cli.go | let this rootfs release's processes run a JIT compiler, as Node, Bun, Deno, the JVM and Ruby's YJIT need. without it a box never lets memory be writable and executable at once | approved |
| RFS-1-C85 | ship_check.go | the <name> process runs <program>, which needs a JIT, and this release does not declare one. it passes here but stops at start on a box. ship it with --jit | approved |
| RFS-1-C86 | internal/rootfsimage/errors.go | the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again | approved |
| RFS-1-C87 | internal/rootfsimage/errors.go | <path> is over 2 GiB, the largest file a rootfs image can hold. make it smaller and ship again | approved |
| RFS-1-C88 | ship_runtime.go | the CARLOS_CONTAINER_RUNTIME value must be docker or podman | approved |
| RFS-1-C89 | ship_rootfs.go | --check ships nothing, so it cannot be combined with --<flag> | approved |
| RFS-1-C90 | internal/rootfsimage/errors.go | the image path <path> follows more than 40 symlinks, so it was not shipped | approved |
| RFS-1-C91 | internal/rootfsimage/errors.go | the image has more than <n> entries, so it was not shipped | approved |
| RFS-1-C92 | internal/rootfsimage/errors.go | the image's layers are too large, so it was not shipped | approved |
| RFS-1-C93 | internal/rootfsimage/errors.go | the image's files are over <n> bytes, so it was not shipped | approved |
| RFS-1-C94 | internal/rootfsimage/errors.go | the image lists more than <n> index entries, so it was not shipped | approved |
| RFS-1-C95 | internal/rootfsimage/errors.go | the image data <digest> is <size> bytes, over the <max>-byte limit | approved |
| RFS-1-C96 | internal/rootfsimage/errors.go | the image file <name> is <size> bytes, over the <max>-byte limit | approved |
| RFS-1-C97 | internal/rootfsimage/errors.go | the archive has more than <n> entries, so it was not shipped | approved |
| RFS-1-C98 | internal/rootfsimage/archive.go | the archive is missing <name> | approved |
| RFS-1-C99 | internal/console/seedscratch.go | another copy or upload is running in this account. try again when it finishes | approved |

RFS-1-C78's `<digest>` is a `sha256:<hex>` digest. RFS-1-C80 to C83 are the first-ship forms of C18 to C21: the app has no other release, and its kind marker (deviation 10) names the ship that fixed its kind, which may not have published, so they never say "is one". RFS-1-C85 is a warning: it does not fail the check. Kept out of the table on purpose (diagnostics, not human text): the probe's one-line JSON on stdout, `validateManifest`'s existing terse messages, store errors wrapped for logs. RFS-1-C86 and C87 were added in the build (Task 6, the controller ruling on strings found in the build), for the Luna pass at the end of Plan 1: C86 is the writer's refusal when the image passes 2 GiB while it is written (the text of C26), C87 its refusal of a single file over 2 GiB before anything is written. RFS-1-C88 was added in the build (Task 10, the controller ruling on strings found in the build): the refusal of a CARLOS_CONTAINER_RUNTIME that names neither runtime. RFS-1-C89 was added in the build (Task 11, the controller ruling on strings found in the build): --check refuses a flag only a ship uses (--app, --version, --label, --notes, --notes-file, --swap, --console, --destination, --account, --account-id, --registry, --message, --no-prompt) rather than ignore it. RFS-1-C90 to C98 were added by the Luna pass on the Plan 1 build strings (docs/superpowers/plans/LUNA-COPY-REVIEW-ROOTFS-PLAN1-BUILD.md), which also changed C32, C55, C78 and C88: C90 is the refusal of a path past 40 symlinks (C53 keeps the hardlink refusal), C91 to C97 are the refusals of a source past the tree's bounds (errTooLarge), C98 is an archive missing a file its index or manifest names. RFS-1-C99 was added after the Plan 1 final review: the per-account refusal of the scratch pool names no app, so an app-scoped credential is not told that a sibling app exists (the apiAccountAppSaying rule); the per-app refusal (SD-N28) is unchanged.

---

### Task 1: The copy gate and Paul's review

This is the series' first task. No task of any rootfs plan writes a user-facing string until it is merged with every row of the deck approved.

**Files:**
- Create: `approved_rootfs_copy_test.go`
- Modify: `approved_moves_copy_test.go:149-198` (`parseCopyTable` becomes a wrapper over `parseCopyTableStatuses`; Astra R2 finding 5)
- Modify: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (statuses and Paul's edits)

**Interfaces:**
- Consumes: `parseCopyTable(src, name string, ids *regexp.Regexp, idKind string) ([]copyRow, error)` (`approved_moves_copy_test.go:149`), `checkMovesInventory(rows []copyRow, want []string) []string` (`:211`), `checkMovesNoEmDash(rows []copyRow) []string` (`:785`), `reportAll(t *testing.T, problems []string)` (`:820`), `checkRunBuilt(rows []copyRow, built []string) []string`, `builtRows(rows []copyRow, built []string) []copyRow`, `checkRunApplied(rows []copyRow, root string) []string` (all `approved_run_copy_test.go`, package `main`).
- Produces: `rootfsCopyRecordPath`, `rootfsCopyIDPattern`, `rootfsCopyIDs []string` (the deck's inventory, pinned), `rootfsCopyStruck []string` (the struck rows, pinned), `rootfsCopyStatuses`, `parseCopyTableStatuses` (in `approved_moves_copy_test.go`), `rootfsCopyBuilt []string` (empty here; every later task of every rootfs plan appends), `mustParseRootfsRecord(t) []copyRow`.

- [ ] **Step 0: Confirm the deck exists**

Run: `test -f docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md && grep -c '^| RFS-' docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`
Expected: 372, the deck's "Counts" total (this plan's 85 rows included), and `grep -c '| struck |$'` on the same file prints 0. If the file is missing, stop: the orchestrator assembles it from the six plans' tables, and this task cannot pin an inventory that does not exist.

- [ ] **Step 1: Write the gate**

Create `approved_rootfs_copy_test.go`, the db forward gate's shape (`approved_db_forward_copy_test.go`):

```go
// approved_rootfs_copy_test.go
package main

// The copy gate of the rootfs apps series (Plan 1 Task 1), over the one deck
// every rootfs plan's string table was assembled into:
//
//   - TestRootfsCopyRecordIsComplete: the deck names exactly rootfsCopyIDs;
//   - TestRootfsCopyHasNoEmDash;
//   - TestRootfsBuiltCopyIsApproved: an id in rootfsCopyBuilt is an approved
//     row, so no pending string reaches code or docs;
//   - TestRootfsBuiltCopyIsApplied: a built row's text is in the file it names.
const rootfsCopyRecordPath = "docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md"

// Canonical ids only: two digits from C01 to C99, three digits from C100
// (Plan 4 runs to RFS-4-C138). No leading zero on a three-digit id, no C00.
var rootfsCopyIDPattern = regexp.MustCompile(`^RFS-[1-6]-C(0[1-9]|[1-9][0-9]{1,2})$`)

// rootfsCopyIDs is the deck's inventory, pinned as a literal list in the
// deck's order: RFS-1-C01 to RFS-1-C85, then each later plan's rows. A
// struck row stays in it: the deck keeps the row for history.
var rootfsCopyIDs = []string{ /* every id in the deck, in order */ }

// rootfsCopyStruck is every id the deck marks struck, pinned, so a row can
// neither become struck nor stop being struck without this list changing in
// the same commit. Empty at Task 1: RFS-1-C15 and RFS-3-C28 are live until
// Plan 5 Task 2a and Plan 6 Task 16 strike them.
var rootfsCopyStruck = []string{}

// rootfsCopyStatuses are the statuses the deck may carry. struck is the
// rootfs deck's own: a struck row is never reviewed, never built and never
// checked as applied. The older decks keep parseCopyTable's two statuses.
var rootfsCopyStatuses = []string{"pending", "approved", "struck"}

// rootfsCopyBuilt is every id whose text the code or docs carry. The task
// that writes a row's text adds its id here in the same commit, once Paul
// has approved the row.
var rootfsCopyBuilt = []string{}

func TestRootfsCopyIDPattern(t *testing.T) {
	for _, ok := range []string{"RFS-1-C01", "RFS-6-C99", "RFS-4-C100", "RFS-4-C138"} {
		if !rootfsCopyIDPattern.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"RFS-1-C1", "RFS-7-C01", "RFS-0-C01", "RFS-1-C00", "RFS-1-C001", "RFS-4-C0100", "RFS-4-C1000", "RUN-C1", "rfs-1-c01"} {
		if rootfsCopyIDPattern.MatchString(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

// The real deck, not a fixture (Astra R2 finding 5): it parses under the
// rootfs statuses, holds three-digit ids, and its struck rows are exactly
// rootfsCopyStruck.
func TestRootfsCopyDeckParses(t *testing.T) {
	rows := mustParseRootfsRecord(t)
	if len(rows) != len(rootfsCopyIDs) {
		t.Fatalf("the deck has %d rows, the inventory %d", len(rows), len(rootfsCopyIDs))
	}
	var three bool
	var struck []string
	for _, r := range rows {
		three = three || r.ID == "RFS-4-C100"
		if r.Status == "struck" {
			struck = append(struck, r.ID)
		}
	}
	if !three {
		t.Error("the deck has no RFS-4-C100: three-digit ids did not parse")
	}
	if !slices.Equal(struck, rootfsCopyStruck) {
		t.Errorf("struck rows %v, pinned %v", struck, rootfsCopyStruck)
	}
	// The older decks' parser still refuses the rootfs-only status.
	src := "| id | file | text | status |\n|---|---|---|---|\n| RFS-1-C01 | a.go | one | struck |\n"
	if _, err := parseCopyTable(src, "x.md", rootfsCopyIDPattern, "an RFS-<plan>-C<nn>"); err == nil || !strings.Contains(err.Error(), "neither pending nor approved") {
		t.Errorf("parseCopyTable accepted struck: %v", err)
	}
}
```

with `mustParseRootfsRecord` (reads the file, `parseCopyTableStatuses(..., rootfsCopyIDPattern, "an RFS-<plan>-C<nn>", rootfsCopyStatuses...)`), and the four tests over `checkMovesInventory`, `checkMovesNoEmDash`, `checkRunBuilt` and `checkRunApplied`. `TestRootfsBuiltCopyIsApplied` replaces a row's literal `\n` with a newline before checking (RFS-1-C34 is two lines), as `TestDBForwardBuiltCopyIsApplied` does. `checkRunBuilt` already refuses a built id whose row is not `approved`, so a struck row in `rootfsCopyBuilt` fails `TestRootfsBuiltCopyIsApproved` ("is built but struck"), and `checkRunApplied` only ever sees built rows, so a struck row is never checked as applied.

The parser change (in `approved_moves_copy_test.go`, the one edit outside the new file): `parseCopyTable(src, name, ids, idKind)` becomes a one-line wrapper over `parseCopyTableStatuses(src, name string, ids *regexp.Regexp, idKind string, statuses ...string) ([]copyRow, error)` with `"pending", "approved"`, and the status check becomes `!slices.Contains(statuses, r.Status)`. The wrapper keeps today's refusal text exactly (`which is neither pending nor approved`, pinned by `approved_moves_copy_test.go:878-879`); the variadic form says `which is not one of <statuses joined by ", ">`. Every existing deck keeps its two statuses.

- [ ] **Step 2: Run it**

Run: `nice -n 10 go test . -run 'TestRootfsCopy|TestRootfsBuilt|TestMovesCopy|TestParseMovesCopyTable|TestRunCopy' -count=1`
Expected: PASS (every row pending, none struck, nothing built; the older decks' gates unchanged).

- [ ] **Step 3: Commit the gate**

```bash
git add approved_rootfs_copy_test.go approved_moves_copy_test.go
git commit -m "rootfs: the series copy gate (Plan 1 Task 1)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

- [ ] **Step 4: Paul's copy review**

Note: the deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review; see the deck header), so the gate's approval step is satisfied. Do not launch the review again for this deck; Step 5's edits are already applied and every row is `approved`, so skip to the Run line under Step 5. A row added after 2026-10-24 still goes through the review.

Invoke the `copy-review` skill with every live row of the deck (every row not `struck`; none is at this point), grouped by plan and, within this plan, by the file column, with the placeholder key above as context. Paul reviews the whole series in one pass. **Stop here until Paul has submitted the review.** Read the review's `result.json` before restarting the review server for any reason: a relaunch deletes it.

- [ ] **Step 5: Apply the review verbatim**

For every row: the text cell becomes Paul's text exactly, the status `approved`. A row Paul strikes gets the status `struck` and a file-cell note `(struck in Paul's review)`, stays in the deck and in `rootfsCopyIDs`, joins `rootfsCopyStruck`, and the task that names it drops the string. A later plan that supersedes an approved row does the same in the commit that removes the string (Plan 5 Task 2a for RFS-1-C15, Plan 6 Task 16 for RFS-3-C28), and drops the id from `rootfsCopyBuilt`. An added row takes the next free id of its plan and joins `rootfsCopyIDs`. No em dash.

Run: `nice -n 10 go test . -run 'TestRootfsCopy|TestRootfsBuilt' -count=1`
Expected: PASS.

- [ ] **Step 6: Commit the approved deck**

```bash
git add docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md approved_rootfs_copy_test.go
git commit -m "rootfs: the copy deck, approved by Paul

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: The manifest's rootfs kind

**Files:**
- Create: `internal/release/rootfs.go`, `internal/release/rootfs_test.go`
- Modify: `internal/release/release.go:51` (the kind comment), `:105` (three fields after `Capabilities`), `:332-334` (the kind rule)
- Modify: `internal/release/golden_test.go` (one test after `:227`), `internal/runs/runs_test.go` (one test)
- Modify: `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` += RFS-1-C01 to RFS-1-C17)

**Interfaces:**
- Produces, in package `release` (the refusals format a name, a variable name or a directory with `%q` in C02, C03, C06 and C08, and with `%s` or `%d` elsewhere):
  - `const KindRootfs = "rootfs"`, `RootfsArtifactKey = "rootfs-linux-arm64"`, `RootfsArtifactFile = "rootfs.squashfs"`
  - `const ProcessWeb = "web"`, `ProcessRelease = "release"`, `ProcessConsole = "console"`, `MaxWorkers = 4`
  - `const DefaultReleaseTimeoutSec = 600`, `MaxReleaseTimeoutSec = 6 * 60 * 60`, `MaxProcessesBytes = 32 << 10`
  - `const MaxRootfsBytes int64 = 2 << 30`, `RootfsHealthTimeout = 120 * time.Second`
  - `type Process struct` exactly as the contract writes it
  - `Manifest.Processes map[string]Process \`json:"processes,omitempty"\``, `Manifest.Hibernate bool \`json:"hibernate,omitempty"\``, `Manifest.JIT bool \`json:"jit,omitempty"\`` (R11: every process of the release runs without `MemoryDenyWriteExecute`; Plan 2 reads it from the root-staged manifest)
  - `func ValidWorkerName(name string) bool`
  - `func ValidateProcesses(procs map[string]Process) error`
  - `func DecodeProcesses(raw []byte) (map[string]Process, error)` (strict: `DisallowUnknownFields`; `null` refused with RFS-1-C17; any other decode error is RFS-1-C16)
  - `func ProcessesEqual(a, b map[string]Process) bool` (canonical JSON encodings compared, as `shipCapabilitiesMatch` does; `encoding/json` sorts map keys)
  - `var ErrRootfsFieldsOnly = errors.New(<RFS-1-C13>)`

- [ ] **Step 1: Write the failing tests**

In `internal/release/rootfs_test.go`:

```go
func rootfsManifest() *Manifest {
	return &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: KindRootfs,
		Artifacts: map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile, SHA256: strings.Repeat("a", 64), Size: 1}},
		Processes: map[string]Process{
			"web":    {Command: []string{"bundle", "exec", "puma", "-C", "config/puma.rb"}},
			"worker": {Command: []string{"bin/jobs"}},
			"release": {Command: []string{"bin/rails", "db:migrate"}, TimeoutSec: 900},
		}}
}

func TestValidWorkerName(t *testing.T) {
	for _, ok := range []string{"worker", "jobs", "a", "sidekiq-2", "q0123456789abcde"} {
		if !ValidWorkerName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "web", "release", "console", "seed", "Worker", "2jobs", "-jobs",
		"jobs_2", "q0123456789abcdef", "jobs.1", "jöbs"} {
		if ValidWorkerName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidateProcesses(t *testing.T) {
	web := Process{Command: []string{"bin/web"}}
	cases := []struct {
		name  string
		procs map[string]Process
		want  string // "" = valid; else the start of the deck row
	}{
		{"web alone", map[string]Process{"web": web}, ""},
		{"every kind", map[string]Process{"web": web, "release": {Command: []string{"bin/rails", "db:migrate"}},
			"console": {Command: []string{"bin/rails", "console"}}, "jobs": {Command: []string{"bin/jobs"}}}, ""},
		{"no web", map[string]Process{"jobs": web}, "the processes declare no web process"},
		{"bad name", map[string]Process{"web": web, "Jobs": web}, `"Jobs" is not a process name`},
		{"reserved", map[string]Process{"web": web, "seed": web}, `"seed" is reserved`},
		{"five workers", map[string]Process{"web": web, "a": web, "b": web, "c": web, "d": web, "e": web}, "a rootfs release can declare at most 4 worker processes, and this one declares 5"},
		{"empty command", map[string]Process{"web": {}}, "the web process needs a command"},
		{"empty first word", map[string]Process{"web": {Command: []string{"", "x"}}}, "the web process needs a command"},
		{"bad env name", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"1X": "y"}}}, `the web process sets "1X" in env, which is not a variable name`},
		{"platform env", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"CARLOS_DB": "/x"}}}, "the web process sets CARLOS_DB in env. names that start with CARLOS_"},
		{"relative dir", map[string]Process{"web": {Command: web.Command, WorkingDir: "app"}}, `the web process's working_dir must be an absolute path, and "app" is not`},
		{"unclean dir", map[string]Process{"web": {Command: web.Command, WorkingDir: "/app/../x"}}, "the web process's working_dir must be an absolute path"},
		{"timeout on web", map[string]Process{"web": {Command: web.Command, TimeoutSec: 5}}, "only the release process takes timeout_sec"},
		{"timeout too long", map[string]Process{"web": web, "release": {Command: web.Command, TimeoutSec: MaxReleaseTimeoutSec + 1}}, "the release process's timeout_sec must be between 1 and 21600 seconds"},
		{"negative timeout", map[string]Process{"web": web, "release": {Command: web.Command, TimeoutSec: -1}}, "the release process's timeout_sec must be between 1 and 21600 seconds"},
		{"nul in arg", map[string]Process{"web": {Command: []string{"bin/web", "a\x00b"}}}, "the web process contains a NUL byte"},
		{"nul in env value", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"X": "a\x00"}}}, "the web process contains a NUL byte"},
		{"too big", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"X": strings.Repeat("x", MaxProcessesBytes)}}}, "the processes are "},
	}
	for _, c := range cases {
		err := ValidateProcesses(c.procs)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestValidateManifestRootfsRules(t *testing.T) {
	if err := validateManifest(rootfsManifest()); err != nil {
		t.Fatalf("a valid rootfs manifest refused: %v", err)
	}
	withJIT := rootfsManifest()
	withJIT.JIT = true
	if err := validateManifest(withJIT); err != nil {
		t.Fatalf("a rootfs manifest with jit refused: %v", err)
	}
	for name, mut := range map[string]func(*Manifest){
		"no processes":     func(m *Manifest) { m.Processes = nil },
		"binary key":       func(m *Manifest) { m.Artifacts = map[string]Artifact{"linux-arm64": m.Artifacts[RootfsArtifactKey]} },
		"a second key":     func(m *Manifest) { m.Artifacts["linux-arm64"] = m.Artifacts[RootfsArtifactKey] },
		"another file":     func(m *Manifest) { a := m.Artifacts[RootfsArtifactKey]; a.File = "image.sqfs"; m.Artifacts[RootfsArtifactKey] = a },
		"capabilities":     func(m *Manifest) { m.Capabilities = &caps.Set{} },
		"a program stamp":  func(m *Manifest) { m.Program = "example.com/shop" },
	} {
		m := rootfsManifest()
		mut(m)
		if err := validateManifest(m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	bin := &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: strings.Repeat("a", 64), Size: 1}}}
	for name, mut := range map[string]func(*Manifest){
		"processes": func(m *Manifest) { m.Processes = rootfsManifest().Processes },
		"hibernate": func(m *Manifest) { m.Hibernate = true },
		"jit":       func(m *Manifest) { m.JIT = true },
	} {
		m := *bin
		mut(&m)
		if err := validateManifest(&m); !errors.Is(err, ErrRootfsFieldsOnly) {
			t.Errorf("binary with %s: err = %v, want ErrRootfsFieldsOnly", name, err)
		}
	}
}

// legacyKindRule64a002c8 is validateManifest's kind check as main had it at
// 64a002c8 (release.go:332), verbatim. Every box released before rootfs apps
// runs it on every manifest it reads (GetManifestRaw, release.go:727), and a
// refusal there fails ensureStaged: nothing is staged or pointed (spec C2).
func legacyKindRule64a002c8(m *Manifest) error {
	if m.Kind != "binary" && m.Kind != "static" {
		return fmt.Errorf("invalid kind %q (binary | static)", m.Kind)
	}
	return nil
}

func TestTheOldKindRuleRefusesARootfsManifest(t *testing.T) {
	m := rootfsManifest()
	if err := validateManifest(m); err != nil {
		t.Fatalf("the new rule refuses the fixture: %v", err)
	}
	if err := legacyKindRule64a002c8(m); err == nil {
		t.Fatal("the old kind rule accepts a rootfs manifest")
	}
	// The frozen copy is honest: the base commit's source holds that rule.
	out, err := exec.Command("git", "show", "64a002c8:internal/release/release.go").Output()
	if err != nil {
		t.Skipf("the base commit is not in this checkout (a shallow clone?): %v", err)
	}
	if !bytes.Contains(out, []byte("if m.Kind != \"binary\" && m.Kind != \"static\" {\n\t\treturn fmt.Errorf(\"invalid kind %q (binary | static)\", m.Kind)")) {
		t.Fatal("64a002c8's validateManifest no longer holds the rule legacyKindRule64a002c8 copies")
	}
}

// errLegacyNoBuild stands for the old stage pass's "no build for this
// platform, skipping" refusal (adopt.go:2373-2375 at 64a002c8).
var errLegacyNoBuild = errors.New("legacy stage rule: no build for this platform")

// legacyStagePick64a002c8 is stageFrom's artifact pick as main had it at
// 64a002c8 (adopt.go:2327 and :2373-2375): the GOOS-GOARCH key and nothing
// else, whatever the manifest's kind. Frozen here (Astra R2 finding 6): an
// old box runs this rule forever, while Plan 2 changes the current
// ensureStaged to stage rootfs images, so the old rule cannot be tested
// through today's code.
func legacyStagePick64a002c8(m *Manifest, platform string) (Artifact, error) {
	art, hasBuild := m.Artifacts[platform]
	if !hasBuild {
		return Artifact{}, errLegacyNoBuild
	}
	return art, nil
}

// C2's second half, against the frozen old rule: even an old box that
// somehow parsed a rootfs manifest finds no build on any platform and
// stages nothing. The current binary-row refusal is Plan 2 Task 3's, at the
// adopt pass that receives the row.
func TestTheOldStageRuleFindsNoBuildInARootfsManifest(t *testing.T) {
	m := rootfsManifest()
	for _, platform := range []string{"linux-arm64", "linux-amd64", "darwin-arm64"} {
		if _, err := legacyStagePick64a002c8(m, platform); !errors.Is(err, errLegacyNoBuild) {
			t.Errorf("%s: the old rule picked a build from a rootfs manifest: %v", platform, err)
		}
	}
	bin := &Manifest{Kind: "binary", Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64"}}}
	if a, err := legacyStagePick64a002c8(bin, "linux-arm64"); err != nil || a.File != "linux-arm64" {
		t.Fatalf("the frozen copy no longer picks a binary build: %+v %v", a, err)
	}
	// The frozen copy is honest: the base commit's source holds that pick.
	out, err := exec.Command("git", "show", "64a002c8:internal/release/adopt.go").Output()
	if err != nil {
		t.Skipf("the base commit is not in this checkout (a shallow clone?): %v", err)
	}
	for _, line := range []string{"art, hasBuild := m.Artifacts[adoptPlatform]", "if !hasBuild {"} {
		if !bytes.Contains(out, []byte(line)) {
			t.Fatalf("64a002c8's adopt.go no longer holds %q, which legacyStagePick64a002c8 copies", line)
		}
	}
}
```

`putRootfsRelease(t, s, acct, app, ver string, body []byte)` is `putRawRelease`'s shape (`demand_test.go:18`): the artifact at `ArtifactKey(acct, app, ver, RootfsArtifactFile)`, then a manifest with kind `rootfs`, the one `rootfs-linux-arm64` artifact and a `web` process. Task 3 and later tasks seed history with it.

In `golden_test.go`, `TestYesterdaysManifestParsesWithNoProcesses`: yesterday's binary manifest bytes parse with `Processes == nil`, `Hibernate == false` and `JIT == false`, and `json.MarshalIndent` of the parsed value contains none of `"processes"`, `"hibernate"` and `"jit"`.

In `internal/runs/runs_test.go`:

```go
func TestReleaseTimeoutMaxIsTheRunMax(t *testing.T) {
	if got := time.Duration(release.MaxReleaseTimeoutSec) * time.Second; got != MaxTimeout {
		t.Fatalf("release.MaxReleaseTimeoutSec = %v, runs.MaxTimeout = %v: spec §5.2.1 caps release at the carlos run maximum", got, MaxTimeout)
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test ./internal/release/ ./internal/runs/ -run 'TestValidWorkerName|TestValidateProcesses|TestValidateManifestRootfsRules|TestTheOldKindRule|TestTheOldStageRule|TestYesterdaysManifestParsesWithNoProcesses|TestReleaseTimeoutMax' -count=1`
Expected: FAIL to compile (`KindRootfs`, `Process`, `ValidWorkerName` undefined).

- [ ] **Step 3: Implement `internal/release/rootfs.go` and the two `release.go` edits**

`ValidWorkerName`: the contract's pattern, then not one of `web`, `release`, `console`, `seed`. `ValidateProcesses` checks in this order and returns the first refusal: web present (C01); each name in sorted order is `web`, `release`, `console` or a valid worker, with `seed` answered by C03 and anything else by C02; worker count (C04); per process, sorted by name: command (C05), NUL bytes anywhere in command, env keys and values, or working dir (C11), env names `^[A-Za-z_][A-Za-z0-9_]*$` (C06) and not `CARLOS_`-prefixed (C07), working dir empty or absolute and `path.Clean`-equal (C08), timeout only on `release` (C09) and in `1..MaxReleaseTimeoutSec` when set (C10); last, the JSON encoding's length against `MaxProcessesBytes` (C12).

`validateRootfsShape(m *Manifest) error`, called from `validateManifest` right after the kind check: for a non-rootfs manifest, `Processes != nil || Hibernate || JIT` is `ErrRootfsFieldsOnly`; for a rootfs manifest, exactly one artifact, keyed `RootfsArtifactKey` with `File == RootfsArtifactFile` (C14), `Capabilities == nil` (C15), `Program == "" && !ProgramChange`, then `ValidateProcesses`. The kind rule at `release.go:332` becomes a switch over `binary`, `static`, `KindRootfs`, keeping the terse message with `| rootfs` added (a diagnostic, not a deck row; the console's own sentence is RFS-1-C22).

Before committing, list every parser of the manifest (`grep -rn 'release.Manifest\b\|\*Manifest\b' --include=*.go`) and confirm each tolerates kind `rootfs`: the adopt pass skips it on the artifact key (`adopt.go:2327`), `StampProgram` skips a non-binary (`program.go:196`), `signedhead.go:23` and `materialize.go:112` are kind-guarded, `carlos releases` prints the kind (`cli.go:2932`). Note any other in the commit message.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command.
Expected: PASS (`TestTheOldKindRuleRefusesARootfsManifest` and `TestTheOldStageRuleFindsNoBuildInARootfsManifest` may report SKIP only where the base commit is absent).

- [ ] **Step 5: Commit**

```bash
git add internal/release/rootfs.go internal/release/rootfs_test.go internal/release/release.go internal/release/golden_test.go internal/runs/runs_test.go approved_rootfs_copy_test.go
git commit -m "release: the rootfs kind, its processes and the shape rule (rootfs Plan 1 Task 2)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: Kind and hibernation fixed at ship, and a ship that streams from disk

**Files:**
- Create: `internal/release/rootfs_ship.go`, `internal/release/rootfs_ship_test.go`
- Modify: `internal/release/claim_app_writes.go:16-21` (a `ShipSpooled` beside `Ship`), `internal/release/release.go:631-678` (`claimRawShip` calls `establishShipKind` after `validateManifest`, before the first `putImmutable`)
- Modify: `internal/hostops/mutation_boundary_putfrom.go:21-45` and `:50-60` (the streaming exception), test in `internal/hostops/mutation_boundary_putfrom_test.go`
- Create: `internal/provision/rootfs_apps_1_census_test.go`; Modify: `internal/provision/plan9_b8_census_test.go:369` (call the new inventory)
- Modify: `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` += RFS-1-C18 to RFS-1-C21, RFS-1-C80 to RFS-1-C83)

**Interfaces:**
- Consumes: `VersionCandidates(ctx, s, acct, app string, max int) ([]string, bool, error)` (`candidates.go:41`), `GetQualified`, `ManifestKey`, `ArtifactKey(acct, app, version, file string) string` (`release.go:244`), `PutObjectFrom` (`store.go:326`), `OpenObject`, `putImmutable` (`release.go:691`), `validateManifest`, `WithAppMutation` (`app_mutation.go:12`).
- Produces:
  - `type AppKindInfo struct{ Kind, Version string; Hibernate bool }` (`Kind == ""`: the app has no release)
  - `func AppKind(ctx context.Context, s Store, acct, app string) (AppKindInfo, error)`: the series' one reader of an app's kind (deviation 5); Plan 4 consumes it
  - `func CheckShipKind(ctx context.Context, s Store, acct string, m *Manifest) error`
  - `type KindConflictError struct{ App, Have, HaveVersion, Want string; FirstShip bool }` (Error: C18 when `Want == KindRootfs`, else C19; with `FirstShip`, C80 and C81)
  - `type HibernateConflictError struct{ App, HaveVersion string; Hibernate, FirstShip bool }` (Error: C20 when the app's releases are always on, C21 when they hibernate; with `FirstShip`, C82 and C83)
  - `type AppKindMarker struct{ Schema int \`json:"schema"\`; Account string \`json:"account"\`; App string \`json:"app"\`; Kind string \`json:"kind"\`; Hibernate bool \`json:"hibernate,omitempty"\`; Version string \`json:"version"\`; CreatedAt time.Time \`json:"created_at"\` }` (deviation 10; `Schema` 1; `Kind` and `Version` are the first ship's manifest's)
  - `func AppKindMarkerKey(acct, app string) string` (`appPrefix(acct, app) + "kind.json"`)
  - `func readAppKindMarker(ctx context.Context, s Store, acct, app string) (*AppKindMarker, error)`: `(nil, nil)` when absent; a body that does not decode strictly, has another schema, or names another account or app is an error (fail closed, never skipped)
  - `func establishShipKind(ctx context.Context, s Store, acct string, m *Manifest) error`: the kind check at publication, and the create-only marker write for an app's first ship
  - `func EstablishedKind(ctx context.Context, s Store, acct, app string) (AppKindInfo, error)` (Astra R2 finding 2): `AppKind`, and when it answers `Kind == ""`, the kind marker's `{Kind, Version, Hibernate}` (`readAppKindMarker`; a bad marker is an error, fail closed). The reader for a door that must honour a first ship whose publication is incomplete: Plan 4's instance create, placement and first-rootfs-ship refusal. `AppKind` itself still reads manifests only (deviation 5)
  - `func EstablishFirstKind(ctx context.Context, s Store, acct string, m *Manifest) error` (Astra R2 finding 2): `establishShipKind`, exported, for a caller that must fix an app's first kind inside its own mutation boundary before a slow publication (Plan 4 Task 5, under the console's per-app lock). The publication that follows (`ShipSpooled`, `Ship`) runs `establishShipKind` again, finds the marker of its own kind and passes; nothing is written twice
  - `func ShipSpooled(ctx context.Context, s Store, acct string, m Manifest, paths map[string]string) error` (artifact key to local file path; runs as action `"release.ShipSpooled"`)
  - `func IsRootfsArtifactKey(key string) bool` (`apps/<acct>/<app>/releases/<version>/rootfs.squashfs`, each part valid by `ValidAccount`, `ValidApp`, `ValidVersion`)

- [ ] **Step 1: Write the failing tests**

In `rootfs_ship_test.go`, each over a `NewDirStore(t.TempDir())`, with `putRootfsRelease` (Task 2) and `putRawRelease` (`demand_test.go:18`) to seed history:

```go
func TestCheckShipKindRefusesARootfsReleaseToABinaryApp(t *testing.T) {
	s := NewDirStore(t.TempDir())
	putRawRelease(t, s, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	m := rootfsManifest()
	m.Version = "0.1.0-2"
	var ke *KindConflictError
	err := CheckShipKind(context.Background(), s, "bab", m)
	if !errors.As(err, &ke) || ke.Have != "binary" || ke.HaveVersion != "0.1.0-1" || ke.Want != KindRootfs {
		t.Fatalf("err = %v, want a KindConflictError naming the binary 0.1.0-1", err)
	}
	if !strings.HasPrefix(err.Error(), "shop ships binary releases (0.1.0-1 is one), so it cannot take a rootfs release") {
		t.Fatalf("message = %q", err)
	}
}
```

and, in the same shape:
- `TestCheckShipKindRefusesABinaryReleaseToARootfsApp` (C19, `Want == "binary"`), and the same with a static release (`Want == "static"`).
- `TestCheckShipKindRefusesAHibernationChange`: an always-on rootfs history refuses `Hibernate: true` with C20; a hibernating history refuses `Hibernate: false` with C21.
- `TestCheckShipKindAllowsAFirstReleaseAndTheSameKind`: no history, a binary after binaries, a static after binaries (unchanged today), and a rootfs after rootfs with the same `Hibernate` all return nil.
- `TestCheckShipKindSkipsTheVersionBeingShipped`: a rootfs manifest re-checked against a history holding only its own version returns nil.
- `TestCheckShipKindSkipsAnUnreadableManifestButFailsClosedOnTheStore`: a manifest that does not parse is skipped; a store whose `Get` returns a non-not-exist error for a manifest key makes `CheckShipKind` return that error wrapped.
- `TestAppKindIsTheNewestValidRelease`: binary `0.1.0-1` then rootfs `0.1.0-2` with `Hibernate` true gives `{rootfs, 0.1.0-2, true}`; an app with no release gives `AppKindInfo{}` and nil; a newest manifest that does not parse is skipped for the next; a store whose `List` fails gives the error.
- `TestShipSpooledStreamsTheArtifact`: through a wrapper store that records `Put` and `PutFrom` keys, the artifact key is written only by `PutFrom`, the manifest by `Put`; `GetManifest` then reads the rootfs manifest with `Size` and `SHA256` computed from the file.
- `TestShipSpooledIsIdempotentAndRefusesOtherBytes`: the same file and manifest twice is nil; a different file under the same version returns an error containing `already exists with different content` (the wording `shipImmutableConflict`, `internal/console/apicli.go:1716`, matches).
- `TestShipSpooledRefusesAFileThatDisagreesWithTheManifest`: a manifest artifact with a set `SHA256` that the file does not hash to is refused before any write.
- `TestFirstShipWritesTheKindMarker`: a first `Ship` of a binary release to an empty app leaves `AppKindMarkerKey("bab", "shop")` decoding to `{Schema: 1, Account: "bab", App: "shop", Kind: "binary", Version: "0.1.0-1"}`; a first `ShipSpooled` of a hibernating rootfs release to another app leaves `{Kind: "rootfs", Hibernate: true}`; a second ship of either app writes no marker (a Put counter on the marker key stays at one); a ship to an app whose history predates the marker (seeded with `putRawRelease`, no marker) writes none either.
- `TestCheckShipKindReadsTheMarkerOfAnUnpublishedFirstShip`: a marker naming binary `0.1.0-1` and no manifest: a rootfs manifest is a `KindConflictError` with `FirstShip`, `HaveVersion == "0.1.0-1"`, and a message starting `shop's first ship, 0.1.0-1, made it an app for binary releases, so it cannot take a rootfs release`; a binary `0.1.0-1` or `0.1.0-2` is nil (shipping the first kind again works); a rootfs marker with `Hibernate` true refuses an always-on rootfs release with C83, and the reverse with C82.
- `TestCheckShipKindFailsClosedOnABadMarker`: a marker body naming another app, another schema, or not JSON makes `CheckShipKind` and `establishShipKind` return an error, and nothing is written.
- `TestFirstShipsOfTwoKindsRaceOneWinner` (finding 9): over a wrapper store whose `Put` of the marker key blocks until both ships have reached it (a two-party barrier: both have read no history and no marker, the window the old plan accepted), and which counts every `Put` and `PutFrom` per key, run `Ship` of a binary `0.1.0-1` and `ShipSpooled` of a rootfs `0.1.0-2` in two goroutines, then release the barrier. Exactly one returns nil; the other returns a `KindConflictError` with `FirstShip` naming the winner's kind and version; the marker names the winner; `VersionCandidates` lists only the winner's version, and the loser wrote no artifact and no manifest (its marker put lost before its first artifact write). The test loops 50 times (`for i := range 50`, a fresh store each time) and runs under `-race` in the plan's gate.
- `TestEstablishedKindHonoursAnUnpublishedFirstShip` (Astra R2 finding 2): an app with no release and no marker gives `AppKindInfo{}`; after `EstablishFirstKind` of a hibernating rootfs `0.1.0-1` and before any artifact or manifest write, `EstablishedKind` gives `{rootfs, 0.1.0-1, true}` while `AppKind` still gives `AppKindInfo{}`; once a binary release exists for another app, its `EstablishedKind` equals its `AppKind`; a marker naming another app is an error.
- `TestEstablishFirstKindThenShipSpooledWritesTheMarkerOnce`: `EstablishFirstKind` then `ShipSpooled` of the same manifest: nil, nil; one `Put` of the marker key (the counter of `TestFirstShipWritesTheKindMarker`); after `EstablishFirstKind` of rootfs, a `Ship` of a binary release is a `KindConflictError` with `FirstShip`.
- `TestJITIsNotPartOfTheKind`: after a rootfs release without `JIT`, a rootfs release with `JIT` (and the reverse) passes `CheckShipKind` and `establishShipKind`; the marker carries no `jit`.

In `internal/hostops/mutation_boundary_putfrom_test.go`:
- `TestMutationBoundaryStreamsACreateOnlyRootfsArtifact`: a 65 MiB body (`release.PutFromFallbackMax + 1`) to `release.ArtifactKey("bab", "shop", "0.1.0-1", release.RootfsArtifactFile)` with `ifMatch == ""` reaches the raw store's `PutFrom` (a recording fake), after `decide` ran for that key.
- `TestMutationBoundaryStillBuffersEveryOtherLargePut`: the same body to `.../releases/0.1.0-1/linux-arm64`, and to the rootfs key with `ifMatch != ""`, still answers `release.ErrTooLargeForPut`.
- the same pair for `conditionalRecordStore.PutFrom`.

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test ./internal/release/ ./internal/hostops/ -run 'TestAppKind|TestCheckShipKind|TestShipSpooled|TestFirstShip|TestEstablish|TestJITIsNotPartOfTheKind|TestMutationBoundaryStreams|TestMutationBoundaryStillBuffers' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement**

`AppKind` reads `VersionCandidates(ctx, s, acct, app, 20)`, newest first, reads each manifest through `GetQualified(ctx, s, ManifestKey(...))` the way `PreviousProgram` does (`program.go:120-165`: not-exist skipped, decode or `validateManifest` failures logged and skipped, store errors returned), and answers the first readable one. `CheckShipKind` calls `AppKind(ctx, s, acct, m.App)`. When it answers another release (`Kind != ""` and `info.Version != m.Version`), that release decides, as before: it refuses when rootfs-ness differs (`KindConflictError` from the info) or both are rootfs with different `Hibernate` (`HibernateConflictError`), else nil. Otherwise (no release, or only the version being re-shipped) it reads the marker: absent is nil; present, the same two comparisons against the marker, with `FirstShip` set. There is no version skip against the marker: a re-ship of the marker's own version with the other kind is still the other kind. `JIT` is compared nowhere (deviation 11). Kind is fixed by the first ship, so the newest release, or before any release the marker, speaks for the app.

`establishShipKind` is the authoritative check. It runs `CheckShipKind`'s two reads (an unexported `shipKindState` returns the info and the marker so nothing is read twice) and returns its refusal unwrapped, so `Error()` is the deck sentence. When the app has no other release and no marker, it puts the marker create-only (`s.Put(ctx, AppKindMarkerKey(acct, m.App), body, "")`, the `claimRawTrashApp` pattern). `ErrCASConflict` means another first ship won: it reads the marker again and compares (a conflict is refused; the same kind is nil). Any other store error is returned as `fmt.Errorf("ship: app kind: %w", err)`, and nothing is published. `claimRawShip` and `claimRawShipSpooled` call it after `validateManifest` and before their first artifact write, so a ship that loses the race writes no bytes to the bucket; their manifest is still written last. Apps whose history predates the marker never get one: their manifests already fix their kind, and two first ships cannot race on an app that has a release. `EstablishFirstKind` is `establishShipKind` exported; `EstablishedKind` is `AppKind` plus one `readAppKindMarker` when `AppKind` answers no release.

`claimRawShipSpooled` is `claimRawShip` (`release.go:631-678`) over files on disk: the same account, swap and file-set checks; each artifact hashed and sized by streaming the file once; a set `SHA256` must match; `validateManifest`; then `putImmutableFrom` per artifact and `putImmutable` for the manifest, manifest last. `putImmutableFrom(ctx, s, key, path string, sha string, size int64) error` opens the file and calls `PutObjectFrom(..., "")`; on `ErrCASConflict` it streams the existing object (`OpenObject`) through sha256 and answers nil only for the same digest, else the `putImmutable` wording.

In `mutationBoundary.PutFrom`, before the buffering branch: `release.IsRootfsArtifactKey(key) && ifMatch == ""` runs `s.decide(ctx, MutationTarget{Surface: "bucket", Method: "Put", Key: key})`, `MarkAppMutationIssued(ctx)`, then `release.PutObjectFrom(ctx, s.raw, key, body, size, "")`, exactly the GeoIP path's order (`:39-44`). `conditionalRecordStore.PutFrom` gets the same key test beside `IsGeoipBlobKey` (`:51`): a rootfs artifact is never a record body.

- [ ] **Step 4: The record-write census**

Create `internal/provision/rootfs_apps_1_census_test.go` with `rootfsApps1WriteCensusInventory()`, layered on `dbRegionForward3WriteCensusInventory()` (what `TestPlan9B8RecordWriteCensus` calls at `plan9_b8_census_test.go:369`), adding `{"internal/release/rootfs_ship.go", "putImmutableFrom", "nonrecord", "sel:PutObjectFrom", <digest>}` and `{"internal/release/rootfs_ship.go", "establishShipKind", "nonrecord", "sel:Put", <digest>}` (the kind marker, not an instance or sidecar record), re-pinning `claimRawShip` if the census pins it, and re-pinning `mutationBoundary.PutFrom` and `conditionalRecordStore.PutFrom` with their class and kinds unchanged (the s3 change index file's re-pin loop, which panics on a class change, is the model). Point `:369` at the new function. The header comment says what each entry writes, that none is an instance or sidecar record, and `PROPOSED, the census owner rules on #280 (census-ruling-rootfs-apps-1)`.

Run: `nice -n 10 go test ./internal/provision/ -run 'TestPlan9B8RecordWriteCensus' -count=1`
Expected: FAIL naming the units and their digests. Read each unit, then copy the digests in.

- [ ] **Step 5: Run everything this task touched**

Run: `nice -n 10 go test ./internal/release/ ./internal/hostops/ ./internal/provision/ -run 'TestAppKind|TestCheckShipKind|TestShipSpooled|TestFirstShip|TestEstablish|TestJITIsNotPartOfTheKind|TestMutationBoundary|TestPlan9B8' -count=1`, then the existing ship tests, `nice -n 10 go test ./internal/release/ -run 'Ship|Trash|Purge' -count=1`.
Expected: PASS. An existing test that pins the exact key set a first `Ship` writes gains the marker key; say so in the commit message for each one changed.

- [ ] **Step 6: Commit**

```bash
git add internal/release/rootfs_ship.go internal/release/rootfs_ship_test.go internal/release/claim_app_writes.go internal/hostops/mutation_boundary_putfrom.go internal/hostops/mutation_boundary_putfrom_test.go internal/provision/rootfs_apps_1_census_test.go internal/provision/plan9_b8_census_test.go approved_rootfs_copy_test.go
git commit -m "release: kind and hibernation fixed at the first ship, atomically; ShipSpooled streams the image (rootfs Plan 1 Task 3)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: `rootfsimage`: the tree, OCI layouts and archives, flattening

**Files:**
- Create: `internal/rootfsimage/tree.go`, `flatten.go`, `oci.go`, `archive.go`, `errors.go`
- Test: `internal/rootfsimage/testimage_test.go` (builders), `flatten_test.go`, `oci_test.go`
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C45, C46, C50, C51, C53, C55, C78)

**Interfaces:**
- Produces:
  ```go
  type EntryType uint8 // TypeDir, TypeFile, TypeSymlink
  type Entry struct {
      Path       string      // clean, slash-separated, relative to the root, never "" or "."
      Type       EntryType
      Mode       fs.FileMode // permission bits plus fs.ModeSetuid, ModeSetgid, ModeSticky
      UID, GID   uint32
      ModTime    time.Time   // whole seconds
      Size       int64
      LinkTarget string      // symlinks
      src        string      // the file holding a regular file's bytes; entries sharing src are hardlinks
  }
  type ImageConfig struct {
      Architecture, OS, Variant string
      Env        []string // KEY=VALUE, the config's order
      WorkingDir string
  }
  type Tree struct {
      Root    Entry       // the root directory's owner, mode and time ("./" in a layer, else 0:0 0755)
      Config  ImageConfig // zero for a directory source
      Skipped int         // device files, sockets and pipes left out
      // unexported: spool dir, entries map[string]*Entry, blob counter
  }
  func NewTree(spool string) *Tree
  func (t *Tree) Entries() []*Entry                 // sorted by Path
  func (t *Tree) Lookup(p string) (*Entry, bool)    // exact path, no symlink following
  func (t *Tree) Resolve(p string) (string, bool)   // follows symlinks in every component, clamped to the root; the final path and whether it exists
  func (t *Tree) Open(e *Entry) (io.ReadCloser, error)
  func (t *Tree) Newest() time.Time                 // the latest ModTime, Root included
  func (t *Tree) Files() int                        // regular files
  func (t *Tree) ApplyLayer(r io.Reader) error      // one uncompressed layer tar
  func OpenLayout(dir, spool string) (*Tree, error)
  func OpenArchive(path, spool string) (*Tree, error)
  func Open(src, spool string) (*Tree, error)       // a path: OCI layout dir, archive file, or plain dir (Task 5)
  ```
  Error types in `errors.go`, each `Error()` its deck sentence: `ArchError{Platform string}` (C45), `NoArm64Error{Platforms []string}` (C46), `NotAnImageError{Source string}` (C50), `UnsafePathError{Path string}` (C51), `LinkError{Path, Target string}` (C53), `ManyImagesError{N int}` (C55), `DigestError{Digest string}` (C78).

- [ ] **Step 1: Write the test builders**

In `testimage_test.go` (signatures; the bodies are plain `archive/tar` and JSON writing):

```go
type tEntry struct {
	name     string
	typ      byte  // tar.TypeReg, TypeDir, TypeSymlink, TypeLink, TypeChar, TypeFifo
	mode     int64 // with c_ISUID etc. as tar writes them
	uid, gid int
	body     string
	link     string
	mtime    int64
}
func layerTar(t *testing.T, es ...tEntry) []byte                 // uncompressed
func gzipped(t *testing.T, b []byte) []byte
func zstded(t *testing.T, b []byte) []byte
type tImage struct {
	platform string // "linux/arm64"; "" = no platform in the index
	env      []string
	workdir  string
	layers   [][]byte // already compressed or not, as the test wants
}
func writeLayout(t *testing.T, dir string, attest bool, imgs ...tImage)   // oci-layout, index.json, blobs/sha256/...; attest adds an unknown/unknown attestation manifest per image
func writeOCIArchive(t *testing.T, path string, attest bool, imgs ...tImage) // a layout inside a tar, plus a docker manifest.json as Docker 25+ writes
func writeLegacyArchive(t *testing.T, path string, imgs ...tImage)         // manifest.json, <id>/layer.tar, <hash>.json
```

- [ ] **Step 2: Write the failing tests**

`flatten_test.go`, each over `NewTree(t.TempDir())` and `ApplyLayer`:

```go
func TestFlattenWhiteoutsAndOpaqueDirs(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "etc/old.conf", typ: tar.TypeReg, mode: 0o644, body: "old"},
		tEntry{name: "var/cache/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "var/cache/a", typ: tar.TypeReg, mode: 0o644, body: "a"},
		tEntry{name: "var/cache/sub/b", typ: tar.TypeReg, mode: 0o644, body: "b"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/.wh.old.conf", typ: tar.TypeReg},
		tEntry{name: "var/cache/new", typ: tar.TypeReg, mode: 0o644, body: "new"}, // before the opaque marker in the stream
		tEntry{name: "var/cache/.wh..wh..opq", typ: tar.TypeReg},
	))
	for _, gone := range []string{"etc/old.conf", "var/cache/a", "var/cache/sub", "var/cache/sub/b", "etc/.wh.old.conf", "var/cache/.wh..wh..opq"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s survived", gone)
		}
	}
	if e, ok := tr.Lookup("var/cache/new"); !ok || readAll(t, tr, e) != "new" {
		t.Error("the opaque dir dropped an entry of its own layer")
	}
}
```

and, in the same shape:
- `TestFlattenKeepsOwnershipModesAndTimes`: uid 1000 gid 1000 on a 0750 dir, a 04755 file, a 02755 dir, a 01777 dir, mtimes kept to the second.
- `TestFlattenReplacesADirWithAFileAndBack`: a lower dir with children replaced by a file drops the children; a file replaced by a dir.
- `TestFlattenHardlinksShareBytes`: `TypeLink` `usr/bin/ruby2 -> usr/bin/ruby` shares `src`; a later layer replacing `usr/bin/ruby` leaves `ruby2` with the old bytes; a link to a missing or non-file target is `LinkError`.
- `TestFlattenFollowsASymlinkedParentInsideTheRoot` (Review Focus 2): `lib -> usr/lib` then `lib/libshop.so` lands at `usr/lib/libshop.so`; `up -> ../../../etc` then `up/passwd` lands at `etc/passwd`; a chain of 41 links is refused.
- `TestFlattenRefusesAnEntryOutsideTheRoot`: `../x` and `a/../../x` are `UnsafePathError`; `/abs/x` and `./rel/x` are cleaned to `abs/x` and `rel/x`.
- `TestFlattenSkipsDeviceFiles`: a char device and a fifo are counted in `Skipped` and absent.
- `TestFlattenCreatesMissingParents`: `a/b/c` with no `a/` entry gives dirs `a` and `a/b`, 0755, 0:0.
- `TestFlattenKeepsPathsThatDifferOnlyInCase`: `etc/Foo` and `etc/foo` are two entries with their own bytes (the spool names blobs by number, so a case-insensitive Mac disk does not merge them).

`oci_test.go`:
- `TestOpenLayoutPicksArm64AndReadsTheConfig`: a layout with `linux/amd64` and `linux/arm64` images; the tree holds the arm64 layers' files; `Config.Env`, `WorkingDir`, `Architecture == "arm64"`.
- `TestOpenLayoutRefusesAnImageWithNoArm64`: amd64 only is `NoArm64Error{Platforms: ["linux/amd64"]}`; a single image whose index entry has no platform but whose config says amd64 is `ArchError{"linux/amd64"}`.
- `TestOpenLayoutReadsGzipZstdAndPlainLayers`.
- `TestOpenLayoutRefusesABlobThatDoesNotMatchItsDigest`: one flipped byte in a layer blob is `DigestError`.
- `TestOpenArchivePicksTheArm64ImageOverItsAttestation` (Review Focus 1): `writeOCIArchive(..., attest=true, arm64 image)` opens to the arm64 tree.
- `TestOpenArchiveReadsTheLegacyForm`: `writeLegacyArchive` with one image opens; with two images is `ManyImagesError{2}`.
- `TestOpenRefusesWhatIsNotAnImage`: a text file is `NotAnImageError`.

- [ ] **Step 3: Run them to see them fail**

Run: `nice -n 10 go test ./internal/rootfsimage/ -run 'TestFlatten|TestOpenLayout|TestOpenArchive|TestOpenRefuses' -count=1`
Expected: FAIL to compile.

- [ ] **Step 4: Implement**

`ApplyLayer` reads one tar stream. Per header: clean the name (strip a leading `/` and `./`, `path.Clean`, refuse a leading `..`); split dir and base; resolve the dir through `Resolve`; then:
- base `.wh..wh..opq`: delete every entry strictly under the dir not added by this layer (a per-call `added` set);
- base `.wh.<name>`: delete `<dir>/<name>` and its subtree;
- dir, file, symlink: create missing parents, replace what is there (dropping a subtree when a dir becomes something else), write a file's bytes to `spool/<n>` (n a counter), record mode from `hdr.FileInfo().Mode()` (keeps setuid, setgid, sticky), uid, gid and `ModTime.Truncate(time.Second)`;
- `TypeLink`: resolve the target path in the tree as it stands; a regular file gives a new entry sharing its `src`; anything else is `LinkError`;
- char, block, fifo: `Skipped++`;
- the root (`./` or `/`) updates `Tree.Root`.

`Resolve(p)` walks components, substituting a symlink's target (absolute from the root, relative from the link's dir), cleaning, and clamping `..` at the root, at most 40 substitutions.

`OpenLayout` reads `index.json`, follows nested indexes at most 4 deep, drops manifests whose platform is `unknown/unknown` or that carry `vnd.docker.reference.type: attestation-manifest`, prefers `linux/arm64` (variant `v8` or empty), dedupes by digest, and refuses more than one distinct candidate with `ManyImagesError`. Every blob is read through a sha256 check against its descriptor (`DigestError` at EOF). The config gives `ImageConfig`; its `architecture`/`os` must be `arm64`/`linux` or the result is `ArchError`. Layer compression is detected by magic bytes (gzip `1f 8b`, zstd `28 b5 2f fd`, else tar).

`OpenArchive` indexes the tar once (each regular entry's name, data offset and size, with a counting reader under `tar.Reader`), then serves `index.json` and `blobs/...` as section readers of the one file: no extraction. With `oci-layout` and `index.json` present it is the OCI path; else `manifest.json` (`[{Config, Layers}]`, layers by archive path, no digests) is the legacy path.

- [ ] **Step 5: Run them to see them pass**

Run: the Step 3 command.
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/rootfsimage approved_rootfs_copy_test.go
git commit -m "rootfsimage: OCI layouts, save archives and layer flattening (rootfs Plan 1 Task 4)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: Plain directories, mount points, the architecture of a directory

**Files:**
- Create: `internal/rootfsimage/dir.go`, `dir_unix.go` (`//go:build unix`), `dir_other.go` (`//go:build !unix`), `mounts.go`, `progarch.go`
- Test: `internal/rootfsimage/dir_test.go` (`//go:build unix`), `mounts_test.go`, `progarch_test.go`
- Modify: `internal/rootfsimage/tree.go` (`Open` sends a directory without `oci-layout` to `OpenDir`)
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C47, C52, C56)

**Interfaces:**
- Produces:
  - `func OpenDir(dir, spool string) (*Tree, error)`: every entry owned 0:0 (a developer's own uid means nothing on a box); modes and mtimes from `Lstat`; regular files read from the source in place (`src` is the source path, nothing copied); hardlinks by (dev, ino) share `src`; device files, sockets and pipes counted in `Skipped`. On `!unix` it returns `DirSourceError{}` (C56).
  - `var MountPoints = []string{"data", "run/carlos", "opt/carlos", "tmp", "dev", "proc", "sys"}`
  - `var MountFiles = []string{"etc/resolv.conf"}` (deviation 8: the unit binds root's resolver copy onto it)
  - `func AddMountPoints(t *Tree) error`: each missing path and missing parent becomes a dir, 0:0, mode 0755 (`tmp` 01777), `ModTime` `t.Newest()`; an existing dir is kept as it is; an existing file or symlink (checked by `Lookup`, not `Resolve`) is `MountPointError{Path, Type}` (C52, `Type` "file" or "symlink"). Then each `MountFiles` path: its parent (`etc`) as above; a missing path, or one that is not a regular file, becomes an empty regular file, 0:0, 0644, `ModTime` `t.Newest()`; an existing regular file is kept.
  - `func CheckProgramsArch(t *Tree) error`: every regular file with an exec bit whose first bytes are ELF must be `EM_AARCH64` (`debug/elf.EM_AARCH64`); a Mach-O executable (magic `feedfacf`, `cffaedfe`, `cafebabe`, `bebafeca`) is foreign too. The first foreign program, in path order, is `ProgramArchError{Path, Platform}` (C47; `Platform` such as `linux/amd64` or `macOS`). Run for directory sources only: an OCI config's architecture is authoritative, and a Rails image can carry another platform's prebuilt gem it never runs.

- [ ] **Step 1: Write the failing tests**

- `TestOpenDirOwnsEverythingByRoot` (unix): files made by the test user come out 0:0 with their modes (a 0755 script, a 04755 file made with `os.Chmod`) and mtimes.
- `TestOpenDirReadsInPlaceAndKeepsHardlinks`: `os.Link` pair shares `src`, which is the source path; the spool directory stays empty.
- `TestOpenDirSkipsSocketsAndPipes`: a `syscall.Mkfifo` pipe and a listening unix socket file are skipped and counted.
- `TestOpenDirKeepsSymlinksAsLinks`: a relative and an absolute symlink keep their targets unresolved.
- `TestOpenSendsALayoutDirToOpenLayout`: a dir holding `oci-layout` opens as an image (its `Config.Architecture` is set).
- `TestAddMountPoints`: an empty tree gains all seven plus `run` and `opt`, with `tmp` 01777, and `etc` (0755) with an empty regular `etc/resolv.conf` (0644, 0:0); an image's own `etc/resolv.conf` file keeps its bytes; an `etc/resolv.conf` symlink to `../run/systemd/resolve/stub-resolv.conf` becomes the empty file; an image whose `tmp` is a 0700 dir keeps 0700; `tmp` as a symlink to `var/tmp` is `MountPointError{"tmp", "symlink"}`; `opt/carlos` as a file is `MountPointError{"opt/carlos", "file"}`.
- `TestCheckProgramsArch`: an aarch64 ELF passes; an x86-64 ELF under `usr/bin/ruby` is `ProgramArchError{"usr/bin/ruby", "linux/amd64"}`; a Mach-O executable is `ProgramArchError{..., "macOS"}`; an x86-64 ELF without an exec bit passes; a script passes. Build the headers in the test (64 bytes, `e_machine` at offset 18).

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test ./internal/rootfsimage/ -run 'TestOpenDir|TestOpenSends|TestAddMountPoints|TestCheckProgramsArch' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement** the three functions as the Interfaces block says; `dir_unix.go` reads `(*syscall.Stat_t).Dev` and `.Ino` for the hardlink key.

- [ ] **Step 4: Run them to see them pass**, and cross-compile

Run: the Step 2 command, then `GOOS=windows go build ./internal/rootfsimage/ && GOOS=darwin go build ./internal/rootfsimage/`
Expected: PASS, and both builds exit 0.

- [ ] **Step 5: Commit**

```bash
git add internal/rootfsimage approved_rootfs_copy_test.go
git commit -m "rootfsimage: directory sources, mount points, program architecture (rootfs Plan 1 Task 5)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 6: The squashfs writer and the round trip

**Choice.** The image format is squashfs, compressed with zlib (`squashfs.GZip`), 128 KiB blocks. Debian 13's arm64 kernel (the boxes' and the root runner's AMI) builds squashfs with zlib, and systemd's `RootImage=` mounts squashfs with no extra packages; erofs has no pure-Go writer. The writer is `github.com/KarpelesLab/squashfs` v1.2.0, MIT:
- pure Go, and with no build tags it imports only the standard library (its `go-fuse`, `xz` and `zstd` code sits behind tags), so nothing new is linked but the package itself;
- it takes an `fs.FS` (`Writer.AddFS`) and reads each file's bytes only at `Finalize`, one file at a time, so the CLI never holds the image in memory, only its largest single file;
- it streams to an `io.WriterAt` (`*os.File`) instead of buffering the image;
- it sets owners from `FileInfo.Sys()` methods `Uid()`/`Gid()`, keeps setuid, setgid and sticky bits, writes symlinks, shares data between paths (`CloneInode`), and has a reader (`squashfs.New`) the round trip uses.
- Measured on 2026-10-24: a linux/arm64 `-s -w` program using the writer and reader is 393 KB larger than the same program without it (2,162,850 against 1,769,634 bytes), and most of what it adds (`compress/zlib`, `sort`, `fmt`) is in carlos already. Expect under 400 KB on the 52 MB ceiling.
- Two builds of the same tree with fixed times were byte-identical in that check.

Rejected: `github.com/diskfs/go-diskfs` (a workspace copy of the tree on disk, and logrus, xattr and lzo dependencies); `github.com/CalebQ42/squashfs` (a reader; its writer is not finished). If the kernel mount test (Step 5) fails on the root runner, stop and report: do not switch libraries inside this task.

**Files:**
- Modify: `go.mod`, `go.sum` (`github.com/KarpelesLab/squashfs v1.2.0`)
- Create: `internal/rootfsimage/squashfs.go`, `squashfs_test.go`, `squashfs_rootrunner_linux_test.go` (`//go:build linux && rootrunner`)

**Interfaces:**
- Consumes: `Tree`, `Entry`, `Tree.Open`, `Tree.Newest` (Task 4), `AddMountPoints` (Task 5).
- Produces: `type Stats struct{ Bytes int64; Files int }`, `func WriteSquashfs(t *Tree, out *os.File) (Stats, error)`.

- [ ] **Step 1: Add the module**

Run (network on, sandbox off): `GOFLAGS=-mod=mod GOPROXY=https://proxy.golang.org go get github.com/KarpelesLab/squashfs@v1.2.0 && go mod tidy`
Expected: `go.mod` gains one direct requirement; `go.sum` gains its lines and its dependencies' `go.mod` lines; no other requirement changes version (`git diff go.mod` shows one added line). Read `writer.go` at that version before going on: it is about 1,300 lines, and it is what writes every byte a box will mount.

- [ ] **Step 2: Write the failing tests**

`squashfs_test.go` builds one tree through a layout (Task 4's builders) holding: a 0750 dir owned 1000:1000; a 300 KiB file (several blocks and a fragment) owned 0:0 0644; an empty file; a 04755 file; an absolute and a relative symlink; a hardlink pair; a char device (skipped); a whiteout of a lower file; then `AddMountPoints`.

```go
func TestSquashfsRoundTrip(t *testing.T) {
	tr := roundTripTree(t)
	img := filepath.Join(t.TempDir(), "rootfs.squashfs")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	st, err := WriteSquashfs(tr, f)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, _ := os.Stat(img); fi.Size() != st.Bytes {
		t.Fatalf("Stats.Bytes = %d, file is %d", st.Bytes, fi.Size())
	}
	sb := openSquashfs(t, img) // squashfs.New over the file
	for _, e := range tr.Entries() {
		fi, err := sb.Lstat(e.Path)
		if err != nil {
			t.Errorf("%s missing: %v", e.Path, err)
			continue
		}
		in := fi.Sys().(*squashfs.Inode)
		if in.GetUid() != e.UID || in.GetGid() != e.GID {
			t.Errorf("%s owner %d:%d, want %d:%d", e.Path, in.GetUid(), in.GetGid(), e.UID, e.GID)
		}
		if fi.Mode() != wantMode(e) {
			t.Errorf("%s mode %v, want %v", e.Path, fi.Mode(), wantMode(e))
		}
		if fi.ModTime().Unix() != e.ModTime.Unix() {
			t.Errorf("%s mtime %v, want %v", e.Path, fi.ModTime(), e.ModTime)
		}
		// symlink targets and file bytes compared too
	}
	// no device inode; every MountPoints entry is a dir; the root is 0:0
	// the hardlinked pair: same bytes, and the image is smaller than two copies of the 300 KiB file would make it
}
```

- `TestWriteSquashfsIsDeterministic` (Review Focus 4): the same layout opened twice into two spools and written twice gives byte-identical images; so does the same directory source.
- `TestSquashfsMatchesUnsquashfs`: skipped unless `unsquashfs` is on `PATH`; `unsquashfs -lln <img>` lists every entry with the tree's owner and mode (the C reference reader agrees with the Go one).

`squashfs_rootrunner_linux_test.go`, `TestRootSquashfsMountsWithTheKernel`: as root, `mount -t squashfs -o loop,ro,nodev <img> <dir>`, walk with `os.Lstat`, compare owner, mode, size, link target and content sha256 per entry against the tree, `umount`. Runs on the throwaway root runner only (`root-runner.py --pkg ./internal/rootfsimage --run TestRootSquashfs`), which boots the boxes' Debian 13 arm64 AMI.

- [ ] **Step 3: Run them to see them fail**

Run: `nice -n 10 go test ./internal/rootfsimage/ -run 'TestSquashfs|TestWriteSquashfs' -count=1`
Expected: FAIL to compile.

- [ ] **Step 4: Implement `WriteSquashfs`**

`squashfs.NewWriter(out, squashfs.WithModTime(t.Newest()), squashfs.WithCompression(squashfs.GZip))`; `AddFS(treeFS{t})`; then, for every entry whose `src` an earlier path (in sorted order) already holds, `CloneInode(path, first)`, `SetOwner` and `SetModTime`; `SetOwner(".", Root.UID, Root.GID)`, `SetModTime(".", Root.ModTime or Newest)`; `Finalize`; stat for `Stats.Bytes`. `treeFS` implements `fs.FS`, `fs.ReadDirFS` (sorted, as the interface requires), `fs.StatFS` and `fs.ReadLinkFS` over the tree, leaving the second and later paths of each `src` out of its listings; its `FileInfo.Sys()` returns a value with `Uid() uint32`, `Gid() uint32` and `Rdev() uint32`. It implements no xattr interface: an image's xattrs are dropped (file capabilities mean nothing under the unit's empty bounding set and `NoNewPrivileges`).

- [ ] **Step 5: Run them to see them pass; then the root runner**

Run: the Step 3 command. Expected: PASS (`TestSquashfsMatchesUnsquashfs` may SKIP).
Run, with the sandbox off: `root-runner.py --worktree . --pkg ./internal/rootfsimage --run TestRootSquashfsMountsWithTheKernel`. Expected: PASS in the run's log, and the instance terminated (check for leftovers tagged `purpose=plan14-root-runner` afterwards).

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/rootfsimage
git commit -m "rootfsimage: write squashfs in pure Go, round-tripped through the kernel (rootfs Plan 1 Task 6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: Processes meet the image: environment, commands, the console fill-in

**Files:**
- Create: `internal/rootfsimage/processes.go`, `framework.go`, `processes_test.go`, `framework_test.go`
- Modify: `internal/rootfsimage/errors.go` (`ImageEnvError` C54, `CommandError` C48)
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C48, C54)

**Interfaces:**
- Consumes: `release.Process`, `release.ProcessWeb`, `release.ProcessConsole` (Task 2); `Tree.Resolve`, `Tree.Lookup`, `Tree.Config` (Task 4).
- Produces:
  - `const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`
  - `func ApplyImageConfig(procs map[string]release.Process, cfg ImageConfig) (map[string]release.Process, error)`: a new map; each process's `Env` is the config's `Env` (parsed `KEY=VALUE`, later wins) overlaid by its own; an empty `WorkingDir` takes `cfg.WorkingDir`; a config name starting `CARLOS_` is `ImageEnvError{Name}` (C54).
  - `func ResolveCommands(t *Tree, procs map[string]release.Process) error`: for each process in name order, `Command[0]` resolves as `execve` would: with a slash, against `WorkingDir` (or `/`); without, through each `PATH` entry of the process's `Env` (`DefaultPath` when unset); following symlinks with `Tree.Resolve`, to a regular file with an exec bit. The first miss is `CommandError{Process, Command}` (C48).
  - `func JITProgram(t *Tree, procs map[string]release.Process) (process, program string, ok bool)` (R11): the first process, in name order, that runs Node, Bun or Deno. A process runs one when its `Command[0]`, resolved as `ResolveCommands` does and with symlinks followed, is a file named `node`, `nodejs`, `bun` or `deno`; or its `Command[0]` is named `npm`, `npx`, `yarn`, `pnpm` or `bunx`; or the resolved file starts with `#!` and its first line names one of the first four (`#!/usr/bin/env node`, `#!/usr/local/bin/bun`). `program` is that name. It reads at most the first 256 bytes of a file and never runs anything. Only for `--check`'s warning (Task 11): the platform never reads it (R6).
  - `type Framework string` with `Rails`, `Laravel`, `Django` (`"Rails"`, `"Laravel"`, `"Django"`)
  - `func FillConsole(t *Tree, procs map[string]release.Process) (map[string]release.Process, Framework)`: unchanged, `""`, when `console` is declared. Otherwise, under `web`'s `WorkingDir` (or `/`), first match wins: Rails (`bin/rails` and `config/application.rb` both exist): `["bin/rails", "console"]`; Laravel (`artisan`, and `php` resolves): `["php", "artisan", "tinker"]`; Django (`manage.py`, and `python` resolves, else `python3`): `[<that>, "manage.py", "shell"]`. The filled process copies `web`'s `WorkingDir` and `Env`.

- [ ] **Step 1: Write the failing tests**

```go
func TestFillConsoleForRails(t *testing.T) {
	tr := treeWith(t, map[string]string{"rails/bin/rails": "x", "rails/config/application.rb": "x"}, 0o755)
	procs := map[string]release.Process{"web": {Command: []string{"bin/rails", "server"}, WorkingDir: "/rails", Env: map[string]string{"RAILS_ENV": "production"}}}
	out, fw := FillConsole(tr, procs)
	if fw != Rails {
		t.Fatalf("framework = %q", fw)
	}
	want := release.Process{Command: []string{"bin/rails", "console"}, WorkingDir: "/rails", Env: map[string]string{"RAILS_ENV": "production"}}
	if !reflect.DeepEqual(out["console"], want) {
		t.Fatalf("console = %+v", out["console"])
	}
	if _, had := procs["console"]; had {
		t.Fatal("FillConsole changed its input")
	}
}
```

and: `TestFillConsoleForLaravel` (with `usr/local/bin/php`), `TestFillConsoleForDjangoPrefersPython` and `...FallsBackToPython3`, `TestFillConsoleLeavesADeclaredConsole`, `TestFillConsoleFindsNothingWithoutTheFiles` (`artisan` but no `php` fills nothing), `TestFillConsoleLooksUnderWebsWorkingDir` (Rails files at `/` but `web` in `/app` fills nothing).

`processes_test.go`: `TestJITProgram` (a table: `["node", "server.js"]` with `usr/local/bin/node`; `["npm", "start"]`; `["bin/www"]` whose first line is `#!/usr/bin/env node`; `["/usr/bin/bun", "run", "start"]` through a symlink to `bun-1.1`; `["deno", "serve"]`; each is ok with its program, and `["bundle", "exec", "puma"]`, `["bin/rails", "server"]` (a `#!/usr/bin/env ruby` script) and an image holding `usr/local/bin/node` that no process runs are not); `TestApplyImageConfigMergesEnvAndWorkdir` (config `PATH` and `RAILS_ENV=production`, process `RAILS_ENV=staging` wins, `WorkingDir` filled only where empty, config entries without `=` ignored); `TestApplyImageConfigRefusesPlatformNames` (`CARLOS_DB=/x` in the config is `ImageEnvError{"CARLOS_DB"}`); `TestResolveCommands` (a PATH lookup through `/usr/local/bundle/bin` set by the config; `./bin/thrust` against `/rails`; an absolute path; `/usr/bin/ruby -> ruby3.3` through a symlink; a 0644 file is a miss; a missing command is `CommandError{"worker", "bin/jobs"}`).

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test ./internal/rootfsimage/ -run 'TestFillConsole|TestApplyImageConfig|TestResolveCommands|TestJITProgram' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement** as the Interfaces block says.

- [ ] **Step 4: Run them to see them pass.** Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/rootfsimage approved_rootfs_copy_test.go
git commit -m "rootfsimage: image env, command lookup and the console fill-in (rootfs Plan 1 Task 7)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8: The console's ship door takes rootfs

**Files:**
- Modify: `internal/console/apicli.go:1668` (`apiShipMetaMaxBytes` gains `release.MaxProcessesBytes`), `:1881` (the body limit), `:1900-1929` (the meta struct becomes the named `shipMeta` with three fields added), `:1943-1949` (kind and temporary), after `:2014` (processes on a non-rootfs meta, `CheckShipKind`, the rootfs hand-off)
- Create: `internal/console/apiship_rootfs.go`, `internal/console/apiship_rootfs_test.go`
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C22 to RFS-1-C29, RFS-1-C79)

**Interfaces:**
- Consumes: `release.DecodeProcesses`, `ValidateProcesses`, `ProcessesEqual`, `ErrRootfsFieldsOnly`, `KindRootfs`, `RootfsArtifactKey`, `RootfsArtifactFile`, `MaxRootfsBytes` (Task 2); `release.CheckShipKind`, `KindConflictError`, `HibernateConflictError`, `ShipSpooled` (Task 3); `s.seedScratch.reserve(appKey string, bytes int64) (func(), *doorRefusal)` and `.dir()` (`seedscratch.go:64,78`), `seedScratchPrefix` (`:36`); `shipMaxBytesRefused` (`apicli.go:1686`), `shipArtifactsMatch` (`:1727`), `addBuildProbe`, `s.store.AppFlags`, `s.refuseTemporary` (`temprefusal.go:44`), `s.auditActivity`.
- Produces:
  - `shipMeta` (the existing anonymous struct, named) plus `Processes json.RawMessage \`json:"processes,omitempty"\``, `Hibernate bool \`json:"hibernate,omitempty"\``, `JIT bool \`json:"jit,omitempty"\``, `RootfsSize int64 \`json:"rootfs_size,omitempty"\``
  - `var apiShipMaxBytesRootfs = release.MaxRootfsBytes` (a var so a test can lower it)
  - `const apiShipRootfsReadDeadline = 60 * time.Minute`, `apiShipRootfsStoreTimeout = 15 * time.Minute`, `apiShipFramingBytes = 64 << 10`
  - `type shipBody struct` with `Read`, `Close` and `lower(limit int64)`: counts bytes read; past the limit, `&http.MaxBytesError{Limit: limit}`
  - `func (s *Server) shipRootfsParts(w http.ResponseWriter, r *http.Request, mr *multipart.Reader, req shipRootfsReq)` where `shipRootfsReq{addr string; acct *Account; app, ver, message string; meta shipMeta; procs map[string]release.Process}`

The door's order after this task, new steps in bold:
1. `apiAccountApp`, `allowShip`, `shipSem`, the 10-minute read deadline (unchanged, `:1813-1879`).
2. **`r.Body` is a `shipBody` over `http.MaxBytesReader(w, r.Body, apiShipMaxBytesRootfs+apiShipMetaMaxBytes+apiShipFramingBytes)` at that same ceiling.**
3. Meta decode (`:1937`), message (`:1941`).
4. Kind: `binary`, `static` or `rootfs`, else RFS-1-C22. Temporary: the action is `"ship a rootfs release to it"` (C23) for rootfs, unchanged otherwise.
5. Label and notes, version mint or check, capabilities, swap (unchanged).
6. **Not rootfs:** a meta with processes, hibernate, jit or a rootfs size is 400 `ErrRootfsFieldsOnly`; then `body.lower(apiShipMaxBytes)`. **Rootfs:** capabilities are refused with RFS-1-C15's error; `DecodeProcesses` and `ValidateProcesses` errors are 400 with their own text; `RootfsSize <= 0` is 400 C25; `> apiShipMaxBytesRootfs` is 413 C26; then `body.lower(apiShipMetaMaxBytes + meta.RootfsSize + apiShipFramingBytes)`.
7. **`CheckShipKind` on a manifest stub (app, version, kind, hibernate): a `KindConflictError` or `HibernateConflictError` is 409 with its text; another error is 503 C79. Every kind meets this, so a binary ship to a rootfs app is refused here, before any part is read. This check is advisory (finding 9): `release.Ship` and `release.ShipSpooled` repeat it at publication through `establishShipKind`, and the door maps their refusal the same way (step 9).**
8. **Rootfs:** `shipRootfsParts` and return. Binary and static continue at `:2015` unchanged.
9. **Publication.** The binary path's `release.Ship` error branch (`apicli.go:2264`) and `shipRootfsParts`' `ShipSpooled` branch both test `errors.As` for `*release.KindConflictError` and `*release.HibernateConflictError` first and answer 409 with `err.Error()`, before `shipImmutableConflict` and the 502. Without this a lost first-ship race would be the 502 "could not store the release", which invites a retry that can never succeed.

`shipRootfsParts`:
- `AppFlags` read first; a control-plane app is 400 C24; an unreadable row is the existing 503 sentence (`:2131`).
- `reserve(acct.Sqid+"/"+app, meta.RootfsSize)`; a refusal is written as it comes (the pool's 429 and 507). `os.MkdirTemp(s.seedScratch.dir(), seedScratchPrefix)`; both released and removed on every path.
- The read deadline moves to `apiShipRootfsReadDeadline`.
- The next part must be named `rootfs-linux-arm64`, else 400 C27. It is copied to `<dir>/rootfs.squashfs` through sha256, under `io.LimitReader(part, RootfsSize+1)`; `shipMaxBytesRefused` first, then a length other than `RootfsSize` is 400 C28. The part after it must be `io.EOF`, else the existing `too many file parts (max %d for a %s release)` with 1.
- The manifest: kind rootfs, the one artifact (file `rootfs.squashfs`, the digest and size computed here), processes, hibernate, jit, label, notes, swap, `BuiltBy: "console-api " + version.Build`.
- An existing manifest at this version: artifacts that differ are the existing 409 (`:2204`); processes, hibernate or jit that differ are 409 C29; otherwise 200 with the existing body shape (`result`, `version`, `artifacts`, build probe).
- **The first-ship slot** (Astra R2 findings 2 and 3): nothing in Plan 1. Plan 4 Task 5 inserts its first-rootfs-ship refusal and the first-kind boundary at exactly this point: after the re-ship short circuit above (a re-ship stays a 200) and before `ShipSpooled`. Step 8 returns before the binary path's `release.Ship`, so this is the only place a rootfs publication can be refused. Keep the short circuit and the `ShipSpooled` call adjacent, so the slot stays one obvious place.
- `release.ShipSpooled` under a `apiShipRootfsStoreTimeout` context; a kind or hibernation refusal is 409 with its text (step 9); a version conflict is the existing 409 wording via `shipImmutableConflict`; another error is the existing 502.
- Audit `ship` with `Detail: "shipped " + ver + " (cli, rootfs)"`; 201 with the same body shape.

- [ ] **Step 1: Write the failing tests**

`apiship_rootfs_test.go` uses the existing helpers (`newConsoleFixture`, `cliToken`, `liftShipBudget`, `postShip`, `randomBytes`; `apicli_test.go:933-1043`) with app `shop` in account `bab`, and gives the fixture a scratch pool as the seed tests do (`apiinstanceseed_test.go:79`: `fx.srv.seedScratch = newSeedScratch(t.TempDir(), func(string) (int64, error) { return 64 << 30, nil })`).

```go
// rootfsMeta is the meta part `carlos ship --rootfs` sends.
func rootfsMeta(t *testing.T, version string, size int, hibernate bool) shipPart {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": version, "kind": "rootfs", "rootfs_size": size,
		"hibernate": hibernate, "processes": map[string]any{"web": map[string]any{"command": []string{"bin/web"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

func TestAPIShipRootfsHappy(t *testing.T) {
	fx := rootfsShipFixture(t) // the app, a token, the scratch pool, the budget lifted
	img := randomBytes(t, 3<<20)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	m, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatal(err)
	}
	a := m.Artifacts[release.RootfsArtifactKey]
	sum := sha256.Sum256(img)
	if m.Kind != release.KindRootfs || len(m.Artifacts) != 1 || a.File != release.RootfsArtifactFile || a.Size != int64(len(img)) || a.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest = %+v", m)
	}
	if m.Processes["web"].Command[0] != "bin/web" || m.Hibernate {
		t.Fatalf("processes/hibernate = %+v %v", m.Processes, m.Hibernate)
	}
	if ents, _ := os.ReadDir(fx.fx.srv.seedScratch.dir()); len(ents) != 0 {
		t.Fatalf("scratch left behind: %v", ents)
	}
}
```

and, in that shape:
- `TestAPIShipRootfsReshipIsANoOp` (Review Focus 4): the same bytes and meta again are 200; the store holds one manifest.
- `TestAPIShipRootfsReshipWithOtherProcessesIsAConflict`: same bytes, another `web` command, is 409 C29; with `hibernate: true` likewise; with `jit: true` likewise.
- `TestAPIShipRootfsCarriesJIT` (R11): a meta with `jit: true` gives a manifest with `JIT`; the next version without it ships (201) with `JIT` false.
- `TestAPIShipFirstShipsOfTwoKindsAtOnce` (finding 9, through the real door): `fx.srv.cfg.Releases` wrapped in a store whose `Put` of `release.AppKindMarkerKey("bab", "shop")` blocks until two have arrived; a binary ship and a rootfs ship to the empty app `shop`, in two goroutines (both admitted by `shipSem`'s two slots and both past step 7). One answers 201; the other 409 with C80 or C81 naming the winner's version; the bucket holds one manifest, of the winner's kind, and none of the loser's artifact bytes; the scratch dir is empty.
- `TestAPIShipRefusesAfterAnUnpublishedFirstShip`: a marker for binary `0.1.0-1` with no manifest: a rootfs ship is 409 C80 before the body; a binary ship of `0.1.0-1` is 201.
- `TestAPIShipRefusesABinaryReleaseToARootfsAppBeforeTheBody` (Review Focus 3): after a rootfs ship, a binary ship whose body is a `meta` part followed by a reader that fails the test if more than 64 KiB past the meta are read is 409 with C19's text; the same for a rootfs ship to an app with a binary release (C18), and for a hibernation change (C20, C21).
- `TestAPIShipRootfsDeclaredTooBigIsRefusedBeforeTheBody`: `apiShipMaxBytesRootfs` lowered to 1 MiB; `rootfs_size` 2 MiB is 413 C26 with the same failing reader.
- `TestAPIShipRootfsPartLongerOrShorterThanDeclared`: 400 C28 both ways; a part one byte past `rootfs_size` plus framing is 413.
- `TestAPIShipRootfsRefusesAnotherPartName` (C27) and `...ASecondPart` (the existing `max 1` sentence).
- `TestAPIShipRootfsRefusesBadProcesses`: no `web` is 400 C01; an unknown key inside a process (`"comand"`) is 400 C16; `"processes": null` is 400 C17; no `processes` key is 400 C17.
- `TestAPIShipRootfsRefusesCapabilities`: 400 with C15.
- `TestAPIShipRootfsWithoutASizeIsRefused`: 400 C25.
- `TestAPIShipBinaryWithProcessesIsRefused`: a binary meta with `processes`, `hibernate: true` or `jit: true` is 400 C13.
- `TestAPIShipRootfsToATemporaryAppIsRefused`: the temporary sentence with "ship a rootfs release to it".
- `TestAPIShipRootfsToAControlPlaneAppIsRefused`: C24.
- `TestAPIShipRootfsWaitsForTheScratchPool`: another reservation held for `bab/shop` gives the pool's own 429 sentence, and nothing is written.
- `TestAPIShipInvalidKindNamesRootfs`: kind `"oci"` is 400 C22.
- The existing `TestAPIShipTooBig` (`apicli_test.go:1178`) passes unchanged: the lowered limit still answers 413 for a binary over `apiShipMaxBytes`.

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test ./internal/console/ -run 'TestAPIShipRootfs|TestAPIShipRefusesABinaryReleaseToARootfsApp|TestAPIShipFirstShipsOfTwoKinds|TestAPIShipRefusesAfterAnUnpublishedFirstShip|TestAPIShipBinaryWithProcesses|TestAPIShipInvalidKindNamesRootfs|TestAPIShipTooBig|TestAPIShipHappy|TestAPIShipStatic' -count=1`
Expected: the new tests FAIL; `TestAPIShipTooBig`, `TestAPIShipHappy` and `TestAPIShipStatic` PASS.

- [ ] **Step 3: Implement** the order and `shipRootfsParts` above.

- [ ] **Step 4: Run them to see them pass**, then the whole ship family

Run: the Step 2 command, then `nice -n 10 go test ./internal/console/ -run 'TestAPIShip|TestShip' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apicli.go internal/console/apiship_rootfs.go internal/console/apiship_rootfs_test.go approved_rootfs_copy_test.go
git commit -m "console: the ship door takes rootfs, with kind and hibernation fixed (rootfs Plan 1 Task 8)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 9: `carlos ship --rootfs`

**Files:**
- Modify: `cli.go:2158-2175` (five flags, and the branch after `fs.Parse` at `:2174`, before the positional check at `:2181`), `cli.go:2310-2333` (the direct-mode mint moves into `mintDirectVersion`, called from both bodies)
- Create: `ship_rootfs.go`, `apimode_rootfs.go`, `ship_rootfs_test.go`, `apimode_rootfs_test.go`
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C30 to RFS-1-C44, RFS-1-C84)

**Interfaces:**
- Consumes: Tasks 2 to 7; `release.CheckShipKind`, `release.ShipSpooled`; `resolveMode`, `resolveMutationMessage`, `printUsing`, `resolvedAccount`, `resolvedApp`, `openStore`, `colorFor`, `mutedf`, `humanBytes`, `shipNow`, `version.Build` (as `runShip` uses them, `cli.go:2158-2363`); `s.c.doMultipart` (`auth.go:487`), `writeFilePart`, `apiErrorFromBody`, `apiShipResult` (`apimode.go:417`).
- Produces:
  - `type rootfsShipOpts struct { src, processesFile string; hibernate, jit, check bool; app, ver, label, notes, swap string; ... }` filled by `runShip`
  - `func runShipRootfs(fs *flag.FlagSet, o rootfsShipOpts)`
  - `func readProcessesFile(path string) (map[string]release.Process, error)`: `release.DecodeProcesses` over the file, errors wrapped as C39
  - `type builtRootfs struct { tree *rootfsimage.Tree; procs map[string]release.Process; image string; size int64; jit bool }` (`jit` is the `--jit` flag, carried for the manifest and for `--check`'s warning)
  - `func buildRootfs(ctx context.Context, src string, procs map[string]release.Process, scratch string, write bool) (*builtRootfs, error)`: open the source (`openRootfsSource`, Task 10 widens it to image names; here it is `rootfsimage.Open`), `CheckProgramsArch` for a directory source, `ApplyImageConfig`, `FillConsole` (printing C40), `ValidateProcesses`, `ResolveCommands`, `AddMountPoints`, C41 when `Skipped > 0`; with `write`, `WriteSquashfs` to `<scratch>/rootfs.squashfs` and C42
  - `var shipRootfsMaxBytes = release.MaxRootfsBytes` (lowered in tests); over it is C43
  - `const shipRootfsTimeout = 75 * time.Minute`
  - `func (s *apiSession) shipRootfs(ctx context.Context, a apiAcct, app, version string, b *builtRootfs, hibernate bool, label, notes string, messages ...string) (apiShipResult, error)`: meta `{version, kind: "rootfs", label, notes, message, swap: s.shipSwap, processes, hibernate, jit, rootfs_size}` (`hibernate` and `jit` only when true), then one file part `rootfs-linux-arm64` from `b.image`; a 400 whose error is `invalid kind (want "binary" or "static")` (the pre-rootfs console's literal, `apicli.go:1944`) becomes C44
  - `func mintDirectVersion(st release.Store, acct, app, ver string) string`

Flag rules, checked in this order before anything is read:
- `--check`, `--hibernate`, `--jit` or `--processes` without `--rootfs` is C38; `--jit`'s help is C84;
- `--rootfs` with any of `--kind`, `--target`, `--capabilities`, `--program-change` set (`fs.Visit`) is C35 naming the first;
- `--rootfs` with positional arguments is C36;
- `--rootfs` without `--processes` is C37;
- the C34 usage when `--app` cannot be resolved for a ship (API mode resolves it as `runShip` does; `--check` needs no app, no login and no console).

The run: scratch is `os.MkdirTemp("", "carlos-rootfs-*")`, removed on every path (no `log.Fatal` while it exists: return errors to `runShipRootfs`, which removes the scratch and then fails). `--check` builds without writing and hands over to Task 11 (until then it prints nothing and exits 2, removed in Task 11). A ship builds with writing, checks the size before dialing, then in API mode calls `shipRootfs` and prints the `shipped` line exactly as `runShipAPI` does (`cli.go:2511-2518`); in direct mode it mints with `mintDirectVersion`, runs `CheckShipKind`, and `ShipSpooled` (which repeats the check at publication, Task 3) with `JIT: b.jit`, `BuiltBy: "carlos " + version.Build`, `BuiltAt: shipNow()`, then the same `shipped` line `runShip` prints (`:2359`).

- [ ] **Step 1: Write the failing tests**

`ship_rootfs_test.go`:
- `TestShipRootfsFlagRefusals`: through the built binary (`sharedCarlos`, `carlosTestEnv`, `cmd.Dir` a scratch dir), each rule above gives its sentence and a non-zero exit, and contacts no console (`CARLOS_CONSOLE=` from `carlosTestEnv`).
- `TestReadProcessesFileIsStrict`: an unknown key is C39 wrapping C16; `null` wraps C17; a valid file decodes.
- `TestShipRootfsDirectFromADirectory`: with `versioningCLI` (`cli_test.go`), a directory holding `rails/bin/rails` (an aarch64 ELF header, 0755), `rails/config/application.rb` and `usr/bin/ruby` (aarch64), and `processes.json` `{"web": {"command": ["bin/rails", "server"], "working_dir": "/rails"}}`; `carlos ship -app shop -version 0.1.0-1 --rootfs <dir> --processes processes.json` prints C40 for Rails and `shipped`; `release.GetManifest` reads kind rootfs, the one artifact, `console` filled, `JIT` false; the same with `--jit` and `-version 0.1.0-2` reads `JIT` true; the stored image opens with `squashfs.New` and holds `rails/bin/rails` and every mount point.
- `TestShipRootfsRefusesAnAmd64Directory`: an x86-64 ELF under `usr/bin` is C47 and nothing is stored.
- `TestShipRootfsRefusesAnOversizedImageBeforeShipping`: `shipRootfsMaxBytes` lowered (in process, through `runShipRootfs` with a DirStore) gives C43 and no manifest.
- `TestShipRootfsRemovesItsScratch`: on success and on a refusal, nothing named `carlos-rootfs-*` is left in the test's `TMPDIR`.

`apimode_rootfs_test.go` (httptest servers, the `TestAPISessionShipMultipart` shape, `apimode_test.go:216`):
- `TestAPISessionShipRootfsSendsMetaThenTheImage`: the meta part's JSON has exactly `version`, `kind`, `processes`, `rootfs_size` (and `hibernate` and `jit` only when true); the one file part is `rootfs-linux-arm64` with the image's bytes.
- `TestAPISessionShipRootfsNamesAnOldConsole`: a 400 `{"error": "invalid kind (want \"binary\" or \"static\")"}` becomes C44.

- [ ] **Step 2: Run them to see them fail**

Run: `TMPDIR=/tmp/g nice -n 10 go test . -run 'TestShipRootfs|TestReadProcessesFile|TestAPISessionShipRootfs' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement** as the Interfaces block and the rules say.

- [ ] **Step 4: Run them to see them pass**, plus the existing ship tests

Run: the Step 2 command, then `TMPDIR=/tmp/g nice -n 10 go test . -run 'TestShip|TestAPISessionShip|TestDeploy' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cli.go ship_rootfs.go apimode_rootfs.go ship_rootfs_test.go apimode_rootfs_test.go approved_rootfs_copy_test.go
git commit -m "ship: carlos ship --rootfs builds the image locally and ships it (rootfs Plan 1 Task 9)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 10: The local container runtime: finding it, image names, importing a tree

**Files:**
- Create: `ship_runtime.go`, `ship_runtime_test.go`, `internal/rootfsimage/tar.go`, `internal/rootfsimage/tar_test.go`
- Modify: `ship_rootfs.go` (`buildRootfs` calls `openRootfsSource`)
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C49, C57, C58, C59)

**Interfaces:**
- Produces:
  - `func (t *Tree) WriteTar(w io.Writer) error`: entries in path order as a tar stream with their owner, mode and time; the second and later paths of a `src` as `TypeLink` to the first; no root entry.
  - `type runnerFunc func(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error)` (stdout; an error carries stderr)
  - `type containerRuntime struct { name string /* "docker" or "podman" */; run runnerFunc }`
  - `func findContainerRuntime() (containerRuntime, error)`: `CARLOS_CONTAINER_RUNTIME` (`docker` or `podman`) if set, else `docker` on `PATH`, else `podman`; none is `errNoRuntime` (C57)
  - `func (rt containerRuntime) saveImage(ctx context.Context, ref, out string) error`: docker `save -o <out> <ref>`, podman `save --format oci-archive -o <out> <ref>`; failure is C59
  - `func (rt containerRuntime) importTree(ctx context.Context, t *rootfsimage.Tree, name string) error`: `WriteTar` piped into docker `import --platform linux/arm64 - <name>` or podman `import --os linux --arch arm64 - <name>`
  - `func looksLikeImageRef(s string) bool`: an optional `host[:port]/`, lower-case path components of `[a-z0-9]+([._-][a-z0-9]+)*` separated by `/`, an optional `:tag` (`[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`), an optional `@sha256:<64 hex>`
  - `func openRootfsSource(ctx context.Context, src, scratch string) (*rootfsimage.Tree, error)`: an existing path goes to `rootfsimage.Open`; else an image name is saved to `<scratch>/image.tar` with the runtime and opened with `OpenArchive` (no runtime: C58); else C49

- [ ] **Step 1: Write the failing tests**

- `TestWriteTarRoundTripsThroughApplyLayer` (`internal/rootfsimage`): a tree written with `WriteTar` and read back into a new tree with `ApplyLayer` has the same entries, owners, modes, times, link targets, bytes and hardlink sharing.
- `TestFindContainerRuntime`: with `PATH` pointed at a scratch dir holding a `podman` stub only, podman; with both, docker; `CARLOS_CONTAINER_RUNTIME=podman` with both, podman; neither, C57.
- `TestLooksLikeImageRef`: `shop`, `shop:latest`, `example.com:5000/team/shop:1.2`, `shop@sha256:<64 hex>` yes; `./shop`, `Shop`, `shop:`, `/abs`, `a//b` no.
- `TestOpenRootfsSourceSavesAnImageName`: a fake runner records `save` with the image name and writes a legacy archive (Task 4's builder) to the `-o` path; the tree opens from it.
- `TestOpenRootfsSourceWithNoRuntime` (C58) and `...WithNeitherPathNorName` (C49).
- `TestImportTreeArgs`: the fake runner sees the docker and podman argv above and a tar on stdin.

- [ ] **Step 2: Run them to see them fail**

Run: `nice -n 10 go test . ./internal/rootfsimage/ -run 'TestWriteTar|TestFindContainerRuntime|TestLooksLikeImageRef|TestOpenRootfsSource|TestImportTreeArgs' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement.** The production `runnerFunc` is `exec.CommandContext(ctx, bin, args...)` with `cmd.Stdin = stdin`, stdout captured, stderr captured into the error.

- [ ] **Step 4: Run them to see them pass.** Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add ship_runtime.go ship_runtime_test.go ship_rootfs.go internal/rootfsimage/tar.go internal/rootfsimage/tar_test.go approved_rootfs_copy_test.go
git commit -m "ship: find docker or podman, ship a local image by name (rootfs Plan 1 Task 10)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 11: `carlos ship --check`

How the check probes the socket. On macOS and Windows, and with Docker Desktop on Linux, the runtime is a VM: a unix socket created inside a container cannot be dialed from the host through a shared directory. So the probe always runs inside the web container, with `docker exec`, from a linux carlos binary bind-mounted read-only at `/opt/carlos/carlos` (the path where the box binds its trampoline). The binary is, in order: `CARLOS_CHECK_PROBE` if set; on Linux, this binary itself when it is static (no `PT_INTERP`); else the signed `carlos-linux-arm64` of this version from the public releases (`carlos-linux-<arch>` on a Linux host with a dynamic build), fetched through `publicrelease.Feed.Asset` (`internal/publicrelease/feed.go:111`, the self-update feed, `update.go:97`) into `os.UserCacheDir()/carlos/check-probe/<tag>/` and re-hashed against its recorded digest on each use. A development build with none of these is C76.

**Files:**
- Create: `ship_check.go`, `ship_check_probe.go`, `ship_check_test.go`, `ship_check_probe_test.go`
- Modify: `main.go:36-41` (`__rootfs-check-probe` beside `__registry-child`, before the dispatch switch, so it is no command the docs gate counts), `ship_rootfs.go` (the `--check` hand-off from Task 9)
- Modify: `approved_rootfs_copy_test.go` (+= RFS-1-C60 to RFS-1-C77, RFS-1-C85)

**Interfaces:**
- Consumes: `containerRuntime`, `importTree` (Task 10); `builtRootfs` (Task 9); `release.RootfsHealthTimeout`, `DefaultReleaseTimeoutSec`, `ProcessWeb`, `ProcessRelease`, `ProcessConsole` (Task 2); `cgroup.TierChildren.MemoryMax` (`internal/cgroup/cgroup.go:93`, 1 GiB: the rootfs tier, deviation 9); `publicrelease.Feed`, `updateFeed()`, `releaseBuild` (`update.go:59`); `version.Build`.
- Produces:
  - `func runRootfsCheckProbe(args []string) int`: flags `--socket` and `--timeout`; polls `GET /` over the unix socket every 250 ms with `net/http` and a unix `DialContext`; prints one JSON line `{"status":N,"after_ms":M}` and returns 0 on the first answer below 500; at the timeout prints `{"status":<last or 0>,"ports":[...]}` and returns 1, `ports` being the LISTEN rows (`st == 0A`) of `/proc/net/tcp` and `/proc/net/tcp6`
  - `func checkProbeBinary(ctx context.Context) (string, error)`
  - `type checkReport struct { lines []string; failed bool }`
  - `func runRootfsCheck(ctx context.Context, rt containerRuntime, b *builtRootfs, probe string, out io.Writer) checkReport`
  - `const checkUID = 65534`, `checkInstanceID = "check"`, `checkHost = "shop.example.com"`, `workerSettle = 5 * time.Second`, `checkLogLines = 20`

`runRootfsCheck`, in order. Every name starts `carlos-check-<8 hex>`, and every object made is removed in a deferred cleanup under `context.WithoutCancel` with 30 s, on every path; `runShipRootfs` runs the check under `signal.NotifyContext(ctx, os.Interrupt)`.
1. C60 (memory `humanBytes` of `TierChildren.MemoryMax`, seconds of `RootfsHealthTimeout`); C85 when `!b.jit` and `rootfsimage.JITProgram(b.tree, b.procs)` is ok (R11: a local runtime does not apply `MemoryDenyWriteExecute`, so the check passes where a box would stop the process; a warning, it does not fail the report); C61 when `docker info --format {{.Architecture}}` (podman `info --format {{.Host.Arch}}`) is not `aarch64`/`arm64`.
2. `importTree` into `<prefix>:latest`.
3. Two volumes, `-data` and `-run`, `volume create --driver local --opt type=tmpfs --opt device=tmpfs --opt o=uid=65534,gid=65534,mode=0700`.
4. An env file (0600, in the scratch dir) per process: the process's `Env`, then `CARLOS_SOCKET=/run/carlos/instances/check/app.sock`, `CARLOS_DB=/data/instances/check/shop.example.com.db`, `CARLOS_HOST=shop.example.com`, `CARLOS_REGION=local`. No `CARLOS_CONTROL_SOCKET` or `CARLOS_PURGE`: nothing serves them here.
5. The common `run` argv: `--read-only --tmpfs /tmp --memory <M> --memory-swap <M> --cap-drop ALL --security-opt no-new-privileges --platform linux/arm64 --user 65534:65534 -v <data>:/data/instances/check -v <run>:/run/carlos/instances/check -v <probe>:/opt/carlos/carlos:ro --env-file <file> -w <WorkingDir or /> --entrypoint <Command[0]> --label carlos-check=<id> <image> <Command[1:]...>`.
6. `release`, if declared: `run -d`, then `wait` under its timeout (`TimeoutSec` or `DefaultReleaseTimeoutSec`); exit 0 is C63; a non-zero exit is C64 and the last `checkLogLines` lines of `logs`; the timeout is C65. A failure stops the check.
7. `web`: `run -d`, then `exec <web> /opt/carlos/carlos __rootfs-check-probe --socket <CARLOS_SOCKET> --timeout 120s`. A 0 is C66. Otherwise, from `inspect` and `logs --tail 20`: `OOMKilled` is C71; exited with a log line containing `Read-only file system` is C72 (dir `/data/instances/check`); exited otherwise is C70 and the lines; `exec format error` in the run or exec output is C62; still running with ports is C68; with a last status of 500 or more is C69; else C67.
8. Workers, only after a healthy `web` (spec §5.2 order): each `run -d`; after `workerSettle`, running is C73; exited is C71, C72 or C70 as for web.
9. `console` is never started (spec §5.10).
10. C74 when nothing failed, else C75 and exit 1.

- [ ] **Step 1: Write the failing tests**

`ship_check_test.go`, over a fake `runnerFunc` that records every argv and answers from a script:
- `TestRootfsCheckHappyPath`: a release, a web and one worker; the recorded calls are import, two volume creates, release run and wait, web run, the probe exec, worker run, inspect, then the cleanup `rm -f` of three containers, `volume rm` of two volumes and `rmi` of the image; the report holds C63, C66, C73 and C74.
- `TestRootfsCheckRunArgs`: web's `run` argv holds every flag of step 5, with the probe mount read-only and uid 65534, and the env file holds `CARLOS_SOCKET`, `CARLOS_DB`, `CARLOS_HOST`, `CARLOS_REGION` and the process's own env, and no `CARLOS_CONTROL_SOCKET`.
- `TestRootfsCheckClassifiesWebFailures`: a table, one case per message: probe JSON with ports `[3000]` while running (C68, "3000"); status 503 (C69); `OOMKilled` (C71); exited 1 with `Read-only file system` in the logs (C72); exited 1 otherwise (C70 with the log tail); `exec format error` (C62); timeout with nothing listening (C67).
- `TestRootfsCheckReleaseFailureStopsTheCheck`: exit 3 gives C64 and no web is run.
- `TestRootfsCheckWorkerThatExits`: C70 for the worker, and the report fails.
- `TestRootfsCheckNeverStartsConsole`.
- `TestRootfsCheckWarnsAboutAJITWithoutTheFlag` (R11): a web of `["node", "server.js"]` with `usr/local/bin/node` in the tree and `jit` false: the report holds C85 naming `web` and `node`, before the import, and still ends C74 when everything else passes; with `jit` true, no C85; a Rails web, no C85.
- `TestRootfsCheckCleansUpOnEveryPath` (Review Focus 5): for a failure injected at each recorded step in turn, and for a context cancelled at each step, the cleanup removes every container, volume and image created before it, and nothing else (the fake keeps the set of live objects and must end empty).

`ship_check_probe_test.go`:
- `TestCheckProbeAnswersOnTheFirstHealthyStatus`: a unix-socket HTTP server answering 503 twice then 200; `runRootfsCheckProbe` returns 0 and prints status 200.
- `TestCheckProbeTimesOutAndNamesListeningPorts`: no server; the parse of a sample `/proc/net/tcp` (a test seam for the path) returns port 3000 for a LISTEN row and nothing for an ESTABLISHED one.
- `TestCheckProbeBinaryOrder`: `CARLOS_CHECK_PROBE` wins; on Linux a static executable is used as is; a dynamic one with a dev `version.Build` is C76; a release tag fetches from an httptest feed (the update tests' keypair and seams, `update_test.go`) into a scratch cache dir and reuses it the second time without a request.

- [ ] **Step 2: Run them to see them fail**

Run: `TMPDIR=/tmp/g nice -n 10 go test . -run 'TestRootfsCheck|TestCheckProbe' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement** as the Interfaces block and the steps above say.

- [ ] **Step 4: Run them to see them pass.** Expected: PASS.

- [ ] **Step 5: Try it once against a real runtime** (optional, where Docker or Podman is installed and allowed on the machine)

Build `carlos` for the host, make a directory with an aarch64 static web server that binds `CARLOS_SOCKET` (built from a twenty-line Go program with `GOOS=linux GOARCH=arm64`), and run `carlos ship --rootfs <dir> --processes <file> --check`. Expected: C66 and C74, and `docker ps -a --filter label=carlos-check`, `docker volume ls --filter name=carlos-check` and `docker images 'carlos-check-*'` empty afterwards. Record the outcome in the task's amadan note; skip on a shared machine without a runtime.

- [ ] **Step 6: Commit**

```bash
git add ship_check.go ship_check_probe.go ship_check_test.go ship_check_probe_test.go main.go ship_rootfs.go approved_rootfs_copy_test.go
git commit -m "ship: carlos ship --check runs the image locally the way a box would (rootfs Plan 1 Task 11)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 12: Censuses, size and the plan's gate

**Files:**
- Create: `internal/provision/testdata/plan14-root-reads-rootfs-apps-1.tsv`, `docs/superpowers/notes/census-proposal-rootfs-apps-1.md`
- Modify: `internal/provision/plan14_root_reads_test.go:1440-1443` (load the overlay after `db-region-forward-3`, then the new seal)

- [ ] **Step 1: The root-read overlay**

Run: `nice -n 10 go test ./internal/provision/ -run 'TestPlan14RootReadCensus$' -count=1`
Expected: FAIL, naming new units in `internal/rootfsimage`, `ship_rootfs.go`, `ship_runtime.go`, `ship_check.go`, `ship_check_probe.go`, `apimode_rootfs.go`, `internal/release/rootfs_ship.go` and `internal/console/apiship_rootfs.go`, and changed envelopes for `.`, `internal/console`, `internal/release`, `internal/hostops` and `go.mod`.

Write the overlay by the recipe the existing overlays follow (header lines, then for each unit an `@legacy <sha256 of the row> <row>` line and the row, then `@coverage <dir> <hash>` lines; get the values by printing the scan entry, the inventory entry and the coverage just before the final `compareRootReads` call, then restoring the test). Every CLI unit is `legacy accepted-legacy`, basis `root-input (J4, as main's db.go units); the carlos CLI on a person's machine, as the person (no box unit)`, plus what it reads: the image or directory the person named, its own scratch under the system temp dir, the processes file, the docker or podman CLI it runs, the probe's cached download under the user cache dir, and, for the in-container probe, `/proc/net/tcp` inside the check container. The console unit reads only the upload it spooled into its own scratch. `rev3=PROPOSED-rootfs-apps-1` on each. Load it after `db-region-forward-3` and pin the new seal (print `rootReadLegacySeal(inv)` once).

- [ ] **Step 2: The proposal**

Write `docs/superpowers/notes/census-proposal-rootfs-apps-1.md`: each new or changed unit, record-write and root-read, what it touches and why it decides nothing for root; the new module in `go.mod`. Reply on amadan carlos/platform #280 (as this session's agent account, per the `amadan` skill) asking for `census-ruling-rootfs-apps-1`. After the ruling, flip `PROPOSED-rootfs-apps-1` to `census-ruling-rootfs-apps-1` in both censuses and recompute the fingerprints and the seal.

- [ ] **Step 3: The size**

Run: `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w" -o "$TMPDIR/carlos-size" . && wc -c < "$TMPDIR/carlos-size" && rm "$TMPDIR/carlos-size"`
Expected: under 52,000,000, and within about 1 MB of the same build at 64a002c8. Put both numbers in the branch description.

- [ ] **Step 4: The gate**

```bash
export GOFLAGS=-buildvcs=false
go build ./... && go vet ./... && test -z "$(gofmt -l .)"
TMPDIR=/tmp/g nice -n 10 make test
GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...
TMPDIR=/tmp/g nice -n 10 go test -race ./internal/rootfsimage/ ./internal/release/ -count=1
```

Expected: every command exits 0.

- [ ] **Step 5: Commit**

```bash
git add internal/provision/testdata/plan14-root-reads-rootfs-apps-1.tsv internal/provision/plan14_root_reads_test.go docs/superpowers/notes/census-proposal-rootfs-apps-1.md
git commit -m "rootfs: census overlay and proposal for Plan 1 (rootfs Plan 1 Task 12)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

## Self-review notes

- **Spec coverage.** §5.0 kind fixed and hibernation refused at ship: Tasks 3 and 8 (`CheckShipKind` before the body, in both doors; direct mode in Task 9). §5.1 sources (OCI layout, `docker save`/`podman save` archives, a local image name, a plain directory): Tasks 4, 5, 10; flattening and whiteouts: Task 4; arm64 only with the `buildx` fix named: Tasks 4 (C45, C46) and 5 (C47); mount points: Task 5; the manifest entry and the additive fields: Task 2; old boxes never stage it: Task 2 (the frozen old rule and today's adopt skip); 2 GiB streamed through the console, never presigned: Tasks 3 and 8; image format stated: Task 6. §5.2's manifest half (names, argv, `env`, `working_dir`, `timeout_sec`, binary apps unchanged): Task 2; `CARLOS_SOCKET` and `CARLOS_DB` appear only in `--check` (Task 11), the box half is Plans 2 and 3. §5.2.1's default and maximum timeout: Task 2. §5.8: Task 11 (read-only root, a writable instance dir, private `/tmp`, the `CARLOS_*` vars, the rootfs tier's memory (1 GiB, R9), the health bound, workers seen alive, and the five failure reports), with the static checks (architecture, processes, size) in Tasks 4, 5, 7, 9 run by every ship. §5.10's fill-in: Task 7, printed in Task 9. §5.11's manifest and ship half: Tasks 2, 7, 8, 9, 11. §11's calls carried: input flattened locally, Docker needed only for `--check` and image names, 2 GiB, 120 s, 10-minute default.
- **Out of scope, on purpose:** staging, the sweep, units, the probe, the trampoline, records, always-on, workers on a box, `release` at swap, `carlos run`, placement, docs (`docs/site/cli.md` names no new command, since `--rootfs` is a flag on `carlos ship`; Plan 4 writes the guide), `carlos deploy --rootfs`.
- **The first-ship race is closed** (Astra R1 finding 9). Two first ships of different kinds to one app can both pass the door's pre-body `CheckShipKind` (the ship semaphore admits two at once, `server.go:1396`, and the direct-mode ship never reaches the console). Publication settles it: each runs `establishShipKind`, and only one create-only marker put can land (deviation 10). Tests: `TestFirstShipsOfTwoKindsRaceOneWinner` (Task 3) and `TestAPIShipFirstShipsOfTwoKindsAtOnce` (Task 8).
- **R11, the JIT opt-in:** `Manifest.JIT` and its shape rule (Task 2), the `--jit` flag (Task 9), the door's meta (Task 8), the `--check` warning (Tasks 7 and 11). The box half (rendering the start without `MemoryDenyWriteExecute`, checking the effective property) is Plan 2's.
- **Proportion.** Test code appears where the values are the point (names, refusals, the frozen rule, the door's order); every other step names the signature and the behaviour.
