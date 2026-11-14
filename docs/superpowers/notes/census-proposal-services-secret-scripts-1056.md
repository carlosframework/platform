# Census approval: services-secret-scripts-1056

Ruling `census-ruling-services-secret-scripts-1056`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `appconfig_cli.go:parseSecretsArgs`: reads +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `5603979dfa1a34a1b30784d1f9252f20b0ed95c114bde54e8b173f9262fe8f46` → `183a9ccd8e8bd29ba677833142ec79bf4a9055b6a39e8da2bf4baa1616793da2`.

Overlay: `internal/provision/testdata/plan14-root-reads-services-secret-scripts-1056.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
