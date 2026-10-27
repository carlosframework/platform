# Rootfs apps Implementation Plans: Index

> **For agentic workers:** this file is the map. Each plan it names is a
> self-contained implementation plan with the superpowers header; execute
> them in the order below with superpowers:subagent-driven-development or
> superpowers:executing-plans. Do not start a plan whose dependencies are
> not merged on `main`.

**Goal:** Build rootfs apps (amadan carlos/platform #366): a release may
carry a read-only root filesystem built locally from an OCI image or a
directory, run as a nested instance under systemd on the customer's own
boxes, always-on by default, with declared `web`, worker, `release` and
`console` processes, an operator-granted egress allow, and interactive
sessions.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 4
(bc45f56b), approved by Paul 2026-10-24. Rulings R1 to R6 (§2.1), Paul's
later rulings R7 to R10 (below) and the calls in §11 are requirements;
plans cite the section beside the task that answers it.

**Built against:** `main` at 64a002c8.

**Copy:** every user-facing string of the series goes in one deck,
`2026-10-24-rootfs-apps-copy.md`, assembled from the string tables each plan
carries (IDs `RFS-<plan>-C<nn>`). Plan 1 Task 1 puts the gate in place and
gets Paul's review before any task writes a string (the deck was approved by delegation on 2026-10-24). Copy voice: no em
dashes; neutral names only (`shop`, `example.com`), never a tenant's, in
tests too. IDs match `^RFS-[1-6]-C(0[1-9]|[1-9][0-9]{1,2})$`: two digits
to C99, three from C100 (Plan 4 runs to C138), no leading zero (so Plan 2's
first-draft `RFS-2-C03a` is `RFS-2-C12`; Astra R2 finding 5). A placeholder is written `<name>` (Plans 1, 2
and 4) or as the Go verb the code formats (`%s`, `%d`, `%q`; Plans 3, 5
and 6); the gate (`movesTextApplied`) reads both. Two rows are struck by a
later plan, through the gate's struck-row rule: RFS-1-C15 by Plan 5 Task 2a
(replaced by RFS-5-C43) and RFS-3-C28 by Plan 6 Task 16 (replaced by
RFS-6-C62). Both are live, reviewed and built until then. The rule (Plan 1
Task 1): the deck's status `struck`, read by `parseCopyTableStatuses` for
this deck only; a struck row stays in `rootfsCopyIDs`, joins
`rootfsCopyStruck`, leaves `rootfsCopyBuilt`, and is never reviewed, built
or checked as applied. The deck exists (372 rows, none struck).

## The series

| # | plan | produces | depends on |
|---|---|---|---|
| 1 | `2026-10-24-rootfs-apps-1-ship.md` | the copy gate; manifest `kind: "rootfs"`, `processes`, `hibernate`; validation; `release.AppKind`; `carlos ship --rootfs ... --processes <file.json> [--hibernate]` (OCI or directory to squashfs, locally, with the mount points and an empty `/etc/resolv.conf`); the ship door's kind-fixed refusal and rootfs upload cap; `carlos ship --check`; the framework `console` fill-in | `main` |
| 2 | `2026-10-24-rootfs-apps-2-box-isolation.md` | `registry.Route.Runtime` and its column (fixed at mint); staging the image; sweep coverage; the rootfs unit templates and the rootfs probe (with `/dev/pts` hidden); the trampoline's rootfs launch shape; the control service's rootfs start path; the 1 GiB rootfs tier; the box's `rootfs_ready` report; the box-side placement refusal and its two halves (`RootfsBoxReady`, `OwnBoxAllowed`); the fleet owner record's key and reader | Plan 1 merged |
| 3 | `2026-10-24-rootfs-apps-3-lifecycle.md` | Group A: `Record.Runtime` and its materialization; the predicates over the column; hibernation fixed at mint; always-on nested instances; rootfs swaps; `carlos run` for rootfs (off fleet boxes) and `--version`; moves refuse rootfs. Group R: the `release` process (before an overlap swap, and inside a wake). Group W: workers | Plans 1 and 2 merged; Groups R and W each need Group A only (Paul, 2026-10-26) |
| 4 | `2026-10-24-rootfs-apps-4-console-and-docs.md` | the console's rootfs placement checks and instance creation; the fleet owner record's writer (Task 5a); the single-tenant deployment setting; the guide and contract docs; the sample Rails app; the dev-fleet end-to-end checklist (spec §6.1) on the R10 box | Plans 1 to 3 merged: Plan 3's Groups A and W (the sample app may declare workers, Plan 3 pre-flight row 6.1), not Group R. Until Group R lands the sample migrates in its web command, `bin/rails db:prepare` before Puma, as Rails 8's own Docker entrypoint does, and declares no `release` (Paul, 2026-10-26) |
| 5 | `2026-10-24-rootfs-apps-5-egress-allow.md` | the egress grant (R8's authority, console, signed, delivered), egress on rootfs releases, its rendering as `IPAddressAllow=` on the instance slice, hostname re-resolution | Plans 1, 2 and 4 merged |
| 6 | `2026-10-24-rootfs-apps-6-interactive.md` | `carlos run -it` and `carlos console`; the per-app allow; the CLI-console WebSocket, the box-dials-the-console door, the box's tty units; `carlos run` on fleet boxes over that door (R7); audit and limits | Plans 2 and 3 merged |

```
main ─► Plan 1 ─► Plan 2 ─► Plan 3 ─► Plan 4 (dev-fleet e2e = spec §6 step 1) ─► Plan 5
                              └─────► Plan 6 (also needs Plan 2)
```

Plans 5 and 6 are needed for spec §6 step 4, not step 1. Plan 6 can be
built beside Plan 4; Plan 5 follows Plan 4, because who may grant egress
depends on the console's single-tenant setting (Plan 4 Task 1, ruling R8).
No step of spec §6 step 1 depends on Plan 6: `carlos run` on a fleet box
arrives with Plan 6 Task 16 (R7). Plan 4 Task 5a (the fleet owner record)
must merge before any rootfs instance can start on a fleet box: until then
every fleet box refuses, which is the fail-closed direction.

## Coordination with #328/#329 (agreed 2026-10-25 on amadan #328)

- **Plan 5 is withdrawn.** #328 (branch `instance-egress-sizes-328-329`) is the
  only egress mechanism: a signed operator policy object
  `control/app-policy/<sqid>/<app>.json`, no build declaration. Rootfs apps
  get egress through it like any nested instance; RFS-1-C15 (no
  `capabilities` on rootfs releases) stays.
- **R8** (fleet owners grant for their own apps, owners only) becomes a
  follow-up owner door writing #328's object, pending Paul. #328 v1 is
  operator-only.
- **Slices and IP properties:** #328 writes only `IPAddressAllow=`, only on
  per-host slices `carlos-instances-<host>.slice`, and drops any allow that
  is a box-own address (re-checked every 30 s). Plan 2 Task 7a writes only
  `IPAddressDeny=` (the box's own addresses, #367) on `carlos-instances.slice`.
  The resolver allow stays where it is. Every rootfs unit sits in its
  instance's per-host slice.
- **Nested classification:** a rootfs row is an ordinary exec-backed
  instance row (`Kind == "instance"`, no `Backing` override, nested); #328's
  `boxWhollyNested` must count it and must not key on `Runtime == ""`.
- **Sizes:** once #329 plan 3 lands, a rootfs build's build tier is `large`
  (equal to `cgroup.TierChildren`, 1 GiB/200%); until then Plan 2 uses
  `TierChildren` (R9 unchanged in effect).

## The shared contract

Every plan uses these names. A plan that finds one cannot work against the
code stops and records the problem at the top of its own file under
"Contract deviations" instead of choosing a different name silently.

### Manifest (`internal/release/release.go`, `Manifest`)

- `Kind` gains the value `"rootfs"`. `validateManifest` (release.go:332)
  accepts it. An old binary's `validateManifest` rejects it, which is what
  keeps an old box from staging a rootfs release (spec C2); Plan 1 pins
  that with a test against the old rule.
- Artifact key `"rootfs-linux-arm64"`, file `"rootfs.squashfs"`. Never
  `"linux-arm64"` on a rootfs manifest.
- New fields, additive to schema 1, `omitempty`, valid only when
  `Kind == "rootfs"`:
  ```go
  Processes map[string]Process `json:"processes,omitempty"`
  Hibernate bool               `json:"hibernate,omitempty"` // opt-in; default always-on (R5)

  type Process struct {
      Command    []string          `json:"command"`
      Env        map[string]string `json:"env,omitempty"`
      WorkingDir string            `json:"working_dir,omitempty"`
      TimeoutSec int               `json:"timeout_sec,omitempty"` // release only
  }
  ```
- Process names: `web` (exactly one), `release` (at most one), `console`
  (at most one), workers matching `^[a-z][a-z0-9-]{0,15}$` (at most 4).
  `release.ProcessWeb`, `ProcessRelease`, `ProcessConsole` are the
  constants; `release.ValidWorkerName(string) bool` the predicate.
- `release` timeout: default 600 s, maximum the `carlos run` maximum.
  Health bound for rootfs `web`: 120 s.
- Rootfs upload cap: 2 GiB for the rootfs part (`apiShipMaxBytesRootfs`).
- Processes reach the manifest through `carlos ship --processes <file.json>`
  (the processes object itself) and `--hibernate`; there is no `carlos.json`.
  The image's OCI `Env` and `WorkingDir` are merged into every process at
  ship (Plan 1 deviation 2); `ENTRYPOINT`, `CMD` and `USER` are not carried.
- An app's kind is read by one function, `release.AppKind(ctx, s, acct, app)
  (AppKindInfo, error)` (Plan 1); `release.CheckShipKind` and every console
  door use it.
- A rootfs manifest declares no capability but `egress` (Plan 1 deviation 3,
  widened by Plan 5 Task 2a).

### App kind marker (Plan 1, Astra R1 finding 9)

- `release.AppKindMarkerKey(acct, app string) string` =
  `apps/<acct>/<app>/kind.json`, holding `release.AppKindMarker`. Written
  create-only by an app's first ship on both publication paths
  (`claimRawShip`, `claimRawShipSpooled`) before any artifact write; the
  ship that loses the race is refused (409) and writes nothing. Covered by
  the existing app-scoped `apps` classifier family and removed with the
  app's prefix on purge.
- `release.KindConflictError` and `HibernateConflictError` carry a
  `FirstShip` field. Doors use `Error()`, never a copy of the sentence.
- `release.EstablishedKind(ctx, s, acct, app) (AppKindInfo, error)` (Plan 1,
  Astra R2 finding 2): `AppKind`, falling back to the marker when no release
  is readable. Every console door that decides by an app's kind (instance
  create, placement, the first-rootfs-ship refusal) reads it, so a first
  ship whose marker is written and whose manifest is not is honoured.
  `AppKind` still reads manifests only.
- `release.EstablishFirstKind(ctx, s, acct string, m *Manifest) error`
  (Plan 1): the marker step of publication, exported, so a caller can fix
  the first kind inside its own boundary before `ShipSpooled`.
- **The first-kind boundary** (Plan 4, Astra R2 finding 2): the console's
  per-app lock `(*Server).lockApp(sqid, app)` (`internal/console/applocks.go`),
  taken only while `EstablishedKind` answers no kind. Inside it the ship door
  rechecks, counts the app's binary instance records (RFS-4-C11) and calls
  `EstablishFirstKind`; the instance-create door rechecks the head and
  writes its record. Instance creation exists only through the console, and
  one console serves a deployment bucket (`applocks.go`'s rule), so the
  in-process lock is the boundary both doors share. The direct-bucket
  `carlos ship` never ran the first-rootfs-ship refusal and still does not.

### Fleet run relay (Plan 6, Astra R1 findings 11 and 12)

- `interactive.RunMaxFrame` (262,157 bytes: one kind byte, a 12-byte
  header, one 262,144-byte chunk), set at both ends through
  `DialFrame`/`SendFrame`; interactive sessions keep the 64 KiB `MaxFrame`.
- `interactive.RunHello{Schema, Run, Box, Boot}` is the relay's first
  frame; the console answers `RunPicked`, and the box starts nothing
  before "picked" and a read-back naming its own box and boot.

### Image

- Format: squashfs, written by `carlos ship` in pure Go (no mksquashfs, no
  Docker needed to ship). Plan 1 picks the writer and proves a round trip:
  ownership, modes, symlinks, hardlinks, device-free, readable by the
  kernel's squashfs on the box.
- Input: an OCI layout directory, a `docker save`/`podman save` tarball,
  or a plain directory. OCI is flattened locally (whiteouts honoured).
- Mount points `carlos ship` adds if absent: `/data`, `/run/carlos`,
  `/opt/carlos`, `/tmp`, `/dev`, `/proc`, `/sys`, and the empty regular file
  `/etc/resolv.conf` (with `/etc`), which the unit binds root's resolver
  copy onto (`rootfsimage.MountPoints`, `MountFiles`).
- The writer is Plan 1's `internal/rootfsimage`: `NewTree(spool)`,
  `(*Tree).ApplyLayer`, `Open`, `AddMountPoints`, `WriteSquashfs(t *Tree,
  out *os.File) (Stats, error)`. Plan 2's probe image is built with exactly
  these.
- Architecture: arm64 only; anything else refuses at ship.

- **Ownership and modes are normalised at ship** (controller ruling, Plan 1
  build, 2026-10-24): every entry becomes owner 0:0, and others get read on
  every file, traverse on every directory, and execute on any file that has
  an execute bit; nothing is narrowed. The box runs every image process as
  `User=carlos` (Plan 2 deviation 6), not as the image's `USER`, so an image
  file at 0600 (Rails' `config/master.key`) would otherwise be unreadable.
  The image is read-only and mounted only in its own instance's namespace,
  so widening exposes nothing to anyone else. Plan 2 relies on it; Plan 4's
  guide says it.

- **Path resolution, ship and box alike** (Plan 1 final review): resolve
  raw components in order; `..` is interpreted after the symlinks before it
  (kernel semantics), clamped at the image root; a component past a missing
  one is ENOENT; the walk is bounded. Layer entry names alone are cleaned
  lexically first. The reference is `rootfsimage.resolve` (`tree.go`); Plan
  2's command and working-dir resolution on the box must match it.

### Instance record and route

- `provision.Record` gains `Runtime string \`json:"runtime,omitempty"\``.
  Values: `""` (binary, today) and `"rootfs-v1"`. Any other value refuses
  before materialization or start.
- A rootfs record always carries an explicit `Hibernate` (`*bool`), set at
  mint from the creating release's manifest and never changed by ordinary
  writers (spec §5.0).
- `registry.Route` gains `Runtime string`, column `runtime TEXT NOT NULL
  DEFAULT ''`, with `registry.RuntimeRootfsV1` and `ValidRuntime` (Plan 2
  Task 2). It is fixed when the row is inserted: `Upsert` never changes it,
  and there is no setter. Plan 3 materializes it from the record in the same
  transaction as `hibernate` and adds the predicates `Route.Rootfs`,
  `ActivatorOwned`, `Resident` and `ResidentInstances`.

### Environment the processes get

- `CARLOS_SOCKET`: the socket `web` binds (the path today's binary gets as
  `--socket`).
- `CARLOS_DB`: the database path (today's `--db`).
- An explicit argv (`carlos run`, an interactive session) inherits `web`'s
  `env` and `working_dir` (the image's `PATH` included) and keeps its own
  argv (Astra R1 finding 7).
- Every rootfs process (web, workers, release, console, `carlos run`) gets
  the same environment as `web`; workers no longer read
  `<host>-sidecar.env`. Two refinements (Plan 3 D1, difference 18):
  `web`'s `CARLOS_SOCKET` is its generation's own socket, the others get the
  route's; `release` and `carlos run` get no `CARLOS_CONTROL_SOCKET` or
  `CARLOS_PURGE`.

### Units and roles (`internal/host/units/`, `internal/instancectl/names.go`)

- Templates: `carlos-instance-rootfs@.service`,
  `carlos-instance-rootfs-gen@.service`,
  `carlos-instance-rootfs-worker@.service`,
  `carlos-instance-rootfs-cmd@.service`,
  `carlos-instance-rootfs-probe.service`.
- They share one restated namespace block, byte for byte, the way the
  binary templates do today (`TestInstanceTemplatesShareOneNamespace`).
  The block includes `TemporaryFileSystem=/dev/pts:ro` from Plan 2 on; Plan
  6 adds the line to the binary block and adds the tty templates
  (`carlos-instance-tty@.service`, `carlos-instance-rootfs-tty@.service`,
  role `instancectl.RoleTTY`).
- Every rootfs unit runs as `User=carlos`, the box's unprivileged service
  uid: not root, not the image's `USER`. `carlos ship --check` stands in
  with uid 65534.
- A rootfs row's memory tier is `cgroup.TierChildren`, 1 GiB (R9).
- The rootfs `/cmd` (and Plan 6's `/tty`) request names the image and the
  process: `runtime=rootfs&image=&version=&digest=` plus `process=<name>` or
  a JSON `{"argv": [...]}` body; the client verbs take an
  `instancectl.StagedImage{Path, Version, Digest, Process, Argv}`. The
  tenant launch file of a rootfs launch never carries an argv.
- New role: `instancectl.RoleWorker` (`"worker"`). The worker unit's
  instance string encodes (instance ID, worker name); Plan 2 fixes the
  encoding and its parser, `instancectl.WorkerInstance(iid, name string)
  string` and `ParseWorkerInstance(s string) (iid, name string, ok bool)`.
- The rootfs templates are chosen by `Route.Runtime`, never by what is
  staged.

### Box facts

- `rootfs_ready` (bool) and `rootfs_blocked` (a check word) sit directly on
  the box status snapshot's private `BoxMetrics`, beside `Layout`.
  `rootfs_ready` is true only when every box-local rule holds:
  `host.RootfsBoxReady(f RootfsBoxFacts) error` is nil, that is, host
  lifecycle claim control is not armed, the box is nested-ready, the rootfs
  probe passed on this boot, and overlap swaps are configured
  (`CARLOS_SWAP=overlap` with generations on).
- `rootfs_ready`, and the binary nested `/ready`, also depend on two new
  shared probe checks (Plan 2 Task 7a and R11): `box-addr` (every box-own
  interface address answers EPERM from inside, after
  `denyLocalAddrs` has installed the slice deny) and `mdwe` (a W+X mmap
  answers EPERM). **Roll note:** this changes existing nested binary boxes
  too; if the deny cannot be installed or an address stays reachable, the
  box stops reporting ready and nested starts refuse (fail closed). Check
  dev boxes with global IPv6 first.
- Placement predicate, box side:
  `host.RootfsPlacementAllowed(f RootfsBoxFacts, rt registry.Route) error`
  (Plan 2): nil for a non-rootfs row; else `RootfsBoxReady(f)`, then the
  ownership half `host.OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route)
  error`: `CARLOS_DEPLOYMENT_SINGLE_TENANT=1`, or the box is a fleet box
  (`CARLOS_REGION=fleet/<name>`, `CARLOS_FLEET`) whose fleet owner record
  names the row's account. Pools never qualify in v1.
- The fleet owner record: `release.FleetOwnerKey(acct, fleet) =
  "accounts/<acct>/fleets/<fleet>.json"`, body `release.FleetOwner{Fleet,
  Account, CreatedAt}`. Plan 2 reads it (`fleetOwnerCheck`); the console
  writes it (Plan 4 Task 5a). A fleet box can read it only under its own
  owner's prefix and can never write it.
- The console mirrors the predicate: `rootfs_ready` on a fresh box of the
  placement is the box-local half; the fleet row's `Account` (the source the
  owner record is written from) is the ownership half.
- `CARLOS_DEPLOYMENT_SINGLE_TENANT` joins the host.env allowlist
  (`internal/hostenv`) and the console's env; operator-only.

### Egress (Plan 5)

- Every rootfs launch waits for the bounded egress readiness pass
  (`ExecBackend.EgressReady`, Plan 5 Task 7, Astra R2 finding 4): web and
  generations (`startRootfs`), workers (`StartRootfsWorker`), `release`
  (`StartRelease`) and `carlos run` (the rootfs `StartCmd`), each before its
  exec gate and root call. It never fails a start.
- Capability `egress`, a list of destinations (`10.0.0.0/16`,
  `db.example.com`). The build declares it; the app's grant names it (R8:
  the account that owns the fleet grants for its own apps on its own fleet
  boxes; on a single-tenant deployment the platform operator grants); the
  box renders the intersection. Valid only where `host.OwnBoxAllowed` holds
  (the customer's own boxes), for binary and rootfs nested rows alike (spec
  §5.9).

## Paul's rulings after the spec (2026-10-24; do not reopen)

- **R7. `carlos run` on fleet boxes is carried over Plan 6's box-dials-the-console door.** The box dials the console per run on a signed grant, and the console makes the record and `runs/` writes the store door refuses a fleet box (Plan 6 Task 16, which also removes the fleet arm of `runClassRefusal`). Until it lands, Plan 3 keeps `carlos run` refused on fleet boxes, with today's sentence. Plan 4's sample and dev-fleet checklist never depend on `carlos run` on a fleet box for spec §6 step 1.
- **R11. JIT opt-in in v1** (Paul, 2026-10-24; spec rev 5 §5.11, C10).
  Manifest field `JIT bool \`json:"jit,omitempty"\`` on rootfs releases
  only (Plan 1: type, validation, ship door, `--check` warning for
  Node/Bun/Deno images without it). The control service reads it from the
  root-staged manifest and renders the start without
  `MemoryDenyWriteExecute` (a per-start drop-in, the same mechanism as the
  gen and worker drop-ins), then checks the effective property after start
  and stops on mismatch (Plan 2). A start daemon-reloads when its drop-in
  changed or when any jit drop-in was removed since the last successful
  reload (`Server.jitReloadOwed`, Plan 2 Task 5, Astra R2 finding 1), so a
  reused unit name never starts on cached jit settings; Plan 6's tty start
  inherits it. Plan 4's docs add a Node note. No record or route field: it
  is per release.
- **R8. Who grants egress.** The account that owns a fleet grants egress for its own apps on its own fleet boxes, and within that account **owners only** (Paul, 2026-10-24; members cannot grant or widen a grant); on a single-tenant deployment the platform operator grants (Plan 5 F3, Task 8). The box's `OwnBoxAllowed` is unchanged and still decides where a grant may open anything.
- **R9. Rootfs instances default to the 1 GB tier** (`cgroup.TierChildren`), not 512 MB. Plan 2 owns the tier selection (`rootfsTier`, `GenTier`); Plan 1's `--check` limits memory to it; Plan 4's docs say 1 GB.
- **R10. The dev e2e box.** A new `t4g.small` (arm64) in the dev account (AWS profile `kass`, eu-west-1), as a fleet box, plus its fleet token and a `carlos store` bucket and IAM user, deleted after the checks. Approved by Paul 2026-10-24 for Plan 2 Task 10 and Plan 4 Task 11, which cite it. Any change in account, region, resource type, cost or duration needs a fresh approval; Plans 5 and 6's dev checks are not covered by it.

## Repo rules every plan carries

- Read AGENTS.md. Delegation tiers, the census gates and the claim
  machinery are in force: new console tables go in `claimSQLTables`; new
  workers and routes need `claim-routes.txt`, a claim fixture and a probe;
  new bucket keys need a hostops classifier family; operator-only doors
  join the svcroutes empty-role list; changes under console/plans/root
  re-pin the plan14 overlay; never name a function `RecordKey`.
- CI builds darwin and windows: linux-only syscalls need `//go:build linux`
  and a `!linux` stub.
- Tests run locally only for touched packages, with `-run`; CI runs the
  full suite. New `internal/host` tests call `t.Parallel()` unless they set
  env, cwd, umask, log output or package vars.
- Production-wired witnesses: tests for refusals and launch go through
  real wiring, not fixtures.
- A box that has armed host lifecycle claim control refuses legacy launches
  (`claimAwareLegacy`, `internal/instancectl/server.go:1066-1074`; agent side `ErrClaimIsolationUnavailable`, `internal/activator/containment.go:328-331`); each launch path states what it
  does on such a box, as `carlos run` did.

## Where the code differs from the spec

Collected from the plans as they are written. Each is decided once, here.
Items 2 to 14 are the consistency pass of 2026-10-24 (one per known
conflict); items 15 on are the plans' other deviations, recorded so a
plan's reader finds them here.

1. **#122 is fixed.** The spec's rev 1 to 3 said old versions are never
   reaped; `sweepStagedVersions` (`internal/host/versionsweep.go:52`) runs
   as step 0 of the root adopt pass. Plan 2 extends its keep set to rootfs
   images.
2. **The route column is Plan 2's** (conflict 1). Plan 2 Task 2 adds
   `registry.Route.Runtime`, the `runtime` column, `RuntimeRootfsV1` and
   `ValidRuntime`, because its start path, the control service's row check
   and `RootfsPlacementAllowed` read it. The column is fixed at insert
   (`Upsert` keeps `routes.runtime`; no setter, ever). Plan 3 keeps
   `provision.Record.Runtime`, its materialization beside `hibernate`, and
   the predicates `Rootfs`, `ActivatorOwned`, `Resident`,
   `ResidentInstances`, the replication arm and `SetHibernate`'s refusal,
   and consumes the column.
3. **The fleet owner record is delivered by the console** (conflict 2). A
   fleet box cannot read the platform registry's `fleets` table, so Plan 2
   defines `release.FleetOwnerKey(acct, fleet) =
   accounts/<acct>/fleets/<fleet>.json` and its reader, and Plan 4 Task 5a
   writes it at `carlos fleets create`, backfills it once at console start,
   classifies the key in `hostops` and adds its census entries. No door
   removes a fleet today, so the delete half (`deleteFleetOwner`) has no
   caller yet. Plan 4's placement checks are the box predicate's two
   halves: `rootfs_ready` for the box-local half, the fleet row the record
   is written from for the ownership half.
4. **`host.OwnBoxAllowed` and `host.RootfsBoxReady` are exported by Plan 2**
   (conflict 3). `RootfsPlacementAllowed` is nil for a non-rootfs row, else
   `RootfsBoxReady` then `OwnBoxAllowed`. Plan 5 calls `OwnBoxAllowed`
   alone, for binary and rootfs rows, with the facts from Plan 2's
   `(*agentRootfs).facts()`.
5. **`rootfs_ready` requires the overlap scheduler** (conflict 4, Plan 3
   D2). `RootfsBoxFacts.OverlapSwaps` (`CARLOS_SWAP=overlap` with
   generations on) is part of `RootfsBoxReady`, and so of `rootfs_ready`,
   with its own refusal (RFS-2-C11). Plan 3's `ArmRootfs` stays the runtime
   half. Claim control, nested readiness and the probe are in it too, so the
   published flag means "this box would start a rootfs row whose ownership
   holds".
6. **`/dev/pts` is hidden in the rootfs block from the start** (conflict 5,
   Plan 6 D2). Plan 2 carries `TemporaryFileSystem=/dev/pts:ro` in the
   rootfs block and proves it with the probe check `pts-private`
   (`ptsPrivate`). Plan 6 adds the line to the binary block and calls the
   same check from the binary probe; it never edits the rootfs block.
7. **`carlos ship` adds `/etc` and an empty `/etc/resolv.conf`** (conflict
   6, Plan 2 D4), as `rootfsimage.MountFiles`; an image's own regular file
   is kept, anything else at that path becomes the empty file. The other
   half of Plan 2 D4 (a process's `working_dir` and `PATH` from the OCI
   config) is Plan 1's existing `ApplyImageConfig`. Plan 2's
   `DefaultImagePath` is pinned equal to `rootfsimage.DefaultPath`, and a
   slashed relative command resolves against `working_dir` or `/` on both
   sides, never against the unit's working directory.
8. **Plan 2 calls Plan 1's real image API** (conflict 7). The probe image is
   one in-memory tar layer applied to `rootfsimage.NewTree`, then
   `AddMountPoints`, then `WriteSquashfs(t *Tree, out *os.File)`; no second
   writer and no `fs.FS` adapter. The artifact key is Plan 1's constant
   `release.RootfsArtifactKey`; Plan 2's per-platform lookup is the
   unexported `rootfsArtifactKeyFor`.
9. **Processes come from `carlos ship --processes <file.json>`** (conflict
   8), the processes object itself, with `--hibernate` for the opt-in. Plan
   4's guide, sample (`examples/rails-shop/processes.json`) and rows use
   it; there is no `carlos.json`.
10. **One kind reader, `release.AppKind`** (conflict 9). Plan 1 exports
    `AppKind(ctx, s, acct, app) (AppKindInfo, error)`: the newest readable,
    valid release among the 20 newest. `CheckShipKind` is `AppKind` plus
    the comparison and the marker, and Plan 4's create, placement and
    first-ship doors call `EstablishedKind` (`AppKind` plus the same
    marker; Astra R2 finding 2), so ship and console cannot disagree. Plan
    4 writes no `kind.go`.
11. **The process uid** (conflict 10). Rootfs units run as `User=carlos`
    (Plan 2 deviation 6): not root, not the image's `USER`, not in the
    image's `/etc/passwd`. `--check` uses 65534, which has the same three
    properties; the number differs because the carlos uid is box-specific.
    Images must keep their files readable by any user (the guide says so).
12. **Worker and release reporting share one shape** (conflict 11, checked,
    no change needed): `status.HostRollout.Workers []WorkerState{name,
    state, restarts}`, states `running`, `restarting`, `crash-loop`,
    `stopped` (Plan 3 Task 14, Plan 4 D3); a failed `release` is the rollout
    reason `release` or `release-timeout` (Plan 3 Tasks 10, 11).
13. **`carlos run` on fleet boxes** (conflict 12, superseded by ruling R7):
    refused until Plan 6 Task 16, then carried over the box-dials-the-console
    door. Plan 3 Task 12 says so in copy (RFS-3-C28, live until Plan 6 Task
    16 strikes it in favour of RFS-6-C62); Plan 4's guide and checklist do not rely on
    it. Interactive sessions are admitted on fleet boxes from Plan 6 Task 10
    on: Plan 6 splits `runClassRefusal` into `instanceClassRefusal`
    (sessions) and the fleet arm (runs, until Task 16).
14. **The rootfs field on `POST /cmd`** (conflict 13): Plan 2's
    `runtime=rootfs&image=&version=&digest=` with `process=` or an argv
    body, read into `request.image` (`StagedImage`), client `CmdRootfs`.
    Plan 6's `POST /tty` takes the same fields (`Client.TTYRootfs`).
15. **Other names aligned in the pass.** Plan 3 uses Plan 2's worker names
    (`WorkerUnitName`, `WorkerLogSocket`, `RootfsControl.StartRootfsWorker`,
    `StopRootfs`), its `startRootfs`, `rootfsVars`, `rootfsHealthTimeout`
    (from Plan 1's `release.RootfsHealthTimeout`) and `CmdRootfs`, never
    `CmdExe`, for an image; Plan 3 adds `ExecBackend.Processes` (read from
    the root-written staged manifest), `stagedImageOf` and
    `healthBoundFor`, and its service-level file is `rootfs_service.go`
    (Plan 2 owns `internal/activator/rootfs.go`). Plan 2's test fixture is
    `stagedRootfsManifest`, apart from Plan 1's `rootfsManifest`. Plan 4
    reads `BoxMetrics.RootfsReady`, not a `LayoutReport` field. Plan 6's
    rootfs tty template uses `rootfs/tty/` under the exe root, as Plan 2's
    layout gives every role. Plan 3 Task 1 confirms its rows came through
    the series review instead of running a review of its own.
16. **Pools refuse on every deployment.** Plan 3 D6 refuses `Pool` on a
    rootfs record, so Plan 4 refuses a pooled rootfs instance on a
    single-tenant deployment too (RFS-4-C02, rewritten to fit both).
17. **The single-tenant value is parsed identically** (Plan 4 D6): exactly
    `""`, `"0"`, `"1"` on the console (anything else stops it at boot), and
    `"1"` only as on at the box.
18. **The environment differs per process where it must** (Plan 3 D1):
    `web` gets its generation's own socket as `CARLOS_SOCKET`; workers,
    `release` and `carlos run` get the route's canonical socket; `release`
    and `carlos run` get no `CARLOS_CONTROL_SOCKET` or `CARLOS_PURGE`.
19. **Rootfs records are never seeded, replicas or pooled in v1** (Plan 3
    D5, D6), and moves refuse them (spec §5.5, Plan 3 Task 13).
20. **Console to box is not the outbound tunnel** (Plan 6's spec
    difference): every box dials the console's box door per session, and
    per fleet run (R7), on a grant signed with the release key.
21. **Plan 1's additions:** worker names refuse `web`, `release`, `console`
    and `seed`; the shared constants `MaxRootfsBytes`, `RootfsHealthTimeout`,
    `DefaultReleaseTimeoutSec`, `MaxReleaseTimeoutSec` live in
    `internal/release/rootfs.go`; hardlinks share data, not inodes; a rootfs
    release may declare only the `egress` capability (Plan 5 Task 2a).
22. **A row's runtime decides what the adopt pass stages** (Plan 2 Task 3,
    Astra R2 finding 6). `stageCheck.runtime` carries the row's runtime into
    `stageFrom`, which refuses a manifest of the other kind before any
    download (`errRuntimeMismatch`), and `adoptHost` re-checks the manifest
    it holds, so a binary row never stages or points at a rootfs image and
    a rootfs row never at a binary. Old adopters are pinned by frozen copies
    of 64a002c8's kind rule and artifact pick (Plan 1 Task 2).

## Open, for Paul

- **The `carlos status --layout` flat-neighbour warning on fleet boxes**
  (spec §5.7 last bullet) has no owning task. The warning is box-side and
  exists for every box today, so nothing should need to change; Plan 4's
  self-review now says so. Confirm, or name a plan to check it.
- ~~Egress grant authority~~ answered: owners only (R8). Plan 5's grant
  door, CLI, copy and tests change in the review-fix round.
