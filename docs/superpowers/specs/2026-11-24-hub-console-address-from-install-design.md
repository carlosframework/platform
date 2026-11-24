# The hub reaches the console through a socket root's install creates

Status: rev 3, approved by Paul 2026-11-24 (decisions in §12 and §14,
dispositions in §15). The implementation plan is
`docs/superpowers/plans/2026-11-24-hub-console-socket.md`. Branch
`console-addr-from-install`. Direction chosen by Paul on 2026-11-24: the
console install writes where the console is, and the hub reads it; trust
comes from root, never from records. The earlier `/proc` listener discovery
(branch `hub-operator-console`, 7a2569892) was rejected by Codex with two
P1s and is not revived here.

Review history: round 1 (`CODEX-FINDINGS-hub-console-address-from-install-R1.md`)
was NOT READY with three P1s against rev 1, which derived a TCP address from
the console unit's environment. Rev 2 drops the derivation. §11 maps every
round-1 finding to this revision. Round 2
(`CODEX-FINDINGS-hub-console-address-from-install-R2.md`) was NOT READY with
one P1 in the same fault family as round 1's P1-1, so review stopped under
AGENTS.md stopping rule 2. Paul chose the cut on 2026-11-24 (§14). Rev 3
applies it and round 2's P2s. The design review is closed.

## 1. The problem

A tunnel hub forwards fleet boxes' console calls (`POST
/api/fleet/replicas/…`, `/api/fleet/seeds/…`, `boxConsolePath`,
`internal/edge/replicaconsole.go:134-145`) to the local console, carrying
the boxes' fleet bearer tokens. `serveReplicaConsole`
(`replicaconsole.go:97-131`) finds the console in one of two ways:

1. `CARLOS_REPLICA_CONSOLE_ADDR`, read once at edge start in
   `enableTunnelsFromEnv` (`internal/edge/edge.go:5317-5324`) from the
   edge's `EnvironmentFile=-/etc/carlos/host.env`;
2. otherwise, a scan of the route table for the one accountless
   `console`/`console.service` route on a loopback upstream or socket.

On the flagship the console is app `console` in the ops account `bab`, so
(2) finds nothing and every call answers `503 replica-console-missing`
(`replicaconsole.go:128`). (1) would work, but the flagship hub's
`host.env` is hand-managed, `carlos system host-env` does not reach it, and
setting it means a session on the box (AGENTS.md, "Operate via API and
CLI").

Interim (2026-11-24, approved by Paul): the coordinator set
`CARLOS_REPLICA_CONSOLE_ADDR=127.0.0.1:8090` in the flagship hub's
`host.env`, marked temporary, and restarted `carlos-edge`. §9 removes it.

## 2. The design in one paragraph

On every box where `console.service` is installed, root's adopt pass keeps
one drop-in on that unit giving it a systemd runtime directory,
`/run/carlos-console`. systemd creates that directory when the console
starts, owned by the console's user, and deletes it when the console stops.
The console, when that directory exists and is its own, adds a second
listener: a unix socket at the compiled-in path
`/run/carlos-console/fleet.sock`, serving only the two box doors. The edge,
with no `CARLOS_REPLICA_CONSOLE_ADDR`, forwards box calls to that socket when
root's record says the console holds the directory alone and the socket
exists. No address is derived and no route record is read. The platform owns
every `carlos-` runtime-directory name, enforced in `internal/caps`.

## 3. The trust argument

The rule (`replicaconsole.go:16-26`): route records are not a tenancy
boundary, since a legacy direct-S3 fleet box can write them, so no record
field may choose, redirect or disable where the fleet tokens go.

- **Only root can create the directory.** `/run` is root's and mode 0755,
  so only root (here, systemd acting on root-owned unit configuration)
  creates `/run/carlos-console`. The one root writer that names it is the
  §4 drop-in, which root writes for the unit named `console.service` and no
  other. The one root writer that renders `RuntimeDirectory=` from app data
  is the capability renderer (`internal/caps/render.go:168-177`, an app's
  `runtime_dir`); validation now refuses every `carlos-` name there
  (§4a), and root's record is `exclusive` only when no capability drop-in
  on the box still claims `carlos-console` (§4). A record cannot create a
  unit, name a directive or change which unit is `console.service`.
- **Only the console's user can place the socket.** systemd creates the
  directory owned by the unit's `User=`, mode 0755 by default, so only that
  user or root can create, replace or remove `fleet.sock` in it.
- **It disappears with the console.** systemd removes the directory when the
  unit stops (no `RuntimeDirectoryPreserve`). A stopped console leaves no
  path for anyone to bind, so the edge's dial fails with no token sent.
  This closes the stop/rebind residual that a TCP address (the env var,
  and rev 1) cannot close (Codex, `hub-operator-console` round 1, finding 1).
- **No derivation.** The path is a constant compiled into both binaries.
  Nothing the console's environment, a config bundle, PAM or a manager
  default sets can move it (rev 1's P1-1 and P1-3).

**What "the console" means here.** The trust anchor is the unit root runs as
`console.service`: whatever it runs is the process that already serves the
console's public routes and checks every box's token (`fleetIdentityOK`).
How that binary got there is the release path's guarantee (release-key
pointers bound to account, app and channel, `verifyPointer`,
`internal/release/release.go:598`; pointer digests, #253; the console guard
on guarded boxes, `internal/hostfloor/floor.go:150-173`), unchanged by this
design. The hub cannot hold the console to a stricter standard than the
console's own users are held to, and this design adds no reliance on the
version store's pathnames (rev 1's P1-2, §11).

**`host.env`'s ownership.** On the flagship hub `/etc/carlos/host.env` is
`carlos:carlos` 0600, not root's as the edge unit's comment says. systemd
reads it as root, but `carlos` can write it, so the env var's trust is
"root or the edge's own user". That does not widen who sees the tokens,
because the `carlos` process is the edge that forwards them, but `host.env`
is not a root-only anchor. The socket path does not depend on it.

## 4. What root writes, when

A new step in root's adopt pass, `runAdoptUnderRootRelease`
(`internal/host/agent.go:5997`), beside the named-units step
(`agent.go:6181`): never fatal, on full and `-config-only` passes alike.

1. Read `console.service`: `systemctl show console.service -p
   Id,LoadState,ActiveState,RuntimeDirectory,RuntimeDirectoryMode,RuntimeDirectoryPreserve`.
2. **A pending reload first.** If the store holds a `reload-pending` marker
   (below), run `systemctl daemon-reload`; on success remove the marker,
   on failure keep it and stop here with `failed`.
3. `LoadState=loaded`: the drop-in
   `/etc/systemd/system/console.service.d/70-carlos-fleet-socket.conf` must
   hold exactly
   ```
   [Service]
   RuntimeDirectory=carlos-console
   ```
   It sets no mode and no preservation, so a runtime directory the unit
   already has keeps its own settings. If the bytes differ: write the
   `reload-pending` marker durably, then the drop-in (root:root 0644,
   `hostfloor.Durable`), then daemon-reload, then remove the marker. A
   failure anywhere leaves the marker, so the next pass reloads whatever
   the bytes are (round 2, P2-2). Nothing is restarted: the directory
   appears at the console's next start, its next deploy or any restart.
4. `LoadState=not-found`: remove the drop-in if present, under the same
   marker discipline.
5. **Exclusivity**, decided every pass from what is on the box:
   `exclusive` is true only when the drop-in is on disk and applied (no
   marker), the unit's effective `RuntimeDirectoryPreserve` is `no` and its
   `RuntimeDirectoryMode` is `0755`, no capability drop-in claims
   `carlos-console` (`caps.RuntimeDirClaimant`, the exported form of the
   existing `scanClaims`, `internal/caps/converge.go:775-812`), and, when
   the unit is not active, `/run/carlos-console` does not exist. Anything
   else is `exclusive: false` with the reason (round 2, P2-3).

It writes one record, `status.json`, in a public root store
`/var/lib/carlos-console-fleet` (`rootstate.Open(dir, true, true)`, root
0644, atomic), the named-units status convention
(`internal/host/namedunitsfetch.go:37`): `{"schema":1,"outcome":…,
"reason":…,"exclusive":…,"at":…}` with outcome `installed`, `unchanged`,
`removed`, `absent` or `failed`. The `reload-pending` marker lives in the
same store.

The guard's `90-host-floor.conf` replaces only `ExecStart` and is
unaffected.

## 4a. The reserved prefix (Paul, 2026-11-24)

The platform owns every `/run` directory whose name starts `carlos-` (today
`carlos-runsc` and `carlos-console`, beside the existing reserved
`carlos`). One function in `internal/caps`, `ReservedRuntimeDir(name)`,
decides it, and `ValidCapabilities` calls it, so ship, adopt, converge
(`converge.go:228`) and render (`render.go:152`) all refuse such a
`runtime_dir`. A capability drop-in already installed with such a name
stays as converge leaves any refused manifest, and §4's exclusivity check
sees it. A guard test fails when any non-test Go string literal or shipped
unit file in the repo spells `RuntimeDirectory` outside an allowlist: the
capability renderer (through `ValidCapabilities`), root's console step, and
the platform's own `carlos-runsc` units and transient unit
(`internal/demobuild/gvisor.go:146`).

## 5. The console's listener

In `cmd/console` serve (out of census scope), after the TCP listener:

- if `/run/carlos-console` exists, is a directory (not a symlink), is owned
  by the console's effective uid and is not group- or other-writable, remove
  any stale `fleet.sock`, listen on it, and `chmod` it 0666 (connecting is
  not the threat; impersonating is, and only the owner can place it);
- serve on it a handler that answers only `POST` on the two box doors
  (the same `boxConsolePath` rule the edge applies) and 404s everything else;
- if the directory is absent, log once and serve TCP only, as today.

The path is a constant in a small shared package both binaries import, so
they cannot drift.

## 6. How the edge forwards, and what wins

The order is **env > socket > the old route scan**:

1. `CARLOS_REPLICA_CONSOLE_ADDR` set: as today. Tito and self-hosters are
   unchanged.
2. Otherwise, on each box call, read root's record with
   `rootstate.OpenTrustedFile` and `rootstate.CheckPublicConfig` (root:root
   0644, at most 4 KB, unknown fields refused) and require `exclusive`;
   then `lstat` `/run/carlos-console` (a directory, not a symlink, not
   group- or other-writable) and `fleet.sock` (a socket).
   Present: forward through one cached reverse proxy whose transport dials
   that unix path, with the same rewrite, version header and 502 error
   handler as `newReplicaConsoleProxy`. The dial proves with
   `SO_PEERCRED` that the listening process runs as the console's recorded
   uid before anything is written, on every call (cut 3, §15). A failed
   dial (the console stopping between the check and the dial) is a 502 with
   no request written, which the box reads as the console unreachable.
3. Absent or failing the checks: today's route scan, restricted to
   loopback TCP console routes (never a socket route, §15), which on the
   flagship answers 503 as it does now.

The checks are one small file read and two `lstat`s per call, and need no
restart or watcher. The edge's sandbox allows it:
`RestrictAddressFamilies` includes `AF_UNIX`, and connecting to a socket on
the read-only view `ProtectSystem=strict` gives `/run` is permitted, since
the kernel's read-only check covers regular files, directories and symlinks
only (`sb_permission`, `fs/namei.c`). §9 step 2 confirms it on dev.

## 7. Fail-closed cases

| Case | Edge |
|---|---|
| No `console.service` on the box | no directory: route scan (today) |
| Drop-in written, console not yet restarted | no directory: route scan (today) |
| Console stopped, or mid-restart | directory gone: route scan, 503 on flagship |
| Directory present, socket not yet bound | no socket: route scan |
| Directory a symlink, writable by group or others, or socket not a socket | route scan, reason logged once |
| Console stops between check and dial | 502, nothing sent |
| Console moved to another box | directory gone on this box |
| Root's record missing, not root's, malformed, or `exclusive: false` | route scan (today), reason logged once |
| An app's capability drop-in still claims `carlos-console` | root records `exclusive: false`: route scan |

No case forwards a token to a path anyone but root or the console's user
could have placed, and no case produces a destination the edge would not
have used before this change other than the socket itself.

## 8. Visibility

The agent adds `console_fleet` to the heartbeat beside `named_units`
(`internal/status/snapshot.go:877-880`): root's record (§4: outcome,
reason, `exclusive`, when), and the edge's last box call as the edge's own
selection code saw it: the source it used (`env`, `socket`, `route-scan`),
the result (`ok`, or the status it answered), and when. No call since the
edge started reads as "no call yet", never as success (round 2, P2-6).

The system-status API projects it per box beside `named_units`
(`internal/console/apisystemupdate.go:1093-1100`), and `carlos system
status` prints it on every box that has a console, healthy or not, as one
suffix on the box's line: the source and the last call's result and age.
The UX pass and copy review come before the CLI is built (plan, Task 6).
To get a fresh call after a change, wait for any fleet box's next replica
or seeds report; boxes report every few minutes.

## 9. Rollout

1. Merge; it ships in the next release. Roll dev boxes, then the dev
   console, then flagship, per the README recipe. The box roll writes the
   drop-in; the console roll restarts the console, which creates the
   directory and binds the socket.
2. Dev hub: `carlos system status` shows the console suffix with source
   `socket` (dev has no env override) and a recent `ok` call.
3. Flagship hub: the same, with the edge source still `env` (the interim
   line wins).
4. Remove the interim `CARLOS_REPLICA_CONSOLE_ADDR` line from the flagship
   hub's `host.env` and restart `carlos-edge`, by the same Paul-approved
   route that added it. Confirm `carlos system status` shows source `socket`
   and a fresh `ok` call. This is the one operator step after the release.
6. The release after: delete the route scan (§12.3).
5. Update the comment at `replicaconsole.go:16-26`, the self-host docs (the
   env var stays the supported override) and the replica docs.

## 10. Tests and census

Caps: `ValidCapabilities` refuses `carlos-console` and every `carlos-`
name, through ship, adopt, converge and render; the guard test (§4a).
Root step: `loaded` writes once and reloads once; unchanged bytes neither
write nor reload; a reload failure leaves the marker and the next pass
reloads with the bytes unchanged; `not-found` removes; each `exclusive:
false` reason (pending marker, `Preserve`, mode, a capability claim, a
directory with the console inactive). Edge: the precedence; every §7 row,
against a real unix listener in a temp directory; a route row naming
another upstream has no effect while the socket is used; a dial failure
answers 502 without the request reaching anything; the last-call record.
Console: listens only when the directory is its own and safe, serves only
the two doors on the socket, keeps TCP. Heartbeat to API to CLI: the field
survives each hop, "no call yet" renders as such, and `TestCLIGolden`. The
shared constants are one package.

Census: the caps gate, the root step (`internal/host`), the edge
(`internal/edge`), the heartbeat field (`internal/status`) and the shared
constant package are in the root binary's scope. Root's new actions: a
`systemctl show` of one fixed unit, a scan of capability drop-ins, a
`lstat` of `/run/carlos-console`, a write and remove of one fixed drop-in
path and of a marker in its own store, daemon-reload. The edge's new reads:
root's record through the trusted open, and two `lstat`s of a fixed path.
Card and Codex census review on the branch, per AGENTS.md.

## 11. Round 1, finding by finding

- **P1-1** (root-rendered env files carry bucket data): resolved by removal.
  Nothing reads the console's environment.
- **P1-2** (version-store pathname is not provenance): declined as a finding
  against this design, which no longer reads the version store. The console
  binary's provenance is the release path's guarantee and is the same for
  the console's public routes (§3). The unguarded, no-digest staging path
  Codex cites is a release-path gap; it is recorded for the follow-up list,
  not fixed here.
- **P1-3** (environment derivation misses inputs): resolved by removal.
- **P2-4** (argv is not executable identity): no `ExecStart` check remains.
- **P2-5** (record observed before config changes it; staleness): the edge
  observes the live socket per call; root's drop-in is idempotent per pass.
- **P2-6** (remote verification incomplete): §8 specifies the heartbeat to
  API to CLI projection, shown for healthy boxes too, with the edge's actual
  source.

## 12. Decisions (Paul, 2026-11-24)

1. **The cut** (§14): reserve the `carlos-` runtime-directory prefix for the
   platform, enforced in one place in `internal/caps`, with a guard test.
2. **The shape:** the root-written drop-in plus the private socket counts
   as "the console install writes it".
3. **The route scan:** kept below the socket for one release, then deleted.

## 13. Not in this spec

A console unit named anything but `console.service`. Self-hosted consoles
keep the env var (they gain the socket only if they run root's adopt pass).
Moving the console's public routes off TCP.

## 14. Review stopped at round 2: Paul's choice

**The invariant.** Nothing an app, tenant, record or bucket object controls
may become where the hub sends fleet tokens, including through a value root
materializes on the app's behalf.

**Round 1, P1-1:** root-rendered environment files carry unsigned config
values, so a derived `CONSOLE_ADDR` followed bucket data. **Round 2, P1:**
the capability renderer writes `RuntimeDirectory=` straight from an app's
`runtime_dir` (`internal/caps/render.go:168-173`). Validation reserves
`carlos` but not `carlos-console` or any `carlos-` prefix
(`internal/caps/caps.go:87-95`, `351-357`), and the converge collision check
cannot see `console.service`'s drop-in. While the console's directory is
absent, a unit-backed app with a static user can claim `carlos-console`,
bind `fleet.sock`, and pass both of the edge's checks.

Per stopping rule 2, no third fix was written. The three cuts offered:

1. **Refuse the case up front.** The edge selects the socket only when root's
   record says `console.service` holds the `carlos-console` claim alone: root
   checks every loaded unit's effective `RuntimeDirectory=` each pass, and on
   any other claimant it reports the conflict through `carlos system status`
   and the edge stays on env or the route scan.
2. **Cut the feature.** Drop the socket and automatic discovery. Keep the
   env var as the only configured source, and close the original gap
   instead by bringing the flagship hub's `host.env` under `carlos system
   host-env` (parameters), so it is set from an operator's machine.
3. **State the invariant, enforce it in one place, guard-test it.** One
   function owns the platform's runtime-directory namespace: capability
   validation refuses any `runtime_dir` starting `carlos-`; converge refuses
   and reports an already-installed claim on it before the root step enables
   the console drop-in; a guard test fails if any code path renders
   `RuntimeDirectory=` without going through that function. Codex's
   recommendation, and mine: it is small and keeps the design.

**Chosen by Paul, 2026-11-24: cut 3**, as §4a. An already-installed claim is
not removed by converge (it leaves a refused manifest's drop-ins as they
are, `converge.go:228-231`); root's exclusivity check (§4 step 5) is where
it is refused.

Round 2's P2s are applied in rev 3 (§15).

## 15. Dispositions

| Round | Finding | Disposition |
|---|---|---|
| R1 | P1-1 root-rendered env files carry bucket data | Resolved in rev 2: nothing reads the console's environment |
| R1 | P1-2 version path is not provenance | Declined (§3, §11); R2 agreed the decline holds |
| R1 | P1-3 env derivation misses inputs | Resolved in rev 2: no derivation |
| R1 | P2-4 argv is not executable identity | Resolved in rev 2: no `ExecStart` check |
| R1 | P2-5 record observed before config changes | Resolved in rev 2: the edge observes per call |
| R1 | P2-6 remote verification incomplete | Partly in rev 2; finished in rev 3 (R2 P2-4 below) |
| R2 | P1 an app can claim `carlos-console` through `runtime_dir` | Stopping rule 2; Paul chose cut 3 (§14): §4a, plus `exclusive` in §4 |
| R2 | P2-2 failed reloads have no recovery | Applied: the `reload-pending` marker (§4 steps 2-4) |
| R2 | P2-3 preservation and mode not established | Applied: the drop-in sets neither; `exclusive` requires `Preserve=no` and mode 0755 (§4 step 5) |
| R2 | P2-4 rollout not verifiable remotely | Applied: last call's source, result and time; "no call yet"; API and CLI tests; UX pass before copy (§8) |
| Task 3 R1 | P1 a legacy app-owned directory certified exclusive | Root records the console's uid; the directory must be that uid's (§4, §6) |
| Task 3 R1 | P2-2, P2-3 marker; trusted drop-in read | Edge refuses a record while the marker stands; drop-in read through rootstate |
| Task 3 R2 | P1 systemd re-chowns a directory holding a foreign listener (same family as R1: socket identity) | Stopping rule 2. **Paul chose cut 3, 2026-11-24: check the peer.** One dial function, `dialConsoleFleet` (`internal/edge/replicaconsole.go`), proves with `SO_PEERCRED` that the listener's uid is root's recorded console uid before a byte is written; no connection reuse, so every call is proved; regression test with a foreign listener under a re-chowned directory (`replicaconsole_peer_rootrunner_linux_test.go`) |
| Task 3 R2 | P2-2 symlinked drop-in not repaired; P2-3 inactive-console directory check dropped; P2-4 numeric `User=` | Applied (`readConsoleFleetDropInAt`, `exclusive`, `consoleUnitUID`) |
| Task 3 R3 | P1-1 the kept route scan reaches the fleet socket around the peer check; P1-2 `SO_PEERCRED` is fixed at `listen()`, so a root console cannot be told from a listener that dropped privileges; P1-3 socket tests assume Linux | **Paul approved a fourth round, 2026-11-24, with these three fixes** (no fifth round): the route scan skips a socket route under `/run/carlos-console` and its socket dial refuses a listener bound there by the kernel's name for it (`newRouteScanSocketProxy`); root refuses `exclusive` for a console running as uid 0 (the flagship console runs as `carlos`); success tests Linux-only, refusal checks on other systems |
| Task 3 R4 | P1 a relative-bound foreign listener reached through a symlink passes the route scan's name check (same family) | **Paul chose cut 1, 2026-11-24, after round 4:** for its last release the route scan accepts only loopback TCP console routes, never a socket route. The leaking path is removed, not fixed, so there is no fifth round |
