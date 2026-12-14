# Census approval: restart-drain-1943

Ruling `census-ruling-restart-drain-1943`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/activator`, `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/activator/backend_unit.go:SplitBackend.StoppedOutside`: reads +file:Exec; written legacy, accepted-legacy, frozen

Seal: `f1a3aa9501b75c3a602630cfb6d828dac21ad7238f0c42dcfc9739bb0d1f82da` → `f97b6b2fc51d4ef62f396588ad16186d118ddbda927a33867f5f532531cec2e9`.

Overlay: `internal/provision/testdata/plan14-root-reads-restart-drain-1943.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
