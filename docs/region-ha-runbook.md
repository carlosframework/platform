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

A fixed box is one you created by hand, not through Auto Scaling. It reads its region HA settings from root-owned `/etc/carlos/host.env`, mode 0600. The region-host module does not write that file. Write the lines, then restart `carlos-edge.service` on one box at a time. A restart costs about 1 to 11 seconds of held or refused requests on that box. On a box attached to a load balancer with its ingress drain set up, a restart takes longer and aims to cost no failed requests through the load balancer, apart from the cases listed in [Restarting a fixed box](#restarting-a-fixed-box). That target is measured, not proven.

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

### Group members: the apps domain

Group members read `PLATFORM_APPS_DOMAIN` from `/carlos/<env>/shared/PLATFORM_APPS_DOMAIN`. With it, a member serves the wildcard certificate of every account in the deployment, so adding an account to `CONSOLE_HA_POOL_ACCOUNTS` needs no `CARLOS_WILDCARD_DOMAINS` entry and no member replacement. Use the same value as the fixed boxes' `host.env`.

Members do not check DNS health. Their domains loop stays off, and each member logs `agent: domains loop disabled: group member: ...` once at startup. Custom domains on HA apps are not supported on members yet.

#### Seeding it

A member on an older release refuses the parameter and fails to boot. Seed it only after every group of the deployment runs a release that allows it:

1. Roll the release onto every group with `carlos system group roll`. Do not change a group's pins any other way.
2. For every group, in every AWS region, check that the bootstrap object, `boot/bootstrap-sha256`, the launch template's expected release and the channel artifact all name the release; that no instance is in `Pending` or waiting on a lifecycle hook; and that `CARLOS_STEERING_ZONE_ID` is not set for the group. If any group fails a check, stop and seed nothing.
3. In each AWS region that runs a group, write `/carlos/<env>/shared/PLATFORM_APPS_DOMAIN` as a SecureString under the deployment's configuration key, without overwriting an existing value, and read it back. The value is lower case with no trailing dot, for example `oncarlos.com`.
4. Replace members one at a time. Each new member logs `edge: wildcard certs on (static [...], apps domain "<apps>", ...)`. If the first replacement in a region does not come up, delete that region's parameter and stop.
5. Leave `CARLOS_WILDCARD_DOMAINS` as it is, including any `<sqid>.<apps>` entries. Removing those entries is a separate change.

#### Rolling it back

Before you delete the parameter, list the URLs of every HA app on the members. If any app serves on an account subdomain (`<app>.<name>.<apps>`), or on a `<sqid>.<apps>` parent that is not in the region's `CARLOS_WILDCARD_DOMAINS`, do not roll back: those URLs stop working without the parameter. Fix forward instead. Otherwise, delete the parameter in each region, then replace the members.

#### Later changes

Before you pin any group in a region to an older release, delete the parameter in that region. When you add a group in a new AWS region, seed the parameter there before its first member boots.

`carlos system host-env seed` now writes `PLATFORM_APPS_DOMAIN` to the shared scope when the file carries it. Until every check in step 2 passes, seed from files without it.

A new app of an account with no `CARLOS_WILDCARD_DOMAINS` entry can take up to 30 seconds to reach a member that has not heard of it yet. Until then the member shows the "still being set up" page.

## Replacing, resizing or removing a group member

`carlos system group` changes one group member at a time. Before it rolls, replaces or removes a member, it drains it: each awake host moves to another member, and requests for that host wait a few seconds instead of failing. A member that dies without warning is different. Its hosts still answer 503 with `Retry-After: 10` until their leases expire.

### Before you start

Every box that can send the member a request must run a release with held requests. Before each transaction the tool reads every edges file in the deployment, whatever its age, and each one must publish `ha_handover: 1`. Every box listed in the config's `fixed_boxes` must have an edges file. For `replace`, the release the launch template boots must be at or above `ha_floor`; for `roll`, so must the release you roll to. If anything falls short, the tool prints "DR-4's lock-free rule applies", names the box, and does not drain. Then change only members that hold no host's lease, as before.

`ha_take`, which a fixed box publishes when its host.env sets `CARLOS_REGION_HA=1`, is not part of this check. It matters only for boxes that take hosts over from a member.

Add four keys to the tool's JSON config:

- `ha_floor`: the first release with held requests, for example `v0.35.0`.
- `data_bucket`: the region's data bucket, the same as the members' `CARLOS_HIBERNATE_BUCKET`.
- `data_prefix`: the prefix the hosts' `lock.json` files sit under, usually `instances`.
- `fixed_boxes`: every fixed box in the deployment, by its box reference (`box-one`, `box-two`). A deployment with no fixed boxes sets `no_fixed_boxes: true` instead. Set one or the other, not both.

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

An app enabled with `carlos instances enable --pool <pool>` gets its own default host (`<app>.<domain>`), and that host is born HA in the pool too. Deploying the app wakes it, so it holds a lease on a member even if nobody uses it. Under DR-4's lock-free rule the tool then refuses to roll or replace that member ("A lock still names the member: <host>") until the host goes idle and gives up its lease, about 15 minutes after its last request. Wait by reading the host's lock: it is free once it reads `released/v1;…` or names another box. A `released/v1` marker still carries the old member's instance ID, so judge by the prefix, not by the ID.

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

## Restarting a fixed box

A fixed box that is a target of a region's load balancer takes itself out of the load balancer before its edge stops. This is the ingress drain. Its design is in `docs/superpowers/specs/2026-11-10-fixed-edge-ingress-drain-design.md`. Group members do not use it; `carlos system group` takes them out through Standby instead.

### What the drain does

1. The box fails its load balancer health check on purpose, and keeps serving requests to apps that are already running. From here until the agent exits it starts no app on this box: a request that would wake one gets 503 with `Retry-After: 10`.
2. Every 2 seconds it reads its target groups until each one reports it `unhealthy` (or `unhealthy.draining`) and at least one other target `healthy`. That must hold for another 10 seconds. A confirmation must start within 90 seconds and this step ends by 100 seconds whatever the reads do.
3. It closes its public listeners gracefully: it stops accepting connections, lets requests already under way finish for up to 30 seconds, and then cuts anything still open. The whole drain has finished within 140 seconds of the request.
4. systemd then stops the tenants and the edge as before.

### You do not need to do anything

Every planned stop of the edge drains on its own:

- `carlos system apply` and `carlos system rollback` ask for the drain after their own checks pass and before they change anything. An apply of the release already installed, or a refusal, restarts nothing and asks for no drain. One case can still drain and then refuse: on a box with root moves required and an armed floor, a rollback below the running release can be refused after its drain by a check that runs only at the binary swap. The box then stays out of the load balancer until the agent's 3-minute exit, a clean shutdown and restart. Clients see no errors, because the load balancer had already withdrawn the box.
- `systemctl restart carlos-edge`, `systemctl stop carlos-edge`, a reboot and a poweroff run the drain through `carlos-edge-drain.service`. That unit is started with the edge, and its stop runs the drain before any tenant or the edge stops.

Expect a planned stop to take 30 to 60 seconds longer than before, and up to about 2 minutes 20 seconds at worst. The box's own hosts (fixed, non-HA hosts it serves) are unreachable for that extra time. After the restart, the load balancer sends the box new traffic only after two passing health checks, about 20 seconds after tenant admission opens. The other targets carry the traffic in the meantime.

These stops are **not** drained, and behave as before:

- The first roll onto a release with the drain. The agent being stopped is the old one, which has no drain. The verb logs that the agent has no ingress drain and carries on. So does any automatic rollback during that first roll.
- Recovery of an interrupted or failed self-update (`carlos-system-recover.service`). The recovery verb itself does not ask for the drain, because the edge has usually already stopped by then. It restarts the edge with systemctl, so if the edge is still running and `carlos-edge-drain.service` is active, that unit's stop runs the drain as for any restart, using the binary then on disk. If that binary has no drain, nothing is drained.
- Crashes, `systemctl kill`, and an instance that dies. The load balancer notices only after two failed health checks, about 20 seconds.

While the drain runs, the box itself also behaves differently:

- Requests that need an app woken on this box get 503 with `Retry-After: 10`, and the client retries through the load balancer.
- An app on this box that is due to hibernate stops only after the drain has finished.

### Reading the result

The drain unit writes two lines to the journal. Read them with:

```sh
journalctl -u carlos-edge-drain
```

`carlos system apply` and `rollback` print the same two lines, after `system apply: `.

The first line is the summary:

```text
ingress drain: result done, verdict withdrawn
```

The second line is the whole report as one line of JSON, after `ingress drain report: `. It has the time each step ended (`started_at`, `health_failed_at`, `wait_ended_at`, `listeners_closed_at`, `finished_at`), the target groups' states over time (`polls`), and from step 3 the requests that finished (`finished`), the requests cut at the 30-second limit (`closed`) and the edge-held event streams closed (`held_closed`).

The agent also logs one line in `journalctl -u carlos-edge`, starting `agent: ingress drain done:`, with the same verdict and counts.

The `result` can be:

- `done`: the drain ran. Read the verdict.
- `not_armed`: this box has the drain set up but could not run it, and the stop went ahead as before. The reason says why, for example a target group it names is not in the box's own account and region, the box's instance ID is not known, or the edge is not running.
- `group_member`: the box is a group member. Expected; members leave through `carlos system group`.
- `refused`: the drain did not start, usually because a region HA connection drain was already running. The stop went ahead as before.

Other summary lines, with no report, mean nothing was drained:

- `the agent's drain socket is not answering`: no agent answered. The edge may already have stopped, or the box is not set up for the drain at all: a fixed box with region HA off, or with no `CARLOS_INGRESS_TARGET_GROUPS`, does not serve the drain socket, so it gives this line rather than `not_armed`. Check host.env and `journalctl -u carlos-edge` before concluding which.
- `the agent has no ingress drain (an older release)`.

### The verdict

`withdrawn` is the good case. The box read every target group reporting it `unhealthy` or `unhealthy.draining`, with another target `healthy`, and that held for a further 10 seconds before the listeners closed. That is what the target groups reported, not proof that no load balancer node sent a new connection afterwards: AWS documents no bound on how long its nodes take to act on that state. The aim is no failed requests through the load balancer, and it is measured, not proven. Even with `withdrawn`, these can still fail, as they did before the drain:

- requests for any host the restarting box holds, fixed or HA. Its fixed hosts are down for the restart, and peers answer 503 `Retry-After: 10` for its HA hosts until they move;
- a connection the box had accepted whose request headers had not all arrived when the listeners closed. It is closed without an answer;
- requests still running at the end of the 30-second wait, such as slow uploads or downloads;
- long-lived streams (server-sent events, WebSockets) still open at the end of the wait. They are closed and reconnect through the load balancer to another box.

`unverified` means the drain could not confirm that. It still closed the listeners and let the stop go ahead, because a stop is never held up. Clients may see a few errors, as before the drain existed. The reasons after the colon in the summary line say why:

- `target group retention: ...`: the drain could not confirm that the target groups keep open connections long enough. Two different causes share this prefix, so read the rest of the line before changing any infrastructure:
  - `target group retention: target group <arn>: unhealthy connection termination is on` or `... draining interval ... is below 3m0s`: the attributes are not applied. Apply them (next section).
  - `target group retention: target health reader: ...` or another error after the prefix: the box could not build its reader or read the attributes, for example missing read rights or an AWS error. The attributes may be fine; fix what the error names.
- `not healthy at start: target group <arn> reports <state>`: the box was already not healthy when the drain began, so the drain cannot tell how long it has been that way. It is judged on the first read that succeeds, so it can also appear when the first reads failed for more than about 20 seconds: by then the drain's own failing health check has made the box unhealthy. Either way the drain errs toward `unverified`.
- `ingress drain: no public listener is registered ...`: the edge runs in dev mode with plain HTTP, which the drain does not close. Only seen on a dev box run by hand.
- `the settle did not end within 1m40s of the request`: the target groups had marked the box unhealthy, but the 10-second check was not finished 100 seconds after the drain began, usually because reads were slow.
- `target group <arn> reports healthy` (or `initial`): after 90 seconds the target group still had not marked the box unhealthy.
- `no other healthy target: target group <arn>`: the box was the last healthy target. When every target is unhealthy the load balancer fails open and keeps sending traffic to all of them, so draining this box protected nobody. Bring another target into service before you restart this one.
- `read failed: ...`: the box could not read its target groups (for example, the role lacks the read rights). The error is in the line.
- `the target groups withdrew the box only after the cap`: the target groups marked it unhealthy, but only after 90 seconds.

### If the edge does not stop

After the listeners close, the box serves nothing on its public ports. If the agent is still running 3 minutes later (someone stopped only `carlos-edge-drain`, or a verb failed after the drain and never restarted the edge), it logs `ingress drain ended without a stop; exiting` and shuts itself down as for a normal stop, so a fixed HA box still releases its hosts cleanly. If it is still running 90 seconds after that, it exits at once. systemd restarts it, and the box comes back into the load balancer after tenant admission opens and two health checks pass. You do not need to step in.

### Setting it up on a deployment

Do these steps in this order, on the deployment's card. Until step 3, the box has no drain and every stop behaves as before; the drain unit logs `the agent's drain socket is not answering`.

1. Apply the region-host module with the target group attributes (unhealthy connection termination off, a 180-second draining interval) and, for the fixed box, `ingress_target_group_arns` set to the target groups it is attached to. This gives the box's role the read-only `elasticloadbalancing:DescribeTargetHealth` and `DescribeTargetGroupAttributes`. No target is re-registered.
2. Check every target group:

   ```sh
   aws elbv2 describe-target-group-attributes --target-group-arn <arn>
   ```

   `target_health_state.unhealthy.connection_termination.enabled` must be `false`, and `target_health_state.unhealthy.draining_interval_seconds` must be `180`.
3. Take the module's `ingress_target_groups` output and write it into the fixed box's host.env as `CARLOS_INGRESS_TARGET_GROUPS`, through the stack that owns the box's host-env parameters. The module does not write it. For example:

   ```
   CARLOS_INGRESS_TARGET_GROUPS=arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/example-80/0123456789abcdef,arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/example-443/fedcba9876543210
   ```

   `carlos system host-env write` and `seed` refuse a malformed value. A value naming another account or region is caught when the drain is asked for, and the drain answers `not_armed`.
4. Restart `carlos-edge.service` on the box. The agent logs `agent: ingress drain armed for 2 target group(s)`. The next planned stop drains.

If the key arrives before the attributes anyway, the drain reports `unverified: target group retention`, never `withdrawn`.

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

## A host waits 15 minutes after an unclean release

When a box lets a host go without a clean release, after the host's database had started replicating, no box can wake the host again until 15 minutes after that release. Requests to the host get 503 with a `Retry-After` that counts down to that time.

When the boxes in a group have `CARLOS_HA_GENERATIONS` set to `fast`, a host in storage-generations mode is woken at once after an unclean release instead of waiting 15 minutes; the folder design makes the wait unnecessary. See [Storage generations](#storage-generations).

This happens when the release's final sync fails or times out, when the write fence stops an instance during a storage outage, or when the upload of the host's files fails or runs out of time. The wait gives any upload the old box still had in flight time to land before another box starts writing the same data.

The host's lock reads `released/v1;…`, its `carlos_release` field, or `carlos_release_g` on a host with storage generations, has `"clean": false` and neither `"settled": true` nor `"finalized": true`, and the journal of the box trying to wake it says `LEASE HELD` by that `released/v1` owner.

Nothing: the host wakes on the next request after the 15 minutes. Do not edit or delete the lock to hurry it, because that is exactly the race the wait prevents. If a host waits like this after every sleep, its release keeps failing at the same step. The old box's journal has the release error, starting `files:` or `final sync:`, which says which step failed and why.

## Storage generations

A holder is the box currently serving the host. A host with storage generations keeps each holder's copy of its database in its own folder, `instances/<host>/g-<number>/`. The file `instances/<host>/head.json` names the folder in use. A late upload from a box that lost the host stays in that box's folder and is not read.

### Switching it on

Set `CARLOS_HA_GENERATIONS` in the group's host.env, one group at a time. For group members, set the regional SSM parameter `/carlos/<env>/<region>/CARLOS_HA_GENERATIONS`. Building host.env refuses any value but `0`, `off`, `on` or `fast`.

- `on`: Each wake copies the previous holder's data into a new folder before serving the host. Existing waits stay as they are.
- `fast`: The same, and a host whose holder released uncleanly or was terminated wakes as soon as [the termination is proven](superpowers/specs/2026-10-26-region-ha-without-claims-design.md#92-confirmation) instead of waiting 15 minutes. After a crash, a member whose forward to the dead holder fails asks EC2 about that instance in the background. The request gets a 503, and a later request is served by the member once EC2 reports the instance terminated. EC2 can take several minutes to do that (6m20s for a panicked instance in the dev drill). A host that gets no requests, or only reconnecting held streams, is recovered when the dead holder's lease expires.

Turn on `on` first and run the drills before `fast`.

Group members serve hosts with storage generations. So does a fixed box set to `single`, described [below](#a-box-that-serves-its-region-alone). Any other box, such as a member with the switch off, refuses the host's lock with `generations lock on a box that takes none (a fixed box, or the switch off)` and answers the request as unavailable. Requests are served only when they reach a box that takes these locks, through the region's ingress or placement. Fixed boxes still serve ordinary HA hosts as before.

A box on this release that takes no generations lock (a fixed box, or a member with the switch off) publishes `refuses-generations-lock-1` in its edges file. Placement and a member's drain never send a host whose lock is a generations lock to such a box. Boxes on an older release publish nothing either way and are chosen as before: an older member with the switch `on` or `fast` takes generations locks, but an older fixed box, or an older member with the switch off, refuses them. So switch every member on before rolling, roll the members first and the fixed boxes last, and keep fixed boxes out of member pools while generations are on until every box in the pool runs this release, as on dev, where sophie and leo are out of `hapair`. A drain leaves a generations host awake, and fails with `no successor takes the host`, when its check before the move finds no other box that can take it. A box that passes that check and then refuses the take still fails the move after the host has stopped.

Set `CARLOS_HA_GENERATIONS` to `on` on the region's fixed boxes too, in their own host.env. They still refuse hosts with storage generations, but the setting arms their [floor](#the-floor-nothing-below-vg), so they cannot be rolled back to a release below vG that would take such a lock.

Never turn the switch off on a group's members once a host has `head.json`. A member with the switch off refuses those hosts as a fixed box does, so with every member off they cannot wake anywhere.

Before the first group in a deployment is switched on, the console must be at vG or later (see [the floor](#the-floor-nothing-below-vg)). Never roll the console back below vG while any host has `head.json`. An older console reads the host's root folder, not the folder `head.json` names. Its database door, backups, seed copies and drills then return stale data with no error for up to 7 days, and report no replica once the root folder is deleted.

### A box that serves its region alone

Set `CARLOS_HA_GENERATIONS` to `single` on a fixed box that is the only one serving its region's HA hosts. New HA hosts there start with storage generations, and each wake gets a new folder, as on a group member set to `fast`. HA hosts that were already there keep their ordinary storage. A group refuses this value.

It adds about half a second to a typical wake. A host with many small backup files can take several seconds longer.

Use it for test hosts only until #2176 and #2178 are closed. The first can lose recent changes after a crash. The second can stop the box waking a host until its agent restarts.

Before you switch it on:

- Set `single_box_generations` to `true` for the box in its `region-host` module, and apply it. Without this permission, a wake that has data to copy fails.
- Every box that can serve the region, and the console, must be at vG or later (see [the floor](#the-floor-nothing-below-vg)).
- `/opt/carlos/carlos`, `/opt/carlos/carlos.prev` and, if there is one, `/opt/carlos/system/guard/carlos` must all list `replica-generations-single-1` in `version --json`. If `carlos.prev` doesn't, install one more release first.
- Hold releases until you have finished. No update may be waiting or running: the box runs the release its channel names, `carlos-system-update.service` is inactive, and `/opt/carlos/system/router/journal.json` does not exist.

Then:

1. Add `CARLOS_HA_GENERATIONS=single` to the box's `/etc/carlos/host.env`.
2. Run `systemctl restart carlos-edge`. This takes the box's sites offline for about 11 seconds.
3. Run `systemctl start carlos-adopt.service`, then check that `/etc/carlos/ha-generations-single-floor` exists.
4. Repeat the last two checks above before you create an HA host there.

Never remove or change the setting while any host there has `head.json`. No other box can start those hosts. If it does change, the agent logs this each time it starts:

```text
ALERT: storage generations: CARLOS_HA_GENERATIONS is no longer single; instances with head.json cannot start here
```

The box also refuses any release that does not list `replica-generations-single-1`, on the same paths as [the floor](#the-floor-nothing-below-vg), with `is or was single` in the refusal. That stays true after the setting is removed. Do not delete `/etc/carlos/ha-generations-single-floor` while any host there has `head.json`.

### The floor: nothing below vG

vG is the release that carries storage generations, the first whose `carlos version --json` reports `replica-generations-1`. A box older than vG would read a generations host's lock as an ordinary lock and serve stale data.

Before switching a group on, set its `generations_floor` to vG. The group roll refuses any member below that release and any member that does not report `replica-generations-1`. It also refuses while a declared fixed box has no edges file, because that box's release is unknown. Do not lower or remove the floor while any host in the group has `head.json`.

The box enforces it too. A box whose host.env sets `CARLOS_HA_GENERATIONS` to anything but `0` or `off` refuses to activate a binary that does not report `replica-generations-1` in `carlos version --json`, and keeps the running binary. This covers an update, a rollback, `install-channel` and boot recovery, on fixed boxes and group members alike. The recovery unit makes the same check with `carlos system generations-allows-prev /opt/carlos/carlos.prev` (exit 0 allowed or not armed, 1 refused, 2 bad arguments). The refusal reads:

```text
this box serves region HA storage generations (CARLOS_HA_GENERATIONS is or was on); <binary> does not, so it cannot run here. Roll forward, or to a build at or above the first one with replica-generations-1.
```

The refusal stays after the switch is removed. When a root process on the box first sees the switch on, it writes `/etc/carlos/ha-generations-floor`, and the box keeps refusing while that file exists. The adopt pass, which runs at boot and every hour, writes it, and so does any update or recovery. Do not delete the file while any host the box serves has `head.json`.

On a box with the guard armed, the guard binary `/opt/carlos/system/guard/carlos` is not refreshed by updates, and a guard binary older than vG recovers without this check. Before switching such a box on, check that both `/opt/carlos/carlos` and `/opt/carlos/carlos.prev` report `replica-generations-1`, as for [PROXY protocol](#the-floor-nothing-below-vn-on-an-nlb-target).

### A wake refused with ha_generation_refused

The box refused to start the host. The journal line names the reason:

- `clean_marker_above_l0` and `no_plan_to_l0` mean the previous holder's data does not reach the last safe point recorded for its release.
- `no_l0` and `empty_plan_with_data` mean the previous holder's copy holds no usable starting point.
- `file_over_5gib` means one file is too large to copy.
- `hidden_files` means this would be the host's first start in the new storage layout, and the old folder holds newer files that the copy would leave out, or a file that can't be read. Nothing was copied. Follow [When a restore would leave out newer files](refused-backup-runbook.md).
- `head_missing` means generation folders exist but `head.json` does not.
- `lock_not_generations` means a box that takes no generations locks (a fixed box, or a member with the switch off) met an ordinary lock on a host that has `head.json`. No box at vG or later writes an ordinary lock over a generations lock, so a binary below the floor took that lock, or someone edited it by hand.

L0 is the newest level of the host's database copy, where each uploaded change lands first. The host stays down and pages once an hour. Do not edit `head.json` or the lock to get past it.

To restore the host, choose a folder to restart it from and point the host at it with `carlos ops ha-generations`. Run each step on a box as the carlos user.

1. List the host's folders with `carlos ops ha-generations list <host>`. It shows the folder `head.json` names, the folders in its history, each folder's last usable transaction and the lock. Choose the folder `head.json` names or one marked `(in history)`. Point refuses any other folder.
2. Check that folder with `carlos ops ha-generations verify <host> --gen <g-N>`. It restores the folder into a temporary file, checks it and removes the file.
3. Do a dry run with `carlos ops ha-generations point <host> --gen <g-N> --accept-loss-after <txid>`, where `<txid>` is the folder's last usable transaction from `list`. It writes nothing. It prints one sentence that says what is lost, then each file it would write and what it would copy, in order. Read that sentence.
4. Run the same command again with `--yes`. Pointing at the folder `head.json` names keeps the host's data up to `<txid>` and permanently gives up every transaction after it. Pointing at a folder from the history permanently gives up every change written after that folder stopped being current, whatever the transaction numbers: they cannot be compared between folders. Point copies the folder you chose into a new one, and `head.json` names the copy. An upload that arrives late in the old folder is not in the copy. If point stops before it writes `head.json`, what the host starts from has not changed. If it stops at any step, run `list` again. If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at the folder the message names. Point refuses a host whose lock expired without a release. Send that host a request first, then run `list` again. If the host started, do not point it. If the lock now shows a release, point. If the lock has not changed, the wake was refused before it took the lock. The box's journal says why, and that has to be fixed first.
5. Wake the host by sending it a request.

If verify says the folder named in `head.json` is damaged and cannot be restored, and the host's wake was refused with `ha_generation_refused`, the host cannot restart from that folder. This can happen when the folder's newest L0 upload files are lost. The `ha_generation_refused` reason may be `clean_marker_above_l0`, `no_plan_to_l0` or `no_l0`. A first folder with no uploads yet is not damaged. Its next wake starts normally. If verify says the failure does not show damage, fix the cause and run verify again. For a damaged folder, run `carlos ops ha-generations list <host>` and start with the first non-`root` folder on a `history:` line. Verify it. If it passes, point the host to it using its last usable transaction from `list`. If verify says it is damaged too, try the next non-`root` `history:` line. If verify says its failure does not show damage, fix that and verify the same folder again. If no history folder other than `root` passes, point cannot recover the host. Report it on discussion #1764. Pointing the host to an older folder loses every change written after that folder stopped being current, including changes still present in the lost folder's compacted files. The 2026-12-07 dev drill lost 138 transactions. There is no supported way to restart from a damaged folder.

A host refused with `head_missing` has no `head.json`, and `carlos ops` has no recovery for it yet: point refuses it.

A host refused with `lock_not_generations` had its lock taken by a binary below the floor, or edited by hand. Point does not fix it. The host's next wake on a group member with the switch on takes it in generations mode and copies from the folder `head.json` names. Changes the binary below the floor wrote are then not served, and the box later deletes them with the root folder. To find them, list the host's root layout, the files under `instances/<host>/` outside its `g-<number>/` folders, and look for LTX files written after `created_by.at` in `head.json`. If you find any, copy them somewhere safe and ask what to do with them. Then find the box below the floor and roll it forward.

### Recover writes after a crash

When the agent or the box crashes, the next start takes the host's data from the store. Writes the app accepted in about the last second before the crash may not have been uploaded, and the start doesn't use them. The box keeps the old database and files, and raises the `ha_crash_copy` alert. A clean stop, a restart or a release never raises it. Neither does a crash whose host started next on another box.

A copy may hold nothing extra: the box can't tell. To find out, and to recover what it holds, work on the box as the carlos user:

1. Read `/data/.ha-crash/<host>.json` (or `.ha-crash` under `CARLOS_DATA_DIR`). Each entry in `copies` is one crash: `copy` is the old database, `files` is the old files folder and `at` is when the new start found them. The box keeps up to three. If there are three already, it doesn't keep the copy of the next crash. Take the steps below for each entry whose copy is still there.
2. Copy the database somewhere safe before you open it, with its `-wal` file if there is one. The two names must match: `crash.db` and `crash.db-wal`.
3. Check the copy with `sqlite3 crash.db 'PRAGMA integrity_check'`.
4. Get the database the new start began from: `carlos db pull --app <app> --instance <host> --at <time> --out start.db`, with the time from `at`. It can be missing the last few writes that the store had.
5. Compare the two with `sqldiff start.db crash.db`. Leave out tables whose names start with `_litestream`. Any other difference may be a write that only the copy has: look for it in the live database too, and leave out what is there already. Compare the files folder with the host's current one in the same way.
6. Give the rows and files to the app's owner, who decides what to do with them. The app has been running since, so never put the copy in place of the live database.
7. Delete the database copy, its `-wal` file and the files folder, and your own copies. Leave the record file as it is. The alert clears within a few minutes of deleting the last copy.

If the record file can't be read, the alert still fires, but its count may be wrong. The copies are beside the host's database, with `.crash-` in their names. When you have dealt with them, delete the record file. Until then, the box keeps no new copies for that host.

### Changes a start left out

An HA host starts from its last upload, or from a newer snapshot in the same folder if it can trust it. It can't trust a snapshot made by a release from before this check, or by any release before the host had folders. If such a snapshot, or a merged file, holds newer changes, the start leaves them out and the box sends one alert: `ha_generation_left_out`.

`carlos ops ha-generations list <host>` also shows it, on the old folder's `history:` line, until a box on an older release starts the host.

No command can reliably get back just these changes, so they have to be recovered by hand. The store keeps the old folder for 7 days.

1. Report it on discussion #2176 the same day, with the old folder's name and both transaction numbers from the alert. The discussion is public, so leave out the host's name.
2. Copy the old folder out of the store before the 7 days are up. The first line of `list` shows where the host's folders are.
3. Don't point the host at the old folder to get the changes back. It would start without them again and lose everything written since.

### Old folders and the clock

After each successful wake, the box deletes folders older than the 7-day restore window plus an hour. It also deletes folders that no `head.json` ever named once they are a day old. Age comes from the storage service's own clock, never the box's. A box with a wrong clock therefore cannot delete data still inside the window. If the storage service returns no time on the lock writes, the wake fails its switch: nothing is deleted, and the host is not served by that wake. If only the switch write returns no time, the box skips deleting and logs `ha_generation_retire_failed`.

### Moves

Moves of a host with `head.json` are refused for now, before anything is copied. The follow-up is discussion #1253.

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

## PROXY protocol v2 on the region NLBs

A region NLB can pass the client address to its targets in a PROXY protocol v2 header instead of by client IP preservation. The design is in `docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md`. This section is for the operator who runs the cutover and for anyone who rolls a release onto NLB targets afterwards.

A target group is in one of four states: S0 (preservation on, PPv2 off, today), S1 (preservation on, PPv2 on; targets ignore the header), S2 (preservation off, PPv2 on; the goal), and S3 (preservation off, PPv2 off; forbidden, because a client's own header would be believed). The step tool moves S0 to S1, S1 to S2 and S2 to S1. Nothing turns PPv2 off.

### Order and gates

- Dev IE first, in a dev #421 window, after vN is on dev.
- Flagship US only after every dev witness row passes, in a flagship window with the lock posted on #421, and before G6 opens the US NLB to customers.
- Never in the same window as a release roll or a group roll. The one exception is the group roll the prerequisites ask for.
- The first apply of each kind needs the agent manager's GO.

### Prerequisites, per NLB

In this order:

1. Every target in both target groups runs vN or later. Roll fixed boxes. Replace members through the group roll onto a launch template naming vN.
2. The region's `boot/bootstrap-object` and `boot/bootstrap-sha256` name a vN build (check SSM and the object's hash) before you publish the key. A bootstrap below vN refuses the key and stops every new member at boot.
3. `CARLOS_INGRESS_PROXY_SOURCES` equals the module's output, in the region's host-env parameters (then a group roll, because members write host.env only at launch) and in each fixed box's host.env (drained restart). Every target's journal shows `edge: proxy protocol: armed on :80 and :443, trusting ...` with exactly the module's addresses.
4. The group module is at vN.
5. `CARLOS_HOST_METRICS=cloudwatch` on every target, the module's `proxy_trust_alarm` set, both alarms applied and in OK, and a notification seen arriving.
6. On a box with the guard armed, both `/opt/carlos/carlos` and `/opt/carlos/carlos.prev` report `ingress-proxy-v2` (`<binary> version --json`) before you publish the key. The guard binary `/opt/carlos/system/guard/carlos` is copied once by guard-arm and never refreshed by application updates, and an old one's recovery can fall back to `carlos.prev` without a PROXY protocol check. Once both slots are vN or later, anything it can fall back to carries the check. A box whose `carlos.prev` is older gets one more apply of a release at vN or later, which makes the outgoing vN binary its `carlos.prev`; then check again. A box without the guard has no guard binary and passes.

`prereq` checks only the automated part: both target groups in S0, every target armed with the NLB's node addresses, the barrier down, the trust alarm OK, and item 6 on every target. For item 6 it checks over SSM whether the guard binary exists and, where it does, runs `version --json` on both slots, refusing and naming the box and the slot for each one that does not report `ingress-proxy-v2`. It writes `prereq.json`, including the NLB's public addresses, which the probes must target. Items 1, 2 and 4 and a delivered notification stay manual.

```
python3 scripts/ppv2-step.py prereq --nlb-arn <nlb> --tg-arn-80 <tg80> --tg-arn-443 <tg443> \
  --sources <module proxy_protocol_sources> --alarm <trust alarm name> \
  --record-dir <dir> --profile <profile> --region <region> --targets <i-...,i-...>
```

Before A80 you can unwind in reverse: remove the key from the parameters and fixed boxes, then a target or the bootstrap object may go below vN.

Needs: the AWS profile must allow `ec2:DescribeNetworkInterfaces`, `ssm:SendCommand` and `ssm:ListCommandInvocations`, plus the target group and alarm reads and the tofu apply. The operator host and the probe host must both be NTP-synced. The tool tolerates 5 s of difference between them.

Every root's plan role needs `ec2:DescribeNetworkInterfaces` from this release on, even with PPv2 off: the ingress module reads the NLB's node interfaces at plan time. Without it the root's re-pin plan fails, though it would change no target group. Put the permission on each root's re-pin card before its first plan at vN.

### The steps

Four steps per NLB, in this order: A80, A443 (PPv2 on), B80, B443 (preservation off). `:80` goes first in each pair. Each step starts only when the previous step's record exists and passed.

`apply` changes one attribute on one target group, then goes straight into convergence. It watches the health of both target groups, `:80` and `:443`, every 10 s: from just after it writes `<step>-intent.json`, before `tofu apply` starts, through the apply and the convergence, until the record is written. Any unhealthy or unregistered target in either group, at any poll, fails the step, and so does more than 15 s without an answer from either group. It polls trust counters every 30 s. You need no watch of your own. Run the step like this:

1. Start `apply`. It names both target groups, and `--port` and `--tg-address` say which one the step changes. It also needs `--probe-records`, two paths, one per NLB public address, that do not exist yet:

   ```
   python3 scripts/ppv2-step.py apply --root <tofu root> --nlb-arn <nlb> \
     --tg-arn-80 <tg80> --tg-arn-443 <tg443> \
     --tg-address <tofu address of the stepped tg> --port <80|443> --step <A80|A443|B80|B443> \
     --record-dir <dir> --probe-records <new-a.json>,<new-b.json> \
     --profile <profile> --region <region> --targets <i-...,i-...>
   ```
2. When it prints "Converging: start the probes", and not before, start both probes on the probe host, one per public address, each with its own source port range and a fresh record path:

   ```
   python3 scripts/ppv2-probe.py --nlb-ip <public address> --port <80|443> --host <echo host> \
     --path <echo path> --expect-client <probe host public address> \
     --source-ports <lo>-<hi> --expect <s0|s1|s2> --out <new-a.json>
   ```

   Use `--expect s1` for A steps and `--expect s2` for B steps. The tool rejects a record with any other expectation. A probe that started before the apply is refused, and so is a stale record file.
3. Leave the probes and `apply` running until `apply` exits. Exit 0 means the step passed and wrote `<step>.json`. Run no restart, drain or group roll until then. Do maintenance between steps.

Exit codes: 0 done or passed, 1 refused or failed, 2 invalid arguments, 130 interrupted. Records are in the record directory. `<step>-polls.jsonl` has every poll, including the health polls made during `tofu apply`.

A B step converges only on its own port's traffic: every node's `proxied` count must rise on that listener (`by_listener` in trust-status). After B80, `:80` traffic does not count for B443.

A B step takes about 70 s to reach every node, and the probe cannot tell S1 from S2, so probes started at once can pass while most of their connections still arrive in S1. Then a target may show no `proxied` rise from one node, and the step fails with "proxied on :<port> from node <address> did not rise". That is not a fault: run `reverify` for the step with fresh probes. On dev IE on 2026-11-17 both B80 and B443 passed this way on their first reverify.

A restart of any target's edge during the window fails the step. The tool sees it as a new `edge_instance` in trust-status, or as any counter lower than at the poll before. Counters start from zero after a restart, so the window cannot prove what happened in between. Run `reverify` once the box is back.

If the run is interrupted, or a convergence fails, or one `aws` call is slow enough to leave more than 15 s between health observations, the window fails. Use `reverify`, not `converge`. It opens a fresh window for a step already made (A steps cannot be undone) with new probes and new record paths:

```
python3 scripts/ppv2-step.py reverify --root <tofu root> --nlb-arn <nlb> \
  --tg-arn-80 <tg80> --tg-arn-443 <tg443> \
  --tg-address <tofu address of the stepped tg> --port <80|443> --step <step> \
  --record-dir <dir> --probe-records <new-a.json>,<new-b.json> \
  --profile <profile> --region <region> --targets <i-...,i-...> [--incident-cleared]
```

`reverify` also adopts the change if a `tofu apply` failed after it began and the target group is now in the step's target state. A reverify's result replaces the step's evidence, pass or fail. `converge` (flags `--step --record-dir --probe-records --tg-arn-80 --tg-arn-443 --profile --region --targets`) exists only to resume a window that was not broken.

B steps refuse while any barrier is up. A steps, R steps and `reverify` of an A step do not.

The NLB sends its PROXY header with the client's first bytes, not when the connection opens (seen on dev IE on 2026-11-17). So in S2 a connection whose client never sends anything, such as a browser preconnect, is closed at the 10 s header deadline, just as an idle direct connection is closed by the server's own 10 s header timeout. The edge counts these as `idle`, not `timeout`. `idle` is ordinary traffic and may rise during any step; `timeout` counts only a header that started and did not finish, and must not move. An edge from before the `idle` counter counts these as `timeout` instead, so run B steps only once every target reports `idle`.

### Rollback

Rollback ends at S1. Run `R443` then `R80` with `apply` (preservation on). `--probe-records` is optional for them. A80 and A443 are never reversed. The edge stays armed and ignores the NLB's header, as in S1.

### The S3 incident procedure

Run this if the trust-violation alarm fires, or the probe or a target's counters show `marker_trusted` or `no_client_refused` above zero. Some target group has PPv2 off with preservation off.

1. On every target in that target group, over SSM, all at once: `carlos system edge trust-barrier`. No connection from an NLB node carries a client address after this, and forged ones are closed. Health checks still pass. It prints one JSON line with `barrier` and `closed`.
2. Turn preservation on for the affected target group with `aws elbv2 modify-target-group-attributes`. This is the only direct command allowed, and only in an incident. The group is now in S0 (or S1 if PPv2 was still on).
3. Bring `ppv2.auto.tfvars.json` back in line with live. Until you do, every step refuses with "disagrees with the live target group". `sync-tfvars` rewrites the file to both groups' live attributes under the step lock, keeps the old bytes in a `sync-tfvars-<time>.json` record, and refuses while either group is in S3. Then reconcile tofu with a plan that shows no change.

   ```
   python3 scripts/ppv2-step.py sync-tfvars --root <tofu root> --nlb-arn <nlb> \
     --tg-arn-80 <tg80> --tg-arn-443 <tg443> --record-dir <dir> --profile <profile> --region <region>
   ```
4. Find who turned PPv2 off. If the attribute is off, run the A step again with `apply`, while the barrier stays up (A steps allow it). If it is already on, run `reverify` for the A step with `--incident-cleared`. `reverify` refuses after any S3 signal recorded for the step unless you pass the flag, so pass it only once you understand the incident.
5. Check S1 with the probe, `--expect s1`, on both public addresses.
6. On every target: `carlos system edge trust-resume`.
7. Continue with the B steps, in a window.
8. Report to 8a3d302 with the alarm, the counters and the barrier's close counts.

To read a target at any time, `carlos system edge trust-status` prints one JSON line with `armed`, `barrier`, `edge_instance` (a random id the edge sets when it starts), the counters (`proxied`, `no_client`, `no_client_refused`, `ignored`, `ignored_private`, `marker_trusted`, `malformed`, `timeout` and `idle`) and `proxied_by_node` for both listeners together, and `by_listener` with each listener's own, under `"80"` and `"443"`. The three verbs exit 0 on success, 1 when refused or failed, 2 for bad arguments or a box not armed.

Notes from the reviews:

- `trust-barrier` raises the barrier and closes the connections first, then writes it to disk, so a slow or stalled disk delays only the file. It exits non-zero with `"persisted":false` when it could not write the barrier to disk. The barrier is up in memory but will not survive a restart. Fix the disk and raise it again.
- Trust violations in the last partial minute before an agent stop are never published as a metric. After an unexpected stop, read the journal: `journalctl -u carlos-edge -g "proxy protocol:"`.
- A refused boot recovery on a box with the guard armed keeps the edge down until an operator acts, because its edge unit has `Requires=carlos-system-recover.service`. On a fixed box that includes its EIP traffic.

### The floor: nothing below vN on an NLB target

Once A80 is done on a region's NLB, no build older than vN can run on any target of that NLB again. An older edge answers the NLB's header with a 400 or a TLS error and fails its health checks. If all targets do this at once, it is an outage. Rollback to any build at or above vN is fine, and so is a fix forward. Boxes that are not NLB targets are not affected. Today that means dev leo, sophie and the IE members, and flagship adi and the US members, from each region's A80.

The box enforces it. A box whose host.env has `CARLOS_INGRESS_PROXY_SOURCES` refuses to activate a binary that does not report `ingress-proxy-v2` in `carlos version --json`, and keeps the running binary. The recovery unit makes the same check with `carlos system proxy-allows-prev /opt/carlos/carlos.prev` (exit 0 allowed or not armed, 1 refused, 2 bad arguments). A member launched from a template below vN fails its boot.

The release recipe, before it promotes a build to a channel, changes a region's bootstrap object, or re-pins a launch template:

- Reads `proxy_protocol_v2.enabled` on every region NLB target group of the deployment (`aws elbv2 describe-target-group-attributes`, read-only).
- If any is `true`, refuses builds below vN. No re-promoting an old build as a quick rollback; cut forward.
- Records per deployment: "PPv2 on since <date>: floor vN".

The roll card:

- Before the roll, makes the same read per region. For each region with PPv2 on it lists the NLB targets and states: "rollback below vN is off the table on these boxes; rollback target is <build at or above vN> or forward fix". The rollback section names that build.
- After the roll, checks every NLB target shows the armed line with the module's addresses and the trust-violation alarm is OK.
