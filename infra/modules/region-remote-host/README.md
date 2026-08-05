# region-remote-host

Provisions what an off-cloud CARLOS host needs when there is no EC2 instance
profile to lean on: a region data bucket plus an IAM user carrying a scoped
inline policy and access key, limited to exactly the deployment bucket and
this region's data bucket (wrong-region-fails-at-IAM, the same residency
property `region-host` gives cloud hosts).

Two consumers: the dev Raspberry Pi (`region_code = "pi"`) landing in this
PR, and tito's hq box (`region_code = "hq"`) in a later step of the
remote-host plan. The module is reusable as-is for both — they differ only
in account and variable values, not shape.

The S3 action list in the inline policy is not independently chosen: it is
copied verbatim from `infra/modules/region-host/main.tf`'s
`aws_iam_role_policy.host_buckets` (the authority for what this principal
shape may do to S3), split the same way region-host splits it — object
actions (`GetObject`/`PutObject`/`DeleteObject`) scoped to the object ARNs,
and bucket-level actions (`ListBucket`/`GetBucketLocation`) scoped to the
bucket ARNs. If region-host's action list changes, this module's should
change with it.

The data bucket follows the same convention `deployment-buckets` uses for
this class of bucket (see `infra/modules/README.md`): versioning, AES256
SSE, a full public-access block, and `prevent_destroy`, hard-coded the same
way `deployment-buckets` hard-codes it (tofu can't take a variable in a
`lifecycle` block). Boxes are disposable; this bucket is not — parked
instance state has no other recovery story. A demo region like `pi` that
needs to go away entirely is not a `tofu destroy`: empty the bucket first
(S3 refuses to delete a non-empty bucket regardless of `prevent_destroy`),
then either comment out the `prevent_destroy` line for that one apply or
`tofu state rm` the bucket before removing the module instance — the same
manual override `deployment-buckets` requires, not a mechanism specific to
this module.
