# gVisor sandbox for anonymous demos: design (2026-11-08, rev 5.5)

Discussion: amadan carlos/platform #527. Spike: `~/.cache/gvisor-spike/REPORT.md`
and `astra-integration.md` (2026-11-07, runsc release-20261102.0, systrap, t4g).
Branch `gvisor-demos`. This note decides the shape; the plan carries the code.

Review history: round 1 (Astra, f4ba2170, NOT READY: 5 P1, 5 P2) answered in rev 2;
round 2 (Astra, 1fab79f8, NOT READY: 3 P1, 4 P2) triggered stopping rule 2 on four
repeated families. Paul ruled 2026-11-08, "A-D as recommended" (via platform-f6):
A exec-sandbox floor and no fence, B one root stop-uncertain verb, C no generation
overlap for gVisor demos, D no new exit record kind. Rev 3 applies them; see §15.
Round 3 (Astra, 77e2943c, NOT READY: 2 P1, 2 P2) is answered in rev 4; see §17.
Round 4 (Paul's go, narrow; Astra, e577d5dc, NOT READY: 1 P1) was answered by a cut
Paul accepted 2026-11-08, "Cut as recommended" (via platform-f6); rev 5 applies it
with no further design round (§18).

## 1. What a user gets, and when

Code a stranger hands the /start demo runs under gVisor: its syscalls are served by
runsc's user-space kernel, not the host kernel. The demo build (the offline
`go build` of a stranger's source) runs there too. Visible change: `carlos status
--layout` names the sandbox per box and per instance, and a demo on the dev demo box
wakes about 100 ms slower.

Switch-on: the dev demo box in this branch's dev witness (§11). Flagship demos switch
on in a later window owned by the flagship /start go-live (coordinators 55f1f6a4,
582c99b6, 448bfd5a), not here.

## 2. Paul's rulings (2026-11-08, fixed)

1. Demos first. Shared pools only after outbound networking is re-proved under gVisor.
   Not built here.
2. Absorb the 25 to 30 MB per instance: the demo instance gets more memory so the app
   keeps its effective 256 MB. No charge.
3. Operator switch `CARLOS_EXEC_SANDBOX=auto|systemd|gvisor` in root-owned host.env,
   undocumented until shared pools use it. `auto` = gVisor on demo boxes only.
4. Our own pinned, checksummed runsc through the platform's release channel. A box
   upgrade never changes it silently.
5. In gVisor mode, refuse tty sessions, rootfs apps and the shelved host-claims mode.
   Never fall back to native when the effective mode is gVisor.

## 3. Non-goals

Networked instances under gVisor (shared pools, ordinary apps), claim-mode units
(`claimunit_*`), tty/cmd/seed/sidecar roles, rootfs templates, runsc checkpoint or
restore, KVM platform, a gVisor apt repo, public docs for the switch.

## 4. The switch (one parser, one resolution)

New package `internal/execsandbox`:

- `Parse(getenv) (Configured, error)`: unset or `auto`, `systemd`, `gvisor`. Anything
  else is `EXEC-SANDBOX-CONFIG` and blocks every instance start on the box (root
  refuses Ready; the agent logs it once and refuses wakes with that reason).
- `Resolve(configured, demoBox bool) Effective`: `systemd` → systemd; `gvisor` →
  gvisor; `auto` → see §4.1.
- Root (`carlos-instance-control`) and the agent each resolve once at process start
  from host.env. The value is fixed for the process lifetime; changing it is a
  host.env edit plus the restart that edit already needs.
- Root is the authority. `Ready`/`ReadyDemo` and every start response carry root's
  effective mode (additive field). The agent refuses to start if its own resolution
  differs, with `EXEC-SANDBOX-MISMATCH`; it never picks a unit family on its own.

`gvisor` on a box that is not a demo box: every instance start is refused with
`EXEC-SANDBOX-UNSUPPORTED` (networked instances are not built). Not a fallback: the
operator asked for gVisor, so nothing runs natively.

### 4.1 `auto` in this build (sequencing for the flagship rule; agreed by platform-f6, 2026-11-08)

Superseded by the gVisor flagship plan's slice 2
(`docs/superpowers/plans/2026-11-16-gvisor-flagship-demos.md`): `auto` never
resolves to gVisor, and a demo box whose mode is unset or `auto` refuses demo
admission and builds (`EXEC-SANDBOX-UNSET`). The flip below is not built.

Ruling 3 says `auto` means gVisor on demo boxes. Shipped as-is, the next flagship box
roll would switch flagship demos to gVisor, which the go-live owners forbid. So this
build lands `auto` resolving to systemd everywhere, and the dev demo box gets an
explicit `CARLOS_EXEC_SANDBOX=gvisor` in its host.env for the witness. A one-line
follow-up (`auto` → gVisor when `demoBox`) lands when the flagship go-live owners give
the flagship gVisor window; its flagship roll is that window. The resolution function
and tests carry both behaviours behind one constant so the follow-up is that line and
its test.

## 5. runsc supply (ruling 4)

The authority is a pin compiled into the binary that will use runsc. That binary
was itself delivered by the signed system pointer, so a runsc file whose sha256
matches the pin is authentic wherever it was fetched from.

- **Pin in the tree:** `internal/execsandbox/runsc.lock.json`, embedded: gVisor
  release name, upstream tarball sha512 per arch, and the sha256 of the extracted
  `runsc` binary for `linux-arm64` and `linux-amd64`. Changing runsc is a reviewed
  commit to this file. It is in root's census scope.
- **Content-addressed object:** `bootstrap/router/runsc-<sha256>/runsc-<plat>` (rev 5.1, plan review P2-1: this shape is inside the store door's existing grant for fleet boxes, `systemReadKey` in `internal/edge/storedoor.go`, so no door change; nothing sweeps or parses `bootstrap/router/` version directories). The key
  names the hash, so no release, pointer or version string is involved, an old
  release never needs the asset, and two releases with the same pin share one
  object. `SystemPointer` does not change.
- **Who uploads it:** the release cut fetches the upstream tarball, checks sha512
  against the lock, extracts `runsc`, checks sha256 against the lock, and attaches
  `runsc-linux-<arch>` to the GitHub release (in the signed SHA256SUMS). The
  console's `runSystemUpdate` mirrors it to the content-addressed key when the
  release has the asset; the asset is optional, so historical tags and `--file`
  uploads mirror exactly as today. A console older than this build mirrors nothing;
  the release agent then copies the object once by hand (dev only here). Trust does
  not depend on the uploader: boxes check the hash.
- **Who installs it:** a new root oneshot, `carlos-runsc.service`
  (`ExecStart=/opt/carlos/carlos system runsc-ensure`, no RemainAfterExit),
  pulled in by `carlos-instance-control.service` with `Wants=` and `After=`. It
  runs the binary that is now installed, so the pin it checks is always the target
  pin, after adoption, on every control start: fresh bootstrap, roll, rollback,
  same-version retry, or a host.env change followed by a control restart. It reads
  host.env itself and resolves the mode with §4's code; in systemd mode it exits 0
  and touches nothing. In gvisor mode: if `/opt/carlos/runsc/<sha256>/runsc` exists,
  is root-owned 0755, a single-link regular file, and hashes to the pin, done.
  Otherwise it fetches the content-addressed object with the box's own bucket
  credentials and the fetch code system-update already uses, checks the hash,
  writes temp, fsyncs, renames, fsyncs the directory. The unit has
  `ReadWritePaths=/opt/carlos/runsc` and nothing else writable.
- **Use:** root controller checks the file against its compiled pin at Ready
  (cached by dev/inode/size/mtime). Missing or mismatched: Ready fails with
  `EXEC-SANDBOX-RUNSC` and every start is refused; Ready retries by starting
  `carlos-runsc.service` on a backoff. Directories for other pins are removed by
  runsc-ensure once no unit's ExecStart names them.

### 5.1 The runtime is a set of files (rev 5.2, build ruling 2026-11-08)

The pinned `runsc` of release-20261102.0 does not run alone: it executes helpers from
`gvisor-bin/` beside its own path (Task 2 root runner `20261108T213441-eaf4ac`:
`sidecar "gvisor_sentry" not usable: stat <dir>/gvisor-bin/gvisor_sentry`). So the
pin is a **runtime set**, still pinned, checksummed and shipped through our channel
(ruling 4 unchanged):

- Members: `runsc`, `gvisor-bin/gvisor_sentry`, `gvisor-bin/runsc-fd-parking`,
  `gvisor-bin/gvisor-proc-umounter`, `gvisor-bin/gvisor-sentry-prewarmer`. Excluded:
  `containerd-shim-runsc-v1`, `gvisor-bin/checkpointgofer` (checkpoint/restore is a
  non-goal), `gvisor-bin/runsc-metric-server`. If a run needs an excluded member, the
  root runner shows it and the build stops for a ruling; nothing is added silently.
- The lock lists each member's relative path and sha256 per platform. The **set ID**
  is the sha256 of the canonical manifest: one line per member, sorted by path,
  `<sha256><two spaces><relpath>\n`.
- Installed layout: `/opt/carlos/runsc/<setid>/runsc` and
  `/opt/carlos/runsc/<setid>/gvisor-bin/<member>`, every directory root-owned 0755,
  every file root-owned 0755 single-link regular. Units name
  `/opt/carlos/runsc/<setid>/runsc`.
- Objects: `bootstrap/router/runsc-<setid>/<asset>`, one object per member, with
  asset names flattened (no `/`, store-door shape): `runsc-<plat>`,
  `gvisor-sentry-<plat>`, `runsc-fd-parking-<plat>`, `gvisor-proc-umounter-<plat>`,
  `gvisor-sentry-prewarmer-<plat>`. The same names are the release assets.
- runsc-ensure installs the whole set or nothing (write every member to temp under
  a temp set directory, fsync, then rename the directory into place); Ready verifies
  every member. Everything else in §5 is unchanged.

## 6. Units and the bundle

### 6.1 Templates (embedded in `internal/host/units`)

- `carlos-instance-gvisor@.service`, the original (generation 0) run unit only. With
  overlap cut (ruling C) a gVisor demo needs no generation units: the gen role is
  refused in gVisor mode (round 3 P1-2), as every other role but run already is on
  demo boxes.
- `carlos-demo-build-gvisor@.service` (§9).
- `carlos-instance-gvisor-probe.service` (§8).

Shape, from the spike: `User=root`, `Type=exec`, same per-host slice, restart and
stop-dependency policy as the native template, and

    ExecStartPre=<runsc> --root=/run/carlos-runsc delete -force <id>
    ExecStart=<runsc> --root=/run/carlos-runsc --ignore-cgroups --network=none \
              --host-uds=create run --bundle /run/carlos-control/oci/<id> <id>
    ExecStopPost=/opt/carlos/carlos instance-exit --sandbox=gvisor run %I
    ExecStopPost=<runsc> --root=/run/carlos-runsc delete -force <id>

One constructor, `execsandbox.BundleDir(id)` = `/run/carlos-control/oci/<id>`, is
used by the writer, the unit drop-in, the verifier and cleanup (round 2 P1-2).
`<id>` is derived by root from the validated unit instance name (host, role,
generation) and never reused while an older invocation of it may survive. With
`--ignore-cgroups`, runsc, Sentry, gofer and helpers all sit in the unit's cgroup, so
systemd's limits and the cgroup-empty termination proof cover the whole sandbox.
Host-side hardening is the measured compatible set (plan task: establish it on the
root runner, then pin it in the verifier); it is not copied from the native template.

### 6.2 Limits (ruling 2)

`execsandbox.GVisorOverhead = 32 MiB` (spike: +25 to 30 MB). The logical tier stays
`small` everywhere it is named (route, policy, shares, billing); one function,
`execsandbox.Physical(tier cgroup.Limit) cgroup.Limit`, derives the limits written
to and read back from systemd and the kernel (round 1 P2-7). Every writer and
verifier and reader calls it: the start path's tier lines, the parent slice write,
`assertDemoUnit`, `demoSizeShown`, `demoCgroup`, and the size report
(`internal/host/sizestatus.go` `readSizeInForce`, round 3 P2-4), which reads the
unit name from the activator's retained handle and matches `memory.max` against
`Physical(t)` for each logical tier `t` of that family, returning the logical name.

No generation overlap in gVisor mode (Paul's ruling C, round 2 P2-5). A gVisor demo
update stops the running unit through `/stop` (with its fence), proves it gone, then
starts the new one: the agent takes its existing stop-then-start swap path whatever
`CARLOS_SWAP` says, root refuses the gen role, and root refuses
(`EXEC-SANDBOX-OVERLAP`) any start for a host that still has an active unit or a
non-empty cgroup in either family. So a parent slice only ever holds one child,
parent and child expectations are the same single physical tier, and there is no
overlap budget or restoration to derive. Cost: about 200 ms of 503 per demo update. Shares are
taken from the logical tier, never from `SharesOf(physical)`. For a gVisor demo unit
and its per-host slice: MemoryMax = small + 32 MiB, MemoryHigh = HighOf(that),
MemorySwapMax = MemoryMax, TasksMax = small + 64 (spike: +30 tasks). CPU and IO stay
the small tier's. `GOMEMLIMIT` = 90% of the small tier's 256 MiB is set in the guest
environment (§6.4), because the app cannot see `memory.max` inside the sandbox.
`assertDemoUnit`, `demoSizeShown` and `demoCgroup` compare against these values in
gVisor mode and the native values otherwise.

### 6.3 Bundle writer: root derives everything

`internal/instancectl/ocibundle.go`: one typed constructor, `gvisorBundle(host, role,
gen)`, run by root before `systemctl start`.

Where things live (round 1 P1-2):

- `config.json` goes in `/run/carlos-control/oci/<id>/` (0700 root), inside the
  controller's existing writable `/run/carlos-control`. Nothing in the bundle
  directory is executed, so `/run`'s noexec does not matter for it.
- The rootfs is `root.path` = `/var/lib/carlos/oci-rootfs`, one empty directory,
  root-owned 0755, created by bootstrap and by system apply, never written by the
  controller. It is on the root filesystem, not noexec (spike gotcha 1).
- runsc state is `--root=/run/carlos-runsc`, written only by runsc inside the
  workload unit (its `RuntimeDirectory=carlos-runsc`, preserved). The controller
  never reads or deletes runsc state; leftovers go through the unit's own
  `ExecStartPre=runsc delete -force` and through stopping the unit.

**Rev 5.3 (build ruling R-T2b, root runner `20261108T215912-02c7df`):** the shared
empty rootfs above does not work. runsc's gofer creates every missing bind-mount
target inside the host rootfs directory (`mkdir /proc/fs/root/opt: read-only file
system` under `ProtectSystem=strict`; without it, the shared rootfs is modified).
So each unit gets its own **rootfs skeleton**: `root.path` =
`/var/lib/carlos/oci-rootfs/<id>`, built by root before start from the validated
(host, role, gen) only, containing exactly the mount targets of the bundle's mount
list (directories for directory mounts, empty 0444 regular files for file mounts,
`proc`, `dev`, `tmp`), every entry root-owned, directories 0755, nothing else. The
gofer then creates nothing. The controller's unit gains
`ReadWritePaths=/var/lib/carlos/oci-rootfs` (that directory only; bootstrap creates
it 0700 root). The skeleton is removed with the bundle, after the stop's proof,
inside the same `/stop` fence. The root runner checks the skeleton is byte-for-byte
unchanged after a run. The rootfs overlay mode is fixed by the same measurement:
`--overlay2=none` if it passes with the full hardening set, otherwise
`--overlay2=root:memory` (charged to the unit's cgroup); never the default `self`
file store, which writes into the rootfs directory. The chosen flag joins the
asserted runsc argv.

Inputs are the validated host shape, role and generation. No byte a tenant or app
can write is read by root to build it: not the launch JSON, not the app's files.

Executable (round 1 P1-1): the bundle reuses root's existing executable
preparation unchanged: `ensureHostExeAt` / `ensureGenExeAt` with
`validateStagedExe`, which lays out `<ExeRoot>/<key>/app` (a link to the live
build or a validated staged build) and `<ExeRoot>/<key>/live/<host>` -> `../app`.
The native unit binds those two with `BindReadOnlyPaths=` and systemd follows the
`app` link at bind time. The bundle does the same work at write time: root resolves
`app` with the same rules (no new kind of source: the live link or a validated
staged build, both already followed by root today), requires a regular file, and
writes that resolved path as the source of the `/opt/carlos/app` bind; it binds
`<ExeRoot>/<key>/live` at `/opt/carlos/live`. Inside the guest
`/opt/carlos/live/<host>` therefore names the same build the native unit would run,
including a generation's staged build. A later deploy repoints the live link for
the next start, as today.

- Process: the trampoline at `/opt/carlos/carlos` (the platform binary, bound
  read-only), argv `instance-exec run <instance>` exactly as the native ExecStart,
  plus `--sandbox=gvisor`. Numeric uid/gid of `carlos` (read by root from the host's
  root-owned passwd at bundle write), no capabilities, `noNewPrivileges`, cwd the
  instance data dir, rlimits as the native unit's.
- Mounts, complete list (round 1 P2-9): gVisor's own `/proc` (proc), `/dev` (runsc's
  minimal device set: null, zero, full, random, urandom, tty, pts, shm as tmpfs),
  `/tmp` tmpfs, `/opt/carlos/carlos` ro, `/opt/carlos/app` ro, `/opt/carlos/live` ro,
  the instance's nested data dir and run dir rw at the same paths as native. No
  `/sys`, no other host path.
- Network: none (`--network=none`, loopback only).
- The writer writes then reads back and compares bytes; `assertGVisorUnit` (§7)
  rebuilds the expected bytes and compares again before start.

### 6.4 The trampoline inside the sandbox

The tenant-writable launch JSON is consumed where it is today: inside the sandbox, by
the trampoline running as carlos. Root never parses it. With `--sandbox=gvisor` the
trampoline keeps validation, the launch binding, the pinned executable and exit
records, and:

- skips host-kernel Landlock abstract-socket scoping: the abstract namespace is per
  sandbox (spike), and the probe (§8) proves a host abstract socket is invisible;
- sets `GOMEMLIMIT` in the app's environment to the root-supplied value, overriding
  the launch's;
- is PID 1 of the guest, so it keeps reaping and signal forwarding.

It needs `openat2` with `RESOLVE_*` restrictions (`internal/instancefs`),
`PR_SET_CHILD_SUBREAPER`, fork, setsid and signal delivery. The root-runner witness
runs the real trampoline with a real launch JSON under runsc. If gVisor lacks a call
the trampoline needs, the start is refused; path validation is never weakened to
fit.

### 6.5 Stop, exit and stale state

**Rev 5.4 (build rulings, root runner `20261108T221438-3cee35`):** `runsc run` does not
forward SIGTERM to the guest (exit record `code=killed status=TERM`, no guest receipt).
Graceful stop is explicit (rev 5.5, root runner `20261108T222447-ac9140`: a separate
`runsc wait` races the attached run's own state cleanup): `ExecStop=-<runsc>
--root=/run/carlos-runsc kill <id> TERM`, no wait command, and `KillSignal=SIGCONT`, so
the signal systemd sends the main process after ExecStop is a no-op and systemd waits
for `runsc run` to exit when the guest does. `KillMode=mixed` and `TimeoutStopSec`
still SIGKILL the whole cgroup if the guest does not exit. The asserted runsc run
argv gains `--overlay2=none` (measured: both `none` and `root:memory` pass every
check; `none` has no writable root layer). The paragraph below is superseded where
it says runsc forwards TERM.


`KillMode=mixed`: SIGTERM to runsc, which forwards it to the guest init (trampoline),
which forwards to the app; SIGKILL to the cgroup after `TimeoutStopSec`. The root
runner proves graceful stop and the kill path. The trampoline writes the exit record
by the same host-side hook as native: `ExecStopPost=` runs
`/opt/carlos/carlos instance-exit run %I` with systemd's invocation and exit
variables. The hook runs as root in this unit, so it opens the record file and
`fchown`s it to carlos with the native mode before writing. The record shape is
unchanged and gains no kind field (Paul's ruling D, round 2 P2-6): it carries the
status as systemd saw it from runsc. Nothing claims whether the app or the runtime
produced it. `unitMainExitOf` and status label exits from a gVisor unit (the
activator knows the family from its handle) "exit status via gVisor". Records stay
advisory; termination proof is unchanged. Termination proof
stays systemd invocation state plus an empty cgroup. `runsc delete -force` runs before
start and after stop (spike gotcha 2); root removes the bundle directory after the
stop's proof, inside the same fence (below), before any reuse of the id.

## 7. Root policy in gVisor mode (ruling 5, no fallback)

One function picks the unit family: `unitFamily(effective, role, route) (family,
error)`. Every start, generation, probe and build path goes through it; there is no
second place that names a template. In gVisor mode it returns an error for:

- tty, cmd, seed, sidecar roles (`EXEC-SANDBOX-ROLE`; already refused on demo boxes);
- a rootfs route (`EXEC-SANDBOX-ROOTFS`);
- any start while host claims are enabled (`hostwrite.Enabled`): Ready fails with
  `EXEC-SANDBOX-CLAIMS`, so the box never serves in that combination;
- a non-demo box (§4).

Unit identity (round 1 P2-6; Paul's ruling B, round 2 P2-4): the start response
carries the unit name root started (additive field); `Client.Start` returns it; the
activator's handle stores it, and every observe and stop on a handle uses the stored
name, never one rebuilt from the route. A start whose response never arrived has no
handle. Its cleanup is the one root stop verb (ruling B), and that verb is today's
`/stop` for the original run unit (round 3 P1-2), not a new one: it keeps the
existing start fence (`legacystart.go`: every `/start` registers an attempt and
re-checks its context just before submitting; `/stop` fences the host, refuses
requests accepted at or before the fence by the accepted-connection watermark,
cancels and joins attempts in flight, then stops). The only change: the stop step
derives both families' unit names from the validated host and stops each that is
loaded, then proves each inactive with an empty cgroup, and removes the bundle
directory, all before the fence is released. Start, stop and bundle removal share
that one per-host fence; there is no other lock. gVisor generation starts do not
exist (refused), so `markGenStarting` is untouched. The agent's uncertain-start
cleanup for the original unit already calls `/stop`; it never names a family. Tests:
a cleanup that overtakes an accepted-but-delayed start (the start is refused and
nothing runs), and a response lost after a successful gVisor start (stop finds and
stops the gVisor unit). Stops and discovery recognise both families whatever
the configured mode, and keep working while Ready is blocked. The plan carries the
full inventory of dispatch points from round 1's table: main/sidecar start, gen
start/drop-in/stop, seed and its retry, cmd/tty, rootfs roles and probe, native
probe, host-claim start, egress restart, build naming and recovery, claim-freeze and
purge discovery, general sweep and gen leftovers. Each unsupported start refuses at
its own dispatch boundary.

`assertDemoUnit` gains a gVisor branch, `assertGVisorUnit`: `systemctl show` readback
of User=root, the exact ExecStart/ExecStartPre/ExecStopPost, runsc path and pin
directory, Slice, limits from §6.2, no pending reload, plus the bundle byte
comparison. The native demo drop-in (`demo.conf`: PrivateNetwork, AF_UNIX, tmpfs over
`/run` and `/var`) is not applied to gVisor units; it would hide the bundle and
runsc state. Its offline guarantee is replaced by `--network=none` in the asserted
ExecStart and the probe.

Exec-sandbox floor (Paul's ruling A; round 1 P1-4, round 2 P1-1). A binary older
than this build ignores `CARLOS_EXEC_SANDBOX` and would run demos, builds and
probes natively. Rather than fence native units, an unaware binary never runs on a
box whose effective mode is gVisor. This is the moves/seeds floor pattern
(`rootmovesfloor_boot.go`, `carlos-system-recover.service`), applied to one fact:

- **Aware (round 3 P2-3):** a binary is sandbox-aware when its file carries the
  marker `CARLOS-EXEC-SANDBOX-PROTOCOL:` followed by a decimal protocol (1 for this
  release) and a newline, from a package-level `[]byte` that `main` references so the
  linker keeps it, also under `-s -w`. The reader opens the file once without
  following a symlink, requires a root-owned single-link regular file below a size
  cap, scans it in bounded chunks for the marker, and accepts exactly one occurrence.
  It is tied to the executable being judged because root reads that exact file at
  its fixed root-owned path (`/opt/carlos/carlos.prev`, the staged target, the guard
  executor) and nothing else can write there. Tests run the reader on a real
  stripped release-style build (`make build`, linux/arm64 and amd64) and on the last
  release binary, which must read as unaware. This release is the first aware build.
- **System apply** (this binary as updater, forward or rollback, console-driven or
  local): when the effective mode is gVisor, it refuses a target binary that is not
  aware before staging anything, and writes result `refused: exec-sandbox floor`.
  The box stays on its current build.
- **Recovery:** this release's `carlos-system-recover.service` adds one test to the
  existing `&&` chain before `exec /opt/carlos/carlos.prev`:
  `/opt/carlos/carlos system exec-sandbox-allows-prev /opt/carlos/carlos.prev`. The
  current binary reads host.env itself; it exits 0 when the effective mode is not
  gVisor or carlos.prev is aware. Any other result, including the gate failing to
  run, skips carlos.prev, so the current binary recovers and its own apply-time check
  refuses to restore an unaware prev, as the moves floor does. The line keeps the
  unit's rule of no percent or dollar signs.
- **Bootstrap** installs only the pointer's current binary, which is aware once this
  release is current; a pointer below this release on a box with gvisor set fails
  the same apply check.
- **Activation baseline (round 3 P1-1).** The floor binds only code that knows about
  it, so root does not enter gVisor mode until all code that could take over the box
  is aware. Ready in gVisor mode requires, checked at every Ready:
  (a) no system-apply journal is open (`/opt/carlos/system/router/journal.json`
  absent): the first roll onto this release is driven by the old updater process,
  whose own in-process rollback has no floor, so gVisor waits until that roll has
  finished; (b) the guard executor (`/opt/carlos/system/guard/carlos`) and every file
  the recovery unit's first branch tests to run it
  (`/var/lib/carlos-claims/authority/exec/census.json` and
  `/opt/carlos/system/guard/moves`, as files or links) are ABSENT (round 4 P1, Paul's
  cut): with them absent the first branch cannot fire, and the second branch
  carries the exec-sandbox check. This only narrows ruling 5's refusal of host-claims
  mode to the exact paths the shell tests; (c) the installed
  `carlos-system-recover.service` is byte-identical to this binary's embedded copy.
  Otherwise Ready fails with `EXEC-SANDBOX-BASELINE` naming which, and nothing
  starts. `carlos.prev` may be unaware: after (a) every path that could restore it
  runs aware code, which refuses it. A journal opened later by this binary is an
  aware transaction, but Ready still refuses while it is open, so no demo starts
  mid-update. Dev order: roll the aware release in systemd mode, then set gvisor and
  restart.
- **Operator rule (round 4 P1 case 2, Paul's cut).** A binary older than this
  release cannot be made to honour a switch it has never heard of: a box that runs a
  pre-gVisor binary with `gvisor` already in host.env (for example re-imaged from an
  old pointer with host.env kept) runs demos natively. So `CARLOS_EXEC_SANDBOX=gvisor`
  is set only on a box whose `carlos status --layout` already shows the exec-sandbox
  line, which only aware binaries print. The internal runbook (`docs/superpowers/
  runbooks/gvisor-demos.md`, written with the build; the switch stays out of public
  docs) states it. A bootstrap-script check that would close this in code is a
  follow-up discussion, not this build.
- **Below the floor:** an operator sets `CARLOS_EXEC_SANDBOX=systemd`, restarts
  (root drains and reports systemd), then rolls back. The floor binds only while the
  effective mode is gVisor.

Agent-side launches (round 2 P1-3). The agent can also start processes itself:
flat and foreign launches (`backend_exec.go` `startChildAt`/`spawnChildFrom`), flat
staged generations (`genbackend.go`), seeds and roles. One check,
`execsandbox.AgentLaunchAllowed(effective, launch)`, runs at the top of
`Backend.Start` and of every direct-spawn entry point before any process exists. In
gVisor mode it allows only a nested demo launch through root and refuses everything
else with `EXEC-SANDBOX-UNSUPPORTED`. A guard test drives each launch kind with a
fake spawner in gVisor mode and asserts zero spawns, and a source scan fails if a
new `exec.Cmd` start or `StartChild` call appears in `internal/activator` without
passing that check.

Mode change: at Ready, root refuses (`EXEC-SANDBOX-DRAIN`) while any unit of the other
family is active or has a non-empty cgroup, and sweeps leftover runsc state and bundle
directories for units that are inactive and empty. An operator flips the switch with
the box drained; a box with demos running reports the block instead of mixing.

## 8. Readiness probe

`carlos-instance-gvisor-probe.service` uses the real bundle writer with a probe role
and the trampoline's probe mode. Inside the guest it checks: uid/gid carlos; CapEff 0;
NoNewPrivs; the kernel is gVisor's (`uname` release and `/proc/version` as runsc
reports them); `io_uring_setup` gives ENOSYS; no interface but loopback and a TCP
connect to a public address fails; a host abstract socket created by root before the
probe is not reachable; a file outside the mounts is absent; it can create its socket
on the host run dir and root connects to it. Root also checks the probe unit's cgroup
contained runsc and its children and is empty after. `ReadyDemo` requires a pass on
the current runsc pin; a failed probe blocks starts with its reason.

## 9. The demo build

`carlos-demo-build-gvisor@.service`: root runs runsc with a build bundle from the same
writer family (`gvisorBuildBundle`): toolchain and module cache ro, source ro, work,
output, cache and tmp rw, cwd `/work/src`, the exact offline argv and environment of
today's `carlos-demo-build@` (GOTOOLCHAIN=local, GOPROXY=off ...), plus
`GOMEMLIMIT` = 90% of the build's memory. The compiler runs as a fixed unprivileged
uid inside the guest (DynamicUser has no meaning there). Ownership, exactly (round 2
P2-7): root creates `work/out`, `work/tmp` and `work/home` owned by that uid, 0700;
the source tree, the toolchain, `cache-upper`, `cache-work` and every lower-layer
file stay root-owned as today. The mounted cache view (`work/cache`, the overlay)
gets the same directory-permission change `unit.go:168` already makes, with group
or owner set to the build uid on directories only, after the overlay is mounted, so
no file is copied up. The guest sees `/work/out`, `/work/tmp`, `/work/home`,
`/work/cache` (rw) and `/work/src` (ro), never the backing directories. `Type=exec` with `RuntimeMaxSec=180`, the same `BuildWindow` the console signs, the
worker enforces and control bounds (round 1 P1-5): no deadline changes anywhere.
The build cache's lower layer is the toolchain bundle's prebuilt cache
(`unit.go:158`), so a demo build is a warm build: 2.8 to 3.2 s native, 6.9 to 7.8 s
under gVisor in the spike. The root-runner witness builds the demo starter under
gVisor with the real toolchain bundle and must finish under 60 s; if it does not,
gVisor builds are refused and this section comes back, rather than the window
moving. Limits come from `execsandbox.Physical`: MemoryMax 1 GiB + 32 MiB, TasksMax
128 + 64, and `carlos-demo-builds.slice` grows by the overhead per allowed concurrent
build. CPU as today, `KillMode=control-group`. `internal/demobuild` `prepareUnit`, `runUnit`,
`assertUnit`, `cleanUnit` and recovery branch on the family; output validation,
diagnostics and the aggregate build slice are unchanged. The build probe runs the
gVisor build unit when the box is in gVisor mode.

## 10. Demo claims keep working

A claim freezes the demo (`freezeDemoLocal`: root stops and proves), then the agent
reads the DB and streams it to root for the snapshot. In gVisor mode the stop-and-prove covers
the gVisor unit family, waits for the cgroup to empty and for `runsc delete` to
finish, and only then does the agent's `wireDemoClaimSnapshot` open the host-visible DB and
WAL and stream them to root's `SnapshotDemo`, exactly as today (round 1 P2-10): root
still reads no database file. The files are the same ones the guest wrote through
the gofer. Demo instances hold a local lease with no replicator,
so no host process reads the DB while the guest writes it. A root-runner test runs a
demo under gVisor, writes rows, freezes, snapshots and checks integrity and content.

## 11. Reporting

`status.LayoutReport` gains `ExecSandbox {Configured, Effective, Runsc (version and
sha256), Ready, Blocked}`, and `RowLayout` gains `Sandbox` (`systemd` or `gvisor`,
from the unit family the activator holds). Additive; an old report means unknown.
`carlos status --layout` prints one line per box and a column per instance.
`docs/site/cli.md` names nothing new (no new command); the switch stays undocumented.

## 12. Verification

- Unit tests with fake systemctl: parse/resolve table; no-fallback (every refused
  combination, and the absence of any native start in gVisor mode); bundle bytes are
  a pure function of (host, role, gen); verifier rejects each mutated property;
  limits; status fields; optional runsc asset mirroring (present and absent); runsc-ensure
installs the target pin and refuses a mismatched object; the floor refuses an unaware
target and an unaware prev in gVisor mode and allows both in systemd mode;
stop-uncertain finds either family; overlap refused in gVisor mode.
- Root runner (`//go:build linux && rootrunner`, throwaway arm64 EC2, runsc from the
  lock): start and serve over the host socket; SIGTERM graceful stop; kill -9 then
  restart with zero acked writes lost; memory overrun oom-kills the whole unit; probe
  passes and each probe check fails when its property is broken; demo build output
  matches the native build and finishes under 60 s; recovery with gvisor set and an
  unaware carlos.prev runs the current binary; claim freeze and snapshot under gVisor; mode drain.
- Dev witness (§13).
- Census: `make census-card` / `census-propose`, Opus verdict on #280.

## 13. Rollout

1. Merge with `auto` → systemd (§4.1): no box changes mode on its next roll.
2. Root-runner witness passes on the merged SHA.
3. Release carrying runsc assets: needs Paul's quoted go via the design session,
   version and window from agent manager 8a3d302, #421 rules (one live window, one
   release line).
4. Dev demo box: set `CARLOS_EXEC_SANDBOX=gvisor` in host.env, ride a roll restart;
   check probe, `carlos status --layout`, a demo create, build, wake, and a claim.
   Rollback: remove the line and restart (the drain check covers leftovers).
5. Flagship: not here.

## 14. Risks

- Root launch authority grows (bundle writer, runsc as root). Contained by §6.3: root
  derives every field from the validated host shape and reads no tenant byte.
- runsc failures surface as "sandbox exited". The probe and the start path log the
  runsc debug line from the unit journal with the refusal.
- The follow-up flip in §4.1 is a dormant default (rule 5). Its switch-on is the
  flagship gVisor window after go-live; the dev box runs it from step 4.
- The exec-sandbox floor (§7) blocks rollbacks below this release while gVisor is
  on. That is the intended refusal; the operator path is set systemd, restart, roll
  back.

## 15. Round 1 answers

| R1 | Sev | Answer |
|---|---|---|
| 1 executable mount | P1 | §6.3: reuse `ensure*ExeAt` + `validateStagedExe`; bind the resolved build at `/opt/carlos/app` and `live/` at `/opt/carlos/live`, as native |
| 2 controller cannot write bundle | P1 | §6.3: config in `/run/carlos-control/oci`; rootfs made by bootstrap/apply; runsc state only inside the workload unit |
| 3 runsc across versions | P1 | §5: content-addressed object, pin in the using binary, `carlos-runsc.service` run by the installed binary on every control start; optional asset; pointer unchanged |
| 4 rollback restores native | P1 | rev 3 §7: exec-sandbox floor (Paul's ruling A); the rev 2 fence is gone |
| 5 build window | P1 | §9: keep 180 s everywhere; warm-cache build measured under 60 s or gVisor builds refused |
| 6 unit identity | P2 | §7: unit name on the handle; rev 3 adds `stop-uncertain` (ruling B) |
| 7 overhead propagation | P2 | §6.2: `Physical(tier)` everywhere; rev 3 cuts overlap in gVisor mode (ruling C) |
| 8 exit records | P2 | §6.5: host-side hook, fchown; rev 3: no new kind, "exit status via gVisor" (ruling D) |
| 9 guest contract | P2 | §6.3 mount list; §6.4 syscall needs; real-trampoline witness |
| 10 snapshot reader | P2 | §10: agent reads, root streams, as today |

## 16. Round 2 answers

| R2 | Sev | Family | Answer |
|---|---|---|---|
| 1 fence permits native | P1 | no native fallback in recovery | §7 exec-sandbox floor (ruling A) |
| 2 bundle path mismatch | P1 | bundle-path agreement | §6.1 one `BundleDir` constructor under `/run/carlos-control/oci` |
| 3 agent-side native launch | P1 | mandatory sandbox on all launch paths | §7 `AgentLaunchAllowed` + guard test + source scan |
| 4 lost start response | P2 | unit identity | §7 `stop-uncertain` (ruling B) |
| 5 overlap budgets | P2 | resource accounting | §6.2 no overlap in gVisor mode (ruling C) |
| 6 exit attribution | P2 | exit attribution | §6.5 no new kind (ruling D) |
| 7 build chown | P2 | build-cache ownership | §9 exact ownership list |
| P3 pointer tests | P3 | doc consistency | §12 rewritten |

## 17. Round 3 answers

| R3 | Sev | Family | Answer |
|---|---|---|---|
| 1 floor not established before activation | P1 | no native fallback (activation, recovery) | §7 activation baseline: no open journal, aware guard executor, this release's recovery unit; refuse up front with `EXEC-SANDBOX-BASELINE` |
| 2 stop-uncertain loses the start fence | P1 | termination proof vs future submission | §7: the stop verb is today's fenced `/stop`, family-aware; gVisor gen role refused, so no gen path |
| 3 aware marker reader | P2 | capability identification | §7 marker bytes + bounded reader + stripped-build tests |
| 4 size report | P2 | logical vs physical limits | §6.2 `readSizeInForce` uses `Physical` and the retained unit |

## 18. Round 4 answer

| R4 | Sev | Family | Answer |
|---|---|---|---|
| 1 guard executor and old bootstrap bypass Ready | P1 | no native fallback (activation, recovery) | Paul's cut: guard executor and its trigger files must be absent for gVisor mode (§7 (b)); operator rule plus runbook for pre-gVisor binaries; bootstrap check filed as a follow-up |
