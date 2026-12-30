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

## Charge for managed boxes

Once you set box prices, an account can only create the boxes it pays for. Owners buy them by the month on the
Billing page. The deployment's own account doesn't pay.

### Set the prices

1. In Stripe, make a monthly price for every size in every currency your plans are sold in. Give each price the
   metadata `price_key`, such as `boxes/small/eur`.
2. Put them in `CARLOS_BILLING_BOX_PRICES` in the console's environment file, on one line, and restart the console:

   ```
   {"sell": true, "sizes": {"small": {"usd": {"price": "price_...", "amount": 1000, "earlier": []}, "eur": {...}, "gbp": {...}}}, "about": {"small": "2 GB of memory"}}
   ```

`amount` is in cents or pence, before tax, and must match the price in Stripe. `about` is the line owners see under
the size. To change a price, put the new one in `price` and add the old ID to the list in `earlier`. Accounts that
already pay keep the old price.

If the console can't use the prices, nobody can buy or create a box until you fix them. Yearly plans carry on as
usual. The console's log says what is wrong.

To stop selling boxes, change `"sell"` to `false`. Leave the rest of the setting in place. If you remove it, the
console forgets what accounts have paid for and stops checking.

### Leave room for every account

An account can't buy more boxes than `account_limit` in the managed fleet settings. The console doesn't add up what
all accounts have bought, so keep `ceiling` high enough for every account you let in. Otherwise someone can pay for
a box and then find they can't create it. If that happens, raise `ceiling`.

### Give an account fewer boxes

1. Remove the account from `allow_accounts`. If every account is allowed, list all the others instead.
2. Run `carlos fleets show` for each of its managed fleets and wait for any open work to finish.
3. Check that it has no more boxes of that size than it will pay for. If it has, ask an owner to remove some first.
4. In Stripe, lower the quantity on its box subscription and turn off prorating, so nothing is refunded.
5. Put `allow_accounts` back as it was. The Billing page shows the new number within an hour.

### When nobody pays for an account's boxes

When an account's box subscription ends, or Stripe gives up on a payment, the console emails its owners at once and
then every day for 7 days. After that it raises the alert "Unpaid boxes still running", with the account and its boxes,
and emails the owners once a week. It never stops a box, and there is no safe way yet for you to stop one for the
owner. Don't terminate the machines in the cloud account: a database with no saved copy would be lost.

1. In Stripe, open the customer's box subscriptions (metadata `role` is `boxes`). If one is active, or a payment is on
   its way, there is nothing to do. The alert closes within the hour once the console has read it.
2. On the console's machine, check when the owners were told:

   ```sh
   sqlite3 -readonly /data/console/console.db "SELECT datetime(c.first_over, 'unixepoch'), datetime(c.notice_at, 'unixepoch') FROM plan_cap_state c JOIN accounts a ON a.id = c.account_id WHERE a.sqid = '<account>' AND c.cap = 'unpaid_boxes'"
   ```

   The first time is when the 7 days began. The second is when a notice first reached an owner. If it says 1970, none
   has.
3. Write to the owner yourself. They can pay again on the Billing page. If their plan has ended, they need one that
   includes fleets first, and boxes must be on sale. Or they can move their apps and remove the boxes with
   `carlos fleets boxes remove`, which refuses while an app has no saved copy of its database or nowhere to go. The
   alert closes when they have done either.
4. If they don't answer, leave the boxes running and take it to whoever runs the platform. We pay for the boxes until
   it's settled.

### An account has more boxes than it pays for

The alert "More boxes than paid for" names the boxes. The console stops nothing, and it refuses new boxes of that size
until enough are paid for. It has one of three causes:

- Someone lowered the quantity in Stripe before the boxes were removed. Put it back, or ask an owner to remove boxes.
- The account had boxes before you set box prices. Ask an owner to buy places for them.
- The console can't recognise the subscription. `carlos billing problems` says so. Settle that first.

### Don't roll back past paid boxes

Once an account has paid for a box, don't roll the console back to a release from before paid boxes. An older
console doesn't check what an account pays for, and it can mistake a box subscription for a yearly plan.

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
console: managed remove <fleet>/<label>: stopped after 15 minutes: <reason> (records naming the box: <n>; last report: held_active <h>, registry <r>, running <n>, open saves <n>)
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

**`saves_open`**: everything on the box has stopped, but the box may hold the only copy of some instances' last
changes. Show names the instances, and `open saves` in the log line counts them. Usually the box can't write to
the fleet's bucket: check that the bucket exists and that the fleet's key still works. An instance that crashed on
this box and then started on another one is listed too. Run the removal again to check the box again. It asks the
member to accept losing whatever still isn't saved. Don't terminate the machine by hand to get past this.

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

## An access key the console has no record of

`carlos fleets show <fleet>` reports `needs-operator` with the reason `unrecorded_fleet_access_key`. The fleet's IAM
user has a key that the console has no record of giving to a box. Boxes that are running keep running, but none can be
added.

There are two causes:

- The console asked for a key and never got the answer. No box has that key.
- The console's database was restored from a backup taken before a box was given the key. A running box may depend on
  it, and deleting the key would cut that box off from the fleet's bucket.

If the database was restored after the key was created, first work through "After restoring the console's database"
below.

Set the names as in steps 1 and 2 of "Delete a removed fleet's storage". On the console's machine, list the keys the console
knows about, then list the ones the user has:

```sh
sqlite3 -readonly "$db" "SELECT key_id FROM managed_fleet_delivered_keys WHERE fleet = '$fleet'"
aws iam list-access-keys --user-name "$user" --query 'AccessKeyMetadata[].[AccessKeyId,CreateDate,Status]' --output text
```

For a key that is only in the second list, find out when it was last used:

```sh
aws iam get-access-key-last-used --access-key-id <key ID>
```

List the fleet's machines too, as in step 3 of "Delete a removed fleet's storage".

Delete the key only if all three are true:

- It has never been used (`N/A`).
- It was created more than a day ago. IAM can take some hours to record a use.
- Every machine of the fleet is `terminated`, or it never had one.

Otherwise keep the key and escalate on #457. A box may depend on it. The boxes keep running in the meantime.

To delete it:

```sh
aws iam delete-access-key --user-name "$user" --access-key-id <key ID>
```

Then ask the member to add boxes again with `carlos fleets boxes add`. That clears `needs-operator`. The account must be
allowed to add boxes at that point.

## After restoring the console's database

A restored database has forgotten everything that happened after the backup: boxes that were launched or removed, and
keys that were given to them. The machines, the keys and the data are still in the cloud account.

**Before you start the console,** ask the restored database which boxes were still on their way:

```sh
sqlite3 -readonly <restored console.db> "SELECT fleet, label, state FROM managed_boxes WHERE state NOT IN ('ready', 'terminating', 'terminated')"
```

It must print nothing. A box it lists may have become ready after the backup and may be serving apps now. The console
would take it for a box that never came up, and terminate its machine. If it lists any, start the console without
`CARLOS_MANAGED_FLEETS_BACKEND`, so that it cannot touch a machine, and escalate on #457. Do not set it again until
that is settled.

If it prints nothing, take `CARLOS_MANAGED_FLEETS_BACKEND` out of the console's environment file, then start the
console. Without it, the console can't touch a machine, and nobody can buy or create a box.

1. Set `enabled` to `false` in the managed fleet settings. That keeps new requests stopped once the setting is back.
2. If accounts pay for boxes, work through "Check who paid for boxes" below.
3. Put `CARLOS_MANAGED_FLEETS_BACKEND` back and restart the console. Accounts still can't create boxes, because
   `enabled` is `false`.
4. Wait until any open work has finished. On the console's machine, this must print nothing. It can take an hour or
   more:

   ```sh
   sqlite3 -readonly /data/console/console.db "SELECT fleet, id FROM managed_ops WHERE state = 'open'"
   ```

5. Wait for the next orphan sweep that starts after that. Sweeps run once an hour, and an earlier one can miss a
   machine.
6. Settle each finding as described in "Orphan sweep findings" below. A machine with no box record is probably a box
   launched after the backup. Ask the member before you terminate it.
7. Run `carlos fleets show` for each managed fleet, or ask a member to. If it reports `unrecorded_fleet_access_key`,
   follow the section above.
8. Let accounts back in as you finish them. Put the ones you have checked in `allow_accounts` and set `enabled` to
   `true`. An account whose only finding is a missing machine can go in too, because its member may have to add a box
   to settle it. When every account is done, set both back to what they were.

Until you finish, an account can look empty while one of its machines is still running. Do not delete an account that
has had managed fleets. If a member deletes theirs, the sweep still reports the machine.

### Check who paid for boxes

The restored database has forgotten any purchase made after the backup. Stripe still has them.

1. Wait until an hour after the old console stopped. By then every payment page it opened has expired.
2. Run `carlos billing problems` and settle each one that is about a box subscription or an unfinished change.
3. In Stripe, list the subscriptions with the metadata `role` set to `boxes`. Check that the console has the same
   Stripe customer for each account:

   ```sh
   sqlite3 -readonly /data/console/console.db "SELECT a.sqid, b.customer FROM billing_accounts b JOIN accounts a ON a.id = b.account_id WHERE b.customer != ''"
   ```

4. If a customer is missing or different, keep that account out of `allow_accounts` and escalate on #457. Otherwise
   there is nothing to correct: the console asks Stripe what an account pays for each time it sells or creates a
   box.

## Delete a removed fleet's storage

`carlos fleets remove <fleet>` terminates a fleet's boxes and keeps its data. The bucket, the fleet's IAM user and
that user's access keys stay in the cloud account. Only an operator deletes a fleet's storage, by hand. The console
does not, because a console database restored from a backup cannot show whether the member still wants the data.

Deleting is final. There is no copy to restore from, and the fleet's name must never be used again.

You need AWS access to the account that managed fleets run in, a shell on the console's machine, and Bash with the
AWS CLI, `jq`, `sqlite3`, `sha256sum` and `cut`. A member of the fleet's account runs `carlos fleets show`, and you
check the output. A system operator changes the managed fleet settings.

Three rules for the whole procedure:

- **An error means stop.** A command that fails can look like one that found nothing. Run `set -o pipefail` first,
  and only trust an empty answer from a command that succeeded. The few errors you should expect are named below.
- **Keep private notes.** Write down the names you checked, the member's answer, and each deletion as you finish it.
- **Do not restore the console's database or roll the console back** until you have finished.

### 1. Stop changes to the fleet

Write down the console's address, the account's ID and the fleet's name. Two consoles can each have a fleet with the
same name, so use all three every time.

- Take the account off the allow list (see "Limit managed fleets to selected accounts" above). If there is no list,
  set `enabled` to `false` in the settings instead. That stops new requests from every account.
- Ask the member to make sure that nobody creates an app on this fleet or places one there, including scripts and CI.
  The console does not block this once the fleet is empty. If they cannot promise it, stop.

Keep both in place until the bucket is gone. Then ask the member to run:

```sh
carlos fleets show --console <console> --account-id <account ID> -- <fleet>
```

Go on only when no operation is in progress and every box is terminated. Work that was accepted before you started can
still finish, so wait for it. If the command prints the whole fleet and then says that an operation finished with
failures, that is an old failure. Check the boxes as usual. Any other error means stop.

If the account has been deleted, nobody can run that. Use the console's database instead, on the console's machine, with
`fleet` and `db` set as in the next commands. The first command must list only terminated boxes, and the second must print nothing:

```sh
sqlite3 -readonly "$db" "SELECT label, state FROM managed_boxes WHERE fleet = '$fleet'"
sqlite3 -readonly "$db" "SELECT id, state FROM managed_ops WHERE fleet = '$fleet' AND state = 'open'"
```

Now ask the console's own databases. Run this on the console's machine. If the console service sets `CONSOLE_DB` or
`CARLOS_REGISTRY`, use those paths instead of these. The commands only read:

```sh
fleet=<fleet>
db=/data/console/console.db
registry=/data/registry.db

# A: who owns the fleet and where its data is
sqlite3 -readonly "$db" "SELECT account, bucket, region FROM managed_fleet_storage WHERE fleet = '$fleet'"
sqlite3 -readonly "$registry" "SELECT account, bucket, managed FROM fleets WHERE name = '$fleet'"

# B: anything that still depends on it
sqlite3 -readonly "$db" "SELECT accounts.sqid, apps.app FROM apps JOIN accounts ON accounts.id = apps.account_id WHERE apps.placement = 'fleet/$fleet'"
sqlite3 -readonly "$registry" "SELECT host, app FROM routes WHERE region = 'fleet/$fleet' AND kind != 'forward' AND app != ''"
sqlite3 -readonly "$registry" "SELECT label, status FROM fleet_boxes WHERE fleet = '$fleet' AND status != 'detached'"
```

- **A** must print one row each. Both must show the account you wrote down and the same bucket, and `managed` must be
  `1`. Write down the bucket and the region.
- **B** must print nothing. The first one includes apps in the Trash. If any of them prints a row, something still
  belongs to the fleet, so stop.

### 2. Check that you have the right storage

Take the values in angle brackets from your notes and from the console's `CARLOS_MANAGED_FLEET_*` settings.

```sh
set -o pipefail
fleet=<fleet>
region=<region from step 1>
bucket=<bucket from step 1>
deployment=<CARLOS_MANAGED_FLEET_DEPLOYMENT>
aws_account=<CARLOS_MANAGED_FLEET_ACCOUNT_ID>
suffix=$(printf %s "$deployment/$fleet" | sha256sum | cut -c1-24)

echo "<CARLOS_MANAGED_FLEET_BUCKET_PREFIX>$suffix"
aws sts get-caller-identity --query Account --output text
aws s3api get-bucket-location --bucket "$bucket" --expected-bucket-owner "$aws_account"
aws s3api get-bucket-tagging --bucket "$bucket" --expected-bucket-owner "$aws_account"
aws iam get-user --user-name "$suffix"
aws iam get-user --user-name "managed-fleet-$suffix"
```

- The `echo` line must print exactly the bucket from step 1.
- The next line must print the account ID in `$aws_account`.
- The location must be the region from step 1. S3 shows `us-east-1` as `null`, and can show `eu-west-1` as `EU`.
- The bucket must have exactly two tags: `carlos:deployment` with the deployment, and `carlos:fleet` with the fleet.
- One of the two users must exist, and the other must answer `NoSuchEntity`. Older consoles used the second name. If
  both exist, or neither does, stop.

Set `user` to the name that exists, then look at what it can do:

```sh
user=<the name that exists>
aws iam list-user-policies --user-name "$user"
aws iam get-user-policy --user-name "$user" --policy-name carlos-fleet-data
aws iam list-attached-user-policies --user-name "$user"
aws iam list-groups-for-user --user-name "$user"
```

The user's path must be `CARLOS_MANAGED_FLEET_USER_PATH`. It must have one inline policy, `carlos-fleet-data`, whose
`Allow` statements name this bucket and no other. It must have no attached policies and no groups.

If anything differs, stop and find out why. Do not delete it.

### 3. Check that nothing is using it

Run this for every region in `CARLOS_MANAGED_FLEET_REGIONS`, and any other region the fleet has run in:

```sh
aws ec2 describe-instances --region <region> \
  --filters "Name=tag:carlos:deployment,Values=$deployment" "Name=tag:carlos:fleet,Values=$fleet" \
  --query 'Reservations[].Instances[].[InstanceId,State.Name]' --output text
```

If any machine is not `terminated`, stop.

Then find out how much is stored and when it last changed. This can take a while on a large bucket. We call it the
stock check below:

```sh
aws s3api list-object-versions --region "$region" --bucket "$bucket" --expected-bucket-owner "$aws_account" --output json |
  jq '{newest: ([.Versions[]?, .DeleteMarkers[]?] | map(.LastModified) | max), versions: ([.Versions[]?] | length), bytes: ([.Versions[]?.Size] | add // 0)}'
```

It must print all three figures. Old versions count too, so they can be higher than the member expects.

Uploads that have not finished are not in those figures. This must list none. If it lists any, stop and find out why:

```sh
aws s3api list-multipart-uploads --region "$region" --bucket "$bucket" --expected-bucket-owner "$aws_account"
```

### 4. Ask the member

Ask for a new answer in writing, now. The removal itself, or something they said earlier, is not enough. Tell them:

- the console, the account and the fleet
- how much is stored and when it last changed
- that all of it will be deleted for good
- that the fleet's name can never be used again

If the account has been deleted, ask the person who owned it.

Go on only with a clear yes for that fleet. Keep their answer.

### 5. Delete it

First repeat every check in steps 1, 2 and 3. Compare the stock check with what you told the member. If `newest` has
changed, or `versions` or `bytes` has gone up, stop and go back to step 4. Those two can fall by themselves, because
old versions are deleted after seven days.

**Delete the access keys,** so that the fleet can no longer write to the bucket. Run `delete-access-key` once for each
key in the list, active or not, then list them again. The list must be empty:

```sh
aws iam list-access-keys --user-name "$user"
aws iam delete-access-key --user-name "$user" --access-key-id <key ID>
```

Wait a few minutes, because IAM takes time to apply this. Then run the stock check and the upload list again. If
`newest` has changed, `versions` or `bytes` has gone up, or an upload is listed, something was still writing. Stop and
find out what.

**Delete the user:**

```sh
aws iam delete-user-policy --user-name "$user" --policy-name carlos-fleet-data
aws iam delete-user --user-name "$user"
```

`DeleteConflict` means that something else is attached to the user. Stop and find out what.

**Tell S3 to empty the bucket.** This replaces the console's own lifecycle rule. From here on, the data cannot be
saved. The second command reads the rule back, and it must show only `delete-fleet`:

```sh
aws s3api put-bucket-lifecycle-configuration --region "$region" --bucket "$bucket" --expected-bucket-owner "$aws_account" \
  --lifecycle-configuration '{"Rules":[{"ID":"delete-fleet","Status":"Enabled","Filter":{"Prefix":""},"Expiration":{"Days":1},"NoncurrentVersionExpiration":{"NoncurrentDays":1},"AbortIncompleteMultipartUpload":{"DaysAfterInitiation":1}}]}'
aws s3api get-bucket-lifecycle-configuration --region "$region" --bucket "$bucket" --expected-bucket-owner "$aws_account"
```

**Delete the bucket.** S3 empties it in its own time, which can take several days. Storage costs can continue while you
wait. Agree who tries this once a day until it succeeds:

```sh
aws s3api delete-bucket --region "$region" --bucket "$bucket" --expected-bucket-owner "$aws_account"
```

`BucketNotEmpty` means that something is still in it. Run the stock check each day too. If `versions` stops falling for
three days, find out what is holding it.

**If you are interrupted,** keep step 1 in place and repeat the checks that still apply. Then go on from where the
fleet's storage is now:

| What you find | What to do |
|---|---|
| The bucket's only lifecycle rule is `delete-fleet` | S3 is already emptying it. Check that the user is gone, then go on with deleting the bucket. |
| No such user, and your notes say that you deleted it | Go on with telling S3 to empty the bucket. |
| The user has no policies and no keys, and your notes say that you deleted them | Go on with `delete-user`. |
| The user still has its policy | Start again from step 1. |
| Anything your notes do not explain | Stop and find out why. |

### 6. Afterwards

Write down that the fleet's name is retired. Tell the member never to add boxes to it again, and to create any new
fleet under another name. The console still lists the old fleet and does not stop anyone from adding a box. That box
would cost money and would probably never become ready. Then undo step 1.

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
- **A deleted account that still has boxes** (`fleet <fleet> has boxes not terminated and its account <account ID> is
  deleted`). The console does not delete an account that has boxes, so the account was deleted some other way, or the
  database was restored. The boxes cost money and no member can remove them. Make sure that the account is meant to be
  deleted. Then terminate each machine by its exact ID, and go on with "A machine was terminated in the cloud account"
  above. If show would say that a box waits for another box, escalate on #457.
- **A live box whose machine is terminated or missing** (`... is <state> here but machine <id> is terminated in
  <region>`, or `... is missing in <region>`). For a ready box the lost-box check takes over. Nothing to do unless
  show later says the machine cannot be found. For a box in another state (launching, or being removed), the
  console's own work for that box decides; read its show line.
- **A region the sweep could not list** (`managed orphan sweep: could not list <region>: <error>`). The job run
  fails, and that region reports no findings this time. Check the console role's describe permission and the
  region in `system/managed-fleets.json`.

The first four kinds are logged as `console: ERROR managed orphan sweep: ...`; the last two without `ERROR`. A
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
