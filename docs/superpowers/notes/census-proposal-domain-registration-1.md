# Census approval: domain-registration-1

Ruling `census-ruling-domain-registration-1`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/registrar`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `domains_buy_cli.go:readDomainContact`: reads +file:Open, +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `df8bf8056d80b9d78edc957fe7f2adbc75885e15f581e58167768346c4e05771` → `8e7126042fef8cc99899a29e9e06c22763a24b6677110144035ec57fcc2de23e`.

Overlay: `internal/provision/testdata/plan14-root-reads-domain-registration-1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
