# Census approval: data-lifecycle-336

Ruling `census-ruling-data-lifecycle-336`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/deployment-buckets/main.tf` `external` | body | unchanged (1) | adds aws_s3_bucket_lifecycle_configuration "data" on the data bucket: noncurrent versions expire after var.data_noncurrent_days, expired delete markers go, multipart aborts after 7 days; no read, no IAM change |
| `infra/modules/deployment-buckets/variables.tf` `external` | body | unchanged (1) | adds variable data_noncurrent_days (number, default 7, validated whole and >= 1); no read |
| `infra/modules/region-remote-host/main.tf` `external` | body | unchanged (1) | adds the same aws_s3_bucket_lifecycle_configuration "data" on the regional data bucket; no read, no IAM change |
| `infra/modules/region-remote-host/variables.tf` `external` | body | unchanged (1) | adds variable data_noncurrent_days (number, default 7, validated whole and >= 1); no read |

Envelopes re-pinned: `infra/modules/deployment-buckets`, `infra/modules/region-remote-host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/deployment-buckets/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-db-region-forward-2;basis=the db-reads/ lifecycle rules (db region forward spec §5.7, J4): two rules beside geoip-noncurrent on the deployment bucket's lifecycle configuration, prepared and not applied until Paul approves docs/superpowers/notes/db-reads-lifecycle-approval.md; no read, no IAM change
- `infra/modules/deployment-buckets/variables.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `infra/modules/region-remote-host/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `infra/modules/region-remote-host/variables.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `84cb1e17c2f9cabddcc1e6ed5b39b00ffa70395639b4418c2cc5cf9b444b3eee` → `539ae875b4a089bc6512ae2e047fa9e353e8b760c18312b81ec3400e5e1f6d48`.

Overlay: `internal/provision/testdata/plan14-root-reads-data-lifecycle-336.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
