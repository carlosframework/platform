# Isolated exec — every exec-backed instance in its own namespace

**Date:** 2026-09-11 · **Status:** revision 3, after codex rounds 1 and 2
(19 + 14 findings, all accepted; §13) · **Requested by:** discussion #126
(Tito, with box evidence), approved in direction by Paul on 2026-09-11

**Builds on:** discussion #126 and its companion #127; titogo's
`deploy/systemd/titogo@.service` (the namespace recipe, verified on
systemd 257 and on carlos-tito-ie); `internal/edge/purge.go:53-107` and
`internal/activator/admintoken.go:6-14`, which already describe the gap;
the exec-child accounting design (2026-08-07, pinfra
`platform-design/superpowers/specs/`), the memory-pressure containment
design (2026-08-28, same place), the cross-user socket consumers group
(issue #103, `internal/host/bootstrap.go:41-62`), the system-update
design (2026-09-06) whose apply/rollback path the transition must
survive, and the root-relay pattern (`carlos-stage.path` →
`carlos adopt --stage-only`).

---

## 0. How this spec was arrived at

Tito filed #126 after verifying on carlos-tito-ie that an exec-backed
instance can read every other instance's database, admin token and
delivered config, including the relay route's platform credentials, and
including instances of other accounts' apps. The discussion offered two
shapes: make console-provisioned instances unit-backed, or isolate exec
children in place with a per-host directory plus a uid or namespace.

Three approaches were compared against the code on 2026-09-11 (§12).
Paul approved the third on the same day and asked that the one open
mechanism choice, how the unprivileged agent starts a root-managed unit,
be settled between Fable and codex during review. Codex's round 1
concurred with the control service and showed why it must authenticate
its caller (§5.4). Round 2 turned the migration from an agent-start side
effect into an operator-triggered fleet verb (§8), because the system
updater's own rollback runs the *old* binary and cannot reverse a layout
it never knew.

The shape in one sentence: **the activator keeps owning every exec-backed
instance exactly as it does today, but the process it owns is launched as
a systemd template unit, still uid `carlos`, inside a mount namespace in
which nothing but that instance's own directory exists, on a mount where
no symlink is ever followed.** No uid change, no console change, no new
backing. One release carries both layouts; an operator verb moves each
fleet across; the same verb moves it back.

---

## 1. What exists, and what is wrong

### 1.1 The agent and its children

`carlos agent` runs as `User=carlos` under `carlos-edge.service`
(`internal/host/units/carlos-edge.service`), with
`CapabilityBoundingSet=CAP_NET_BIND_SERVICE`, `RestrictNamespaces=yes`,
`ReadWritePaths=/data /run/carlos` and `Delegate=cpu memory io pids`. It
cannot change a child's uid and cannot build a mount namespace for one.

Every exec-backed instance is a plain child of that process:
`internal/activator/backend_exec.go:690-692` builds
`exec.Command(bin, "--socket", rt.Socket, "--db", dbPath)` with
`cmd.Env = childEnv(childVars)`; no `cmd.Dir`, no `SysProcAttr.Credential`
(the only `SysProcAttr` fields set anywhere in the tree are the cgroup
manager's `Setpgid`, `Pdeathsig`, `UseCgroupFD` and `CgroupFD`,
`internal/cgroup/strict_linux.go:256`, `cgroup_linux.go:20-24`). Seed
(`backend_exec.go:377-410`) and sidecars (`:885-911`) are spawned the same
way.

Everything the instance owns sits flat in one directory, `DataDir`
(`/data`; `backend_exec.go:52-53`, `internal/host/agent.go:186-188`):

| File | Written by | Read by |
|---|---|---|
| `<host>.db` (+ `-wal`, `-shm`, `.activator-<host>.db-litestream/`) | the instance; restore, seed and replication in the agent | the instance, the agent's in-process replicator (`internal/lease/lease.go:257-299`) |
| `<host>.env` (admin token) | `EnsureAdminToken` (`admintoken.go:111-195`) | the agent (`backend_exec.go:350, 507, 579, 607, 790`; `internal/schedule/runner.go:461`) |
| `<host>-sidecar.env` | hand-staged | `backend_exec.go:865-877` |
| `<host>.config.env` | `internal/appconfig/syncexec.go:872-926` | `backend_exec.go:786` |

All of it is `carlos:carlos`, and every instance is uid `carlos`. Mode
0600 restricts nothing between siblings. `purge.go:53-95` says so in
prose, and names per-instance uids as "the real fix".

The sockets are shared on purpose with one more party: `/run/carlos` is
`2750 carlos:carlos-sockets` (`bootstrap.go:61`), and after the health
wait the activator normalises each instance socket to `0660`
(`backend_exec.go:744-750`), so a deployment's enrolled cross-user
consumer (titogo's router, uid `titogo`, issue #103) can dial every
instance socket on the box. That contract survives this change (§3.1).

### 1.2 What a sibling can reach today

Everything below is a read (or write) by any exec-backed instance of any
app on the box, as verified by Tito on 2026-09-10 and as the file table
above implies:

- every other exec instance's database, read and write;
- every other exec instance's admin token, which drives that host's
  schedule verbs (`admintoken.go:6-14`);
- every `<host>.config.env` in `/data`, including the ones for TCP-addr
  routes CARLOS never spawns (`carlos env exec-delivery file`), which for
  Tito carry every platform credential the relay holds (#127);
- every other exec instance's control socket, `rt.Socket + ".control"`
  (`backend_exec.go:594`; `purge.go:56-68`): a purge for another host, or
  a schedule tick with a token read from that host's env file;
- every other exec instance's **listening socket file** under
  `/run/carlos`: same uid, so a sibling can unlink `<other>.sock` and bind
  its own listener there, and the edge (`internal/edge/edge.go:536-538`)
  will dial it as that host. This is not in #126; it follows from the
  same uid and the same directory;
- `/data/registry.db`, `/data/litestream.env` (the box-wide replicator's
  bucket credentials, `carlos-litestream.service`) and, on a console box
  where `console.service` runs as `carlos` with `ReadWritePaths=/data`,
  `/data/console/console.db`. **Verify the console unit's user on the
  flagship before treating the last item as fact; the unit is
  hand-written and not in git.**
- the instance metadata service. `harden-host.sh:36-44` (pinfra) allows
  IMDS to uid 0 and uid `carlos` and drops everyone else, because the
  agent reads IMDS. Exec children are uid `carlos`. `carlos-app@.service`
  carries `IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128` for exactly
  this reason; exec children carry nothing.

### 1.3 The primitive under all of it: a symlink is a read

A namespace hides a sibling's files from the instance. It does not hide
them from the **agent**, which reads and writes the instance's directory
from outside, as the same uid, by path. Any path the instance can write
and the agent later opens is therefore a request the instance makes on
the agent's behalf: replace `<host>.env` with a symlink to
`/data/litestream.env` and the next wake hands the bucket credentials to
the instance as its own environment (`backend_exec.go:785-794, 966-971`;
`EnsureAdminToken` only refuses the *chmod* through a symlink,
`admintoken.go:141-150`). Replace `<host>.db` with a symlink to a
sibling's database and the agent's replicator uploads the sibling's data
under the attacker's replica. Replace the listening socket with a symlink
to any other socket on the box and the edge dials it as this host
(codex R1-1, R1-3). And any *file* the agent reads as instructions from
the instance's directory is the same primitive without a symlink
(codex R2-1). A design that bounds the instance but not the paths the
agent follows on its behalf, or the records it trusts from the
instance's own directory, has not bounded anything. §3.2 closes the
first at the kernel; §3.3 states the rule for the second.

### 1.4 What the unit backing already gets right, and why it is not the answer

`carlos-app@.service` (`DynamicUser=yes`, `StateDirectory=carlos-app/%i`,
root-0600 config in `/etc/carlos/apps`) has the property #126 asks for: a
peer's state is absent, not permission-denied. But `UnitBackend`
(`internal/activator/backend_unit.go`) has none of the machinery the
exec backend gives a self-serve instance. Its `Acquire`, `Restore` and
`Seed` are inert (`:113-132`), replication belongs to the root
`carlos-litestream` unit because the agent cannot read a DynamicUser's
state directory (`:12-19`), `NextDue` returns nothing (`:174-179`), and
sidecars are refused (`:181-188`). `provision.Record` has no backing
field (`internal/provision/provision.go:36-135`) and the reconciler
refuses to adopt a row that carries one (`reconcile.go:426-436`). The
always-awake design already concluded that moving exec instances to
units "needs a separately reviewed root/unit/socket maintenance protocol
and data migration". Making console-provisioned instances unit-backed is
a rewrite of hibernation, not an isolation fix.

One more thing the sweep found: `UnitBackend.systemctl`
(`backend_unit.go:94-103`) runs `systemctl start` as the unprivileged
agent. Nothing in this tree or in pinfra grants uid `carlos` the
`org.freedesktop.systemd1.manage-units` action, and polkit is not
referenced anywhere. Whether `backing=unit` hibernation works on the
fleet today is a follow-up discussion (§11); this spec's channel is
scoped to the three instance templates and does not extend to
`carlos-app@` (codex R1-19).

---

## 2. The design in one page

1. **Per-instance directory.** An exec-backed instance's files move from
   `<DataDir>/<host>.*` to `<DataDir>/instances/<host>/` (§3). The agent
   creates the directory and everything in it, as `carlos`, exactly as it
   creates the flat files today. The registry's `DBPath` and `Socket`
   columns point into the new layout once a host is migrated.

2. **No symlink is ever followed under the instance trees.**
   `/data/instances` and `/run/carlos/instances` are bind mounts of
   themselves with `nosymfollow` (§3.2). The kernel refuses to traverse a
   symlink there for every process on the box, agent and edge included,
   with no check-then-use race. Files the instance must never touch (the
   log sockets, the exit records, the control channel, its token, the
   migration journal) live outside those two trees, where no tenant mount
   reaches. Nothing the agent does is ever directed by a file it read
   from an instance directory (§3.3).

3. **A template unit per role.** The instance runs as
   `carlos-instance@<host>.service`; its seed as
   `carlos-instance-seed@<host>.service`; its sidecar as
   `carlos-instance-sidecar@<host>.service` (§4). All three run as
   `User=carlos`, all three carry titogo's namespace
   (`TemporaryFileSystem=/data:ro` and `TemporaryFileSystem=/run/carlos:ro`
   with exactly the instance's own two directories bound back in,
   `PrivatePIDs=yes`, `ProtectProc=invisible`, `RestrictNamespaces=yes`,
   `IPAddressDeny=` for IMDS), and all three sit in one per-host slice
   that carries the host's memory and swap tier and its whole-family OOM
   rule. A sibling's database does not exist in this namespace; a
   sibling's socket does not exist; a sibling's pid does not exist.

4. **The agent stays the owner.** Lease, restore, seed ordering,
   replication, hibernation, the control socket, `carlos logs`, the
   next-due tick, sidecar co-lifecycle and residence moves are unchanged
   in `internal/activator`, with one bounded change in the sweeper (§6.7).
   What changes is the `Proc` the exec backend hands back: it is a unit,
   not an `*exec.Cmd` (§6).

5. **One root channel, authenticated.** The agent cannot start a system
   unit. A small root service, `carlos-instance-control`, socket-activated
   on a unix socket only uid `carlos` can open, starts and stops units
   named `carlos-instance*@<host>` and nothing else, and accepts a request
   only when it carries a token the agent reads from a path no tenant
   mount contains (§5). This is the synchronous form of the
   `carlos-stage.path` pattern.

6. **Launch through a trampoline; exit through a record.** Each unit's
   `ExecStart` is `/opt/carlos/carlos instance-exec <role> <host>`, which
   runs inside the namespace, reads the launch description the agent
   wrote, and `execve`s the app binary with the exact argv and environment
   the agent composed (§6.2). Each unit's `ExecStopPost=+` runs outside
   the namespace as root and writes the invocation's exit record where
   the agent, and only the agent, reads it (§6.5).

7. **Resource walls become slices.** `carlos.slice` carries the
   2026-08-28 outer wall; the edge unit and every instance sit under it;
   each host has its own slice inside that, carrying the tier (§4.3,
   §6.6).

8. **One release, two layouts, one operator verb.** This release's
   agent runs a *flat* host exactly as today (unisolated, `childProc`)
   and a *nested* host isolated. Nothing moves on upgrade, so the system
   updater's own rollback (which runs the previous binary) always lands
   on a layout that binary understands. `carlos system layout migrate`
   moves a fleet's hosts across under a journal the tenant cannot touch;
   `carlos system layout revert` moves them back; both are console
   verbs, reported per host in status (§8). The next release drops the
   flat path.

9. **Addr routes are untouched, and now invisible.** A TCP-addr route's
   `<host>.config.env` stays flat in `/data`, because the app's own
   supervisor reads it there (titogo's `EnvironmentFile=-/data/%i.config.env`).
   Isolated instances can no longer see it. That closes the read #127
   leads with; #127's ask for root-owned delivery stays open as its own
   change (§11).

---

## 3. The instance directory

### 3.1 Layout

```
/data/instances/                    bind mount of itself, nosymfollow (§3.2); 0755 carlos:carlos
/data/instances/<host>/             0700 carlos:carlos, created by the agent
    <host>.db                        the database (+ -wal, -shm)
    .activator-<host>.db-litestream/ the in-process replicator's shadow
    <host>.env                       admin token (EnsureAdminToken, unchanged)
    <host>-sidecar.env               hand-staged sidecar env (unchanged)
    <host>.config.env                syncexec's rendered bundle (unchanged)
    launch.run.json                  agent-written before each instance start (§6.2)
    launch.seed.json                 agent-written before a seed
    launch.sidecar.json              agent-written before a sidecar start
    <host>.db.corrupt                a quarantined restore, as today
/data/layout/                       0700 carlos:carlos; NOT under any tenant mount
    <host>.json                      the migration journal for a host in flight (§8.2)
/run/carlos/instances/              bind mount of itself, nosymfollow; 2750 carlos:carlos-sockets
/run/carlos/instances/<host>/       2750 carlos:carlos-sockets, created by the agent
    app.sock                         the instance's listener (rt.Socket); 0660 after health, as today
    app.sock.control                 the agent's control listener (rt.Socket + ".control"); 0600
/run/carlos/logs/                   0700 carlos:carlos; NOT bound into any namespace
    <host>.run.sock                  the agent's log listener for the instance (§6.4)
    <host>.seed.sock                 ... for the seed
    <host>.sidecar.sock              ... for the sidecar
/run/carlos/exits/                  0750 root:carlos; NOT bound into any namespace
    <host>.<role>.<invocation>.json  root-written exit record (§6.5)
/run/carlos/instance-control.sock   the root channel (§5); not in any namespace
/run/carlos/instance-control.token  0600 carlos:carlos, root-written; not in any namespace
```

The socket tree keeps the #103 contract: `/run/carlos/instances` and
each host's run directory are `2750 carlos:carlos-sockets` (setgid, so
the socket an instance binds inherits the group, exactly as
`tmpfilesConf` arranges for `/run/carlos` today), the activator's
post-health `0660` normalisation is unchanged, and the control socket
stays `0600`. An enrolled consumer can traverse to and dial `app.sock`
and nothing else (codex R2-10). Inside the namespace the instance owns
its run directory and can loosen it; that changes nothing outside,
because outside is where the mode is set and checked.

**One helper, one owner.** `internal/provision` gains
`InstanceDir(dataDir, host)` beside `DefaultDBPath`, and
`DefaultDBPath(dataDir, host)` and `DefaultSocket(host)` change to return
the nested paths for exec routes:

```go
func InstanceDir(dataDir, host string) string {
    return filepath.Join(dataDir, "instances", host)
}
func DefaultDBPath(dataDir, host string) string {
    return filepath.Join(InstanceDir(dataDir, host), host+".db")
}
func InstanceRunDir(host string) string {
    return filepath.Join(SocketDir, "instances", host)
}
func DefaultSocket(host string) string {
    return filepath.Join(InstanceRunDir(host), "app.sock")
}
func LogSocket(host, role string) string {
    return filepath.Join(SocketDir, "logs", host+"."+role+".sock")
}
func FlatDBPath(dataDir, host string) string   { return filepath.Join(dataDir, host+".db") }
func FlatSocket(host string) string            { return filepath.Join(SocketDir, host+".sock") }
```

`FlatDBPath`/`FlatSocket` exist for this release only: they are how a row
is classified (§8.1) and how the flat spawn path finds its files. Every
DataDir-keyed builder in the tree moves onto these (the list is §9).
`ExecBackend.defaultDBPath` (`backend_exec.go:160-162`) is deleted in
favour of the provision helpers, so there is one definition, not two.

**File names inside the directory keep the host prefix.** It costs
nothing, it keeps every existing test fixture recognisable, and it means
a file found outside its directory is still attributable.

**Why nested and not per-instance uids.** titogo's unit comment says it
best: "A flat `/data/titogo/%i.db` cannot be isolated — the bind would
have to reveal all of `/data/titogo`, which is the regression itself."
Per-instance uids (the discussion's option 2, titogo's "Option B") would
additionally need a uid allocator, a chown as root on every migration and
every restore, and a group arrangement that keeps the agent able to open
the database for replication. The namespace gives the property the
discussion asks for ("absent, not permission-denied") without any of
that, and leaves option B open as a later hardening on the same layout
(§11).

**Custom `DBPath`.** `carlos add --db` may stamp any absolute path on an
exec route (`cli.go:157-159` refuses only a relative one). Under this
design an exec route's `DBPath` must be inside `InstanceDir`, because
that is the only data path the namespace reveals. `carlos add` refuses a
nested-layout exec route whose `--db` is elsewhere, naming the directory.
Existing rows are handled by the migration (§8.3).

### 3.2 Symlinks are never followed under the instance trees (codex R1-1, R1-2, R1-3)

Two mount units, embedded and installed like every other unit
(`internal/host/bootstrap.go:33-34`), and tmpfiles lines beside the
existing `/run/carlos` one (`bootstrap.go:61`). Both mounts carry
`DefaultDependencies=no`: a mount unit's default ordering places it
before `local-fs.target`, and `systemd-tmpfiles-setup.service`, which
creates the directories, runs after that target, so the defaults would
form a cycle systemd breaks by dropping the mount (codex R2-2). The
ordering is therefore written out in full, including shutdown:

```ini
# data-instances.mount
[Unit]
Description=carlos instance data (bind, nosymfollow)
DefaultDependencies=no
RequiresMountsFor=/data
After=local-fs.target systemd-tmpfiles-setup.service
Before=carlos-edge.service carlos-instance-control.service carlos-litestream.service
Conflicts=umount.target
Before=umount.target
[Mount]
What=/data/instances
Where=/data/instances
Type=none
Options=bind,nosymfollow,nosuid,nodev,noexec
[Install]
WantedBy=multi-user.target
```

```ini
# run-carlos-instances.mount
[Unit]
Description=carlos instance sockets (bind, nosymfollow)
DefaultDependencies=no
After=systemd-tmpfiles-setup.service
Before=carlos-edge.service carlos-instance-control.service
Conflicts=umount.target
Before=umount.target
[Mount]
What=/run/carlos/instances
Where=/run/carlos/instances
Type=none
Options=bind,nosymfollow,nosuid,nodev,noexec
[Install]
WantedBy=multi-user.target
```

```
d /data/instances       0755 carlos carlos         -
d /data/layout          0700 carlos carlos         -
d /run/carlos/instances 2750 carlos carlos-sockets -
d /run/carlos/logs      0700 carlos carlos         -
d /run/carlos/exits     0750 root   carlos         -
```

`carlos-edge.service`, `carlos-instance-control.service` and the three
templates gain `Requires=` and `After=` on both mounts, so an edge that
starts without them does not start at all rather than starting
unprotected. The plan's first box task is a **cold boot** with the full
unit set installed, then `systemctl list-dependencies --before
data-instances.mount` and a `systemd-analyze verify` over the embedded
set, pinned as a CI test that renders the units and runs
`systemd-analyze verify` where the tool exists.

`nosymfollow` (Linux 5.10+, util-linux 2.36+; Debian 13 ships 6.12 and
2.41) makes path resolution on that mount return `ELOOP` at any symlink,
for every process, in every namespace that sees the mount. It is a
per-mount flag, so it holds through the `BindPaths=` bind into the
instance's namespace and through the agent's and the edge's ordinary
lookups from outside. `readlink` still works; nothing the platform runs
needs a symlink under these trees (SQLite, litestream, the app's listener
and the agent's env files are all plain files). Hard links cannot escape
either: a `link()` needs a source path the caller can resolve, and inside
the namespace no sibling path resolves.

What this closes, race-free and for every reader at once:

- the instance replacing its own `app.sock` with a symlink to the root
  control socket, a sibling's socket, or a sibling's control socket, and
  having the edge dial it (R1-1);
- the instance replacing `<host>.env`, `<host>.config.env` or `<host>.db`
  with a symlink to a sibling's file, `/data/litestream.env` or any
  agent-readable path, and having the agent read it into the instance's
  environment or replicate it into the instance's replica (R1-3);
- the instance planting a symlink at a predictable temp name so the
  agent's write truncates the target (R1-3).

Belt and braces in the agent, cheap and testable:

- every agent open of a file under an instance directory goes through
  one helper, `instancefs.Open(dir, name, flags)`, built on
  `openat2(2)` with `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS | RESOLVE_NO_MAGICLINKS`
  (Linux 5.6+), so a symlink is refused with a named error even on a
  box where the mount option is missing; the same helper is what the
  agent uses to verify, at start, that both mounts carry `nosymfollow`
  (`/proc/self/mountinfo`), and it **refuses to wake any nested host**
  until they do (§8.5);
- every agent write into an instance directory creates its temp file
  with `O_CREAT|O_EXCL` and a random suffix, then `renameat`s over the
  target (rename replaces the directory entry and never follows the
  destination);
- launch files (§6.2) are written the same way, and `instance-exec`
  reads them through the same helper.

### 3.3 Nothing in an instance directory is an instruction (codex R2-1)

The agent reads three kinds of thing from an instance directory: the
database (to replicate, restore and checkpoint), the two env files (to
compose the instance's own environment), and nothing else. It never
reads a path, a host name, a file list or a phase from there. In
particular:

- the migration journal lives in `/data/layout/<host>.json`, outside
  every tenant mount, and every source and destination path in it is
  *derived from the host name and the registry row* by the §3.1 helpers
  at plan time, never read back from a file (§8.2);
- the launch file is agent-written and then read by the trampoline
  inside the namespace as the instance itself; it directs nothing the
  agent does (§6.2);
- the exit record is root-written outside every tenant mount (§6.5).

A test plants a forged journal-shaped file in an instance directory and
a forged launch file naming a sibling, and asserts the sibling is
untouched by a full migrate, revert, wake and stop cycle.

---

## 4. The units

Unit files under `internal/host/units/`, embedded and installed exactly as
the existing nineteen are (`bootstrap.go:33-34`, `systemapply.go:339-398`):
`carlos-instance@.service`, `carlos-instance-seed@.service`,
`carlos-instance-sidecar@.service`, `carlos.slice`,
`carlos-instances.slice`, the two mount units of §3.2, the probe of
§8.5, and the two control units of §5.2. Nothing enables the templates;
an instance unit exists only while the agent has started it.

**Instance names are escaped hosts.** The unit instance is
`systemd-escape(host)`: for a valid host (`[a-z0-9.-]`) that only turns
`-` into `\x2d`. `%I` (unescaped) is used wherever the host is a path
component; `%i` (escaped) wherever it is part of a unit name, which is
what lets a per-host slice be spelled in the template (R1-8). The agent
and the control service share one Go escape function (a copy of
systemd's rules for this character set, pinned by a test against
`systemd-escape` output for the hosts in the fixture set).

### 4.1 `carlos-instance@.service`

```ini
[Unit]
Description=carlos exec-backed instance %I
# Stop-only coupling: when the edge stops (including the stop half of a
# restart) this unit stops, and nothing starts it again but the agent.
# PartOf= would propagate the RESTART and race the agent's own startup
# (codex R1-7).
BindsTo=carlos-edge.service
Requires=data-instances.mount run-carlos-instances.mount
After=carlos-edge.service data-instances.mount run-carlos-instances.mount

[Service]
Type=simple
ExecStart=/opt/carlos/carlos instance-exec run %I
# Runs as ROOT, outside the namespace ("+"), after the last process of
# this invocation is gone: writes the exit record the agent reads (§6.5).
ExecStopPost=+/opt/carlos/carlos instance-exit run %I
User=carlos
Group=carlos
# One slice per host holds the instance, its seed and its sidecar, and
# carries the tier (§4.3, §6.6). Slices referenced here are created on
# demand; no per-host unit file exists.
Slice=carlos-instances-%i.slice
# The activator owns recycling: a crash stands the entry down and the
# next request wakes it. systemd must not race that.
Restart=no
# SIGTERM to the app, SIGKILL to anything it left behind after
# TimeoutStopSec; today's actStopTimeout is 20s.
KillMode=mixed
TimeoutStopSec=20
# The log stream: stdout and stderr connect to the agent's per-role
# listener (§6.4). PID 1 opens this as root, outside the namespace, at a
# path no tenant mount contains.
StandardOutput=file:/run/carlos/logs/%I.run.sock
StandardError=inherit

# --- the namespace (titogo@.service, 2026-07-31 design, on systemd 257) ---
ProtectSystem=strict
TemporaryFileSystem=/data:ro
TemporaryFileSystem=/run/carlos:ro
BindPaths=/data/instances/%I /run/carlos/instances/%I
ReadWritePaths=/data/instances/%I /run/carlos/instances/%I
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectProc=invisible
ProcSubset=pid
PrivatePIDs=yes
RestrictNamespaces=yes
NoNewPrivileges=yes
CapabilityBoundingSet=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
ProtectHostname=yes
RemoveIPC=yes
LockPersonality=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native

# --- per-service resources; the tier and the family OOM rule live on the
# host slice (§4.3) ---
TasksMax=256
# The kernel picks a tenant before it picks anything else in carlos.slice.
OOMScoreAdjust=500
```

Lines that are load-bearing and why:

- **`TemporaryFileSystem=/data:ro` + `BindPaths=/data/instances/%I`** is
  the isolation. The tmpfs is empty; the bind reveals one directory. A
  sibling's database is not permission-denied, it does not exist. The
  same for `/run/carlos`: a sibling's listening socket and control socket
  do not exist, which closes the socket-file impersonation in §1.2. The
  bound directory is inside the `nosymfollow` mount (§3.2), so a symlink
  the instance plants there is dead for every reader.
- **The bind sources must exist before the unit starts**, or systemd
  fails at namespace setup before any `ExecStartPre=` runs (titogo
  verified this; it is why `titogo-instance-dir@.service` exists). Here
  the agent is the supervisor and creates both directories before it
  asks for a start (§6.1), so no helper unit is needed.
- **`PrivatePIDs=yes` + `ProtectProc=invisible`.** Every instance is uid
  `carlos`, and `ProtectProc=invisible` does not hide same-uid peers
  (hidepid's test is `ptrace_may_access`, which same-uid passes). With its
  own pid namespace an instance's `/proc` lists only itself: no sibling
  pid to traverse into `/proc/<pid>/root/`, no sibling to signal, nothing
  for a same-uid ptrace to attach to. `PrivatePIDs=` needs systemd 257
  (Debian 13, which `infra/modules/region-host/variables.tf:134` pins)
  and is **ignored, not refused**, on a kernel that cannot provide it, so
  §8.5 gates on observed behaviour, not on the directive (R1-15).
- **`RestrictNamespaces=yes`**: without it an unprivileged user namespace
  could bind-mount over a fresh mountpoint and re-reveal what the tmpfs
  hid.
- **`IPAddressDeny=`** for IMDS. The nft rule in pinfra allows uid
  `carlos` because the agent needs IMDS; this line is what stops an
  instance, also uid `carlos`, from fetching the box's role credentials.
  It is a BPF filter, so a denied connect fails with `EPERM`, which is
  how the probe tells enforcement from an unreachable network (§8.5).
- **`BindsTo=carlos-edge.service`** keeps today's "instances die with the
  agent": when the edge stops, so do they, and nothing restarts them but
  the agent's next wake. §6.7 adds the startup sweep for the case where
  the coupling did not fire.
- **`ExecStopPost=+`**: the `+` prefix runs the command with full
  privileges and *without* the unit's `User=` and file-system namespacing,
  so it can write under `/run/carlos/exits`, which no tenant mount
  contains. systemd runs it after the service's own processes have been
  signalled and reaped, with `$SERVICE_RESULT`, `$EXIT_CODE`,
  `$EXIT_STATUS` and `$INVOCATION_ID` in its environment. §6.5 says what
  the agent does with that and why it still checks the cgroup.
- **`StandardOutput=file:` to an `AF_UNIX` socket** is documented
  systemd behaviour: a stream connection is made and used as stdout. It
  is opened by PID 1 outside the namespace, so the path is the real one,
  and the path is in `/run/carlos/logs`, which no tenant mount contains.
- **`/opt/carlos`** stays readable through `ProtectSystem=strict`; the
  trampoline and the live symlink are all the instance needs from it.

### 4.2 `carlos-instance-seed@.service` and `carlos-instance-sidecar@.service`

Identical `[Unit]` coupling, `[Service]` namespace, hardening and
resource blocks, and the same `Slice=carlos-instances-%i.slice`.
Differences:

| | seed | sidecar |
|---|---|---|
| `Type=` | `oneshot` | `simple` |
| `ExecStart=` | `/opt/carlos/carlos instance-exec seed %I` | `/opt/carlos/carlos instance-exec sidecar %I` |
| `ExecStopPost=` | `+/opt/carlos/carlos instance-exit seed %I` | `+/opt/carlos/carlos instance-exit sidecar %I` |
| `StandardOutput=` | `file:/run/carlos/logs/%I.seed.sock` | `file:/run/carlos/logs/%I.sidecar.sock` |
| timeouts | `TimeoutStartSec=120` (today's seed budget, `backend_exec.go:368-408`; a oneshot has no start timeout by default, R1-5), `TimeoutStopSec=20` | `TimeoutStopSec=20` |

A Go test over the embedded FS asserts that the three files' namespace,
hardening and coupling lines are byte-identical (§10). Three files rather
than one because seed and instance never run together but sidecar and
instance do, and a template's instance is the host, not a role.

### 4.3 Slices and the memory walls (codex R1-8, R1-10, R2-11)

```ini
# carlos.slice — the outer wall of the 2026-08-28 design, as a slice
[Unit]
Description=carlos (edge, activator and every exec-backed instance)
[Slice]
MemoryHigh=70%
MemoryMax=80%
```

```ini
# carlos-instances.slice — the parent of every per-host slice
[Unit]
Description=carlos exec-backed instances
[Slice]
# No cap of its own: the outer wall is carlos.slice, the inner walls are
# the per-host slices. This level exists so the sampler has one root to
# scan and so an operator can `systemctl status carlos-instances.slice`.
```

`carlos-edge.service` gains `Slice=carlos.slice` and **drops** its own
`MemoryHigh=70% MemoryMax=80%`: the wall moves up one level and now
bounds exactly what it bounded before, the agent plus every awake
instance, so borrowing between them and the OOM candidate set (a tenant
at `+500` is always picked before the agent) are unchanged. The
2026-08-28 reasoning, including the measured 1.2 GB leaf that was mostly
reclaimable page cache, carries over without new numbers.
`OOMPolicy=continue` stays on the edge unit.

The per-host slice `carlos-instances-<esc>.slice` is created on demand
by the first unit that names it. Before every start the control service
sets three properties on it from the route's tier (§5.3, §6.6):
`MemoryMax`, `MemoryHigh` (90% of max) and **`MemorySwapMax` equal to
`MemoryMax`**, the last because with zram on the box a cgroup at
`memory.max` otherwise spills into compressed swap and carries on, which
`internal/cgroup/cgroup.go:313-318` learned live on the flagship
(R2-11). The values are `512M`/`460M`/`512M` by default and
`1G`/`920M`/`1G` for an app whose manifest declares
`capabilities.children`, exactly what `internal/cgroup` writes today.
Seed, instance and sidecar all charge that one cgroup, which is what
today's shared `carlos-exec@<host>` gives them
(`backend_exec.go:149-155, 373-375, 890-895`).

**The family OOM rule** is `memory.oom.group=1` on the host slice's
cgroup, written by the control service (root) directly to
`/sys/fs/cgroup/carlos.slice/carlos-instances.slice/carlos-instances-<esc>.slice/memory.oom.group`
after `set-property`, because systemd has no directive for it on a
slice. With it, an OOM kill anywhere in the family takes the instance and
its sidecar together, which is what `internal/cgroup` gives them today
and what a per-service `OOMPolicy=kill` would not (R1-8, R2 disposition).
systemd does not manage that attribute on slices, so the write does not
fight it; the plan's box task confirms it survives a `daemon-reload`.

The cgroup path is
`/sys/fs/cgroup/carlos.slice/carlos-instances.slice/carlos-instances-<esc>.slice/`
(R1-9).

---

## 5. The root channel: `carlos-instance-control`

### 5.1 Why a channel at all

The agent is uid `carlos`. `systemctl start` on a system unit needs
either root or a polkit grant; read-only `systemctl show` / `is-active` /
`list-units` do not. The existing root relays (`carlos-stage.path`,
`carlos-restart.path`) are asynchronous sentinel files, fine for a
minute-scale adoption pass and wrong for a wake that must answer a
waiting HTTP request.

### 5.2 Units

```ini
# carlos-instance-control.socket
[Unit]
Description=carlos instance control socket (agent → root)
[Socket]
ListenStream=/run/carlos/instance-control.sock
SocketUser=carlos
SocketGroup=carlos
SocketMode=0600
Accept=no
[Install]
WantedBy=sockets.target
```

```ini
# carlos-instance-control.service
[Unit]
Description=carlos instance control (root: start/stop carlos-instance*@ units for the agent)
Requires=carlos-instance-control.socket data-instances.mount run-carlos-instances.mount
After=data-instances.mount run-carlos-instances.mount

[Service]
ExecStart=/opt/carlos/carlos instance-control
# Root deliberately: the whole job is systemctl start/stop, and the
# caller is the unprivileged agent. Same rationale as carlos-stage.service.
ProtectSystem=strict
ReadWritePaths=/run/carlos /sys/fs/cgroup/carlos.slice
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
RestrictAddressFamilies=AF_UNIX
MemoryDenyWriteExecute=yes
MemoryMax=64M
```

The socket is owned by `carlos` with mode 0600 and the unit is socket-
activated, so only the agent's uid can open it and it runs only while
there is work. It is not in any instance's namespace: `/run/carlos`
inside an instance is an empty tmpfs with the instance's own directory
bound in. At start the service writes a fresh random token to
`/run/carlos/instance-control.token` (`0600 carlos:carlos`, `O_EXCL`
temp and rename) and runs the probe of §8.5.

### 5.3 Protocol

HTTP/1.1 over the unix socket, the shape `edge.ListenControl` already
uses for the per-instance control socket. Every request carries
`Authorization: Bearer <token>`; every response to a request without the
right token is 401 and nothing runs (§5.4 says why). Five verbs, no
shell, no argument passes through to `systemctl` except a unit name the
service built itself:

| Verb | What it runs | Returns |
|---|---|---|
| `POST /start?host=H&role=run\|sidecar&memory_max=N` | `systemctl set-property --runtime carlos-instances-<esc>.slice MemoryMax=N MemoryHigh=0.9N MemorySwapMax=N`; write `memory.oom.group=1` on the slice cgroup; `systemctl start <unit>` (blocking: the start job completes) | 200 with `{invocation_id}` from `systemctl show -p InvocationID <unit>`, read immediately after the start returns; or 502 with systemctl's stderr |
| `POST /seed?host=H&memory_max=N` | the same, on `carlos-instance-seed@<esc>.service` (oneshot: `start` blocks until exit or `TimeoutStartSec`) | 200 with `{invocation_id}`; the seed's result reaches the agent as an exit record (§6.5), not in this response |
| `POST /stop?host=H&role=run\|seed\|sidecar` | `systemctl stop <unit>` (blocking; also cancels a pending start job) | 204 |
| `POST /reset?host=H&role=…` | `systemctl reset-failed <unit>`, tolerating "not loaded" | 204 |
| `GET /ready` | nothing | 204 once the probe verdict (§8.5) is `ready`; 503 with the verdict otherwise |

There is deliberately **no `reset-failed` inside `/start`**: `ResetFailedUnit`
refuses a unit that is not loaded, and a template instance that has never
started is not loaded, so the first wake of every host would fail (codex
R2-3). `systemctl start` on a `failed` unit already clears the failed
state; `/reset` exists for the sweeper's housekeeping only.

Validation, in order: token; `host` must satisfy `provision.ValidHostShape`
(`provision.go:262`); `role` must be one of the three literals; the
memory value must parse as a `Limit` the agent already knows how to
produce (`internal/cgroup`, `TierDefault`/`TierChildren`). Anything else
is a 400 with no systemctl call. The unit name is
`"carlos-instance" + suffix + "@" + escape(host) + ".service"` and the
slice name `"carlos-instances-" + escape(host) + ".slice"`, built from
the validated pieces, never from the request string.

What this grants the agent: start, stop, reset and tier control of units
named `carlos-instance*@<host>` and their host slice. That is exactly
what it has today over its own children. It grants nothing else, and a
host that does not exist is a unit whose bind source does not exist,
which fails at namespace setup and starts nothing.

`systemctl set-property --runtime` on a slice or on an instance of an
installed template that has never been started loads the unit first and
writes a runtime drop-in the following `start` honours
(`SetUnitProperties` in `src/core/dbus-manager.c`; confirmed by codex
R1-1). The plan's first task exercises it on a dev box for a slice that
does not yet exist.

Every call the agent makes to this service carries a deadline
(`controlTimeout`, 30s; a blocking `start` that exceeds it is answered
by a `stop` and reported as a failed wake), because §6.7 puts one such
call on a path that must never stall the activator.

### 5.4 The choice put to codex, and the ruling

The other way to let uid `carlos` start these units is polkit: a rules
file granting `org.freedesktop.systemd1.manage-units` to `carlos` when
the unit name matches `carlos-instance*@*.service`. Codex R1-1 confirmed
that polkit can express the unit and verb restrictions (systemd passes
`unit` and `verb`, including `set-property` and `reset-failed`, under
that one action; the draft's claim that properties need a separate
action was wrong), and also that it cannot constrain property values,
that a uid-only grant is reachable by every tenant through the system
bus, and that a wildcard on names also authorises transient units.

Codex's advisement, concurring with the draft's: **the control service,
provided it authenticates the request and not the socket's uid.** The
reason is the proxy attack in §1.3: the edge dials `rt.Socket` as uid
`carlos` in its own namespace, so before §3.2 an instance could point its
own socket path at the control socket and have the edge deliver an
attacker-written `POST /stop?host=<sibling>` with a perfectly authorised
peer uid. A peer-uid check cannot tell that request from the agent's
own. `nosymfollow` removes the redirection; the token removes the class:
a request is the agent's only if it carries the token, and the token is
readable only from `/run/carlos/instance-control.token`, root-written at
service start, `0600 carlos:carlos`, at a path no instance namespace
contains and the edge never serves. The agent reads it once at start and
on 401. A tenant that could learn it would already have to be reading
arbitrary agent-readable files, which is the property §3.2 denies.

Ruled, 2026-09-11: control service with bearer token; polkit is not
installed and not relied on.

---

## 6. The activator on units

`internal/activator/activator.go` changes in exactly one place, the
sidecar restart in `sweepOnce` (§6.7, codex R2-6). `doWake`
(`activator.go:772`), `stop` (`:962-1047`), `Bounce` (`:946-956`) and the
`Proc`/`Rep` seams (`:194-207`) keep their contracts. `Exited()` stays a
non-blocking read of a flag (R1-4); everything that talks to systemd
runs in the proc's own goroutine or in the sidecar-start goroutine. The
rest of the change is inside `ExecBackend`, which keeps its current
`childProc` path for flat hosts for this one release (§8.1) and adds the
unit path for nested hosts.

### 6.1 Preparing a role, and `Start`

One helper, `prepare(rt, role)`, runs before **any** role starts, seed
included (R1-5, R2-12):

1. Ensure `InstanceDir` and `InstanceRunDir` exist (0700 and 2750 as in
   §3.1), and `/run/carlos/logs`.
2. `EnsureAdminToken(InstanceDir/<host>.env)` for `run` **and** `seed`
   (a seed is the first thing a fresh instance runs and must see the
   token the instance will, `backend_exec.go:346-352`); `instanceEnv`
   for both, reading the two files from `InstanceDir` through
   `instancefs`, with the seed's removal of the control-channel variables
   as today. For `run` only: bind the control listener at
   `rt.Socket + ".control"` (unchanged, `edge.ListenControl`) and clear
   any stale `app.sock` (nothing is running: the unit is not active, or
   we would not be here).
3. Bind the role's log listener at `LogSocket(host, role)` (§6.4).
4. Write `launch.<role>.json` (§6.2).

`Start` is then: `prepare(rt, "run")`; `POST /start` with the route's
tier; `waitHealthyCtx(ctx, rt.Socket, spawnHealthTimeout)` (unchanged);
the `0660` normalisation of `app.sock` (unchanged); on failure
`POST /stop`, wait for the proc's `done`, and clean up, exactly as the
current failure path stops the child; return a `unitProc` carrying the
invocation id.

### 6.2 The trampoline and `launch.<role>.json`

```json
{
  "schema": 1,
  "argv": ["/opt/carlos/live/<host>", "--socket", "/run/carlos/instances/<host>/app.sock", "--db", "/data/instances/<host>/<host>.db"],
  "env":  ["PATH=...", "CARLOS_ADMIN_TOKEN=...", "CARLOS_CONTROL_SOCKET=...", "..."]
}
```

`carlos instance-exec <role> <host>` runs as `ExecStart`, inside the
namespace, as `carlos`. It reads `/data/instances/<host>/launch.<role>.json`
through `instancefs`, refuses a schema it does not know, refuses an
`argv[0]` that is not `/opt/carlos/live/<host>` (defence in depth: the
file is agent-written; the check is one line), and calls
`syscall.Exec(argv[0], argv, env)`. It never parses env syntax: the
agent's `childEnv` (`backend_exec.go:802-814`) composes the list exactly
as it does today, including the agent-owned removal of tenant-supplied
`CARLOS_CONTROL_SOCKET` / `CARLOS_PURGE` (`backend_exec.go:636-660`), and
the trampoline passes it through.

**One entry per key, last value wins** (R1-16). `os/exec` deduplicates
`cmd.Env` in favour of the last occurrence; `syscall.Exec` passes
duplicates through and a Go child keeps the first. `childEnv` therefore
gains the deduplication itself (a map keyed on the name, insertion order
preserved), and the test asserts the effective value *inside* an
executed stub, not the JSON array.

What the current `exec.Command` path does that the trampoline must
reproduce, and how: working directory (none is set today, and none is
set; the app starts in `/`), inherited fds (none beyond stdio today;
`syscall.Exec` inherits whatever the trampoline holds, which is stdio
only), `WaitDelay` (replaced by `TimeoutStopSec`, §6.4), `Pdeathsig`
(replaced by `BindsTo=` plus the startup sweep, §6.7),
`oom_score_adj` (`OOMScoreAdjust=`), the cgroup placement (`Slice=`).

Why not `EnvironmentFile=`: systemd's parser and the agent's
`parseEnvBytes` differ on quoting and continuation, and the agent-owned
variables would then have to be written into a file the tenant's
`<host>.env` overlay must not win over. One composer, one format, one
test.

The launch file is written fresh before every start, `O_EXCL` temp plus
rename (§3.2), and holds the same material the child could already read
from `/proc/self/environ`. It is inside the instance's own directory,
visible to that instance and the agent, nobody else. An instance can
rewrite its own launch file while it runs; the next start reads it again
through `instancefs`, refuses any `argv[0]` but its own live link, and
executes only what a tenant could execute anyway: its own binary with an
argv and env it chose. That is not a privilege, and the agent never
reads the file (§3.3).

Seed: `launch.seed.json` carries the argv from `rt.Seed`
(`backend_exec.go:332-338`) with the DB path substituted as today; `POST /seed`
blocks up to `TimeoutStartSec`; the seed's exit status arrives as its
exit record (§6.5); a non-zero status, a timeout or a cancelled `ctx`
runs `POST /stop?role=seed`, waits for the seed proc's `done`, and only
then runs the same cleanup as today (`backend_exec.go:438`), so the
lease is never released (`activator.go:824-828`) while a seed can still
write (R1-5).

Sidecar: `launch.sidecar.json` carries `[live/<host>, "sidecar", "run"]`
and the sidecar env from `<host>-sidecar.env` only, as today
(`backend_exec.go:885-911`); `POST /start?role=sidecar`.

### 6.3 `unitProc`

```go
type unitProc struct {
    host, role  string
    invocation  string                 // from the start response
    ctl         *edge.ControlListener  // run only; as childProc.ctl today
    logs        *logListener           // §6.4
    exited      atomic.Bool
    done        chan struct{}
}
func (p *unitProc) Stop(ctx context.Context) error   // POST /stop, then wait for done or ctx
func (p *unitProc) Exited() bool                     // p.exited.Load()
```

The control listener's close ordering (`backend_exec.go:992-1009`: signal
first, close the listener only after the process is gone) is preserved:
`Stop` posts the stop, waits for `done`, then closes `ctl` and `logs`.
`done` closes only on proven termination (§6.5), never on log EOF.

### 6.4 Logs

Today `teeStd` (`backend_exec.go:123-137`) pipes the child's stdout and
stderr through the agent: straight to the agent's own stdout (journald)
and, with `Logs` set, line-wise into `Logs.App` for `carlos logs`, capped
at `execLogLineMax`, with `WaitDelay` bounding a grandchild that holds
the pipe.

Each role's unit connects its stdout and stderr to that role's socket in
`/run/carlos/logs` (`StandardOutput=file:` on an `AF_UNIX` path; R1-2,
R1-6). The agent's `logListener` for a role accepts one connection per
start (the unit connects exactly once, at exec; a second connection
during the same invocation is closed and logged, and can only come from
PID 1 since no tenant mount contains the path), and feeds it to the same
`applog.NewLineWriter` and the same `io.MultiWriter` to the agent's
stdout. Same bytes, same cap, same sink, same `carlos logs`, and the
instance and its sidecar no longer contend for one connection. The
listener is bound in `prepare` before the start request, so PID 1's
connect cannot race it.

Grandchildren: a process the app forked that outlives it keeps the
socket open, as it keeps the pipe open today. `KillMode=mixed` plus
`TimeoutStopSec=20` kills it on stop; on a crash the unit's cgroup empties
when systemd reaps it. EOF on the log connection ends **log collection
for that invocation**; it does not mean the process is gone (R1-4).

### 6.5 Exit observation (codex R1-4, R2-4, R2-5)

`childProc` learns of exit from `cmd.Wait()` (`backend_exec.go:722-736`),
which is process death. A unit proc needs the same certainty, attributed
to the right invocation, and it must not depend on systemd keeping an
inactive unit loaded: systemd garbage-collects an unreferenced inactive
unit and its `ExecMainStatus` with it, so a `show` after a quick clean
exit can find nothing to show (R2-4). So the record is written by the
unit itself, on the way out:

**`carlos instance-exit <role> <host>`** runs as `ExecStopPost=+` (root,
outside the namespace, §4.1). It writes
`/run/carlos/exits/<host>.<role>.<INVOCATION_ID>.json` with `O_EXCL`
(`0640 root:carlos`), containing `{invocation, result, code, status, at}`
from `$INVOCATION_ID`, `$SERVICE_RESULT`, `$EXIT_CODE`, `$EXIT_STATUS`.
It runs whether the service exited, was stopped, timed out or was
OOM-killed, and it runs after the invocation's processes have been
signalled and reaped by systemd's stop sequence. The directory is
root-owned and outside every tenant mount, so nothing but this command
writes there.

Each `unitProc` runs one goroutine that watches that directory with
inotify (`IN_CLOSE_WRITE`/`IN_MOVED_TO` on the file for its invocation)
and, as fallback, polls every 2s. A record alone is not termination: a
service enters `failed` after its final `SIGKILL` timeout **with processes
still present** if one is unkillable (`src/core/service.c:4020-4022`),
and the lease must not be released over a writer (R2-5). So the
goroutine, on seeing the record (or on the fallback finding the unit
`inactive`/`failed` with an empty or absent `InvocationID`, which is a
unit already unloaded), then requires **cgroup emptiness**: the unit's
cgroup directory under the host slice is absent, or its `cgroup.events`
says `populated 0`. Only then does it emit the member-facing event line
with today's wording (`instance exited: ...` with the status or signal
from the record, or `instance exited (exit 0)`; `instance exited (status
unknown: no exit record)` in the unloaded-without-record case), set
`exited`, and close `done`. A populated cgroup after a record is logged
every 2s as `instance <host>: processes remain after SIGKILL; not
releasing`, and `done` stays open; that is a box-level incident, not a
lease release.

A record whose invocation is not this proc's (someone restarted the
unit outside the activator, which `Restart=no` does not forbid) is
logged as `unit restarted outside the activator`, the proc's own
invocation is treated as gone (terminal, status unknown), and the
sweeper's stand-down then `POST /stop`s whatever is running; the agent
owns these units and any other invocation is an anomaly to end, not to
adopt.

The agent removes a record once it has consumed it; on start it removes
every record older than its own start, since no proc can be waiting on
them. `sweepOnce`'s existing dead-child check (`activator.go:1105-1122`)
sees a flag, never a blocking call.

`Restart=no` in the template is what makes this sound: systemd never
restarts the unit behind the activator's back; a failed unit stays
`failed` until the agent's next `start`, which clears it.

### 6.6 cgroups, tiers and the sampler (codex R1-8, R1-9, R2-13)

`internal/cgroup` today: `Manager.Start` (`cgroup.go:242-285`) clones the
child into `carlos-exec@<host>` under the edge unit's delegated subtree,
writes `memory.max`/`memory.high`/`memory.swap.max` from the tier and
`memory.oom.group=1`, and the sampler reads the subtree as a scan root
(exec-child accounting design §4). `CleanupHost` (`:398-403`) removes the
directory.

Under units, systemd owns the cgroup. So:

- **Tier** travels in `POST /start` / `POST /seed` and lands on the host
  slice as the three properties of §4.3 plus the `memory.oom.group`
  write. The `Tier func(registry.Route) cgroup.Limit` seam and its box
  wiring (`stagedManifestOfLiveVersion`) are unchanged; only the consumer
  changes. The agent logs `instance: <host>: memory.max=…` on every start
  as it does today. Seed, instance and sidecar share the one cap.
- **Per-host sampling** gains
  `/sys/fs/cgroup/carlos.slice/carlos-instances.slice/` as a scan root
  and reads each `carlos-instances-<esc>.slice/memory.current` (the
  slice's charge is the family's total, so no per-role summation is
  needed). It **publishes under the existing key**
  `activator.ExecName(host)` (`carlos-exec@<host>`), because that is the
  key `internal/console/metricsview.go:728-762` recognises and everything
  else is discarded at the app boundary there. Flat hosts, for this one
  release, are still sampled from the delegated subtree as today; the
  two roots never both hold a given host.
- **The edge's own reading.** Platform-unit discovery scans
  `/sys/fs/cgroup/system.slice` (`internal/host/metrics_probes.go:49`),
  where `carlos-edge.service` no longer lives once it moves into
  `carlos.slice`, and the accounting design defines the edge's reading
  as the hierarchical total including its children. So discovery adds
  `/sys/fs/cgroup/carlos.slice` as a root for the edge unit, and the
  value published under `carlos-edge.service` becomes **`carlos.slice`'s
  `memory.current`**: the agent plus every instance, which is what the
  key has always meant (R2-13). The edge unit's own leaf is published
  additionally under `carlos-edge.service/self` for the box view; the
  platform graph is continuous across the roll.
- **`Manager.Start`, `CleanupHost`, the clone3 path and the delegation
  dance** stay in use for flat hosts during this release and are deleted
  with the flat path in the next (§8.6). **`Delegate=` on the edge
  unit** goes with them.

### 6.7 Agent start and restart; the sidecar restart (codex R1-7, R2-6)

Today an agent restart kills every child (`Pdeathsig`, the cgroup tree
dies with the unit). `BindsTo=carlos-edge.service` reproduces the stop
half of that for a `systemctl restart carlos-edge` and does not propagate
the start. For a crash, or a stop that did not propagate, the agent on
start, before anything else:

1. `systemctl list-units --all --plain --no-legend 'carlos-instance*@*' 'carlos-instances-*.slice'`
   and `systemctl list-jobs` (both unprivileged);
2. `POST /stop` for every unit that is not `inactive`, whatever its
   role, and for every unit with a pending or running job (`stop` cancels
   a queued start);
3. wait for each to reach `inactive`/`failed` **and** for its cgroup to
   be empty (§6.5's rule), then remove stale exit records.

Every instance is therefore asleep, and no job is queued, when the
activator's state machine begins, which is the invariant the activator
holds today. Adopting a running unit instead (re-acquiring its lease,
re-attaching replication) is a later improvement with its own review; it
is not needed for correctness.

**The one change in `activator.go`.** `sweepOnce` restarts a dead
sidecar by calling `StartSidecar` under `a.mu`
(`activator.go:1165-1200`), justified there by "an exec is quick". A
unit start is an HTTP call and a `systemctl start`, and a stall there
would hold every other host's wake and stop. So the sidecar restart
becomes: under `a.mu`, mark `e.sidecarStarting = true`, capture the
entry's wake generation, and schedule the backoff exactly as now; then
in a goroutine, `StartSidecar` with `controlTimeout`; then re-take
`a.mu`, and if the entry is still awake with the same generation,
install the proc as today, otherwise `Stop` it. The lock still makes a
restart impossible to race with a stop, because the install step checks
the state under the same lock the stop flips it under, and a stop that
arrives during the start finds `sidecarStarting` and waits for the
install step to see it. One test drives a stalled sidecar start while
another host wakes and stops.

### 6.8 What does not change

`Acquire`, `Restore` (including the `.corrupt` quarantine and
`PurgeLocalDBArtifacts`, all keyed off `dbPath`), `lease.Replicate` (the
meta dir is derived from `dbPath`, `lease.go:286`, so it lands inside the
instance directory), `NextDue`, the schedule runner's token read, the
control socket's purge and schedule mounts, `Bounce`, the sweeper's
hibernation policy, residence moves (`movespass.go`, once it reads the
DB path from the row and honours the layout journal, §8.2 and §9),
`carlos restart` in all three scopes, `X-Carlos-Version`, the caps pass,
config-ack. All of these see a path change and nothing else.

---

## 7. Config delivery

`SyncExec` (`internal/appconfig/syncexec.go`) writes a nested exec
route's bundle to `InstanceDir/<host>.config.env` instead of
`<DataDir>/<host>.config.env`, through the `O_EXCL`-temp-and-rename
helper of §3.2 rather than `os.WriteFile` on a predictable `.tmp` name
(`syncexec.go:921-926`; R1-3), and a flat route's exactly as today. Its
ownership rule ("sync owns `*.config.env` outright, never touches
`<host>.env` or `<host>-sidecar.env`", `syncexec.go:1-31`) is unchanged
and, for a nested host, trivially true per directory. `reapConfigEnv`
(`:977-1024`) walks `<DataDir>/instances/*/` for nested routes as well as
the flat `DataDir` for flat and addr routes, and the bounce-on-change
path is unchanged (the agent bounces the entry; the next wake reads the
new file).

**Opted-in TCP-addr routes stay flat.** Their file is read by the app's
own supervisor at `/data/<host>.config.env` (titogo's
`EnvironmentFile=-/data/%i.config.env`), and moving it would break every
such drop-in. Isolated instances cannot see it any more, which is the
read #127 opens with. #127's request, root-rendered delivery into
`/etc/carlos/apps` for addr routes so that the file is not readable by
the agent either, is a separate, smaller change and stays open (§11).

`reapConfigEnv`'s host-`x.config` ambiguity guard and `SyncExec`'s
collision refusal (`syncexec.go:389-395`) stay for the flat directory,
where they still apply, and the migration's ownership preflight (§8.2)
is derived from the same rule.

---

## 8. Two layouts, one release, and the verb that moves between them

### 8.1 Why nothing moves on upgrade (codex R2-9)

`carlos system apply` is run by the **installed** binary: it stages the
candidate, restarts the edge, gates it, and on a failed gate restores the
previous files and restarts the edge again (`systemapply.go:360-372,
738-748`); `carlos-system-recover.service` runs `carlos.prev` when a
journal exists (`units/carlos-system-recover.service:17`); and a channel
rollback from the console (`system.go:466`) is an ordinary downgrade
install. In every one of those paths the code that runs after the
downgrade is the *old* binary, which knows one layout. A migration that
ran on the new agent's first start would therefore leave every failed
first roll on a layout the recovering binary cannot serve. So:

**This release changes nothing about a host on upgrade.** Its exec
backend classifies each activator-managed route on every `Start`:

| Row | Classification | Spawn path |
|---|---|---|
| `DBPath == FlatDBPath`, `Socket == FlatSocket` | `flat` | today's `childProc`, unchanged, unisolated |
| `DBPath == DefaultDBPath` (nested), `Socket == DefaultSocket` (nested) | `nested` | `unitProc` (§6) |
| a journal exists in `/data/layout/<host>.json` | `fenced` | refuses to wake; reason from the journal |
| anything else | `custom` | today's `childProc`; reported for the operator (§8.3) |

A fleet rolled to this release behaves byte-for-byte as before until an
operator runs the verb. A rollback before the verb is a rollback of
nothing. The classification is published per route in the status
snapshot (§8.4) and is what every other consumer keys on.

### 8.2 `carlos system layout migrate` and `revert` (codex R1-11, R1-12, R2-1, R2-7, R2-8)

The verb has the shape of `carlos restart` (#113): the console writes
`control/layout.json` (`{id, requested_at, direction: nested|flat, scope}`,
an append log like `restart-scope.json`), bumps the serial, and every box
in scope acts on the serial move; boxes remember the last id they acted
on. An old box never reads the object; an old console answers 404. Scope
is the fleet, or `--box <label>` for one box, which is how a fleet
migrates one box at a time with the console showing each box's rows
turning `nested`.

On a box, the layout pass runs in the agent (uid `carlos`, no root
needed) and, per host in scope, in this order:

1. **Eligibility is the activator's own predicate.** `Kind == "instance"`,
   `Hibernate`, `Backing == ""`, `Tunnel == ""`, `Socket != ""`
   (`activator.go:1379-1384`, `edge.go:630-638`). An unflagged instance
   route with a socket is an externally supervised process (titogo's
   router family is the live example); its files and rows are **not
   touched**, it is not isolated by this change, and status reports it
   `external`. Only a `flat` row migrates; only a `nested` row reverts;
   `custom` and `fenced` rows are reported and skipped.
2. **Quiesce.** The pass asks the activator to stop the host
   (`Bounce`-class stop with replication closed and the lease released,
   the same sequence `stop()` runs) and to refuse wakes for it until the
   pass is done. Nothing is writing.
3. **Plan, in memory, from the row and the host name only.** Sources and
   destinations for `<host>.db`, `-wal`, `-shm`, the litestream shadow
   dir, `<host>.env`, `<host>-sidecar.env`, `<host>.config.env`,
   `<host>.db.corrupt`, computed by the §3.1 helpers. Nothing is read
   from the instance directory to build the plan (§3.3).
4. **Ownership preflight** (R2-8). For every flat source name, compute
   every route on the box that could own that name under the flat
   rules: `<host>.config.env` is `host`'s sync-owned bundle **unless** a
   route `<host>.config` exists, in which case it is that route's
   instance env and is not moved with `host` (this is `SyncExec`'s own
   collision rule, `syncexec.go:389-395`). Reverting into a flat
   directory applies the same table in reverse: a name that would land
   on another route's file is a refusal, never an overwrite. A plan with
   any ambiguous name is refused for that host with the two owners
   named.
5. **Destination check.** A destination that already exists is a
   refusal (`two databases (flat and nested); refusing to choose`),
   never a choice. Recorded in status; an operator resolves it on the
   box, which is the one box-local step this design keeps, for a state
   it never creates itself.
6. **Journal.** Write `/data/layout/<host>.json` (`O_EXCL`), outside
   every tenant mount: `{host, direction, from: {db, socket}, to: {db,
   socket}, artifacts: [{name, present}], phase: "files"}`. Presence is
   recorded so recovery knows an absent optional artifact (a sidecar
   env, a quarantine) was absent, not lost (R2-7). From this moment the
   host is `fenced`: `Start`, `Seed`, `Restore`, the residence-move pass,
   `SyncExec`'s writer and the litestream generator all refuse it, with
   the journal's contents as the reason. The `MoveCutting` path in
   `movespass.go:285-305`, which would otherwise treat an absent DB as
   "nothing to checkpoint" and complete a flip, is the case the fence
   exists for (R1-12).
7. **Files.** `os.Rename` each artifact recorded present. Same
   filesystem, same owner, atomic per file, no root. Then journal
   `phase: "row"`.
8. **Row.** `registry.SetInstancePaths(host, from.db, from.socket,
   to.db, to.socket)`: one transaction, compare-and-swap on both columns,
   a new sibling of `SetDBPath` (`registry.go:1057-1075`). Then journal
   `phase: "done"`.
9. Remove the journal; log `layout: <host>: flat → nested` (or the
   reverse); release the host to the activator. The edge picks the new
   `Socket` up on its next registry poll (`edge.go:449-451`, ~2s).

**Recovery is the journal, and it is exact** (R2-7). On agent start and
at the top of every layout pass, for each journal:

- `phase: files`: for each artifact recorded present: at destination →
  done; at source → rename; at neither → error, fence stays, status
  says which file. Artifacts recorded absent are skipped. Then continue
  from step 7's end.
- `phase: row`: if the row already equals `to` → the CAS committed
  before the crash; continue. If it equals `from` → CAS now. Anything
  else → error, fence stays, both values in status.
- `phase: done`: remove the journal.

A second clean agent start finds `nested` rows and no journals and does
nothing (the classification table runs before any legacy-default test).
A forged journal-shaped file inside an instance directory is not a
journal: the pass reads `/data/layout` only.

**Revert** is the same pass with `direction: flat`, the same journal,
the same fence, the same preflight in reverse. It exists so that a fleet
can be taken back to a layout the previous release serves **before**
that release is installed: the operator's rollback order is `layout
revert` (this release, verified `flat` in status) then `system rollback`.
A `system rollback` or a failed-gate rollback that happens while hosts
are `nested` lands the old binary on rows it honours (`rt.DBPath`,
`rt.Socket`; `backend_exec.go:220-225, 557-562`) but on a run directory
it never creates, so those hosts fail to bind their socket, loudly and
losslessly, until the new binary is back or the revert has run from it.
No data is ever in two places: the fence and the destination check see
to that.

### 8.3 `custom` rows

A row whose `DBPath` or `Socket` is neither the flat nor the nested
default was set by hand (`carlos add --db`; note `carlos route` has no
`--db` flag, `cli.go:469-475`, so it was set at add time). The pass does
not guess: the row is reported `custom` in status with both values, and
the host keeps running on today's flat path. `carlos add` on the box,
re-adding the route with the flat defaults, is the repair, and it is
box-local because the row was made box-locally; a console-provisioned
row (`reconcile.go:300-301`) is never `custom`.

### 8.4 Status, through the API (codex R1-18)

`internal/status/snapshot.go` gains a per-route `layout` field with one
of `flat`, `nested`, `fenced` (with the journal's phase and reason),
`custom` (with both values), `external`. `carlos status`, `carlos
instances --layout` and the console's instance page render it; a box
that predates the field shows `unknown (box predates layout reporting)`.
It is the pre-roll inventory (every row `flat` or `custom` before the
verb), the progress view during a migration, the member-visible proof
that an instance is isolated (`nested`), and the reason a `fenced` host
does not wake. `docs/site/cli.md` names the new verbs and flags (the
docsite gate fails otherwise).

### 8.5 Gate: no isolation, no nested tenants (codex R1-15, R2-14)

A box that cannot establish the namespace **does not start nested
tenants**. There is no fallback unit, no "proceed without
`PrivatePIDs=`". Running the fleet with the same-uid `/proc/<pid>/root`
traversal open is the defect, not a degraded mode.

The gate is observed behaviour, not a version string. At start, and on
`daemon-reload`, the control service (root) runs
`carlos-instance-probe.service`, a oneshot with the exact namespace and
`IPAddressDeny=` block of §4.1 whose `ExecStart` is `carlos
instance-probe`. From inside it asserts, and reports each as a separate
verdict line:

- `/data` and `/run/carlos` list nothing but the probe's own bound
  directories;
- `/proc` lists only itself, and its own pid is 1;
- `connect()` to `169.254.169.254:80` **and** to `[fd00:ec2::254]:80`
  fails with **`EPERM`** (the BPF filter's answer), while `connect()` to
  `127.0.0.1:1` fails with `ECONNREFUSED` (the network is live and the
  filter, not the network, said no). Any other errno on the metadata
  addresses, including a timeout, is `not enforced` (R2-14);
- a symlink it creates in its directory is refused with `ELOOP`;
- `/proc/self/mountinfo` shows `nosymfollow` on both bound directories.

The service records the verdict; `GET /ready` returns it; the agent
refuses every nested wake with the verdict's failing line until it is
204. The probe cannot pass while an instance would not be isolated,
because it runs under the same unit text (a test asserts the probe's
namespace block equals the templates'), and it fails only on a line
that names the property that is missing.

### 8.6 Rollout order

1. **Roll this release** to the dev fleet (`kass`, two boxes), boxes
   before console, with `update-platform-binary.sh` enabling the new
   units by name before it restarts the edge (§9). Every row stays
   `flat`; the probe verdict is `ready`; nothing else changes. Cold-boot
   one dev box and confirm both mounts, the control socket and the probe
   come up (R2-2).
2. **`carlos system layout migrate --box <dev box>`**, watch the rows
   turn `nested`, then the second box. The test that matters is from
   inside: the plan's verification task provisions a throwaway instance
   whose seed lists `/data` and `/run/carlos`, reads `/proc/1/status`,
   connects to both metadata addresses and to loopback, and plants and
   follows a symlink, and reads the results back through `carlos logs`.
   Run `layout revert` on one box and `migrate` again: both directions
   are exercised before the flagship sees either.
3. **Flagship**: roll the release region by region, console box last;
   then `layout migrate` one box at a time. The AU box has failed every
   gate since 2026-09-07 for an unrelated reason; do not read its failure
   as this change's.
4. **carlos-tito-ie**: Tito's operator rolls it from Tito's console once
   the flagship has run a day, then migrates. The seven flagged instances
   move; the router family (unflagged) is reported `external` and left
   alone. Reply on #126 with the build and the check list above.
5. **The next release** removes the flat spawn path, `FlatDBPath`,
   `FlatSocket`, the `custom`/`flat` classifications, the spawn half of
   `internal/cgroup` and `Delegate=` on the edge, and refuses to start on
   a box with a `flat` row.

**The roll script and the planner.** `update-platform-binary.sh:52-70`
(pinfra) enables units by name; it gains `carlos-instance-control.socket`,
both mount units and the probe, before it restarts the edge, and
`bootstrap.go`'s `systemctlPlan` (`:165-179`) starts `.socket` and
`.mount` units it enables, which it does not today (R1-14).
`ensureSystemUnits` (`systemunits.go:34-83`) checks the control socket
is *active*, not just enabled. An agent that finds the channel absent
refuses nested wakes with `instance control socket not listening`, which
is what a forgotten enable looks like from `carlos logs`; flat hosts are
unaffected, which is the point of the two-layout release.

---

## 9. Every consumer of the shape

The rule (AGENTS.md): the consumer list is everything that parses the
shape, not everything that calls the API. From the sweep of 2026-09-11,
extended by codex R1-9, R1-14, R1-17, R1-18, R2-8, R2-9, R2-10, R2-13:

**Path builders that move onto the helpers**

- `internal/provision/provision.go:1011-1012` — `DefaultSocket`, `DefaultDBPath` (the definitions), plus `InstanceDir`, `InstanceRunDir`, `LogSocket`, `FlatDBPath`, `FlatSocket`
- `internal/activator/backend_exec.go:160-162` `defaultDBPath` (deleted); `:350, 507, 579, 607, 786, 790` (`<host>.env`, `<host>.config.env`); `:865-868` (`<host>-sidecar.env`); `:744-750` (socket normalisation, unchanged); every nested read through `instancefs`; the classification of §8.1
- `internal/appconfig/syncexec.go:389-395, 465, 872, 921-926` (nested routes into the directory; flat and addr routes flat; `O_EXCL` temp); `:977-1024` `reapConfigEnv` walks both
- `internal/schedule/runner.go:461` and `internal/host/schedule_wiring.go:163` (admin token path, by classification)
- `internal/host/movespass.go:285-305` — rebuilds `<DataDir>/<host>.db` from the record; reads `rt.DBPath` from the row instead, and refuses a `fenced` host
- `cli.go:135-136` (`carlos add` default), `:157-159` (relative-path refusal becomes "must be under InstanceDir" for nested rows), the new `carlos instances --layout` and `carlos system layout migrate|revert`; `docs/site/cli.md` names them
- `internal/provision/reconcile.go:300-301` (`routeFor` mint) — new rows mint nested; `:461-464` and `:873-881` compare derived paths and log a `flat` row as drift for this one release (the message names the verb)

**Readers of `rt.Socket` (no change; the value changes per host)**

- `internal/edge/edge.go:536-538, 2000-2014` (dial, rebuilt on every `Reload`), `internal/activator/backend_exec.go:594, 738`, `internal/status/snapshot.go:487`, `internal/host/probes.go:273`, `internal/host/schedule_wiring.go:343-369`, `internal/schedule/runner.go:237-238`, `internal/appconfig/configack.go:168`, `internal/host/socket_advice.go:32-79` (its `/data/%s.config.env` string is for addr routes and stays), console display sites in `apiroutes.go`, `relayops.go`, `apirelay.go`

**The socket consumers group** (R2-10): `internal/host/bootstrap.go:41-62`
(`socketsGroup`, `tmpfilesConf` gains the lines of §3.2), the per-host
run directory mode in `prepare`, and the #103 test that dials a migrated
instance as an enrolled non-`carlos` uid

**Litestream and replication**

- `internal/lease/lease.go:286` — meta dir derived from `dbPath`; follows
- `internal/ops/litestream.go:354-388` — the box-wide generator **discovers by glob and filters by registry claim**; it does not append claimed paths (R1-17). The glob gains `instances/*/*.db`, or nested non-hibernating databases are never replicated. Hibernating rows stay excluded at `:420-421` as today; a `fenced` host is excluded. Pinned in `ops_test.go` for both coverage and the `skipped` report
- `carlos-litestream.service` runs as `carlos` with `ReadWritePaths=/data`: reads nested 0700 directories fine; ordered after `data-instances.mount`

**Metrics and status**

- `internal/host/metrics_probes.go:49` (discovery: the two new roots), `internal/host/metrics_loop.go:659` (the edge's published value becomes the slice total), `internal/console/metricsview.go:728-762` (the key allowlist: unchanged because the sampler publishes under `carlos-exec@<host>`)
- `internal/status/snapshot.go` gains the per-route `layout` field of §8.4; `carlos status` and the console instance page render it

**The updater and the control plane**

- `internal/host/systemapply.go:360-372, 738-748`, `carlos-system-recover.service`, `system.go:466`: unchanged, by design (§8.1); the layout verbs are a separate console door and bucket object (`control/layout.json`), a separate box pass, and a separate mark in `restart-marks.json`'s sibling `layout-marks.json`
- `internal/console`: the `POST /api/cli/system/layout` door (fleet-operator gate, fresh auth), `carlos system layout` in `system.go`

**Units and installers**

- `internal/host/units/` gains: three templates, two slices, two mounts, the probe, the control socket and service (§4, §5, §8.5); `carlos-edge.service` gains `Slice=`, `Requires=`/`After=` on the mounts, and drops its memory lines; `carlos-litestream.service` gains the `After=`
- `internal/host/bootstrap.go:61` (tmpfiles lines), `:116-122` `enabledUnits` (control socket, mounts, probe), `:165-179` `systemctlPlan` (starts `.socket`/`.mount`)
- `internal/host/systemunits.go:34-83` (active check on the socket)
- `update-platform-binary.sh:52-70` (pinfra): enables the new units by name before restarting the edge
- `harden-host.sh` (pinfra) writes hardening drop-ins for `$TENANT_UNITS`; the instance templates carry their own and must not be listed there

**Tests that pin the flat layout** (§10): `internal/activator/activator_test.go` (20 fixture sites), `backend_exec_test.go` (4), `admintoken_test.go` (8, path-agnostic), `internal/appconfig/syncexec_test.go` (50), `internal/ops/ops_test.go` (52), `internal/provision/reconcile_test.go` (20), `internal/host/movespass_test.go` (1), `schedule_wiring_test.go` (1), `schedule_token_fence_test.go` (2), root `e2e_test.go` (24), `instances_e2e_test.go`, `config_e2e_test.go`, `deploy_e2e_test.go`. For this release they keep passing on the flat path; each gains a nested twin.

**Not consumers**: the console never reads box paths (`internal/console`
has no `DBPath`/`DataDir` reader); `readDiskFrac` is whole-volume; the
sentinel `.path` units name fixed files under `/data`, never a host.

---

## 10. Tests

Unit level, all runnable in CI (no systemd needed):

- `internal/provision`: `InstanceDir`, the nested defaults, the flat
  helpers, `LogSocket`, the escape function against `systemd-escape`
  fixtures, `carlos add` refusal of a nested `--db` outside the directory.
- `instancefs`: refuses a symlink at every component, refuses `..`,
  `O_EXCL` temp plus rename, the mountinfo check.
- `internal/activator`: classification of the four row shapes; `prepare`
  mints the token for seed and run, writes `launch.<role>.json` with the
  deduplicated env and the exact argv (the existing env-composition tests
  move their assertion to the effective environment of an executed stub);
  the control client sends the tier and the token with a deadline, and
  retries once on 401 after re-reading the token; `unitProc.Stop` orders
  stop → done → close listeners; `Exited()` only after an exit record (or
  an unloaded unit) **and** an empty cgroup, never on log EOF, with a
  populated cgroup holding `done` open; a foreign invocation's record;
  the failed-health path posts `stop` and waits; seed timeout and
  cancellation stop-and-wait before cleanup; the startup sweep stops
  activating units, cancels jobs and waits for empty cgroups; the sidecar
  restart reserves under the lock and installs or stops after, with a
  stalled start while another host wakes and stops. The control channel
  is a seam (`Control interface { Start; Seed; Stop; Reset; Ready }`)
  with a fake, as `Systemctl` is today; the exit observer takes a fake
  records directory and a fake cgroup tree.
- `instance-exec`: reads the file through `instancefs`, refuses schema
  ≠ 1, refuses an `argv[0]` that is not the live link, execs.
- `instance-exit`: writes the record with `O_EXCL` from the four
  variables; refuses to overwrite.
- `instance-control`: 401 without the token; every 400 (bad host, bad
  role, bad limit); the unit and slice names it builds for a host with a
  dash; `set-property` (three properties) → `oom.group` write → `start`
  ordering with no `reset-failed`; `/reset` tolerating "not loaded";
  `/ready` from the probe verdict; with a fake `systemctl` runner and a
  fake cgroup tree.
- `instance-probe`: each verdict line, including `EPERM` versus
  `ECONNREFUSED` versus timeout on the metadata addresses, with a fake
  dialer.
- `logListener`: one connection per invocation, a second refused and
  logged, line cap, EOF ends collection without marking exit.
- Layout pass: eligibility by the activator's predicate (flagged only;
  external, tunnel, unit-backed untouched); quiesce before plan; the
  ownership preflight for `x`/`x.config` in both directions; destination
  collision refusal; the journal's phases and every crash boundary
  (before files, mid-files, after files, after CAS, before journal
  removal) recovered exactly, with absent optional artifacts; a CAS
  conflict keeps the fence; a second clean start does nothing; every
  fenced consumer (`Start`, `Seed`, `Restore`, moves pass, `SyncExec`,
  litestream generator) refuses a fenced host; a partial rename followed
  by a `MoveCutting` pass does not complete the flip; revert restores the
  flat layout byte for byte; a forged journal-shaped file and a forged
  launch file in an instance directory move nothing (§3.3).
- Units: a test over `unitsFS` asserts the three templates' and the
  probe's namespace, hardening and coupling blocks are identical, that
  `PrivatePIDs=yes`, `TemporaryFileSystem=/data:ro`,
  `IPAddressDeny=169.254.169.254/32`, `Restart=no`,
  `BindsTo=carlos-edge.service`, `Slice=carlos-instances-%i.slice`,
  `ExecStopPost=+` and the `%I` paths are present, that the seed carries
  `TimeoutStartSec=120`, that the control socket is `SocketMode=0600
  SocketUser=carlos`, that both mounts carry `nosymfollow` and
  `DefaultDependencies=no` with the ordering of §3.2, and that
  `carlos-edge.service` carries `Slice=carlos.slice` and no `MemoryMax=`;
  and, where `systemd-analyze` exists on the CI host, `systemd-analyze
  verify` over the rendered set.
- `internal/ops`: the nested glob, coverage of a nested non-hibernating
  row, the `skipped` report, the fence.
- `internal/host`: `systemctlPlan` starts sockets and mounts; the two
  sampler roots publish per-host under `carlos-exec@<host>` and the edge
  as the slice total, flat hosts still from the delegated subtree; the
  #103 consumer dial through the nested run directory.
- `internal/status`: the `layout` field for each of the five states and
  the pre-field box.
- `internal/console` and `system.go`: the layout door's gate and
  refusal order, the bucket object, the scope forms.

Box level, in the plan's verification task and in the rollout:

- Cold boot with the full unit set; `systemd-analyze verify`;
  `list-dependencies` shows the mounts before the edge.
- Probe verdict `ready`; a deliberately broken probe (a drop-in removing
  `IPAddressDeny=`) turns it `not enforced` and blocks nested wakes.
- Migrate one host; wake it; `systemctl status carlos-instance@<esc>`
  active in `carlos-instances-<esc>.slice` with the three memory
  properties and `memory.oom.group=1`; from inside via the throwaway
  instance's seed: `/data` and `/run/carlos` list one directory each,
  `/proc/1` is the app, both metadata addresses `EPERM`, loopback
  `ECONNREFUSED`, a planted symlink `ELOOP`; `carlos logs` shows all of
  it for both instance and sidecar at once; a quick-exiting seed's record
  arrives after the unit is unloaded; hibernate, unit gone, record
  consumed; `carlos restart` cycles it; `systemctl restart carlos-edge`
  stops it and does not start it; an enrolled `carlos-sockets` uid dials
  `app.sock` and cannot open the control socket; `carlos instances
  --layout` says `nested`; the console's memory graphs for the app and
  for the platform are continuous across the migration; revert, and the
  previous release serves the host again.

---

## 11. Out of scope, and follow-ups

- **Per-instance uids (option B).** The nested layout is its
  prerequisite; the namespace closes every path the discussion names
  without it. If a later finding needs a uid boundary, it lands on this
  layout with a root chown in the control service. Not in this change.
- **Externally supervised exec routes** (unflagged instance routes with
  a socket, §8.2 step 1): not isolated by this change; their supervisor
  owns their process. Whether the platform should offer them the same
  namespace is a discussion to open once this lands.
- **Unit-backed console instances.** Not needed for isolation, and a
  hibernation rewrite. Whether `backing=unit` hibernation works on the
  fleet today (`UnitBackend` runs `systemctl` unprivileged, §1.4) is its
  own discussion; the control channel of §5 is deliberately not widened
  to `carlos-app@` (R1-19).
- **#127**: root-rendered config for opted-in addr routes into
  `/etc/carlos/apps`. Smaller and independent; this change makes the file
  invisible to isolated instances but not to the agent.
- **Adopting running units on agent start** instead of stopping them
  (§6.7).
- **The next release** (§8.6 step 5): drop the flat path and the spawn
  half of `internal/cgroup`.
- **Discussion #1 (memory pressure)**: no new numbers here (§4.3); the
  slice shape makes a later change a unit-file edit, never a drop-in.

---

## 12. Approaches considered

1. **Console-provisioned instances become unit-backed** (#126 option 1).
   Rejected: `UnitBackend` has no restore, seed, replication, hibernate-
   from-replica, sidecar or move; `provision.Record` cannot express a
   backing and the reconciler refuses one. A rewrite of self-serve
   hibernation, and the always-awake design already said so.
2. **Per-instance uid from the agent** (#126 option 2 as written).
   Impossible without `CAP_SETUID` on the agent, which is root-equivalent
   for a compromised agent; and a uid alone does not hide a sibling's
   socket file or pid.
3. **Isolated exec: the agent's instance, systemd's namespace** (this
   spec). Keeps every activator invariant, needs one root channel, and
   migrates with a rename.

Within 3: trampoline over `EnvironmentFile=` (§6.2, one env composer);
three templates over one (§4.2, the instance is the host); the control
service with a token over polkit (§5.4, ruled with codex);
`nosymfollow` mounts over per-read symlink checks (§3.2, kernel-enforced
and race-free where a check-then-open is neither); an exit record from
`ExecStopPost=+` over polling unit state (§6.5, survives unit unload);
and an operator verb over an agent-start migration (§8.1, because the
updater's rollback runs the old binary).

---

## 13. Review log

- **Round 1** (codex, GPT-6, `CODEX-FINDINGS-ISOLATED-EXEC.md`, 19
  findings, verdict request changes). All accepted:
  R1-1 control service with token, `nosymfollow` (§3.2, §5.4);
  R1-2 log sockets outside tenant mounts, per role (§3.1, §6.4);
  R1-3 `nosymfollow` plus `instancefs` and `O_EXCL` temps (§3.2, §7);
  R1-4 exit from a record plus cgroup emptiness, never from EOF (§6.5);
  R1-5 seed timeout, stop verb, wait before cleanup (§4.2, §5.3, §6.2);
  R1-6 per-role log listeners (§6.4);
  R1-7 `BindsTo=` not `PartOf=`, sweep covers jobs (§4.1, §6.7);
  R1-8 per-host slice carries the tier and `memory.oom.group` for all three roles (§4.3, §6.6);
  R1-9 cgroup path under `carlos.slice`, key compatibility, `metrics_probes.go` (§6.6, §9);
  R1-10 one common wall in `carlos.slice`, no new numbers (§4.3);
  R1-11 eligibility is the activator's predicate (§8.2);
  R1-12 the journal fence and its consumers (§8.2);
  R1-13 explicit reverse migration; no "restore" claim (§8.2);
  R1-14 planner starts sockets and mounts; roll script; active check (§8.6);
  R1-15 no `PrivatePIDs=` fallback; behavioural gate and probe (§8.5);
  R1-16 env deduplication, effective-value test (§6.2);
  R1-17 nested glob is discovery, not reporting (§9);
  R1-18 `layout` status through the API and CLI, `docs/site/cli.md`; repair is `carlos add`, not a `--db` flag `carlos route` does not have (§8.3, §8.4);
  R1-19 `UnitBackend` claim removed (§1.4, §11).
- **Round 2** (codex, `CODEX-FINDINGS-ISOLATED-EXEC-R2.md`, 14 new
  findings, verdict request changes). All accepted:
  R2-1 journal outside tenant mounts, plan from row and host only, nothing in an instance directory is an instruction (§3.3, §8.2);
  R2-2 mounts with `DefaultDependencies=no` and explicit ordering, cold-boot verification, `systemd-analyze verify` in CI (§3.2);
  R2-3 no `reset-failed` in `/start` (§5.3);
  R2-4 exit record from `ExecStopPost=+`, survives unit unload; foreign invocation handling (§6.5);
  R2-5 cgroup emptiness required on every path before `done` (§6.5);
  R2-6 sidecar restart reserved under the lock, started outside it with a deadline (§5.3, §6.7);
  R2-7 journal records artifact presence and phase; committed-row recognition; classification before legacy test (§8.1, §8.2);
  R2-8 ownership preflight in both directions from `SyncExec`'s rule (§8.2);
  R2-9 two-layout release and operator verb; the updater's rollback lands on a layout the old binary serves (§8.1, §8.2, §8.6);
  R2-10 `carlos-sockets` traversal preserved on the run directories (§1.1, §3.1);
  R2-11 `MemorySwapMax` on the host slice (§4.3);
  R2-12 seed prepares the admin token and merged env (§6.1);
  R2-13 edge discovered in `carlos.slice`, published as the slice total (§6.6);
  R2-14 probe distinguishes `EPERM` from unreachable, tests both metadata addresses (§8.5).
