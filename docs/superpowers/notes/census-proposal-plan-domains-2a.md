# Census approval: plan-domains-2a

Ruling `census-ruling-plan-domains-2a`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`.

Removed units: the scan finds neither the declaration nor any of its sites.

| unit | recorded disposition | basis | what changed |
|---|---|---|---|
| `domains_buy_cli.go` `readDomainContact` | legacy, task accepted-legacy | accepted-legacy;rev3=census-ruling-domain-registration-1;basis=new: reads the --contact-file the person running carlos names, as that person; no root, no tenant or app input | removed: renamed to readContactFile in the same file (same reads, error words passed in); not deleted |

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

A removed unit's recorded disposition and basis are in its table above. For a removed unit or a retired envelope, confirm from the diff that the code is deleted and not moved: a read that moved shows on this card as a change to the unit that took it, and a unit moved whole shows as a new unit, a decision. Reject if a check, refusal or validation that root relies on goes with the deleted code and its callers' changes on this card do not account for that.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `domains_buy_cli.go:readContactFile`: reads +file:Open, +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `6c3e03c493dbca78fc128355f071caa2b2d5f22674b98994cd85a0cf63d40ca8` → `89f2b0e097f2de04bcef403f0b4aaa7a56a17dc7d0000a87993f033e268fc2fa`.

Overlay: `internal/provision/testdata/plan14-root-reads-plan-domains-2a.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
