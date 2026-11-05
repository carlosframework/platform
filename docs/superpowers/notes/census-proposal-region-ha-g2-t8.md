# Census approval: region-ha-g2-t8

Ruling `census-ruling-region-ha-g2-t8`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Seal: `05f08edeb46837a18f1abca302ad21d8c7782edef8af00cc4082f5ed4ea35ad6` → `05f08edeb46837a18f1abca302ad21d8c7782edef8af00cc4082f5ed4ea35ad6`.

Overlay: `internal/provision/testdata/plan14-root-reads-region-ha-g2-t8.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
