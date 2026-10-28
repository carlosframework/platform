# Team-scoped service credentials (the `team` role)

**Status:** PROPOSED design, 2026-10-27. Drafted by Claude Opus 5.5 (Oficina
session) for Paul. No code. **Round 1: Claude Fable 5.1 (claude-fable-5-1),
2026-10-27, discussion 449 — CHANGES REQUIRED (2 P1, 5 P2, 5 P3).**
**Round 2: Claude Fable 5.1 (claude-fable-5-1), 2026-10-27, discussion 449
— CHANGES REQUIRED, stopping rule 2 invoked on P1 C** (platform-delivered
secrets, the same fault family as round 1's P1-1). **Paul ruled on C,
2026-10-27: "Enforce in one place — mint per-team credentials"** (§3a).
Every finding is applied (§11). **Round 3 should only confirm** that Paul's
choice is written into §3/§3a/§5/§7 and that A, B, D, E are applied; it
opens nothing new. Base:
origin/main `57aec0a`. Parent spec for service principals:
`docs/superpowers/specs/2026-08-18-service-principals-design.md` (in
`platform-infrastructure`). Precedents: the deploy credential's rung scope
(`internal/console/deployscope.go`, spec 2026-10-05) for **a scope stored on
the credential, checked by one function**; the rootfs mixed-version barrier
(`internal/console/rootfs.go`, RFS-4-C139/C140) for **refusing up front
until every box runs a floor release**.

**Who is asking, and the switch-on date (stopping rule 5):** Paul, for
Oficina's provisioning app *Alta*, which creates one instance per app per
team. Paul ruled on 2026-10-27 that Alta may hold CARLOS credentials **only
once this credential exists**, and that Alta does not ship to production
before it. It switches on the day Alta's first production run needs it.

---

## 1. The problem

Alta needs to create, configure, restart and delete instances, set their
env and secrets, and attach and detach their hostnames. Today that takes
`instance` plus `operate`, and **both reach everything in the app**:
`operate` can write the default bundle and every environment, `instance`
can delete or re-point the owner's production instance. And — round 1's
first P1 — **even an instance bound to a named environment receives the
whole default bundle at runtime**: `loadMergedETags`
(`internal/appconfig/environments.go:200-247`) renders a bound route as
default overlaid by the environment, and `RenderEnv` decrypts every merged
secret onto the box. A credential that controls the *other* variables of
that process (`SMTP_HOST`, `HTTPS_PROXY`, an API endpoint) can make the app
hand an inherited secret to a host of its choosing. Scoping the API alone
does not protect the owner; the render must change too.

## 2. The role

Add `team` to `internal/svcrole`'s closed catalogue:

```go
// Team manages instances, config and hostnames ONLY inside the environments
// its scope owns, and the instances bound to them. Owned environments are
// standalone: they never inherit the default bundle. Team never reaches the
// default bundle, an instance outside scope, or any app-wide verb. A door
// admits it only through cliScopedRoute; Allow and Exactly panic on it.
Team Role = "team"
```

(Named `team`, not `tenant`: "tenant" already means "an app on a box" in the
host code — `carlos-app@.service`, `agentvars.go`.)

- **Not in Admin's union.** `Allow(Team)` and `Exactly(Team)` panic, like
  `Allow(Run)`.
- **Always bound to one app** (`--app` required at mint), like `deploy`.
- **Minted by a person only.** The scope is stored like `rungs`:
  `CLIPrincipal` refuses a team row whose scope is empty or not canonical,
  and any other role's row carrying a scope, mirroring
  `svcprincipal.go:146-167`. Rotation keeps it.

## 3. The scope

A credential's **scope name** (column `scope`, canonical
`^[a-z][a-z0-9-]{1,30}[a-z0-9]$`) is an **owner-chosen capability**: any
credential later minted with the same scope on the same app holds the same
environments. Revoking a credential does **not** release them (§5's
`release` does).

**Ownership.** An environment is owned when its bundle carries
`"owner_scope": "<scope>"` beside its vars.

**Owned environments are standalone (round 1, P1-1).** `loadMergedETags`
does not fold the default bundle into an owned environment — it renders from
the environment alone. `AwaitingRestart`, `checkOptedIn` and `exec_delivery`
follow the same rule (nothing inherited, `exec_delivery` included).
Inheritance-by-default is not shipped. Platform-delivered values (mail,
relay, scan callback, mail-events key) are **not copied by anyone**: §3a
says what an owned environment receives instead. The per-instance layer
(`instances-config/<host>.json`) renders after the group base
(`sync.go:208-215`) and would survive standalone render, but it has **no
writer today** (`ApplyInstance` has no caller outside `internal/appconfig`).

**Owned bundles are schema 2 (round 2, B).** `owner_scope` and the schema
number travel together: an owned bundle is written as `Schema: 2`, and
`Manifest` carries `OwnerScope` and `Schema`, so every writer that
round-trips a `Manifest` (the console, `objstore/walk.go:911`'s `applyAt`,
§3a's walks) preserves both. The existing refusals do the rest:
`getIfExistsAtETag` refuses `Schema > 1` on read (`store.go:80`) and
`getForWriteAt` on read-for-write (`store.go:104`). So **an old CLI in
bucket mode cannot rewrite an owned bundle** (it cannot drop `owner_scope`),
and **an old box cannot render one at all** — `LoadMerged` errors and sync
leaves the file as-is or writes none (`sync.go:189-196`). That covers a
person later moving a team instance onto a below-floor box, which the
create/rebind floor does not see. Round 1's `created_by_scope` is withdrawn:
the console renders nothing, and `registry.Route` (`registry.go:152-174`,
closed `@fields`) carries no record fields to put it on.

**Mixed-version barrier (kept as belt; schema 2 is the braces).** The
console **refuses to create a team instance, or rebind any instance into an
owned environment, unless every fresh box of the placement runs at least the
floor release — and, for a `PATCH` rebind, the box the instance is actually
hosted on (its registry row), named in the refusal** (round 2, P3),
exactly as `rootfsReadyRefusal` does for rootfs (a missing or unparseable
release counts as below; stale boxes are not candidates; unreadable evidence
is 503). The floor is a new `release.TeamEnvironmentFloor`, **set at
implementation** to the first release carrying the standalone render; the
refusal copy is two new rows modelled on C139/C140. This is a census card
(AGENTS.md).

**Creating an owned environment (round 1, P1-2, name capture).** A team
credential's `PUT /config` naming an environment that does not exist creates
it owned, but only if, **under the app's record lock** (`withRecordLock`):

1. no record of the app references the name (`listRecords`, including
   records bound to a never-created environment — the "bound but never
   created" state, `environments.go:230`), and
2. no bundle holds the name,

then a conditional create on the environment key. Otherwise 404, the same
bytes as any out-of-scope environment.

**Person-side binding into an owned environment is explicit.** For a person:
`POST /instances` and `PATCH /instances/{host}` naming an owned environment
**refuse unless the request carries `scope` equal to its owner** (`--scope`
on the CLI). This covers the private-storage policy too: a create whose
environment is **derived** from the host slug (`apiinstances.go:1757-1776`)
and lands on an owned name refuses without `scope`. So a team credential that
pre-creates the environment named for a host the owner is about to create
gains nothing: the owner's create refuses and says why. "Only an explicit
act puts things in scope" is now true.

**What is in scope.** An instance is in scope when its
`provision.Record.Environment` is non-empty and owned by the scope, read from
the record on every request. A hostname claim is in scope when its `Route` is
an in-scope instance; **a claim with `Route == ""` (first-route or static
claim) is out of scope by definition**, so the alias door cannot retire a
record. The default bundle (`environment == ""`) is never in scope.

Rejected scoping rules: *any named environment* (owners already run
production on named environments — Oficina's Calls README uses `slice2`);
*a name prefix* (a convention, not provenance); *an explicit list on the
credential* (a person re-mints for every team).

## 3a. Platform-delivered values — RULED 2026-10-27 by Paul: enforce in one place

**The invariant (Fable, round 2, C, verbatim):** *a var rendered into a
team-controlled process is either one the team placed there itself, or a
platform value minted for that environment or instance alone; never a value
shared with the owner's instances.*

**Why it bites.** Every platform delivery today lands in the **default
bundle** through `appconfig.Apply`: the SMTP five (`internal/mail/walk.go:957-964`),
`CARLOS_MAIL_EVENTS_KEY` (`apimail.go:923-924`), the sealed `CARLOS_RELAY`
(`relayops.go:591-599`), `<PREFIX>_SCAN_CALLBACK_SECRET`
(`scankeysync.go:46`). Under standalone render none of them reaches an owned
environment, and copying them in by hand would hand the team the app's own
mail and relay credentials. Only the object-store walk is environment-aware
(`objstore/walk.go:787-792`, `:906-911`) — the precedent.

**Ruling: the delivery walks become ownership-aware and mint a distinct
credential per owned environment.** Per value:

| Value | Owned environment receives | How |
|---|---|---|
| SMTP host/port/from/user/password (`mail/walk.go`) | **Its own SES SMTP credential**: a distinct IAM user per (app, owned environment), same SES policy as the app's (the app's granted domains), its own access key, written with `ApplyEnvironment` into that bundle | The mail `Record` gains `Environments map[env]Provisioned` (IAM user, key, previous key, active); `writeSMTPEnv` takes the target bundle; rotation, pause and the two-key ceiling apply per user; the app-level pause pauses every environment's user |
| `CARLOS_RELAY` (`relayops.go`) | **Its own relay identity**: issued suffixes derived for (app, environment), sealed with `Binding{Account, App}`, written with `ApplyEnvironment` | The relay `Record` gains per-environment `IssuedSuffixes` and `IssuedDigest`; `relayApplyConfig` takes the target bundle |
| `<PREFIX>_SCAN_CALLBACK_SECRET` (`scankeysync.go`) | **Not delivered.** `CallbackSigner.DerivedKey(acct, app, gen)` has no environment input, so any value would be the app's own. Enabling scanning for a store bound to an owned environment is refused, naming the reason, until a per-environment derivation is designed | Refusal in the scanning enable path |
| `CARLOS_MAIL_EVENTS_KEY` (`apimail.go`) | **Not delivered.** It is a public key, but it is the app's events hook (`MailEventHookFor(acct, app)`) — one path on the owner's instances; an owned environment has no hook of its own | `apimail.go` keeps writing the default bundle only |
| Object-store coordinates (`objstore/walk.go`) | Already per environment (private storage mints a bucket and IAM user per environment) | Unchanged, except it must preserve `OwnerScope` and `Schema` (§3) |

**Revocation.** Releasing an owned environment (§5), or deleting the last
record bound to it and then releasing it, triggers the walks to **reap its
minted credentials**: the mail walk deletes that environment's access keys
and IAM user (`DeleteKey`, then the user) and drops its `Environments`
entry; the relay walk removes that environment's suffixes from the record,
so the relay stops accepting them on its next sync, the same path
`relayUnsetConfig` uses for an app-level disable. Disabling mail or the
relay for the app reaps every environment's credential too. **Revoking the
team service credential does not** reap them (it does not release the
environment, §3); the environment's instances keep sending until a person
releases it.

**Team credentials cannot write platform-managed keys.** `PUT /config` on an
owned environment refuses `set` or `unset` of: the SMTP five,
`CARLOS_MAIL_EVENTS_KEY`, `CARLOS_RELAY`, `*_SCAN_CALLBACK_SECRET`, and the
object-store keys the objstore walk owns. Those are the walks' alone.

**Census.** `internal/mail` and `internal/objstore` are root-binary packages
(`go list -deps`); each gets a census card (AGENTS.md) for the
ownership-aware write.

## 4. Enforcement: one registration, one check

**Constructor (round 1, P2-5).**

```go
// allow is the NON-team set (built with Allow/Exactly as today). The wrapper
// records allow ∪ {Team} in s.cliRoles, so doorsFor (apiservices.go:145) and
// the svcroutes_test.go source scan see the door's full reach.
func (s *Server) cliScopedRoute(pattern string, allow svcrole.Set, target scopeTarget, h http.HandlerFunc)
```

`cliRoute` panics at registration if its Set permits Team.
`scopeTarget` is one of `scopeHost`, `scopeEnvironmentQuery`,
`scopeEnvironmentBody`, `scopeCreateBody`, `scopeDomainBody`,
`scopeDomainHost`, `scopeRestartBody`, `scopeList`. Order is fixed: role gate
(403 as today) → `apiAccountApp`'s app binding → `teamInScope` → handler,
so 403/404 ordering is the same for every door. Non-team principals skip the
scope step. List handlers receive a context flag and filter.

**Refusal shape.** Out of scope answers **404 with the same bytes as an
unknown target** on every door. Two existing oracles are fixed for team
principals (round 1, P2-3): `resolveRestartScope`'s candidate set is filtered
to in-scope routes **before** resolution, so its "this console's box serves
a, b, c" refusal can name only in-scope routes and an out-of-scope target
gets the unknown-target bytes; `GET /config`'s `environments` list is
filtered to owned names. **Accepted, stated:** `POST /instances` refusals
that name sibling apps or host holders (`hostHeldSentence`, the apex 409s)
are the `instance` role's existing oracle about hostnames, unchanged.

**The doors.** `TestTeamRoleReach` pins this exact table, as
`TestInstanceRoleMatchesTodaysAppTokenReach` pins `instance`.

| Door (`/api/cli/apps/{account}/{app}` …) | Team rule |
|---|---|
| `GET /instances` | Filtered to in-scope rows **before** `total`, `counts` and `next_cursor` are computed (`apiinstances.go:983-1031`) |
| `POST /instances` | `environment` must be owned; **socket-backed kinds only** (`DerivesPaths()` true, no `addrs`, no `static`); `from` and `import` refused; host rules unchanged |
| `GET /instances/{host}` | In scope |
| `PATCH /instances/{host}` | In scope. Fields admitted: `environment` (owned, never `""`), `probe`, `gate`, `rate_limit`, `assets`, `message`. **`addrs` and `steering` refused** (they repoint a hostname's upstream) |
| `DELETE /instances/{host}` | In scope |
| `POST /instances/{host}/retry` | In scope |
| `GET /config?environment=E` | `E` owned → its vars, secret names and `secrets_pubkey`; `environments` filtered to owned names; **no default-bundle names or values**; `E == ""` → 404 |
| `PUT /config` | `environment` owned, or new (§3's capture rules); `""` → 404; `exec_delivery` refused |
| `POST /restart/scope` | `host` in scope or `environment` owned; `dry_run` allowed; candidates filtered first |
| `GET /domains`, `GET /domains/{host}` | Filtered / in-scope claims |
| `POST /domains` | Explicit host; `route` in scope; `wildcard`, `catchall`, `platform` refused; a host already claimed for an out-of-scope route answers as "taken" |
| `DELETE /domains/{host}` | Claim's `Route` in scope (non-empty) |
| **Closed:** `POST /config/sync`; `POST /restart`; `GET /apps`; `GET /regions`; `POST /regions/guess`; `GET /assets`; `GET /edge-refs/{code}`; `GET /availability`; `GET /geo`; `PUT /telemetry`; `GET/POST /schedules`, `/schedules/{name}/run`, `/schedules/{name}` delete; `PUT /domains/{host}/paths`; `POST /instances/{host}/gate-pass`; `GET /instances/{host}/rate-limit`; moves, offline moves, import, sidecars, runs, `channel`, `updates`; logs, errors, analytics; releases, channels, apps, services, store, policy, `instances-manifest`, `routes`, `db` | Not admitted (default-deny); widen only by design |

`teamInScope` is the only deciding function. It loads the record (by host) or
bundle (by name) with the request's context, checks `owner_scope ==
principal.Scope`, and returns in-scope, not-found or unavailable. `PUT
/config` re-checks ownership inside the conditional write
(`claimRawSaveEnvironment`), so a concurrent `release` or `adopt` cannot be
raced.

**Rebinding by a person** takes an instance out of scope immediately; only
an explicit act (§3, §5) puts things in.

## 5. Minting, adopt, release, fork

    carlos services create --account oficina --role team --app docs --scope alta alta-docs

- `POST /api/cli/services/{account}` gains `scope`: required for `team`,
  refused for every other role (errors shaped like `UnknownRungError`). The
  services page and `carlos services list` show it.
**adopt, release and fork are owner-gated** (round 2, E): all three change
what a credential reaches, and fork moves sealed secrets into a scope's
reach, so each uses `apiOwnerAccountFor` (`apiservices.go:115-129`, the gate
`services create` uses) — not member-gated. **Platform-managed keys** (the
SMTP five, `CARLOS_MAIL_EVENTS_KEY`, `CARLOS_RELAY`, `*_SCAN_CALLBACK_SECRET`,
the objstore walk's keys; §3a) are **never copied** by adopt or fork: an
owned environment gets its own from the walks.

- **`carlos env release --app A --environment E`**: clears `owner_scope` and
  writes the bundle back as schema 1. **Refused while any record is bound to
  E** (round 2, D — the mirror of adopt), so the order is always: rebind or
  delete the instances, then release. Release triggers §3a's reaping of E's
  minted mail and relay credentials.
- **`carlos env adopt --app A --environment E --scope S`**: sets
  `owner_scope` (schema 2). **Refused while any record is bound to E** —
  adopting a bound environment would silently drop its inherited keys from a
  running instance. Strips platform-managed keys from E before marking it
  owned; the walks then mint E's own.
- **`carlos env fork --app A --from E --to N --scope S`**: creates `N`
  owned by `S` (schema 2), containing **only `E`'s own keys** — never the
  default bundle's, never a platform-managed key — under §3's capture rules
  for `N`. **Secret envelopes are copied verbatim, not re-sealed** (round 2,
  A): the console holds no `CARLOS_SECRETS_KEY` by design (`apiconfig.go:14`,
  `cmd/console/main.go:862`) and needs none, because `Binding` is
  `{Account, App}` (`crypto.go:73-76`, `routeBinding` at `sync.go:469`), not
  the environment, so an envelope sealed for app A opens for any environment
  of A. **`--from ""` (the default bundle) is refused; a source owned by
  another scope is refused** (cross-scope transfer is §9). This is how a
  hand-made environment's instances move into a scope with their generated
  keys: fork, let the team credential set its own values in `N`, let the
  walks mint `N`'s mail and relay credentials, then a person rebinds each
  instance with `PATCH {environment: N, scope: S}`.
- The CLI needs no new mode: `carlos secrets set --environment E` already
  sends the environment (`apimode.go:489`) and takes `secrets_pubkey` from
  `GET /config?environment=E`, which an owned `E` answers.

**For Oficina's `lagged` stopgap** (six instances on hand-made environment
`lagged`, which a record references, so it can never become owned): Paul
runs `env fork --from lagged --to lagged-team --scope alta` per app (the
fresh keys Track 1 generated come across verbatim; the SMTP and relay keys
`lagged` overrode do not); the mail and relay walks mint `lagged-team`'s own
credentials; Alta sets its Home values; Paul rebinds the six instances with
`--scope alta` once every box is at the floor. Till's databases and keys are unchanged;
`lagged` stays as an unbound, never-deleted name (there is no environment
delete).

## 6. Rate limits and audit

Team doors spend their families' limiters (`instances`, `write`,
`domainsCeiling`), keyed by principal. Audit: today's actor string is
`service:<sqid>/<name>` (`auditActor`, `apicli.go`); every team mutation adds
`role=team scope=<scope>` to the activity `Detail`, so the record does not
depend on a later `services list`. `adopt`, `release` and `fork` rows carry
`scope=<scope>` and the source and target environment names (round 2, P3).

## 7. Threat model

A stolen team credential for app A, scope S **can**: create socket-backed
instances bound to S's environments; set their env and secrets; restart,
delete and re-host them; attach explicit hostnames to them (squatting a
hostname under the app's domain policy, as `instance` can today); spend
instance quota within plan caps and rate limits. It **cannot**: read or
write the default bundle or an environment it does not own; receive any
default-bundle value at runtime (standalone render, floor barrier); capture
an environment a record references or an owner is about to derive; see,
change, restart or delete any instance outside scope; repoint a hostname's
upstream (`addrs`, `steering` refused; no `addrs` kinds); attach a
catch-all or wildcard; move, import, seed, run commands, read app-wide logs,
touch releases or other apps; **receive any platform credential shared with
the owner's instances** (§3a: its mail and relay credentials are minted for
its environment alone; scan callback and mail-events key are not delivered);
write a platform-managed key.

**Older writers and boxes (round 2, B):** owned bundles are schema 2, so an
old CLI in bucket mode cannot rewrite one (`getForWriteAt` refuses,
`store.go:104`) and an old box cannot render one (`store.go:80`;
`sync.go:189-196`). The earlier `created_by_scope` mitigation is withdrawn.

**Second door, closed (round 2, P3):** the browser twin `POST
/a/{sqid}/apps/{app}/canary` (`server.go:1831`, `carlos canary`) can name an
environment; it carries the same owned-name refusal as `POST /instances`
(owned environment without `scope` → refused).

## 8. Tests

1. `svcrole`: Team in the catalogue; `Allow(Team)`/`Exactly(Team)` panic;
   Admin's union excludes Team.
2. Registration: `cliRoute` panics when its Set permits Team;
   `cliScopedRoute` records `allow ∪ {Team}`; `TestTeamRoleReach` pins §4's
   table exactly; `doorsFor` lists the same set.
3. Mint and principal: team without `--app`/`--scope` refused; scope on any
   other role refused; a hand-edited row with an empty or non-canonical scope
   does not resolve.
4. **Render (P1-1):** canary secret and canary env var in the default bundle;
   an owned environment bound to a route; `RenderEnv(LoadMerged(...))`
   contains neither canary; `AwaitingRestart` ignores default-bundle
   changes; no inherited `exec_delivery`. **Mutation:** removing the
   standalone branch in `loadMergedETags` fails it.
5. **Floor barrier:** create and rebind refuse with the new C-rows when any
   fresh box of the placement is below `TeamEnvironmentFloor`, when its
   release is missing or unparseable, and 503 on unreadable evidence.
6. **Capture (P1-2):** team `PUT /config` refuses a name referenced by a
   record bound to a never-created environment; refuses a name any bundle
   holds; two team scopes racing to create one name — exactly one wins under
   the record lock; a person's `POST /instances`/`PATCH` into an owned
   environment refuses without `scope` and succeeds with it; a
   private-storage derived name that is owned refuses without `scope`.
7. Scope, per door in §4: in-scope case; out-of-scope case byte-identical to
   an unknown target; default-bundle case (`PUT /config {environment:""}`,
   `GET /config` without environment, `POST /instances {environment:""}`,
   PATCH to `""` or an unowned environment, DELETE of a default-bundle
   instance, `POST /domains` to such a route, `restart/scope
   {environment:""}`); `DELETE /domains/{host}` on a `Route == ""` claim.
8. Oracles (P2-3): restart-scope refusal for an out-of-scope host names no
   out-of-scope route; `GET /config` lists only owned environments.
9. Lists (P2-7): `GET /instances` and `GET /domains` return only in-scope
   rows, and `total`, `counts` and `next_cursor` are computed after the
   filter.
10. PATCH fields: `addrs`/`steering` refused; creates of `addrs` or `static`
    kinds refused.
11. adopt/release/fork: each refused for a non-owner member; adopt and
    release refuse a bound environment; release writes schema 1 and reaps;
    fork copies only the source's own keys (default canary absent, no
    platform-managed key), **copies envelopes verbatim and a forked secret
    renders on the box without re-sealing (v1 and v2 envelopes)**, refuses
    `--from ""` and a source owned by another scope, and obeys capture rules.
14. **Schema 2:** an owned bundle reads as schema 2; an old-binary
    `getForWriteAt` refuses it; an old-binary `LoadMerged` errors and sync
    writes no env file; the objstore walk's `applyAt` round-trip preserves
    `OwnerScope` and `Schema`.
15. **Floor on PATCH:** a rebind of an instance hosted on a below-floor box
    refuses naming that box, even when the placement's fresh candidates are
    above the floor.
16. **Canary twin:** `POST /a/{sqid}/apps/{app}/canary` naming an owned
    environment without `scope` refuses.
17. **§3a guard — no shared values:** for every walk (mail, relay, objstore,
    scan, mail-events), driven against an app with an owned environment, no
    key the walk writes into an owned bundle has a value (env value or
    envelope bytes) that also exists in the default bundle. Mail and relay
    write distinct credentials per owned environment; scan and mail-events
    write nothing there.
18. **§3a guard — `Apply` callers:** a source scan enumerates every
    `appconfig.Apply` / `ApplyEnvironment` caller outside `internal/console`
    and `internal/appconfig` (today `internal/mail/walk.go`,
    `internal/objstore/walk.go`) and asserts each one's disposition under
    §3a, so a new walk cannot write into an owned bundle unreviewed; the
    console's own callers (`relayops.go`, `apimail.go`, `scankeysync.go`)
    are pinned by name in the same test.
19. **Revocation:** releasing an owned environment deletes its mail access
    keys and IAM user and drops its relay suffixes; revoking the team
    service credential does not.
20. **Platform-managed keys:** team `PUT /config` set or unset of any of
    them on an owned environment refuses.
12. Mutation tests: removing the `""` refusal, the owner check, the list
    filter, the record-lock capture check or the person-side `scope`
    requirement each fails a named test.
13. Census: `TestPlan14RootReadCensus` and the door census per AGENTS.md:
    `internal/appconfig`, `internal/mail` and `internal/objstore` are
    root-binary code, each with a census card.

## 9. Not in this slice

Per-host log reads for team; sidecars, moves, imports; an account-wide team
credential (no `--app`); transferring ownership between scopes; a per-key
"inheritable" mark on the default bundle (a later slice, if a team ever needs
an owner value it cannot copy).

## 10. Questions, answered in round 1

1. Role name → **`team`** (Paul, via coordinator, 2026-10-27; Fable concurs).
2. Adopt → kept, **paired with `release`**, and refused on bound
   environments; Oficina's `lagged` moves by **fork + explicit rebind**
   (§5), not adopt.
3. Default-bundle key names in `GET /config` → **no**. With standalone
   render there is nothing inherited to audit.

## 11. Review findings: disposition

**Round 2.** P1 C (platform-delivered secrets; stopping rule 2) → Paul's
ruling, enforce in one place: §3a (invariant verbatim, per-value table,
revocation, platform-managed keys refused to team writes, census), §5
(adopt/fork never carry them), §7, §8.17–20. P2 A (fork verbatim, `Binding`)
→ §5, §8.11. P2 B (schema 2, `Manifest` carries `OwnerScope` + `Schema`,
`created_by_scope` withdrawn, floor kept) → §3, §7, §8.14. P2 D (release
refused while bound) → §5. P2 E (owner-gated, `--from ""` and cross-scope
refused, platform-managed keys never copied) → §5, §8.11. P3: PATCH floor on
the hosting box → §3, §8.15; canary twin → §7, §8.16; audit rows → §6;
`Apply`-caller guard → §8.18. None declined.

**Round 1.**

P1-1 standalone render + floor barrier: §3, §8.4–5. P1-2 name capture: §3,
§8.6. P2-3 oracles: §4, §8.8. P2-4 exhaustive table + PATCH fields + socket
kinds: §4, §7, §8.10. P2-5 constructor, ordering, `Route == ""`: §3, §4.
P2-6 release, scope as capability, adopt under standalone: §3, §5. P2-7 list
counts: §4, §8.9. P3 audit detail: §6. P3 bucket-mode drop: §7 (with a
mitigation, not only a note). P3 `secrets set` path: §5 (verified from
`apimode.go:489`; to be confirmed by test at implementation). P3 role name:
§2. P3 scope storage like rungs: §2. None declined.

## 12. Implementation notes (2026-10-28, Claude Fable 5.1)

Implemented on this branch; every §8 test is present under the names below.
Deviations from the text, each flagged for review:

1. **§7, §8.16 — the browser canary twin.** `handleNewCanary`
   (`server.go`) creates a channel and names no environment: `carlos canary`
   binds through `POST /instances` and `PATCH`, which carry the person-side
   `scope`. The twin is pinned by `TestCanaryTwinNamesNoEnvironment` (a
   source read that fails if the handler ever names an environment, plus a
   form post with a smuggled field) rather than given a refusal of its own.
2. **§3a, §8.13 — census cards.** `internal/mail` and `internal/objstore`
   are not in the root binary (`make census-card` re-pins `.`,
   `internal/appconfig`, `internal/relay`, `internal/release` and
   `internal/svcrole` only), so the card
   (`docs/superpowers/notes/census-proposal-team-scoped-credentials.md`)
   carries no row for them; `internal/relay` (the relay's auth and sweep)
   is on it instead.
3. **§8.17 — "no shared values".** The SMTP host, port and From address
   are the app's by §3a's own table (same SES endpoint, same granted
   domain); `assertNoSharedValues` names those three as same-by-design and
   holds the rule for every other key, the credentials included.
4. **§3 floor barrier, no fresh candidate.** A placement with no fresh box
   admits (there is nothing below the floor to render; schema 2 keeps a box
   that appears later from rendering the bundle at all). The floor is
   `release.TeamEnvironmentFloor` = v0.30.0: the first release cut from a
   main that contains the standalone render must be v0.30.0.
5. **§4 team create.** Replicas (`role`, `replicas`) are refused with the
   seed and import shapes: a replica is an instance of the account, not of
   an environment.
6. **§5 `secrets set`** reads `secrets_pubkey` from
   `GET /config?environment=E` now (`secretsPubKeyAPI`); it read the default
   bundle's before, which a team credential meets as 404.
7. **CLI with a team credential** passes `--account <sqid>`: `GET /api/cli/apps`
   is closed to the role (§4), and that door is how the CLI defaults an
   account.
8. **Mail attribution.** An owned environment's IAM user is
   `carlos-mail-<acct>-<app>+e+<env>` (a hash prefix past 64 characters);
   `AppOfCaller` strips `+e+` as it strips `+s+`, so its events count
   against the app sender.

**Whole-branch review (Claude Fable 5.1, @ 0d98ade92): APPROVED, no P1.**
P2-1 (the person-side ownership check re-run under the app lock, in
`createRecordMarked`, `createRecordWithLifetimeLocked` and the PATCH lock
closure; `TestOwnedBindingIsRecheckedUnderTheLock`) and P2-2 (the IAM user
name budgeted to 64 characters at the 16/32 maximum,
`carlos-mail-<acct>+e+<hash>`, resolved through the caller index;
`TestEnvironmentUserNameFitsIAMAtTheMaxima`) are fixed on the branch, with
two P3s: the C03 note and re-adopt by the same scope no longer re-strips
the environment's minted keys.

**Census review (Codex GPT-6-Astra, #280 @ 2e6871762): one P2, fixed.**
`sync.go`'s unit-backed pass no longer waives root's key-loss and
unparseable-file refusals for an owned bundle: with no default bundle a
hand-staged `/etc/carlos/apps/<host>.env` is protected for an owned
environment exactly as for any other (the line is `main`'s again; an
owner mark a service can write is not root's authority to discard a file
it protects). Standalone render is unchanged, and the usual case (the app
has a default bundle) never met the guard. `TestSyncKeepsRootsRefusalForAnOwnedBundle`
is the unit-backed witness: a file with a lost key and an unparseable one
are left untouched with no restart, a fresh route and a file losing no
key converge to the standalone render, and a default bundle's keys never
reach the file. The census row for `SyncWithCallbacks` is withdrawn
(seal → `dffa9ab6…`).

**Landing (2026-10-28).** Paul approved the merge. Astra confirmed the
census at 1cc27cc4a; the branch was squashed onto `main` ee0661836 (whose
`retire-join-units-on-adopt` ruling sits below ours in the chain) and the
overlay re-proposed on top of it: the same four units, dispositions and
claims, the same five envelopes, seal `9e0c4a0c…` → `b6f3a369…`.

**Follow-up list** (P3, stopping rule 1):
- `mail.StandaloneUserName` has the same 64-character overflow on `main`
  (a long account, app and standalone name); out of this branch's scope.
- A team's malformed `{host}` on the domain doors answers 404 where other
  principals get 400 "invalid hostname" (shape, not existence).
- A team's `PUT /config` on a fresh name (200) against a referenced or held
  one (404) lets a team learn that a name is in use, at the cost of one
  permanent owned bundle per probe; names only, accepted by §4.
- `GET /instances` `truncated` reflects the whole app's record count,
  before the team filter.
- An instance served from a box outside its record's placement (after a
  move) is judged by the placement alone at the floor; schema 2 keeps that
  box from rendering the bundle.
