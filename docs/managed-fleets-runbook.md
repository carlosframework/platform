# Managed fleets operator runbook

Use this runbook for managed fleets. The console launches and terminates their boxes in the platform's own
cloud account. Fleets of your own boxes are covered in `docs/fleet-runbook.md`. Region HA is covered in
`docs/region-ha-runbook.md`.

Most console evidence is in its log (`journalctl -u console.service`) on the console's machine. You cannot read a
managed box's logs from outside because it has no SSH or SSM. Find each box's newest heartbeat in the deployment
bucket at `fleets/<fleet>/status/boxes/<label>.json`.

## Limit managed fleets to selected accounts

A system operator can choose which accounts may create managed fleets and add boxes.
Use the IDs from `carlos accounts list`. Replace the example IDs below. Each change replaces the entire list.

```sh
carlos system managed-fleets set --allow-accounts abc,def
carlos system managed-fleets show
```

Check the IDs in `allow_accounts` against the current names in `account_names`. If a listed account no longer
exists, its ID stays on the list without a name. Remove that ID on the next settings change.

Removing an account blocks new launches. Existing boxes keep running. A launch already sent to the provider
can still finish. The console keeps checking for a machine if the provider lost the reply.
The deployment must still be enabled for new requests. Region, size and box limits still apply.

To block every account, put `"allow_accounts": []` in the complete settings file and run
`carlos system managed-fleets set --file f.json`. Leaving the field out of that file allows every account
again. To allow every account without replacing other settings, run
`carlos system managed-fleets set --clear-allow-accounts`.

### Rolling back the console

Upgrade every console before setting the list. Older consoles reject the field in
`system/managed-fleets.json`. They cannot show the settings or accept new reservations with the field
present, but their workers can still launch boxes reserved earlier.

Before rolling back, set `enabled` to `false` in the complete settings file and keep the list in place.
Wait for open operations to finish. Then clear the list, check that `show` still reports `"enabled": false`
and roll back. Leave managed fleets disabled until the console can enforce the list again.

## A machine was terminated in the cloud account

`carlos fleets show <fleet>` first says the box is not reporting and the console is checking its machine. Once the
console has looked up the box's exact machine ID and seen it terminated, show says the machine was terminated
outside the console. The box's instances then move to the fleet's other boxes, the box is detached, and it stops
counting toward the box limit. Once the box's row is terminated, show says it was removed and its machine is
terminated.

The console notices this at one of these times:

- On a fleet with two or more boxes, about 20 minutes after the box's last heartbeat, then one lookup within a
  minute.
- On a one-box fleet, at the next orphan sweep. The sweep runs once an hour, timed from the last sweep, so this
  is within about an hour. Restarting the console does not delay it (see "Orphan sweep findings").

If show says that the machine was terminated, do nothing. The member restores capacity with
`carlos fleets boxes add --boxes 1 <fleet>`, the command show names.

If show says the machine is still running, or stopped, the box is kept and its instances move to the fleet's
other boxes. The console does not start, stop or terminate it. A box that starts reporting again clears the
suspicion at its next heartbeat. If the machine is meant to go, terminate it in the cloud account and the
console confirms the loss as above.

The console handles movable and immovable records separately.

**Records that wait for a box.** If show says "its machine is gone. its instances wait for another box", the box is
confirmed lost. Some movable instances have nowhere to go, so the console holds the box until they do.
The console log line `console: managed lost <fleet>/<label>: moved <n> of <m> records, <k> have no box to move to`
says how many. The console tries again after 1, 2, 5 and 10 minutes, then hourly. Usually the fleet has no other
ready box: the member adds one with `carlos fleets boxes add --boxes 1 <fleet>`, which works at the limit because
a confirmed box no longer counts. The box is detached at the next attempt after that.

**Records the platform cannot move.** A unit-backed record, an HA or demo record, or a record whose release cannot be
verified never holds the box. The console logs
`console: managed lost <fleet>/<label>: <n> records the platform cannot move are left on the box`, leaves those
records assigned to the lost box, and detaches the box once the other records have moved. Their instances do not run
anywhere after that. They were on the lost machine, and nothing starts them elsewhere. The log gives only a count.
To find them, look in the deployment bucket for instance records of the apps placed on the fleet
(`apps/<account>/<app>/instances/<host>.json`) whose `fleet_box` names the lost box. Tell each app's owner which
hosts are down. The fleet's relabel pass, every 5 minutes, moves a record off a detached box once it can be moved,
so a record held back only by a release that could not be verified moves after a verifiable release is promoted.
A unit-backed, HA or demo record never moves this way; recovering it is the app owner's decision, and there is no
console command for it.

## A lost box whose machine cannot be found

Show says that the box has not reported since a time, that its machine cannot be found, and that it still counts
toward the box limit until an operator confirms that it is gone. The console found nothing when it looked up the
box's exact machine ID. The cloud provider forgets terminated machines after about an hour. This is the usual state
of a box killed between checks. Without a terminate that the console sent, "not found" does not prove that the
machine is gone. The console therefore waits for an operator to check.

1. Find the machine ID in the console log:
   `console: managed lost <fleet>/<label>: machine <id> is not_found`.
2. Check the cloud account for that exact ID and for any machine carrying the box's tags:
   `aws ec2 describe-instances --filters Name=tag:carlos:fleet,Values=<fleet> Name=tag:carlos:label,Values=<label>`.
   If any machine with those tags is not terminated, stop. Never confirm a running machine.
3. Optionally, `aws cloudtrail lookup-events` for `TerminateInstances` names who terminated it and when.
4. As a system operator listed in the console's `CARLOS_SYSTEM_OPERATORS`, run:

   ```sh
   carlos system managed-fleets confirm-gone <fleet> <label>
   ```

The console makes two fresh checks before it confirms anything. It looks up the machine's exact ID and reads the
box's heartbeat.

- If the heartbeat is fresh now (within about 20 minutes), the box is reporting. The console clears the
  suspicion and refuses with "is not waiting for an operator". Nothing else changes.
- If the lookup finds the machine and it is not terminated, it refuses the same way.
- If the lookup fails and the heartbeat is not fresh, it refuses with "could not check the machine". Try again
  later.
- A heartbeat newer than the suspicion but silent now does not block. A box that recovered and then died again
  can be confirmed.

On "confirmed. <fleet>/<label> is being removed", the box's instances move and the console detaches the box. Show
then says that an operator confirmed that its machine is gone. After the row is terminated, show says that it was
removed.

The console's own check looks only at the ID it recorded, which is why step 2 searches by tags.

## A removal that stopped at 15 minutes

`carlos fleets boxes remove` moves the box's instances away, then sends the box a hold. The box's root commits
the hold so no workload can start on it again. The console terminates the machine only when a heartbeat
carries this removal's hold, with root's count of running workload units and the registry counts all at zero. If
that has not happened within 15 minutes, the removal stops and terminates nothing. Show names the reason, and the
console log has:

```text
console: managed remove <fleet>/<label>: stopped after 15 minutes: <reason> (records naming the box: <n>; last report: held_active <h>, registry <r>)
```

`records naming the box` counts the fleet's records still assigned to the box. `held_active` is root's count from
systemd of workload units still running, starting or stopping. `registry` is the box's instance count. If
no heartbeat carried the hold, the line ends with `no report carried hold <id> this run` instead.

**`instances_running`**: something still ran on the box. It can be an instance, a replica assignment that still
lists the box, or a workload unit with no route, such as a `carlos run` or a demo build. Root counts systemd's units,
not routes, so an instance can count after its route is gone. One case never clears on its own: a timer or path
unit, while it is plainly active, counts for as long as it stays active, and every re-run stops here again.

There is no supported way to stop such a unit on a managed box from outside. The box has no SSH or SSM, and
managed boxes take no per-box named-unit declaration. Re-running the removal does not help. Escalate it on #457
with the fleet, label and the O02 line. Until then the box stays held and takes no new instances, and its machine
keeps running and costing money; record that cost with the escalation.

**`hold_unconfirmed`**: the box never confirmed the hold. Check the following:

- the box runs a release that has the hold (the VERSION column of `carlos fleets show`);
- its tunnel is connected to the hub that the console's tunnel host names. Where that name reaches more than one
  hub, the hold can land on the wrong one and get a 503;
- the box refused the hold. The reason is written to the box's own instance-control log
  (`instance-control: managed hold refused: <reason>`, for example a workload drop-in missing or not yet current,
  or a failed `daemon-reload`). There is no supported way to read that log on a managed box from outside. If the
  first two checks do not explain it, escalate it on #457.

The box may already be held. That is safe because a held box takes no new instances. Re-run
`carlos fleets boxes remove <fleet> <label>` to wait another 15 minutes. A re-run reuses the same hold.

**`no_report`**: the box sent no heartbeat with the hold for 15 minutes. Check whether its machine is running; if
it is gone, see the first two sections.

**`inventory_incomplete`**: the console could not read the fleet's complete records, usually because of a store
error in the console log. Re-run once the store answers.

**`apps_placed`** (fleet removal only): an app was placed on the fleet while it was being removed. Move it with
`carlos apps place`, then run `carlos fleets remove <fleet>` again.

## A fleet removal that cannot finish

`carlos fleets remove <fleet>` sets the fleet's removal gate before it checks which apps are placed on the fleet.
While the gate is set, `carlos fleets boxes add` and `carlos apps place` onto that fleet refuse with
"fleet <fleet> is being removed. wait until carlos fleets show <fleet> lists only terminated boxes, then try
again. nothing changed". The gate is accepted just before the first box is touched. Before that, a refusal on the merits (an
app is still placed, an operation is open, a box is publishing) clears a gate that was never accepted, including
one left by a console that stopped partway through. A failed read never clears it: the gate stays, and the next
run of `carlos fleets remove` that gets further clears it or goes on. Once the gate is accepted, only the write
that terminates the fleet's last box clears it. A failed run keeps it, and running `carlos fleets remove` again
resumes.

Once boxes are being removed, the gate stays until every box is terminated. Three box states can stop that from
happening without an operator. In each, show keeps listing the box and the refusal above repeats.

**A removal that stopped.** Show lists the box as removing and names the stop reason, and the console log has the
`stopped after 15 minutes` line (see the section above). With `hold_unconfirmed` or `instances_running` on a box
that is hung, on a release without the hold, or running an active timer unit, every re-run stops the same way.
Run `carlos fleets remove <fleet>` again once to rule out a passing cause; it resumes the stopped removal and waits
another 15 minutes. If it stops again, escalate.

**A failed box the console cannot find.** Show lists the box with the line
`<label> recovery: pending managed_absence_unconfirmed`. The console found no machine with the box's tags, and it
never sent a terminate to an exact machine ID for it, so it cannot prove the machine is gone. It checks again every
hour, and the state only changes if a machine with those tags turns up. Check the cloud account by tags as in
"A lost box whose machine cannot be found", step 2. If nothing with those tags is running, escalate.

**A lost box whose machine cannot be found.** Show says the box's machine cannot be found and that it counts until
an operator confirms it is gone. Follow "A lost box whose machine cannot be found" above. Once
`carlos system managed-fleets confirm-gone` confirms it, the box is detached and terminated like any other.

For the first two states there is no supported way yet to clear the gate or to confirm the box gone: hand edits
of the console database are not a supported procedure. Escalate on #457 with the fleet, the box label, its show
lines and the console log lines for it. An operator command for both is a planned follow-up. Until then the
member cannot add boxes to the fleet or place apps on it, and a stopped box's machine keeps running and costing
money; record that cost with the escalation.

## Orphan sweep findings

Once an hour the console lists the deployment's machines in each configured region (and each region where a box
is not terminated) and compares them with its box records. It runs as the `ManagedOrphanSweep` job. The console
keeps the start time of the last sweep in its database and times the next one from it. A console that starts
within the hour after the last sweep waits until that hour is up. One that starts an hour or more after it, or
finds no sweep recorded, sweeps at once. So restarts add no sweep and never delay one. If the console cannot read or record the time of the last sweep, it lists nothing
and tries again after 1, 2 and 5 minutes, then hourly. The log says
`console: managed orphan sweep: ... nothing listed, trying again in <time>`. Look for database errors in the
console log. The sweep only reports. It never launches, terminates or looks a machine up. For a ready box whose machine
it finds terminated or missing, it starts the lost-box check above, which is the console's own work. After each
run the job's note reads `managed orphan sweep: <regions> regions, <machines> machines, <findings> findings`.
Each finding is a console log line:

- **A machine with this deployment's tags and no box record** (`... carries this deployment's tags and no box
  record`). Check its fleet, label and operation tags against `carlos fleets show <fleet>`. It may be a launch the
  console lost track of, or a machine another console made with the same deployment name. Decide by hand. If you
  terminate it, check its tags first and use its exact ID.
- **A box record whose machine ID differs** (`... records machine <a> but <b> ... carries its tags`). Two machines
  claim one box. The recorded one is the box. Find out where the other came from before you touch either.
- **A terminated box whose machine still runs** (`... is terminated here but machine <id> is <state>`). It costs
  money and the console no longer manages it. Check the tags, terminate it by exact ID, and report it as a bug.
- **A live box whose machine is terminated or missing** (`... is <state> here but machine <id> is terminated in
  <region>`, or `... is missing in <region>`). For a ready box the lost-box check takes over. Nothing to do unless
  show later says the machine cannot be found. For a box in another state (launching, or being removed), the
  console's own work for that box decides; read its show line.
- **A region the sweep could not list** (`managed orphan sweep: could not list <region>: <error>`). The job run
  fails, and that region reports no findings this time. Check the console role's describe permission and the
  region in `system/managed-fleets.json`.

The first three kinds are logged as `console: ERROR managed orphan sweep: ...`; the last two without `ERROR`. A
terminated box whose machine is listed terminated, or no longer listed, is not a finding.

## Other cases

**A box stuck publishing its ready record.** `carlos fleets boxes remove` and `carlos fleets remove` refuse with
"is publishing its ready record. try again in a minute" while a box publishes. Normally that takes a minute. If
the console cannot tell, 20 minutes after launch, whether the box's ready record is in the deployment bucket, it
checks again hourly. The box stays publishing and the refusal repeats until it can tell. The console never
replaces or deletes that record by itself, because a published box may already be serving. Look for store errors
in the console log. If the store answers and the record at `fleets/<fleet>/boxes/<label>/ready.json` exists but
does not verify against the console's release key for that box's operation, there is no supported procedure to
clear it: escalate it on #457, and do not edit or delete the record by hand. Meanwhile the box's machine keeps
running and costing money; record that cost with the escalation.

**Managed images.** Keep `fs.protected_hardlinks` at its default of 1 on any image used for managed boxes. With it
at 0, the box's service user could hard-link root's managed identity file, and root would then treat the box as
not managed. That fails safe: root maintenance asks for the operator permit again.
