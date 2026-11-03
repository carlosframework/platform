# Census approval: design-pdf-service

Ruling `census-ruling-design-pdf-service`. The independent reviewer approves or rejects every change below, 6 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `system.go` `runSystem` | body | unchanged (0) | add dispatch for carlos system pdf; no new reads |
| `system.go` `systemVerb` | body | unchanged (0) | add recognition for carlos system pdf; no new reads |

Envelopes re-pinned: `.`, `infra/modules/pdf-host`, `infra/modules/pdf-host/tests`, `internal/plans`, `internal/release`, `internal/svcrole`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `system.go` `runSystem`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops the claims case (host.RunSystemClaims, deleted); every other branch unchanged; no read added;rev3=census-ruling-nearest-region-a;basis=adds the hosts-used family to the system dispatch (carlos system hosts-used status, one GET of a console door as the operator); every existing command branch unchanged; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops the "join" case (host.RunSystemJoin, deleted with internal/host/joinroot.go, its only caller) and its line in the usage text; every other branch unchanged; no read added;rev3=census-ruling-named-unit-delivery-114;basis=the system verb dispatch gains named-units, routed to host.RunSystemNamedUnits; no read of its own
- `system.go` `systemVerb`: authority, task B,C,D,F,G,J4. Basis: rev3=census-ruling-self-serve-moves-1;identity=explicit operator CLI uid 0;basis=adds the lifetimes family to the system dispatch (carlos system lifetimes cutover, a console door call as the operator); every existing command branch unchanged;rev3=census-ruling-claims-cleanup-r2;basis=claims cleanup R2: drops "claims" from the verb list, so it now falls to the unknown-verb message; no read added;rev3=census-ruling-nearest-region-a;basis=adds "hosts-used" to the verb list, routed to runSystemHostsUsedVerb; no read added;rev3=census-ruling-region-ha-p1a;basis=explicit operator CLI and root units, uid 0: drops "join" from the verb list, so `carlos system join` now falls to the unknown-verb message; no read added;rev3=census-ruling-named-unit-delivery-114;basis=the known-verb list gains named-units; no read of its own

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/pdf-host/main.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/outputs.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/pdf-init.sh.tftpl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/tests/pdf_host.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/variables.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/versions.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `7e30dee4fb52370555ad173512d7f03782f0fbed725a8a6bf4f7e31f52c23668` → `09ad1d7267b9598c64e89ec0faa7b18839c785c5c63905b398afe681cf9777c6`.

Overlay: `internal/provision/testdata/plan14-root-reads-design-pdf-service.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
