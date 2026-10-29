# Review brief: config delivery for routes that name their own unit

You are GPT-6 reviewing a design spec independently of its author. Your
output is a findings report, not an edit. Do not modify any file.

## What to read

1. The spec under review:
   `docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md`.
2. The code it changes, in this worktree:
   `internal/appconfig/sync.go` (Sync, syncHost, reap, syncable,
   UnitConfigApps), `internal/appconfig/syncexec.go` (SyncExec,
   execRouteBase, execAddrCandidate, ExecConfigApps, resolveExecDelivery,
   RestartPending, AwaitingRestart, reapConfigEnv),
   `internal/appconfig/routefingerprint.go`, `internal/appconfig/
   sync_test.go`, `internal/appconfig/awaitingrestart_test.go`;
   `internal/host/agent.go` (makeRestartRoute near 2543, makeStartRoute
   near 2593, systemctlTryRestartUnit near 2637, rootRestartRoute near
   2684, genPollPass near 829, configSyncMarker near 888, RunAdopt near
   2860), `internal/host/restart.go`, `internal/host/units/
   carlos-config-sync.service`, `internal/host/units/carlos-adopt.service`,
   `internal/host/units/carlos-app@.service`; `internal/registry/
   registry.go` (Backing, Unit, ValidUnitName, SetUnit, SetBacking);
   `internal/release/adopt.go` (Adoptable near 816); `internal/console/
   apiconfig.go` (apiConfigRestart near 495); `appconfig_cli.go`
   (printRestartNotice near 94, the copy consts near 152); `cli.go` (the
   `route` verb near 470); `docs/site/cli.md`; `AGENTS.md`.
3. systemd's documented semantics for `EnvironmentFile=`, drop-in
   directories (`<unit>.d/*.conf`), `daemon-reload`, and `try-restart`.
   Check the spec's claims about precedence between `EnvironmentFile=`
   and `Environment=`, about who reads the file and with what privilege,
   and about where a drop-in directory is looked up for a unit that lives
   under `/usr/lib/systemd/system` rather than `/etc/systemd/system`.

## Rulings that are fixed

§8 records two rulings by the project owner. Do not re-argue them; report
a mechanism that fails to honour one.

1. The root pass owns a route that names its unit: it renders the env
   file, writes the `EnvironmentFile=` drop-in, daemon-reloads, and
   try-restarts on change. No box step is ever required.
2. Delivered-generation readback (the report's third ask) is deferred.

## What matters most

- **Ownership move (§3.1, §3.3).** Every predicate that decides which
  half delivers a route: find any path where a stamped route is still
  seen by the exec side, or where a route is seen by neither, or by both.
  Check `ConfigRouteFingerprints`, `ExecConfigApps`, `UnitConfigApps`,
  `AwaitingRestart`, `SyncExec`'s inScope, `reapConfigEnv`, and the fast
  loop in `genPollPass`. Does a write to a stamped route's app actually
  cause a root pass within seconds, through `configSyncMarker`?
- **The drop-in mechanism (§3.2).** Atomic write, reload ordering,
  restart conditions, reaping. Is there a state where the unit restarts
  without having loaded the new file, or loads the file without a
  restart, or where a reaped drop-in leaves the unit in a state the spec
  does not describe? Can the pass ever write outside
  `/etc/systemd/system/<unit>.d/` given `ValidUnitName`? Can it
  overwrite something it did not write?
- **Safety of the root write.** The pass runs as root from
  `carlos-config-sync.service` on every config write for any app on the
  box. Look for a way a tenant's write, a registry row, or a bundle can
  make the pass touch a unit or file it should not.
- **The set-time notice (§3.4).** The three states plus `Undelivered`.
  Is there a route shape that lands in the wrong bucket, or that is
  rendered as "all clear" when the honest answer is "could not tell"?
  Wire compatibility with an older CLI and an older console.
- **First-pass behaviour (§4).** Every stamped, configured route
  restarts once after the roll. Is that set correctly described? Is any
  restart of a route with no config possible?
- **The key-loss guard and hand-staged files.** A stamped route's
  `/etc/carlos/apps/<host>.env` does not exist today. Does anything in
  `syncHost`'s guard behave differently for a first render than the
  spec assumes?
- **Claims about the code.** Every `file:line` and every "already
  exists" claim: check it. Report each one that is wrong.
- **Operability.** Can a member with no box access set a secret for a
  stamped route and see it take effect, and know when it has not?

## How to report

Number findings R1-1 onward. For each: severity (P1 breaks a trust
guarantee or makes the change unbuildable as written; P2 a contract or
claim defect to fix before the plan; P3 advisory), the section, the
problem, the evidence with citations, a proposed correction. End with a
verdict: accept, accept with corrections, or request changes. Do not
soften, do not pad, do not restate the spec.
