# Census approval: plain-backup-1663-t6

Ruling `census-ruling-plain-backup-1663-t6`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/plaincopy`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/plaincopy/verdict.go:readVerdict`: reads +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `22798b936e9f7b9b641dd415b4a2d7d9d00c87a0e28f14a05c9ccb58c33371f3` → `9387329cc16408fc7006009fb0cde954b0103d9b71343f3bf18d8135568a0b71`.

Overlay: `internal/provision/testdata/plan14-root-reads-plain-backup-1663-t6.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
