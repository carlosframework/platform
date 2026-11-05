# Census approval: agent-start-demo-analytics-fix

Ruling `census-ruling-agent-start-demo-analytics-fix`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/analytics.go` `Edge.observeAnalytics` | body | unchanged (4) | analytics.go:121 also refuses requests whose Host is a reserved demo name (demoAuthority/demoReserved over already-loaded demo config); only suppresses an observation, no new read, open or follow. |

Envelopes re-pinned: `internal/analytics`, `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/analytics.go` `Edge.observeAnalytics`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- reads `internal/edge/analytics.go:Edge.analyticsEnabled`: +registry:Host; keeps legacy, task accepted-legacy

Seal: `f9a2c93d8237229de3623f097004da568ab0cb70a499bb3526b7249efde0f3cd` → `89841c50d08090185e24cb03c6bb4878ab8a4ccb84b7d2f0113f88b617df8026`.

Overlay: `internal/provision/testdata/plan14-root-reads-agent-start-demo-analytics-fix.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
