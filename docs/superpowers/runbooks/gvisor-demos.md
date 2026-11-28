# gVisor demos rollout

Set `CARLOS_EXEC_SANDBOX=gvisor` only on a box where `carlos status --layout` already displays the exec-sandbox line. A binary without exec-sandbox support cannot enforce this setting. A bootstrap or reimage from a release pointer that predates this change with gvisor retained is outside this rollout. Keep this setting in internal operator material.

This rollout covers the dev demo box. The flagship is out of scope. A demo box
must set `CARLOS_EXEC_SANDBOX` to `gvisor` or `systemd`. Unset or `auto` admits
no demos and no builds, and the box's exec-sandbox line in `carlos status
--layout` reads `unset on a demo box`.

## Before and after the release that requires an explicit sandbox

That release still reaches the flagship, so its demo box must say `systemd`
before it rolls.

On the flagship demo box, through SSM and as root, before the release rolls:

1. Back up the file: `cp -p /etc/carlos/host.env /etc/carlos/host.env.bak-<date>`.
2. Append the line: `printf 'CARLOS_EXEC_SANDBOX=systemd\n' >> /etc/carlos/host.env`.
3. Check that the line is there once and the file is still root's with mode
   0600: `grep -c '^CARLOS_EXEC_SANDBOX=' /etc/carlos/host.env` prints `1`,
   and `stat -c '%U %a' /etc/carlos/host.env` prints `root 600`.
4. Roll the box before the console. If the console rolls first, expect one
   demo_sandbox incident until the box reports `systemd`.

On dev, right after the roll, set the intent to match the dev box, which
already says `gvisor`:

```sh
carlos system demos sandbox-intent gvisor
```

Run `carlos auth login` and approve it first: the command must run within
5 minutes of the confirmation you give at that approval. Until the intent says `gvisor`,
demo_sandbox fires for the dev box.

## Prepare the release and approval

Get approval for the release version and rollout window. Use one live window and one release line. Before release, require the privileged verification for the merged commit. This runbook does not authorize running that verification.

Before changing any dev resource, domain or host configuration, present the
actual account, region, box, domain and bucket. List the release and channel,
every object key, the host.env edit, and each service restart. Include permissions,
traffic effects, duration, expected cost, cleanup and verification. Reuse an
existing approval only if it covers that exact scope. A designated runner scope
does not authorize changes to the dev box. Do not perform these steps until the
scoped approval is recorded.

In the release checkout, run the helper against the existing cut directory:

```sh
go run ./cmd/runsc-assets -out <existing-cut-artifact-directory>
```

Run it before the existing cut generates and signs `SHA256SUMS.txt` or attaches
assets to the GitHub release. The helper reads the embedded lock, checks each
upstream `.tar.zstd` archive's SHA512 before extraction, then checks each member's
SHA256. It writes ten executable files, five for each of `linux-arm64` and
`linux-amd64`. It refuses existing output names; use an unoccupied cut directory
for a retry. It never executes a runtime member.

| Installed member | Release asset, for each platform `<plat>` |
| --- | --- |
| `runsc` | `runsc-<plat>` |
| `gvisor-bin/gvisor_sentry` | `gvisor-sentry-<plat>` |
| `gvisor-bin/runsc-fd-parking` | `runsc-fd-parking-<plat>` |
| `gvisor-bin/gvisor-proc-umounter` | `gvisor-proc-umounter-<plat>` |
| `gvisor-bin/gvisor-sentry-prewarmer` | `gvisor-sentry-prewarmer-<plat>` |

Verify all ten assets appear in the signed sums and match the release checkout's
`internal/execsandbox/runsc.lock.json`. For each platform, sort the lock's members
by relative path and hash the manifest with SHA256. Each line is
`<sha256><two spaces><relative path>\n`, including its final newline. This is the
set ID; it is not the hash of runsc alone.

Every member has its own object at `bootstrap/router/runsc-<setid>/<asset>`.
The console mirrors a complete advertised set for each supported Linux platform
reported by the fleet before promoting the system pointer. It derives the set ID
from the target release's signed sums, so an older console with runtime-asset support can mirror a newer runtime set. Historical releases with no runtime assets and `--file` uploads do not
mirror a runtime. A partial set, a missing advertised asset, or a checksum or
signature failure stops the update.

If the console does not support runtime-asset mirroring, copy
all five verified members for the dev box's platform once, within the approved
dev bucket scope. Record the five full keys and each read-back SHA256. Verify
those hashes against both the signed sums and the target lock. Do not record
credentials. These are content-addressed objects: never overwrite different
bytes under an existing key.

Before releasing to the dev demo box, confirm that it can read all five objects through its configured store access or bucket role, and verify the returned bytes against the target runtime set. A successful upload or a read using the release agent's
credentials does not prove box access. If this check fails, stop and ask. Changing
the store door or its permissions is a spec change, not part of this rollout.

## Roll the dev box

The file `/etc/carlos/host.env` must be a root-owned regular file under 1 MiB.

1. Roll the release with exec-sandbox support while the box still uses systemd. Wait for adoption and
   for `/opt/carlos/system/router/journal.json` to be absent. Check the newly
   installed release and the exec-sandbox line in `carlos status --layout`.
2. Verify that the guard executor `/opt/carlos/system/guard/carlos` and both
   trigger files, `/var/lib/carlos-claims/authority/exec/census.json` and
   `/opt/carlos/system/guard/moves`, are absent, including dangling symlinks.
   Verify that the installed `carlos-system-recover.service` is the current unit from the release with exec-sandbox support and is the effective unit. Stop on a mismatch.
3. Restart `carlos-instance-control.service` while still in systemd mode.
   Control reads `/etc/carlos/host.env` only at startup. Adoption alone does not
   refresh its environment or establish that the running controller is aware.
   Confirm Ready and the systemd status, then drain the old run family and prove
   its processes are gone before switching.
4. Set `CARLOS_EXEC_SANDBOX=gvisor` in root-owned `/etc/carlos/host.env`. Restart
   control and the agent under the approved deployment procedure. Control's
   startup runs `carlos-runsc.service`, which installs the complete pinned set.
   Do not infer a restart from a changed symlink.
5. Check that the box reports Ready, then check the gVisor probe and all five installed member hashes against the target lock. Check the box's exec-sandbox line and the instance-sandbox column. A start refusal is a failed rollout; do not bypass it or fall back
   silently to systemd.
6. Create a demo and build the full private-module demo starter under gVisor.
   Prove `Worker.Initialize` completes under gVisor, then wake and claim the
   demo. These dev witnesses, including the deferred claim witness, are required before calling the rollout verified. Record the demo, build,
   instance and claim results, and the claimed app's response version.
7. Verify `X-Carlos-Version` over a successful response from the newly built
   release using the correct destination and a fresh request. Record the release
   and commit, probe result, box and instance status, and the runtime set ID.
   A stale local binary, cached DNS answer or old demo is not this witness.

Use the console API and `carlos` CLI for routine administration. The scoped
host.env and service changes above belong to platform rollout work. Do not
replace a missing member-facing command with an unrecorded box operation.

## Roll back

After switching a box back to systemd, do not delete leftover gVisor files by hand. Restart instance control and wait until `carlos status --layout` shows the box ready: the drain removes those files after it proves the gVisor unit stopped. While they remain, the readiness sweep stops that instance's native unit.

Set `CARLOS_EXEC_SANDBOX=systemd` in root-owned `/etc/carlos/host.env`, then restart control and the agent. Drain the gVisor run family and prove its processes are gone. Verify that the box and instance status report Ready and systemd before rolling back below the minimum release that supports exec-sandbox, if an older release is needed. Do not roll an
unaware binary onto a box that still has gvisor configured.

Add a separate bootstrap-script check that refuses a bootstrap or reimage from a release pointer that predates this change when gvisor is retained. Do not reopen the design or include this check in the rollout.
