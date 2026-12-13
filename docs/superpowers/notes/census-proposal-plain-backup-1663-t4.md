# Census approval: plain-backup-1663-t4

Ruling `census-ruling-plain-backup-1663-t4`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/boxself`, `internal/host`, `internal/plaincopy`, `internal/plans`, `internal/provision`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/plaincopy/planfile.go:PlanAllows`: reads +file:ReadAt, +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/plaincopy/planfile.go:type PlanAccount`: reads +file:ReadAt; written legacy, accepted-legacy, frozen
- reads `internal/host/plans_pass.go:plansPass`: +file:ReadAt; keeps legacy, task accepted-legacy

Seal: `bfbba65b718d3d83f78c90934b047fd1128575bb1d037a23b53904c36fc1791c` → `1b2101992e1886732b8df16af59319474b48bbc8ba9f45b5986f691a9e20dd9e`.

Overlay: `internal/provision/testdata/plan14-root-reads-plain-backup-1663-t4.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
