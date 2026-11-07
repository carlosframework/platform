# Region HA operator runbook

This page is for operators of a deployment that runs region HA (`CARLOS_REGION_HA=1`). It covers the settings a box needs and the jobs the platform leaves to an operator. The design is in `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`.

## P2b-1 capacity admission

New creates in an HA region need a box with room. A 503 response tells you to retry after 60 seconds. Missing evidence pauses creates. It does not report zero capacity. Existing instances can still wake.

Roll the boxes. Verify their admission reports before enabling the capacity check. Keep the home placement empty. Set the configured region codes and data coordinates on the console.

Named-pool creates need a serving box that reports membership of the requested pool. Older boxes do not report this evidence. If no box confirms capacity and evidence is missing, the create returns 503 because capacity is unknown. Nothing is created. Shared-pool creates use the existing shared-pool reports.

- `CONSOLE_HA_CAPACITY_CONFIG`: JSON, 64 KiB maximum, 200 fixed references maximum.
- `v`: `1`.
- `regions`: canonical region code → `aws_region`, `data_bucket`, `data_bucket_region`.
- `fixed_boxes`: exact box reference → `region_code`, `instance_id`.
- `Retry-After`: `60`.
- Observation interval: 60 s; pass deadline: 45 s; expiry from pass start: 120 s.
- Observation limits: 200 edges, 200 recent status reports, 1000 raw status entries.
- `CARLOS_REGION_METRICS=cloudwatch`.
- T0 first edges publication after upgrade: 1 PUT + 1 index bump per box, once.

## Settings in host.env

A fixed box is one you created by hand, not through Auto Scaling. It reads its region HA settings from root-owned `/etc/carlos/host.env`, mode 0600. The region-host module does not write that file. Write the lines, then restart `carlos-edge.service` on one box at a time. A restart costs about 1 to 11 seconds of held or refused requests on that box.

```
CARLOS_REGION_HA=1
CARLOS_TERMINATION_QUEUE_URL=https://sqs.eu-west-1.amazonaws.com/123456789012/example-host-terminations
CARLOS_HA_FIXED_BOX_IDENTITIES='{"box-a":"i-0123456789abcdef0","box-b":"i-0fedcba9876543210"}'
```

- `CARLOS_TERMINATION_QUEUE_URL` is this box's own termination queue, from the region-host module's `termination_queue_url` output. Each box polls its own queue. Without it, termination recovery does not start, and the journal says so.
- `CARLOS_HA_FIXED_BOX_IDENTITIES` maps each fixed box's reference to its EC2 instance ID, as a JSON object.
  - **Wrap the value in single quotes**, as above. This is how `carlos system host-env write` writes it. systemd removes the outer single quotes and reads the JSON as written. A shell that sources the file keeps the JSON's double quotes only because of the single quotes; without them it strips the double quotes and the value is no longer JSON.
  - Only lower-case letters, digits, `{`, `}`, `"`, `:`, `,`, space and `-` are allowed. A reference is one DNS label. An instance ID is `i-` followed by 8 or 17 hexadecimal characters.
  - The box's own entry must match its own instance ID, or termination recovery refuses to start (`identity_bindings`).
  - Without the setting, a fixed box binds only itself. A fixed peer it has not bound then has no binding, and taking over its hosts after it is terminated falls back to asking EC2 directly.

To roll back, restore the previous host.env and restart `carlos-edge.service`.

### Group members: regional SSM settings

Set `/carlos/<env>/<region>/CARLOS_WILDCARD_DOMAINS` for group members to the same value as the region's fixed boxes. This is a required regional SSM parameter for serving their mirrored wildcards. It is not derived because no allowed source lists the region's static wildcard parents without bypassing the current-set limit.

Group members never contend for the housekeeper lease. At least one fixed box must contend. The platform box always does. Members do not need `CARLOS_DNS_PROVIDER` or a DNS token. After this release reaches the members, remove the hand-set `/carlos/dev/ie/CARLOS_DNS_PROVIDER`. Each member logs `agent: housekeeper: never (group member: deployment-wide duties stay on fixed boxes)` once at startup.

Once this branch is released, group members need neither `CARLOS_DNS_PROVIDER` nor a DNS token to serve the mirrored wildcard. Ordering stays with the issuer. In a member's `carlos-edge` journal, look for this serve-only line from `internal/edge/wildcard.go`. Its exact format is:

```text
edge: wildcard certs on, serve only (%s); this box cannot order wildcards
```

With neither provider nor token configured, `%s` is `CARLOS_DNSIMPLE_TOKEN missing`.

## A fixed box has been terminated: remove its edges file

When a fixed box is terminated, a surviving box recovers its duties. It takes over the box's hosts, timers and due wakes. It does not delete the departed box's edges file (`control/edges/<box>.json`) because the platform cannot prove which instance of a fixed box an edges file belongs to.

Until the old edges file is removed, the departure stays open and pages once an hour (`ha_departure_edges_retained`).

1. Check that the box is terminated in EC2.
2. Read the page or journal line. It names the edges file.
3. Delete that one object from the deployment bucket.
4. Within a few minutes, the surviving box sees that the file is gone, finishes the departure and stops paging.

Never give a new box the reference of a box that has left (next section).

## A fixed box has been recreated: give it a new reference

Every box publishes a signed identity record once, at `control/boxes/<box>.json`. The record is create-only, and the deployment bucket's policy (`BoxRecordsAreNeverDeleted`) refuses to delete it, for every principal. So a reference belongs to one instance for good. A new box under an old reference cannot publish its record or be verified, and the old box's departure would page every hour without end.

Give a recreated fixed box a new reference instead. Do these steps in order:

1. Check that the old box's termination has been seen. A surviving box logs the departure for the old instance ID.
2. Create the new box under a new reference.
3. Add the new reference and its instance ID to `CARLOS_HA_FIXED_BOX_IDENTITIES`. Keep the old box's entry until its departure has finished. Update the value on every fixed box in the region. If group boxes read it from the region's SSM parameter, update the parameter too, then rebuild each group box's host.env with `carlos system host-env write` (as root) or replace the box. A restart alone does not read SSM again. Restart `carlos-edge.service` on one box at a time.
4. Remove the old box's edges file (previous section). The old departure then finishes and stops paging.
5. Once the departure has finished, remove the old box's entry from `CARLOS_HA_FIXED_BOX_IDENTITIES` the same way. The old box record stays in the bucket. It grants nothing.

## Copying a key from a box in another region

A region-host role with SSM parameter scoping (`scope_ssm_parameter_reads`) can read only `/carlos/*` parameters in its own region. A box in one region can no longer read a parameter in another region, for example to copy the secrets key to a new region. The scoping is an explicit Deny, so adding an Allow to the role does not get past it.

Copy the value with an operator credential instead of the box role. This needs no change to the role.

If the box role itself must read it, widen `ssm_parameter_arn` to include that one parameter, or turn `scope_ssm_parameter_reads` off, through the deployment's infrastructure root and with scoped approval. Copy the value, then put the setting back, and check with an IAM policy simulation that the read is denied again.

## A box is holding hosts it does not serve (ha_suspect_holder)

1. Confirm in EC2 that the instance is terminated or is still running.
2. If it is a group member, terminate it in its group with `--no-should-decrement-desired-capacity`.
3. Never terminate a fixed box without a separate decision. Check its storage access and its agent first.

## Install chrony on a fixed box

Before G3 step 4 on the G3 card, install chrony on each named fixed box during an attended maintenance window. Use the reviewed `scripts/region-ha-g3/chrony-fixed-box.sh` through SSM as root, with approval for the named box. Group boxes already configure Amazon Time Sync at first boot.

Run the script from the reviewed checkout or copy that exact script to the box:

```sh
bash scripts/region-ha-g3/chrony-fixed-box.sh
bash scripts/region-ha-g3/chrony-fixed-box.sh --check
```

The install prints package states before and after replacing `systemd-timesyncd` with `chrony`. It refreshes the apt package lists and allows up to 120 seconds for the dpkg lock. Package installation runs without prompts and keeps existing conffiles. It writes `server 169.254.169.123 prefer iburst minpoll 4 maxpoll 4` to `/etc/chrony/conf.d/carlos-fixed.conf` and enables chrony. It restarts chrony on first installation or when that file changes. A second run with the same file still verifies synchronization. It leaves `carlos-edge` and `host.env` alone and does not reboot the box.

Passing output includes a `^*` or `^+` source at `169.254.169.123`, a tracking CSV from `chronyc` running as `carlos` with the edge restrictions, and `Chrony checks passed.` The install also requires `chronyc waitsync 20 2` to succeed. Save the output with the G3 evidence. `--check` reads the package states, exact configuration and sources, reports service states, and requires chrony to be enabled and systemd-timesyncd to be inactive. It then runs the tracking witness in a transient systemd unit with a 30-second runtime limit and collection on success or failure. It does not install packages, write configuration, restart a service or print a rollback hint.

If no matching source appears within 20 seconds, the script exits nonzero and leaves chrony installed. Synchronization or tracking witness failures also stop the script. Any failure after changes begin reports what failed, the current package and service states, and this rollback hint. Run the command only if you decide to restore the previous time daemon.

To restore the previous time daemon, run NEEDRESTART_MODE=l DEBIAN_FRONTEND=noninteractive apt-get -y -q -o DPkg::Lock::Timeout=120 install systemd-timesyncd. This removes chrony.

Do not continue to G3 step 4 after a failed check.

For new fixed boxes, have the deployment's host-init copy the reviewed `scripts/region-ha-g3/chrony-fixed-box.sh` to the box and run it with `</dev/null` after the `carlos` account and `/etc/carlos` exist. Do not apply that user_data change to running boxes, and never re-run user_data on a live box. A user_data change in the flagship root can stop and start the box. Keep this first-boot change separate from the attended convergence above.
