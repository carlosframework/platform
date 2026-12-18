# region-host: bringing the box up

> 🤖 Written by an LLM (Claude), per factor X.

`tofu apply` gives you a machine with an IP, an IAM role and no CARLOS on
it. This is the other half: what to put on the box and what to tell it, so
that it becomes a region of your deployment.

It lives beside the module on purpose. The knowledge here used to sit only
in the private infrastructure repo, which meant a deployment could triple
its fleet with no committed way to bring a box up — and did (discussion #7).

## The four steps

Run them over SSM Session Manager. There is no SSH ingress and there is not
meant to be.

1. **Put the `linux/arm64` binary at `/opt/carlos/carlos`**, mode 755. How it
   gets there is your deployment's business — the host role can read your
   deployment bucket, so pulling it from wherever your build publishes it is
   the usual answer. The binary is static and has no runtime dependencies.

2. **Write `/etc/carlos/host.env`**, mode 0600, root-owned. The minimum:

   ```sh
   CARLOS_DEPLOYMENT_BUCKET=carlos-myco-platform-123456789012
   CARLOS_RELEASE_PUBKEY=<the deployment's public release key>
   CARLOS_REGION=ie
   AWS_REGION=eu-west-1
   ```

   That is enough to make the box an **edge**: it will terminate TLS, adopt
   releases, converge routes and serve static sites. It is not enough to run
   an app. If this region is to **host instances**, it also needs its own
   data bucket — the one `tofu apply` already made and granted the host role:

   ```sh
   CARLOS_HIBERNATE_BUCKET=carlos-myco-ie-123456789012
   CARLOS_HIBERNATE_REGION=eu-west-1
   CARLOS_HIBERNATE_PREFIX=instances
   ```

   Without those, the hibernation activator never arms, and nothing on the
   box ever starts an instance's process. The failure is quiet from the
   box's side — the record is accepted, the route is minted and the binary
   is staged, and only the request finds out — so the box now publishes
   what it was told as `hibernation_configured` in its edges file, and the
   console refuses instance creates into a region whose boxes report false
   rather than accepting one that would strand. Add the variables and
   restart `carlos-edge` and the region arms itself within a minute or two.

   `CARLOS_HIBERNATE_REGION` is the AWS region of the **data bucket**, and
   like `AWS_REGION` above it is a real AWS region name, not a placement
   code.

   `AWS_REGION` is the one that bites. It must name the region the
   **deployment bucket** lives in, not the region this box is in. The AWS Go
   SDK does not follow S3's cross-region redirects, so a box in Sydney
   pointed at an Irish deployment bucket with `AWS_REGION=ap-southeast-2`
   fails every read with `PermanentRedirect: 301` — a day was lost to this in
   one deployment before anyone wrote it down.

   `CARLOS_REGION` is the region **code** this box serves (`ie`, `au`, `pi`),
   not an AWS region name. It is what makes the box claim its own region's
   work.

3. **Run `carlos bootstrap`** (as root). It creates the service user and the
   consumers group, writes the data and runtime dirs, installs the systemd
   units from inside the binary, and arms the timers and path units. It is
   idempotent: re-running it is how you refresh unit files after a binary
   upgrade, and `carlos bootstrap -root <dir>` stages the same files into a
   directory tree without touching the live system, which is what an
   automated upgrade path should use.

4. **Start the edge**: `systemctl start carlos-edge`. From here the box
   polls `control/serial`, adopts releases, and serves.

## There is no per-region secret

Worth stating plainly, because at least one deployment's region files
asserted the opposite and the wrong comment was copy-pasted into three more
before anyone caught it. Following it would have put the root signing key in
six regions.

A host **verifies** releases. It does that with `CARLOS_RELEASE_PUBKEY`,
which is public — the whole point of the signing scheme is that the private
half never leaves your secret store and never touches a box. There is
nothing region-specific to create, copy or rotate when you add a region.

What a region does need is in the four steps above and nothing more: the
binary, `host.env`, `carlos bootstrap`, start the edge. The only thing that
is easy to leave out is the hibernation block in step 2 — and leaving it out
is what makes a region an edge that cannot host.

## Arming the root passes

Two path units let the unprivileged agent ask a root pass to do something it
cannot do itself — stage a release into `/opt/carlos` (`carlos-stage.path`)
and cycle a unit-backed route (`carlos-restart.path`). `carlos bootstrap`
arms both. If you upgrade the binary by hand rather than through your own
platform-update script, re-run `carlos bootstrap` so any new unit is
installed and armed; a stage relay that is not armed fails silently, which
looks exactly like a deploy that did nothing.

## Regional data bucket versions

The host role no longer grants permanent version deletion (#478).
Fixed hosts and group members can list versions only with a directory
prefix under `instances/<host>/` for `carlos ops ha-generations`.
Group members can also read specific LTX file versions to start a new
replica generation. These grants assume `CARLOS_HIBERNATE_PREFIX=instances`.
Offline moves use current objects. Leave the shelved host claims and
Phase 1 moves disabled.

## Object-storage scanning

`store_scanning = true` lets this host's role read and tag objects under `store_bucket_prefix` (`s3:GetObject`, `s3:GetObjectTagging` and `s3:PutObjectTagging`), which is what the console's virus scanner needs. It is off by default, so a deployment that has not switched scanning on plans no change and its console still never reads tenant data. Set it on the console's box only, and only on a deployment that runs a [scanner-host](../scanner-host/README.md). It requires `store_bucket_prefix`.

## Media conversion and browser uploads

`store_conversion = true` lets this host’s role check the buckets under `store_bucket_prefix` before media conversion uses them, and set them up for browser uploads. The role can read each bucket’s policy, encryption and versioning, and read and change its CORS rules, lifecycle rules and tags. Store users can also list the parts of their multipart uploads and abort those uploads. It is off by default, so a deployment that has not switched it on plans no change. Set it on the console’s box only, along with `CARLOS_STORE_CONVERSION=1` on the console.

Set `store_versioning = true` to let this host’s role turn versioning on for buckets under `store_bucket_prefix`. The role can write the platform’s one lifecycle rule, which removes old versions after the store’s retention period. It can list old versions, copy one back for a restore, and delete every version when a versioned store is destroyed. It never turns versioning off. Store users get none of these permissions. Their own policy denies every action that deletes a version or changes a bucket’s versioning, lifecycle or policy. This setting is off by default. A deployment that has not switched it on plans no change. Set it only on the box that runs the console. Also set `CARLOS_STORE_VERSIONING=1` on the console. Like `store_conversion`, it requires a dedicated `store_bucket_prefix` ending in `-store-`.

The switch needs a `store_bucket_prefix` used only for stores: lower-case letters, digits and hyphens, ending in `-store-`, such as `carlos-store-`. The plan fails on a broader prefix such as `carlos-`, because this grant can replace the settings of every bucket the prefix matches. It also fails if the name of the deployment bucket, the data bucket or a sibling staging bucket starts with the prefix, or if the prefix and `managed_fleet_bucket_prefix` overlap. That last check applies even with managed fleets off, because fleet buckets stay after the switch is turned off. With managed fleets on, the switch also needs `managed_fleets_inline_retired = true` (see below).

The grant is a customer-managed policy attached to the role, so it does not count toward IAM’s 10,240-character limit on the role’s inline policies.

## Moving the managed fleet grant

The managed fleet grant is a customer-managed policy attached to the console’s role, so it does not count toward IAM’s 10,240-character limit on the role’s inline policies. A role set up by an earlier release holds it as an inline policy. To move it without a moment where the role lacks the grant, apply twice:

1. Upgrade and apply with `managed_fleets_inline_retired` left at `false`. If the grant fits IAM’s 6,144-character customer-managed policy limit, the role keeps its inline copy and gains the managed one. If it does not fit, the module keeps the inline copy and refuses step 2 until the grant fits.
2. Set `managed_fleets_inline_retired = true` and apply again. The inline copy goes.

`store_conversion` with managed fleets on is refused until step 2. `managed_fleets_inline_retired` is temporary, and goes once every root has set it.

A customer-managed policy holds at most 6,144 characters, which is about two managed regions. With more, the module keeps the inline copy only, as before this change, and refuses `managed_fleets_inline_retired = true` (and so `store_conversion` with managed fleets on) until the grant fits. The plan also fails if this module’s inline policies on the role pass 10,240 characters. It cannot see inline policies your root adds to the same role, so if you add any, check the role’s total yourself.

## Checking it worked

```sh
systemctl status carlos-edge
curl -sI --resolve <host>:443:<eip> https://<host>/ | grep -i x-carlos-version
```

Use `--resolve` against the box's own EIP rather than trusting DNS: a stale
answer from a resolver has produced more than one false "verified" report.

## Termination evidence

The module creates a queue, `<iam_name>-terminations`, that receives an
event whenever an EC2 instance in this account and region reaches
`terminated`. Region HA reads it to prove a dead box is gone before its
instances run elsewhere. Only the module's own EventBridge rule can write
to the queue, and the box role can only read and delete from it.

After the first apply, check that nobody but the rule can write to it.
From an administrator's session:

    aws sqs send-message --queue-url <termination_queue_url> --message-body '{"forged":true}'

must fail with `AccessDenied`. Then terminate a throwaway instance in the
region and confirm its event arrives.

The root volume is deleted when the instance is terminated. Region HA
depends on that: a terminated box must leave no disk behind.

Open item for region HA plan 1b: the box role's `ec2:DescribeInstances`
is unconditioned, because the infrastructure inventory reads every
region. The HA spec asks for an `ec2:Region` condition on the call the
placer makes. Decide there whether that is a second, narrower statement.

## Alert notifications

Set `alerts_topic_arn` to use an existing SNS topic in the module's AWS region.
In fixed and group mode, the module sends alarm notifications to that topic
and grants the host role `sns:Publish` on it. Group launch-failure events
also target it. The module creates no topic, subscription or topic policy
for this input. Destroying the group leaves the external topic in place.

Manage the topic policy and subscriptions outside this module. Allow
CloudWatch to publish alarms from your account and region. In group mode,
also allow EventBridge to publish from the rule named `${name}-launch-failed`.
Confirm any email subscriptions before relying on delivery.

Leave `alerts_email` empty when setting `alerts_topic_arn`. Setting both is
refused. To keep the module-managed topic and email subscription, set only
`alerts_email`. If both are empty, alarm notifications stay disabled. The
`alerts_topic_arn` output returns the ARN in use, or null when neither input
is set.

`alert_publish_topic_arns` still grants publish access to additional topics.
Neither input configures the process alert destination. Set
`CARLOS_ALERT_SNS_TOPIC_ARN` in the host configuration to send in-process
alerts to the chosen topic.

## The box-local mailer's IAM user

Set `mailer` to create the IAM user the box-local mailer sends as, one per
region: `carlos-mailer-<region>`, under the path `/carlos-mailer/`. Leave it
null, the default, on every deployment that has not switched mail submission
on: nothing is created.

```hcl
mailer = {
  ses_region               = "eu-west-1"
  ses_account_id           = "271376211898" # the account this module runs in
  deployment_bucket_region = "eu-west-1"
  # deployment_bucket_kms_key_arn = "..." # only for an SSE-KMS bucket
}
```

The user's inline policy grants `ses:SendRawEmail` on `identity/*`,
`configuration-set/carlos-*` and `tenant/carlos-*/*` in `ses_region`, and `s3:GetObject` on the
sender, instance and domain records of the deployment bucket. Nothing else:
no `s3:ListBucket`, no write, no IAM. With `deployment_bucket_kms_key_arn` set
it adds `kms:Decrypt` on that key, through S3 in the bucket's region only.
The host role gains nothing. In group mode the module also writes
`CARLOS_MAIL_REGION` and `CARLOS_DEPLOYMENT_REGION` as region parameters, so
group boxes get them in `host.env`; fixed boxes need them in their
operator-written `host.env`. `ses_account_id` must be the account the module
runs in, and the plan refuses otherwise.

The module creates **no access key**, and must never: the key would sit in
tofu state. The operator creates it and arms each box by hand, and no other
user or role in the account may be named `carlos-mailer-*`. Both are in
`docs/mailer-runbook.md` in the platform repository. `mailer_user_name` is
the user to create the key for. Its tests (`tests/mailer*.tftest.hcl`) need
Terraform 1.14: OpenTofu 1.12.3 refuses the keyed `override_data` targets
this directory's other tests use.

## Attended group maintenance

Group mode installs and starts `amazon-ssm-agent` before CARLOS bootstrap.
If downloading, installing or starting it fails, boot stops before the edge
starts. The initial launch hook then reaches its default `ABANDON` deadline.
A running local agent does not prove that Session Manager can reach it. The
roll operator must verify that the target is SSM-online before any AWS write.

Attach `group_operator_policy_json` to the attended roll operator's identity.
The module creates no operator IAM resource and returns an empty string in
fixed mode. `group_operator_session_document_arn` selects one approved session
document; its default is the regional AWS-managed
`AWS-StartNonInteractiveCommand`. A custom document must belong to this
account and region. The policy grants group-scoped maintenance actions and
Session Manager access to this group's tagged instances. It grants no
`CompleteLifecycleAction`. The tool never sends CompleteLifecycleAction or
ABANDON. A return hook is provider divergence: the tool journals it, alerts,
blocks further rolls and stops. Resume observes the outcome. Default ABANDON
termination or replacement is recorded as FAIL. If AWS returns the member on
its own, the tool holds it in Standby with decrement and verified deregistration.
The policy grants no direct termination action, but `UpdateAutoScalingGroup`
can still lower capacity or set lifetime limits. Only the operator command
may use it, and only in the N-HA14 shape: minimum N-1 during Standby,
restored to N after return.

Do not associate `AWS-UpdateSSMAgent`, patch baselines, or automatic patch or
reboot jobs with group members. This module creates no State Manager
association. Keep package and agent updates inside the attended Standby
transaction, with one member held out of service at a time.

Use [`scripts/region-group-roll.py`](../../../scripts/region-group-roll.py)
for group rolls. The [operator instructions](../../../docs/superpowers/notes/2026-11-05-region-ha-p3b2-operator.md)
cover its config, IAM, commands, exit codes and recovery. The
[Standby witness design](../../../docs/superpowers/notes/2026-11-05-region-ha-p3b2-standby-witness.md)
sets out the later approved probe and outage checks. Neither note authorizes
live work. Group operators use `carlos system group-maintenance apply`.
