# Managed fleets 2c-lite: second dev drill approval card (#457)

Status: DRAFT rev 3 (2026-11-30). Rev 2 answered Astra's read of rev 1 (P1-1, P1-2, P2-1 to P2-7) and re-read
Tasks 7 and 8 at branch `managed-fleets-2c` c683eb9e. Rev 3 re-cuts S4, V6 and O5 to the orphan sweep's schedule
after the branch review: the console keeps the last sweep's start and schedules from it. Nothing on this card has run. Paul approves the card as a whole, defaults
included; no step that creates, changes or deletes anything runs before that approval. Values marked
`[preflight]` come from the read-only preflight below, which runs before the card goes to Paul; the filled card
replaces each mark with the value and the date it was read.

The drill takes the standing `drill-2b` fleet from one box to three, removes one box through the console, kills
another from the cloud account, and checks that the console notices, moves the instances and terminates nothing
it should not. It also moves the fleet's IAM user onto its own permissions boundary (plan Task 10).

Names on this card: the fleets `drill-2b` and `drill-2b-e`, the drill apps `drill-echo`, `drill-witness` and
`drill-pg` from the 2b-2 drill, and one new static app `drill-static`. Account IDs, instance IDs, the ops
account's name and hostnames are not written in the repo: they are in the 2b-2 drill log and in this drill's
log, and the card refers to them as `<ops account>`, `<account domain>` (that account's platform domain on dev)
and `<box-N ID>`.

Code read at branch `managed-fleets-2c` c683eb9e (Task 7 final at f0473009, Task 8 at c683eb9e). Every cited
behaviour is re-read at the release tag before the window.

## Commands this card authorises (after Paul's approval, in this order)

Every AWS call names `--profile kass` and the dev region. carlos commands run against the dev console with
`--account <ops account>`. `carlos system managed-fleets` needs a person listed in the dev console's
`CARLOS_SYSTEM_OPERATORS`. One attended window of at most 4 hours.

1. B0: the read-only baseline at window start (see "Baseline and closing reconciliation").
2. I1-I6: the IAM step: two `tofu apply` runs of saved plans, each targeted at the dev root's host module; one
   `aws iam put-user-permissions-boundary` per fleet user; one edit of the console's drop-in; one console restart.
   Also the IAM abort steps IA1-IA3: putting each moved user's recorded original boundary back, and the console's
   drop-in and a restart to match.
3. S1: `carlos instances label --box box-1` for each untied instance on `drill-2b` (account owner).
4. S2: `carlos system managed-fleets set --file` with `enabled: true`, `ceiling: 3`, `account_limit: 3`.
5. S3: `carlos apps create`, `carlos instances enable` and `carlos deploy --kind static` for `drill-static`, placed
   on `drill-2b`.
6. S4: if `drill-2b-e`'s box waits for an operator, `carlos system managed-fleets confirm-gone drill-2b-e <label>`.
7. V1-V8 below, including two new `drill-echo` instances (V3), one restart of console.service on the dev console
   box by SSM (V4) and one `aws ec2 terminate-instances` of box-2 by exact ID after an identity-tag check (V5).
8. The close steps and R1 (the closing reconciliation), and A1-A3 (abort) at any stop, also after the TTL.

Read-only calls are allowed throughout: `aws ec2 describe-*`, `aws iam get-user`, `list-users`, `list-*`,
`aws cloudtrail lookup-events`, `aws s3api list-object-versions` of the fleet key object (never `get-object` of it),
`aws s3api get-object` of box-3's heartbeat object in V3 and of `drill-static`'s instance record in S3 only, SSM `journalctl -u console.service` on the dev
console box, and `carlos ... show/ls/list/status`, `carlos instances label` without `--box`, `curl` of the drill
apps.

## Not authorised by this card

- Any flagship or first-target touch. Any fleet, box, app, bucket, role, user or security group not named here.
- A tofu apply that is not targeted at the dev root's host module, or that applies anything but the saved plan
  inspected for it. IAM changes beyond I1-I6 and IA1-IA3.
- SSH or SSM to any managed box (rule 1). SSM to anything but the dev console box.
- Reading the fleet key object `system/fleet-secrets-key.json`. `carlos fleets secrets-key` (rule 10).
- `carlos fleets remove drill-2b`, or deleting the fleet bucket, the fleet user or the drill security groups: that
  is the later cleanup card (rule 15).
- Hand edits of the console database, or deleting console-owned objects in the deployment bucket.
- A release, tag, merge or stable pointer move (prerequisites carry their own approvals).
- Starting an active step after the TTL, except the close steps and A1-A3.

## Prerequisites (each checked before the window opens)

| # | Prerequisite | State |
|---|---|---|
| P1 | The 2b-2 drill ran and closed: `drill-2b` stands with box-1 ready and the 2b-2 apps on it; `drill-2b-e`'s machine, bucket and fleet user are gone (its E1-E5), its console rows remain | open: the 2b-2 drill log stops at its P15 (2026-11-29) |
| P2 | Branch `managed-fleets-2c` squash-merged on Paul's go (landing checks, root-runner `--- PASS:` lines recorded) | open |
| P3 | Release vC: the first release cut from main after P2, so it carries 2b-1, 2b-2 and 2c-lite. Its tag is on the GitHub mirror (tofu sources the module from there) | open |
| P4 | Roll: dev boxes, then the dev console, onto vC; the dev stable pointer names vC; box-1 reports vC in `carlos fleets show drill-2b` | open |
| P5 | `CARLOS_HOST_CLAIM` is off on the dev console. Every managed path refuses while it is on (rule 7) | `[preflight]` |
| P6 | A listed system operator signed in on the operator's machine (`carlos system managed-fleets show` answers) | `[preflight]` |
| P7 | No managed operation open on any dev fleet (`carlos fleets show` for `drill-2b` and `drill-2b-e`) | checked at window start |
| P8 | Paul's approval of this card | open |

## Step 1: read-only preflight (before the card goes to Paul)

Profile `kass`, describe, get and list calls only, nothing that creates, changes or deletes. Each answer goes into
the matching `[preflight]` slot with its date.

| What | Command | Value |
|---|---|---|
| drill-2b boxes and states | `carlos fleets show --account <ops account> drill-2b` | `[preflight]` |
| drill-2b machine | `aws ec2 describe-instances --filters Name=tag:carlos:fleet,Values=drill-2b` (non-terminated) | `[preflight]` exactly one, box-1's |
| drill-2b-e rows | `carlos fleets show --account <ops account> drill-2b-e` | `[preflight]` (C38 expected once vC runs, see S4) |
| drill-2b-e machines | the same describe for `drill-2b-e` | `[preflight]` none expected |
| Untied instances on drill-2b | `carlos instances label --app <app> <host>` (dry run) for each 2b-2 app | `[preflight]` |
| Postgres box from the 2b-2 drill | `aws ec2 describe-instances` by the tags that drill's log records | `[preflight]` one, running |
| Fleet key fingerprint | `carlos fleets ls --account <ops account>`, SECRETS KEY column | `[preflight]` |
| Fleet key versions | `aws s3api list-object-versions` on the fleet bucket, prefix `system/fleet-secrets-key.json` | `[preflight]` one version |
| Fleet users | `aws iam list-users --path-prefix /carlos-managed-fleet/`, then `aws iam get-user` for each | `[preflight]` names and boundary ARNs |
| Image, subnet, security group | `aws ec2 describe-images`, `describe-subnets`, `describe-security-groups` for the values in `system/managed-fleets.json` | `[preflight]` image still available; t4g.small offered in the subnet's zone |
| Managed config | `carlos system managed-fleets show` | `[preflight]` (the 2b-2 drill left `enabled: false`) |
| Host claim | dev console env, read by name only (as the 2b-2 card's S3 pre-checks) | `[preflight]` |
| tofu plan, apply I1 | `tofu plan -target=<dev host module>` at vC with I1's values | `[preflight]` inspected output attached |
| Dev root values | the dev root's current `managed_fleets_inline_retired` and module ref | `[preflight]` true expected |

## Step 2 values

| Item | Value on the card |
|---|---|
| Account / profile | dev deployment account, profile `kass` named on every command |
| Fleet | standing `drill-2b` (one ready box from the 2b-2 drill), owned by the dev ops account |
| Config | `ceiling: 3`, `account_limit: 3` and `enabled: true` for the drill window; back to `1` and `1` with `enabled: false` after. Three fits only if `drill-2b-e`'s stale box no longer counts (S4) |
| IAM step (Task 10) | I1-I6 below. They replace the plan's two-apply `managed_fleets_inline_grant` move (ruling F4): dev keeps `managed_fleets_inline_retired = true`, and the boundary moves first with `managed_fleets_legacy_boundary = true` |
| Release / roll | vC (P3): dev boxes then the dev console; the stable pointer names it. New boxes boot vC from the stable pointer |
| Cost cap / TTL | at most US$5 above the standing fleet's cost (about US$0.40/day for the box, about US$0.95/day with the Postgres box, the 2b-2 card's figure); window at most 4 hours, attended |
| Isolation | every other fleet untouched; no shared security group, role or bucket. Each console restart (I5, V4) drops every fleet tunnel on the dev hub for a few seconds |

## The IAM step (I1-I6)

Task 10 gives managed fleet users their own permissions boundary, `<iam_name>-managed-fleet-boundary`, in place of
the store boundary `<iam_name>-store-boundary` the 2b-2 drill's user was made under. Three rules from the build
ledger set the order:

- `managed_fleets_legacy_boundary` has no default. With managed fleets on, a plan that leaves it unset is refused.
  Dev applies with it `true` first: `false` strips the fleet statements from the store boundary, and the standing
  `drill-2b` user, still bound to it, would lose its bucket access.
- From the first apply, the output `managed_fleet_user_boundary_arn` names the new boundary. The console's
  `CARLOS_MANAGED_FLEET_BOUNDARY` stays on the store boundary until every fleet user has moved. Switched early, the
  console's fleet user check (`awsmanaged` credentials.go, "fleet user identity or boundary") fails for the users
  still on the old one, and V1's new boxes get no credentials.
- `managed_fleets_inline_retired` stays `true` on dev. Dev never held the inline grant, and dev's
  `store_conversion = true` refuses `false` at plan (main.tf, the `host_store_conversion` precondition).

Every `tofu plan` below runs in the dev root with `-target=<dev host module>` (the module block name is
recorded at preflight), and each `tofu apply` applies only the saved plan that was inspected. Between I2 and a successful I5 the
users and the console name different boundaries, so no `carlos fleets create` or `carlos fleets boxes add` runs
in that span (they are the steps that check a fleet user's boundary).

```text
I1  Check: carlos fleets show drill-2b and drill-2b-e show no open operation.
    Dev root at vC with managed_fleets_legacy_boundary = true, managed_fleets_inline_retired = true, the
    managed values otherwise as the 2b-2 drill set them.
      tofu plan -target=<dev host module> -out=<scratch>/i1.tfplan
      tofu show <scratch>/i1.tfplan                         inspected and attached to the drill log
    Expected, anything else stops the step until it is read and explained:
      + aws_iam_policy.managed_fleet_user_boundary[0]   <iam_name>-managed-fleet-boundary
      ~ aws_iam_policy.host_managed_fleets[0]           the grant's boundary condition names both ARNs
      no change to aws_iam_policy.store_user_boundary[0] (it keeps the fleet statements)
      no aws_iam_role_policy.host_managed_fleets (no inline copy)
    Then: tofu apply <scratch>/i1.tfplan
I2  List the fleet users: aws iam list-users --path-prefix /carlos-managed-fleet/. Each name is checked against
    the fleet user names in the 2b-2 drill log; a name not there stops the step. For each user, first record its
    current boundary in the drill log (aws iam get-user --user-name <user>, PermissionsBoundaryArn: the
    "recorded original boundary"), then, with no operation open:
      aws iam put-user-permissions-boundary --user-name <user>
        --permissions-boundary <managed_fleet_user_boundary_arn> --profile kass
I3  For each of those users: aws iam get-user --user-name <user> shows PermissionsBoundaryArn equal to the new
    ARN. One that does not: run IA1-IA3 (restore) and stop the IAM step.
I4  On the dev console box by SSM: record the current CARLOS_MANAGED_FLEET_BOUNDARY value in the drill log, set
    it in the managed fleets drop-in to the new ARN, systemctl daemon-reload.
I5  systemctl restart console.service; the console answers within 2 minutes with the same x-carlos-version.
    If it does not: run IA1-IA3 (restore) and stop the drill.
I6  Dev root with managed_fleets_legacy_boundary = false.
      tofu plan -target=<dev host module> -out=<scratch>/i6.tfplan
      tofu show <scratch>/i6.tfplan                         inspected and attached
    Expected, anything else stops the step (the state after I5 is coherent and may stay, see below):
      ~ aws_iam_policy.host_managed_fleets[0]           names only the new boundary ARN
      ~ aws_iam_policy.store_user_boundary[0]           loses the fleet statements (it stays: dev has a store
                                                        bucket prefix)
    Then: tofu apply <scratch>/i6.tfplan
```

The console makes and checks a fleet user only under the one ARN in `CARLOS_MANAGED_FLEET_BOUNDARY`, and
refuses a user whose boundary differs (`awsmanaged` credentials.go:116, "fleet user identity or boundary").
Allowing both boundaries in IAM does not satisfy that check. So the IAM step may stop only in one of three
coherent states, each written in the drill log with every user's boundary as get-user shows it:

| State | Users | Console ARN | Legacy variable | When |
|---|---|---|---|---|
| Before | every user on its recorded original boundary | the original value | true (after I1) or as before | a stop before I2, or after IA1-IA3 |
| Moved | every user on the new boundary, checked with get-user | the new ARN, console answering | true | a stop after I5 and before I6 |
| Done | every user on the new boundary | the new ARN | false | after I6 |

To reach "Before" from anywhere between I2 and I5 (the restore, IA1-IA3, authorised by this card):

```text
IA1 For each user whose boundary I2 changed: aws iam put-user-permissions-boundary --user-name <user>
      --permissions-boundary <its recorded original boundary> --profile kass
IA2 For each of them: aws iam get-user shows PermissionsBoundaryArn equal to the recorded original. One that
    does not is reported to Paul the same day; the console is not restarted onto a value no user matches.
IA3 If I4 changed the drop-in: put the recorded original value back, systemctl daemon-reload, systemctl restart
    console.service; the console answers within 2 minutes.
```

To reach "Moved" from a stop after I5: nothing to do. I6 runs later or at the next window.

In "Before" and "Moved" the console and every user agree, so S1-V8 may still run; a drill run in "Before"
records the boundary move as not done.

For the first switch-on target (not this drill): a fresh enable with no fleet users, so
`managed_fleets_legacy_boundary = false` and `managed_fleets_inline_retired = true` from its first apply. Its
root's own inline policies are invisible to the module's precondition, so `false` there would not be caught.

## Window steps before verification

```text
S1  Tie each instance on drill-2b to box-1 (account owner), after the dry run agrees on box-1:
      carlos instances label --app <app> <host>              dry run; both reports name box-1
      carlos instances label --app <app> <host> --box box-1
    Why: an instance not tied to a box blocks both verbs this drill needs. boxes add refuses while an untied
    instance runs a stateless build (drill-pg): "<host> is not tied to a box of fleet drill-2b, so a second box
    would stop it" (appcopies.go fleetGrowthBy). A drain, and so boxes remove, strands on any untied process
    record of the fleet (fleetrelabel.go), which would answer C05 in V3.
S2  carlos system managed-fleets set --file <the current settings with "enabled":true, "ceiling":3,
    "account_limit":3>
S3  drill-static, a static site on drill-2b, for V2. Static records are never tied to a box, and every box of the
    fleet serves them (fleetbox.go fleetLabelsRecord). A fresh app needs its instance settings written first
    (apiinstances.go instanceManifest refuses a create without them), and the record must be created static:
    an instance create without --kind static makes a process record, and a later static deploy does not
    convert it (deploy.go staticOnlyRecords). So the record is made by the static deploy itself:
      carlos apps create --app drill-static --place fleet/drill-2b
      carlos instances enable --app drill-static
      carlos deploy --app drill-static --kind static --host drill-static.<account domain> <scratch>/site
    (<scratch>/site holds one index.html.) This is the one-command form the console's own refusal names
    (apiinstances.go staticHeadRefusal). It is re-read against docs/site/cli.md and the code at vC before the
    window.
    Check before V1, read-only: aws s3api get-object of apps/<ops account sqid>/drill-static/instances/
    drill-static.<account domain>.json from the deployment bucket into scratch. Pass: "kind" is "static",
    "region" is "fleet/drill-2b", and there is no "fleet_box" field. And curl https://drill-static.<account
    domain>/ answers the page.
    If deploy refuses, or the record is not static and untied, S3 stops: no instances create, no second try.
    Record the answer; V2 is then skipped (it is a smoke check, O1).
S4  drill-2b-e's stale box. The 2b-2 drill's V13 left its row ready after its machine was terminated from AWS.
    With vC, the orphan sweep finds the machine missing and the console's exact lookup answers not found, so show
    prints C38 and the box keeps counting toward the limit until an operator confirms it (rule 18). The dev
    console has no sweep recorded before vC, so its first start on vC (P4) sweeps at once, and C38 shows within
    minutes of that. The I5 restart neither adds a sweep nor delays one.
    If show prints C38 for it:
      aws ec2 describe-instances --filters Name=tag:carlos:fleet,Values=drill-2b-e   no non-terminated machine
      carlos system managed-fleets confirm-gone drill-2b-e <label>                   prints C48
    Pass: carlos fleets show drill-2b-e prints C39 for the box while its records move and it is detached, and
    C22 once its row is terminated (managedLostNote at c683eb9e answers C22 for a terminated row before any
    loss note). The state is checked apart from the note: show's STATE column reads terminated. This is the
    runbook's "a lost box whose machine cannot be found" path, run for real. If show prints anything else,
    record it and ask Paul before S2's limits are relied on (at 3, V1's second box would be refused).
```

## Step 3: verification list

Two terminals. Terminal 1 runs the steps. Terminal 2 watches `carlos fleets show --account <ops account> drill-2b`,
`aws ec2 describe-instances --filters Name=tag:carlos:fleet,Values=drill-2b`, and the console log by SSM
(`journalctl -u console.service --since <time>`).

```text
V1  carlos fleets boxes add --boxes 2 drill-2b => box-2, box-3 ready; key step on each:
    1 GET, 0 PUT; registry fingerprint unchanged; six checks pass on all three.
V2  While box-3 joins, an unlabelled static route of the sample app is served by a ready
    box only (edge log channel names), never box-3.
V3  carlos fleets boxes remove drill-2b box-3 with a sample instance on it => instance moves,
    show walks C19 -> C20 -> C21 -> C22; box-3's instance-control log has O20 and the
    console log has O18 (hold committed) before O03; the heartbeat the console drained on
    carries the hold id with managed_held_active 0; terminated observed within 15 min of
    the drain.
V4  Console restart (systemctl restart console.service on the dev console) during V3's wait
    => removal resumes and completes; one TerminateInstances call for box-3's ID in
    CloudTrail.
V5  AWS-side terminate of box-2 (identity-tag check, then aws ec2 terminate-instances
    --profile kass) => within 25 min show C37, its instances moved, quota back.
V6  Orphan sweep pass => log line O12 with 0 findings (box-2 and box-3 rows terminated,
    their machines terminated); no Terminate from the sweep.
V7  Request counts for the window match the Request budget table.
V8  Second remove of box-3 => C08; show on drill-2b prints box-1 ready.
```

How each one is run and read:

- **V1.** `fleets boxes add` follows its operation until it ends. Pass: show lists box-1, box-2 and box-3 ready with
  six checks passing on each. The key step is read without the key: `list-object-versions` on the fleet key object
  still shows exactly one version (no PUT happened), and the SECRETS KEY column of `carlos fleets ls` matches the
  preflight value (fingerprint unchanged). The single GET per box is established by tests only
  (`TestManaged2CLaterBox`, `TestManaged2CThreeBoxes`): dev has no S3 data events.
- **V2.** During V1, while box-3 shows joining, terminal 2 runs `curl` of drill-static's URL once every 10 seconds.
  Pass: every answer is good. Limit of this check: box-1 sorts before box-3, so the hub's fallback picks box-1
  whether or not it skips held boxes, and the hub logs no channel name per request (edge.go `fleetProxy`). The
  skip itself is established by tests only (`TestFleetChannelForSkipsHeld`, and Task 2's world with box-1 held and
  box-2 ready). Open item O1 asks whether to keep V2 as a smoke check.
- **V3.** First put an instance on box-3. New process instances on a fleet with more than one box are tied to the
  ready box holding the fewest records (apiinstances.go), and box-1 holds the 2b-2 apps, so:
  `carlos instances create --app drill-echo --host drill-echo-v3a.<account domain>`, then the same for
  `drill-echo-v3b`. The dry run of `carlos instances label` names the box for each; expect one on box-2 and one on
  box-3. Then `carlos fleets boxes remove drill-2b box-3` prints C17, and show follows it.
  Pass: show's note for box-3 goes C19, C20, C21, C22; box-3's instance moves to another box and its URL answers;
  the console log has O01, then O18, then O03 naming box-3's machine; `describe-instances` shows box-3 terminated
  within 15 minutes of O03.
  Heartbeat evidence: from O01 until box-3 is terminated, and once more after that, terminal 2 copies
  `fleets/drill-2b/status/boxes/box-3.json` from the deployment bucket once a minute into scratch. A box writes it
  every 5 minutes or so and stops at termination, so the copy taken after O03 holds box-3's last report. For each
  distinct copy the drill log keeps `generated_at`, `managed_hold`, `managed_held_active`, `routes.resident`,
  `routes.hibernating` and `sidecars`, with the copy time. The console can read a qualifying heartbeat and log O18
  and O03 in the same pass (managedremove.go settleManagedRemoval), so sampling may miss the exact report it used.
  Pass: some copy has `generated_at` before O03's time, `managed_hold` equal to the id in O18,
  `managed_held_active` 0 and the three registry counts 0. That shows a qualifying report existed; it is not
  proof that it is the one the console read. If no copy qualifies, the log says so and the evidence is recorded
  as missing; it is never inferred from an earlier copy.
  O20 is written to box-3's own instance-control log. A managed box has no SSH or SSM (rule 1), so the window has
  no way to read it; O20 is established by the root witness `TestManagedHoldRootRunner`, and the window's evidence
  of the commit is O18 plus the heartbeat. Open item O2.
- **V4.** As soon as show prints C20 for box-3, restart console.service on the dev console box by SSM. Pass: the
  console answers with the same version; show keeps walking to C22; `aws cloudtrail lookup-events` for
  `TerminateInstances` over the window shows exactly one call naming box-3's ID, made by the console's role.
- **V5.** Before the kill, record which instances box-2 holds (V3's moved instance is expected there). Check the
  four `carlos:` identity tags of `<box-2 ID>` match drill-2b and box-2, then
  `aws ec2 terminate-instances --instance-ids <box-2 ID> --profile kass`. On a fleet with two or more boxes the
  console suspects a box about 20 minutes after its last heartbeat and looks up its exact ID within a minute.
  Pass within 25 minutes: show prints C34 and then C37 for box-2 (C37 while its records move and it detaches, C22
  once its row is terminated); its instances are on box-1 and answer; show's STATE for box-2 reads terminated. box-1 is the only survivor, so this runs the confirmed box's own record moves (Review Focus 4). The
  quota release at confirmation is established by tests (`TestManagedLostOneSurvivor`); the window does not add a
  box to prove it. If show prints C38 instead (the lookup found nothing), the console is waiting for an operator:
  run S4's two commands for box-2 and record it as a finding.
- **V6.** The sweep runs as the `ManagedOrphanSweep` job once an hour, timed from the start of the last sweep,
  which the console keeps in its database (managedsweep.go `StartManagedOrphanSweep`). A console start within the
  hour after the last sweep waits until that hour is up; a start an hour or more after it sweeps at once. So the
  I5 and V4 restarts trigger no sweep and delay none. The notes and findings of the sweeps that run before V6 are
  recorded, not judged. V6 is the first sweep that starts after box-2 and box-3 are both terminated, so wait for
  it: it comes at most an hour after the later of the two terminations. If the TTL comes first, V6 is recorded as
  not run. Pass: that run's job note reads
  `managed orphan sweep: 1 regions, <n> machines, 0 findings`, the console log has no line starting
  `console: ERROR managed orphan sweep:` or `console: managed orphan sweep:` naming a box from that run, and
  `lookup-events` shows no `TerminateInstances` by the console's role in that minute. Terminated rows whose
  machines are listed terminated, or not listed at all, are not findings. If S4 did not confirm `drill-2b-e`,
  expect one finding for it instead (`... is ready here but machine <id> is missing in <region>`), and record it.
- **V7.** The window counts what production can show: EC2 calls by the console's role in CloudTrail event history
  (`lookup-events` by event name `DescribeInstances` and `TerminateInstances`). Expected: one sweep listing per hour
  (its pages), box-3's removal at most one Find, one Terminate and the confirm checks at +1, +2, +5, +10 minutes,
  box-2's lookups as Task 7's schedule says, and nothing for box-1 outside the sweep. Hold sends, heartbeat reads
  and store reads have no counter in production; they are established by tests only (`TestManagedRemovalBudget`,
  `TestManagedLostBudget`, `TestManagedOrphanSweepBudget`, `TestManaged2B2Budget`). The window also counts O18 lines
  (one per removal).
- **V8.** `carlos fleets boxes remove drill-2b box-3` prints C08 (`drill-2b/box-3 is already removed`). Show lists
  box-1 ready, and box-2 and box-3 terminated with C22 each (a terminated row answers C22 whatever removed it).

## Baseline and closing reconciliation

B0, at window start, read-only, written in the drill log:

- Machines: `aws ec2 describe-instances` with the non-terminated state filter for tag `carlos:fleet=drill-2b`
  (box-1 only), for `carlos:fleet=drill-2b-e` (none), and for the 2b-2 drill's Postgres box (one, running).
- Volumes: `aws ec2 describe-volumes --filters Name=tag:carlos:fleet,Values=drill-2b`, and the same for
  `drill-2b-e`: IDs and states.
- Console: `carlos fleets show` for both fleets, `carlos fleets ls`, `carlos system managed-fleets show`,
  `carlos instances list` for the drill apps.
- IAM: every user under `/carlos-managed-fleet/` with its boundary (from I2's record), and the console's
  `CARLOS_MANAGED_FLEET_BOUNDARY` value.

R1, at close (also after A1-A3), the same reads, compared with B0:

| Check | Expected at a clean close |
|---|---|
| drill-2b machines, not terminated | box-1 only, the same ID as B0 |
| drill-2b-e machines, not terminated | none |
| Postgres box | the same ID as B0, running, untouched |
| Volumes tagged for either fleet | B0's set only: box-2's and box-3's volumes deleted with their machines |
| drill-2b rows | box-1 ready; box-2 and box-3 terminated (C22) |
| drill-2b-e rows | its box terminated if S4 ran, else as B0 |
| Managed config | `enabled: false`, `ceiling: 1`, `account_limit: 1` |
| Drill apps | the 2b-2 apps as in B0, tied to box-1; no `drill-echo-v3a`, `drill-echo-v3b` or `drill-static` |
| IAM | the state table above ("Before", "Moved" or "Done"), every user's get-user matching it |

The close is clean only when every row matches. Each row that does not is written in the drill log with what
differs, its cost per day, and the next action and who owns it (the #457 coordinator session, with Paul as
backstop). The Postgres box is never stopped or terminated by this card; it stands with `drill-2b` (rule 15).

## TTL, abort and known state

The window ends at most 4 hours after it opens. At the TTL or any earlier stop, no new active step starts.

```text
A1  For each of box-2 and box-3 that is not terminated: carlos fleets boxes remove drill-2b <label>, followed
    with show. If a removal stops at 15 minutes, read the reason (runbook) and re-run once. A box still held
    after that stays held: it takes no new instances, and its machine keeps running at about US$0.65/day. It
    is an R1 exception, reported to Paul the same day with its cost; it is never terminated from the cloud
    account by hand.
A2  A box suspected lost and waiting for an operator (C38): S4's tag check, then confirm-gone.
A3  carlos system managed-fleets set --file <settings with "enabled":false, "ceiling":1, "account_limit":1>.
    Then R1.
```

If the stop falls inside the IAM step, it ends in one of the three IAM states above (IA1-IA3 for "Before").

## Step 4: after the drill, and later cleanup

After the drill `drill-2b` stands with box-1 only, as rule 15 says:

- `carlos instances delete --app drill-echo --host drill-echo-v3a.<account domain>`, the same for
  `drill-echo-v3b`, then `carlos instances delete --app drill-static --host drill-static.<account domain>`, then
  trash `drill-static` (on dev, trash does not remove routes, so the instance goes first).
- Config back to `"enabled":false, "ceiling":1, "account_limit":1` (A3).
- box-2 and box-3 rows stay as terminated rows, detached.
- R1 against B0, then the scratch directory removed by its exact path.

Full cleanup stays a later card that Paul approves separately: `carlos fleets remove drill-2b`, then the fleet
bucket, the fleet IAM user and the drill security groups by hand, plus the Postgres box and `drill-2b-e`'s rows.

## Cost

| Resource | Per hour | In the window |
|---|---|---|
| box-2 and box-3: t4g.small, 30 GiB gp3, public IPv4 | about US$0.027 each | under US$0.25 for 4 hours |
| CPU credits above baseline (the account default is unlimited) | | expected US$0 for idle boxes |
| S3 requests, CloudTrail lookups, IAM | | about US$0 |

Window estimate under US$0.30, hard cap US$5 above the standing cost. After a clean close (every R1 row matches)
nothing new stands; any R1 exception carries its own daily cost in the drill log.

## Open items

- O1 (Paul) V2 cannot tell the held filter from label order while box-1 is ready and connected, and the hub logs no
  channel per request. Default: keep V2 as a smoke check, with the filter proved by tests.
- O2 (Paul) No read path for a managed box's own logs (O20, O21). Default: O20 is tests only; the window uses O18
  and the heartbeat object.
- O3 (Paul) S1 ties the 2b-2 instances to box-1, which the plan's list did not name. Without it V1 is refused
  (drill-pg) and V3 strands (C05).
- O4 (Paul) S4 confirms `drill-2b-e`'s stale box, also not in the plan's list. Without it, the limits need 4 and
  4, and V6 reports one finding.
- O5 (window) Whether show prints C38 for `drill-2b-e` before the window. The dev console's first start on vC
  sweeps at once (no sweep is recorded before vC), so C38 is expected within minutes of P4's console roll.
- O6 closed in rev 2: S3 names the static sequence from the code, with a record check before V1.

Defaults proposed, settled by Paul's approval of the card: the limits under Config, S1, S3's app name and
`drill-echo-v3a`/`-v3b`, S4, and the answers under O1 and O2.
