# Census approval: design-console-secrets

Ruling `census-ruling-design-console-secrets`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/appconfig/syncexec.go` `AwaitingRestart` | sites | -registry:App, -registry:Environment ×5, -registry:Host ×12, -registry:Unit, -whole:Route ×4 | now a projection of ClassifyWrite (reach.go): the per-route reach and resolution moved there unchanged; Pending() rebuilds today's Hosts/Unresolved/Undelivered/Blocked from the old notice's own rules; read sites moved out, none added |
| `internal/appconfig/syncexec.go` `SyncExecWithCallbacks` | sites | -registry:Host, -whole:Route | the <host>.config collision set is built by routeHostSet (shared with the classifier) instead of inline; same rows read, same skip; no read site added |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/rollout`, `internal/status`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/appconfig/syncexec.go` `AwaitingRestart`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-team-scoped-credentials;basis=team-scoped credentials (#449 §3): a route bound to an OWNED environment bundle is skipped for a default-bundle write (it reads none of it) and its exec_delivery is resolved through standaloneDefault (no inheritance); the same bundle reads as before, no read site added;rev3=census-ruling-named-unit-delivery-114;basis=stamped routes (stampedForDelivery) in the notice: a BlockedStamps reason reported after the environment narrowing and the owned-environment boundary, the default bundle loaded for a stamped route whatever the exec-delivery opt-in and the instance overlay loaded through the loader the pass already uses, a failure of either reported Unresolved, an un-opted addr route reported Undelivered; reads Host, Environment and whole Route of rows already listed; no new bucket key
- `internal/appconfig/syncexec.go` `SyncExecWithCallbacks`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-moves-offline-fixes;basis=route-and-input (J1,J4, main's disposition); the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos), through syncExecSerialized: main's body, with a nested row whose write found no instance directory named and skipped (errInstanceDirAbsent, WhenInstanceDirAbsent) instead of failing the pass, and each in-scope host reported done or not done (WithHostOutcome) once the pass has gone through every route; no new read site;rev3=PROPOSED-s3-change-index;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=the scoped pass's route filter (WithRouteFilter, syncOptions.kept) is checked in its three route loops, so a route the filter leaves out is out of scope before anything is read for it; three whole-Route sites added, each passing rt to kept; no bucket or file read added;rev3=census-ruling-team-scoped-credentials;basis=team-scoped credentials (#449 §3): checkOptedIn's default-bundle thunk answers no default bundle for an OWNED environment bundle, so its exec_delivery is its own and never inherited; the same bundle reads as before, no read site added;rev3=census-ruling-named-unit-delivery-114;basis=the stale-file notice loop gains the stamped case: os.Stat of ConfigEnvPath(dataDir, rt), the path the exec-addr case already stats, and a notice line; no write, no new path

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/appconfig/reach.go:ClassifyWrite`: reads +registry:App, +registry:Environment ×5, +registry:Host ×18, +registry:Status ×3, +registry:Unit ×3, +whole:Route ×9; written legacy, accepted-legacy, frozen
- new `internal/appconfig/reach.go:reachShape`: reads +registry:Backing, +whole:Route ×5; written legacy, accepted-legacy, frozen
- new `internal/appconfig/syncexec.go:routeHostSet`: reads +registry:Host, +whole:Route ×2; written legacy, accepted-legacy, frozen

Seal: `d467adec3d86ae220afe98269aa226e87adba1b83e31eda214ceea0f02720a98` → `ba2d479f7176757f8c8a4e251c498854a2ae092509ff77d9786f79d10c503c19`.

Overlay: `internal/provision/testdata/plan14-root-reads-design-console-secrets.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
