# Census approval: fleet-update-hold

Ruling `census-ruling-fleet-update-hold`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/host`, `internal/hostactors`, `internal/hostfloor`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Seal: `96487fabb7fdc93cd86b17188c145350d7248d67cd5928c10142f997b5a19c61` → `96487fabb7fdc93cd86b17188c145350d7248d67cd5928c10142f997b5a19c61`.

Overlay: `internal/provision/testdata/plan14-root-reads-fleet-update-hold.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
