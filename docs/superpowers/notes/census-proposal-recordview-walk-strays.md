# Census approval: recordview-walk-strays

Ruling `census-ruling-recordview-walk-strays`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/haingress.go` `publishHAIngressSnapshot` | body | unchanged (1) | calls the new haIngressRoutesOf, which runs sn.HAIngressRoutes unchanged under a recover that turns a panic into the publication error; no new read |

Envelopes re-pinned: `internal/host`, `internal/provision`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/haingress.go` `publishHAIngressSnapshot`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-g2-fixes;basis=Ignore older snapshot epochs and publish the complete cached record view for the configured region; new indirect cached record/manifest reads, no live fallback.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/haingress.go:haIngressRoutesOf`: reads +whole:Route; written legacy, accepted-legacy, frozen

Seal: `c566f93a6751a5c801787d2b0c6d965301af68fcf6d3a288d762f08be90f3248` → `594b9e8f940d929bc1d03df932952bde791955b8a8f9dde37ee9c7cd7b2a0042`.

Overlay: `internal/provision/testdata/plan14-root-reads-recordview-walk-strays.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
