# Census approval: team-scoped-credentials

Ruling `census-ruling-team-scoped-credentials`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `appconfig_cli.go` `const envUsage` | body | unchanged (1) | team-scoped credentials (#449 §5): the usage text names the three owner verbs adopt, release and fork and says what an owned environment is; a constant string the CLI prints, no read |
| `internal/appconfig/syncexec.go` `AwaitingRestart` | body | unchanged (15) | team-scoped credentials (#449 §3): a route bound to an OWNED environment bundle is skipped for a default-bundle write (it reads none of it) and its exec_delivery is resolved through standaloneDefault (no inheritance); the same bundle reads as before, no read site added |
| `internal/appconfig/syncexec.go` `SyncExecWithCallbacks` | body | unchanged (60) | team-scoped credentials (#449 §3): checkOptedIn's default-bundle thunk answers no default bundle for an OWNED environment bundle, so its exec_delivery is its own and never inherited; the same bundle reads as before, no read site added |
| `internal/relay/serve.go` `Serve` | body | unchanged (1) | team-scoped credentials (#449 §3a): the authority sweep ends an allocation by its binding's own incarnation (Authority.LookupIncarnation), so an owned environment's identity, a second entry for the app at its own incarnation, survives while the record carries it and ends when a release drops it; the same control/relay.json read, no read site added |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/relay`, `internal/release`, `internal/svcrole`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `appconfig_cli.go` `const envUsage`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/appconfig/syncexec.go` `AwaitingRestart`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/appconfig/syncexec.go` `SyncExecWithCallbacks`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-moves-offline-fixes;basis=route-and-input (J1,J4, main's disposition); the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos), through syncExecSerialized: main's body, with a nested row whose write found no instance directory named and skipped (errInstanceDirAbsent, WhenInstanceDirAbsent) instead of failing the pass, and each in-scope host reported done or not done (WithHostOutcome) once the pass has gone through every route; no new read site;rev3=PROPOSED-s3-change-index;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=the scoped pass's route filter (WithRouteFilter, syncOptions.kept) is checked in its three route loops, so a route the filter leaves out is out of scope before anything is read for it; three whole-Route sites added, each passing rt to kept; no bucket or file read added
- `internal/relay/serve.go` `Serve`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `9e0c4a0c3c5299f68a046e989f49f35cfd2af82dbc76f2e5f00d15512f101a9d` → `b6f3a369ca91563f1d28a9855b242125fab0e3215066c0fd88a93d731459e43b`.

Overlay: `internal/provision/testdata/plan14-root-reads-team-scoped-credentials.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
