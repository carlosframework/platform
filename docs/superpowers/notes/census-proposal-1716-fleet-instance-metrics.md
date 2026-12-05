# Census approval: 1716-fleet-instance-metrics

Ruling `census-ruling-1716-fleet-instance-metrics`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `cli.go` `const statusUsage` | body | unchanged (1) | Help text only: the --instances paragraph describes fleet boxes, the 48h mean/peak and requests per hour; no read added |

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `cli.go` `const statusUsage`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `c8df92b7924b3ffee2f5d4bb6b0abdff2093992a049636ad96de5883c39e5646` → `4e43c8637e3d599833b3b29fa4314f547a243304aa2c489361296b9ea6c3eb4d`.

Overlay: `internal/provision/testdata/plan14-root-reads-1716-fleet-instance-metrics.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
