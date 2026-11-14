R1 P1: **resolved** — list-position keys support computed IDs in a known-length list. The requested apply-time rejection regression remains missing.

Reviewed `origin/main` (`c48e91e5`) through `ef49fa874fd8715021fba4922b34229362d18943`, round 2 of 3. HEAD adds only the review brief.

**P2 — Missing computed-ID VPC rejection test.**  
[computed.tftest.hcl:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/pdf-host-client-groups/infra/modules/pdf-host/tests/computed.tftest.hcl:16) only plans. The other-VPC test supplies a known ID. Neither exercises a computed ID whose lookup resolves to another VPC during apply, as requested in R1. A regression affecting deferred validation could therefore escape these tests.

Add mocked apply coverage for computed IDs resolving to matching and different VPCs; confirm the rejection case fails when the precondition is removed. **Fault family:** VPC membership must be checked before admitting a group, including when its ID becomes known during apply.

**P2 — README acceptance check contradicts standby admission.**  
[README.md:131](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/pdf-host-client-groups/infra/modules/pdf-host/README.md:131) requires a box outside the console’s group to be denied. A standby belonging only to an additional group should succeed, so a correct deployment can fail this check.

Require success from the primary and additional groups, and denial from a box belonging to none of them. **Fault family:** acceptance checks must match the configured ingress boundary.

No remaining P1 or separate P3 findings.

The other checks:

- **Ingress:** one TCP 3000 rule, without CIDR, prefix-list or self admission. Duplicates collapse. An empty list preserves the previous resource configuration; byte-identical plans were not executed.
- **Replacement:** extra groups affect inline ingress only. The primary group still determines the VPC; instance configuration is unchanged. AWS provider v6.0.0 updates ingress in place. This is source verification, not an executed transition plan. [https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/v6.0.0/internal/service/ec2/vpc_security_group.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/v6.0.0/internal/service/ec2/vpc_security_group.go)
- **Unknown values:** no VPC-check bypass found. Unknown lookup results defer the precondition until apply. Unknown **list length** still prevents constructing `for_each` keys; the documented one-element example has known length. [https://opentofu.org/docs/language/expressions/custom-conditions/](https://opentofu.org/docs/language/expressions/custom-conditions/), [https://opentofu.org/docs/language/meta-arguments/for_each/](https://opentofu.org/docs/language/meta-arguments/for_each/)
- **Test sensitivity:** the computed-plan test detects ID-keyed iteration by inspection. Admission, malformed-ID and known other-VPC tests exercise their respective guards. Removing `distinct` alone need not fail the duplicate test because the provider also represents security-group IDs as a set.

Census verdicts apply to the reviewed commit:

| Changed unit or envelope | Verdict | Evidence |
|---|---|---|
| `infra/modules/pdf-host/main.tf:external` | APPROVED | Lines 5–10, 25–54: operator-supplied groups, VPC precondition; root runtime reads, IAM and instance configuration unchanged. |
| `infra/modules/pdf-host/variables.tf:external` | APPROVED | Lines 15–23: optional validated list; existing guards retained. |
| `infra/modules/pdf-host/tests/pdf_host.tftest.hcl:external` | APPROVED | Lines 344–403: mocked tests only; existing tests retained. |
| `infra/modules/pdf-host/tests/computed.tftest.hcl:external` | APPROVED | Lines 1–21: mocked plan; accepted-legacy disposition appropriate. |
| `infra/modules/pdf-host/tests/computed/main.tf:external` | APPROVED | Lines 1–13: local fixture using built-in `terraform_data`; no root runtime reads. |
| `infra/modules/pdf-host` envelope | APPROVED | Changed sources reviewed; init template, outputs and provider requirements unchanged. |
| `infra/modules/pdf-host/tests` envelope | APPROVED | Both changed test files reviewed. |
| `infra/modules/pdf-host/tests/computed` envelope | APPROVED | Entire fixture reviewed. |

All five unit digests, five legacy fingerprints, three envelope hashes and the chain seal match.

Module formatting and `git diff --check` passed. `tofu init` failed because the filesystem is read-only; `tofu test` consequently stopped at “Module not installed.” No tests executed, files changed or subagents used.

Fix the P2s without reopening review; recheck the census for changed test files.

**READY AFTER FIXES**