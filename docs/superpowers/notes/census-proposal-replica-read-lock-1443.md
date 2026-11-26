# Census approval: replica-read-lock-1443

Ruling `census-ruling-replica-read-lock-1443`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Seal: `4d4fdb77961d811bcfeae751b17089f0104d2333923a15b4c1ab5cc05d58d89f` → `4d4fdb77961d811bcfeae751b17089f0104d2333923a15b4c1ab5cc05d58d89f`.

Overlay: `internal/provision/testdata/plan14-root-reads-replica-read-lock-1443.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
