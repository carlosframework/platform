# Census approval: dr1-left-link

Ruling `census-ruling-dr1-left-link`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/host`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/release/adopt.go:unstampedPlannedRow`: reads +registry:Backing, +registry:Unit, +registry:Version; written legacy, accepted-legacy, frozen
- reads `internal/release/adopt.go:adoptHost`: +registry:Host ×2, +registry:PrevVersion, +whole:Route; keeps authority, task B3,E1,E2,E3,E4,J1

Seal: `7247af7f4de84593d83c6f60c0147d0a04836146197dd60c2ed2bf78919cad22` → `160744b3062d0ab9a0cb3c7be3a391ae38cf89ffe410ddd5d179e0c3cb509b66`.

Overlay: `internal/provision/testdata/plan14-root-reads-dr1-left-link.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
