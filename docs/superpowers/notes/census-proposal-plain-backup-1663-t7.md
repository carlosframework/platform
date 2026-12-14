# Census approval: plain-backup-1663-t7

Ruling `census-ruling-plain-backup-1663-t7`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/ops/plainprobe.go:plainProbe.read`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/ops/plainverify.go:readPlainProbe`: reads +file:Open, +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `8533c6e96ddfa0a236cfa4e05f3114267a975348d7702eaebc79716d519b7aa0` → `0fcb019a0eb99ddde2a7aa51f51327d1117ba5e628fcfd4cc6d20816107b5fa0`.

Overlay: `internal/provision/testdata/plan14-root-reads-plain-backup-1663-t7.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
