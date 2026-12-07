# Census approval: ha-gens-plan-floor-1762

Ruling `census-ruling-ha-gens-plan-floor-1762`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/grouproll/plan.go` `Engine.Plan` | body | unchanged (1) | #1762: reports floor_config for a generations_floor without the floor config; where the floor step maps (a release key, ha_floor, data_bucket and data_prefix), checks the candidate release via planReleaseFloors (releaseForSHA over the signed router pointers the floor step already reads); the operator CLI, no root input; no new kind of read |

Envelopes re-pinned: `internal/grouproll`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/grouproll/plan.go` `Engine.Plan`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-group-roll-verb;basis=reads provider-observation.json from the operator's own 0700 state directory;rev3=census-ruling-group-verb-followups;basis=a missing or unreadable provider-observation.json is refused as observation instead of passing the read error through (same file, same read);rev3=census-ruling-group-observation-carry;basis=the same observation read and the same carry-over rule as preflight (two template_data provider reads); no new file read, nothing written

Seal: `0ff0045520d3e60e561ac4864bf290de4c66c8f01167d4535b2ef2385c524f14` → `abc872016354cc425067b5738b131e9844192315ae2ffda2c168d43d99fa7cab`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-gens-plan-floor-1762.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
