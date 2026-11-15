# Census approval: close-direct-s3-fleet-writes

Ruling `census-ruling-close-direct-s3-fleet-writes`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/region-remote-host/main.tf` `external` | body | unchanged (1) | removes aws_iam_user_policy.host_deployment_bucket (the whole-deployment-bucket grant); access key status from var.access_key_status; no read, IAM narrowed |
| `infra/modules/region-remote-host/variables.tf` `external` | body | unchanged (1) | deployment_bucket_arn now validated to be empty; adds access_key_status (Active|Inactive, default Active); no read |

Envelopes re-pinned: `infra/modules/region-remote-host`, `infra/modules/region-remote-host/tests`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/region-remote-host/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-data-lifecycle-336;basis=adds the same aws_s3_bucket_lifecycle_configuration "data" on the regional data bucket; no read, no IAM change
- `infra/modules/region-remote-host/variables.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-data-lifecycle-336;basis=adds variable data_noncurrent_days (number, default 7, validated whole and >= 1); no read

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/region-remote-host/tests/no_deployment_bucket.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `da718fcd010b3c1db861196e0bbb9121723a9857ad16c2a15a329983688b8981` → `c6655e82e81ccd2a7547655eb393ec3fd10bba396255a1edb30d59b7ad1e682e`.

Overlay: `internal/provision/testdata/plan14-root-reads-close-direct-s3-fleet-writes.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
