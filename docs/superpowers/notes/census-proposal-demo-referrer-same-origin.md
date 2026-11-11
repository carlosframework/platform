# Census approval: demo-referrer-same-origin

Ruling `census-ruling-demo-referrer-same-origin`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Seal: `44b11f63c98595a70e62124034bdf5185c5a58561e99e3e269141557cf13880f` → `44b11f63c98595a70e62124034bdf5185c5a58561e99e3e269141557cf13880f`.

Overlay: `internal/provision/testdata/plan14-root-reads-demo-referrer-same-origin.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
