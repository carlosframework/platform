# Census approval: wake-reload-2009

Ruling `census-ruling-wake-reload-2009`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/instancectl`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/instancectl/gen_cleanup_linux.go:removePlainGenDropIn`: reads +file:Openat2 ×2; written legacy, accepted-legacy, frozen

Seal: `cdfd0e20fd554b07df08ce737b424ab68c7102f11efaa1fb57e1398708ca5fba` → `57467b10069b221a7a8c6c1539f514f6b486a59ea21cd043c1abe324f0987490`.

Overlay: `internal/provision/testdata/plan14-root-reads-wake-reload-2009.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
