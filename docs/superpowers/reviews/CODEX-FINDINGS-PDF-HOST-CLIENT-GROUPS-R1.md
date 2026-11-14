Reviewed `origin/main` (`c48e91e5`) through `7d6c4fff7263940d32d5c40a0b395b10a4c368f8`, round 1 of 3.

**P1 — A standby group created in the same apply prevents planning.**

At [main.tf:6](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/pdf-host-client-groups/infra/modules/pdf-host/main.tf:6), `for_each = toset(var.additional_client_security_group_ids)` makes the group IDs the instance keys. When the README’s `module.standby_ie.security_group_id` comes from a group being created or replaced, its ID is unknown during planning. OpenTofu rejects the `for_each` before the VPC precondition can run. The documented configuration therefore requires a separate targeted apply.

OpenTofu requires every set member used by `for_each` to be known before apply: [https://opentofu.org/docs/language/meta-arguments/for_each/](https://opentofu.org/docs/language/meta-arguments/for_each/).

**Fix:** key the data lookups by known list positions, for example `{ for index, id in var.additional_client_security_group_ids : tostring(index) => id }`. Keep deduplication in the ingress expression and retain the VPC precondition. Add a regression using a known-length list containing an ID computed during apply, including rejection when its resolved VPC differs.

**Fault family:** plan-time instance identity must not depend on IDs generated during apply.

No separate P2 or P3 findings.

The remaining checks:

- **Ingress:** one TCP 3000 rule, with no CIDR or self setting. `distinct(concat(...))` removes duplicates, including repetition of the primary group. An empty list preserves the previous ingress value; byte-identical plans were not verified.
- **Replacement:** with known IDs and an unchanged primary group, the additional groups affect only inline ingress. The AWS provider updates these rules in place; the instance retains the same security-group reference. This is source verification, not an executed transition plan. Provider source: [https://github.com/hashicorp/terraform-provider-aws/blob/v6.0.0/internal/service/ec2/vpc_security_group.go](https://github.com/hashicorp/terraform-provider-aws/blob/v6.0.0/internal/service/ec2/vpc_security_group.go).
- **VPC check:** every additional lookup is compared with the primary group’s VPC. No bypass found for known IDs. Unknown IDs encounter the P1 above.
- **Tests:** by inspection, removing standby admission breaks the positive assertion; removing the precondition or input validation leaves its corresponding expected failure unsatisfied. The tests do not cover computed IDs, duplicates, or add/remove replacement behavior.
- **README:** accurate for existing groups, but its “from the start” example exposes the P1 when the standby group is new.

Census verdicts apply to the recorded root-read dispositions, independently of the functional blocker:

| Changed unit or envelope | Verdict | Evidence |
|---|---|---|
| `infra/modules/pdf-host/main.tf:external` | APPROVED | Lines 5–8, 23–51: operator-supplied groups only; no new root runtime reads. IAM, instance configuration and fence unchanged. |
| `infra/modules/pdf-host/variables.tf:external` | APPROVED | Lines 15–23: optional validated input; existing validations retained. |
| `infra/modules/pdf-host/tests/pdf_host.tftest.hcl:external` | APPROVED | Lines 344–385: mock-provider tests only; existing guards retained. |
| `infra/modules/pdf-host` envelope | APPROVED | Both changed source files reviewed with their consumers; init template, outputs and provider requirements unchanged. |
| `infra/modules/pdf-host/tests` envelope | APPROVED | Only the three reviewed test runs were added. |

All three unit fingerprints and both envelope hashes match the overlay.

`tofu fmt -check -recursive` and `git diff --check` passed. `tofu test` stopped because the required AWS provider was unavailable: zero tests passed, 22 skipped. No files were changed or subagents used.

**NOT READY**