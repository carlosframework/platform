# Census approval: tunnel-websockets

Ruling `census-ruling-tunnel-websockets`. The independent reviewer approves or rejects every change below, 5 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/apperr`, `internal/edge`, `internal/tunnelclient`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/edge/edge.go:loginPassesThrough`: reads +registry:Gate ×2, +registry:Host ×2, +whole:Route ×4; written legacy, accepted-legacy, frozen
- new `internal/tunnelclient/upgrade.go:UpgradeConn.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `internal/tunnelclient/upgrade.go:upgradedConn.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- reads `internal/edge/edge.go:Edge.Reload`: +registry:Account, +registry:App, +registry:Tunnel; keeps legacy, task accepted-legacy
- reads `internal/edge/edge.go:Edge.ServeHTTP`: +file:ReadAll, +registry:Gate, +whole:Route; keeps legacy, task accepted-legacy

Seal: `1379d066c8dd2335d95d5f6e9c7bce65ff57f00b2b287a308d9b3f47911ae5e7` → `949bc734a293366e6b2700244af5110dd6e84b5432023e991c09e806afd62483`.

Overlay: `internal/provision/testdata/plan14-root-reads-tunnel-websockets.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
