# gVisor demos rollout

Set `CARLOS_EXEC_SANDBOX=gvisor` only on a box where `carlos status --layout` already displays the exec-sandbox line. A binary without exec-sandbox support cannot enforce this setting. A bootstrap or reimage from a release pointer that predates this change with gvisor retained is outside this rollout. Keep this setting in internal operator material.

This rollout covers the dev demo box. The flagship is out of scope. A demo box
must set `CARLOS_EXEC_SANDBOX` to `gvisor` or `systemd`. Unset or `auto` admits
no demos and no builds, and the box's exec-sandbox line in `carlos status
--layout` reads `unset on a demo box`.

## Before and after the release that requires an explicit sandbox

That release still reaches the flagship, so its demo box must say `systemd`
before it rolls.

On the flagship demo box, through SSM and as root, before the release rolls:

1. Back up the file: `cp -p /etc/carlos/host.env /etc/carlos/host.env.bak-<date>`.
2. Append the line: `printf 'CARLOS_EXEC_SANDBOX=systemd\n' >> /etc/carlos/host.env`.
3. Check that the line is there once and the file is still root's with mode
   0600: `grep -c '^CARLOS_EXEC_SANDBOX=' /etc/carlos/host.env` prints `1`,
   and `stat -c '%U %a' /etc/carlos/host.env` prints `root 600`.
4. Roll the box before the console. If the console rolls first, expect one
   demo_sandbox incident until the box reports `systemd`.

On dev, right after the roll, set the intent to match the dev box, which
already says `gvisor`:

```sh
carlos system demos sandbox-intent gvisor
```

Run `carlos auth login` and approve it first: the command must run within
5 minutes of the confirmation you give at that approval. Until the intent says `gvisor`,
demo_sandbox fires for the dev box.

## Prepare the release and approval

Get approval for the release version and rollout window. Use one live window and one release line. Before release, require the privileged verification for the merged commit. This runbook does not authorize running that verification.

The privileged verification includes the containment witness,
`TestRootGVisorContainment`. Every host control in it must work: its
`F4_CONTROLS` line must end `skipped=[]`. A skipped control means the
machine could not make that connection either, so the refusal inside the
unit proves nothing. A run with any skipped control does not count.
Rerun it on a machine where every control works.

Before changing any dev resource, domain or host configuration, present the
actual account, region, box, domain and bucket. List the release and channel,
every object key, the host.env edit, and each service restart. Include permissions,
traffic effects, duration, expected cost, cleanup and verification. Reuse an
existing approval only if it covers that exact scope. A designated runner scope
does not authorize changes to the dev box. Do not perform these steps until the
scoped approval is recorded.

In the release checkout, run the helper against the existing cut directory:

```sh
go run ./cmd/runsc-assets -out <existing-cut-artifact-directory>
```

Run it before the existing cut generates and signs `SHA256SUMS.txt` or attaches
assets to the GitHub release. The helper reads the embedded lock, checks each
upstream `.tar.zstd` archive's SHA512 before extraction, then checks each member's
SHA256. It writes ten executable files, five for each of `linux-arm64` and
`linux-amd64`. It refuses existing output names; use an unoccupied cut directory
for a retry. It never executes a runtime member.

| Installed member | Release asset, for each platform `<plat>` |
| --- | --- |
| `runsc` | `runsc-<plat>` |
| `gvisor-bin/gvisor_sentry` | `gvisor-sentry-<plat>` |
| `gvisor-bin/runsc-fd-parking` | `runsc-fd-parking-<plat>` |
| `gvisor-bin/gvisor-proc-umounter` | `gvisor-proc-umounter-<plat>` |
| `gvisor-bin/gvisor-sentry-prewarmer` | `gvisor-sentry-prewarmer-<plat>` |

Verify all ten assets appear in the signed sums and match the release checkout's
`internal/execsandbox/runsc.lock.json`. For each platform, sort the lock's members
by relative path and hash the manifest with SHA256. Each line is
`<sha256><two spaces><relative path>\n`, including its final newline. This is the
set ID; it is not the hash of runsc alone.

Every member has its own object at `bootstrap/router/runsc-<setid>/<asset>`.
The console mirrors a complete advertised set for each supported Linux platform
reported by the fleet before promoting the system pointer. It derives the set ID
from the target release's signed sums, so an older console with runtime-asset support can mirror a newer runtime set. Historical releases with no runtime assets and `--file` uploads do not
mirror a runtime. A partial set, a missing advertised asset, or a checksum or
signature failure stops the update.

If the console does not support runtime-asset mirroring, copy
all five verified members for the dev box's platform once, within the approved
dev bucket scope. Record the five full keys and each read-back SHA256. Verify
those hashes against both the signed sums and the target lock. Do not record
credentials. These are content-addressed objects: never overwrite different
bytes under an existing key.

Before releasing to the dev demo box, confirm that it can read all five objects through its configured store access or bucket role, and verify the returned bytes against the target runtime set. A successful upload or a read using the release agent's
credentials does not prove box access. If this check fails, stop and ask. Changing
the store door or its permissions is a spec change, not part of this rollout.

## What the host units contain

The three runsc units run as root. Their host-side containment (F4) is:

- No IP traffic. Each unit sets `IPAddressDeny=any`. Before every gVisor
  probe and start, instance control first proves that no native instance
  is still running. Only then does it clear any IP allow on
  `carlos-instances.slice` and the host's slice. While a native instance
  runs, the probe and the start refuse and both allows stay as they were.
  An allow on any other slice above a unit refuses the start.
- Each unit sees only its own files. `/data`, `/opt`, `/run` and `/var`
  are empty in the unit. Its drop-in binds back only what runsc is given
  and what its hooks run: the pinned runsc files, the platform binary, the
  app's own executable and live directory, the instance's two directories,
  and its runsc state, bundle and rootfs skeleton. A build gets its
  workspace and the toolchain instead of the app. No other app's build is
  visible, and none of the box's sockets can be reached: not systemd's,
  D-Bus, the console's, the agent's or instance control's.
- `/etc/carlos`, the mailer's secrets, `/etc/shadow`, `/etc/gshadow` and
  `/etc/ssh` are hidden. The rest of `/etc` stays, because the exit hook
  reads `/etc/passwd`. `/proc` is the box's.
- Each unit has its own cgroup namespace (`ProtectControlGroups=strict`).
- A measured capability bounding set, without `NoNewPrivileges=`, which
  runsc refuses.
- A list of system calls the unit may not make (`SystemCallFilter=`). A
  refused call fails with "function not implemented" (ENOSYS). The list
  covers kernel modules, reboot and kexec, swap, raw I/O ports, setting
  the clock, CPU emulation, obsolete calls, the kernel keyring, eBPF,
  perf events, userfaultfd, io_uring, opening files by handle
  (`open_by_handle_at`) and joining a namespace (`setns`). runsc needs
  ptrace and the mount calls, so those stay allowed. Of the listed calls,
  runsc makes only one, an io_uring check, and it carries on without
  io_uring. The guest does not see the list.

These covers hold only for a process that has dropped `CAP_SYS_ADMIN`
and cannot switch to a host user (see the open route below).
The gofer and sentry drop it once the sandbox is set up. The runsc parent
(`runsc run`, the unit's main process) and every hook (`runsc kill`,
`runsc delete`, `carlos instance-exit`) keep the whole bounding set,
`CAP_SYS_ADMIN` included, for as long as they run. With that set a
process can unmount the `/etc/carlos` cover, or mount the box's disk, and
read what the cover hides. The root-runner witness checks that it can.

The witness also checks that such a process cannot take these routes.
It covers only the routes it tests:

- It cannot get the box's sockets back by unmounting the `/run` cover.
  Underneath is the disk's empty `/run`.
- It cannot enter the host's mount namespace. That needs capabilities the
  set leaves out.
- It cannot read another unit's files through `/proc/<pid>/root` of that
  unit's runsc parent. The kernel refuses it. The witness tests runsc
  parents only, not another unit's hooks or a build's parent.
- It cannot move itself into a cgroup outside its unit. A fresh cgroup
  mount shows only the unit's own cgroup.
- It cannot make any of the refused system calls. The witness tries
  eBPF, perf events, userfaultfd, io_uring, `open_by_handle_at`,
  `kexec_load`, the keyring, swap and `setns`, and each fails with
  "function not implemented".

One route is open, and the witness checks that it is. The set includes
`CAP_SETUID`, so a child can switch to another user. It can then open
`/proc/<pid>/root` of a host process of that user that holds no
capabilities, such as `carlos-relay` or an admin shell, and pass it back
to its root parent. That is the root of the host's own filesystem, where
`/` is writable. Through it the parent reads the host's files,
`/etc/carlos` included, and creates new files on the host's disk, with
or without `CAP_SYS_ADMIN`. The witness does both. No unit setting
closes this route and still lets runsc run. runsc needs `CAP_SETUID` and
the calls the route uses. Hiding the host's processes from `/proc` with
`ProtectProc=` does not hide a process from its own user. `PrivatePIDs=`
does hide them, but then each of the unit's commands runs in a process
namespace of its own. runsc's stop and delete commands would then look
for the sandbox under the wrong process IDs.

The same child can open that process's `/proc/<pid>/ns/cgroup`. Joining
it would take the parent out of its unit's cgroup, but joining needs
`setns`, which the unit refuses. The witness checks that this fails.

A process that did leave its unit's cgroup would lose the unit's IP
filter, so the instance metadata service and the box's IAM role would be
reachable. It would also escape the unit's memory, CPU and task limits,
and the stop proof, which reads the unit's cgroup. The capability set is
what runsc needs, not a boundary against a compromised runsc parent or
hook. Treat one as root on the box. A boundary that holds against it
needs mandatory access control, or privileged setup moved out of the unit.

## App output in the agent's journal

Native apps, the ones not under gVisor, still send `carlos logs` every
line they did before. Their copy in the agent's journal changed with
this release. It now goes through the same queue as the gVisor log
listener's, so a stalled journald no longer holds an app up:

- A line longer than 8 KiB is cut there, with the app log's truncation
  marker. Empty lines are left out.
- Each app process may put 4096 lines a minute in the journal, after a
  first 1024. Lines past that are dropped from the journal only, and the
  journal gets "<host>: dropped N byte(s) of app output (journal line
  cap)".
- The agent writes at most 8192 lines a minute to its journal, all apps
  together, after a first 4096.
- An app's stderr lines go to the agent's stdout, not its stderr.

## Roll the dev box

The file `/etc/carlos/host.env` must be a root-owned regular file under 1 MiB.

1. Roll the release with exec-sandbox support while the box still uses systemd. Wait for adoption and
   for `/opt/carlos/system/router/journal.json` to be absent. Check the newly
   installed release and the exec-sandbox line in `carlos status --layout`.
2. Verify that the guard executor `/opt/carlos/system/guard/carlos` and both
   trigger files, `/var/lib/carlos-claims/authority/exec/census.json` and
   `/opt/carlos/system/guard/moves`, are absent, including dangling symlinks.
   Verify that the installed `carlos-system-recover.service` is the current unit from the release with exec-sandbox support and is the effective unit. Stop on a mismatch.
3. Restart `carlos-instance-control.service` while still in systemd mode.
   Control reads `/etc/carlos/host.env` only at startup. Adoption alone does not
   refresh its environment or establish that the running controller is aware.
   Confirm Ready and the systemd status, then drain the old run family and prove
   its processes are gone before switching.
4. Set `CARLOS_EXEC_SANDBOX=gvisor` in root-owned `/etc/carlos/host.env`. Restart
   control and the agent under the approved deployment procedure. Control's
   startup runs `carlos-runsc.service`, which installs the complete pinned set.
   Do not infer a restart from a changed symlink.
5. Check that the box reports Ready, then check the gVisor probe and all five installed member hashes against the target lock. Check the box's exec-sandbox line and the instance-sandbox column. A start refusal is a failed rollout; do not bypass it or fall back
   silently to systemd.
6. Create a demo and build the full private-module demo starter under gVisor.
   Prove `Worker.Initialize` completes under gVisor, then wake and claim the
   demo. These dev witnesses, including the deferred claim witness, are required before calling the rollout verified. Record the demo, build,
   instance and claim results, and the claimed app's response version.
7. Verify `X-Carlos-Version` over a successful response from the newly built
   release using the correct destination and a fresh request. Record the release
   and commit, probe result, box and instance status, and the runtime set ID.
   A stale local binary, cached DNS answer or old demo is not this witness.

## Install a later release on a box already in gVisor mode

A release can change the gVisor unit templates. A demo that is running
when the release installs keeps its old drop-in, but its stop hooks run
under the new template. They may not find the guest's runsc state or the
instance's run directory. Then the guest gets no TERM, no exit record is
written, and systemd kills the unit after 20 seconds.

Close intake first, so that nothing new starts while you install.
`carlos system demos serving off` stops new demo wakes and sends no new
builds to the box. It applies to every demo box on that console. It
does not stop a demo or build that is already running, so the steps
below still wait for those. While serving is off, the console refuses
new builds and does not send the box a build that was already queued.
If that build's deadline passes first, it fails.

1. Close intake: run `carlos system demos serving off`. It prints
   `Demo serving is off. Responses already being sent may finish.` only
   once every demo box has confirmed. Until it prints that line, run it
   again.
2. Wait until no build is running on the box, then stop the running
   demos: `systemctl stop 'carlos-instance-gvisor@*.service'`.
3. Check that no gVisor unit is active, starting or stopping, and that
   none has a queued job. Both of these list nothing:
   `systemctl list-units --state=active,activating,deactivating,reloading 'carlos-instance-gvisor@*' 'carlos-instance-gvisor-probe.service' 'carlos-demo-build-gvisor@*'`
   and
   `systemctl list-jobs 'carlos-instance-gvisor@*' 'carlos-instance-gvisor-probe.service' 'carlos-demo-build-gvisor@*'`.
4. Install the release.
5. Run both checks from step 3 again. If either lists a unit, it may have
   started under the old template: stop it, and expect its stop to take
   20 seconds and write no exit record.
6. Reopen intake: `carlos system demos serving on`. The next request to
   each demo starts it under the new template.

Each release's demo witness on the dev box (steps 5 to 7 of "Roll the dev
box") starts only after these six steps.

## When a gVisor start refuses with EXEC-SANDBOX-DRAIN

On a box in gVisor mode, instance control checks before every gVisor
probe and start that no native instance or native build is left. It
refuses with `EXEC-SANDBOX-DRAIN` when one is still running, starting or
stopping, has a queued job, or still has processes in its cgroup under
`carlos.slice`. The error usually names that unit. While it stands, no
demo on the box starts, and the box's exec-sandbox line in
`carlos status --layout` shows the error after `blocked=`.

To clear it:

1. Stop the unit the error names: `systemctl stop <unit>`.
2. Check that its cgroup is empty:
   `systemd-cgls --unit <unit>` shows no processes.
3. Start the demo again, or wait for the next request. Instance control
   checks again before each start.

If the unit will not stop, or its cgroup keeps processes, stop and ask.
Do not remove the cgroup or kill processes by hand.

Use the console API and `carlos` CLI for routine administration. The scoped
host.env and service changes above belong to platform rollout work. Do not
replace a missing member-facing command with an unrecorded box operation.

## Roll back

After switching a box back to systemd, do not delete leftover gVisor files by hand. Restart instance control and wait until `carlos status --layout` shows the box ready: the drain removes those files after it proves the gVisor unit stopped. While they remain, the readiness sweep stops that instance's native unit.

Set `CARLOS_EXEC_SANDBOX=systemd` in root-owned `/etc/carlos/host.env`, then restart control and the agent. Drain the gVisor run family and prove its processes are gone. Verify that the box and instance status report Ready and systemd before rolling back below the minimum release that supports exec-sandbox, if an older release is needed. Do not roll an
unaware binary onto a box that still has gvisor configured.

Add a separate bootstrap-script check that refuses a bootstrap or reimage from a release pointer that predates this change when gvisor is retained. Do not reopen the design or include this check in the rollout.
