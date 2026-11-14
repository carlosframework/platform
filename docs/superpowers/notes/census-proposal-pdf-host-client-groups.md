# Census approval: pdf-host-client-groups

Ruling `census-ruling-pdf-host-client-groups`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/pdf-host/main.tf` `external` | body | unchanged (1) | Adds data.aws_security_group.additional_client keyed by list position and admits those groups on TCP 3000 beside the client group; a precondition refuses a group outside the client VPC. No new root read; box, role and fence unchanged. |
| `infra/modules/pdf-host/tests/pdf_host.tftest.hcl` `external` | body | unchanged (1) | Mock tests: standby admitted, other-VPC refused, malformed refused, duplicates collapse. |
| `infra/modules/pdf-host/variables.tf` `external` | body | unchanged (1) | New optional input additional_client_security_group_ids (list of sg ids, default empty, validated). No new read. |

Envelopes re-pinned: `infra/modules/pdf-host`, `infra/modules/pdf-host/tests`, `infra/modules/pdf-host/tests/computed`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/pdf-host/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-design-pdf-service;basis=OpenTofu module source defining the PDF engine box, security group and SSM-only role; never read by the CARLOS root binary or a box agent at runtime
- `infra/modules/pdf-host/tests/pdf_host.tftest.hcl` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-design-pdf-service;basis=mock-provider tests cover loopback names, mapped IPv6 and userinfo, case-insensitive HTTP, public hostname boundaries and the case-sensitive file exemption; retain private engine-port, metadata/fence retry and Docker memory checks; no live infrastructure calls; never read by the CARLOS root binary or a box agent at runtime
- `infra/modules/pdf-host/variables.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-design-pdf-service;basis=OpenTofu module inputs now reject memory_max below 6 MiB while retaining whole MiB/GiB validation; never read by the CARLOS root binary or a box agent at runtime

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/pdf-host/tests/computed.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/pdf-host/tests/computed/main.tf:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `94ccbabaf19c3a449cec248a0c32fcc8593c82d3f7f433c6a48b6e0fdf068167` → `e8beda8fd31db92f742943be631e8d034bbb4880225e69a680d5a0be893807af`.

Overlay: `internal/provision/testdata/plan14-root-reads-pdf-host-client-groups.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
