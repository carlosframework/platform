# The box-local mailer: arming, rotation and the name rule

The box-local mailer sends mail for apps switched to platform mail
submission (design `docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md`,
plan `docs/superpowers/plans/2026-11-13-platform-mail-submission.md`). It runs
on every box as `carlos-mailer.service`, under its own user `carlos-mailer`,
and sends through SES as one IAM user per region, `carlos-mailer-<region>`,
under the path `/carlos-mailer/`.

The user is created by the `region-host` module (`mailer` input). Its **key is
not**: it never enters tofu state, an SSM parameter, the bucket or
`user_data`, because each of those is somewhere uid `carlos` or its tooling
can read. An operator creates the key and arms each box by hand. Until a box
has the key, nothing on it listens: `carlos-mailer-arm.path` starts the
socket only once `/etc/carlos-mailer/keys` exists.

Everything here is a production change. Each step that touches AWS or a box
needs scoped approval first (AGENTS.md, "Production infrastructure needs
scoped approval"): account, region, resources, permissions, cost, cleanup.

## Before you start

- The platform release carrying the mailer is rolled to the boxes that host
  the apps, the console is deployed and restarted (`curl /api/version`), and
  your own `carlos` CLI is updated to it.
- You know the SES account and region (for the flagship: the carloku
  account, 271376211898, `eu-west-1`, where §9.0's spike ran) and the
  deployment bucket's region.
- **The module must run in the SES account.** `mailer.ses_account_id` must
  be the account the `region-host` module's provider runs in; the plan
  refuses otherwise. The console believes SES event tags only from a caller
  named `carlos-mailer-*`, and SES reports that caller from its own account.
- **Event ingest is on.** A send always names a configuration set, and a
  deployment with no SNS topic has none, so every send would be refused.
- **Tenants.** Whether the tenant association backfill (spec §9 item 3) has
  landed. If any app sender to be switched has a `TenantARN`, the console's
  control-plane role needs `ses:ListTenantResources`: without it the switch
  door cannot confirm the sender's identities and configuration sets are
  associated with its tenant, and refuses ("Can't confirm this app's SES
  tenant associations"). That policy is outside this repository.

## 1. Create the IAM user and its policy (tofu)

In the deployment's infrastructure repository (the flagship's is
`carloku-infrastructure`):

1. Bump every `?ref=` of the platform modules to the release tag.
2. On each `region-host` module that hosts Oficina instances, set:

   ```hcl
   mailer = {
     ses_region               = "eu-west-1"
     ses_account_id           = "271376211898"
     deployment_bucket_region = "<the deployment bucket's region>"
     # Only if the deployment bucket is SSE-KMS:
     # deployment_bucket_kms_key_arn = "arn:aws:kms:<region>:<account>:key/<id>"
   }
   ```

3. Read the plan first:

   ```sh
   tofu init -upgrade
   tofu plan
   ```

   It should add, per region: `aws_iam_user.mailer` (`carlos-mailer-<region>`,
   path `/carlos-mailer/`) and `aws_iam_user_policy.mailer` with exactly two
   statements (three with a KMS key): `ses:SendRawEmail` on
   `identity/*`, `configuration-set/carlos-*` and `tenant/carlos-*/*` in
   `ses_region`, and
   `s3:GetObject` on `apps/*/*/email/senders/*`, `apps/*/*/instances/*` and
   `accounts/*/email/domains/*` in the deployment bucket. On a group region it
   also adds two String parameters, `/carlos/<deployment>/<region>/CARLOS_MAIL_REGION`
   and `CARLOS_DEPLOYMENT_REGION`. Nothing changes on the host role. There is
   no access key in the plan.
4. `tofu apply`. IAM users and inline policies cost nothing.

```sh
tofu output mailer_user_name   # carlos-mailer-<region>
```

## 2. Create the access key

Still under the approval, from your own terminal. Do not let the secret land
in your scrollback: capture it into a shell variable, and copy it to the
clipboard for the paste in step 3 rather than printing it:

```sh
KEYLINE=$(aws iam create-access-key --user-name carlos-mailer-<region> \
  --query 'AccessKey.[AccessKeyId,SecretAccessKey,CreateDate]' --output text)
printf '%s\n' "$KEYLINE" | pbcopy   # macOS; xclip -selection clipboard on Linux
echo "${KEYLINE%% *}"                # the key id only
```

`KEYLINE` is `<key id> <secret> <created>`, tab-separated, which the key file
accepts. Split it, for the tenant check below, without printing the secret:

```sh
IFS=$'\t' read -r KEY_ID KEY_SECRET KEY_CREATED <<<"$KEYLINE"
```
 Keep it in that shell only: never in a file in a repository, an SSM
parameter, the bucket, `user_data`, a ticket or a chat. Paste it into each
box in step 3, then `unset KEYLINE` and clear the clipboard. If you print it
instead, clear the terminal's scrollback afterwards.

The key file holds one line per key:

```
<access-key-id> <secret-access-key> <created, RFC 3339>
```

`#` comments and blank lines are ignored. At most two keys (IAM's limit per
user); the mailer signs with the one whose `created` is newest.

## 2b. Prove a tenant-attributed send (once, before the first switch-on)

AWS's
service reference lists only identity and configuration-set as resources of
`ses:SendRawEmail`, the policy also grants `tenant/carlos-*/*` (as the
console's own does), and §9.0's spike never sent with `TenantName`. So, under
the same approval, send one message through this exact policy, with this
key, from a sender whose record has a `TenantARN`, to the SES mailbox
simulator:

```sh
AWS_ACCESS_KEY_ID="$KEY_ID" AWS_SECRET_ACCESS_KEY="$KEY_SECRET" AWS_REGION=<ses region> \
aws sesv2 send-email \
  --from-email-address <from>@<a domain verified in ses_region> \
  --destination ToAddresses=success@simulator.amazonses.com \
  --content 'Raw={Data='"$(printf 'From: <from>@<domain>\r\nTo: success@simulator.amazonses.com\r\nSubject: mailer tenant check\r\n\r\nok\r\n' | base64)"'}' \
  --configuration-set-name carlos-<acct> \
  --tenant-name carlos-<acct> \
  --email-tags Name=account,Value=<acct> Name=app,Value=<app> Name=sender,Value=app
```

It must answer a `MessageId`. An `AccessDenied` naming a tenant ARN means
the policy's tenant resource is wrong; one naming nothing else means the
policy needs another resource. Fix the module and re-apply before any
switch-on; do not widen the policy by hand. The key comes from the shell
variables split in step 2, never typed on the command line, so it stays out
of history. `unset KEY_ID KEY_SECRET KEY_CREATED` afterwards.

## 3. Arm each box that hosts the apps' routes

Fixed boxes, and every current group box.

1. Open an **interactive** Session Manager shell, not Run Command: a Run
   Command parameter is stored and listable. Check that session logging will
   not record the secret.
2. **First, the regions** (a fixed box; a group box has them from its region
   parameters). Add to `/etc/carlos/host.env` if they are not there:

   ```
   CARLOS_MAIL_REGION=<ses region>
   CARLOS_DEPLOYMENT_REGION=<deployment bucket region>
   ```

   The regions go in before the key, because the key is what starts the
   unit. If the key goes in first, the mailer refuses to start and restarts
   every 5 s, the agent answers `503 MAILER_UNAVAILABLE`, and the box reports
   the mailer not armed until the regions are added and
   `systemctl restart carlos-mailer.service` picks them up.
3. **Then the key**, with echo off so the secret stays off the terminal and
   out of any transcript:

   ```sh
   stty -echo; sudo install -m 0640 -o root -g carlos-mailer /dev/stdin /etc/carlos-mailer/keys; stty echo
   ```

   Paste `<key id> <secret> <created>`, press Enter, then Ctrl-D.
4. Check it:

   ```sh
   systemctl is-active carlos-mailer.socket     # active
   sudo journalctl -u carlos-mailer --no-pager | tail
   ```

   The mailer starts on the first connection; the agent's status tick makes
   one within five minutes, and the box report's `mailer_armed` turns true.
   The mailer refuses a key file that is not `0640 root:carlos-mailer`.
5. On a fixed box, also check the IMDS gate allowlists uids and so refuses
   `carlos-mailer` (`nft list ruleset`, against `scripts/harden-host.sh` in
   the infrastructure repository). The mailer's unit denies IMDS itself
   (`IPAddressDeny`), and its clients never ask; this is the second wall.

## 4. A new or replaced group box

A box its Auto Scaling group launches has the regions but **no key**, so its
mailer never starts and every switched instance on it answers
`503 MAILER_UNAVAILABLE` until it is armed. That is the accepted behaviour
(plan gap G6, ruled by Paul 2026-11-13: option (b)): arm each new group box
with step 3. The box report's `mailer_armed` is false on such a box, and the
console's `mailer_unarmed` alert names it while it hosts a switched app.

Do not seed `CARLOS_MAIL_REGION` or `CARLOS_DEPLOYMENT_REGION` into a group
region with `carlos system host-env seed`: the module owns those two
parameters, and a seed would overwrite them as SecureStrings and fight the
next `tofu apply`.

**Neither name may also exist in the shared scope**
(`/carlos/<deployment>/shared/`). The module writes them per region, and
`host-env write --group` (`hostenv.AssembleGroup`) refuses a name present in
both scopes with `ErrConflict`, which stops **every** group box in the
region building its `host.env`, so none of them boots. Check before the
apply and after any seed:

```sh
aws ssm get-parameters-by-path --path /carlos/<deployment>/shared \
  --query "Parameters[?ends_with(Name, '/CARLOS_MAIL_REGION') || ends_with(Name, '/CARLOS_DEPLOYMENT_REGION')].Name"
```

It must print an empty list.

## 5. Rotation

IAM allows two keys per user, and the mailer reads both and signs with the
newer. No restart is needed: it reloads the file when it changes.

1. Create the second key (step 2).
2. On every box in the region, write a file holding both keys, the old line
   and the new one (step 3.3, with both lines pasted).
3. Confirm every box: `journalctl -u carlos-mailer` shows
   `clients rebuilt over key <new id>`, and the box report still shows
   `mailer_armed`.
4. Delete the old key:

   ```sh
   aws iam delete-access-key --user-name carlos-mailer-<region> --access-key-id <old id>
   ```

5. Rewrite each box's file with the new line only, at your leisure.

A key file that stops loading (a bad line, the wrong mode) makes the mailer
refuse every send and fail its health check until it loads again: fix the
file, nothing else is needed.

## 5b. After a platform roll

The roll replaces the `carlos` binary, and a running mailer keeps the old
one until it restarts. On every armed box, after the roll:

```sh
sudo systemctl restart carlos-mailer.service
sudo journalctl -u carlos-mailer --no-pager | tail
```

A box whose mailer is not armed has nothing running to restart.

## 5c. Rolling the console back past this build

Switch every app off first (`carlos email submission off --app <app>`), then
roll the console back. A console from before this build does not know the
app sender's `submission` and `pause` fields (written `omitempty`), and drops
them the next time it writes the sender: a switched app would lose its
switch in the record while its bundles still hold only the From, and its
instances would have no working channel.

## 6. Disarming a box

```sh
sudo rm /etc/carlos-mailer/keys
sudo systemctl stop carlos-mailer.socket carlos-mailer.service
```

Without the file the mailer refuses every send at once. Stopping the socket
also stops the agent dialling it. To disarm a region, delete its keys in IAM
after the boxes.

## The name rule

The console believes an SES event's `account`, `app` and `sender` tags only
when the event's caller is the mailer (`IsMailerCaller`). SES reports the
caller by its **bare name**: a user's name whatever its path, or an assumed
role's role name. So the trust boundary is the name prefix:

> **No IAM user, under any path, and no IAM role in the SES account may be
> named `carlos-mailer-*`, except the `region-host` module's mailer users.**

Anyone who could create such a principal could have their sends' tags
believed, charging bounces and complaints to another app. Creating one needs
IAM authority in the SES account, which only its operators hold. After any
IAM change in that account, check:

```sh
aws iam list-users --query "Users[?starts_with(UserName, 'carlos-mailer-')].[UserName,Path]" --output text
aws iam list-roles --query "Roles[?starts_with(RoleName, 'carlos-mailer-')].RoleName" --output text
```

The users must all be at path `/carlos-mailer/` and one per region the module
manages; the roles list must be empty. An SCP or permissions boundary refusing
`iam:CreateUser` and `iam:CreateRole` on `carlos-mailer-*` would enforce the
rule rather than state it: that is on the plan's follow-up list.

## What the policy does not grant

- No `s3:ListBucket`: the mailer reads records by key, and a missing one
  answers `403 AccessDenied`, which it takes as absent. Absent always
  refuses.
- No write anywhere, no IAM action, no `ses:SendEmail` (§9.0: SES v2 raw
  sends are authorized as `ses:SendRawEmail`).
- No From condition (gap G5): identities are created per account at runtime,
  so no static list exists. The mailer's own From check is the gate, and IAM
  bounds the account, region and resource types.
- No `ses:TenantName` condition yet: added only once the tenant association
  backfill (spec §9 item 3) has landed, because before it an untenanted send
  would be refused.
- The tenant resource is `tenant/carlos-*/*`, every CARLOS account's tenant
  in the account: the mailer passes `TenantName` for a sender with a
  `TenantARN`, and SES checks the tenant on such a send (the console's own
  policy grants its tenant for the same reason). It grants nothing beyond
  `SendRawEmail`. Step 3 tests it before the first switch-on.

## Testing the module

The module's plan-only tests (`tests/mailer.tftest.hcl`,
`tests/mailer_group.tftest.hcl`) run with Terraform 1.14:
`terraform init -backend=false && terraform test -filter=tests/mailer.tftest.hcl
-filter=tests/mailer_group.tftest.hcl`. OpenTofu 1.12.3 refuses the keyed
`override_data` targets the module's other test files use, and so fails the
whole directory. CI does not run these; `TestMailerInfraGrantsOnlyTheUser`
(`internal/awsmanaged`) pins the policy's resources in the Go gate.
