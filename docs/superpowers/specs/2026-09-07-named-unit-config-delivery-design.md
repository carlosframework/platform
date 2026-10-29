# Config delivery for routes that name their own unit

**Date:** 2026-09-07
**Status:** approved (Paul, 2026-09-07: design in chat, then the file with
the reset standing), revised after codex rounds 1 to 3 (§9 to §11). The
next step is the implementation plan. Every choice below is marked **(decision)** and can be overturned
cheaply; the two in §8 are Paul's **(ruling)**s of 2026-09-07 and are
marked where they land. Drafted by Claude Fable from amadan discussion
#114 (carlos/platform), which follows #16 (delivered but not bounced) and
issue #110 (the `Unit` column). Line numbers cite `origin/main` at
`8e16153`.

## 1. The problem, as found

Discussion #114 reports the Woodstar community-relays release: a secret
set through the door with `carlos secrets set -app woodstar-relay` is
listed by `secrets list`, and the live relay runs without it. The relay's
process is a hand-built unit, `woodstar-relay.service`, installed by a
script staged in S3 and never committed anywhere. Its route is what the
console shows today:

```
host         woodstar-relay.bdm.oncarlos.com
kind         instance
upstream     127.0.0.1:8451
environment  (unbound)
unit         woodstar-relay.service
backing      "" (an exec child, as far as the column knows)
```

The reporter looked in `/etc/carlos/apps/` and found nothing rendered.
That is correct, and it is only half the picture. The app's default bundle
carries `exec-delivery: file` (`carlos env list -app woodstar-relay` prints
it), so the route matches `execAddrCandidate`
(`internal/appconfig/syncexec.go:512`) plus the opt-in, and the agent's
in-process sweep should be writing the merged bundle to
`/data/woodstar-relay.bdm.oncarlos.com.config.env`. The unit does not read
that file either. Nothing on the box reads any file carlos writes for this
route, and nothing told the person who ran `secrets set`. The only way the
value has ever reached the process is a root drop-in written over SSM,
which is the shape Paul has ruled out: **we do not want to be using SSM
for any of this as much as possible.**

Three asks came with the report. This spec builds the first two and
defers the third (§5, ruling 2):

1. deliver config to a route whose process is a unit that is not
   `carlos-app@<host>`;
2. say so at set time when a write reaches nothing;
3. a way to ask which config generation a process is actually running.

## 2. What is already right, and must stay right

**The root pass is the only writer of `/etc/carlos/apps` and the only
thing that restarts units.** `appconfig.Sync` (`internal/appconfig/
sync.go:42`) runs from `carlos adopt`, root, out of `carlos-adopt.service`
hourly and `carlos-config-sync.service` on the agent's request
(`internal/host/agent.go:2839-2860`). The agent's own unit is
`ProtectSystem=strict` and cannot write there. `carlos-config-sync.service`
(`internal/host/units/carlos-config-sync.service`) has no `ProtectSystem`
line, so it can write under `/etc/systemd/system` as well; nothing new is
needed for the drop-in in §3.2.

**Restart dispatch already has the named-unit arm.** `makeRestartRoute`
(`agent.go:2543`) tries `rt.Unit` first, through `systemctlTryRestartUnit`
(`agent.go:2637`), which returns its failure so that adoption can roll a
symlink back (`makeStartRoute`, `agent.go:2593`). Sync is handed the same
callback (`agent.go:2950`), and a comment there records that the arm is
unreachable from Sync today only because Sync skips every route whose
`Backing` is not `unit` (`sync.go:164-166`). This spec gives Sync its own
way to that unit (§3.2) rather than routing through the host-keyed
callback.

**A root pass already knows how to be singular.** `restartPass`
(`internal/host/restart.go:602`) takes an exclusive flock on its marks
file for the whole pass (`lockRestartMarks`, `restart.go:300`,
`flock_unix.go` with a non-unix stub for the cross-compile gate) and does
nothing when it cannot. §3.2 gives `Sync` the same shape.

**`Unit` and `Backing=unit` are exclusive, and nothing else about a stamp
is checked.** `unitRail` (`cli.go:1524`) refuses a stamp on a unit-backed
row and `backingRail` (`cli.go:1442`) refuses unit backing on a stamped
row. `unitRail` deliberately does NOT refuse `kind: service` rows or
`Platform` rows: a service route is "precisely a sibling process the
platform only proxies, and naming the unit that owns it is a true
statement", and a deployment's own console can be a platform-minted row.
It also does not look at the upstream: `carlos add` (`cli.go:76-82`)
accepts `--socket`, `--hibernate` and `--unit` on one row, a shape nothing
provisions and nothing today refuses. The column's doc comment
(`internal/registry/registry.go:148-170`) describes the intended shape, an
addr-backed route whose process no backing-dispatched restart could reach.
`Upsert` validates nothing (`registry.go:160-163`); the rails live at the
doors, and `ValidUnitName` (`registry.go:301-316`) is the door's rail:
`^[A-Za-z0-9@_][A-Za-z0-9@_.\-]{0,63}\.service$`. That rail is about a
typo, not about a root-written path; §3.2 adds the rail this spec needs at
the point of the root write, and §3.1 tightens the door.

**The two config halves share one set of predicates, in one package.**
`syncable` (`sync.go:284`) is `release.Adoptable`
(`internal/release/adopt.go:816`), which admits `kind: instance` only;
`execRouteBase` (`syncexec.go:478`) narrows it to non-unit backing;
`UnitConfigApps` (`sync.go:299`), `ExecConfigApps` (`syncexec.go:533`),
`ConfigRouteFingerprints` (`internal/appconfig/routefingerprint.go:58`)
and `AwaitingRestart` (`syncexec.go:679`) all compose those two. Each says
why it lives beside its predicate: an app the fast loop watched but the
sweep skipped burns reads forever, and one it did not watch falls back to
the hourly timer. §3.1 adds one predicate on each side for that reason.

**The set-time notice has three states, not two.** `RestartPending`
(`syncexec.go:647`) separates hosts delivered to from hosts it could not
decide about, and the CLI renders "could not check" as its own line
(`appconfig_cli.go:94-120`, copy at `:152-156`); a console predating the
field sends no `restart` key and the CLI prints nothing. The CLI carries
its own copy of the wire type (`apimode.go:2190-2207`) and converts it in
`restartFromAPI` (`appconfig_cli.go:43`); the console converts the other
way in `configRestartNotice` (`internal/console/apiconfig.go:537-541`).
#16's history is the reason for the three states: "nothing needs a
restart" and "I could not tell" rendered identically is how that
discussion got filed. §3.4 adds two states and keeps the discipline.

**An opted-out route keeps its old file, by ruling.** `SyncExec` leaves
`<host>.config.env` exactly as it is when a route leaves scope
(`syncexec.go:420-440`, "RULING: do not auto-delete it"): removing it
would change what the app's own supervisor layers in on its next respawn,
at a moment carlos does not control. §3.3 honours that ruling for the
ownership move too, and §3.2 makes the file irrelevant to a stamped unit
without touching it.

**Systemd reads `EnvironmentFile` as pid 1.** The rendered file is
root-owned `0600` (`sync.go:425`), which is fine for a unit running as any
user, because systemd reads the file before it drops privileges.
`EnvironmentFile=` settings override `Environment=` lines, so a rendered
file wins over the hand-copied `Environment=WOODSTAR_APPLE_APP_ID=…` the
Woodstar units carry today. Drop-ins are applied in lexical order of file
name across all search directories; `EnvironmentFile=` assignments
accumulate, a later file wins over an earlier one for the same key, and
an empty assignment (`EnvironmentFile=`) resets the list. Drop-ins under
an alias name apply to the aliased unit. §3.2 uses all four facts.

## 3. The change

### 3.1 Ownership rule: a route that names its unit is the root pass's

**(decision)** A route with `Unit != ""` is delivered to, and restarted,
by the root pass. The agent's exec sweep never delivers to it.

Concretely, in `internal/appconfig`:

- a new predicate `stamped(rt)` = `rt.Unit != "" && rt.App != "" &&
  (rt.Kind == "instance" || rt.Kind == "service") && (rt.Status == "" ||
  rt.Status == "ready")`. It is NOT `Adoptable` narrowed: `unitRail`
  admits service and platform rows to the stamp (§2), so delivery must
  admit them too, or a supported stamp would belong to neither half
  (codex R1-6). Aliases carry no stamp; a row that is not ready is left
  alone as everywhere else;
- `unitDelivered(rt)` = `(syncable(rt) && rt.Backing ==
  registry.BackingUnit) || stamped(rt)`, used by `Sync`'s per-route
  eligibility (`sync.go:100` and `:137`, both of which test `syncable`
  today, and the skip at `:164`), by `UnitConfigApps` (`sync.go:303`) and
  by the unit half of `ConfigRouteFingerprints`
  (`routefingerprint.go:71`);
- `execRouteBase` (`syncexec.go:478-482`) gains `&& rt.Unit == ""`, which
  removes stamped routes from `execSyncable`, `execAddrCandidate`,
  `ExecConfigApps`, the exec fingerprint and `AwaitingRestart`'s
  delivered-to set at once. §3.4 keeps stamped routes in the notice's
  other sets through separate tests.

**(decision)** The supported stamped shape is an addr upstream (`Addr`
or `Addrs` set, `Socket` empty) that does not hibernate (codex R2-7).
A socket upstream is the activator's to spawn, so a unit cannot own it;
a hibernating route is woken by the activator and a config restart would
start it behind the activator's back. The shape is enforced twice: at
the root boundary, where a stamped route outside it is refused loudly
every pass and reported through §3.4's `Blocked` set; and at the doors,
which validate the ROW THAT WOULD RESULT, not the row that exists (codex
R3-5): `carlos route --unit <name>` is refused on a socket or hibernating
row, `carlos route --unit -` (clearing) is always allowed whatever the
old row's shape, `carlos route --hibernate` is refused on a stamped row
(`runRouteHibernate`, `cli.go:1326`, gains the check beside its daemon
check), and `carlos add` refuses `--unit` with `--socket` or
`--hibernate`. `stamped()` itself stays as written
above, so a mis-shaped row is seen, refused and reported rather than
silently left to the exec half. The predicate and the shape rail are
exported from `internal/appconfig` beside each other, for the reason §2
gives: the door, the pass and the notice must agree on them to the
character.

`Sync`'s skip message (`sync.go:165`) stays for the routes it still skips,
which after this are exec routes with no stamp. The comment at
`agent.go:2899-2907` that explains why Sync never reaches the named-unit
arm is rewritten to say that Sync now restarts stamped units itself.

`release.Adoptable`, `restartApps` (`internal/host/restart.go:72`) and
the `-restart-only` pass are untouched. A consequence worth writing down:
`carlos restart` cycles a stamped `kind: instance` route and not a stamped
`kind: service` one, because `restartApps` is `Adoptable`; that is today's
behaviour and this spec does not widen the restart verb.

### 3.2 Root delivery for a stamped route

**(decision)** For a stamped route, `Sync` renders
`<envDir>/<host>.env` through `syncHost` (`sync.go:331`) unchanged: the
same resolution, the same key-loss guard for a bound route whose app has
no default bundle, the same atomic write, the same `applyAgentVars` line.
`syncHost` is split so that it returns one of three outcomes, `changed`,
`unchanged` or `failed` (a refusal, a render error or a write error are
all `failed`; codex R2-2), and the caller decides what follows; for
`carlos-app@` routes what follows is exactly today's `restart(rt.Host)`
on `changed`.

For a stamped route the pass then makes sure the unit reads the file, and
only that file, at a fixed location:

```
/etc/systemd/system/<unit>.d/zz-carlos-env.conf

# Managed by carlos: config delivery for the route naming this unit.
# Edit the route's config with `carlos env` / `carlos secrets`, not this file.
[Service]
EnvironmentFile=
EnvironmentFile=-/etc/carlos/apps/<host>.env
```

**(decision)** The empty assignment resets the unit's environment-file
list before carlos's file is added (codex R2-8). Stamping hands the
unit's `EnvironmentFile=` list to carlos, whole: a unit that read
`/data/<host>.config.env` from the exec-delivery era, or any other file,
reads only the rendered bundle after this. Without the reset, a key
unset through the door would fall back to the frozen legacy file's old
value on the next restart, and a member would have no way to see that.
`Environment=` lines in the unit are untouched and keep their lower
precedence, so an operator's inline values still apply where the bundle
does not state the key. This is what "owns it fully" (ruling 1) means for
the environment: the bundle is the unit's environment-file source, and
anything else an operator wants in the environment goes into the bundle
or into an `Environment=` line.

**(decision)** The location is `/etc/systemd/system/<unit>.d/` always,
never "beside the unit": systemd reads that directory's drop-ins for a
unit whether the unit file lives in `/etc/systemd/system` or
`/usr/lib/systemd/system` (codex R1-5). The file name starts with `zz-`
so that it sorts after `override.conf` and every conventionally named
drop-in; with the reset above, an operator's earlier `EnvironmentFile=`
lines are dropped rather than merely outranked. An operator who adds a
drop-in sorting after `zz-carlos-env.conf` that sets `EnvironmentFile=`
again has chosen to, and the verification step below reports it.

**(decision)** The rail at the root write (codex R1-1, R1-2, R2-5,
R2-7). Before the pass derives any path or writes any byte for a stamped
route it checks, and refuses loudly every pass on failure, reporting the
refusal through §3.4's `Blocked` set:

- the route has the supported shape of §3.1;
- `rt.Unit` passes `ValidUnitName`, contains no `@`, and the name before
  `.service` does not end in `-`. A template name (`carlos-app@.service`)
  has a drop-in directory systemd applies to every instance, and a prefix
  name (`carlos-.service`) has one systemd applies to every unit sharing
  the prefix; either would deliver one route's bundle to unrelated
  processes. An instance name (`x@y.service`) is refused with them for
  simplicity: nothing stamps one today, and a template instance that
  wants carlos config is `carlos-app@`;
- the unit is loaded and the stamp is its canonical name: `systemctl
  show -p Id,LoadState <unit>` answers `LoadState=loaded` and `Id=<unit>`.
  A stamp that is an alias (`Id` differs) is refused with the canonical
  name in the message, because drop-ins under an alias apply to the
  aliased unit and two aliases would defeat the one-route-per-unit rule
  below (codex R2-5). A unit systemd cannot load is refused rather than
  given a drop-in directory for a service that does not exist; the route
  converges on the pass after the unit is installed. The probe is ONE
  batched `systemctl show -p Id,LoadState,EnvironmentFiles <unit>...`
  for every stamped unit on the box per pass, the shape
  `adviseBackingMismatches` uses (`adopt_advice.go:46`); the same answer
  serves the drift check below (codex R3-4, R3-6);
- `rt.Host` is a bare hostname: labels of `[A-Za-z0-9-]`, joined by `.`,
  no label empty or starting or ending with `-`, at most 253 bytes. The
  existing basename check (`sync.go:335`) stops a path separator; it does
  not stop a newline, and a host is about to be written into a file
  systemd parses as directives;
- `/etc/systemd/system/<unit>.d` is created `0755` if absent and, present
  or created, is a directory and not a symlink (`Lstat`). A symlinked
  drop-in directory would let a root write land somewhere else.

The same host rail applies to the env file path for stamped routes, in
addition to the basename check every route already gets.

**(decision)** Ownership of the drop-in is proven by content, not by
name (codex R1-3). The first line of the file is the fixed marker
comment above. The pass replaces or removes only a file whose first line
is that marker; a file at that path without it is left alone and
reported as blocking delivery to that host. The marker is the evidence
for every destructive action the pass takes in that directory; the
`Lstat` check is the evidence for where the action lands, and both are
required on every path, delivery and reaping alike (codex R2-1).

**(decision)** One delivered route per unit per box (codex R1-7). If two
stamped routes on the box name one unit, the pass delivers to neither and
reports both, exactly as the key-loss guard refuses a route rather than
guess. A unit has one process environment; two routes resolving different
values for one key cannot both be delivered, and a rule that picks one
silently is the failure this spec exists to end. Nothing provisions that
shape today. With the alias check above, unit identity is the canonical
name, so two stamps that spell one unit differently are caught by the
alias refusal before they reach this rule.

**(decision)** Writes are atomic (temp file, rename) and mode `0644`: the
drop-in carries a path, not a secret.

**(decision)** One config pass at a time (codex R2-3). `Sync` takes an
exclusive flock on `<envDir>/.sync.lock` for its whole run, the shape
`restartPass` already has, and blocks until the other pass releases it, so
the two passes queue rather than interleave; only a lock file that cannot
be opened makes the pass print and return without touching anything, and
the next trigger or timer retries it. The hourly `carlos-adopt.service`
and the triggered `carlos-config-sync.service` therefore never interleave
inside a config transaction. No unit file changes.

**(decision)** Application is tracked separately from file content, and
authorised only by successful preparation (codex R1-4, R2-2, R2-4).
Beside the drop-in, `carlos-env.pending` (not `.conf`; systemd ignores
it) marks that the unit owes a reload and, when it is still owned, a
restart. Within one locked pass:

1. For each stamped route that passes the rail and the one-per-unit
   rule, the pass renders both files in memory and compares them with
   disk. If either differs, it writes the marker FIRST, then the env
   file (`syncHost`), then the drop-in. The marker records intent before
   any mutation, so a pass that dies between the two writes, or after
   them, leaves a marker for the next pass to act on (codex R3-1); a
   marker-write failure aborts the route before anything is mutated. If
   a write is `failed`, the marker stays, the failure is logged, and
   nothing below restarts this unit this pass. The marker is intent, not
   authorisation: step 4 authorises.
2. Reaping (below) writes the marker FIRST for a unit no route names,
   then removes its marker-bearing drop-in (codex R3-2), so the reload it
   owes is recorded before the file is gone.
3. If any marker exists, the pass runs one `systemctl daemon-reload`. If
   it fails, every marker stays, nothing is restarted, and the failure is
   logged per marked unit.
4. For each marked unit that still has a marker-bearing drop-in, whose
   route passed the rail this pass and whose files both converged this
   pass (`changed` or `unchanged`, never `failed`), the pass verifies
   the reload took: `systemctl show -p EnvironmentFiles <unit>` lists
   EXACTLY one file, `/etc/carlos/apps/<host>.env` (systemd renders the
   `-` prefix as `(ignore_errors=yes)`, which the comparison
   normalises). Presence or last position is not enough: a later drop-in
   that resets the list and re-adds a legacy file before carlos's would
   pass a weaker check and resurrect an unset key (codex R3-3). A
   mismatch is reported through `Blocked` with the unit's actual list,
   and the marker stays. On a match the pass runs `systemctl restart
   <unit>`, not `try-restart`: a marker means carlos changed this unit's
   config and owes it a restart, and after a restart that failed the
   unit is inactive, where `try-restart` is a no-op and would leave it
   down for ever. On success the marker is removed; on failure it stays
   and the failure is logged with systemd's words, exactly as
   `systemctlTryRestartUnit` does.
5. A marked unit with no drop-in (reaped) is never restarted; its marker
   is removed once the reload in step 3 succeeded. A marked unit whose
   route was refused or failed this pass keeps its marker and is not
   restarted; the marker is retried on the next pass.
6. A pass that finds a marker with nothing changed still runs steps 3
   to 5. `carlos env sync` requests a root pass, so an operator who has
   fixed a bad value can retry without a box.
7. Drift is checked every pass, marker or not (codex R3-4). The batched
   probe of the rail already returns `EnvironmentFiles` for every
   stamped unit; for an UNMARKED unit that answer is the effective list,
   and if it is not exactly carlos's file the host is reported through
   `Blocked` and logged, every pass, until the operator's later drop-in
   is gone. Nothing is restarted for drift: the unit is running what the
   operator configured, and carlos says so rather than fighting it. For
   a marked unit the pre-reload answer is stale by construction, and
   step 4's post-reload check is the one that counts.

The restart is bound to the unit the pass prepared (codex R1-12): `Sync`
calls a `restartUnit(unit)` callback with `rt.Unit` as read at the start
of the pass, not the host-keyed `restart(host)`, which re-reads the row
and could cycle a unit re-stamped since. `rootRestartRoute` stays as it is
for `carlos-app@` routes and for the release pass. A re-stamp between two
passes is handled by the fingerprint (§3.5) and the reaper.

**(decision)** Reaping. After the route loop, the pass lists
`/etc/systemd/system/*.service.d/`, applies the same `Lstat` check to
each directory it will enter (a symlinked directory is skipped and
logged, never followed; codex R2-1), and for each `zz-carlos-env.conf`
that carries the marker and whose unit is named by no route row on the
box, writes `carlos-env.pending` beside it and only then removes the
drop-in (codex R3-2; a marker-write failure leaves the drop-in). The
same rule as `reap` for env files (`sync.go:196`): keyed off the full
route list, not the delivered subset, so a route mid-provisioning,
unresolved or refused keeps its drop-in; and an empty route list is never
authority to delete anything (`sync.go:175-178`). A file without the
marker is never removed. The directory is never removed. A unit that was
unstamped or whose route was removed is left with no carlos line in it
after the next successful reload; it keeps running on whatever it loaded
until something else cycles it, which is right, because an unstamp says
carlos no longer owns that process. Its `/etc/carlos/apps/<host>.env`
stays while the row exists, as every route's does today (`sync.go:196-
223`); nothing reads it once the reload has taken, and it is reaped with
the row.

### 3.3 The exec side lets go, and leaves the old file alone

**(decision)** `SyncExec` (`syncexec.go:65`) neither writes nor removes
`<dataDir>/<host>.config.env` for a stamped route: after §3.1 the route is
out of its scope, and the existing ruling at `syncexec.go:428` governs the
file it may have written earlier. Removing it would change what a
supervisor that reads it layers in on its next respawn, at a moment
carlos does not control, and a hand-built unit that names the file
without the `-` prefix would fail to start on its absence. The file goes
stale, holds the values it held, and is reaped when the route row goes,
as today. §3.2's reset makes it irrelevant to the stamped unit's
environment (codex R2-8); §4 says so. The first draft of this spec
removed it (codex R1-11 found the path could not even reach it) and the
ruling is the better answer.

The `exec-delivery: file` opt-in on `woodstar-relay`'s bundle becomes
inert for its stamped route and stays where it is.

### 3.4 The set-time notice: a write that reached nothing, or is blocked

**(decision)** `RestartPending` gains `Undelivered []string`: hosts of
routes the write reached that no pass delivers a file to on its account.
The predicate is `execAddrCandidate(rt)` (which after §3.1 excludes
stamped routes) with the opt-in resolved to off, including the `Unknown`
case `resolveExecDelivery` (`syncexec.go:596`) already decides as off.
The loop in `AwaitingRestart` (`syncexec.go:722-770`) already computes
exactly that verdict per route and `continue`s on `!v.On`; that branch
appends to `Undelivered` instead.

What the verdict establishes, precisely (codex R1-9): this write was not
delivered to that route by any pass. It does not say no file exists; an
opted-out route may hold a file from before, by the ruling in §2. The
note's wording says "this write" rather than "no file".

**(decision)** `RestartPending` also gains `Blocked []BlockedHost{Host,
Reason string}` (codex R2-6): stamped routes of the app that the root
pass will refuse for a reason knowable from the registry alone. The
console applies the exported shape rail and name rail of §3.2 and the
one-per-unit rule to the stamped routes it can see, checking uniqueness
against the box's full route list and disclosing only the requesting
account's hosts. The systemd-side checks (alias, load state, the
`EnvironmentFiles` verification) are not knowable at the door and are
not claimed; they appear in the root pass's log only, which is the same
honesty the rest of the notice keeps. `Reason` is a short fixed string
per rail, rendered by the CLI; the copy is copy-review's.

**(decision)** Stamped routes stay in the "could not tell" set (codex
R1-8). The loop also visits `stamped(rt)` routes of the app, runs the same
bundle loads, and puts one whose bound bundle is unreadable or missing in
`Unresolved`. A stamped route that passes the door-side rails and whose
bundles load is listed nowhere, because the root pass delivers and
restarts it within seconds. `Blocked` is decided before bundle loading,
so a blocked route is reported as blocked, not as healthy.

The same environment and account narrowing applies as for `Hosts`: a
named-bundle write reaches the routes bound to it, a default-bundle write
reaches every route of the app. The shadowing test does not apply to
`Undelivered` or `Blocked`.

**(decision)** On the wire, both `apiConfigRestart` types gain
`undelivered []string, omitempty` and `blocked [{host, reason}],
omitempty`: the console's (`internal/console/apiconfig.go:495`) and the
CLI's (`apimode.go:2196`); `configRestartNotice` (`apiconfig.go:537-541`)
and `restartFromAPI` (`appconfig_cli.go:43`) each copy both (codex
R1-10, both halves). Additive: an older CLI ignores them; an older console
sends neither and the newer CLI prints nothing for them. `Empty()`
(`syncexec.go:655`) counts both.

**(decision)** `RestartHost.Unit`, `apiConfigRestartHost.Unit`, the
`restartCopyUnit` line and `TestAwaitingRestartCarriesUnit` are KEPT
(codex R1-10; the first draft removed them). A new console never sets
`unit`, because a stamped route is not in `Hosts`; an older console still
does, and the remedy it names, `carlos restart`, is still true against
that console's box. The test moves from `AwaitingRestart` to the renderer.

**(decision)** The CLI prints one line per undelivered host and one per
blocked host under the same `note:` prefix, then the existing scope
caveat once. Copy direction, to be fixed by copy-review before the branch
lands, not here:

```
note: this write did not reach woodstar-relay.bdm.oncarlos.com. No pass delivers config to it. If a systemd unit runs its process, name it on the box (carlos route --unit); if the app's own supervisor reads a delivered file, opt the bundle in (carlos env exec-delivery --app woodstar-relay file).
note: delivery to relay-b.bdm.oncarlos.com is blocked: two routes name relay.service. One unit takes one route's config.
(this machine's routes only)
```

Both remedies are named as what they are: the stamp is a box-side verb
today (§5), and the opt-in writes a file that the app's supervisor must
already read.

`carlos env sync`'s output already says files land in seconds and
anything carlos does not own keeps its old values until restarted; it is
still true and is not changed.

### 3.5 Fingerprints and the fast loop

**(decision)** The unit row of `ConfigRouteFingerprints`
(`routefingerprint.go:67`) appends `rt.Unit`. A re-stamp to a different
unit changes which drop-in the route belongs in without changing the env
file's bytes, and the fast loop's registry half (`agent.go:829-841`) is
what turns a registry change into a root pass request within a tick
rather than an hour. The exec row does not carry it: a stamped route is
not in that set. A stamp being added or removed already moves the route
between the two sets and so changes both digests.

`genPollPass` is otherwise untouched: `UnitConfigApps` now lists apps
with stamped routes, so their generation object is polled and a write
requests a root pass through `configSyncMarker` (`agent.go:888`) exactly
as for `carlos-app@` tenants.

### 3.6 Documentation

`docs/site/cli.md`: the `carlos route` section (the paragraph at line
908-911 that introduces `--backing` and `--unit`) says that naming the
unit also makes the root pass deliver the route's config to it, through a
drop-in the pass manages under `/etc/systemd/system/<unit>.d/` that
becomes the unit's only `EnvironmentFile=` source, and restart it on
change; and that the stamp needs an addr upstream and no hibernation. The
`carlos add --unit` sentence (line 884) says the same. The `carlos env`
and `carlos secrets` sections gain one sentence each on the "did not
reach" and "blocked" notes and their remedies. `internal/docsite` checks
headings and examples, not this prose, so the gate does not force these,
but a change that alters what a flag does is not done until the page says
so.

AGENTS.md's "Deploy reality" bullet on #110 (line 282) gains one clause:
a stamped route also receives its config from the root pass, and the
drop-in resets the unit's environment-file list.

## 4. Consequences to be explicit about

**One restart per stamped, configured route on the first pass after the
roll.** Every such route gets a drop-in it did not have, and §3.2 marks
and restarts on a new drop-in. On today's fleet that is Woodstar's
stamped units on their box and any console route stamped under #110 whose
app has config. This is the same trade the `CARLOS_PURGE` roll accepted
(`sync.go:401-420`): the restart is the feature landing, and a route that
stays on the old file would be exactly the bug being fixed. A route whose
app has no manifest object at all (`sync.go:114`, `:153`) gets no file, no
drop-in, no marker and no restart.

**Stamping resets the unit's environment-file list.** After the roll, a
stamped unit reads exactly one `EnvironmentFile=`, the rendered bundle.
A unit that read another file through its own `EnvironmentFile=` line
stops reading it at that first restart. On today's fleet no stamped unit
is known to carry such a line (Woodstar's carry `Environment=` only);
an operator who has one moves the values into the bundle or into
`Environment=`. This is the consequence of ruling 1 that a reader should
check before the roll, and the drop-in's marker comment says it.

**A stamped console cycles itself on its own config change.** After the
roll, `carlos env set` on the console's app bounces `console.service`
within seconds, as it would any tenant. That is what stamping means, and
it is the behaviour #110 asked for on adoption; config joins it.

**`restart`, not `try-restart`, when a marker is present.** A unit an
operator stopped while carlos owed it a restart comes back on the next
pass. The marker exists only after carlos changed that unit's config, and
the journal line names the unit and the reason; this is the price of a
failed config restart being recoverable without a box.

**A blocked route stays blocked, loudly, until the operator acts.** A
mis-shaped stamp, a template or alias name, a unit that will not load, a
duplicate, an unmarked file at the drop-in path, or a later drop-in that
takes the environment-file list back: each is refused every pass, logged
on the box and, where the door can know it, reported at set time. None
is repaired silently.

**The drop-in is a root write into a directory carlos does not own.** It
is additive to the unit, marker-owned, carries no secret, is removed when
the stamp goes, and is written only for a unit an operator named on the
route and only after the rail in §3.2. A hand-written file at the same
path without the marker blocks delivery and is reported, never replaced.

**Root config passes are serialised.** The flock in `Sync` means a
triggered config pass and the hourly adopt pass queue rather than
interleave; a pass that cannot take the lock does nothing and says so,
and the next trigger runs it. The release half of the adopt pass is not
under this lock and is unchanged.

**The stale `/data/<host>.config.env` stays.** For a stamped route that
was opted into file delivery, the agent's old file is left as it is
(§3.3). The reset in §3.2 means the unit no longer reads it; it is reaped
with the route row.

**Multi-box fleets.** The console reads its own box's registry for the
notice, as today (#145's blind spot); the caveat line stays. Delivery
itself runs on every box that serves the route, each from its own
registry.

## 5. What is not built

- **Ask 3, delivered-generation readback.** Deferred **(ruling 2)**.
  #11, #13 and #16 want the same absent field; it needs an app-side
  signal and deserves one decision across all four threads. §3.2's
  `EnvironmentFiles` verification checks what systemd loaded, not what
  the process read; the latter is this readback.
- **A remote door for `--unit`.** Stamping is `carlos route --unit`
  against the registry on the box (`cli.go:470-483`). AGENTS.md's rule
  makes a box-only step a product gap, and this one remains; it is not
  needed for Woodstar, whose route is already stamped, and provisioning
  a stamp from an instance record is a design of its own (the record
  cannot express `Backing` today either, `internal/provision/
  reconcile.go`).
- **`UNIT` and `BACKING` columns in `carlos routes`.** The API already
  carries both (`internal/console/apiroutes.go:61-62`); printing them
  belongs with ask 3's column.
- **Widening `carlos restart` to stamped `kind: service` routes.**
  `restartApps` is `Adoptable`; a stamped service route is delivered to
  and restarted by the config pass but not by the restart verb. Its own
  thread if wanted.
- **Serialising the release half of the adopt pass against the config
  pass.** Only `Sync` is locked (§3.2); release staging and symlink
  moves are as they were.
- **A post-delivery hook** for the un-owned addr shape (#16's second
  ask).

## 6. Testing

`internal/appconfig/sync_test.go`, beside `TestSyncSkipsExecBackedRoutes`,
with the same registry-and-tempdir harness. The drop-in root, the lock
path, the `systemctl show` prober, the daemon-reload runner and the unit
restarter are parameters of the function under test, so no test touches
`/etc` or runs `systemctl`:

- a stamped `kind: instance` route and a stamped `kind: service` route
  each render `<host>.env`, write the drop-in with the reset line, the
  marker comment and the expected bytes, write the pending marker after
  both files, reload once, verify `EnvironmentFiles`, restart the unit,
  clear the marker;
- a second pass with nothing changed writes, reloads and restarts
  nothing;
- an env-file change alone marks and restarts; a drop-in change alone
  (a re-stamp to a new unit) marks and restarts the new unit and reaps
  the old unit's drop-in, leaving a marker there that the reload clears;
- a `failed` env render (key-loss refusal) leaves its marker and
  restarts nothing; a pass killed after the env write and before the
  drop-in write, and one killed after both, each leave a marker that the
  next pass acts on with identical bytes; a marker-write failure mutates
  nothing;
- an unmarked unit whose probed `EnvironmentFiles` is not exactly
  carlos's file is reported as blocked every pass and never restarted;
  a list that ends with carlos's file but also holds another is a
  mismatch;
- a reload failure leaves every marker and skips every restart; the next
  pass with identical bytes reloads, verifies and restarts, then clears;
- a restart failure leaves the marker; the next pass restarts again;
- an `EnvironmentFiles` mismatch after reload reports the host as
  blocked, keeps the marker, and does not restart;
- two stamped routes naming one unit deliver to neither and report both;
- a socket upstream, a hibernating route, a template name, a prefix
  name, an instance name, an alias (`Id` differs), an unloaded unit, a
  host with a newline, and a symlinked drop-in directory are each refused
  before any write and reported;
- a file at the drop-in path without the marker is neither replaced nor
  removed, and delivery to that host is reported as blocked;
- an app with no manifest object writes no file, no drop-in, no marker;
- a marker-bearing drop-in under a symlinked `*.service.d` is neither
  read nor removed by the reaper;
- a marker-bearing drop-in for a unit named by no route gets a marker
  written before it is removed; a reaper killed between the two leaves
  the marker; a reload failure keeps that marker; a later successful
  reload clears it without restarting the unit; an empty route list
  removes nothing;
- a second `Sync` that cannot take the lock does nothing and says so; the
  R2-3 interleaving (pass A restarts and pauses, pass B prepares and
  fails reload, pass A clears) cannot occur under the lock, pinned by a
  test that runs two passes against one lock path;
- `UnitConfigApps` and the unit fingerprint include stamped instance and
  service routes; the fingerprint changes on re-stamp.

`internal/appconfig/syncexec_test.go` and `awaitingrestart_test.go`:

- `execRouteBase` rejects a stamped route; `ExecConfigApps` and the exec
  fingerprint exclude it; `SyncExec` neither writes nor removes its
  `<host>.config.env`;
- `AwaitingRestart` lists an un-opted addr route in `Undelivered`, keeps
  an unreadable bundle in `Unresolved`, puts a stamped route with a
  missing bound bundle in `Unresolved`, a stamped socket route, a
  template-named stamp and each of two routes sharing a unit in
  `Blocked` with the right reason (uniqueness checked against a route of
  another account, which is not disclosed), a healthy stamped route
  nowhere, and never lists a stamped route in `Hosts` or `Undelivered`;
  a named-bundle write lists only routes bound to it.

`cli_test.go`: `carlos route --unit <name>` is refused on a socket or
hibernating row and `--unit -` is allowed on one; `carlos route
--hibernate` is refused on a stamped row; `carlos add` refuses `--unit`
with `--socket` or `--hibernate`.

`internal/console`, `apimode.go` and the CLI: `undelivered` and `blocked`
round-trip through both wire types, `configRestartNotice` and
`restartFromAPI`; a response with `hosts[].unit` from an older console
still renders the unit remedy; a console that sends no field prints
nothing.

`internal/host`: the comment change at `agent.go:2899` has no test; the
named-unit restart arm is already covered by
`TestMakeRestartRouteRestartsTheUnitARouteNames` and
`TestAdoptPassRestartsANamedUnitOnAdoption` in
`internal/host/agent_test.go` (codex R2-9).

Everything runs under `go test ./... -count=1`; socket-binding tests in
this repo need `TMPDIR=/tmp/g`. The flock helper has a non-unix stub
already; the cross-compile gate needs nothing new.

## 7. Rollout

1. Push the branch to the forge (`origin` is amadan.net for this
   checkout; CI runs there), set the branch description, wait for
   `amadan ci status` to pass, land it with `amadan branch merge`, then
   fast-forward the GitHub mirror's `main` from forge `main`. AGENTS.md's
   Build & test section still describes the earlier arrangement in which
   GitHub was `origin`; the forge memory note is current.
2. Before the roll, check each stamped unit on the fleet for an
   `EnvironmentFile=` line of its own (§4, reset). `systemctl cat` is a
   box command, so this check is one SSM read per box, once, before the
   feature that ends the need for them; or skip it and read the first
   pass's journal, which reports the reset in the drop-in and the
   `EnvironmentFiles` verification per unit.
3. Roll the platform binary. The first root pass on each box writes the
   drop-ins and cycles each stamped, configured route once (§4).
4. Verify on Woodstar with no box access: `carlos secrets set -app
   woodstar-relay WOODSTAR_COMMUNITY_PROVISION_TOKEN=…` prints no note;
   within seconds `GET /api/communities` on the live relay answers
   `"creation_enabled": true`. That is the verification the platform can
   offer today; ask 3 is what would make it a column.
5. Reply on #114 with what shipped, the one-time restart, the reset
   semantics, and that no box step is needed. The Woodstar setup script
   can drop its `Environment=WOODSTAR_APPLE_APP_ID` line at its next
   edit, since the bundle carries the var and the rendered file overrides
   it anyway; that edit is in the private repo and is not part of this
   change.

## 8. Rulings (Paul, 2026-09-07)

1. **The root pass owns a named-unit route fully.** Render the env file,
   write the `EnvironmentFile=` drop-in, daemon-reload, restart on
   change. Stamping the unit is the consent. No SSM step, including for
   `console.service`, which cycles on its own config changes like any
   `carlos-app@` tenant. **(ruling 1)**, lands in §3.2 and §4; the
   environment-file reset in §3.2 is this spec's reading of "fully";
   Paul read it and it stands (§11).
2. **Ask 3 is deferred to its own thread**, to be decided once across
   #11, #13, #16 and #114. **(ruling 2)**, lands in §5.
3. The design as presented in chat (§3.1 to §3.6, §4, §6) was approved
   without change; §9 and §10 record what the codex reads changed
   afterwards.

## 9. Review round 1 (codex, 2026-09-07)

Findings are in `CODEX-FINDINGS-UNIT-CONFIG.md`, unedited. Verdict was
request changes. Disposition:

| # | Sev | Accepted | Where |
|---|-----|----------|-------|
| R1-1 | P1 | yes: template, prefix and instance names refused at the root write | §3.2 rail |
| R1-2 | P1 | yes: host and unit re-validated at the write; newline-safe host rail; symlink check on the directory, on every path after round 2 | §3.2 rail |
| R1-3 | P1 | yes: marker is the ownership proof for replace and delete; unmarked file blocks and is reported | §3.2 |
| R1-4 | P2 | yes: `carlos-env.pending` marker; `restart` not `try-restart` for a marked unit; retry every pass; protocol completed in round 2 | §3.2, §4 |
| R1-5 | P2 | yes after round 2: fixed `/etc/systemd/system/<unit>.d/`, `zz-` ordering, reset line, and `EnvironmentFiles` verification after reload; process-side readback still ask 3 | §3.2, §5 |
| R1-6 | P2 | yes: `stamped()` admits service and platform rows independently of `Adoptable` | §3.1 |
| R1-7 | P2 | yes: one delivered route per unit; aliases refused in round 2 so identity is the canonical name | §3.2 |
| R1-8 | P2 | yes: stamped routes stay in `Unresolved` when resolution is knowably failing | §3.4 |
| R1-9 | P2 | yes: `Undelivered` means "this write did not reach", remedies stated as what they are | §3.4 |
| R1-10 | P2 | yes: both wire types, `configRestartNotice` and `restartFromAPI` updated; `unit` decoding and remedy kept for older consoles | §3.4 |
| R1-11 | P2 | superseded: the file is not removed, per the existing ruling at `syncexec.go:428`; the reset line makes it irrelevant | §3.3 |
| R1-12 | P2 | yes after round 2: restart bound to the prepared unit; config passes serialised by a flock in `Sync` | §3.2, §4 |
| R1-13 | P2 | declined: AGENTS.md's Build & test text predates the move of `origin` to the forge (codex confirmed in round 2 from the checkout's remote); step 1 spells the actual sequence out | §7 |
| R1-14 | P3 | yes: citations point at `unitRail`, `backingRail`, `provision.go:438`, and the right cli.md paragraph | §2, §3.2, §3.6 |

## 10. Review round 2 (codex, 2026-09-07)

Findings are in `CODEX-FINDINGS-UNIT-CONFIG-R2.md`, unedited, with
codex's own disposition of round 1 at the top. Verdict was request
changes. Disposition of the new findings:

| # | Sev | Accepted | Where |
|---|-----|----------|-------|
| R2-1 | P1 | yes: the reaper applies the `Lstat` check to every `*.service.d` it enters and never follows a symlink | §3.2 reaping |
| R2-2 | P2 | yes: `syncHost` returns changed/unchanged/failed; the marker is written only after both files succeeded; a marked unit is restarted only when its route passed the rail and both files converged this pass | §3.2 protocol |
| R2-3 | P2 | yes: `Sync` takes an exclusive flock for the whole pass, the `restartPass` shape; the interleaving is pinned by a test | §3.2, §4, §6 |
| R2-4 | P2 | yes: reaping replaces the drop-in with a marker; the marker is cleared only by a successful reload and never authorises a restart of an unowned unit; the surviving env file is recorded as today's reap policy | §3.2 |
| R2-5 | P2 | yes: `systemctl show -p Id,LoadState` before any write; an alias or an unloaded unit is refused with the canonical name | §3.2 rail |
| R2-6 | P2 | yes: `Blocked []{host, reason}` in the notice, from the exported rails and the one-per-unit rule over the full local list, disclosing only the caller's account; systemd-side refusals stay in the box log | §3.4 |
| R2-7 | P2 | yes: supported shape is addr upstream, no socket, no hibernate; refused at the root boundary and reported, and refused at `unitRail` and `carlos add` | §3.1, §6 |
| R2-8 | P2 | yes: the drop-in resets `EnvironmentFile=` before adding carlos's file, so a frozen legacy file cannot resurrect an unset key; flagged for Paul as the reading of "fully" | §3.2, §4, §8 |
| R2-9 | P3 | yes: `agent_test.go` named; `execAddrCandidate` cited at its declaration | §1, §6 |

## 11. Review round 3 (codex, 2026-09-07)

Findings are in `CODEX-FINDINGS-UNIT-CONFIG-R3.md`, unedited, with
codex's own disposition of round 2 at the top. Verdict was request
changes. Paul read the spec at this round and ruled that the reset in
§3.2 stands (ruling 1's reading of "fully"; the flag in §8 is
resolved). Disposition of the new findings:

| # | Sev | Accepted | Where |
|---|-----|----------|-------|
| R3-1 | P2 | yes: the marker is written before any mutation as intent; step 4 alone authorises a restart, and only after both files converged this pass | §3.2 step 1 |
| R3-2 | P2 | yes: the reaper writes the marker before removing the drop-in | §3.2 step 2, reaping |
| R3-3 | P2 | yes: verification requires the effective list to be exactly carlos's file | §3.2 step 4 |
| R3-4 | P2 | yes: drift is checked every pass from the batched probe for unmarked units, reported and never fought | §3.2 step 7 |
| R3-5 | P2 | yes: the doors validate the resulting row; clearing a stamp always allowed; `--hibernate` refused on a stamped row | §3.1, §6 |
| R3-6 | P3 | yes: one batched `systemctl show` per pass, the `adviseBackingMismatches` shape | §3.2 rail |

## 12. Amendment: the base layer and two rails (2026-10-28)

Applied when this spec was brought onto `main` (branch
`named-unit-delivery-114`), from the console config design's §4.1
(`docs/superpowers/specs/2026-10-28-console-config-design.md`, approved by
Paul 2026-10-28), whose §3 says why: a console reads its bucket, its keys
and its database path from environment files of its own, and §3.2's reset
alone would start it without them. Three changes, nothing else of that
design; its rollback, per-unit lock, ack changes, sealing key and door
work are later plans.

1. **The drop-in lists two files, the base file first.** §3.2's drop-in
   becomes

   ```
   [Service]
   EnvironmentFile=
   EnvironmentFile=-/etc/carlos/units/<unit>.base.env
   EnvironmentFile=-/etc/carlos/apps/<host>.env
   ```

   The base file holds what the process needs before it can serve or read
   the bucket. Root writes it at provisioning; carlos never writes it, and
   this pass reads it only for its variable names (change 3). The `-`
   keeps it optional, so a stamped unit without one is unchanged. The
   reset stays, for §3.2's reason. §3.2 step 4 (verification after
   reload) and step 7 (drift) change from "exactly one file" to "exactly
   these two paths, in this order, and nothing else"; a list holding only
   one of them, both reversed, or a third path anywhere is a mismatch
   (`envFilesMatch`, `unitsync.go`).

2. **Never reset a file away silently (the unmanaged-file guard).** Before
   the pass writes a drop-in for a unit for the first time, that is while
   the unit has no marker-bearing `zz-carlos-env.conf`, the batched probe's
   `EnvironmentFiles` answer is the operator's list. If any path in it is
   not one of the two above, delivery for that route is refused in
   `planStamped`, every pass, with the paths named, and nothing is
   written, reloaded or restarted. The operator moves those values into
   the base file or the bundle and removes the unit's own lines; the route
   converges on the next pass. A list made only of the two managed paths
   (a hand drop-in from the SSM era naming carlos's file, or no file at
   all) is admitted. Once the drop-in exists the list is carlos's and step
   7 watches it.

3. **One owner per variable (the overlap rail, Paul's ruling in the
   console config design §12).** Before a stamped unit's env file is
   written, `prepareStamped` reads the base file's names, never a value,
   and compares them with the rendered bundle's. Any name in both blocks
   delivery for that route, logged every pass with the names and nothing
   else, and nothing is written. A base file that cannot be read blocks
   the route too, since its names cannot be ruled out. Removing the name
   from either layer unblocks the route on the next pass.

**Paul's ruling (2026-10-28, amadan #114), after review rounds 1 and 2
and the census found the same two fault families twice (stopping rule
2): a root-owned declaration decides.** Three invariants, each enforced in
one place, replace the round-1 rails 4 and 5 that stood here:

**Invariant A, one decider (`declarations.DeclaredBinding`,
`internal/appconfig/declarations.go`).** Root writes, replaces, restarts
for or removes a carlos drop-in or env file for unit U only when the
root-owned `/etc/carlos/named-units.json` (the file the release path
already reads, in its current shape; nothing was added to it) has an
entry naming U, host, account and app, and the registry row's host,
account and app equal that entry's (an entry with no account is the ops
account, as the release path reads it). The registry selects which rows
are considered; it never authorises. Instance records, the console guard
marker and every other local or bucket evidence authorise nothing here,
and binding reads no bucket key. `planStamped`, `prepareStamped` and
`applyStamped` each ask the decider before they act; reaping keys on the
declarations alone: a marker-bearing drop-in is removed only when no
declaration names its unit any more, and changing, clearing or deleting a
registry row removes nothing, only stops delivery and says why. A
declaration file that cannot be read delivers nothing and reaps nothing.

**Invariant B, refuse up front (`baseFileNames`, `baseenv.go`).** No
systemd grammar is modelled. The base file must be valid UTF-8 with LF
line endings, no CR and no NUL, at most 64 KiB and 4096 bytes per line,
and every line empty, a `#` comment holding no backslash, or `NAME=value`
with NAME matching `^[A-Za-z_][A-Za-z0-9_]*$` and nothing before it, and
a value holding no backslash, single quote or double quote. Anything else
blocks delivery for the unit with the line named. The bundle side is
already safe (`ValidVarValue` refuses backslash, quotes, newline and NUL
at render); for a stamped route a carriage return in a value is refused
at render as well (`carriageReturnVar`).

**Invariant C, one reader (`rootRead`, `rootread_unix.go`).** Every root
read of the base file, the declaration and an existing drop-in goes
through one helper: it refuses a symlink at any component below the
configured directory, opens with `O_NOFOLLOW`, fstat's the descriptor,
requires a regular file owned by root and writable by neither group nor
others, and reads from that descriptor. Anything else is refused with the
reason and blocks the unit. Directory enumeration under
`/etc/systemd/system/<unit>.d` keeps its `Lstat` checks and reads any
file through the same helper.

Consequence for the fleet: each stamped unit needs one declaration line
(the console, each Woodstar unit) before carlos delivers to it:

```json
{"schema":1,"units":[
  {"host":"relay.example.com","account":"bab","app":"relay","unit":"relay.service",
   "addr":"127.0.0.1:8451","health":{"path":"/ready"}}
]}
```

`addr` and `health` are the release path's fields and are not read for
delivery.

**Round 4 (Paul's one extra round, 2026-10-28), each gap closed by a
refusal up front:** a host a declaration names is written only through
that declaration's own stamp, so a row with unit backing, a cleared stamp
or another unit, account or app is refused before either writer and its
env file left untouched (`stampedPlan.declaredHostRefusal`); the env-file
reaper keeps every declared host and reaps nothing when the declarations
cannot be read; the declaration file is re-read through the trusted reader
and its digest compared before every mutation (env write, drop-in write or
removal, daemon-reload, restart, reap), and a change abandons the rest of
the pass (`declGuard`); the base file is printable ASCII and LF only (no
tab, no Unicode at all), since systemd rejects a whole file over a
noncharacter; every trusted read and the drop-in directory go through
`rootstate.OpenTrustedFileFrom` / `OpenTrustedDirFrom`, the release path's
descriptor walk anchored at `/` (every ancestor root-owned, not group- or
other-writable, no symlink), so a writable parent, a symlinked ancestor or
a writable drop-in directory blocks the unit; and the declaration must be
one JSON document with nothing after it, as the release path reads it.

**Serialisation (Paul's ruling, 2026-10-28, amadan #114; no fifth review
round).** `SyncUnits` reads `named-units.json` once, under the config-sync
flock it already holds (`lockConfigSync`), and that snapshot serves the
whole pass. Every change carlos makes to the file takes the same flock,
validates with the same decoder (`appconfig.ValidateDeclarations`) and
writes atomically (`host.InstallNamedUnits`: temp file beside it, 0644,
fsync, rename, fsync of the directory), through the one root verb
`carlos system named-units install <file>`; main had no writer of the
file. Provisioning writes the file before the agent starts, or runs the
verb; a hand edit while carlos runs is unsupported. The per-mutation
re-reads of round 4 are gone; one tripwire remains, just before the
pass's first mutation, comparing the file's presence and digest with the
snapshot (an absent file declares nothing; an empty or invalid one
delivers and reaps nothing), and a difference abandons the pass. Cleanup
keeps the env file of any host a surviving carlos drop-in still names
(the drop-in's `EnvironmentFile` line, read through the trusted reader),
and no row may rewrite such a file until that drop-in is reaped.

Tests (console config design §11, first three bullets) run through the
real `SyncUnits` with the faked `UnitOps`:
`TestSyncUnitsRefusesToResetAnUnmanagedEnvFileAway`,
`TestSyncUnitsGuardAdmitsAUnitLoadingOnlyManagedPaths`,
`TestSyncUnitsDropInListsBaseBeforeBundle`,
`TestSyncUnitsRefusesANameInBothLayers`,
`TestSyncUnitsRefusesAnUnreadableBaseFile`, plus `TestEnvFilesMatch` for
the full mismatch matrix. The invariants' witnesses, through the same
pass: `TestSyncUnitsRefusesAStampRootCannotBind`,
`TestSyncUnitsRefusesARegistryAccountOrAppSwap`,
`TestSyncUnitsReStampMovesTheDropIn` (a refused re-stamp keeps the old
drop-in and reloads nothing), `TestSyncUnitsReapsOnlyWhenTheDeclarationGoes`,
`TestSyncUnitsUnreadableDeclarationsReapNothing`,
`TestSyncUnitsDeclarationAddsNoBucketReads` (A);
`TestSyncUnitsRefusesABaseFileOutsideTheGrammar` and
`TestBaseFileNamesGrammar` (B); `TestSyncUnitsRefusesFilesTheOneReaderRefuses`
(C).

Consequence for §4 and §7: on today's fleet no stamped unit is known to
carry an `EnvironmentFile=` line of its own; where one does, the first
pass after the roll now refuses and names it instead of resetting it
away, so §7 step 2's check before the roll is no longer load-bearing. The
console config design's §10 says the console's own base file is written
before this ships there.
