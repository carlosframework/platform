# Rolling fleet alerts plan 1

Reconfirm every account, region, box and profile below against the current
inventory before running any step.

Branch `design-fleet-alerts`. Spec:
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`. Plan:
`docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md`.

**Status: a proposal. None of it has been run.** Follow the normal release
process for the roll. Each `host.env` change and the live witness below
change real dev or flagship boxes, so each needs Paul's explicit go under
AGENTS.md "Production infrastructure needs scoped approval". One approval
covers one whole section, including cleanup.

## What changes when it rolls

On the boxes (the `carlos` binary):

- A new box rule, `disk_eta`, the disk full forecast. It needs 2 hours of
  readings, so every rolled box says nothing about it for 2 hours after its
  agent restarts. The heartbeat gains `disk_full_eta_hours` while the disk
  is growing.
- **The box's own sinks carry only `disk` and `engine_silent`.** From the box
  roll on, memory, CPU, mail relay lag, location database and forecast
  transitions stop going to each box's `CARLOS_ALERT_WEBHOOK` and
  `CARLOS_ALERT_SNS_TOPIC_ARN`. On flagship, that means the SNS emails for
  those warnings stop. They still go into `alerts/boxes/<box>.json`, so the
  console still sees them (next point).
- A Slack URL in `CARLOS_ALERT_WEBHOOK` now gets Slack's body. No box has
  one configured today.
- `carlos status --live` shows `engine-beat=on` or `engine-beat=off (...)`
  after `alerts=` on a box with `CARLOS_ALERT_ENGINE_BEAT` set, and nothing
  on the others.

On the console:

- The alert engine replaces the alert watcher. It runs every minute as the
  "Alert checks" job, only on a console without host claims (dev and
  flagship both qualify).
- On startup, `console.db` gains the `alert_*` tables. On its first pass,
  the engine imports what the old watcher already mailed (`alert_seen`), so
  a rule already firing is not announced again. The engine also gives each
  operator an already-confirmed email connector for their sign-in address.
- It creates the connector key `alert-connectors.key` (0600) beside
  console.db on its first pass, and writes `alert-engine.beat` there after
  every pass that commits.
- The first `GET /fleet/alerts` creates the webhook signing key (a `keys`
  row, `alert-sign`).
- Store requests: the console makes the same conditional `alerts/boxes/`
  LIST and GET requests the watcher made, once a minute. It also makes
  conditional GETs of the heartbeats and `status/fleet.json` every 5th
  pass, about 288 times a day for each box. No new objects.

**The old watcher covers the transition.** Until the console rolls, it
reads every rule in `alerts/boxes/<box>.json` and mails operators about
each one, including `disk_eta`. Roll the console immediately after its
boxes. Until then, flagship's warnings reach operators by the watcher's
email only, not SNS.

## Order

Roll dev first, then flagship (memory `roll-order-dev-first`). Roll each
deployment's boxes before its console.

1. Dev boxes: carlos-dev-ie (the console box, i-05498eada6f0afd23),
   carlos-dev-ie-b (i-046c7fe43620944bc), carlos-dev-uk
   (i-009d593f451cfd562).
2. Dev console.
3. Dev checks (below), then the quick Slack check.
4. `CARLOS_ALERT_ENGINE_BEAT` on the dev console box (below).
5. The live witness, if Paul wants it before flagship (below).
6. Flagship boxes, then the flagship console, then the same checks and the
   same `host.env` step on the flagship console box (i-092c0c1eea75723cb,
   eu-west-1, profile `keymail`).

## Checks after each console roll

1. `/fleet/alerts` loads for an operator. Every operator has an email
   connector marked "Added for <their address>" with status On.
2. The operator dashboard's "Alert checks" job ran in the last minute, is
   not Failed, and has no note. If no usable connector reaches an operator,
   the job shows a note naming that operator.
3. On the console box: `ls -l <dir of CONSOLE_DB>/alert-connectors.key`
   shows a 32-byte 0600 file, and `stat -c %y <dir>/alert-engine.beat`
   moves forward every minute. The directory is
   `/data/console` unless the console unit sets `CONSOLE_DB`.
4. Back up `alert-connectors.key` off the box. It is not in the Litestream
   replica, by design. Without it, a restore from the replica makes every
   Slack and webhook connector need its URL entered again. Where it lives
   (1Password beside the secrets key, say) is Paul's call.
5. Nothing new in the journal: `journalctl -u console --since -10min | grep
   'alert engine'` shows no repeating error. (Use the console's real unit
   name; on dev it is `console.service`.)

## `CARLOS_ALERT_ENGINE_BEAT` on each console box

Set `CARLOS_ALERT_ENGINE_BEAT=/data/console/alert-engine.beat` in
`/etc/carlos/host.env` on the box that runs the console, and restart the
agent. If the console unit sets `CONSOLE_DB`, use `alert-engine.beat` in that
directory instead. Each deployment is its own go:

- **Dev.** Account 640012953448, region eu-west-1, profile `kass` (works
  with the sandbox on). Box carlos-dev-ie, i-05498eada6f0afd23, console
  platform.dev.carlosframework.com.
- **Flagship.** Account 271376211898, region eu-west-1, profile `keymail`
  (an assumed role: run it with the sandbox off). Box i-092c0c1eea75723cb,
  console console.carloku.com.

Both are reached as root over SSM. The change on each is one `host.env` line
and one restart of `carlos-edge`; there is no AWS resource change.

Do it **after** the console has rolled and the beat file exists. An agent
watching a beat that never appears fires `engine_silent` through the box's
own sinks 10 minutes after it starts, which on flagship is a real SNS email.

Before setting it, check the agent's user can see the file. The agent runs
as `carlos` (carlos-edge.service), and only needs to stat it:

    runuser -u carlos -- stat -c '%U %a %y' /data/console/alert-engine.beat

If that fails with "Permission denied", do not set the variable. The agent
would treat the beat as missing and raise an alert. Report it instead. The
console's directory permissions need a decision first.

Then:

    cp -p /etc/carlos/host.env /etc/carlos/host.env.bak-$(date +%Y%m%d)-enginebeat
    [ -z "$(tail -c1 /etc/carlos/host.env)" ] || printf '\n' >>/etc/carlos/host.env
    printf '%s\n' 'CARLOS_ALERT_ENGINE_BEAT=/data/console/alert-engine.beat' >>/etc/carlos/host.env
    tail -n 3 /etc/carlos/host.env
    systemctl restart carlos-edge

The `tail -c1` line adds a newline first if the file does not end in one, so
the new line cannot fuse onto the last one. `tail -n 3` shows the result
before the restart.

Use the same edge restart as a platform roll. Check that `carlos status
--live` shows `engine-beat=on` for the console box and that no new
`engine_silent` alert fires in the next 15 minutes. `engine-beat=off (agent
runs as root, so the backstop is off)` would mean the agent runs as root,
which no box does today.

Optionally, after this, point a box's `CARLOS_ALERT_WEBHOOK` at a Slack
incoming webhook so `disk` and `engine_silent` reach Slack too. That is one
more `host.env` line and agent restart per box, and its own go.

## Other console deployments

Only dev and flagship are in scope for this roll. Another operator's console,
or a deployment run by its owner, is not rolled here. When one takes this
release, its console starts the alert engine on its first run (unless it runs
with host claims), seeds an already-confirmed email connector for each of its
operators, and starts sending them engine mail; its boxes' own sinks narrow
to `disk` and `engine_silent` at the same time. Its operators set
`CARLOS_ALERT_ENGINE_BEAT` themselves, by the steps above.

## Quick check: the Slack test message (dev)

Scope for the go: the dev console (platform.dev.carlosframework.com, dev
account 640012953448, eu-west-1). One Slack incoming webhook that Paul
creates in a channel of his choice. No AWS change.

1. On `/fleet/alerts`, add a Slack connector named, for example, `dev
   alerts`, with that URL.
2. The page says a test message with a confirm link went to Slack. The
   message arrives in the channel within a few seconds.
3. Open the link. The page shows a Confirm button and does nothing else.
   Press it: "Confirmed. Alerts now go to dev alerts." The connector shows On.
4. Press "Send test". A second message arrives.

This checks Slack delivery, URL sealing, the Slack request body and the
confirmation token. It leaves a connector that receives every dev fleet
alert, which the witness below needs. To clean it up, delete the connector
on the page and the webhook in Slack.

## Live witness: the disk forecast end to end (dev, needs Paul's go)

**Purpose.** Follow a real forecast from a box's disk to Slack and through
its clear: the trend fit, the 2 hour hold, the box's alert object, the
engine's 5 minute group window and the clear.

**Scope.**

- Account and region: dev, 640012953448, eu-west-2.
- Box: one dev box, carlos-dev-uk (i-009d593f451cfd562), the witness box
  below, profile `kass`, reached as root over SSM. It is the dev box with
  the least traffic. First check `/fleet/metrics` on the dev console lists
  it as reporting; if it is gone or silent, stop and ask rather than switch
  boxes.
- Changes on that box only:
  - a scratch file `/data/tmp/fleet-alerts-witness`, growing 50 MiB every
    10 minutes, capped at 2 GiB;
  - a transient systemd timer and service, `fleet-alerts-witness`, made with
    `systemd-run` (nothing written to `/etc/systemd`);
  - one line in `/etc/carlos/host.env`:
    `CARLOS_ALERT_DISK_ETA_HOURS=100000`, so any growth at all counts as on
    course to fill;
  - two restarts of `carlos-edge`, one to start and one to clean up.
- Messages: one Slack message to the dev connector on fire and one on
  clear. Each operator's email connector on the dev console gets the same
  two emails.
- Traffic effects: two edge restarts on the witness box, each the same as a
  platform roll's. At the last check, the witness box carried the least
  traffic of the dev boxes, on the far side of the test app.
- Cost: about 1.3 GB written to the box's EBS volume and deleted again, a
  little CPU for `/dev/urandom`. No new bucket objects: the box's alert
  object is written twice (fire, clear), as for any alert.
- Duration: about 6 hours 10 minutes.

**Before starting.** On the witness box, as root:

    df -B1 --output=size,avail,pcent /data   # need 10 GiB free or more, and use under 80%
    test -e /data/tmp && echo exists || echo absent   # write this down
    grep -n '^CARLOS_ALERT_DISK_ETA_HOURS=\|^CARLOS_ALERT_DISK_PCT=' /etc/carlos/host.env   # expect nothing
    systemctl is-active carlos-edge

Under these bounds, the file stops at just over 2 GiB. The cap is checked
before each write, so one last 50 MiB write can pass it, making 2.05 GiB the
maximum. With 10 GiB free or more and use under 80%, the disk peaks at 84.1%
at most, reached at a 50 GiB volume, under the `disk` rule's 90%. On a
smaller margin the `disk` rule would fire and page through the box's own
sinks, so do not start. If `CARLOS_ALERT_DISK_ETA_HOURS` is already set, or
`CARLOS_ALERT_DISK_PCT` lowers the `disk` threshold, stop and ask.

**Start (T0).** On the witness box, as root, in one go so the agent's restart
and the first write are within a minute of each other:

    cp -p /etc/carlos/host.env /etc/carlos/host.env.bak-fleet-alerts-witness
    [ -z "$(tail -c1 /etc/carlos/host.env)" ] || printf '\n' >>/etc/carlos/host.env
    printf '%s\n' 'CARLOS_ALERT_DISK_ETA_HOURS=100000' >>/etc/carlos/host.env
    mkdir -p /data/tmp
    systemctl restart carlos-edge
    systemd-run --unit=fleet-alerts-witness --on-active=1s --on-unit-active=10min \
      /bin/sh -c 'f=/data/tmp/fleet-alerts-witness; s=$(stat -c %s "$f" 2>/dev/null || echo 0); if [ "$s" -lt 2147483648 ]; then head -c 52428800 /dev/urandom >>"$f"; fi'

`--on-active=1s` makes the first write at once; `--on-unit-active` alone
would never start, because the service has never run. Random bytes, not
zeros, so a compressing filesystem still counts them.

**What to expect.** The restart empties the agent's in-memory readings, so
every reading after T0 is part of the growth:

| When | What |
|---|---|
| T0 to T0+2h | No forecast is available. The forecast needs 2 hours of readings. |
| T0+2h | The forecast reports growth. `disk_full_eta_hours` appears in the witness box's heartbeat (within 5 minutes). The 2 hour hold starts. |
| T0+4h | `disk_eta` fires on the box and its alert object is written. The box's own sinks do not page: it is a warning. |
| T0+4h, within a minute | The engine opens the incident. `/fleet/alerts/history` shows it open. |
| about T0+4h05m | One Slack message: the disk full forecast warning for the witness box, with the incident and snooze links. Allow up to T0+4h08m for the engine's minute passes. |

If nothing arrives by T0+4h20m: read the witness box's
`alerts/boxes/<box>.json` for `disk_eta`, the "Alert checks" job on the
dashboard, and the console journal, before changing anything.

**Cleanup (T1, after the Slack message).** On the witness box, as root:

    systemctl stop fleet-alerts-witness.timer fleet-alerts-witness.service
    rm -f /data/tmp/fleet-alerts-witness
    rmdir /data/tmp          # only if the "before" check said absent
    sed -i '/^CARLOS_ALERT_DISK_ETA_HOURS=100000$/d' /etc/carlos/host.env
    diff /etc/carlos/host.env.bak-fleet-alerts-witness /etc/carlos/host.env && rm /etc/carlos/host.env.bak-fleet-alerts-witness
    systemctl restart carlos-edge

Removing the one line, rather than copying the backup back, keeps any other
edit made to `host.env` in the meantime. If `diff` shows a difference, keep
the backup and report it. The one expected difference is a trailing newline
the start step added, when the file had none; `diff` reports it as "No
newline at end of file".

**After cleanup, expect a clear about 2 hours later** (T1+2h, Slack within 2
minutes after). The restart empties the readings again, `disk_eta` stays firing
across it (its state is saved in `/data/monitor/alerts.json`), and the first
verdict, 2 hours on, sees no growth and clears it. One Slack message says it
cleared; History shows the incident closed. If the box's ordinary growth
reads as a trend instead, the threshold is back at 72 hours and the clear
comes when the forecast passes 108 hours, which a box with ordinary log
growth does on that first verdict.

If there is no clear by T1+2h20m, report it with what the witness box's
`alerts/boxes/<box>.json`, `/fleet/alerts/history` and the
"Alert checks" job show. Do not edit the box's alert state
(`/data/monitor/alerts.json`), the bucket object or the console's tables to
force a clear.

**Verification after cleanup.** `systemctl status fleet-alerts-witness.timer`
says the unit is not found; `/data/tmp/fleet-alerts-witness` does not exist;
`host.env` matches the "before" state, apart from a trailing newline the
start step may have added; `carlos status --live` shows the witness box
reporting on the current release; and History shows one incident created
by the witness, a disk forecast incident for the witness box, opened and
cleared.

**Abort at any time** with the cleanup block. This witness sends nothing
before T0+4h. After the fire, the clear follows about 2 hours after
cleanup, as described above.
