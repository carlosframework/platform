# Census approval: block-probes-exceptions

Ruling `census-ruling-block-probes-exceptions`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/edge`, `internal/edgeguard`, `internal/host`, `internal/telemetry`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/telemetry/telemetry.go:UpdateIf`: reads +file:Read; written legacy, accepted-legacy, frozen
- quiet `internal/telemetry/telemetry.go:Update`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `ef34957e35617f05a57e935c639b92982a29648a6fb841e0a562b31527ff5496` → `466bac394320187f0460b1285309d75d5387049053ec803ce0daf8e31215a8a1`.

Overlay: `internal/provision/testdata/plan14-root-reads-block-probes-exceptions.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
