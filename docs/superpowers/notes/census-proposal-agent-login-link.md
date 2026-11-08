# Census approval: agent-login-link

Ruling `census-ruling-agent-login-link`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `authpending.go:readPendingLogins`: reads +file:ReadDir, +file:ReadFile; written legacy, accepted-legacy, frozen
- new `authpending.go:savePendingLogin`: reads +file:CreateTemp; written legacy, accepted-legacy, frozen

Seal: `3dc3f6657527133a251c028772315bdd333b04c318fbbc6d90ef5047f15408ed` → `e820ef22ac677cd49aa9ca3f70d6bca9dea061bce3184ca86f0a3fc98f8de0eb`.

Overlay: `internal/provision/testdata/plan14-root-reads-agent-login-link.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
