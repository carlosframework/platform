# Census approval: config-new-first-1653

Ruling `census-ruling-config-new-first-1653`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/appconfig`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/confignew.go:configNew`: reads +file:Lstat, +registry:Host, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/host/confignew.go:passLegs.hostsBefore`: reads +registry:Host, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/host/confignew.go:passLegs.newConfigFirst`: reads +registry:Host ×2, +whole:Route ×2; written legacy, accepted-legacy, frozen

Seal: `594b9e8f940d929bc1d03df932952bde791955b8a8f9dde37ee9c7cd7b2a0042` → `af91f62a3bddb72188801f27302643b160b6a6fbdf312315490407fad1f901ac`.

Overlay: `internal/provision/testdata/plan14-root-reads-config-new-first-1653.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
