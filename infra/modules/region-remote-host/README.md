# region-remote-host

Provisions what an off-cloud CARLOS host needs when there is no EC2 instance
profile to lean on: a region data bucket plus an IAM user carrying a scoped
inline policy and access key, limited to this region's data bucket and
nothing else (wrong-region-fails-at-IAM, the same residency property
`region-host` gives cloud hosts).

Consumed by customer fleets and self-hosted operators' fleets from their
own tofu roots, by git URL.

**The principal gets nothing on the platform's deployment bucket.** A fleet
box reads releases and status, and writes heartbeats, through the console's
edge (`/store/o/...`) with the tunnel token it already dials in with. The
door checks the token and limits the box to its own fleet and apps.

The module used to grant read and write on the whole deployment bucket when
`deployment_bucket_arn` was set, for boxes on the pre-fleet-API agent. That
let a box rewrite any instance record in the bucket (#1007), so the grant is
gone. The variable stays only to fail a plan that still sets it. If your
root sets it: remove it, and move the box to the fleet door. Register the
box with `carlos fleets add-box`, set `CARLOS_FLEET` and the
`CARLOS_TUNNEL_` variables, and unset `CARLOS_DEPLOYMENT_BUCKET`. The
console's BYO fleet page has the full list.

**`access_key_status`** (`Active` by default) switches the host's access
key off without destroying it. Once you deactivate a key by hand, set this
to `Inactive` in your root, or the next apply turns the key back on.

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
