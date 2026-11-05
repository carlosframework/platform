# Census approval: region-ha-p3b2-ops

Ruling `census-ruling-region-ha-p3b2-ops`. The independent reviewer approves or rejects every change below, 8 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `infra/modules/region-group-operator-document`, `infra/modules/region-group-operator-document/tests`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/region-group-operator-document/harness-pattern.txt:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/main.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/outputs.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/tests/document.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/text.json:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/tool-pattern.txt:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/variables.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-group-operator-document/versions.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `6462853d58331c23d0b2f9ee3b52ccec5198b061d864cc97ba6e7b931017f02a` → `f9a2c93d8237229de3623f097004da568ab0cb70a499bb3526b7249efde0f3cd`.

Overlay: `internal/provision/testdata/plan14-root-reads-region-ha-p3b2-ops.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
