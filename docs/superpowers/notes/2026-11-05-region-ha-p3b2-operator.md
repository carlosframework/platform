# Rolling a region group member

Run `scripts/region-group-roll.py` from the repository root on the shared,
root-owned operator host. It rolls one member through Auto Scaling Standby
and keeps a journal for recovery. You need Python 3, the AWS CLI and its
Session Manager plugin, plus a terminal or an explicit `--attended-by` name.
Do not run it from cron, a service, a timer or a member's credentials.
Copy the roll and probe scripts from the same pinned commit and verify both
hashes. They share the state directory and distinguish probe journals from
software-roll journals. An older roll script may lack that check.

These examples are for a later approved window. Replace the placeholders
with the values on your dated card. The
[Standby witness](2026-11-05-region-ha-p3b2-standby-witness.md) describes the
provider observation that must pass before the first roll.

```sh
python3 scripts/region-group-roll.py --config '<config.json>' plan \
  --member '<iid-a>' --to-sha256 '<new-artifact-sha256>'
python3 scripts/region-group-roll.py --config '<config.json>' roll \
  --member '<iid-a>' --to-sha256 '<new-artifact-sha256>' --transaction '<transaction>'
python3 scripts/region-group-roll.py --config '<config.json>' status \
  --transaction '<transaction>'
python3 scripts/region-group-roll.py --config '<config.json>' resume \
  --transaction '<transaction>'
```

Use the optional `roll --transaction` to choose an unused ID before arming the fault harness, so its marker matches the roll's permit. IDs use 1 to 80 ASCII letters, digits, underscores or hyphens and cannot start with `probe-`; an existing journal refuses reuse even after completion. Omit the flag to generate a UUID.

`plan` reads cloud state and root status and saves a local inspection log.
It does not prepare an artifact or change the group or box. A clean plan is
not signature verification: `roll` performs that preparation before lowering
minimum. `status` reads only the saved journal, without taking the group
lock or contacting AWS. Its last observation may be old.

`roll` continues through return when readiness succeeds. There is no pause
flag or separate enter-only command. `resume` reads current state before
continuing the recorded transaction. After an interrupted box action, its
first provider call is root status. Never replace a lost journal with a new
transaction to get past a refusal.

Do not run `tofu apply` or make any other change to the region-host module
or group while any probe or roll transaction is unfinished or
`provider-divergence.json` exists. Carry this freeze on the dated card. OpenTofu owns `min_size` and
`desired_capacity` in `infra/modules/region-host/group.tf`, with no
`ignore_changes`, so an apply resets both to N. AWS then launches an extra
member while one is in Standby, and ExitStandby is refused.

## Identity and configuration

Attach only the module's `group_operator_policy_json` to the approved
operator identity, including when you use an assumed role or SSO. The
output creates no IAM resource. Check effective inherited permissions too:
it is an Allow policy, not a permissions boundary.

Set `group_operator_session_document_arn` to the approved document ARN in
the deployment configuration. The tool's `document` field is its name.
Use the account-owned document built by
`infra/modules/region-group-operator-document`, in the same account and region.
It accepts `command`, runs noninteractive commands as root and restricts the
parameter to the tool's framed commands (Branch T). The default
`AWS-StartNonInteractiveCommand` does not establish root access; the tool
checks uid 0. The general `SSM-SessionManagerRunShell` document is refused.
Record content, hash and the document version actually used, and verify live
role/SSO authorization using the witness card.

Keep `harness_bundle_sha256` unset for ordinary probes and rolls. During the
approved fault window only, setting it enables Branch H for that exact bundle
and the harness's fixed verbs. After uninstalling the harness, unset it and
deploy a new T-only document version. Branch H is test apparatus, not a
general shell or a change to the roll's maintenance authority.

The JSON config requires exactly these fields. Unknown or duplicate keys
refuse. Keep the same config for the lifetime of a transaction.

| Field | Value |
| --- | --- |
| `deployment` | Deployment name used by the group's tags. |
| `account` | Account ID from the approved private card. |
| `region` | AWS region, not the platform placement code. |
| `group` | Exact Auto Scaling group name. |
| `group_arn` | Full group ARN including its UUID. A recreated group is a new identity. |
| `hook` | Exact launch-hook name. It must have a 900-second default ABANDON. |
| `target_groups` | Exactly two distinct target-group ARNs in the same partition, account and region. |
| `bucket` | Deployment bucket holding `control/edges/<box-ref>.json`. |
| `document` | Approved Session Manager document name, matching the policy's ARN. |
| `state_dir` | Absolute path to the existing shared operator state directory. |
| `profile` | Explicit AWS CLI profile for the approved identity. |
| `min_release` | Deployment reader floor, such as `v0.34.0`. Use the card's verified floor. |

`min_release` accepts an optional `v` and three decimal components, without
leading zeros and with at most nine digits each. The tool refuses a pointer
version it cannot parse (R20).
The card must also pin known reader-capable artifact digests. This field
alone does not establish deployment-wide reader compatibility. The release
pin for `--to-sha256` is the architecture's artifact digest; it does not
require `release_tag` to be present.

Provision `state_dir` as root-owned mode 0700, with root-owned ancestors
that are not group/world writable and contain no symlinks. Every operator
must use this directory on the same serialized host. Files are root-owned
0600, regular, single-link files. Preserve the group lock, `active.json`,
transaction `.jsonl` files and observation records. The group subdirectory
is the first 32 hexadecimal characters of SHA256(`group_arn`). `plan` prints
its path, even when the provider observation is missing.

Run the unchanged-member probe with:

```sh
python3 scripts/region-group-probe.py --config '<config.json>' \
  --attended-by '<operator>' probe --member '<iid-a>'
```

Its `status --transaction '<probe-id>'` reads saved evidence only; `resume` with
the same transaction takes the group lock and continues from fresh reads.
Use the probe script's `abandon` only before any group write or Exit intent.
Roll recovery verbs refuse probe journals. An unfinished probe remains active
and blocks plan/roll even while no process holds the lock. A hook/blocked
refusal at final verification needs controller divergence handling, not
deletion of `active.json`.

The probe writes a hash-chained 0600 `probe-<32hex>.jsonl`, including raw member
lifecycle and activity observations. On pass it journals `probe-pass` and
prints a candidate observation record; it never installs that file itself.
After checking the approved unchanged-member probe pass, the controller installs
`provider-observation.json` in that directory with exactly these fields:
`v: 1`, `group_arn`, `hook`, `template` (the exact described LaunchTemplate
object with its pinned numeric version), and `documented_no_hook: true`.
Keep the full probe evidence on the private card. Do not create this record
from an expectation or a fake test. `provider-divergence.json` blocks further
rolls until the controller resolves the provider contract.
Finish or close the diverged transaction before clearing the flag, or the next
resume will write it again.

The tool passes through `AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE` and
`AWS_CA_BUNDLE` for profile and trust configuration. It removes ambient
access keys, profile selection and endpoint overrides from child commands.

## Refusal and recovery

If a transaction's member is lost, use `close-lost --transaction '<id>'` with
the matching script to close it: `region-group-roll.py` for a roll or
`region-group-probe.py` for a probe. The script requires the group lock, an
active unfinished journal, and fresh reads
confirming that the member is absent from the exact group ARN and is terminated
or not found in EC2. It refuses closure for any other state or read error.

The `close-lost` operation records `lost-member-closed` and finishes as a
`failed-member-lost` transaction. This records failure, not recovery. It clears
`active.json` without changing the group, a box, or `provider-observation.json`.
A `provider-divergence.json` record stays in place and is reported in the
output. It continues to block rolls until the controller resolves it. The saved
journal remains available through `status`. A second `close-lost` refuses.

Before group writes, the tool requires min=desired=max=N with N at least two,
all members SSM-online, healthy InService peers in both target groups, exact
identity, current-process admission and role publication. It also refuses a
busy lock, another active transaction, unsafe or missing state, a missing
provider observation, a divergence flag, an existing target permit or an
unchanged target digest. Preparation refuses invalid preserved configuration,
a mismatched signed artifact, a below-floor version or a previous result for
that promotion. Applied, rolled-back and rollback-failed results have separate
messages and do not create another request.

A successful roll lowers minimum, enters Standby with decrement=true, verifies
both deregistrations, installs the permit, applies and verifies. Return restores
desired through ExitStandby; minimum is restored only after the same member and
both target groups are healthy. The permit is revoked last.

The tool never sends CompleteLifecycleAction or ABANDON. It never terminates
a member, explicitly sets desired capacity, or suspends HealthCheck or
ReplaceUnhealthy. Before Exit, doubt leaves the member held in Standby.
After Exit, read the actual lifecycle state. An uncertain response cannot
establish that the member is still protected by Standby.

If Pending:Wait appears after Exit, the tool records `return-hook`, writes
`provider-divergence.json`, prints an alert and stops. This applies at any
readiness level. Resume observes the outcome without sending a completion.
If AWS's default ABANDON terminates or replaces the member, resume records
FAIL and further resumes retain that failure. Further rolls remain blocked.
If AWS returns the same member to InService on its own, the tool enters
Standby with decrement=true, verifies deregistration and keeps the record
and permit. It does not restore minimum in that hold. See the witness's
return table.

The IAM policy grants no direct termination action, but its
`UpdateAutoScalingGroup` permission can change more than minimum. Only this
command may use it in the approved maintenance flow; the policy does not
restrict those request parameters itself.

A Standby wait alerts after 15 minutes and leaves the member, permit and
journal for you. A consumed action is never replayed. If status cannot prove
its completion, investigate under the existing guard. Do not delete used-action
records, relax the permit or issue a hand restart.

For an already restarted, freshly admitted member, finish with:

```sh
python3 scripts/region-group-roll.py --config '<config.json>' return \
  --transaction '<transaction>'
```

For a completed apply still in Standby, before any Exit intent, use:

```sh
python3 scripts/region-group-roll.py --config '<config.json>' rollback \
  --member '<iid-a>' --transaction '<transaction>'
```

Rollback revokes the apply permit and installs an explicit rollback-action
permit with the same transaction and recorded old/new digests. It restores
the local old artifact, verifies a new edge process and proceeds to return.
It is not a console channel rollback or a way to recover every partial apply.

All box operations use `carlos system group-maintenance
{status|permit|revoke|prepare|apply|rollback}`. Group operators never invoke bare
`carlos system apply`. The local permit is
`/run/carlos-group-maintenance/permit.json`; its phase stays `mutation`.
The operator journal carries local-verification, return and revocation phases.
`accepted` is a validator result, not readiness. Before mutation, the action
must match and its consumed flag must be false. After mutation, return requires
the matching consumed action, fresh health and published admission.

Prepare has a five-minute box deadline and six-minute local session bound.
Apply/rollback have a 900-second remote transport bound, TERM then KILL after
30 seconds, and a 990-second local session bound. A timed-out owned session
is terminated and status is read before continuing. These bounds do not make
a partly consumed action replayable.

| Exit code | Meaning and next step |
| --- | --- |
| `0` | Help, clean plan, successful saved-status read or completed requested flow. A status success says nothing about live readiness. Read the journal outcome. |
| `1` | Refused, failed or uncertain operation, including an alert or failed provider probe. Preserve state and inspect it before resuming. |
| `2` | Invalid command-line arguments from argparse. Correct the command. |

An interrupt or forced process kill is not a transaction verdict and can
produce a signal-related exit code. Resume from the journal and actual state.
The box verbs separately use 0 for success/help, 1 for refusal/failure and 2
for invalid arguments; their errors begin `group-maintenance:`.
