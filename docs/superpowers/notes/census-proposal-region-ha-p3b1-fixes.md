# Census approval: region-ha-p3b1-fixes

Ruling `census-ruling-region-ha-p3b1-fixes`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/region-host/group.tf` `external` | body | unchanged (1) | Gzip the unchanged group boot render, use shared plain and encoded locals, and refuse encoded payloads above 13107 bytes. Derive the queue URL from plan-known region, partition, account and queue name, then require equality with the returned queue URL before launch. Same root boot bytes and inputs; no new runtime reads or authority. |
| `infra/modules/region-host/tests/group.tftest.hcl` `external` | body | unchanged (1) | Read the plain script local in boot assertions and retain the shell injection probe through the mocked partition DNS suffix, with the same queue URL bound by the launch precondition. Mock plans only; no runtime reads. |
| `infra/modules/region-host/tests/group_alarms.tftest.hcl` `external` | body | unchanged (1) | Supply the real-shape group queue URL in the group alarm mock so the launch URL equality guard is exercised. Mock plans only; no runtime reads. |

Envelopes re-pinned: `infra/modules/region-host`, `infra/modules/region-host/tests`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/region-host/group.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p3b;basis=Add opt-in pinned AMI/template ASG, group security group, validated reused/new ingress, fixed capacity and ABANDON launch hook; suspend AZRebalance, no refresh policy. Operator Terraform writes scoped queue and boot/ingress SSM parameters (stable array of ingress IPv4s) before launches; root boot snapshots these inputs. Explicit moves preserve fixed resource addresses.;rev3=census-ruling-region-ha-group-rtb;basis=The group route-table lookup finds an explicit subnet association first (aws_route_tables) and falls back to the VPC main table (association.main=true); same AWS describe reads, operator Terraform only, no root runtime read
- `infra/modules/region-host/tests/group.tftest.hcl` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p3b;basis=Add mock plans covering group shape, network/AMI checks, launch constraints, boot config/ingress parameters and default fixed absence. Test-only Terraform, no real AWS effects or root runtime reads.;rev3=census-ruling-region-ha-group-rtb;basis=Two mock runs: implicit main route table, explicit association wins; test-only Terraform
- `infra/modules/region-host/tests/group_alarms.tftest.hcl` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p3a;basis=Add plan-only mock queue alarm defaults, thresholds, missing-data and regional notification assertions.;rev3=census-ruling-region-ha-p3b;basis=Mock group metric producers, alarm dimensions/windows/missing data and complete scoped SNS policy; retain fixed alarm expectations. Test-only Terraform input, no root runtime read.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/region-host/tests/group_user_data.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `526d434888d043a8b09d8fe196f6324782d6ca20d759b080f99daa528adf6a32` → `86aa1e39a21072d17678411a4047983a756494b84a25f7719c0cdf4a61cd1b85`.

Overlay: `internal/provision/testdata/plan14-root-reads-region-ha-p3b1-fixes.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
