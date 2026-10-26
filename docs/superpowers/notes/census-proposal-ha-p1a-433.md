# Census approval: ha-p1a-433

Ruling `census-ruling-ha-p1a-433`. The independent reviewer approves or rejects every change below, 8 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/agent.go` `provisionTickConfig` | body | unchanged (2) | the agent (carlos-edge.service, user carlos) and the edges file loop's eligibility: the same CARLOS_POOLS read, now parsed by provision.ParseBoxPools (internal/provision, envelope re-pinned), the one parser boxPools also uses. "@shared" (provision.SharedPoolToken, never a valid pool name) is the shared "" pool; other tokens are literal as before; empty elements and repeats dropped. No read added. |
| `internal/registry/registry.go` `Registry.List` | body | unchanged (16) | the registry's SQLite side as carlos (agent, registry child, and root's read-only registry child via openServiceRegistryReadOnly): calls readCols on the same connection before the same SELECT ... FROM routes ORDER BY host. A read-write registry gets routeCols unchanged; a read-only one gets routeCols with any column routeAddedColumns adds that the table lacks read as its migration default ("0 AS ha"), so root's egress naming and source work before the new agent migrates (#433). Decides nothing; no read added. |
| `internal/registry/registry.go` `Registry.Get` | sites | +registry:sql | same identities as List: +registry:sql is r.sql handed to readCols, the same connection the SELECT already used; same SELECT ... WHERE host = ? with the select list readCols returns (routeCols for a read-write registry). Root's instanceRegistryHostApp and instanceRegistryHostRuntime read Get through the read-only child and now work before the migration too. |

Envelopes re-pinned: `internal/host`, `internal/instancectl`, `internal/provision`, `internal/registry`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/host/agent.go` `provisionTickConfig`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/registry/registry.go` `Registry.List`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-instance-egress-sizes-328-329;identity=the registry's SQLite side, as carlos: in the agent (/opt/carlos/carlos agent, carlos-edge.service) and in the registry child (carlos __registry-child, which a root pass forks as the service user), and now also in the read-only registry child (carlos __registry-child read-only, which root's instance control forks as the service user through openServiceRegistryReadOnly);basis=#328 plan 2 Task 13 fix (4e7bbc4b): a read-only registry (OpenReadOnly sets readOnly) lists over its own mode=ro, query_only connection (registry:sql, one site, r.sql) instead of a fresh sql.Open on its path, which opens read-write; registry:readOnly (one site) is the branch on that flag. A read-write registry keeps main's fresh connection. The same SELECT of routeCols from routes; it serves root's egress source (listRegistryReadOnly) every row; it decides nothing
- `internal/registry/registry.go` `Registry.Get`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/instancectl/peer_linux.go:systemdEdgeMainPID`: reads +file:CommandContext; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:Registry.readCols`: reads +file:Query, +registry:readOnly; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:addedColumn.spec`: reads +registry:Default, +registry:Name, +registry:Type; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:addedRouteColumnDefaults`: reads +registry:Default, +registry:Name, +whole:addedColumn; written legacy, accepted-legacy, frozen
- other `changed registry schema`: closed only if it is the registry schema (re-pinned)
- quiet `internal/instancectl/peer_linux.go:productionPeerOK`: reads nothing now; retired while it reads nothing (or its row keeps no sites)
- reads `internal/registry/claimrows.go:Registry.migrateClaimOwnership`: +registry:Claim, +whole:addedColumn; keeps legacy, task accepted-legacy
- reads `internal/registry/registry.go:Registry.migrate`: +registry:Claim, +whole:addedColumn; keeps legacy, task accepted-legacy

Seal: `5192052a23d2fdd6f5d48b5617fe28a9bb03458e1e931c060fbdc42c3d627927` → `f8acbc0dd8828636e3f73d9afd0e539d3dfd1346e0232d91903c33d6eb27d820`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-p1a-433.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
