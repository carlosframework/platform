# Group maintenance session document

Create an account-owned Systems Manager (SSM) document for attended group
maintenance. It accepts the operator's framed commands and runs them as root.
Pass its ARN to the existing region-host input:

```hcl
module "maintenance_document" {
  source = "../region-group-operator-document"
  name   = "example-group-maintenance"
}

# In the region-host module call:
# group_operator_session_document_arn = module.maintenance_document.arn
```

Use the document's `name` in the operator configuration. The module also
exports `arn`, `document_version` (the latest version), `hash` and the rendered
JSON `content`. Record the selected document content and version before the
maintenance window. The document has one String parameter, `command`, uses
`NonInteractiveCommands`, and sets Linux `runAsElevated` to true.

This document grants root to anyone allowed to StartSession with it on a
target. The region-host operator policy limits targets to the group's tagged
instances. The document itself does not select targets or grant IAM access.
Review both the document and that policy before deployment.

The optional `description` and `tags` inputs carry no deployment defaults.
Names use 3 to 128 letters, digits, underscores, dots or hyphens; `AWS-`
prefixes and `SSM-SessionManagerRunShell` are refused.

## Command contract

`tool-pattern.txt` and `harness-pattern.txt` are the only pattern sources.
The module reads them with `file()` and anchors the selected branches as
`^T$` or `^(T|H)$`. Their shell quoting matches Python `shlex.quote`, including
its treatment of each single quote. Both branches use this script, with
`NONCE` replaced by 32 lowercase hexadecimal characters:

```sh
[ "$(id -u)" = 0 ] || exit 77; printf '\nNONCE:BEGIN\n'; (INNER); result=$?; printf '\nNONCE:END:%s\n' "$result"
```

The script is shell-quoted as one argument after this exact prefix:

```sh
/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root /bin/sh -c
```

Branch T accepts these inner commands. `SHA` is 64 lowercase hexadecimal
characters, and `B64` contains only `A-Z`, `a-z`, `0-9`, `+`, `/` and `=`.
The permit payload must be nonempty; the root maintenance verb validates
the decoded permit.

```sh
/opt/carlos/carlos system group-maintenance status
/opt/carlos/carlos system group-maintenance prepare --sha256 SHA
printf %s B64 | base64 -d | /opt/carlos/carlos system group-maintenance permit && /opt/carlos/carlos system group-maintenance status
/opt/carlos/carlos system group-maintenance revoke
/usr/bin/timeout --signal=TERM --kill-after=30s 900s /opt/carlos/carlos system group-maintenance apply
/usr/bin/timeout --signal=TERM --kill-after=30s 900s /opt/carlos/carlos system group-maintenance rollback
/usr/bin/timeout --signal=TERM --kill-after=30s 3600s /opt/carlos/carlos system group-maintenance drain --peers=PEERS TX
/usr/bin/timeout --signal=TERM --kill-after=30s 300s /opt/carlos/carlos system group-maintenance drain --cancel TX && /opt/carlos/carlos system group-maintenance status
/opt/carlos/carlos system group-maintenance fence-clear TX && /opt/carlos/carlos system group-maintenance status
/usr/bin/timeout --signal=TERM --kill-after=10s 120s /usr/bin/systemctl stop carlos-edge.service; /usr/bin/systemctl show --property=MainPID --property=ActiveState carlos-edge.service
```

`TX` is a transaction ID: 1 to 80 letters, digits, underscores or hyphens,
not starting with a hyphen. The last four forms serve planned handovers
(region HA spec section 25): `replace`, `remove`, the drained `roll`, and
`cancel-drain` after a failed drain.

Branch H is test apparatus for an attended dev witness. It is absent unless
`harness_bundle_sha256` is set to the approved bundle's 64-character lowercase
hexadecimal SHA256 digest. Set it only for that witness window. During cleanup,
set it back to `null` and deploy a document version without Branch H.

The B5 harness implements this exact install command. `SHA` is the literal
configured digest, and `B64` is 1 to 60,000 characters from the alphabet above:

```sh
umask 077 && mkdir -p -m 0700 /run/carlos-p3b2-fault && printf %s B64 > /run/carlos-p3b2-fault/bundle.b64 && base64 -d /run/carlos-p3b2-fault/bundle.b64 > /run/carlos-p3b2-fault/bundle.tar && [ "$(sha256sum /run/carlos-p3b2-fault/bundle.tar | cut -c1-64)" = SHA ] && mkdir -p -m 0700 /usr/local/lib/carlos-p3b2-fault && tar --no-same-owner --no-same-permissions -x -f /run/carlos-p3b2-fault/bundle.tar -C /usr/local/lib/carlos-p3b2-fault && /bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh install
```

The cap leaves space for framing within SSM's 65,535-character parameter limit:
[https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_StartSession.html](https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_StartSession.html).
The pattern expresses that range with chunks of at most 1,000 characters,
so no counted repetition exceeds RE2's limit. Base64 syntax and archive contents
still need validation during bundle preparation. Pin only a reviewed bundle.

Branch H also accepts `/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh`
followed by `status`, `disarm`, `remove` or `uninstall`, without arguments.
The remaining forms are:

```sh
/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh arm-fault --iid IID --boot BOOT --transaction TRANSACTION --minutes MINUTES
/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh arm-pause --iid IID --boot BOOT --transaction TRANSACTION --minutes MINUTES
/bin/sh /usr/local/lib/carlos-p3b2-fault/fault.sh fault-now --iid IID --boot BOOT --transaction TRANSACTION --minutes MINUTES
```

`IID` is `i-` followed by 8 or 17 lowercase hexadecimal digits. `BOOT` has
lowercase hexadecimal UUID shape, `8-4-4-4-12`. `TRANSACTION` is 1 to 80 letters,
digits, underscores or hyphens. `MINUTES` is 1 to 60 without leading zeros.
Argument order and spaces are fixed. The harness must validate the supplied
identity and transaction against the member before arming a fault.

Use `scripts/region_group_frames.py` to build H commands without executing them:
`install_command(bundle_b64, sha256, nonce)` and
`harness_command(verb, nonce, *, iid=None, boot=None, transaction=None, minutes=None)`.
The latter requires all four keyword fields for arm commands and `fault-now` and refuses them
for other verbs. The helper derives its frame from the real operator's status
command, so the framing stays shared without editing the operator.

## Offline checks

From the repository root:

```sh
python3 -m unittest scripts/region_group_document_test.py
tofu -chdir=infra/modules/region-group-operator-document init -backend=false
tofu -chdir=infra/modules/region-group-operator-document test
```

Python checks the shared patterns against real operator output and rejects
altered commands. The OpenTofu tests use a mock AWS provider. These checks do
not establish live SSM validation, elevation or IAM enforcement; retain those
checks in the approved witness window.

Operator-facing diagnostics are centralized in `text.json` and the helper's
`TEXT` table. The document description is the configurable `description`
input, with its generic default in `variables.tf`.
