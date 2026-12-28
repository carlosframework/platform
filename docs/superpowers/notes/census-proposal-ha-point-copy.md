# Census approval: ha-point-copy

Ruling `census-ruling-ha-point-copy`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/hawake.go` `ExecBackend.restoreHAGenerations` | body | unchanged (7) | a comment only: why nothing is kept after an operator's point, which now leaves the marker unclean; no statement and no read changed (#2192) |

Envelopes re-pinned: `internal/activator`, `internal/lease`, `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/hawake.go` `ExecBackend.restoreHAGenerations`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-ha-generations;basis=new (Task 5): the generations take on the wake: StartGeneration over the data bucket (head.json, the predecessor generation's listing and server-side copies into g-<N>), the keep rule (only when head names the marker holder's generation), RestoreTake from g-<N>, files restore and fence, Switch, all before spawn; data-bucket objects written only by holders of this host's lease;rev3=census-ruling-ha-small-fixes;basis=keptBaseline now says whether the marker's own files manifest could be had; when it could not, the kept copy is set aside and the wake restores from the store as an unkept one does (#2179); no read added

Seal: `6c1f57676c1d3d3ff006008dd63be4438b67845dbdfa0aee3f9675abb7bc0124` → `d548717c4ade8b70c57f7549e92a64e0908b690caa1c9d595f9ea42578c4ec99`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-point-copy.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
