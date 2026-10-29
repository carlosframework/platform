# Census approval: named-unit-delivery-114

Ruling `census-ruling-named-unit-delivery-114`. The independent reviewer approves or rejects every change below, 32 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `cli.go` `runRouteUnit` | body | unchanged (8) | calls unitRail with the proposed unit so the door validates the row that would result (#114 spec §3.1, codex R3-5); read sites unchanged |
| `internal/appconfig/sync.go` `reap` | body | unchanged (4) | keeps every host the named-units declaration names as well as every registry host (round 4 P1-2, census E2); called only when the declaration file was read and unchanged since planning; the same ReadDir/Remove of <envDir> as main, no read added |
| `internal/host/agent.go` `runAdoptUnderRootRelease` | body | unchanged (4) | config sync is appconfig.SyncUnits with productionUnitOps (drop-in root /etc/systemd/system, base dir /etc/carlos/units, the declaration file /etc/carlos/named-units.json, systemctl probe/reload/restart, the config flock); no proof binding and no bucket read for delivery (Paul's ruling on #114: a root-owned declaration decides); the comment at the restart callback rewritten; read sites unchanged |
| `system.go` `runSystem` | body | unchanged (0) | the system verb dispatch gains named-units, routed to host.RunSystemNamedUnits; no read of its own |
| `system.go` `systemVerb` | body | unchanged (0) | the known-verb list gains named-units; no read of its own |
| `cli.go` `runRouteHibernate` | sites | +registry:Host, +whole:Route | hibernateRail refuses hibernation on a stamped row before the daemon check (#114 §3.1, codex R3-5); reads Host and Unit of the row already read; a refusal only, no read added |
| `internal/appconfig/sync.go` `UnitConfigApps` | sites | -registry:Backing | gates on unitDelivered (a carlos-app@ backing or a unit stamp) instead of the inline Backing test; the Backing read moved into unitDelivered; no read added |
| `internal/appconfig/sync.go` `syncHostClaimed` | sites | -file:ReadFile, -registry:App ×4, -registry:Environment ×2, -registry:Hibernate, -registry:Host ×18, -whole:Route | split: the env file read, hostname rail, key-loss guard and render moved to prepareHost, the ack and restart to finishHost; this body keeps the claim-guarded write; reads moved, none added |
| `internal/appconfig/syncexec.go` `AwaitingRestart` | sites | +registry:Environment, +registry:Host ×6, +whole:Route ×2 | stamped routes (stampedForDelivery) in the notice: a BlockedStamps reason reported after the environment narrowing and the owned-environment boundary, the default bundle loaded for a stamped route whatever the exec-delivery opt-in and the instance overlay loaded through the loader the pass already uses, a failure of either reported Unresolved, an un-opted addr route reported Undelivered; reads Host, Environment and whole Route of rows already listed; no new bucket key |
| `internal/appconfig/syncexec.go` `SyncExecWithCallbacks` | sites | +file:Stat, +registry:Host, +whole:Route ×2 | the stale-file notice loop gains the stamped case: os.Stat of ConfigEnvPath(dataDir, rt), the path the exec-addr case already stats, and a notice line; no write, no new path |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/host`, `internal/rootstate`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `cli.go` `runRouteUnit`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/appconfig/sync.go` `reap`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input
- `internal/host/agent.go` `runAdoptUnderRootRelease`: authority, task B3,E1,E2,E3. Basis: rev3=census-ruling-self-serve-moves-1;basis=root claim/adopt/update controller uid 0: builds root's lifetime judge once from the host-claim switch and hands it to both productionRestartRequestPass calls; read sites unchanged, offsets moved; the preceding B3,E1,E2,E3 classification retained;rev3=census-ruling-claims-cleanup-r1;basis=claims cleanup R1: the claims shutdown timeout is the host constant claimsShutdownLimit (120s) instead of hostbox.RequestLimit (120s); no read added or changed
- `system.go` `runSystem`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops the claims case (host.RunSystemClaims, deleted); every other branch unchanged; no read added;rev3=census-ruling-nearest-region-a;basis=adds the hosts-used family to the system dispatch (carlos system hosts-used status, one GET of a console door as the operator); every existing command branch unchanged; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops the "join" case (host.RunSystemJoin, deleted with internal/host/joinroot.go, its only caller) and its line in the usage text; every other branch unchanged; no read added
- `system.go` `systemVerb`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops "claims" from the verb list, so it now falls to the unknown-verb message; no read added;rev3=census-ruling-nearest-region-a;basis=adds "hosts-used" to the verb list, routed to runSystemHostsUsedVerb; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops "join" from the verb list, so `carlos system join` now falls to the unknown-verb message; no read added
- `cli.go` `runRouteHibernate`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-rootfs-apps-3;basis=rootfs Plan 3 Task 2: carlos route hibernate refuses a row with a runtime first (its hibernation is fixed at mint), before any dry run or other rail; reads Host and Runtime of the row already read; a refusal only
- `internal/appconfig/sync.go` `UnitConfigApps`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/appconfig/sync.go` `syncHostClaimed`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-rootfs-apps-3;basis=rootfs Plan 3: comment only, the Hibernate case is left as is for a resident rootfs instance
- `internal/appconfig/syncexec.go` `AwaitingRestart`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-team-scoped-credentials;basis=team-scoped credentials (#449 §3): a route bound to an OWNED environment bundle is skipped for a default-bundle write (it reads none of it) and its exec_delivery is resolved through standaloneDefault (no inheritance); the same bundle reads as before, no read site added
- `internal/appconfig/syncexec.go` `SyncExecWithCallbacks`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-moves-offline-fixes;basis=route-and-input (J1,J4, main's disposition); the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos), through syncExecSerialized: main's body, with a nested row whose write found no instance directory named and skipped (errInstanceDirAbsent, WhenInstanceDirAbsent) instead of failing the pass, and each in-scope host reported done or not done (WithHostOutcome) once the pass has gone through every route; no new read site;rev3=PROPOSED-s3-change-index;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=the scoped pass's route filter (WithRouteFilter, syncOptions.kept) is checked in its three route loops, so a route the filter leaves out is out of scope before anything is read for it; three whole-Route sites added, each passing rt to kept; no bucket or file read added;rev3=census-ruling-team-scoped-credentials;basis=team-scoped credentials (#449 §3): checkOptedIn's default-bundle thunk answers no default bundle for an OWNED environment bundle, so its exec_delivery is its own and never inherited; the same bundle reads as before, no read site added

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `cli.go:hibernateRail`: reads +registry:Host, +registry:Unit ×2; written legacy, accepted-legacy, frozen
- new `internal/appconfig/declarations.go:declarations.DeclaredBinding`: reads +registry:App ×2, +registry:Host ×2, +registry:Unit ×3, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/appconfig/dropin.go:dirIsPlain`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/appconfig/dropin.go:ensureDropInDir`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/appconfig/dropin.go:hasPending`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/appconfig/dropin.go:unitDirs`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `internal/appconfig/rootread.go:rootRead`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/appconfig/stamped.go:StampShape`: reads +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/appconfig/stamped.go:Stamped`: reads +registry:App, +registry:Kind ×2, +registry:Status ×2, +registry:Unit; written legacy, accepted-legacy, frozen
- new `internal/appconfig/stamped.go:stampShapeReason`: reads +registry:Addr, +registry:Addrs, +registry:Hibernate, +registry:Socket, +registry:Unit ×3; written legacy, accepted-legacy, frozen
- new `internal/appconfig/stamped.go:stampedForDelivery`: reads +registry:Backing, +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/appconfig/stamped.go:unitDelivered`: reads +registry:Backing, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/appconfig/sync.go:finishHost`: reads +registry:Hibernate, +registry:Host ×7, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/appconfig/sync.go:prepareHost`: reads +file:ReadFile, +registry:App ×4, +registry:Environment ×2, +registry:Host ×11, +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/appconfig/syncexec.go:BlockedStamps`: reads +registry:App, +registry:Environment, +registry:Host ×7, +registry:Unit ×6, +whole:Route ×8; written legacy, accepted-legacy, frozen
- new `internal/appconfig/unitsync.go:applyStamped`: reads +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/appconfig/unitsync.go:planStamped`: reads +registry:Host ×7, +registry:Unit ×3, +whole:Route ×6; written legacy, accepted-legacy, frozen
- new `internal/appconfig/unitsync.go:prepareStamped`: reads +registry:Host ×14, +registry:Unit, +whole:Route ×4; written legacy, accepted-legacy, frozen
- new `internal/appconfig/unitsync.go:stampedPlan.declaredHostRefusal`: reads +registry:Backing, +registry:Host ×5, +registry:Unit, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:InstallNamedUnits`: reads +file:Open, +file:OpenFile; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:RunSystemNamedUnits`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:daemonReload`: reads +file:Command; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:lockConfigSync`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:probeUnits`: reads +file:Command; written legacy, accepted-legacy, frozen
- new `internal/host/unitops.go:systemctlRestartUnit`: reads +file:Command; written legacy, accepted-legacy, frozen
- new `internal/rootstate/file_linux.go:OpenTrustedDirFrom`: reads +file:Fstat, +file:OpenFile; written legacy, accepted-legacy, frozen
- new `internal/rootstate/file_linux.go:OpenTrustedFileFrom`: reads +file:Fstat; written legacy, accepted-legacy, frozen
- reads `cli.go:runAdd`: -file:Open, +registry:Unit ×2, +whole:Route ×2; keeps legacy, task accepted-legacy
- reads `cli.go:unitRail`: +registry:Unit, +whole:Route ×2; keeps legacy, task accepted-legacy
- reads `internal/appconfig/routefingerprint.go:ConfigRouteFingerprints`: -registry:Backing, +registry:Unit; keeps legacy, task accepted-legacy
- reads `internal/appconfig/sync.go:SyncWithCallbacks`: +registry:Host ×9, +registry:Unit, +whole:Route ×10; keeps legacy, task accepted-legacy
- reads `internal/appconfig/syncexec.go:execRouteBase`: +registry:Unit; keeps legacy, task accepted-legacy

Seal: `fb7cd756f7c3eb2dc019c8fd55fea5475e2df7ee3305fbc693ae669f257f374f` → `d92c9d40eb2a9e66c859e2fe6df3af10a1b9d3a83b1d717ec928cb432eebb1aa`.

Overlay: `internal/provision/testdata/plan14-root-reads-named-unit-delivery-114.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
