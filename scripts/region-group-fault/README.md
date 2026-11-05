# Attended member fault harness

Block one member's public HTTPS traffic for the Standby witness. Use a reviewed bundle through the approved session document's Branch H, after the controller rehearses it on the pinned build. This implementation made no live AWS calls.

```sh
python3 scripts/region-group-fault/bundle.py --output '<evidence-dir>/bundle.tar'
```

Record the printed SHA256 and set B2's `harness_bundle_sha256` to that digest
for the approved window. `client.py` builds commands with
`region_group_frames.py`. Each call requires `--profile`, `--region`,
`--document` and `--target`; `--dry-run` prints the exact command.
Arming also requires `--iid` matching the target, `--boot`, `--transaction`
and `--minutes 35`. Minutes must be 1 to 60 without leading zeros.
There are no deployment defaults.

| Verb | Effect |
| --- | --- |
| `install` | Deliver and hash-check the deterministic bundle. Log installation. |
| `status` | Return framed JSON, at most 8 KiB: installed hashes, marker state, drop-in, table, counters, timer and recent log lines. |
| `arm-fault` | Validate iid and boot, then write the root-only marker and edge pre-start drop-in. |
| `fault-now` | Validate iid and boot, then inject without a permit for the separate already-admitted live-process fault. It cuts its own SSM session. |
| `arm-pause` | Arm the pre-start boundary for user `carlos`. Root SSM remains reachable for Step 6 rollback. |
| `remove` | Delete only `inet carlos_p3b2_fault` and verify absence. Stop the expiry timer after deletion. Leave the marker and drop-in alone. |
| `disarm` | Remove the pending marker and drop-in, then reload systemd. Leave an active fault and its timer alone. |
| `uninstall` | Remove the fault, disarm, stop expiry units and delete installed files and harness state. Return cleanup evidence. Export the full log first. |

For Window B, deliver, read status and compare hashes. Before arming on a group member, require `rehearsal_override` to be `false` in `status`. Rehearse expiry on the member before injecting. Record the short `fault-now` outage separately from the roll. An END frame from `fault-now` means "not proven injected": read `status` to confirm the table and counters. The R6 check requires a refusal to return zero.
After recovery, arm the restart fault, run the attended roll and
observe Standby. After every roll, check `status` and run `disarm`, including
a failed roll. After expiry, read status and verify the table is absent.
Export the log, uninstall, then check the table, drop-in, expiry units,
installed directory and state directory are gone. Disable Branch H afterward.

`roll --transaction` resolves the transaction-binding blocker: choose an unused
ID, invoke `fault.sh arm-fault` through the client, then roll with that same ID.
Read back the marker before rolling:

```sh
tx="roll-$(python3 -c 'import uuid; print(uuid.uuid4().hex)')"
python3 scripts/region-group-fault/client.py --profile '<profile>' \
  --region '<aws-region>' --document '<document>' --target '<iid-a>' arm-fault \
  --iid '<iid-a>' --boot '<boot-id>' --transaction "$tx" --minutes 35
python3 scripts/region-group-fault/client.py --profile '<profile>' \
  --region '<aws-region>' --document '<document>' --target '<iid-a>' status
python3 scripts/region-group-roll.py --config '<config.json>' --attended-by '<operator>' roll \
  --member '<iid-a>' --to-sha256 '<new-artifact-sha256>' --transaction "$tx"
```

After the roll, including a failed attempt, run these as soon as access returns:

```sh
python3 scripts/region-group-fault/client.py --profile '<profile>' \
  --region '<aws-region>' --document '<document>' --target '<iid-a>' status
python3 scripts/region-group-fault/client.py --profile '<profile>' \
  --region '<aws-region>' --document '<document>' --target '<iid-a>' disarm
```

For Step 6, choose a new ID and arm the pause with `arm-pause --transaction <tx>`
before `roll --transaction <tx>`. The new edge cannot reach public
HTTPS, keeping admission closed before Exit intent. Use the existing operator's
rollback for the same transaction while root SSM works. Remove the pause when
ready to observe rollback readiness and perform the guarded return. Act within
the pause's expiry bound.

## Local evidence and removal

The root-only `/var/lib/carlos-p3b2-fault/log.jsonl` records UTC arm/consume
times, timer activation and verification, table addition, counters, expiry and
removal readback. It is append-only until uninstall. Export it first: uninstall
removes harness state. A lost SSM response is uncertain; inspect local evidence
after access returns.

The rules drop TCP/UDP 443 and matching replies outside IMDSv2-reported VPC
IPv4 CIDRs, 127/8 and 169.254/16. DNS, NTP, metadata and private peer traffic
remain available. Metrics, queues, EC2 API traffic and ACME are also affected.
IPv6 HTTPS uses a separate expiring set that excludes `::1/128` and `fe80::/10`.

Pause mode marks only `carlos` output connections with `0xc350b205`; input
rules require that mark and established state. An existing flow is marked on
its next outbound packet. Reserve that mark in the member's policy: connection
marks can outlive removal of the table and are not cleared by this harness.

Arming refuses a loaded expiry timer unless it is inactive. Use `remove` to
delete the old table and stop that timer before arming again.
The local expiry timer is verified before injection. Kernel set timeouts are
a second removal mechanism. Unsupported interval timeouts produce a warning
and timer-only operation; the kernel-expiry rehearsal must fail in that case.
Expiry never acquires the operator lock, restarts a service or makes a network
call. The pre-start hook always returns zero. It waits for a separate root
worker, capped at 60 seconds, to keep nftables outside the edge sandbox.
The worker waits up to 10 seconds for the operator lock. It never initiates
an edge restart.

## Controller rehearsal

`rehearse.py` requires profile, region, subnet, security group, instance profile,
AMI, bucket, key prefix, pinned binary path and SHA256, pinned commit and evidence
directory. Use `--help` for flag spelling. `--dry-run` prints every AWS command
as a JSON argument array, including teardown, without invoking AWS. It still
checks the local binary hash and pinned git unit paths.

The driver tests pre-start expiry, consumed-marker refusal, kernel expiry,
pause isolation and drop-in survival on one disposable `t4g.small`. An independent
local probe records root and `carlos` HTTPS transport results for S3 and SSM.
HTTP error responses count as working transport. Session Manager `NotConnected`
is recorded separately from the slower agent `PingStatus`.

The kernel phase delays the timer to five minutes while the fault rules last one minute. This root-only rehearsal switch is not a Branch H verb and must never be installed on a group member.

The driver extracts `60-hairpin.conf`, the hairpin reset service and the
`carlos_group_imds` setup from `group-init.sh.tftpl` at the pinned commit.
It installs the units and IMDS rules unchanged, resolving the runner's `carlos`
uid. Evidence includes source hashes, the effective pre-start commands, the
IMDS table and reset/edge journals. Hairpin installation, protected address
state and sysctl setup are skipped because the runner has no signed group
marker or address snapshot. The reset hook can therefore be a no-op; inspect
its journal before accepting the ordering evidence.

Phase 5 proves drop-in/marker file survival across unit rewrite and
`daemon-reload`, not the guarded `requireGroupMaintenance("repair")` path:
there is no group marker on the runner. It compares file hashes across rewriting
`carlos-edge.service` and `50-group.conf`. It does not invoke `adopt`.
Only each phase's deliberate restart may restart the edge while armed.

Each run retains private local evidence under its run token and uploads it,
the bundle and pinned binary under the supplied S3 prefix. The driver always
requests termination on exit or SIGINT/SIGTERM/SIGHUP, retries failures and
waits for the terminated state. The root volume mapping uses the AMI's
`RootDeviceName` from `describe-images`.
Unresolved cleanup prints `LEAKED`. Retain uploaded evidence under the card's
policy. Operator wording is centralized in `text.json` and the frame helper's
`TEXT` table for the controller's later copy pass.
