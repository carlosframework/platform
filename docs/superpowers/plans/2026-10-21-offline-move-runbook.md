# Offline move runbook: moving one instance to another region with `carlos move offline`

This is the operator runbook for moving one instance from one region to another with planned downtime, using the pre-copy (`stage`) that v0.28.7 added. It was rewritten on 2026-10-21 from what the first real moves taught. Its commands are the ones that worked on dev and on the flagship on 2026-10-20 and 2026-10-21, with the instance names replaced by placeholders.

It was brought up to date on 2026-12-23 for quick moves slice 1, which changes where a move keeps its copies, what an abort leaves behind and what is refused before the instance goes offline. v0.71.0 is the first release that carries it; this file still says "the release that carries quick moves slice 1". It was corrected on 2026-12-26 from the first moves on real boxes with it, on the flagship on v0.71.1 (History). Timings dated 2026-10 are from before slice 1.

The file runs nothing and authorizes nothing. Moving a customer's instance needs Paul's go for that instance, and anything that writes to a box as root needs its own approval (AGENTS.md, "Production infrastructure needs scoped approval"). A step that writes says so in a line that starts **Go:**. Everything else is read-only.

Sources: harness `RUNLOG.md` Runs 9 and 10 with corrections M2 to M15; the dev rehearsals on v0.28.6 and v0.28.7; the flagship moves of 2026-10-21, without and with `stage` (all in the session's `own/after236/` notes). The history at the end says what happened when.

## The short version

1. Check the fleet once, old staged copies included (section 2), then the instance and the target box before each move (section 3). The target check is the one that matters most: a stale `/opt/carlos/live/<host>` link on the target makes `flip` fail only after the instance is already offline. From the release carrying the #339 fix, `stage` and `start` refuse such a link while the instance still serves; on an older release section 3 is the only check.
2. Run `stage` while the instance serves, and run it again until a round copies almost nothing (section 4). `start` is refused until the latest `stage` has finished.
3. Take the baseline, then run `carlos move offline run --resume <move-id> --no-finish` under tmux on DOCS-T1. It stages once more, then runs `start`, `seal`, `flip` and `open` and waits for the first 2xx. Before `open`, a failure or a step over its budget moves the instance back. Expect about 2.5 to 3 minutes offline for an instance with a 1.6 to 3.7 GB replica. `move.sh` is the fallback (section 5).
4. Measure the offline time yourself, from just before `start` to the first 2xx through the target. The console's figure read 40 to 75 seconds low on the flagship (section 6).
5. Verify on the target with the row fingerprint (section 7), then run `finish` (section 8). `finish` deletes the move's own copies, the sealed files among them, so don't run it while anything is missing on the target.
6. About an hour after `open`, the target stops the instance briefly to nest it. Check it (section 9).
7. Once everything checks out, delete the source region's copy of the replica by exact key, keeping `lock.json` (section 10).
8. Before `open`, a problem means `abort`, and the instance goes back with its data. An abort after `seal` leaves the sealed files in the target's bucket. Leave them there (section 15.5). After `open` there is no move back: fix forward on the target (section 11).
9. When a command refuses or a move stops, look the sentence up in section 15.
10. From `stage` until `finish` is accepted, nobody changes the target box's hibernate bucket or prefix, puts its registry back from an older copy, or adds, changes or removes the instance's route by hand (section 0). If somebody did, go to 15.7 before you do anything else.

Write every step to the log as it runs, and after any restart, read `carlos move offline status` before anything else (section 1).

## Contents

- 0. Before you start
- 1. Logging discipline
- 2. Fleet pre-checks, once per session
- 3. Per-instance pre-checks, including the target box
- 4. Staging
- 5. The offline doors
- 6. Measuring the downtime
- 7. Verification
- 8. finish
- 9. The nesting stop, about an hour after open
- 10. Replica cleanup
- 11. Rollback
- 12. Known gaps
- 13. Rehearsing
- 14. Telling the customer
- 15. When a move refuses or stops
- Appendix A. Setup and helper scripts
- History

---

## 0. Before you start

**Placeholders.** `shop.example.com` is the instance's host, `<acct>` its account sqid, `<app>` its app. The source is "the IE box" (the home region, record region empty, console name `ie`). The target is "the UK box" (region `uk`). Swap the values in `env.sh` (Appendix A) for another pair of regions.

A hostname over 40 characters doesn't give its name to its nested directory, `/data/instances/<host>/` in this file (`/data/.instances/<host>/` is the same directory). There it is `_`, the first 22 characters, `-`, and 16 digits of a hash. The scripts in Appendix A work it out, and `facts` prints it.

**What has to be true.**

- Every box in both regions runs the same release, the release that carries quick moves slice 1 or a later one, and so does the console. Boxes publish `offline-move-3` and `offline-stage-3` from the release whose targets report before they land (#2197); older ones publish the names ending `-2` or `-1`. The console refuses `stage` and `start` while any box in either region lacks the new names, so an old box and a new one never share a move.
- No offline move is in flight while you roll that release. Finish or abort any move first, `finish` included, then roll both regions. An older box keeps its staged copy in another place and writes no record of having filled the target's location, so a move that starts on one release can't be carried on by the other. A move that is already `open` counts: until its `finish` is accepted, a box on the new release holds the target's row unless it finds that record or its own mark on the disk, and an older box wrote neither. The instance would go down and stay down, because the landing that follows looks for the staged copy in the new place.
- Your login is a system operator on the console and a member of the instance's account. The doors check both and answer a byte-identical 404 otherwise.
- Paul has given his go for this instance, and the customer has been told the window (section 14).
- No other instance in the deployment is staged or moving. There is one offline-move lock per deployment, and a staged move holds it. Stage, move and finish one instance, then start on the next.
- Nobody promotes the app from the first `stage` until `finish`. The landing's `release` item compares the build the seal recorded with what the target holds.
- **From `stage` until `finish` is accepted, nobody does any of these on the target box:**
  - change its hibernate bucket or prefix (`CARLOS_HIBERNATE_BUCKET`, `CARLOS_HIBERNATE_PREFIX`);
  - put its registry (`/data/registry.db`) back from an older copy;
  - add, change or remove the instance's route by hand (`carlos add`, `carlos route`, `carlos remove`).

  The box doesn't notice these. The instance can carry on from an older database, or without scheduled jobs it had, while `status` says every item is OK. No step in this file asks for one of them. An ordinary restart of the agent or the box is fine, and so is a crash. If one of them has happened, don't undo it. Go to 15.7.
- `carlos move` refuses to run as root. Run it as yourself on DOCS-T1.

**Getting the fleet onto the release.** That is the release recipe in the README ("Releasing the platform") and each release's operator notes, not this file. Read the notes for every release between the fleet's version and the one you roll: [v0.28.5](https://github.com/carlosframework/releases/releases/tag/v0.28.5), [v0.28.6](https://github.com/carlosframework/releases/releases/tag/v0.28.6), [v0.28.7](https://github.com/carlosframework/releases/releases/tag/v0.28.7). The parts that matter for moves:

- Roll dev first, then flagship. Boxes before their console.
- From v0.28.5 on, every box takes the next release through its ordinary `carlos system update`, armed or not. The hand re-arm of the v0.28.5 roll is history.
- A guard-armed console box (dev's) upgrades its console with `carlos system claims install-console --upgrade --from <sha256 of the running console>` as root, after the box's router is on the new release (the v0.28.6 notes). The flagship console is unguarded and rolls by ship and promote.
- After the roll, check that every box's edges file lists both `offline-move-3` and `offline-stage-3` (2.2).
- Then list the old staged copies in every data bucket once (2.6), before anyone needs a move.

**Set up** the scratch directory, `env.sh` and the helpers in Appendix A before anything else.

---

## 1. Logging discipline

On 2026-10-21 a session restart killed a move script in the middle of a move. Its log wrapper wrote a step's output only when the step finished, so the log showed nothing, and the resumed session believed the move had not started. The instance had been started and sealed, and stayed offline for 12.7 minutes until someone read `status` and aborted it. Nothing was lost, but the outage was avoidable.

The rules:

1. **Write each step to the log as it runs**, not when it ends. `L` in Appendix A pipes output through `tee -a` line by line, and `move.sh` and `stage.sh` print as they go.
2. **Before each door, log a line `ABOUT TO RUN <door> <host> <UTC time>`.** `move.sh` and `stage.sh` do it. If you run a door by hand, write the line first.
3. **After any restart** (your session, the agent, a lost terminal), run `MV status` for every host that might be in play **before** reading the log or doing anything else. "No move is in flight", "is done" and "is aborted" are safe. Anything else is a live move: decide from `status`, not from the log.
4. Write a short note into the log before each block saying what you are about to do and what you expect.
5. Never print a secret. The helpers print names, sha256 prefixes and counts only.

---

## 2. Fleet pre-checks, once per session

All read-only. Run them through `L` so they land in the log.

### 2.1 Versions and the doors

```bash
carlos version; sha256sum "$(command -v carlos)" | cut -c1-16
curl -sS -o /dev/null -D - "$C/healthz" | grep -i -E '^HTTP|x-carlos-version'
carlos system status --console "$C"
MV status
```

Pass: the CLI, the boxes and the console are on the same release, the one that carries quick moves slice 1 or later; the console answers 200; every box reads `current` on the release; `MV status` answers "No move is in flight for shop.example.com." (or the outcome of an earlier move), not a 404. A 404 means an older console or that you are not an operator and member.

### 2.2 Edges files: capabilities, buckets, secrets key

```bash
aws --profile "$PROFILE" s3 ls "s3://$DEPB/control/edges/"
for k in $(aws --profile "$PROFILE" s3 ls "s3://$DEPB/control/edges/" | awk '{print $4}'); do
  echo "== $k"; aws --profile "$PROFILE" s3 cp --quiet "s3://$DEPB/control/edges/$k" - | jq -c '{region, placement, caps: .capabilities, secrets_key_fp: (.secrets_key_fp // "" | .[0:20]), data_bucket, data_bucket_region, hibernation_configured, hosts: (.hosts | length)}'
done
```

Pass:

- one file per live box, and no file for a box that no longer exists (a stale file naming the home placement blocks `seal`; removing it needs Paul);
- every box in both regions lists `offline-move-3` **and** `offline-stage-3`. A box that lists only the `-1` or `-2` names runs an older release, and `stage` and `start` refuse while it does;
- the target's `placement` is the region you move to, and it has a `data_bucket` (that is `$TGTDATA`);
- exactly one box in the target region has `hibernation_configured` true and `serves_shared_pool` true. That box is the target, and the doors count only its target report. A box beside it that serves only a named pool (`CARLOS_POOLS=cohort1`, like leo-climbing on dev) or a fleet is not a target and takes no part (amadan #413). A region with no such box is refused at `stage` and `start`. Do not change the target box's `CARLOS_POOLS` while a move holds it: a target that stops serving the shared pool skips its own revert, so an abort would leave its landed files unparked. If it has changed, set it back and restart the edge before you abort (amadan #413);
- `hibernation_configured` true;
- the target's `secrets_key_fp` equals the source's. The start door checks only the target's fingerprint against the console. A box with no `CARLOS_SECRETS_KEY` publishes no fingerprint at all; on dev, leo-climbing is such a box, and it is not a blocker unless it is the target.

### 2.3 The boxes and the console

```bash
src "$(cat "$W/block.box.sh")"
tgt "$(cat "$W/block.box.sh")"
src 'P=$(systemctl show -p MainPID --value console.service 2>/dev/null); [ -n "$P" ] && [ "$P" != 0 ] && { tr "\0" "\n" < /proc/$P/environ | grep -E "^CARLOS_(HOST_CLAIM|MOVES_PHASE1)=" ; echo "console exe sha16 $(sha256sum < /proc/$P/exe | cut -c1-16)"; } || echo "no console on this box"'
```

Pass on both boxes: `claim lines: 0`, `phase1 lines: 0`, `edge env claim/phase1 vars: 0`; `User=carlos` (any other value is a STOP: the move reads bucket and tenant-reachable inputs, so it never runs where the agent runs as root); `Delegate=yes`; `ActiveState=active`; `stage.path: active enabled`; the release version; the same `secrets key sha8` on both. An armed guard is allowed. The console, if it runs on the source box, shows no `CARLOS_HOST_CLAIM` value and no `CARLOS_MOVES_PHASE1`. Check every other box in the source region the same way: `start` waits for every box in the source region to confirm it has stopped the host.

### 2.4 The staging lane

The source box's role must be able to write into the target data bucket's `moves/` prefix. The boxes have no `aws` CLI, so simulate the policy from DOCS-T1:

```bash
P=$(aws --profile "$PROFILE" --region "$SRC_REGION" ec2 describe-instances --instance-ids "$SRC_ID" --query 'Reservations[0].Instances[0].IamInstanceProfile.Arn' --output text)
R=$(aws --profile "$PROFILE" iam get-instance-profile --instance-profile-name "${P##*/}" --query 'InstanceProfile.Roles[0].Arn' --output text); echo "role $R"
aws --profile "$PROFILE" iam simulate-principal-policy --policy-source-arn "$R" --action-names s3:PutObject s3:GetObject s3:DeleteObject --resource-arns "arn:aws:s3:::$TGTDATA/moves/x/y" --query 'EvaluationResults[].[EvalActionName,EvalDecision]' --output text
aws --profile "$PROFILE" iam simulate-principal-policy --policy-source-arn "$R" --action-names s3:ListBucket --resource-arns "arn:aws:s3:::$TGTDATA" --context-entries ContextKeyName=s3:prefix,ContextKeyValues=moves/,ContextKeyType=string --query 'EvaluationResults[].[EvalActionName,EvalDecision]' --output text
```

Pass: `PutObject allowed`, `DeleteObject allowed`, `ListBucket allowed`, and **`GetObject implicitDeny`**. The deny is the designed grant (Put and Delete on `moves/*`, a `moves/`-conditioned List, never `instances/*` and never Get). `implicitDeny` on Put, Delete or List means the lane is missing: STOP, it is an infra change.

### 2.5 Leftovers in the control plane

```bash
aws --profile "$PROFILE" s3api head-object --bucket "$DEPB" --key control/hosts-backfill.json >/dev/null 2>&1 && echo "hosts-backfill PRESENT" || echo "control/hosts-backfill.json absent"
carlos status --layout --console "$C" | grep -E "$H|WARNING"
```

Pass: `absent`. The layout row for the host is `nested` on the source. A warning that the source box "runs nested instances beside flat, foreign or external ones" is about the box, not this move, and does not block it.

### 2.6 Old staged copies

Until slice 1, a move kept its staged copy at `moves/<host>/` in the target's bucket. Offline moves now use `moves/@offline/<host>/<move-id>/` and never write to or delete from the old place. What is still there is dangerous: when a box has no local database for an instance, its next wake copies whatever is at `moves/<host>/` over that instance's own replica.

So a move refuses while there is anything at `moves/<host>/` in either region's bucket, before the instance goes offline:

- in the target's: "the region it moves to already holds a staged copy of shop.example.com from another move. an operator has to look at it first";
- in the source's own: "shop.example.com has a staged copy in its own region from an earlier move. an operator has to look at it first".

`status` shows the sentence as the reason the last staging round failed. The console can also refuse first, with "shop.example.com already has data in ...", when it can read that bucket itself.

**List them all before a deployment's first return move**, for each data bucket:

```bash
for B in "$SRCDATA" "$TGTDATA"; do echo "== $B"; aws --profile "$PROFILE" s3api list-objects-v2 --bucket "$B" --prefix moves/ --query 'Contents[].[Key,LastModified,Size]' --output text | grep -v -e '^None$' -e '^moves/@offline/'; done
```

Pass: nothing under either. What starts with `moves/@offline/` is another matter: a move in flight, or the sealed files of an aborted one (15.5).

**If there is one, leave both copies alone:** the one at `moves/<host>/` and the instance's own replica at `instances/<host>/`. Nobody deletes either of them.

Don't try to work out which one is newer and remove the other. An earlier move can have stopped while it was copying the staged copy over the replica. Then the replica has the later times, and it still restores, but to the older data. Neither the times nor a restore that works tells you which copy has the last rows, and the one you remove can be the only one that has them.

Until it is settled:

1. Don't restart or rebuild a box that would wake the instance. If that box has no local database for it, the wake copies `moves/<host>/` over the instance's own replica.
2. Don't move the instance. The refusals above stay until the copy is dealt with, and there is no way round them.
3. Tell Paul, with both listings:

```bash
for B in "$SRCDATA" "$TGTDATA"; do for P in "moves/$H/" "instances/$H/"; do echo "== $B/$P"; aws --profile "$PROFILE" s3api list-objects-v2 --bucket "$B" --prefix "$P" --query 'Contents[].[Key,LastModified,Size]' --output text; done; done
```

---

## 3. Per-instance pre-checks

### 3.1 The record and the doors

```bash
MV status
aws --profile "$PROFILE" s3 cp --quiet "s3://$DEPB/apps/$ACCT/$APP/instances/$H.json" - | jq -c .
aws --profile "$PROFILE" s3api head-object --bucket "$DEPB" --key "control/hosts/$H.json" >/dev/null 2>&1 && echo "control/hosts/$H.json PRESENT" || echo "control/hosts/$H.json absent"
aws --profile "$PROFILE" s3 ls "s3://$DEPB/control/certs/" | grep -c "$H"
carlos schedule ls --app "$APP" --account "$ACCT" --console "$C"
```

Pass: no move in flight; the record has no seed, replica or replicas, steering, unit, fleet, pool or open run (the door refuses those classes, so a surprise is a STOP, not a workaround); `control/hosts/<host>.json` absent. For certificates, either an object under `control/certs/` for the host or a wildcard that covers it; confirm TLS through the target before the move with `curl -sS -o /dev/null -w '%{http_code} ssl_verify=%{ssl_verify_result}\n' --resolve $H:443:$TGT_IP https://$H$PROBE_PATH` (any HTTP code is fine, `ssl_verify=0` is the pass). `schedule ls` names the timers that must arrive on the target. A schedule that "fires more often than the idle window" means the instance never sleeps, so plan for the nesting stop in section 9.

### 3.2 Sizes on the source

```bash
src "set -- $H; $(cat "$W/sizes.box.sh")"
aws --profile "$PROFILE" s3 ls --recursive --summarize "s3://$SRCDATA/instances/$H/" | tail -2
```

Pass: the files tree is under 268435456 bytes (256 MiB; over that the seal refuses safely); no sidecar file; nothing beside the files directory in `/data/.instances/<host>/` but the platform's own entries (an app's `data/`, `documents/` or `blobs/` there makes the seal refuse with exit 4, and the move cannot carry it). Nothing refuses such a directory before `start` yet (a #339 follow-up), so this check is the only one. Record the database size and the replica's object count and total size: staging time and the size of the target's copy scale with the replica, not the database. A legacy flat `/data/<host>/` directory holding old key copies needs nothing: the seal passes and the retire parks it with the instance.

### 3.3 The target box

This check exists because of the first staged move on the flagship. An earlier attempt had left a root-owned link `/opt/carlos/live/<host>` on the UK box, naming a build from weeks before. Nothing reports it before `flip`, and `flip` fails the landing's `release` item only after `start` has taken the instance offline: `flip` exited 4 with "uk could not take shop.example.com: the target box still holds an older build of this instance", the move was aborted, and the instance was offline for about two minutes for nothing (amadan #339).

From the release carrying the #339 fix, the target box reports every live link it keeps for a host it has no row for, and `stage` and `start` refuse such a host with "<box> still holds a live link for <host> from when it last ran there. stage and start refuse until it is cleared, since a mismatched link fails the move only after <host> is offline. see the offline move runbook" (exit 5), before anything goes offline. The report names the link and not its build, so the doors refuse any such link, even one that names the build the instance runs. A box that holds more live links than its report can carry (more than 128) makes them refuse every host with "<box> holds more live links than it can report, so stage and start cannot tell whether one is for <host>. see the offline move runbook". A box whose agent runs as root reports no links, and the doors then refuse nothing over it. A box reports again within about six minutes, so after clearing a link wait for its next report before staging. The landing's own check stays behind the doors. Run the checks below anyway: they also cover older releases.

```bash
tgt "set -- $H; $(cat "$W/target.box.sh")"
src "readlink /opt/carlos/live/$H"
curl -sS -m 30 -D - -o /dev/null --resolve "$H:443:$SRC_IP" "https://$H$PROBE_PATH" | grep -i -E '^HTTP|x-carlos-version'
for p in instances moves; do echo "target $p/$H/ current objects: $(aws --profile "$PROFILE" s3 ls --recursive "s3://$TGTDATA/$p/$H/" | wc -l)"; done
echo "source moves/$H/ current objects: $(aws --profile "$PROFILE" s3 ls --recursive "s3://$SRCDATA/moves/$H/" | wc -l)"
echo "target lock: $(aws --profile "$PROFILE" s3 cp --quiet "s3://$TGTDATA/instances/$H/lock.json" - 2>&1 | head -c 200)"
tgt "df -B1 --output=avail,pcent / | tail -1"
```

Pass, every item:

- **Live link:** `live link: absent` on the target. If it is present and names a different build from the one the source's `readlink` shows (and the `x-carlos-version` header confirms), STOP before staging. Clearing it is a root action on the target box and needs Paul's approval; the recipe is below.
- **`/data` leftovers:** every path `absent`: `/data/instances/<host>`, `/data/.instances/<host>`, `/data/<host>`, `/data/programs/<host>.json`, `/data/<host>.env`, `/data/<host>.config.env`, `/data/<host>.db`.
- **The route:** `registry routes [] timers 0`.
- **A parked directory:** `/data/.offline-moves/<host>` absent, or holding only `<move-id>/target/` from an earlier aborted move. That one does not block: the retry on 2026-10-21 passed with it in place. If the instance has lived on this box before, it also holds that move's `<move-id>/source/` and `<move-id>/sealer/`, which don't block either. A `<move-id>/verify/` of a move that has ended is expected too, if this box was down when that move was aborted (section 12). Anything else under it is a STOP.
- **The UK bucket prefixes:** 0 current objects under `instances/<host>/` and `moves/<host>/` in the target data bucket, and no `lock.json`. Versions and delete markers left by an earlier aborted move are fine, and so are the four files an aborted move keeps under `moves/@offline/<host>/<move-id>/` (15.5). If the instance has lived in this region before, a `lock.json` with a `moved:<move-id>` owner that expired in 1970 is expected too, and any other file at `instances/<host>/` means section 10 was never done. For anything at `moves/<host>/`, see 2.6.
- **The source bucket:** 0 current objects under `moves/<host>/` in the source data bucket too. If the source box ever has to restore the instance, after an abort and a lost local database for example, it copies whatever is there over the instance's own backup. Anything there is a STOP (2.6).
- **Region HA data:** no `head.json` under `instances/<host>/` in the target data bucket (15.6).
- **Disk:** at least twice the replica's total size free on the target. It holds the staged copy and then the live replica.
- **Capabilities and switches, again for this move:** run 2.2 and 2.3 for the source and the target before each instance, not only once per session. Both boxes list `offline-move-3` and `offline-stage-3`, and neither has a claim or Phase 1 switch (`claim lines: 0`, `phase1 lines: 0`, `edge env claim/phase1 vars: 0`).

**Go (Paul, root on the target box): clearing a stale live link.** Only when the link names a build the instance does not run. Confirm that no other link names the same version directory and no process runs from it, then remove the link and that version directory by exact path, never a glob:

```bash
tgt "ls -la /opt/carlos/live/ | grep -F '/opt/carlos/versions/<old-version>/' ; grep -l '/opt/carlos/versions/<old-version>/' /proc/[0-9]*/maps 2>/dev/null | head -3; du -sh /opt/carlos/versions/<old-version>"
tgt "rm -- /opt/carlos/live/$H && rm -r -- /opt/carlos/versions/<old-version> && echo removed"
```

Then run 3.3 again.

### 3.4 Baseline and the row fingerprint

```bash
src "set -- $H; $(cat "$W/facts.box.sh")"
tgt "set -- $H; $(cat "$W/facts.box.sh")"
echo "source lock: $(aws --profile "$PROFILE" s3 cp --quiet "s3://$SRCDATA/instances/$H/lock.json" - | jq -c .)"
src "set -- $H; $(cat "$W/schema.box.sh")"
```

`facts` on the source prints the env file's sha, the instance key's digest, `config.env`'s sha and names, the files tree's count and digest, the database, the row, the timers and anything parked. On the target it must print `env file: absent`, `row: []` and `timers: []`.

The row fingerprint compares the database before and after. `schema.box.sh` lists each table with its row count and time columns. Pick two or three tables the app only appends to (an events or audit log, for example), with plenty of rows. A table whose old rows the app updates will show a different digest with nothing wrong, so leave those out. Then read their highest rowids:

```bash
src "set -- $H <table1> <table2>; $(cat "$W/rows.box.sh")"
```

and set `ROWS_ARGS` in `env.sh` to `"<table1>:<max_rowid1> <table2>:<max_rowid2>"`. With a limit, `rows.box.sh` also prints a digest of every row up to that rowid, which must be identical on the target. It never prints row content.

---

## 4. Staging

`stage` copies the instance's replica into the target data bucket, under `moves/@offline/<host>/<move-id>/replica/`, while the instance keeps serving. Each run copies only what changed since the last. The prefix belongs to this one move. On the flagship, the first round copied 1.6 GB in 76 to 79 seconds and 3.7 GB in 142 seconds, with no failed requests through the source while it ran. Later rounds took 15 to 18 seconds.

**`start` needs it.** The console refuses `start` until the latest `stage` has finished without a failure, and refuses it with nothing staged: "stage shop.example.com first, with carlos move offline stage --host shop.example.com --to uk. nothing went offline". `run` and `move.sh` both stage first, so this only shows when you run the doors by hand. Each `stage` checks what would otherwise stop the move with the instance already offline: an old staged copy in either region (2.6), and a backup that can't be restored (15.1). A failed stage exits 4, the instance keeps serving, and `status` has the reason.

**Run it until it has caught up.**

```bash
L "stage 1" "bash $W/stage.sh"
L "stage 2" "bash $W/stage.sh"
```

`stage.sh` logs `ABOUT TO RUN stage`, runs the door (it waits for the round to finish), then prints `status`, the record's `move` and the stager's report. Caught up means `status` says "Staged n of n objects" with the two numbers equal, and the stager report's `round_bytes` is small (a few KB). The first round of a large replica can end at "Staged 237 of 240" because Litestream compacts while it copies; the next round closes the gap.

Where to read what a round did: the stager report `control/offline-moves/<host>/<move-id>/stager/<box>.json` (`round_objects`, `round_bytes`, `staged_objects`, `replica_objects`) and the source journal line "staged round: N object(s) changed, B bytes copied; n of m objects staged". `status` shows only the totals. `round_objects` counts removals too: a round that copies 2 KB can report 124 objects changed when stale compacted objects are dropped from the staged prefix.

**Run it once more right before `start`,** and wait for it to end. Litestream writes a new object about every 10 seconds while the instance takes writes, and whatever is new at `start` is copied by the seal while the instance is offline. `move.sh` does this final stage itself, about 25 seconds before `start`. On the flagship the seal then copied 0 to 2 objects.

While a move is staged:

- the instance serves as normal;
- it refuses `carlos run` and deletion;
- no other instance in the deployment can stage or move offline;
- `abort` removes the staged copy and ends the move with the instance never offline. Nothing was sealed, so nothing is kept. `abort` and the `finish` after it both exit 3, the normal "aborted" code, with "The staged copy of shop.example.com is removed." and "shop.example.com is back in ie and serving. Nothing was lost." Between the two, while the move is still reverting, `status` prints "Nothing moved. The stage of shop.example.com was abandoned, and shop.example.com kept serving in ie." and lists no items. After `finish` it says the move is aborted. A CLI older than the #339 fix prints, before `finish`, "Moving shop.example.com from ie to uk. Moving shop.example.com back to ie." and a list of items "waiting" instead; ignore that, the abort's own lines are the record.

---

## 5. The offline doors

**Go (Paul): this instance is offline from `start` until it first answers on the target.**

There are two ways through the doors. `carlos move offline run` (5.1) is the default from the release that carries it, on both the console and the `carlos` you run on DOCS-T1. `move.sh` (5.2) is the fallback.

### 5.1 With `carlos move offline run` (the default)

`run` is a loop over the same doors: it reads `status`, does at most one thing, and reads again every 2 seconds. It holds no state of its own. The console's record is the only truth, so a lost terminal costs nothing that `status` cannot tell you.

**Run it under tmux on DOCS-T1** (Paul's decision 4 on #1005, 2026-11-15). Until the console can carry a move itself (the plan's slice 2), a machine that dies mid-move leaves the instance wherever it was, offline included, until someone reads `status`. tmux on DOCS-T1 keeps `run` alive when your own machine, terminal or SSH session goes away.

```bash
tmux new -s "move-$H"            # later: tmux attach -t "move-$H"
source "$W/env.sh"
```

**Stage by hand first, then hand the move to `run`.** Stage until it has caught up (section 4), then take the baseline on the source just before, as `move.sh` does:

```bash
src "set -- $H; $(cat "$W/facts.box.sh")" | tee -a "$LOG"
src "set -- $H $ROWS_ARGS; $(cat "$W/rows.box.sh")" | tee -a "$LOG"
ID=$(MV status | awk '$1 == "move" { sub(",", "", $2); print $2 }'); echo "move $ID"
note "run: resume $ID, stop at open for section 7"
MV run "--resume $ID --no-finish --probe-path $PROBE_PATH --log $LOG"; echo "run exit $?" | tee -a "$LOG"
```

`--resume` is how `run` takes over a move it did not stage: without it, `run` refuses a host that already has a move. It runs one more stage round first, because it did not watch the last one finish, and that round is the final stage right before `start` (section 4). Then it runs `start`, `seal`, `flip` and `open`, and requests `https://$H$PROBE_PATH` through DNS until the first 2xx. `--no-finish` stops it there with exit 0, so section 7 runs before `finish` (section 8), as it does with `move.sh`. Plain `run --to $TO` with no hand staging also works, but its baseline is then minutes older than `start`.

`--log` appends each line to the move log as it is written, and each step's line is written before its door is posted, so rule 2 of section 1 holds without `ABOUT TO RUN` lines. The two times to read for section 6 are the `start` line and the `check ... answered 200` line.

**The SSM gate is gone.** `run` does not compare target facts with the baseline before `open`. The landing now checks the env, files, config, timers and staged database against the seal, and `open` refuses until all of it passes (plan section 3). The baseline is still taken, for section 7's checks after `open`.

**What it decides on its own.**

- Before `open`, a failed box, a step over its budget or the first Ctrl-C posts `abort`, follows the move back, posts `finish` and exits 3. Check the source as in section 11.
- The budgets were never close in the rehearsal of 2026-12-26 (stop 39 s, seal 39 s, landing 16 s, open 11 s, 105 s in all), but that instance held only 5 MB. They are: stop 3 min, seal 10 min, landing 5 min, from landed to open 2 min, and 15 min offline in all (`--max-offline`). They run on this process's clock from when it first saw the state, so a resumed `run` starts them again. Read the `offline` row of `status` for the time already spent.
- A step the console reports ready is posted even when it is over budget, so a slow console never aborts a healthy move.
- Without `--no-finish`, it posts `finish` by itself after the first 2xx. Nobody compares the timers with the baseline first (section 7), and the `timers` item reads OK even on a box whose registry was put back from before the landing. The rule in section 0 is what makes that acceptable. If you can't be sure nobody broke it, use `--no-finish`.
- After `open` it never aborts. If no 2xx arrives within 2 minutes, it stops with exit 4 and says to run `finish`. On the releases before slice 1 the first wake took most of a minute at 1.6 to 3.7 GB (end of 5.2), and nobody has timed a large one since, so be ready for this: keep probing through the target as `move.sh` does, then section 7, then `finish`.
- A second Ctrl-C stops watching and leaves the move running. After `open`, Ctrl-C only stops watching.
- If someone runs `abort` from another terminal, `run` follows the move back and exits 3.

Lines that read like trouble and are not: `no answer, checking where the move stands` (a door's reply was lost; `run` reads `status` and never posts the same door blind), and `no change for 30 s, woke the boxes` (it asked the console to wake the boxes; the `nudge` door bumps the serial and leaves the record alone).

**Exit codes**, as for every `carlos move` verb: `0` open (with `--no-finish`) or finished, `3` moved back, `4` stopped for you to decide, `5` refused before anything was written (by the console at the first status read or the first stage, `--resume` included, or by `carlos` itself: run as root, or with no console). For a refused `--resume` that is only true of this run: the move it was asked to take over can be at any step, offline included, so run `MV status` before anything else, `1` the console could not be reached, refused a status read for good once the move was under way (a revoked token, a host it does not know: read `status`), or the log could not be opened.

**After a dead terminal or a lost session:**

1. `tmux attach -t "move-$H"`. If `run` is still going, leave it alone.
2. If it is gone, run `MV status` before anything else (section 1, rule 3).
3. Then one of:
   - `MV run "--resume <move-id> --no-finish --probe-path $PROBE_PATH --log $LOG"` to carry on from wherever the record is;
   - before `open`, `MV abort` then `MV finish` to go back (section 11);
   - the hand verbs one at a time (5.2's list says what each does).

**Fall back to 5.2 when:**

- the console or the `carlos` on DOCS-T1 predates `run` (it needs the doors that check the move id and the `nudge` door, from the same release);
- you want the target facts compared with the baseline before `open`, for example on a new pair of regions or the first move of a new release;
- `run` stopped with exit 4 and `status` shows a state you would rather step through one door at a time.

### 5.2 By hand with `move.sh`

```bash
L "move" "bash $W/move.sh 1200"
```

What `move.sh` does, in order (Appendix A has the script):

1. **Final stage**, as in section 4. If it fails, the script stops there with nothing offline.
2. **Baseline** on the source: `facts`, kept for the gate, and the row fingerprint with `ROWS_ARGS`. If the baseline is incomplete it stops with nothing offline.
3. **T0**, then the doors back to back, each preceded by an `ABOUT TO RUN` line:
   - `start --to uk` takes the instance offline and waits until every box in the source region confirms it stopped it;
   - `seal` copies whatever is newer than the last stage and checks the copy;
   - the source slice's process count (it should be 0);
   - `flip` stops the instance in the source region for good and lands it on the target;
   - **the gate**: `facts` on the target must show the row `landing` in `uk` at `/data/<host>.db` (flat), and the same env file sha and instance key digest, the same `config.env` sha, the same files count and digest, in a directory that is there, and the same timer names as the baseline;
   - `open` serves it from the target.
4. **The probe**: requests `$PROBE_PATH` through the target every 2 seconds until the first 2xx, prints the offline seconds since T0, then checks the host through the source box and through DNS, and prints `status`.

**Judge each door by its exit code, never by its text.** From `docs/site/cli.md`: `0` done, `3` rolled back or aborted, `4` needs an operator (stuck, waiting for a box, or the landing failed an item), `5` refused, `1` the console could not be reached. Several successful doors print lines that read like trouble:

- `start` prints "Waiting for <box> in ie to confirm it has stopped shop.example.com." before it succeeds;
- `open` starts with "this move is offline-open. run carlos move offline status ... to see what it waits for", then "Waiting for <box> to clean up", and exits 0;
- after `open`, `status` may say "Its report is not current" for every box. From `open` on, no door reads those reports.

The one wait the script retries is "the report from <box> is not current" (exit 5, MV-O178): it tries again every 15 seconds, up to 8 times. It is never a process.

**Before `open`, any other failure aborts.** If `seal`, `flip` or the gate fails, `move.sh` logs `STOP`, runs `abort` (expect exit 3) and `finish` (expect exit 3, "Nothing was lost"), prints `status` and stops. If `start` itself fails, it stops and leaves the decision to you: read `status`, and if a move is in flight, abort it the same way. If `open` fails, it stops without aborting; read `status` (section 11).

**What it looked like** on the flagship on v0.28.7, staged (UTC seconds, all exit 0). With slice 1 the restore happens during `flip` and the promotion during `open`, so expect those two to take longer and the first 2xx to come sooner after `open`:

| Step | 1.6 GB replica, 305 objects | 3.7 GB replica, 270 objects |
|---|---|---|
| final stage | 15.8 | 18.5 |
| start | 23.0 | 23.3 |
| seal | 28.4 (copied 2 objects, 487 bytes) | 30.6 (copied 0) |
| flip | 44.2 | 57.7 |
| gate (two SSM reads) | about 2 | about 3 |
| open | 7.3 | 15.9 |
| open returned to first 2xx through the target | 40.2 | 57.0 |
| of which: promoting the staged objects into the live replica and restoring | 29 | 52 |
| **offline, client-measured** | **147.6** | **190.4** |
| console's `offline_s` | 99.9 | 117.2 |

**With slice 1**, on the flagship on v0.71.1, 2026-12-26 (seconds, small instances):

| Step | `move.sh`, 45 MB, 18 objects | `run`, 5 MB, 118 objects |
|---|---|---|
| final stage | 8.2 | 30 |
| start | 29.4 | 39 |
| seal | 41.0 | 39 |
| flip | 22.6 | 16 |
| gate | 2.5 | none |
| open | 13.4 | 11, to the first 2xx |
| open returned to first 2xx | 3.5 | |
| **offline, client-measured from `start`** | **114.7** | **105** |
| no good answer through DNS | 91 | 72 |
| console's `offline_s` | 97.7 | 104.8 |

The first wake is now quick: 1.3 s, 5 ms of it the restore. `start` and `seal` take 70 to 78 seconds together even for a few MB, and most of that is the source box getting round to the step: it took 22 seconds to hold the row after `start`, and 37 seconds to begin the seal, which then took about 1 second. The instance keeps answering until the box holds it, so visitors see less time offline than the client measures from `start`. No large instance has been moved with slice 1 yet.

Before slice 1: **about 2.5 to 3 minutes offline at 1.6 to 3.7 GB.** Without `stage` (v0.28.6), the seal of the same 1.6 GB replica took about 6 minutes on its own, and a 27 MB instance with 288 replica objects was offline 164 seconds. On dev, an instance of under a megabyte is offline 30 to 40 seconds.

**What the target does, and when.** During `flip` it restores the staged copy once, checks it, and keeps the checked database aside. During `open` it copies the staged replica to the instance's own place, `instances/<host>/` in its bucket, writes down that it did (`control/offline-moves/<host>/<move-id>/promoted.json`), puts the checked database in place and only then lets the instance start. So the first wake finds its database on the disk. Before slice 1, that wake did the copy and the restore itself, 30 to 50 seconds at 1.6 to 3.7 GB after `open` had returned. The work still sits inside the offline window.

**After `open`, don't abort** if the target is slow to answer (abort is refused after `open` anyway). A wake that takes longer than 30 seconds answers 503, and the probe's 10 second requests time out (`000`). For the first 10 to 15 seconds after `open` the target may also answer 404, because it does not route the host until the row is ready. Requests that reach a source-region edge can 404 for up to about 20 seconds after the target first serves, until the target's published host list reaches that edge.

---

## 6. Measuring the downtime

Report the offline time measured from the client: T0 (logged just before `start`) to the first 2xx through the target. `move.sh` prints it as "FIRST 2xx through the target at <time>: offline <n> s since start".

Do not report the console's figure after a hand-run move. `last_move.offline_s` on the record, and the "It was offline for N seconds" that `finish` prints, end at `open` when you run `finish` by hand or with `move.sh`, so they leave out the first wake. On 2026-10-21, before slice 1, they read 42 to 73 seconds low (99.9 against 147.6, 117.2 against 190.4, 122.5 against 164.1). From slice 1 on, `run` tells the console when its own check first got a 2xx, and both figures run to that. With `run --no-finish` and a separate `finish`, they still end at `open`. In the rehearsal of 2026-12-26 they agreed for `run` without `--no-finish`: 104.8 against 105 from the log. After `move.sh` the console's figure was still 17 seconds low (97.7 against 114.7), so report your own there.

Two more numbers worth recording for each move:

- **What each stage round copied**: from the stager report and journal (section 4).
- **What the seal copied**, which no output reports: list the object versions written into the move's staged replica during the seal window. Take the window from the `seal` line in the log (seconds are enough):

  ```bash
  bash "$W/sealcount.sh" <move-id> 2026-10-21T15:34:38 2026-10-21T15:35:06
  ```

  The versions outlive `finish` by 7 days, so do this within the week.

---

## 7. Verification

Run these after the probe has had its first 2xx, before `finish`. Every item must pass. The first block only reads:

```bash
tgt "set -- $H; $(cat "$W/facts.box.sh")"
tgt "set -- $H $ROWS_ARGS; $(cat "$W/rows.box.sh")"
tgt "set -- $H; $(cat "$W/check.box.sh")"
tgt "journalctl -u carlos-edge --since '-15 min' --no-pager | grep -F $H | grep -v 'replica sync' | grep -i -E 'landed|opened|promot|restor|layout|woke|config|refused|extracted' | tail -15"
```

The second block makes the requests, and a request can wake the instance. So it runs `facts` again, and sends nothing unless the answer is that there is one database, at the path in the row:

```bash
if one_db; then
  for ip in "$TGT_IP" "$SRC_IP"; do curl -sS -m 30 -o /dev/null -w "$ip %{http_code} %{time_total}s\n" --resolve "$H:443:$ip" "https://$H$PROBE_PATH"; done
  curl -sS -m 30 -o /dev/null -w "DNS %{http_code}\n" "https://$H$PROBE_PATH"
else echo "STOP: no request was sent. Go to 15.7"; fi
```

`facts`, the fingerprint and the check of the database all take the database's path from the row on the box, and each prints it. That is the file the instance uses. They stop if the row names a path that is neither of the host's two. `facts` also has to say `one database, at the path in the row: yes`. If it says `NO` after `open`, make no more requests and go to 15.7. (Before `open`, `NO` is what the target says, because the database isn't in place yet.)

| Check | Pass |
|---|---|
| The row on the target | `ready`, region `uk`, layout `flat` with `/data/<host>.db`. It is `nested`, with the path in the instance's own directory, after the nesting stop (section 9), or if the box made the row again after `open` and nests its instances (15.2). No `db NOT IN THE ROW` line in either case |
| Env file and instance key | the same sha and key digest as the baseline |
| `config.env` | the same sha and names; it was written at landing, before the first request (the journal's "config updated" comes before "opened") |
| Files | the same file count and digest, and the target's line names a directory, never `none`. For an instance with no files, the source may show `none` or an empty directory |
| Rows | the per-table digests up to the recorded rowids are identical to the source's just before `start`. Table count, total rows and the counts digest also match if the app has written nothing since it woke; if it has, they grow, and only the digests have to match |
| Database | `quick_check ok`, for the path in the row |
| Timers | the same timer names on the target as in the baseline. Compare them before `finish` even if `status` says `timers` is OK: a target box whose registry went back to before the landing opens the instance without its timers, and still reports every item OK. `run` without `--no-finish` finishes without this comparison, and relies on the rule in section 0. If names are missing, don't run `finish`: go to 15.7. (A box that lost its disk and its registry loses them too. For that, see the end of 15.2.) Also a schedule tick in its journal or the app's own tick rows after `open`; `carlos schedule ls` shows the instance on the target box. Ticks due while the instance was offline were refused ("maintenance fence active") and do not run later; a once-timer that came due during the move fires once at the first wake |
| Serving | 2xx through the target, through the source box (it backhauls to the target) and through DNS, with the expected `x-carlos-version`. If the app has a sign-in, Paul or the customer's contact tries it |

A failed item after `open` is fixed forward on the target (section 11).

---

## 8. finish

**Read `status` first.** `MV status` has to exit 0, name this move's id, say `Open`, show every item `ok` apart from the five below, and list the boxes' reports: sealed as the sealer, parked as the source, stopped as the stager and opened as the target, none failed. No reports at all isn't clean: when the console can't read them, `status` can still exit 0 with the right id. Then don't run `finish`.

Five items always read `unchecked`, because no box reports on them: `store`, `routing`, `source-retire`, `restore-verify` and `receipts`. That is normal.

```bash
MV status; echo "status exit $?"
L "finish" 'echo "ABOUT TO RUN finish $H $(date -u +%FT%T.%3NZ)"; MV finish; echo "finish exit $?"; MV status'
```

**What `finish` deletes.** Until `finish`, everything the move put in the target's bucket stays there, so that a target box that breaks before then can be put right. `finish` deletes all of it: the staged replica and the sealed files, everything under `moves/@offline/<host>/<move-id>/`. It does that only after every source box has cleaned up. If a delete fails, `finish` keeps waiting and the source box tries again on its next pass, while the instance serves throughout. Once `finish` is accepted, the only other copies of the app's files are the ones parked on the source box. So don't run it while section 7 has a failed item, or while `status` shows an item that isn't OK, other than those five.

`finish` waits for the source box to clean up, then prints "Moved. shop.example.com is served from uk. It was offline for N seconds." and exits 0. It took 1.5 to 4 minutes on 2026-10-21 and 1.5 to 3 minutes on 2026-12-26; the instance serves throughout. If it answers that a report "is not current", run it again after 15 seconds. `status` then says "Move <id> of shop.example.com is done."

After `finish`:

```bash
src "set -- $H; $(cat "$W/stray.box.sh")"
src "set -- $H; $(cat "$W/facts.box.sh")"
echo "source lock: $(aws --profile "$PROFILE" s3 cp --quiet "s3://$SRCDATA/instances/$H/lock.json" - | jq -c .)"
echo "target lock: $(aws --profile "$PROFILE" s3 cp --quiet "s3://$TGTDATA/instances/$H/lock.json" - | jq -c .)"
aws --profile "$PROFILE" s3 cp --quiet "s3://$DEPB/apps/$ACCT/$APP/instances/$H.json" - | jq -c '{region, move, last_move}'
for p in "moves/$H" "moves/@offline/$H"; do echo "target $p/ current: $(aws --profile "$PROFILE" s3 ls --recursive "s3://$TGTDATA/$p/" | wc -l)"; done
carlos status --layout --console "$C" | grep -F "$H"
tgt "set -- $H; $(cat "$W/facts.box.sh")"
tgt "set -- $H; $(cat "$W/check.box.sh")"
```

Pass:

- the source's `/data/.instances/<host>/` is empty (no stray env file);
- the source has no row and no timers for the host (the timer and the old layout row can outlast `finish` by a minute or so; look again before you worry), and its journal says "removed retired instance route" and then "tombstone lifted";
- parked on the source, under `/data/.offline-moves/<host>/<move-id>/`: `sealer/`, `source/instance/` (the old nested directory, database included) and, if there was one, `source/<host>/` (the legacy flat directory). The tool never deletes these. Add them to the record for the claim census;
- left in place on the source by design: `/data/instances/<host>` and `/data/.instances/<host>` (empty), `/opt/carlos/live/<host>` (root-owned link) and `/data/programs/<host>.json` (root-owned, see section 12). `status` lists each with "left ... in place";
- the source `lock.json` reads `owner moved:<move-id>` with `expires_at 1970-01-01T00:00:00Z`. That expired object is the normal end state, not an abandoned move. Before `finish` it carries a 7-day expiry, renewed on each moves pass;
- the target lock is the target box's own lease;
- the record: `region uk`, `move null`, `last_move` outcome `done`;
- 0 current objects under the target's `moves/<host>/`, and none under `moves/@offline/<host>/<move-id>/` (`finish` deleted them; versions and delete markers remain). Only an earlier aborted move of the same host can have files under `moves/@offline/<host>/`, under its own id (15.5);
- the layout row is on the target box, `flat`, or `nested` if section 7 found it nested. `facts` and `check.box.sh` on the target still pass.

---

## 9. The nesting stop, about an hour after open

After `open` the instance runs flat on the target. The layout pass nests it when it is asleep, or, if it stays awake, stops it once the 1-hour grace is up and nests it. The target journal says so right after `open`: "layout: deferred until asleep -> shop.example.com (awake (stopped for the move in 1h0m0s unless it sleeps first))". An instance with a schedule shorter than its idle window never sleeps, so expect the stop. Tell the customer's contact there may be a stop of a few seconds about an hour after the move.

About 65 minutes after `open`:

```bash
tgt "journalctl -u carlos-edge --since '-80 min' --no-pager | grep -F $H | grep -E 'layout' | tail -8"
carlos status --layout --console "$C" | grep -E "$H|WARNING"
carlos logs --app "$APP" --account "$ACCT" --console "$C" --since 90m | grep -E 'instance (stopping|exited|woke)' | tail -5
tgt "set -- $H $ROWS_ARGS; $(cat "$W/rows.box.sh")"
if one_db; then curl -sS -m 30 -o /dev/null -w "target after nesting: %{http_code}\n" --resolve "$H:443:$TGT_IP" "https://$H$PROBE_PATH"
else echo "STOP: no request was sent. Go to 15.7"; fi
```

Pass: the journal's "awake past its 1h0m0s grace -> stopping it for the move" and "migrated"; `status --layout` shows the host `nested` with "migrated at <time>: moved with it"; the digests unchanged; a 2xx. Measured stops: about 2 seconds on the flagship on 2026-12-26 for a 45 MB instance (366 of 366 requests answered, the slowest in 1.6 s), about 2 seconds on dev (the wake took 0.9 s), 24 seconds in the harness. The stop for a large flagship instance was not timed.

Then check the instance's custom domains and aliases, if it has any: amadan #338 found an alias row that kept the flat socket after nesting and answered 502.

Do not move the next instance until this stop is done, so two instances are never nested at once on the target.

---

## 10. Replica cleanup

A finished move leaves the source region's whole replica in the source data bucket, and the parked local Litestream directory on the source box. For a large instance that is several GB in the source region until someone removes it. Remove both, per instance, once it has passed section 7 and `finish`, and only then.

You no longer have anything to remove in the **target's** bucket: `finish` deletes the move's own copies (section 8). What it leaves, and this section removes, is all in the source region: the old replica at `instances/<host>/` and the parked Litestream directory. Do it before the instance is ever moved back there. Until the old replica is gone, a console that can read the region's bucket refuses the return with "shop.example.com already has data in ...".

**Go (Paul): deletes the source region's replica of one moved instance.**

```bash
L "cleanup" "bash $W/cleanup.sh <move-id> /data/.offline-moves/$H/<move-id>/source/instance <open time, e.g. 2026-10-21T15:36:02+00:00>"
```

`cleanup.sh` (Appendix A):

1. reads the instance's record and refuses unless the move you name is the last one and is done: `move` is null, `last_move` has that id and the outcome `done`, and the record's region isn't the source's. A record it can't read is a refusal too. This is what tells a finished move from an aborted one. After an abort the source's `lock.json` looks the same until the instance next wakes, and the source's replica is the live one;
2. refuses unless the source `lock.json` is the lifted tombstone (`moved:<id>`, expiring in 1970), so a move still in flight is never touched;
3. lists the current objects under `instances/<host>/` in the source data bucket and refuses if any of them, other than `lock.json`, was written after the open time you give it. A write after `open` would mean something still writes there;
4. removes the parked local replica `.../source/instance/.activator-<host>.db-litestream/ltx` on the source box, by exact path (a few hundred KB);
5. deletes every object under `instances/<host>/` **by exact key, keeping `lock.json`** (the lifted tombstone stays as the record), and logs each key with the version id it removed and its size.

`FROM` and `HOME_REGION` in `env.sh` have to be right for this pair of regions: the record leaves its region out when the instance lives in the home region.

The data buckets are **versioned, and noncurrent versions expire 7 days after they are replaced** (platform #336). A delete only adds a delete marker; the bytes stay as noncurrent versions for 7 days, are billed until then, and can be brought back from the logged version id within that window. The parked database, env and `config.env` under `source/instance/` stay too.

If it stops, leave the replica alone and find out why. Don't delete by hand what the script refused.

On 2026-10-21 this removed 290 objects (72 MB) for the 27 MB instance, 305 objects (1.58 GB) for the 1.6 GB instance and 270 objects (3.66 GB) for the 3.7 GB instance, about 4 minutes each.

---

## 11. Rollback

**Before `open`: abort.** At any doubt, a failed item, a target missing `config.env`, or a door that refuses for a real reason. `move.sh` does it on its own for `seal`, `flip` and the gate. By hand:

```bash
echo "ABOUT TO RUN abort $H $(date -u +%FT%T.%3NZ)"; MV abort; echo "abort exit $?"
echo "ABOUT TO RUN finish $H $(date -u +%FT%T.%3NZ)"; MV finish; echo "finish exit $?"
```

Both exit 3. `abort` prints "Moving shop.example.com back to ie." then "Every box has put shop.example.com back in ie."; `finish` prints "shop.example.com is back in ie and serving. Nothing was lost." `finish` waits while a target box that is up is still cleaning up, and prints "Waiting for uk-box to clean up shop.example.com." The source's database was never removed, so nothing is lost while the source box still has its disk. If it doesn't, see 15.5. It took 25 seconds for the abort and under a second for the finish on the flagship, and the instance answered 2xx on the source 2 seconds later.

If the target box was down, or no longer in the fleet, `finish` does not wait for it. It prints one line for each path the box may still hold: "uk-box may still hold /data/shop.example.com from move mv_...: the box did not confirm the abort, so check it by hand." `carlos move offline status` prints the same lines until the next move of the instance ends. When the box is back, look at each path. If the instance was moved again since, compare the move id first. The instance is not served from that box, so what is there is a copy of the source's. If the box's disk was destroyed there is nothing to do.

Check after an abort:

- `facts` and the row fingerprint on the source equal the baseline, and `quick_check ok`;
- the source row is `ready` and nested; the source lease is the source box's own, at `generation 2`;
- the source journal shows "wake fence lifted" and "tombstone lifted on abort";
- the target has no row and no timers, and parked what it had extracted under `/data/.offline-moves/<host>/<move-id>/target/`. Leave it: it does not block a retry;
- the target bucket has 0 current objects under `instances/<host>/` and `moves/<host>/`, and none under `moves/@offline/<host>/<move-id>/replica/`. If the move got as far as `seal`, the sealed files are still under `moves/@offline/<host>/<move-id>/`: `env-report.json`, `files.json`, `files.sealed` and `timers.json`. An abort always leaves them. Leave them there, whatever these checks say (15.5);
- the record has no region, `move null`, `last_move` outcome `aborted`;
- 2xx through the source box, through the target box (backhaul) and through DNS.

A retry is a new move, staged from scratch, after section 3 passes again.

**After `open`: there is no move back.** `abort` is refused once the move is open (MV-O27), the target holds the only live copy and may already have taken writes. Fix forward on the target. Most problems after `open` (an app that cannot boot there, a certificate, reaching its store from the new region) show up in the first minute of section 7. A move back is a new offline move in the other direction, with its own approval. Don't treat it as a rollback.

**Moving back.** Nobody has done this on a real box. Slice 1's tests move an instance there and back on two test boxes, with an aborted return in between: the second return ends with every row, and the old copy in the first region never comes back. The console and the boxes still refuse a return until these are done:

- the box the instance is on now may write to `moves/` in the first region's bucket (2.4 with source and target swapped). Today's grants go one way, so this is an infra change with its own approval;
- section 10 is done for the first move, so the first region's `instances/<host>/` holds nothing but `lock.json`;
- there is no old staged copy in either bucket (2.6);
- the first region's box no longer has its live link for the host. A move leaves that link in place, and `stage` and `start` refuse it even when it names the right build (3.3);
- the first region's box passes the rest of 3.3. The empty directories, `/data/programs/<host>.json` and the parked `<move-id>/source/` and `<move-id>/sealer/` that the first move left are expected.

---

## 12. Known gaps

- **amadan #339: stale live links and app directories.** Before the release carrying the fix, a stale root-owned `/opt/carlos/live/<host>` on the target fails `flip` (exit 4, the `release` item, MV-O177) only after `start`; section 3.3 is the workaround. With the fix, `stage` and `start` refuse it before anything goes offline, but there is still no supported way to clear a stale link (root by hand, section 3.3). App directories beside the files directory still fail `seal` (exit 4) only after `start`, and the move cannot carry them, empty ones included; section 3.2 is the only check. No output says how many objects the seal copied (section 6 has the count).
- **amadan #338: an alias row can keep the flat socket after nesting** and answer 502. Check an instance's aliases after the nesting stop (section 9).
- **The source keeps root-owned files.** `/data/programs/<host>.json` (root, 0644, in a root-owned directory) cannot be parked by the agent, which runs as `carlos`; `status` says "left /data/programs/<host>.json in place: cannot be renamed: ... permission denied". The root-owned `/opt/carlos/live/<host>` link stays too, by design. Both are listed for the claim census, and both are the kind of leftover that section 3.3 catches if that box is ever a move target.
- **The console's offline figure can leave out the first wake** (section 6). From slice 1 on it runs to the first good answer when `run` finishes the move. It still ends at `open` when you run `finish` by hand or with `move.sh`, after `run --no-finish`, with an older CLI, and when the first 2xx that `run` got came from another host after a redirect, or carried an `Age` header. An edge puts `Age` on every page and asset it answers from its cache, and it is still there when another edge passes the answer on. An app that sends its own `Age` looks the same. An edge's shared response cache marks nothing, so an answer from it still ends the pause, too early.
- **One offline-move lock per deployment.** A staged or moving instance blocks every other one.
- **The source region keeps the replica** until the cleanup in section 10, and the parked database and directories indefinitely.
- **An aborted move keeps the sealed files, and nothing expires them.** They stay in the target's bucket until the clean-up of slice 4 of quick moves, and nobody removes them by hand before that (15.5).
- **No tool opens the sealed files of a move** (15.5).
- **A target box that was down during an abort can keep a whole copy of the database.** The move can finish going back without that box, and the box then never hears that it has to clean up. What it keeps is `<data>/.offline-moves/<host>/<move-id>/verify/`, with the restored database in it as `restored.db`, or as `restored.db.partial` if the restore was cut short. It is one of these if the record has no move with that id in flight: `MV status` shows another move or none. No step reads it after its move has ended, so it only takes up disk, as much as the database for each such abort. Count it when you check the free space in 3.3. Slice 4 is meant to clean it up. Until then leave it where it is.
- **A landing that fails sends no page.** The reason is in `status` and in the target box's log.
- **A new nested instance can start a few seconds before its `config.env`** (seen on dev on v0.28.6: about 12 seconds, then a config-change restart). That is the instance-create path, not the move: the move writes `config.env` at landing, before the first request.

---

## 13. Rehearsing

Rehearse each new release's move path with a throwaway app before you move a customer's instance with it.

**Dev can't host it today.** Its console has region HA on for Ireland, the moves refuse a region with HA on, and dev has no second pair of ordinary regions. So the rehearsal runs on the flagship, Ireland to the UK, with a throwaway app in the ops account. It needs Paul's go and the flagship window lock on #421, because it takes the deployment's one offline-move lock. Dev becomes possible again with another ordinary region there, or once moves work with region HA (#2161).

The app needs settings (one with spaces and an equals sign in it, and store-shaped ones), one secret, a schedule `every-minute --every 1m --path /tick`, some files, and at least one instance with tens of MB of data. Each scenario uses a fresh instance, created with `carlos instances create`. Have `/` write a row and answer 2xx, so your probes also count confirmed writes. `carlos env set` refuses a value with quotes in it. Pass `--account <sqid>`.

Scenarios worth running:

1. **A move with stage**: two stage rounds with writes between them, then `move.sh`. Expect about 2 minutes offline on the flagship (5.2).
2. **Abort from staging**: stage, then `abort` and `finish` (both exit 3); the instance never goes offline and the same process keeps serving.
3. **Abort after flip**, before open: about 85 seconds without an answer on the flagship, nothing lost.
4. **The nesting stop** an hour after the first move's `open`.
5. **`carlos move offline run`** on the instance of scenario 2, after the first instance's nesting stop. It also shows that a retry after an abort works.
6. **Look at the buckets as you go**: the staged copy under `moves/@offline/<host>/<move-id>/replica/`, nothing there after `finish`, and the four sealed files after scenario 3. Leave those where they are (15.5).

Afterwards: the replica cleanup of section 10 for the moved ones, then `carlos instances delete` each rehearsal host (the route retires on the next pass; parked data stays). In that order, because the cleanup reads the instance's record. Record what is left on each box and in each bucket.

---

## 14. Telling the customer

A draft for Paul to edit and send, one per instance, at least a day ahead:

> We will move `<host>` to our UK region on `<date>` at `<time>` UTC. It will be offline for about 3 minutes, and we have booked 15 minutes for it. Your data moves with it, and if anything looks wrong before we reopen it, we put everything back as it was. Scheduled jobs that fall due while it is offline will not run. About an hour later it may pause again for a few seconds while we finish settling it in.

Tell the customer's contact when each move starts and when it is done.

---

## 15. When a move refuses or stops

`status` shows the reason a stage, a seal, a landing or an open is waiting or has failed. The box's log says more. Read it on the box the report names:

```bash
src "journalctl -u carlos-edge --since '-30 min' --no-pager | grep -F 'moves: $H' | tail -20"     # or tgt
```

| What you see | Where to go |
|---|---|
| "the backup of ... cannot be restored as it is, so it cannot be moved" | 15.1 |
| "... already holds a staged copy of ... from another move", or "... has a staged copy in its own region from an earlier move" | 2.6 |
| "stage ... first, with carlos move offline stage" | section 4 |
| "this box did not open the move. it may have been rebuilt since the landing" | 15.2 |
| item `warm-cache`, "a path the target held for the host is still there", after `open` | 15.3 |
| item `row`, "the row's paths are nested, and an offline move lands flat rows only" | this can't end by itself. The box had a nested row for the host, usually from a registry that went back in time, and holds it because the move hasn't filled the target's location yet. The landing takes flat rows only. The instance is down. Go to 15.7 |
| item `db`, "the staged replica could not be verified this pass", after `open` | 15.4, if the log says "the promoted record is not of this box's location". If it doesn't, the box couldn't read the bucket, and it tries again by itself |
| the log says "the promoted record is not of this box's location", or "this box's own bucket" | 15.4 |
| `facts` on the target says `one database, at the path in the row: NO` after `open` | 15.7 |
| the target's bucket or prefix was changed, its registry was put back, or the route was added, changed or removed by hand, whatever `status` says | 15.7 |
| a page "... went back without its files" | 15.5 |
| an import into the hostname is refused after an aborted move | 15.5 |
| "the target region already has region HA data for this instance" | 15.6 |
| "still holds a live link", or "the target box still holds an older build of this instance" | 3.3 |

Below, `<data>` is the box's data directory, `/data` on every box so far.

### 15.1 The backup can't be restored

"the backup of shop.example.com cannot be restored as it is, so it cannot be moved. see the offline move runbook"

The move read the list of the instance's backup files and saw that no restore could use them. From `stage`, the instance is still serving. From `seal`, it is offline: abort now (section 11), then repair. Either way this is worth fixing whether or not you move the instance, because it means the instance has no usable latest backup.

The source box's log names the cause:

```bash
src "journalctl -u carlos-edge --since '-30 min' --no-pager | grep -F '$H' | grep 'does not restore'"
```

```
moves: shop.example.com: offline move mv_...: the replica at <bucket>/instances/shop.example.com/ does not restore: <cause>
```

**First, see that there is one database.** Run `facts` on the source box. It has to say `one database, at the path in the row: yes`. If it says `NO`, don't wake or restart the instance, don't move or delete anything, and tell Paul what it printed. A wake uses the file at the row's path. If there is none, it restores from the backup that you are here to repair, and a newer database at the instance's other path is left behind.

**Then keep a copy of the live database.** Until the backup is whole again, the file on the box is the only good copy. Don't restart or rebuild the box.

**Go (writes on the source box as root):**

```bash
L "safety copy of the live database" 'src "set -- $H; $(cat "$W/safecopy.box.sh")"'
```

The script (Appendix A) copies the database that the row names. Every run makes a new directory, `/root/<host>-before-repair-<UTC time>/`, and puts the copy in it. If that directory exists, it changes nothing and fails. It prints the path, which `L` puts in the log, and then `quick_check ok` and the number of rows in each table. Without `quick_check ok` there is no good copy yet: find out why, for example a full disk, and run it again.

**Nobody removes a copy, an earlier one included, until the repair is proven ("Check it" below) and a person has looked at what each copy holds.** `quick_check` says that a file is sound, not that it has the newest rows. If the live database was damaged between two runs, the first copy is the good one. After that, remove each copy by its exact path from the log.

**Then put the cause right.** Most of these are cured by a new full snapshot, a file in `instances/<host>/0009/` whose name starts with `0000000000000001-`. An instance that is awake writes one just after 00:00 UTC each day, and one that was asleep then writes it soon after its next wake. Nothing makes one on demand. So leave the instance awake past midnight UTC, or wake it after. Run `facts` again right before you wake it, and wake it only if there is still one database. Then look:

```bash
aws --profile "$PROFILE" s3 ls "s3://$SRCDATA/instances/$H/0009/"
```

| The cause ends with | What it means | What to do |
|---|---|---|
| `a gap between its files` | a file in the middle of the chain is missing, so nothing after it can be reached | wait for the next snapshot. A restore then starts from it, past the gap |
| `no snapshot or first file to restore from`, after a number of LTX files | the chain has no beginning | the same |
| `no snapshot or first file to restore from`, after `v0.3 WAL segments and no v0.3 snapshot` | there are only old-format files, and not a whole set | wake the instance, with the same check first, and wait for a snapshot. The instance then has a backup in the current format, with the old files beside it, so the last row applies: it can't be moved yet |
| `a file is too short to be a backup file` | the file named before it is cut off, and nothing can be read from it | if it is under `generations/`, do as in the last row. Otherwise wait for a newer snapshot that covers it, prove that snapshot, and then remove that one file. All three are below |
| `LTX files and litestream v0.3 files side by side` | files from before the current format are still under `instances/<host>/generations/`, and a restore could pick either set | leave them, and don't move the instance. See below |

**Files under `generations/`: nobody removes them.** They look old, and that proves nothing. If the instance once started empty because its old-format backup wasn't restored, the newer files are a complete backup of the database that started then, and the old files are the only copy of everything before it. Tell Paul, and send him the listing:

```bash
aws --profile "$PROFILE" s3 ls --recursive "s3://$SRCDATA/instances/$H/"
```

The instance goes on serving where it is. It can't be moved until somebody has settled which files hold what.

**One short file: prove the snapshot first.** A restore starts from the newest snapshot and never opens a file that snapshot covers. So once a newer snapshot covers the short file, a restore that works has worked without it.

1. In the listing of `0009/`, find the newest snapshot. Its second number has to be at least as high as the short file's second number, and it can't be the short file itself. If there is none yet, wait. Without it, the short file is still in a restore's way, and removing it would only turn it into a gap.
2. With the short file still there, run the query below under "Check it". It restores the newest backup, checks the database it gets and answers from it. The count has to match the live database, and the transaction it prints has to be at least the snapshot's second number. The file name has that in hexadecimal: `printf '%d\n' 0x<second number>` turns it into the number to compare. If the query fails or either number is off, stop: the snapshot isn't proven.
3. **Go (Paul):** remove the one file.

   ```bash
   L "remove one short backup file" "bash $W/rmshort.sh instances/$H/<level>/<the short file's name>"
   ```

`rmshort.sh` (Appendix A) takes one key. It refuses unless that is an LTX file of this instance, too short to be one, and the newest snapshot is another file that covers it. It can't do step 2 for you. It logs the version id, so the file can be brought back for 7 days.

**Check it.** `carlos db query --app "$APP" --instance "$H" --account "$ACCT" --console "$C" --sql "SELECT count(*) FROM <table>"` restores the latest backup and answers from it. Compare the count with the live database. Then run `stage` again. If the new cause is a different one, work through the table again. If it is files under `generations/`, stop there.

These repairs come from the code, from giving the platform's own check a list of files in each state, and from restoring a small test backup with a short file in it: the restore failed before the snapshot, and worked after it with the short file still there. None has been needed on a real instance yet. If something doesn't look like the table, stop and ask.

### 15.2 The target box lost its disk after `open`

`status` shows the `row` item with "this box did not open the move. it may have been rebuilt since the landing", and `finish` is refused.

**That message alone doesn't prove it.** It says two things: the host's row on the box is ready, and the disk doesn't have the move's mark. A box shows the same when the move has never filled the target's location. Step 4 tells the two apart, and nobody writes the mark before it has passed.

When it is what it looks like, the target box is not the disk that opened the move. The database came back from its replica, with whatever had been replicated when the disk went. The app's files did not: they were only on that disk. **Don't try to get past this by running `finish`**, which deletes the sealed files and lets the source go.

No tool opens the sealed files, so the files come from the source box, which still has them as they were at `seal`. Files the app made on the target after `open` are gone.

**Go (Paul): writes on both boxes as root.**

1. On the source box, find `<data>/.offline-moves/<host>/<move-id>/source/`, or `source/instance/` below it if the instance was nested there. It has `<host>` (the app's files) and `<host>.env`.
2. **See that there is one database, before you copy anything.** Run `facts` on the target box. It has to say `one database, at the path in the row: yes`. That means there is a database at the row's path, and nothing of one at the instance's other path, not even a `-wal` left on its own.

   If it says `NO`, stop. Copy nothing, make no request to the instance, don't restart it, and go to 15.7. That goes for a row whose database file isn't there too. It doesn't prove that the instance was never used on this disk: its newest writes can be in the other place, and a wake would restore an older database at the row's path and go on from that. Nobody moves or deletes what is in the other place.

   With a `yes`, the files go beside that database. Read the `layout` line: `<data>` if it says `flat`, or `<data>/.instances/<name>` if it says `nested`, with the directory name that the line gives. Nobody makes that directory by hand. The box makes it, as its agent's user.
3. Bring the two to an empty directory on the target box, `<from-source>` below, with anything that keeps owners and modes. Bring nothing else, and never the database. Then put them in place without replacing anything (`<there>` is the directory from step 2):

   ```bash
   cp -a -n <from-source>/<host> <from-source>/<host>.env <there>/
   diff -rq --no-dereference <from-source> <there> | grep -v -F "Only in <there>"
   ```

   `-n` leaves every file that is already there as it is. The second command names what is left over, and never prints contents:

   - `Files ... differ`, or `File ... is a ... while file ... is a ...`: the name exists on both sides and isn't the same thing. The target's was kept. Which one is right is for a person who knows the app to decide, file by file. The dates don't tell you;
   - `Only in <from-source>`: that file wasn't copied. Find out why before you go on.

   If it prints nothing, everything is there. If it names anything, send Paul the names, keep `<from-source>`, and don't write the mark in step 5 until each one is settled.

   **Expect `<host>.env` in that list.** An instance that has started on the new disk has an env file already. The box put back its sealed copy if the region's bucket had one, and otherwise made a new file with a new `CARLOS_INSTANCE_KEY`. The copy keeps whichever it is. Run `facts` on the target and compare the key digest with the baseline's. If it is the same, only other values in the file can differ. If it isn't, the app can't read what it encrypted with the old key, and putting the old file back may not be enough: once the box has sealed the new key, it refuses to start the instance with another one. Tell Paul before anybody changes that file.
4. **Prove that the move filled this box's location, and that the database is the move's.** The mark says both, and once it is there the box doesn't ask again. Do this even if the copy went well.

   Read the move's own record of what it filled, and the bucket and prefix the box's agent runs with:

   ```bash
   aws --profile "$PROFILE" s3 cp --quiet "s3://$DEPB/control/offline-moves/$H/<move-id>/promoted.json" - | jq '{op, host, bucket, location}'
   tgt 'P=$(systemctl show -p MainPID --value carlos-edge); tr "\0" "\n" < /proc/$P/environ | grep -E "^CARLOS_HIBERNATE_(BUCKET|PREFIX)="'
   ```

   All four have to be right: `op` is this move's id, `host` is the full hostname, `bucket` is the box's `CARLOS_HIBERNATE_BUCKET`, and `location` is its `CARLOS_HIBERNATE_PREFIX`, a slash and the hostname (only the hostname if the prefix is empty).

   Then look at the database at the path the row uses:

   ```bash
   tgt "set -- $H; $(cat "$W/check.box.sh")"
   tgt "set -- $H $ROWS_ARGS; $(cat "$W/rows.box.sh")"
   ```

   The path is the one from step 2, `quick_check` is `ok`, and the digests up to the recorded rowids are the baseline's.

   **If the record isn't there, can't be read or differs in any of the four, or the database isn't there or doesn't match: stop.** Don't write the mark. Go to 15.7.
5. When step 3 has nothing left to settle and step 4 has passed, tell the move on the target box that this disk now has everything:

   ```bash
   L "write the mark" 'tgt "set -- $H <move-id>; $(cat "$W/mark.box.sh")"'
   ```

   It has to end with `mark: opened`. The script (Appendix A) first makes the check from step 2 again, and writes nothing unless the answer is still `yes`. Then it works as `carlos`, the agent's user. It makes the directories that are missing, from `<data>/.offline-moves` down to the move's `target`, open to that user only. It checks that the agent's user can enter and write each one, and then writes the mark. Don't make them as root: on an empty disk they would all belong to root, and the agent couldn't make the directories of a later move beside them.

   It leaves a directory that is already there as it is, other moves' included, and it never replaces a mark. If it prints `STOP`, change nothing, no owner either. If it also says `one database, at the path in the row: NO`, go to 15.7. Otherwise tell Paul what it said.
6. Compare the owners of the files you copied with the source's.

On its next pass the box reports the move opened. Don't restart the instance. If it has run on this disk, it had its env file before step 3, and step 3 didn't replace it. If not, it reads the file when it first starts. Run section 7 again, with `facts` first and by itself. Go on to the commands that make requests only if it still says `yes`. Then `finish`.

If the box's registry was lost too, timers and settings that were only in the row are not brought back by this. Compare them with the baseline, and if any are missing, send Paul the names before you run `finish`.

**Nobody puts an older copy of the registry back on this box, not even to get the timers back.** The copy can hold the instance's row from before it was let go, and the new disk has no mark that says the instance has been used here. The box then lands the move a second time. It moves the database that the instance has been writing to into `target-before/`, and starts the instance from an older one. Writing the mark afterwards doesn't undo that. If somebody has already put a copy back, go to 15.7.

Two cases next to this one:

- **The disk went before the target had filled the instance's place in the bucket.** The move lands again by itself. Nothing to do.
- **The disk went after `finish` was accepted.** Nothing is shown, and the instance runs without its files. They are still parked on the source box, so copy them as in steps 1 to 3, with the same rule for a name that is on both sides.

### 15.3 A row held again after `open`

The target's report says `failed`, with the item `warm-cache` and "a path the target held for the host is still there". The box's log says "this box opened the move, and its row is held again: nothing is changed here".

The box's registry went back to a time before the instance was let go, usually because a copy of it was restored. The disk may have writes that no other copy has, so the box touches nothing and waits for a person. The instance is down.

The box goes by its own mark, `<data>/.offline-moves/<host>/<move-id>/target/placed`, which holds one word:

- `opened`: the instance was let go on this disk. The box always waits for a person.
- `placed`: everything was put in place, and the instance may have been let go just after. After a crash the box opens the move by itself, and there is nothing to do. It does the same when somebody has put a registry back, and then the timers can be missing while every item reads OK. If there is a database at another of the host's paths, because the box nested the instance after it was let go, it waits as above. The log line is the same, "this box opened the move", although the mark says `placed`.
- **It can't be read, or holds anything else:** the box waits here too, and the log has "read this box's own mark" or "says neither placed nor opened" in place of the line above.

**Go to 15.7, whichever word it is.** Don't get the row going again yourself, with `carlos remove` or any other way. A new row starts without the timers that the old registry didn't have. If it did have them, the scheduler can delete them while the route is gone. A new row can also point at a place that doesn't have the newest database.

The same goes for a row that stays held while the move is finishing, or after it has ended.

### 15.4 The box has another bucket than the move knows

Both come from a change to a box's own bucket or prefix while a move was in flight. Don't edit the records.

- **The target:** the log says "the promoted record is not of this box's location", with both places in the line, and `db` can keep waiting with "the staged replica could not be verified this pass". The box has another data bucket or prefix than the one the move filled.

  The instance can be down, because the box holds the row or doesn't make a missing one ("neither minted nor changed this pass"). It can also be serving. If the disk has the move's mark (15.3), the box doesn't compare the two places, reports the move opened and wakes the instance from the new place if its database file is gone. That can be an older database, or an empty one.

  **Don't put the old bucket or prefix back.** A held row can then land by itself, on top of a database that has newer writes. Go to 15.7.
- **The source:** `finish` or an abort never completes, and the log says the move's objects are recorded in "this box's own bucket; nothing is deleted". The box was given the target's bucket after the move was staged. Put its own bucket back and restart the edge. This is only for the source box.

### 15.5 The files an aborted move keeps

An abort after `seal` always leaves four files in the **target** region's bucket, under `moves/@offline/<host>/<move-id>/`: `files.sealed` is the app's files and env file, encrypted, and `files.json`, `timers.json` and `env-report.json` describe the rest. They are kept because, if the source box turns out to have lost its disk, they are the only copy of the app's files. No wake reads them, and they don't get in the way of another move of the same instance.

Nothing expires them, and while they are there an import into that hostname is refused in the region that holds them.

**Nobody removes them by hand, even when every check in section 11 passes.** The baseline can't prove that the source has everything. It is taken while people still use the app, and the files are sealed after the stop. A file uploaded in between is in the sealed files and not in the baseline, so a source that has lost it still matches the baseline exactly. They stay until slice 4's clean-up, or until there is a tool that compares the source with the seal. The refusal of an import stays with them. If someone needs that import, tell Paul.

There are four of them. An abort during `seal` can leave fewer. Anything under `replica/` means the abort isn't finished: read `status`.

**If you are paged: "shop.example.com went back without its files".**

> The offline move `<move-id>` of shop.example.com was aborted, and `<box>` does not have the files the move sealed. They are kept in the target region's bucket at `moves/@offline/shop.example.com/<move-id>/`. Put them back before the app is used.

The source box is not the disk the files were sealed from. It was rebuilt during the move. The database came back from its replica, with every row from before the stop. The app's files and its env file are not on the box.

**No tool opens the sealed files today.** The page says to put them back, and there is no command that does it. So:

- leave everything under `moves/@offline/<host>/<move-id>/` exactly as it is, and don't move or delete it. It may be the only copy;
- keep the app unused, and tell the customer. The instance can answer, but its files are missing, and it may have a new env file with a new instance key. What people do in it now makes putting the files back harder;
- don't retry the move;
- tell Paul. Opening the files needs a tool that has to be written first.

If the source's own files turn up somewhere else, such as a snapshot of the lost disk or the disk itself, you don't need the sealed ones. On the old disk they are `<host>` (the app's files) and `<host>.env`, in `<data>/.instances/<host>/` for a nested instance or `<data>` for a flat one. First run `facts` on the source box. It has to say `one database, at the path in the row: yes`. If it says `NO`, copy nothing, don't wake or restart the instance, and tell Paul. **Go (Paul):** they go to the same place on the source box as it is now, with their owners and modes. Never copy the database with them. Copy them as in step 3 of 15.2, so that nothing the app has made there since is replaced, and settle each name that differs, the env file included. Run `facts` again, and restart the instance only if it still says `yes`. Compare the files count and digest with the baseline. The kept files stay all the same.

No page doesn't prove the files are there. The box asks one thing, whether this is still the disk it sealed from. Files deleted by hand from that disk are not noticed, and neither is a rebuilt box when the move's seal can't be read. The checks in section 11 are what tell you.

### 15.6 Region HA data at the target

The landing's `db` item says "the target region already has region HA data for this instance. moves do not support that yet". The target's `instances/<host>/` has a `head.json`, so that place belongs to region HA storage, and a move never writes over it.

This shows after `flip`, with the instance offline: abort (section 11). There is nothing to repair for the move. If the instance shouldn't have region HA data there, find out how it got there with `docs/region-ha-runbook.md`, and don't delete it to make room.

### 15.7 Somebody changed the target box during the move

This is for the three changes that section 0 rules out: the target's hibernate bucket or prefix, its registry put back from an older copy, or the instance's route added, changed or removed by hand. Come here too if section 7, 15.2, 15.3 or 15.4 sent you, even if nobody remembers a change. `status` can say that every item is OK.

There may now be two databases, one of them with writes the other doesn't have. Undoing the change can make the box pick the wrong one. So stop the instance, leave everything else as it is, and let Paul decide.

**Until Paul has decided, nobody:**

- runs `finish`, `abort` or `run`. `finish` deletes copies that may be needed;
- puts the bucket, the prefix, the registry or the route back;
- restarts or rebuilds the box or its edge, or moves or deletes a file on it.

**1. Stop `run`, if it is still going.** It can post `finish` or `abort` by itself. Closing its terminal or tmux doesn't stop it, and before `open` a Ctrl-C starts an abort. Find it and kill it:

```bash
pgrep -u "$USER" -a -x carlos | grep 'move offline run'
kill <the pid of the one with this host>
```

**2. Tell Paul now**, before you collect anything. Say which state the move is in. If it isn't `open` yet, the source still has everything, but from `start` on the instance is offline until he decides.

**3. Stop the instance on the target box.** Run `facts` there, whatever state the move is in:

```bash
tgt "set -- $H; $(cat "$W/facts.box.sh")" | tee -a "$LOG"
```

If the move isn't `open` yet and the row isn't `ready`, nothing runs there. Go to step 4. Otherwise read the `layout` line.

**If it says `nested`, or `no row`. Go (Paul): writes on the target box as root.** This was tried only on a test unit away from the platform, never on a box.

```bash
L "stop one instance" 'tgt "set -- $H; $(cat "$W/mask.box.sh")"'
L "processes" 'tgt "set -- $H; $(cat "$W/procs.box.sh")"'
```

With `no row`, run `facts` once more afterwards. If the box has made a flat row, the mask doesn't reach it, and the part about `flat` below applies.

The first one tells systemd to stop everything in the instance's own slice and to refuse any start in it (`systemctl mask --now`). It has to say `masked`, and the second has to count 0 processes. From then on the app can't run or write, and visitors get an error page. Scheduled jobs don't run either.

**The mask stops the app. It doesn't stop the box from changing files:**

- a request still makes the box try to wake the instance. The box takes the instance's lease, and if the database file isn't where the row says, it restores one from wherever its bucket and prefix point now. So a database file that appears after this step isn't necessarily the one people were using;
- a row that the move holds can still land. The box then moves the files it finds into `target-before/`, and what it puts in their place can be older.

Nothing in the platform's code removes the mask. A restart, an update and the passes that write units leave it alone. It is a link in `/etc/systemd/system`, so it lasts through a reboot, and it is gone if the box is replaced. It stops working if the box's instances are made flat again (`carlos system layout revert`), so nobody runs that.

**If it says `flat`,** nothing stops only this instance. It runs as a child of the edge, the mask doesn't reach it, and `mask.box.sh` refuses. An instance is flat for about an hour after `open` (section 9). Say that to Paul at once: the instance is still serving, its scheduled jobs still wake it, and it can still write. Only Paul decides whether to stop the box's whole edge, which takes every instance on the box down. If he hasn't decided when the hour is up, run `facts` again. Once it says `nested`, the step above works.

**4. Collect this for Paul.** All of it is read-only:

```bash
MV status | tee -a "$LOG"
ID=<the move id>
L "the box's side" 'tgt "set -- $H; $(cat "$W/evidence.box.sh")"'
L "facts" 'tgt "set -- $H; $(cat "$W/facts.box.sh")"'
aws --profile "$PROFILE" s3 cp --quiet "s3://$DEPB/control/offline-moves/$H/$ID/promoted.json" - | tee -a "$LOG"
aws --profile "$PROFILE" s3 ls --recursive "s3://$TGTDATA/instances/$H/" | tee -a "$LOG"
aws --profile "$PROFILE" s3 ls --recursive "s3://$TGTDATA/moves/@offline/$H/" | tee -a "$LOG"
```

`evidence.box.sh` prints the row, the bucket and prefix the box's agent runs with, what the mark says, and the instance's databases and env files with their sizes and times, in both of its places and in `target-before/`. If it prints another bucket or prefix than the one in `promoted.json`, list `<prefix>/<host>/` in that bucket too.

Send Paul the log, with what was changed, by whom and when, as far as anybody knows. Nothing in the list says by itself which database is the newest.

**5. Only Paul decides to undo any of it,** the mask included. When he does, this removes it, with the slice name that `mask.box.sh` printed:

```bash
tgt "systemctl unmask '<the slice>'"
```

---

## Appendix A. Setup and helper scripts

### A.1 Scratch and values

Make a scratch directory under `$TMPDIR` (never `/tmp` directly) and keep its exact path; it is removed by that path at the end (A.4). Keep the log somewhere that outlives the scratch.

```bash
W=$(mktemp -d "$TMPDIR/offline-move.XXXXXX"); echo "$W"
```

Write `$W/env.sh`. These are the flagship's values for IE to UK; dev's are in the comments.

```bash
cat > "$W/env.sh" <<'EOF'
export W=<the scratch path printed above>
export LOG=<the move log, e.g. $HOME/.cache/<task>/moves-<date>.md>
# Deployment. Dev: C=https://platform.dev.carlosframework.com PROFILE=kass DEPB=carlos-dev-640012953448
export C=https://console.carloku.com PROFILE=keymail DEPB=carlos-flagship-271376211898
# Source box (flagship IE, annie-welding). Dev: sophie-knitting i-05498eada6f0afd23, eu-west-1
export SRC_REGION=eu-west-1 SRC_ID=i-092c0c1eea75723cb
# Target box (flagship UK, iris-clockmaking). Dev: dennis-stenciling i-009d593f451cfd562, eu-west-2
export TGT_REGION=eu-west-2 TGT_ID=i-03c310ceaf50a9bab
# Data buckets: each box's CARLOS_HIBERNATE_BUCKET, also data_bucket in its edges file. Dev UK: carlos-dev-uk-640012953448
export SRCDATA=carlos-data-ie-271376211898 TGTDATA=carlos-data-uk-271376211898
export TO=uk
# The source region's name, and the home region's. An instance at home has no region in its record (section 10)
export FROM=ie HOME_REGION=ie
# The instance
export H=shop.example.com APP=<app> ACCT=<account sqid>
export PROBE_PATH=/signin          # a path that answers 2xx without signing in
export ROWS_ARGS=""                # "<table>:<max_rowid> ...", from 3.4
export SRC_IP=<source public IP> TGT_IP=<target public IP>
ts()  { date -u +%T.%3NZ; }
MV()  { carlos move offline "$1" --host "$H" --app "$APP" --account "$ACCT" --console "$C" ${2:-}; }
src() { "$W/ssm.sh" "$PROFILE" "$SRC_REGION" "$SRC_ID" "$1"; }
tgt() { "$W/ssm.sh" "$PROFILE" "$TGT_REGION" "$TGT_ID" "$1"; }
# one_db: runs facts on the target and prints it. True only if facts ran and says there is one database, at the path in the row
one_db() { local f
  f=$(tgt "set -- $H; $(cat "$W/facts.box.sh")") || { printf '%s\n' "$f"; return 1; }
  printf '%s\n' "$f"; grep -qxF '  one database, at the path in the row: yes' <<< "$f"; }
# L <label> <command>: logs the label and command, then the output line by line as it runs, then the exit
L() { local label=$1; shift
  printf '\n#### %s  (started %s)\n```\n$ %s\n' "$label" "$(date -u +%FT%T.%3NZ)" "$*" >> "$LOG"
  bash -c "source $W/env.sh; $*" 2>&1 | tee -a "$LOG"; local rc=${PIPESTATUS[0]}
  printf '```\n(ended %s, exit %s)\n' "$(date -u +%FT%T.%3NZ)" "$rc" >> "$LOG"; return $rc; }
# note <text>: a timestamped line in the log, e.g. what you are about to run and what you expect
note() { printf -- '- %s %s\n' "$(date -u +%FT%T.%3NZ)" "$*" | tee -a "$LOG"; }
EOF
source "$W/env.sh"
```

The two addresses, for `--resolve`:

```bash
aws --profile "$PROFILE" --region "$SRC_REGION" ec2 describe-instances --instance-ids "$SRC_ID" --query 'Reservations[0].Instances[0].PublicIpAddress' --output text
aws --profile "$PROFILE" --region "$TGT_REGION" ec2 describe-instances --instance-ids "$TGT_ID" --query 'Reservations[0].Instances[0].PublicIpAddress' --output text
```

Put them in `env.sh` and source it again. Do the same whenever you change `H` or `ROWS_ARGS`.

### A.2 ssm.sh

Runs one command as root on a box over SSM and prints its stdout, with stderr kept apart and a non-zero exit unless the command succeeded. The command goes into a temporary file and runs with stdin closed. SSM returns at most 24,000 characters.

```bash
cat > "$W/ssm.sh" <<'EOF'
#!/bin/bash
# usage: ssm.sh <profile> <region> <instance-id> '<shell command>'
set -euo pipefail
profile=$1 region=$2 inst=$3 cmd=$4
b64=$(printf '%s' "$cmd" | base64 -w0)
params=$(python3 -I -c 'import json,sys;print(json.dumps({"commands":["f=$(mktemp) && echo %s | base64 -d > $f && bash $f </dev/null; rc=$?; rm -f $f; exit $rc" % sys.argv[1]]}))' "$b64")
id=$(aws --profile "$profile" --region "$region" ssm send-command --instance-ids "$inst" \
  --document-name AWS-RunShellScript --parameters "$params" --query Command.CommandId --output text)
until s=$(aws --profile "$profile" --region "$region" ssm get-command-invocation --command-id "$id" \
  --instance-id "$inst" --query Status --output text 2>/dev/null) && [ "$s" != InProgress ] && [ "$s" != Pending ]; do sleep 2; done
aws --profile "$profile" --region "$region" ssm get-command-invocation --command-id "$id" --instance-id "$inst" \
  --query StandardOutputContent --output text
aws --profile "$profile" --region "$region" ssm get-command-invocation --command-id "$id" --instance-id "$inst" \
  --query StandardErrorContent --output text >&2
[ "$s" = Success ]
EOF
chmod 700 "$W/ssm.sh"
```

### A.3 Box scripts

Each is sent with `src` or `tgt`, taking the host as `$1` where it needs one: `src "set -- $H; $(cat "$W/facts.box.sh")"`. All are read-only, except the last three: `safecopy.box.sh` writes a copy under `/root`, `mark.box.sh` writes a move's mark, and `mask.box.sh` stops the instance.

Most of them start with `paths.part`, which finds the instance's files. The path of the database is the one in the box's own row, so they look at the file the instance uses, whether it is flat or nested.

```bash
# paths.part: the start of each script about one instance. $1 is the host.
#   ID: the name of its nested directory (provision.InstanceID)   DB: the database in the box's row, empty with no row
#   DIRS: where its other files are: beside the database, or both places with no row
cat > "$W/paths.part" <<'EOF'
H=$1; shift
ID=$H; [ ${#H} -le 40 ] || ID=_${H:0:22}-$(printf %s "$H" | sha256sum | cut -c1-16)
NEST=/data/instances/$ID
DB=$(python3 - "$H" <<'PY'
import sqlite3,sys
r=sqlite3.connect('file:/data/registry.db?mode=ro',uri=True).execute('select db_path from routes where host=?',(sys.argv[1],)).fetchone()
print((r[0] or 'an empty path') if r else '')
PY
) || { echo "STOP: the box's registry could not be read"; exit 3; }
case "$DB" in
  "") LAYOUT="no row"; DIRS="$NEST /data" ;;
  "/data/$H.db") LAYOUT=flat; DIRS=/data ;;
  "$NEST/$H.db") LAYOUT=nested; DIRS=$NEST ;;
  *) echo "STOP: the row names $DB, which is neither /data/$H.db nor $NEST/$H.db"; exit 3 ;;
esac
EOF

# dbs.part: goes after paths.part. Sets ONE to "yes" only if there is a database at the row's path and nothing of one
# (<host>.db*, .<host>.db*, .activator-<host>.db*) at the instance's other path. What can't be read counts as something there.
# DBS is the answer with its reasons
cat > "$W/dbs.part" <<'EOF'
DBS=$(python3 - "$H" "$DB" "$ID" <<'PY'
import os,stat,sys
h,db,nid=sys.argv[1:]
why=[]; seen=set()
try:
    s=os.lstat(db)
    if not stat.S_ISREG(s.st_mode) or s.st_size==0: why.append('not a file with something in it: '+db)
    open(db,'rb').close()
    s=os.stat(os.path.dirname(db)); seen.add((s.st_dev,s.st_ino))
except OSError as e: why.append('no database to read at the path in the row (%s): %s' % (db or 'no row', e.strerror))
for d in ('/data','/data/instances/'+nid,'/data/.instances/'+nid):
    try: s=os.lstat(d)
    except FileNotFoundError: continue
    except OSError as e: why.append('cannot be read (%s): %s' % (e.strerror,d)); continue
    if (s.st_dev,s.st_ino) in seen: continue
    seen.add((s.st_dev,s.st_ino))
    try: names=sorted(os.listdir(d))
    except OSError as e: why.append('cannot be read (%s): %s' % (e.strerror,d)); continue
    for n in names:
        p=os.path.join(d,n)
        if n.startswith((h+'.db','.activator-'+h+'.db','.'+h+'.db')) and p!=db: why.append('db NOT IN THE ROW: %s %d bytes' % (p,os.lstat(p).st_size))
print('yes' if not why else 'NO\n    '+'\n    '.join(why))
PY
) || DBS="NO
    the check itself failed"
ONE=${DBS%%$'\n'*}
DBS="one database, at the path in the row: $DBS"
EOF

# block.box.sh: claim and Phase 1 switches, the edge unit, the stage path, version, guard, secrets key, region, disk
cat > "$W/block.box.sh" <<'EOF'
echo "== $(hostname)"
echo "claim lines: $(grep -c "^CARLOS_HOST_CLAIM=." /etc/carlos/host.env || true)"
echo "phase1 lines: $(grep -c "^CARLOS_MOVES_PHASE1=" /etc/carlos/host.env || true)"
P=$(systemctl show -p MainPID --value carlos-edge)
echo "edge env claim/phase1 vars: $(tr "\0" "\n" < /proc/$P/environ | grep -cE "^CARLOS_(HOST_CLAIM=.|MOVES_PHASE1=)" || true)"
systemctl show carlos-edge -p User -p Delegate -p ActiveState
echo "stage.path: $(systemctl is-active carlos-stage.path) $(systemctl is-enabled carlos-stage.path)"
/opt/carlos/carlos version 2>&1 | tail -1
if [ -f /opt/carlos/system/guard/policy.json ]; then echo "guard policy present"; else echo "no guard policy"; fi
echo "secrets key lines: $(grep -c "^CARLOS_SECRETS_KEY=" /etc/carlos/host.env || true)"
echo "secrets key sha8: $(grep "^CARLOS_SECRETS_KEY=" /etc/carlos/host.env | cut -d= -f2- | tr -d "\"\n" | sha256sum | cut -c1-8)"
echo "region/pools: $(grep -E "^CARLOS_(REGION|POOLS)=" /etc/carlos/host.env | tr "\n" " ")"
echo "disk avail bytes, use: $(df -B1 --output=avail,pcent / | tail -1)"
EOF

# target.box.sh <host>: what the target box already holds for the host (3.3)
{ cat "$W/paths.part"; cat <<'EOF'
L=/opt/carlos/live/$H
if [ -L "$L" ] || [ -e "$L" ]; then echo "live link: PRESENT -> $(readlink "$L") (dated $(stat -c %y "$L" | cut -c1-19))"; else echo "live link: absent"; fi
for p in $NEST /data/.instances/$ID /data/$H /data/programs/$H.json /data/.offline-moves/$H /data/$H.env /data/$H.config.env /data/$H.db; do
  if [ -e "$p" ]; then echo "PRESENT $p"; else echo "absent $p"; fi
done
[ -d /data/.offline-moves/$H ] && find /data/.offline-moves/$H -maxdepth 2 | sed 's/^/  parked: /'
python3 - "$H" <<'PY'
import sqlite3,sys
h=sys.argv[1]; c=sqlite3.connect('file:/data/registry.db?mode=ro',uri=True)
print('registry routes', c.execute('select host,status from routes where host=?',(h,)).fetchall(),
      'timers', c.execute('select count(*) from timers where host=?',(h,)).fetchone()[0])
PY
EOF
} > "$W/target.box.sh"

# facts.box.sh <host>: env and key digests, config.env, files, db, row, timers, parked (never values)
{ cat "$W/paths.part" "$W/dbs.part"; cat <<'EOF'
echo "  layout: $LAYOUT, db path ${DB:-none}, nested directory name $ID"
E=""; for d in $DIRS; do [ -f $d/$H.env ] && { E=$d/$H.env; break; }; done
if [ -n "$E" ]; then
  echo "  env file: $E $(sha256sum < $E | cut -c1-16) key-sha $(grep ^CARLOS_INSTANCE_KEY= $E | cut -d= -f2- | tr -d '"\n' | sha256sum | cut -c1-16) names: $(cut -d= -f1 $E | sort | tr '\n' ' ')"
else echo "  env file: absent"; fi
for d in $DIRS; do f=$d/$H.config.env; [ -f $f ] && echo "  config.env $f ($(stat -c %y $f)) sha $(sha256sum < $f | cut -c1-16): $(cut -d= -f1 $f | sort | tr '\n' ' ')"; done
FD=""; for d in $DIRS; do [ -d $d/$H ] && { FD=$d/$H; break; }; done
if [ -n "$FD" ]; then
  echo "  files: $FD $(cd $FD && find . -type f | wc -l) files, digest $(cd $FD && find . -type f -print0 | sort -z | xargs -0 -r sha256sum | sha256sum | cut -c1-16)"
else echo "  files: none 0 files, digest $(printf "" | sha256sum | cut -c1-16)"; fi  # as for an empty directory, which the target always makes
if [ -f "$DB" ]; then echo "  db: $DB $(stat -c %s "$DB") bytes"; else echo "  db: ${DB:-none} (no file)"; fi
echo "  $DBS"
ls $NEST 2>/dev/null | tr '\n' ' ' | sed 's/^/  instance dir: /'; echo
python3 - $H <<'PY'
import sqlite3,sys
h=sys.argv[1]; c=sqlite3.connect('file:/data/registry.db?mode=ro',uri=True)
print('  row:', c.execute('select status,last_error,region,db_path,next_due,replication from routes where host=?',(h,)).fetchall())
try:
    t=c.execute('select * from timers where host=?',(h,)).fetchall()
    print('  timers:', [(x[1],x[2],x[3],x[4],x[7]) for x in t])
    print('  timer names:', ' '.join(sorted(x[1] for x in t)))
except Exception as e: print('  timers: ?', e)
PY
ls -d /data/.offline-moves/$H/*/* 2>/dev/null | sed 's/^/  parked: /'
EOF
} > "$W/facts.box.sh"

# sizes.box.sh <host>: files tree (limit 256 MiB), nested dir, db, local Litestream dir, sidecars, legacy flat dir
{ cat "$W/paths.part"; cat <<'EOF'
D=${DIRS##* }
echo "== $H: $LAYOUT, db path ${DB:-none}"
echo "files tree bytes: $(du -sb $D/$H 2>/dev/null | cut -f1)"
echo "nested dir: $(du -sh $NEST 2>/dev/null | cut -f1)"
ls -l "$DB" 2>&1 | awk '{print "db bytes:", $5}'
echo "local ltx: $(du -sh $D/.activator-$H.db-litestream 2>/dev/null | cut -f1)"
ls $NEST/*sidecar* /data/$H-sidecar.env 2>&1 | head -2
ls -la /data/$H 2>&1 | head -6
EOF
} > "$W/sizes.box.sh"

# procs.box.sh <host>: processes in the host's cgroup slice (0 before flip)
{ cat "$W/paths.part"; cat <<'EOF'
f=/sys/fs/cgroup/carlos.slice/carlos-instances.slice/carlos-instances-${ID//-/'\x2d'}.slice; [ -d "$f" ] || f=
echo "slice: ${f:-none}"
if [ -n "$f" ]; then echo "processes: $(find "$f" -name cgroup.procs -exec cat {} + | wc -l)"; else echo "processes: 0 (no slice)"; fi
d=$(find /sys/fs/cgroup/carlos.slice/carlos-edge.service -maxdepth 1 -name "carlos-exec@$H" 2>/dev/null | head -1)
if [ -n "$d" ]; then echo "exec cgroup $d processes: $(cat $d/cgroup.procs | wc -l)"; fi
EOF
} > "$W/procs.box.sh"

# stray.box.sh <host>: what the source keeps after finish
{ cat "$W/paths.part"; cat <<'EOF'
echo "== /data/.instances/$ID"; ls -la /data/.instances/$ID/ 2>&1
echo "== parked"; ls -d /data/.offline-moves/$H/*/* /data/.offline-moves/$H/*/source/* 2>&1
echo "== legacy /data/$H"; ls -la /data/$H 2>&1 | head -5
echo "== programs"; ls -la /data/programs/$H.json 2>&1
echo "== live link"; ls -la /opt/carlos/live/$H 2>&1
EOF
} > "$W/stray.box.sh"

# schema.box.sh <host>: tables, row counts and time columns, to choose the fingerprint tables
{ cat "$W/paths.part"; cat <<'EOF'
echo "db: ${DB:-none} ($LAYOUT)"; [ -f "$DB" ] || { echo "no database there"; exit 0; }
python3 - "$DB" <<'PY'
import sqlite3,sys
c=sqlite3.connect('file:%s?mode=ro'%sys.argv[1],uri=True)
for (n,) in c.execute("select name from sqlite_master where type='table' order by name"):
    cols=[r[1] for r in c.execute('pragma table_info("%s")'%n)]
    k=c.execute('select count(*) from "%s"'%n).fetchone()[0]
    tcols=[x for x in cols if x in ('created_at','updated_at','at','ts','timestamp','occurred_at','sent_at','inserted_at')]
    print(n, k, 'timecols=%s'%tcols)
PY
EOF
} > "$W/schema.box.sh"

# rows.box.sh <host> [table[:max_rowid] ...]: read-only row fingerprint (counts, max rowids, digests; never row content)
{ cat "$W/paths.part"; cat <<'EOF'
echo "db: ${DB:-none} ($LAYOUT)"; [ -f "$DB" ] || { echo "STOP: no database there"; exit 3; }
python3 - "$DB" "$@" <<'PY'
import sqlite3,sys,hashlib
c=sqlite3.connect('file:%s?mode=ro'%sys.argv[1],uri=True)
c.execute('begin')
tabs=[n for (n,) in c.execute("select name from sqlite_master where type='table' and name not like 'sqlite_%' and name not like '_litestream%' order by name")]
counts={n:c.execute('select count(*) from "%s"'%n).fetchone()[0] for n in tabs}
print('tables %d, total rows %d, nonempty %d' % (len(tabs), sum(counts.values()), sum(1 for v in counts.values() if v)))
print('counts digest', hashlib.sha256(''.join('%s:%d\n'%(n,counts[n]) for n in tabs).encode()).hexdigest()[:16])
for arg in sys.argv[2:]:
    t,_,lim=arg.partition(':')
    r=c.execute('select count(*),max(rowid) from "%s"'%t).fetchone()
    print('%s: count %d max_rowid %s' % (t,r[0],r[1]))
    if lim:
        h=hashlib.sha256(); n=0
        for row in c.execute('select rowid,* from "%s" where rowid<=? order by rowid'%t,(int(lim),)):
            h.update(repr(row).encode()); n+=1
        print('%s rowid<=%s: %d rows digest %s' % (t,lim,n,h.hexdigest()[:16]))
c.execute('rollback')
PY
EOF
} > "$W/rows.box.sh"

# check.box.sh <host>: SQLite's own check of the database the row names
{ cat "$W/paths.part"; cat <<'EOF'
echo "db: ${DB:-none} ($LAYOUT)"; [ -f "$DB" ] || { echo "STOP: no database there"; exit 3; }
python3 -c "import sqlite3,sys; c=sqlite3.connect('file:%s?mode=ro'%sys.argv[1],uri=True); print('quick_check', c.execute('pragma quick_check').fetchone()[0])" "$DB"
EOF
} > "$W/check.box.sh"

# evidence.box.sh <host>: what 15.7 needs from the box: row, bucket and prefix, marks, and every file with size and time
{ cat "$W/paths.part"; cat <<'EOF'
echo "== $(hostname) $(date -u +%FT%TZ): $LAYOUT, db path ${DB:-none}"
python3 - "$H" <<'PY'
import sqlite3,sys
c=sqlite3.connect('file:/data/registry.db?mode=ro',uri=True)
print('row (status, hold_op, region, db_path):', c.execute('select status,hold_op,region,db_path from routes where host=?',(sys.argv[1],)).fetchall())
PY
P=$(systemctl show -p MainPID --value carlos-edge)
tr '\0' '\n' < /proc/$P/environ | grep -E '^CARLOS_HIBERNATE_(BUCKET|PREFIX)='
for m in /data/.offline-moves/$H/*/target/placed; do [ -e "$m" ] && echo "mark $m: $(head -c 64 "$m") ($(stat -c '%y, owner %U' "$m"))"; done
echo "== files (bytes, time, path), without the app's own files and the local backup files"
for d in $NEST /data/.offline-moves/$H; do [ -d $d ] && find $d \( -type d \( -name "$H" -o -name '*-litestream' \) ! -path "$d" -prune \) -o -type f -printf '%s %TY-%Tm-%TdT%TH:%TM:%.2TS %p\n'; done
find /data -maxdepth 1 -type f \( -name "$H.*" -o -name "$H-*" \) -printf '%s %TY-%Tm-%TdT%TH:%TM:%.2TS %p\n'
true
EOF
} > "$W/evidence.box.sh"

# safecopy.box.sh <host>: WRITES. A copy of the database the row names, in a directory of its own that didn't exist (15.1)
{ cat "$W/paths.part"; cat <<'EOF'
echo "db: ${DB:-none} ($LAYOUT)"; [ -f "$DB" ] || { echo "STOP: no database there"; exit 3; }
umask 077
D=/root/$H-before-repair-$(date -u +%Y%m%dT%H%M%SZ)
mkdir "$D" || { echo "STOP: $D could not be made new. Nothing was written"; exit 3; }
echo "copy: $D/$H.db"
python3 - "$DB" "$D/$H.db" <<'PY' || { echo "STOP: $D holds no good copy"; exit 3; }
import os,sqlite3,sys
src,dst=sys.argv[1:]
os.close(os.open(dst,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600))
s=sqlite3.connect('file:%s?mode=ro'%src,uri=True)
d=sqlite3.connect(dst)
s.backup(d)
ok=d.execute('pragma quick_check').fetchone()[0]
print('quick_check',ok)
if ok!='ok': sys.exit(1)
for (n,) in d.execute("select name from sqlite_master where type='table' order by name").fetchall():
    print(' ',n,d.execute('select count(*) from "%s"'%n).fetchone()[0])
d.close()
PY
EOF
} > "$W/safecopy.box.sh"

# mark.box.sh <host> <move-id>: WRITES. The mark that says this disk has everything (15.2), made as the agent's user. Only if there is one database
{ cat "$W/paths.part" "$W/dbs.part"; cat <<'EOF'
[[ "$1" =~ ^mv_[a-z0-9]{26}$ ]] || { echo "STOP: '$1' is not a move id"; exit 3; }
echo "$DBS"; [ "$ONE" = yes ] || { echo "STOP: the mark was not written. Go to 15.7"; exit 3; }
runuser -u carlos -- bash -s -- "$H" "$1" <<'SH' || { echo "STOP: the mark was not written"; exit 3; }
umask 077
d=/data
for n in .offline-moves "$1" "$2" target; do
  d=$d/$n
  [ ! -L "$d" ] || { echo "$d is a link"; exit 1; }
  [ -d "$d" ] || mkdir "$d" || exit 1
  [ -r "$d" ] && [ -w "$d" ] && [ -x "$d" ] || { echo "$(id -un) can't enter and write $d"; ls -ld "$d"; exit 1; }
  stat -c '%A %U %n' "$d"
done
set -C
echo opened > "$d/placed" || exit 1
stat -c '%A %U %n' "$d/placed"
echo "mark: $(cat "$d/placed")"
SH
EOF
} > "$W/mark.box.sh"

# mask.box.sh <host>: WRITES. Stops a nested instance and keeps it stopped (15.7). Only Paul decides to undo it
{ cat "$W/paths.part"; cat <<'EOF'
[ "$LAYOUT" != flat ] || { echo "STOP: the instance is flat. A mask doesn't stop it"; exit 3; }
S=carlos-instances-${ID//-/'\x2d'}.slice
echo "slice: $S"
systemctl mask --now "$S" || { echo "STOP: the mask failed. Look at the slice before you rely on it"; exit 3; }
echo "load state: $(systemctl show -p LoadState --value "$S"), active state: $(systemctl show -p ActiveState --value "$S")"
EOF
} > "$W/mask.box.sh"
```

### A.4 Operator scripts

```bash
# stage.sh: one staging round for $H, then status, the record's move and the stager report
cat > "$W/stage.sh" <<'EOF'
#!/bin/bash
source "$(dirname "$0")/env.sh"
now() { date -u +%FT%T.%3NZ; }
echo "=== before $(now): source instances/$H/ $(aws --profile $PROFILE s3 ls --recursive s3://$SRCDATA/instances/$H/ | wc -l) objects; target moves/@offline/$H/ $(aws --profile $PROFILE s3 ls --recursive s3://$TGTDATA/moves/@offline/$H/ | wc -l) objects"
echo "ABOUT TO RUN stage $H $(now)"
s=$(ts); out=$(MV stage "--to $TO" 2>&1); rc=$?
echo "--- stage $s -> $(ts) exit=$rc"; echo "$out" | sed 's/^/    /'
echo "--- status $(ts)"; MV status | sed 's/^/    /'
M=$(aws --profile $PROFILE s3 cp --quiet s3://$DEPB/apps/$ACCT/$APP/instances/$H.json - | jq -c '.move')
echo "record move: $M"
ID=$(echo "$M" | jq -r '.id // empty')
if [ -n "$ID" ]; then
  for k in $(aws --profile $PROFILE s3 ls --recursive "s3://$DEPB/control/offline-moves/$H/$ID/stager/" | awk '{print $4}'); do
    echo "stager report $k"
    aws --profile $PROFILE s3 cp --quiet "s3://$DEPB/$k" - | jq -c '{box, phase, at, replica_objects, replica_bytes, staged_objects, staged_bytes, round_objects, round_bytes, stage_error}'
  done
fi
echo "END stage.sh rc=$rc $(now)"
exit $rc
EOF

# move.sh [probe-seconds]: final stage, baseline, then start, seal, flip, the gate and open back to back.
# Before open, a failed seal, flip or gate aborts the move and runs finish. After open it only reports.
cat > "$W/move.sh" <<'EOF'
#!/bin/bash
source "$(dirname "$0")/env.sh"
PROBE_FOR=${1:-1200}
now() { date -u +%FT%T.%3NZ; }
door() { # door <verb> [args]: retries only a report that is not current (MV-O178)
  local i out rc s
  for i in 1 2 3 4 5 6 7 8; do
    echo "ABOUT TO RUN $1 $H $(now) (try $i)"
    s=$(ts); out=$(MV "$1" "${2:-}" 2>&1); rc=$?
    echo "--- $1 try $i $s -> $(ts) exit=$rc"; echo "$out" | sed 's/^/    /'
    if [ $rc -ne 0 ] && echo "$out" | grep -q "is not current"; then sleep 15; continue; fi
    return $rc
  done; return $rc; }
back_out() { # back_out <reason>: abort and finish, both expected to exit 3
  local s out rc
  echo "STOP: $1 $(now). Aborting (before open)."
  echo "ABOUT TO RUN abort $H $(now)"; s=$(ts); out=$(MV abort 2>&1); rc=$?
  echo "--- abort $s -> $(ts) exit=$rc"; echo "$out" | sed 's/^/    /'
  echo "ABOUT TO RUN finish $H $(now)"; s=$(ts); out=$(MV finish 2>&1); rc=$?
  echo "--- finish $s -> $(ts) exit=$rc"; echo "$out" | sed 's/^/    /'
  for i in $(seq 1 20); do c=$(curl -s -m 20 -o /dev/null -w '%{http_code}' --resolve $H:443:$SRC_IP https://$H$PROBE_PATH); echo "source $c $(ts)"; case "$c" in 2*) break;; esac; sleep 3; done
  MV status; echo "END move.sh STOPPED $(now)"; exit 12; }

echo "=== final stage right before start $(now)"
door stage "--to $TO" || { echo "STOP: final stage exit $? $(now). Nothing is offline."; MV status; exit 10; }
echo "=== baseline on the source $(now)"
A=$(src "set -- $H; $(cat $W/facts.box.sh)"); echo "$A"
ENVSHA=$(echo "$A" | sed -n -E 's/^  env file: \S+ ([0-9a-f]{16}) key-sha .*/\1/p')
KEYSHA=$(echo "$A" | sed -n -E 's/^  env file: .* key-sha ([0-9a-f]{16}) .*/\1/p')
CFGSHA=$(echo "$A" | sed -n -E 's/^  config.env .* sha ([0-9a-f]{16}): .*/\1/p')
FILES=$(echo "$A" | sed -n -E 's/^  files: \S+ (.*)$/\1/p')
TIMERS=$(echo "$A" | sed -n -E 's/^  timer names: (.*)$/\1/p')
echo "expect env $ENVSHA key $KEYSHA cfg ${CFGSHA:-none} files $FILES timers $TIMERS"
for v in "$ENVSHA" "$KEYSHA" "$FILES"; do [ -n "$v" ] || { echo "STOP: baseline incomplete. Nothing is offline."; exit 9; }; done
echo "=== rows fingerprint on the source, just before start $(now)"
src "set -- $H $ROWS_ARGS; $(cat $W/rows.box.sh)"

T0=$(date +%s.%N); echo "=== T0 $(now)"
door start "--to $TO" || { echo "STOP: start exit $? $(now). Read status: if a move is in flight, abort it and run finish."; MV status; exit 10; }
door seal || back_out "seal exit $?"
echo "--- source slice $(now)"; src "set -- $H; $(cat $W/procs.box.sh)"
door flip || back_out "flip exit $?"

echo "--- target facts (gate before open) $(now)"
B=$(tgt "set -- $H; $(cat $W/facts.box.sh)"); echo "$B"
fail=""
echo "$B" | grep -q -F "row: [('landing', '', '$TO', '/data/$H.db'" || fail="$fail row"
echo "$B" | grep -q -E "^  env file: /data/$H.env $ENVSHA key-sha $KEYSHA " || fail="$fail env/key"
[ "$(echo "$B" | sed -n -E 's/^  config.env .* sha ([0-9a-f]{16}): .*/\1/p')" = "$CFGSHA" ] || fail="$fail config"
[ "$(echo "$B" | sed -n -E 's/^  files: \S+ (.*)$/\1/p')" = "$FILES" ] || fail="$fail files"
echo "$B" | grep -q -F "  files: /data/$H " || fail="$fail files-directory"  # the landing always makes one, for no files too
[ "$(echo "$B" | sed -n -E 's/^  timer names: (.*)$/\1/p')" = "$TIMERS" ] || fail="$fail timers"
[ -z "$fail" ] || back_out "gate failed:$fail"
echo "gate before open: ok $(now)"

door open || { echo "STOP: open exit $? $(now). Do not abort blindly: read status (runbook section 11)."; MV status; exit 14; }
echo "--- probe $PROBE_PATH through the target until a 2xx (up to $PROBE_FOR s) $(now)"
prev=""; first=""; end=$(( $(date +%s) + PROBE_FOR ))
while [ $(date +%s) -lt $end ]; do
  c=$(curl -s -m 10 -o /dev/null -w '%{http_code}' --resolve $H:443:$TGT_IP https://$H$PROBE_PATH)
  [ "$c" != "$prev" ] && { echo "target $c $(ts)"; prev=$c; }
  case "$c" in 2*) first=$(date +%s.%N); break;; esac; sleep 2; done
[ -n "$first" ] || { echo "NO 2xx through the target within $PROBE_FOR s $(now)"; exit 15; }
echo "FIRST 2xx through the target at $(ts): offline $(python3 -c "print(round($first-$T0,1))") s since start"
curl -sS -m 30 -D - -o /dev/null --resolve $H:443:$TGT_IP https://$H$PROBE_PATH | grep -i -E "^HTTP|x-carlos-version"
for i in $(seq 1 25); do a=$(curl -s -m 20 -o /dev/null -w '%{http_code}' --resolve $H:443:$SRC_IP https://$H$PROBE_PATH); d=$(curl -s -m 20 -o /dev/null -w '%{http_code}' https://$H$PROBE_PATH); echo "$(ts) via source $a | via DNS $d"; [ "${a:0:1}" = 2 ] && [ "${d:0:1}" = 2 ] && break; sleep 3; done
echo "--- status after open $(now)"; MV status
echo "END move.sh OK $(now)"
EOF

# sealcount.sh <move-id> <seal-start> <seal-end> (UTC, to the second, e.g. 2026-10-21T15:34:38): versions the seal wrote
cat > "$W/sealcount.sh" <<'EOF'
#!/bin/bash
source "$(dirname "$0")/env.sh"
aws --profile $PROFILE s3api list-object-versions --bucket $TGTDATA --prefix "moves/@offline/$H/$1/replica/" --query 'Versions[].[LastModified,Size]' --output text |
  awk -v a="$2" -v b="$3" '{t=substr($1,1,19)} t<a {pre++} t>=a && t<=b {n++; s+=$2} t>b {post++} END {print "before the seal (stage rounds):", pre+0; print "during the seal window:", n+0, "objects,", s+0, "bytes"; print "after the seal window:", post+0}'
EOF

# cleanup.sh <move-id> <parked source/instance dir> <open time, e.g. 2026-10-21T15:36:02+00:00>: section 10
cat > "$W/cleanup.sh" <<'EOF'
#!/bin/bash
source "$(dirname "$0")/env.sh"
ID=$1 P=$2 OPENED=$3 PFX=instances/$H/
[ -n "$ID" ] && [ -n "$P" ] && [ -n "$OPENED" ] || { echo "usage: cleanup.sh <move-id> <parked source/instance dir> <open time>"; exit 2; }
[ -n "$H" ] && [ -n "$FROM" ] && [ -n "$HOME_REGION" ] || { echo "STOP: H, FROM and HOME_REGION have to be set in env.sh"; exit 2; }
# The move has to be over, and done: after an abort the replica below is the live one.
REC=$(aws --profile $PROFILE s3 cp --quiet "s3://$DEPB/apps/$ACCT/$APP/instances/$H.json" -) || { echo "STOP: the instance's record could not be read"; exit 2; }
echo "record: $(echo "$REC" | jq -c '{host, region, move, last_move}')"
echo "$REC" | jq -e --arg h "$H" --arg id "$ID" --arg from "$FROM" --arg home "$HOME_REGION" '
  .host==$h and .move==null and .last_move.id==$id and .last_move.outcome=="done"
  and (.region==null or (.region|type)=="string")
  and (if (.region // "")=="" then $home else .region end)!=$from' >/dev/null || { echo "STOP: the record does not say that move $ID is done and that $H has left $FROM"; exit 2; }
LOCK=$(aws --profile $PROFILE s3 cp --quiet "s3://$SRCDATA/${PFX}lock.json" -); echo "lock.json: $LOCK"
echo "$LOCK" | jq -e '(.owner|startswith("moved:")) and .expires_at=="1970-01-01T00:00:00Z"' >/dev/null || { echo "STOP: the tombstone is not lifted, so the move is not finished"; exit 2; }
aws --profile $PROFILE s3api list-objects-v2 --bucket $SRCDATA --prefix $PFX --query 'Contents[].[Key,LastModified,Size]' --output text > "$W/cleanup-$H.keys"
LATEST=$(grep -v -F "${PFX}lock.json" "$W/cleanup-$H.keys" | cut -f2 | sort | tail -1)
echo "current objects: $(wc -l < "$W/cleanup-$H.keys"); latest write excluding lock.json: $LATEST; opened: $OPENED"
[[ "$LATEST" < "$OPENED" ]] || { echo "STOP: something wrote to the source replica after open"; exit 2; }
L2=$P/.activator-$H.db-litestream/ltx
echo "== parked local replica: $L2"
src "test -d $L2 && echo \"size: \$(du -sh $L2 | cut -f1), files: \$(find $L2 -type f | wc -l)\" && rm -r -- $L2 && echo removed $L2; ls -la $(dirname $L2)"
echo "== source replica objects by exact key (key, removed version, size), keeping lock.json"
n=0; bytes=0
while IFS=$'\t' read -r k lm size; do
  case "$k" in
    "${PFX}lock.json") echo "keep $k"; continue;;
    "$PFX"*) ;;
    *) echo "SKIP unexpected $k"; continue;;
  esac
  v=$(aws --profile $PROFILE s3api head-object --bucket $SRCDATA --key "$k" --query VersionId --output text)
  aws --profile $PROFILE s3api delete-object --bucket $SRCDATA --key "$k" >/dev/null && echo "deleted ${k#$PFX} version $v size $size" && n=$((n+1)) && bytes=$((bytes+size))
done < "$W/cleanup-$H.keys"
echo "deleted $n source replica objects of $H ($bytes bytes)"
echo "== after"; aws --profile $PROFILE s3 ls --recursive "s3://$SRCDATA/$PFX"
aws --profile $PROFILE s3 cp --quiet "s3://$SRCDATA/${PFX}lock.json" - | jq -c .
EOF

# rmshort.sh <key>: removes one LTX file that is too short to be one, once a newer snapshot covers it. Prove that snapshot first (15.1).
cat > "$W/rmshort.sh" <<'EOF'
#!/bin/bash
source "$(dirname "$0")/env.sh"
export LC_ALL=C
K=$1 MIN=116   # an LTX header and trailer
[[ "$K" =~ ^instances/([^/]+)/000[0-9]/[0-9a-f]{16}-([0-9a-f]{16})\.ltx$ ]] && [ "${BASH_REMATCH[1]}" = "$H" ] || { echo "STOP: '$K' is not an LTX file of $H"; exit 2; }
LAST=${BASH_REMATCH[2]}
read -r SIZE V < <(aws --profile $PROFILE s3api head-object --bucket $SRCDATA --key "$K" --query '[ContentLength,VersionId]' --output text)
[[ "$SIZE" =~ ^[0-9]+$ ]] || { echo "STOP: $K could not be read"; exit 2; }
[ "$SIZE" -lt $MIN ] || { echo "STOP: $K is $SIZE bytes, which is not too short"; exit 2; }
read -r SNAP SNAPSIZE < <(aws --profile $PROFILE s3api list-objects-v2 --bucket $SRCDATA --prefix "instances/$H/0009/" --query 'Contents[].[Key,Size]' --output text | sort | tail -1)
[[ "$SNAP" =~ ^instances/[^/]+/0009/0000000000000001-([0-9a-f]{16})\.ltx$ ]] || { echo "STOP: there is no snapshot"; exit 2; }
SNAPLAST=${BASH_REMATCH[1]}
echo "short file: $K, $SIZE bytes; newest snapshot: $SNAP, $SNAPSIZE bytes"
[ "$SNAP" != "$K" ] && [[ "$SNAPSIZE" =~ ^[0-9]+$ ]] && [ "$SNAPSIZE" -ge $MIN ] && ! [[ "$SNAPLAST" < "$LAST" ]] || { echo "STOP: the newest snapshot does not cover it. Nothing was deleted."; exit 2; }
aws --profile $PROFILE s3api delete-object --bucket $SRCDATA --key "$K" >/dev/null || { echo "STOP: $K was not deleted"; exit 1; }
echo "deleted $K version $V"
EOF
chmod 700 "$W"/*.sh
```

At the end of the session, check nothing you started is still running, then remove the scratch by its exact path (never a glob): `rm -r -- <the path printed in A.1>`. Keep the log.

---

## History

### v0.28.5 roll, 2026-10-20

The first release with the offline-move doors. Dev's guard-armed boxes could not take it through their own updater (the v0.28.4 updater read a candidate's stderr as part of its answer), so leo-climbing and sophie-knitting took it by a ruled hand re-arm, and dennis-stenciling by its normal `system update`. Sophie's guarded console could not be replaced by `install-console` (it refused an occupied slot), so it was upgraded by an attended recovery, "E1": both slots moved aside, then `install-console`. All of it was rehearsed first in the harness (Run 9), which also ran the first offline move of a 4 MB instance: 366 seconds offline, most of it waiting for stale box reports. The full roll runbook with its signing session, re-arm and E1 is this file as it stood at commit b1464900 on branch v0285-roll-runbook.

Run 9 found four defects, all fixed in v0.28.6:

| Defect | What it was |
|---|---|
| 5 | `install-console` could not replace an installed protected console. Fixed by `install-console --upgrade --from <sha256>` |
| 6 | a new nested instance could run without its `config.env` for up to about 70 minutes |
| 7 | `flip` and `open` trusted a box report for 2 minutes while boxes rewrote theirs every 5 to 6, so the doors refused with "still runs a process" for most of each cycle. Fixed by a 15-second report refresh during a move and a "not current" refusal |
| 8 | the source's scheduler re-created the parked instance's env file after `open` |

### v0.28.6 roll and the first moves, 2026-10-20 and 21

The harness (Run 10) rolled the v0.28.6 candidate by plain `system update` on every box and upgraded the guarded console with `--upgrade`, and moved a small instance in about 20 seconds and a 636 MB instance with a 3.5 GB replica history in 296 seconds. It found that the console's offline figure ends at `open`, that a large replica's first wake on the target takes minutes, and that a finished move leaves the whole replica in the source region.

v0.28.6 went to dev, then flagship (boxes 08:39 to 08:43Z, console 08:45Z on 2026-10-21).

- **Dev rehearsal on v0.28.6** (08:02 to 09:22Z): a move of a small instance from sophie to dennis, 30.6 seconds offline (the console said 23.5); an abort after flip, 32.8 seconds; the nesting stop at the hour, about 2 seconds; the cleanup. Its corrections: the staging lane's `GetObject implicitDeny` is the designed grant; only the target's secrets key fingerprint matters; `open` prints a refusal-like first line while succeeding; the source cannot park the root-owned `/data/programs/<host>.json`.
- **The first flagship move**, a 27 MB instance without `stage`: seal 82 seconds for 288 replica objects on real S3, 164 seconds offline (the console said 123). Verified by the row fingerprint, nested at the hour.
- **The aborted move**, a 1.6 GB instance without `stage`: the seal alone took about 6 minutes. A session restart killed the move script after the seal; its log wrapper had written nothing, so the move was believed not to have started. Found by `status` 12 minutes later, aborted, back on the source with nothing lost after 12.7 minutes offline. That is where section 1 comes from.

Paul then approved building the pre-copy and parallel object copies.

### v0.28.7 and the moves with stage, 2026-10-21

v0.28.7 added `carlos move offline stage` and eight object copies at once. It went to dev (14:30Z), then flagship (14:41Z).

- **Dev pre-copy rehearsal** (14:31 to 14:54Z): a move from staging, 40.6 seconds offline (the console said 22.3), the seal copying the 4 objects written since the last stage; an abort from staging with the instance never offline. Its corrections are sections 4 and 6: stage once more right before `start`; read round counts from the stager report; `stage` does not shorten the first wake on the target; the target can 404 for about 8 seconds after `open`; report client-measured time; abort from staging exits 3; `status` after it reads oddly; one lock per deployment.
- **The 1.6 GB instance, first attempt with stage**: staged 1.58 GB in 79 seconds while serving with no failed requests, seal copied nothing, then `flip` exited 4 on the target's stale `/opt/carlos/live/<host>` link from an earlier attempt. Aborted automatically, about 2 minutes offline, nothing lost. Paul approved clearing the link and its old version directory on the target. Section 3.3 is the check that would have caught it before staging, and amadan #339 the fix.
- **The 3.7 GB instance**, with the new target pre-checks: staged in 142 seconds, 190 seconds offline (the console said 117), 52 of them promoting the staged copy into the live replica on the first wake.
- **The 1.6 GB instance, retry**: 148 seconds offline (the console said 100).
- **Cleanup**: the source region's replicas of all three moved instances deleted by exact key with their version ids logged, `lock.json` kept, the parked Litestream directories removed.

### Quick moves slice 1, 2026-12-23

Changes the staged copy's place, does the restore and the promotion before the instance is let go, refuses old copies and unusable backups while the instance still serves, and keeps the sealed files after an abort. Sections 2.6 and 15 are new.

### v0.71.1 and the rehearsal on the flagship, 2026-12-26

The first moves on real boxes with slice 1, Ireland to the UK, 11:43 to 12:57Z, on a throwaway app in the ops account. Every scenario of section 13 passed:

- **A move with stage**, 45 MB: 114.7 seconds offline from `start`, 91 through DNS. Env, key, config, files, timers and rows the same on the target, and `finish` removed the move's own copies.
- **An abort from staging**: 60 of 60 requests answered by the same process, and nothing left in the target's bucket.
- **An abort after flip**: 85 seconds without an answer, then back in Ireland with every row. The four sealed files stay.
- **The nesting stop** at one hour: no failed request.
- **`run`**, retrying the instance of the second scenario: 105 seconds offline, 72 through DNS.

Its corrections: section 13 (dev can't host it), the timings in 5.2, the five `unchecked` items and the `status` check in section 8, the source bucket in 3.3, and a refused `--resume` in 5.1 (the last three from #2088). Not covered: an instance over 45 MB, a move back, and section 10's cleanup.
