# Census approval: wake-reload-2009

Ruling `census-ruling-wake-reload-2009`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/instancectl`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/instancectl/gen_cleanup_linux.go:removePlainGenDropIn`: reads +file:Openat2 ×2; written legacy, accepted-legacy, frozen

Seal: `0e3f84d429950807ccf650876f0f2539f0197ece397b5f87606fa7bc070128d1` → `0002c55c49345a945a9ce9f9a8b73ea1c601dcd845f2b11e208ac195903e58ce`.

Overlay: `internal/provision/testdata/plan14-root-reads-wake-reload-2009.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
