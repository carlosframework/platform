# The box-local pusher: arming, rotation and disarming

The box-local pusher sends Apple push notifications for apps granted a
topic (design `docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`,
plan `docs/superpowers/plans/2026-11-20-platform-push-submission.md`). It
runs as `carlos-pusher.service`, under its own user `carlos-pusher`, and
holds an Apple APNs auth key (`.p8`) that no instance can read. An instance
posts each push to `POST /v1/push` on its own control socket; the agent
stamps it with the socket's route and hands it to the pusher, which checks
the app's grant and the instance's rate, signs a provider token and sends it
to Apple. Apple's answer comes back unchanged.

The pusher holds no AWS credential and reads no bucket. Its whole authority
is two files an operator writes by hand into `/etc/carlos-pusher` (`0750
root:carlos-pusher`, which uid `carlos` cannot traverse):

- `AuthKey_<KEYID>.p8`, the key exactly as Apple ships it;
- `apns.conf`, the grant file, which says which key serves which topics and
  which `(account, app)` may use which topic.

Until `apns.conf` exists nothing listens: `carlos-pusher-arm.path` starts
the socket only then. So the key goes in first and the grant file last.

Everything here is a production change. Arming the boxes that host Equipo
was approved by Paul on 2026-11-20 (spec §11 item 4): two files per box, no
AWS resource, no IAM, no cost, cleanup is "Disarming a box" below. That
approval holds only for a box with no flat, foreign or external instance
(Paul, 2026-12-07; "No flat instance on the box" below). Anything wider
needs scoped approval first (AGENTS.md, "Production infrastructure needs
scoped approval").

**Never** put the `.p8` in a repository, a chat, a ticket, an SSM parameter,
`user_data`, the bucket, tofu state or a log. Device tokens and payloads are
never logged by the agent or the pusher, nor anything derived from them; do
not add a debug line that logs one.

## Before you start

- The platform release carrying the pusher is rolled to the boxes that host
  the app, and the console is deployed and restarted (`curl /api/version`).
  Your own `carlos` CLI is updated to it.
- The boxes: `carlos instances --app equipo` lists the app's instances; the
  boxes that host them are the ones to arm. `carlos push status --app
  equipo` lists them as "not set up" until they are.
- The app's account sqid, from `carlos apps`.
- The key in Apple's portal. For Equipo: "Oficina Equipo Push Production",
  key ID `NS36T57NS4`, team ID `9U4A84C4WK`, production only, topic
  `works.oficina.equipo` only. Apple lets a `.p8` be downloaded once.

### No flat instance on the box

Do not arm push on a box that runs **any** flat instance, of any app, not
only the granted one, until every one of them is nested or moved off the box
(Paul, 2026-12-07). The reason is the residual the design states (spec §6):
on a box with a flat instance, a compromised flat instance can read any
instance's admin token on that box, nested ones included, and submit pushes
as that instance, within its granted topics and rate. Nesting the granted
app does not close it; only a box with no flat instance does.

Foreign and external instances count too. They share the agent's user and
its view of `/data` as a flat instance does, and the box says so itself:
`carlos status --layout` ends with "<box> runs nested instances beside
flat, foreign or external ones ... Nested isolation on this box is not in
force until none of those remains."

So, for each box to be armed, `carlos status --layout` must show:

- no row of that box whose layout is `flat`, `foreign` or `external`;
- no such warning naming the box.

An `alias` row is not an instance and does not count. Check again right
before step 2.4, the grant file: arming starts there.

## 1. Keep one copy of the key, off every repository

Download the `.p8` once from Apple's portal to
`~/oficina-keys/AuthKey_NS36T57NS4.p8` on the Mac (`chmod 600`;
`~/oficina-keys` is where Oficina keeps keys outside any repository). Apple
will not let it be downloaded again, so this copy is the backup; a
password-manager copy as well is wise. It cannot go straight to the box: the
portal downloads to the browser's machine.

## 2. Arm each box that hosts the app's routes

1. Open an **interactive** Session Manager shell, never Run Command (whose
   parameters are stored and listable). First check that session logging
   will not record the paste: the account's Session Manager preferences have
   no S3 or CloudWatch session logging, or do not log input.
2. Check the release made the directory:

   ```sh
   ls -ld /etc/carlos-pusher      # drwxr-x--- root carlos-pusher
   ```

3. **The key**, with echo off. On the Mac, `pbcopy <
   ~/oficina-keys/AuthKey_NS36T57NS4.p8`. On the box:

   ```sh
   stty -echo; sudo install -m 0640 -o root -g carlos-pusher /dev/stdin /etc/carlos-pusher/AuthKey_NS36T57NS4.p8; stty echo
   ```

   Paste, press Enter, then Ctrl-D. On the Mac, clear the clipboard
   (`pbcopy </dev/null`).
4. **Then the grant file**, which arms the box (its existence starts the
   socket). First run `carlos status --layout` once more. If it shows any
   `flat`, `foreign` or `external` row for this box, or the "Nested
   isolation on this box is not in force" warning, stop here: the key alone
   arms nothing ("No flat instance on the box" above).

   ```sh
   printf 'key NS36T57NS4 9U4A84C4WK production works.oficina.equipo\ngrant %s/equipo works.oficina.equipo\n' '<sqid>' \
     | sudo install -m 0640 -o root -g carlos-pusher /dev/stdin /etc/carlos-pusher/apns.conf
   ```

5. Check it:

   ```sh
   systemctl is-active carlos-pusher.socket          # active
   sudo journalctl -u carlos-pusher --no-pager | tail
   ```

   The pusher starts on the first connection; the agent's status tick makes
   one within five minutes, the journal shows `the grant file loaded: 1
   keys, 1 grants` and no `ALERT`, and `carlos push status --app equipo`
   shows the box `set up`. "Set up" means the pusher loaded its files; it
   does not say which apps are granted, which the console cannot read.

## The grant file

```
# key <key-id> <team-id> <environment> <topic> [<topic> ...]
key NS36T57NS4 9U4A84C4WK production works.oficina.equipo
# grant <account-sqid>/<app> <topic>
grant <sqid>/equipo works.oficina.equipo
```

- A `key` line names a `.p8` in the same directory by its ID
  (`AuthKey_<ID>.p8`). Key and team IDs are ten uppercase letters and
  digits; the environment is `production` or `development` (TestFlight and
  App Store builds use `production`, Xcode debug builds `development`).
  Topics are bundle IDs. A Live Activity topic
  (`<bundle>.push-type.liveactivity`) is allowed wherever its bundle is, so
  it is never written here.
- A `grant` line names an account sqid, an app, and a topic some `key` line
  carries.
- Two keys may not cover the same (environment, topic). At most 16 keys and
  1,000 grants.
- Both files must be `0640 root:carlos-pusher`. The pusher refuses the whole
  file on any line it cannot read, a missing or unreadable `.p8`, or the
  wrong owner or mode: every push is then answered `503
  PUSHER_UNAVAILABLE`, the box reports the pusher not set up, and the
  journal has an `ALERT` line (at most one a minute). Fix the file; nothing
  else is needed.
- The pusher re-reads both files within five seconds of a change, and at
  once on `sudo systemctl kill -s HUP carlos-pusher.service`, with no
  restart. A grant-only edit keeps the connection to Apple and the provider
  token. A change to a key line's topics or environment, or a replaced
  `.p8`, opens a new connection and closes the old one (Apple fixes a
  connection's key and topics when it opens).
- **Adding a topic to a key.** Add the topic to the key in Apple's portal
  first, then to the key line. In that order, the new connection the edit
  opens carries the new topic.

## 3. A new or replaced box

A box that is launched or replaced has neither file, so nothing on it
listens and every push from an instance on it is answered `503
PUSHER_UNAVAILABLE` until it is armed with step 2. `carlos push status`
shows it "not set up".

## 4. Rotation

Both keys stay valid at Apple until the old one is revoked, so rotation needs
no overlap on the box.

1. Create the new key in Apple's portal with the same topics; download it
   once to `~/oficina-keys` (step 1).
2. On every armed box: install the new `.p8` (step 2.3, with its name), then
   change the `key` line's ID to the new one in one write (step 2.4, with
   the new ID).
3. Confirm every box still shows `set up`, the journal shows the file loaded
   with no `ALERT`, and one push succeeds.
4. Revoke the old key in Apple's portal, and on every box delete its `.p8`:

   ```sh
   sudo rm -f /etc/carlos-pusher/AuthKey_<OLDID>.p8
   ```

## 5. After a platform roll

The roll replaces the `carlos` binary, and a running pusher keeps the old
one until it restarts. On every armed box, after the roll:

```sh
sudo systemctl restart carlos-pusher.service
sudo journalctl -u carlos-pusher --no-pager | tail
```

A box whose pusher is not armed has nothing running to restart.

## 6. Pausing an app

`carlos push pause --app <app>` (platform operators only) writes the app's
pause record and announces it; each box's agent normally reads it within
seconds and answers the app's instances `429 PAUSED` until `carlos push
resume --app <app>`. A box whose agent cannot read the record keeps the last
value it read, and an agent that has never read it treats the app as not
paused. For a brake that depends on nothing but the box, disarm it (step 7).

## 7. Disarming a box

```sh
sudo rm -f /etc/carlos-pusher/apns.conf && sudo systemctl stop carlos-pusher.socket carlos-pusher.service
sudo rm -f /etc/carlos-pusher/AuthKey_NS36T57NS4.p8
```

For any key, let root expand the glob, since your own shell cannot read the
directory:

```sh
sudo sh -c 'rm -f /etc/carlos-pusher/AuthKey_*.p8'
```

Then `sudo ls -la /etc/carlos-pusher` must list no `.p8` and no
`apns.conf`. Revoke the key in Apple's portal only if it may have leaked.

## What the pusher can reach

`IPAddressDeny=any`, then `IPAddressAllow=` localhost and the ranges Apple
publishes for its services: `17.0.0.0/8`, `2403:300::/32`, `2620:149::/32`
and `2a01:b740::/32`. Loopback is an exception, not nothing: a service
listening on `127.0.0.1` is reachable from the pusher as from any local
process. IMDS is outside every allowed range.

**Not yet verified on a real box image** (spec §9 item 1): that
`api.push.apple.com` resolves under this allow-list. If the image's resolver
is not on loopback, the pusher cannot resolve Apple's name, every push is
`503 APNS_UNAVAILABLE`, and the journal's `ALERT` line says the push could
not be sent. Check it on the first box you arm:

```sh
sudo systemd-run --pty --wait -p User=carlos-pusher -p IPAddressDeny=any \
  -p 'IPAddressAllow=localhost 17.0.0.0/8 2403:300::/32 2620:149::/32 2a01:b740::/32' \
  getent hosts api.push.apple.com
```

It must print an address. If it does not, stop and report it: the resolver's
address is added to the unit after review, never widened by hand.
