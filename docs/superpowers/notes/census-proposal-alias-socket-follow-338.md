# Census approval: alias-socket-follow-338

Ruling `census-ruling-alias-socket-follow-338`. The independent reviewer approves or rejects every change below, 13 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/host`, `internal/registry`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/aliassocket.go:liveSocket`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/host/aliassocket.go:repairPlatformAliases`: reads +registry:Account ×2, +registry:App ×3, +registry:Host ×12, +registry:Platform ×2, +registry:Socket ×11, +whole:Route ×13; written legacy, accepted-legacy, frozen
- new `internal/host/layoutleg.go:aliasLayout`: reads +registry:Socket ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/aliassocket.go:Registry.RepointPlatformSocket`: reads +file:Exec, +registry:Host ×2, +registry:Platform, +registry:Socket ×6, +whole:Route ×5; written legacy, accepted-legacy, frozen
- new `internal/registry/aliassocket.go:Registry.inImmediateTx`: reads +registry:remote, +whole:claimTransaction, +whole:remoteClient; written legacy, accepted-legacy, frozen
- new `internal/registry/aliassocket.go:carriesAliases`: reads +registry:App, +registry:Platform, +registry:Socket; written legacy, accepted-legacy, frozen
- new `internal/registry/aliassocket.go:carryAliasesTx`: reads +file:Exec, +registry:Account, +registry:App, +registry:Host ×2, +registry:Socket ×3, +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/registry/aliassocket.go:sameTenant`: reads +registry:Account ×2, +registry:App ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:upsertRoute`: reads +file:Exec, +whole:Route; written legacy, accepted-legacy, frozen
- reads `internal/host/layoutleg.go:layoutStatusReport`: +registry:Hibernate, +registry:Host, +registry:Platform, +registry:Socket, +whole:Route; keeps diagnostic, task H3
- reads `internal/host/layoutleg.go:unmanagedLayoutReport`: +registry:Hibernate, +registry:Host, +registry:Platform, +registry:Socket, +whole:Route; keeps diagnostic, task H3
- reads `internal/registry/registry.go:Registry.SetInstancePaths`: -registry:sql ×2, +whole:Route ×2; keeps legacy, task accepted-legacy
- reads `internal/registry/registry.go:Registry.Upsert`: -file:Exec, +registry:Host ×3, +registry:Platform, +registry:Socket ×2, +whole:Route ×7; keeps authority, task E3

Seal: `f4e36134015ec6d09bada7be500c8faad22450afda12d033a8e3e24b1e8bb361` → `5192052a23d2fdd6f5d48b5617fe28a9bb03458e1e931c060fbdc42c3d627927`.

Overlay: `internal/provision/testdata/plan14-root-reads-alias-socket-follow-338.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
