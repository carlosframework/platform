# Stopping an account's unpaid boxes

Status: APPROVED by Paul, 2026-12-29 (the design and choice A below).
Part of managed fleets, discussion #457. It is the operator command that rule
12 of `2026-12-27-managed-fleet-billing-design.md` asks for before managed
fleets open to everyone.

This file is public. It names no account and no price.

## Why

When nobody pays for an account's boxes, the owners get 7 days and their
notices, and then an alert tells the operators. Today an operator can only
write to the owner, and we carry the cost. Ending the machines by hand could
lose a database that has no saved copy.

## Goals

- An operator can stop an account's unpaid boxes with one command.
- Nothing that could be saved is lost.
- An owner who pays again and adds a box gets their apps back.

Not goals: the console stopping boxes by itself; deleting a fleet's storage;
refunds; boxes a member runs on their own machines.

It fails if it ever stops a box somebody pays for, or ends a machine that
still holds unsaved changes the operator wasn't told about.

## What main does today (166c54516)

- `removeManagedBoxHeld` drains a ready box, then the removal waits up to 15
  minutes for the box to report its hold with nothing running, and only then
  ends the machine. It refuses while an instance has nowhere to go.
- A box gives up an instance when the instance's record names another box. It
  stops it, uploads its last changes, and keeps the instance's lease until
  that upload is proven (`closeFleetCheckpoint`).
- **Gap:** by then the instance's route is gone from the box, so the report
  counts nothing while that upload is still failing. A removal could end the
  machine too early.
- When a fleet's last box is gone and a new one joins, the relabel pass moves
  records that name a gone box onto it (`goneLabelledBox`, `boxGone`). It
  starts them from the saved copy, never empty.

## Approaches

| | Trade-off |
|---|---|
| **A. Set the apps aside, then use the normal removal (picked)** | Reuses the final save, the hold and the removal. Apps come back by themselves. Needs the gap closed on the box first, so a full release. |
| B. Suspend the account, then end the machines | Boxes already obey a suspension. It also stops the account's apps outside the fleet, and somebody has to lift it after payment. |
| C. Pause the machines and keep their disks | Loses nothing. We keep paying for the disks, and the console can't pause or start a machine today. |

## The command

```
carlos system managed-fleets stop-unpaid <account>
carlos system managed-fleets stop-unpaid <account> --reason <text> --confirm
```

Without `--confirm` it changes nothing and shows the boxes, the apps on them,
when the 7 days ended, when an owner was first told, and what would be lost.

**Who:** a configured system operator, as for the other
`carlos system managed-fleets` commands. No service credential reaches it.

**It refuses, with nothing changed, when:**

1. Stripe, asked at that moment, shows that someone pays for the boxes, a
   payment is still being retried, or a purchase is open or unsettled. The
   account's billing hold is kept until the stop has begun, so a purchase
   can't land in between. If Stripe can't answer, it refuses.
2. The 7 days aren't over, or no notice has reached an owner.
3. A fleet of the account has an open operation, a box is publishing, or a
   fleet or its apps can't be read whole.
4. A box is too old to report unfinished saves.
5. An app would lose data and the operator hasn't named it (next section).

**Data with no saved copy (Paul, choice A).** The command lists every instance
whose database has no known saved copy, and every one the platform can't start
on another box. It goes ahead only when each is named, through the question and
the `--accept-no-saved-copy` flag that `carlos fleets boxes remove` already has.
The request carries exactly the instances that were listed, by host and creation
time. A new one that appears in between is refused.

## What it does

1. Records the stop, with who and why, and closes the account's managed fleets
   to new placements.
2. Drains every box, then sets the instances aside: their records name no box
   of the fleet. Each box stops them and uploads their last changes.
3. Runs the existing removal on each box: hold, a report of nothing running
   **and no unfinished save**, then the machine is ended and its token revoked.
4. A box that hasn't got there in 15 minutes is kept, and `stop-unpaid`,
   `fleets show` and the log say why. Running the command again resumes.
   If a box still has unfinished saves by then, running the command again
   names those instances, and it goes on without them only when each is named
   back. A box keeps this on its disk, so a crash or a restart of its agent
   changes nothing.
5. Keeps the fleet, its storage and its cloud user.
6. Emails the owners once when every box is gone, and writes an audit row the
   account can see. The reason is for operators only.

A stop that has begun runs to the end even if somebody pays meanwhile. They
then have paid places and add boxes again.

**Coming back.** Once every box is gone, the fleet accepts placements again.
When the owner pays and adds a box, the existing pass moves the apps onto it.

## Order

1. The box reports which instances still have an unfinished last save. Every
   removal waits until there are none, a member's own included. A member whose
   removal stopped over some can run it again and accept losing them by name. A box that doesn't
   report it is treated as today for a member, and refused by this command.
2. The command.
3. The runbook section on unpaid boxes is rewritten.
4. Proof on dev with a throwaway account: a stop with a saved app, a refusal
   with an unsaved one, a failing last save that keeps the box, then paying
   again and seeing the app return with its data.

All new wording goes through copy review. Merging, releasing and each roll wait
for Paul.

## Left to the builder

- How a record is marked as set aside, so that no box runs it and the existing
  pass picks it up later.
- What happens to instances that run as several copies.
- Where the stop is recorded, so a console restart resumes it.
