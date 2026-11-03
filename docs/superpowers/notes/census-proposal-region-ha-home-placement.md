# Census approval: region-ha-home-placement

Ruling `census-ruling-region-ha-home-placement`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/wakeplacement.go` `homeMap.wakeSnapshot` | body | unchanged (3) | none: accepts the omitted/empty home placement, refuses explicit null; same in-memory fold reads, no new read |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/wakeplacement.go` `homeMap.wakeSnapshot`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p1b3a;basis=Project cold-wake candidates from one immutable cached edges fold using the local route's canonical host, release.RouteAccount and app. Reads only in-memory route fields, cached publication additions and mirrored signing keys; no filesystem, registry, store or root authority added. Reject malformed placement evidence independently of the unchanged holder decoder; preserve explicit local safety denials even when stale.

Seal: `66a5df05f18f70c3162ad05aa316c1e69c0f053d54f8b682262c266d6aa50772` → `b0304f75d2c5f1b9818d0f282b89c00c00b33e3f9bf974031687527c191fb161`.

Overlay: `internal/provision/testdata/plan14-root-reads-region-ha-home-placement.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
