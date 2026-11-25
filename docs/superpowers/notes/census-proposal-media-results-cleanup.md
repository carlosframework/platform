# Census approval: media-results-cleanup

Ruling `census-ruling-media-results-cleanup`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/deployment-buckets/main.tf` `external` | body | unchanged (1) | two lifecycle rules for media-results/ (media-results-expire: current objects after 1 day, noncurrent versions 1 day after they become noncurrent, multipart aborts after 1 day; media-results-delete-markers: expired delete markers) join the existing rules in aws_s3_bucket_lifecycle_configuration.deployment; comment only otherwise; existing rules unchanged; no read, no IAM change |
| `infra/modules/media-engine/iam.tf` `external` | body | unchanged (1) | the console role customer-managed policy gains ListResultVersions (s3:ListBucketVersions on the deployment bucket, StringLike s3:prefix media-results/*) and DeleteResultVersions (s3:DeleteObjectVersion on <deployment bucket>/media-results/*); conversion role, execution role and every other statement unchanged; no read |
| `infra/modules/media-engine/tests/media_engine.tftest.hcl` `external` | body | unchanged (1) | console_policy_exact expects the two new statements; mock provider only, no AWS access; no read is added |

Envelopes re-pinned: `infra/modules/deployment-buckets`, `infra/modules/deployment-buckets/tests`, `infra/modules/media-engine`, `infra/modules/media-engine/tests`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/deployment-buckets/main.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-db-region-forward-2;basis=the db-reads/ lifecycle rules (db region forward spec §5.7, J4): two rules beside geoip-noncurrent on the deployment bucket's lifecycle configuration, prepared and not applied until Paul approves docs/superpowers/notes/db-reads-lifecycle-approval.md; no read, no IAM change;rev3=census-ruling-data-lifecycle-336;basis=adds aws_s3_bucket_lifecycle_configuration "data" on the data bucket: noncurrent versions expire after var.data_noncurrent_days, expired delete markers go, multipart aborts after 7 days; no read, no IAM change
- `infra/modules/media-engine/iam.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-media-conversion;basis=new: task execution role (ECR pull and the log group only); conversion role trusted only by the console role, Allow GetObject on store objects and PutObject on derived/ and media-results/, Deny GetObject on infected objects and any PutObject setting carlos-scan tags, 1 h sessions; the console role's customer-managed policy: AssumeRole on the conversion role, RunTask on this engine's task definitions in its cluster, Describe/Stop/List tasks in the cluster, DescribeTaskDefinition, PassRole of the execution role to ecs-tasks, ListBucket on the deployment bucket.
- `infra/modules/media-engine/tests/media_engine.tftest.hcl` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-media-conversion;basis=new OpenTofu tests (24 runs: 9 plan and 15 apply, all against mock_provider aws, so no AWS access): task definitions pass the gate's shape, endpoint, role, console, reaper and DNS policies exact, no default route, drill states, output parses. The archive provider is real and writes the reaper's ZIP to a local path during the test.;rev3=census-ruling-media-spike-fixes;basis=assertions follow the module: capabilities must equal {add = [], drop = ["ALL"]}; deadline mountPoints and environment, and every volumesFrom, portMappings, systemControls must be empty (was: absent); new asserts that every list ECS fills in is written and that every DNS Firewall name is fully qualified; domain lists expected with trailing dots. Mock provider only, no AWS access; no read is added.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/deployment-buckets/tests/media_results.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `aa953b1a43009c8208e44c67f5b8127ae1914b15d8b8822bcf16b19a6abdf121` → `6921575b59564ed947e30c02e314dd429016c6c11a85db9b8af50b2f31d5a5db`.

Overlay: `internal/provision/testdata/plan14-root-reads-media-results-cleanup.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
