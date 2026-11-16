# Census approval: audit-aws-timeouts

Ruling `census-ruling-audit-aws-timeouts`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/movesstore.go` `probeStore` | body | unchanged (1) | body: builds the same T4 probe client via probeStoreOptions (same delivered credentials, region, endpoint, checksums) with HTTPClient rootaws.BoundedHTTPClient(); operations and reads unchanged, no new root read |

Envelopes re-pinned: `internal/host`, `internal/rootaws`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/movesstore.go` `probeStore`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/rootaws/stall.go:idleBody.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `internal/rootaws/stall.go:progressConn.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen

Seal: `d4d3f367ca135da40d2c392d22b51669281d2d8268c0a5aa22ebf738cbe65080` → `c3e74a3069651a7ae638b2ecba5e38c4dbaec2831865318a52f254b5a041160f`.

Overlay: `internal/provision/testdata/plan14-root-reads-audit-aws-timeouts.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
