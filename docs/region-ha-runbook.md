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

## Replacing, resizing or removing a group member

`carlos system group` changes one group member at a time. Before it rolls, replaces or removes a member, it drains it: each awake host moves to another member, and requests for that host wait a few seconds instead of failing. A member that dies without warning is different. Its hosts still answer 503 with `Retry-After: 10` until their leases expire.

### Before you start

Every box that can send the member a request must run a release with held requests. The tool checks this before each transaction: every live box in the region, fixed forwarders included, must publish `ha_take: 1`, and for `replace` the release the launch template boots must be at or above `ha_floor`. If any box falls short, the tool prints "DR-4's lock-free rule applies" and does not drain. Replace only lock-free members then, as before.

A fixed box that forwards into the region needs `CARLOS_REGION_HA=1` in its host.env. Without it, the box publishes no `ha_take`, and the region stays on DR-4.

Add three keys to the tool's JSON config:

- `ha_floor`: the first release with held requests, for example `v0.35.0`.
- `data_bucket`: the region's data bucket, the same as the members' `CARLOS_HIBERNATE_BUCKET`.
- `data_prefix`: the prefix the hosts' `lock.json` files sit under, usually `instances`.

The operator's credentials need the grants in the region-host module's `group_operator_policy_json` output, and the region's session document must be at the release that adds the drain commands.

### Setting up the operator account

Run `carlos system group` from the deployment's operator account on the operator machine named in the card. Never run it as root or on a box.

Do this once on that account:

1. Install the Session Manager plugin, version 1.2.497.1 or later, on the account's PATH.
2. Create the state directory and make it private:

   ```sh
   mkdir -p ~/.local/state/carlos/group
   chmod 700 ~/.local/state/carlos/group
   ```

   If `XDG_STATE_HOME` is set, use `$XDG_STATE_HOME/carlos/group` instead. The tool refuses to start if this directory is missing, is not owned by the account, or is not mode 700. Its ancestors must not be group- or world-writable. They must be owned by root or the operator account.
3. Put the group's JSON config where the account can read it. Pass its path with `--config`.

The tool keeps one directory per group inside the state directory. Its name is the first 32 hex characters of the SHA-256 of the group ARN. The first run creates it.

### Switching a group from the script

Each group switches from `region-group-roll.py` to `carlos system group` once and never goes back. The two tools do not share state, so this step makes sure the script left nothing open. Do it on the operator host as root while holding the script's group lock:

1. Find the group's script directory: `<state_dir>/<hash>`, where `state_dir` comes from the script's config and `<hash>` is the first 32 hex characters of the SHA-256 of the group ARN.
2. Take the lock and open a shell that holds it:

   ```sh
   flock <state_dir>/<hash>/group.lock sh
   ```

   Do the next steps in that shell.
3. Check that `active.json` and `provider-divergence.json` are both absent from that directory. If either is present, stop and tell the controller.
4. Rename the directory to `<hash>.retired-<date>`, for example `<hash>.retired-2026-11-12`.
5. Delete the group's JSON config file that the script was run with (the card names it) from the operator host so the script cannot run on this group again.

Exit the shell. Only then run `carlos system group` on that group as the operator account.

### Recording the provider observation

Do the one-time switch above first; the probe itself parks a member. Except for `probe`, the tool refuses to change a group until that group's directory holds `provider-observation.json`. Run the probe on one member first:

```sh
carlos system group probe start --config dev-ie.json --member i-0123456789abcdef0
```

When the probe passes, it prints the observation record. The controller reviews the probe's result and places the record as `provider-observation.json` in the group's directory, owned by the operator account and mode 600. The group directory is `<state_dir>/<hash>` from above.

### Running a change

Run one of these from the operator account, for one member at a time:

```sh
carlos system group roll --config dev-ie.json --member i-0123456789abcdef0 --to-sha256 <artifact sha256>
carlos system group replace --config dev-ie.json --member i-0123456789abcdef0
carlos system group remove --config dev-ie.json --member i-0123456789abcdef0
```

For a roll, run `plan` first with the same `--config`, `--member` and `--to-sha256` values. It lists refusals without changing anything. If a command stops, it keeps the transaction. Read it with `status --config <file> --transaction <id>`, then continue it with `resume --config <file> --transaction <id>`. The full list of commands is in [the CLI reference](site/cli.md#carlos-system-group-maintain-one-group-member).

Each one lowers the group's minimum, puts the member in Standby, drains it, checks that no lock still names it, then acts: `roll` installs the new release and returns the member, `replace` terminates it and lets the group launch a new one, and `remove` terminates it for good. At the end the tool prints one line of JSON with what moved.

In that line, `hosts_moved` and `hosts_released` count the hosts that left the member, `longest_hold_ms` is the longest pause a request saw, `todays_answer` counts requests that still got a 503 (aim for 0), `connections_closed_at_bound` counts connections cut at the 60-second limit, and `departure_seconds` is how long the departure took.

The region runs one member short from Standby until the replacement is healthy, usually a few minutes. With two members, the survivor carries every host meanwhile.

### Resizing every member

Set `instance_type` in the region's group module and apply. The plan should show a new launch template version and no instance change. Set `group_launch_template_version` to that version and apply again. Then run `replace` once for each member, waiting for each to finish.

### Scaling in

`remove` refuses if fewer than two members would remain, or if a pool the member served would be left with none. After it finishes, set `box_count` to the new count in the region's tofu and apply. The plan should show no instance change.

### What tenants see

A request that reaches the member during the drain waits while its host moves, then completes on the new member. This covers requests with no body, or a body of at most 64 KiB whose length is known.

These still get 503 with `Retry-After: 10` for the few seconds a host moves:

- a forwarded request whose body is over 64 KiB or of unknown length;
- a request that another box already sent to the member, including most cross-region requests;
- edge-local calls, tunnel deliveries and requests on a regional name for the moving host;
- a request that arrives after the member has started closing its connections.

Keep-alive connections close between requests, server-sent event streams reconnect, and WebSockets still open after 60 seconds are closed. Always-on workers pause until the departure finishes, a few minutes.

### When a drain fails

If the drain fails, the tool does nothing to the instance. It returns the member to service and restores the group's shape, but the member stays fenced: it starts nothing new and takes no new hosts. The tool prints the command that ends this, `cancel-drain --member <id> --transaction <id>`. Run it once you have read the reasons the tool printed.

If the member's agent is still moving hosts, or the tool cannot tell, the member stays in Standby instead. Run `cancel-drain`, then `return --transaction <id>`.

During a successful roll the restarted member is fenced too, from its restart until the tool returns it to service. Other members place nothing on it in that time. That is expected.

Keep DR-4's lock-free rule in every window card until the dev witnesses for replace, roll, resize and scale-in have passed.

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
