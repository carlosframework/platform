# Census approval: infra-floor-keys-deny

Ruling `census-ruling-infra-floor-keys-deny`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/deployment-buckets/main.tf` `external` | body | unchanged (1) | the deployment bucket policy gains OnlyOperatorsWriteMovesFloor (Deny s3:PutObject, s3:DeleteObject, s3:DeleteObjectVersion on control/moves-protocol.json and control/moves-protocol-auth.json, ArnNotLike operator_role_arns) and OnlyPublishersWriteSeedsFloor (the same actions on control/seeds-protocol.json, ArnNotLike operator_role_arns plus seeds_floor_writer_role_arns), Principal *, the nobody ARN when the list is empty, the same shape as OnlyOperatorsWriteBinds; a local joins the two lists; nothing wider is named and no other statement changes. Only narrows writers of objects root reads; tofu only, run on an operator machine; no read is added |
| `infra/modules/deployment-buckets/variables.tf` `external` | body | unchanged (1) | adds variable seeds_floor_writer_role_arns (list of exact IAM role ARNs, default empty, wildcards refused by validation); operator_role_arns description names the floors; no read |

Envelopes re-pinned: `infra/modules/deployment-buckets`, `infra/modules/deployment-buckets/tests`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/deployment-buckets/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-db-region-forward-2;basis=the db-reads/ lifecycle rules (db region forward spec §5.7, J4): two rules beside geoip-noncurrent on the deployment bucket's lifecycle configuration, prepared and not applied until Paul approves docs/superpowers/notes/db-reads-lifecycle-approval.md; no read, no IAM change;rev3=census-ruling-data-lifecycle-336;basis=adds aws_s3_bucket_lifecycle_configuration "data" on the data bucket: noncurrent versions expire after var.data_noncurrent_days, expired delete markers go, multipart aborts after 7 days; no read, no IAM change;rev3=census-ruling-media-results-cleanup;basis=two lifecycle rules for media-results/ (media-results-expire: current objects after 1 day, noncurrent versions 1 day after they become noncurrent, multipart aborts after 1 day; media-results-delete-markers: expired delete markers) join the existing rules in aws_s3_bucket_lifecycle_configuration.deployment; comment only otherwise; existing rules unchanged; no read, no IAM change;rev3=census-ruling-store-write-credential;basis=the deployment bucket policy gains ConsoleFloorsAreCreateOnly (Deny s3:PutObject without If-None-Match) and ConsoleFloorsAreNeverDeleted (Deny s3:DeleteObject and s3:DeleteObjectVersion), both Principal * on control/console-floors/* only, the same shape as the box evidence statements; nothing wider is named. tofu only, run on an operator machine; no read is added and nothing on a box reads the file
- `infra/modules/deployment-buckets/variables.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-data-lifecycle-336;basis=adds variable data_noncurrent_days (number, default 7, validated whole and >= 1); no read

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/deployment-buckets/tests/published_floors.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `a6a19c800d55f99ed1c70068e38ffa66aef7af8f55199e97e986d9bbb0e0d80d` → `3d13ade9d1fce3bc1a7d7250d75f2cc5ea3563ca6426401f428ca3a86af19619`.

Overlay: `internal/provision/testdata/plan14-root-reads-infra-floor-keys-deny.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
