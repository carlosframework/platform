# Rootfs apps, Plan 2: dev-box verification checklist

This is Task 10's checklist. The implementer wrote the witness (`cmd/rootfswitness`), its unit test and this file, and ran nothing against a deployment or a box. The operator, or the harness session, runs Steps 2 to 6 on the dev e2e fleet box inside Paul's ruling R10 (approved 2026-10-24: one new t4g.small, arm64, dev account, AWS profile `kass`, region eu-west-1, as a fleet box with its fleet token, a store bucket and an IAM user, all deleted after the checks; the same box Plan 4 Task 11 uses). A different account, region, resource type, cost or duration needs a fresh approval from Paul.

**Where this may run.** Only against the dev console, `https://platform.dev.carlosframework.com`, and the one R10 box. Nothing here may reach flagship (`console.carloku.com`) or any other dev box: sophie-knitting `i-05498eada6f0afd23`, leo-climbing `i-046c7fe43620944bc`, dennis-stenciling `i-009d593f451cfd562`. Every workstation `carlos` command below carries `--console https://platform.dev.carlosframework.com` explicitly (an explicit `--console` is authoritative: it uses that console's credential or fails, and never falls back to another one), every `aws` command carries `--profile kass --region eu-west-1`, and every box session opens with the box preamble (defined before Step 2), which ends the session unless the instance id equals the R10 id. If any check in 2.0 or 3.0 fails, stop and ask Paul.

**Lifetime.** The R10 box is torn down at the end of this run, and in any case no later than 24 h after it was launched (Step 6 gives the exact commands). It is tagged `ttl=24h` and `expires=<launch time + 24 h, UTC>` at launch (checked in 2.0). If Plan 4 Task 11 is going to use the same box inside that window, the teardown is handed to it in the run record below, with the expiry; otherwise the box is terminated here.

**Clean up promptly.** The witness answers `/facts` on the public dev apps host to anyone who asks, and it reports mounts, uids, paths and the box's addresses. Do not leave it running between sessions: finish the checks you started, then run Step 6 (or at least `carlos remove` of the witness row, 6.1) the same day.

Each check has its command, what to expect, and two lines to fill in: `Result:` (the output, pasted) and `Verdict:` (pass, fail, or not run with the reason). The filled-in file is committed as a second commit.

Run record:

| Item | Value |
| --- | --- |
| Operator / session | claude (Opus 5.5), the Task 10 operator session Paul asked for on 2026-10-25; no subagents |
| Date | 2026-10-26, 10:38Z to 11:09Z |
| Branch commit running on the box | No branch build (P2 resolved). The dev release v0.28.18 (tag 98ac1088 on 6ddb3333): `/opt/carlos/carlos` sha256 `a76862ff24c83988b5522534c9a32ac4071bdf770a73dc6d62cb881405c705a3`, fetched from the GitHub release and checked. The witness and `rootfsimage.test` were built from main `ddf3b929`. |
| Box instance id and fleet | `i-0bd176d779f8d0c2f`, fleet `r10w`, box `box-1` (shown by its logs as `frances-cartography`) |
| Dev console | `https://platform.dev.carlosframework.com` (fixed; anything else: stop) |
| Dev AWS account id (`aws sts get-caller-identity --profile kass`) | `640012953448` |
| R10 box instance id (`<r10-id>`) | `i-0bd176d779f8d0c2f` (t4g.small, ami-071babd89cea53fa3, subnet-0975dda9ac0e65347, SG `sg-06fea439e5b3b092c` `carlos-r10w-box`: no inbound, egress tcp 443 only; instance profile `carlos-root-runner`) |
| R10 box launch time (UTC) and `expires` tag value | 2026-10-26T10:40:13Z; `expires=2026-10-27T10:39Z`, `ttl=24h`, `purpose=rootfs-apps-r10` |
| Teardown owner (this run, or Plan 4 Task 11 with its deadline) | This run. Done: terminated 2026-10-26 ~11:08Z, 23.5 h before `expires` |
| Account (`<acct>`, the sqid; ops is `bab`) | `bab` |
| Fleet (`<fleet>`) | `r10w` |
| Dev apps domain (`<dev apps domain>`) | `dev.carlosframework.com` |
| Witness host (`witness.<dev apps domain>`; `<host>` below) | `witness.dev.carlosframework.com` |
| Instance id of the host (`<iid>`: the host itself when it is 40 bytes or fewer, else `_` + first 22 bytes + `-` + 16 hex of its sha256) | `witness.dev.carlosframework.com` (31 bytes) |
| Dev deployment bucket (`<dev bucket>`: where the console writes releases) | `carlos-dev-640012953448` |
| The box's store bucket and IAM user (`<box bucket>`, `<box iam user>`) | `carlos-r10w-fleet-640012953448`, `carlos-remote-host-r10w` (from `infra/modules/region-remote-host` in a throwaway tofu root, local state, `prevent_destroy` removed in the copy) |
| Flat test row host of 5.1 | `flatchk.dev.carlosframework.com` |
| `systemctl --version` (first line) | `systemd 257 (257.13-1~deb13u1)` |
| `uname -r` | `6.12.96+deb13-cloud-arm64` |

### Run findings and deviations (2026-10-26)

**F3 (blocker, Plan 2): no rootfs instance can start on a box.**
- Every rootfs row the activator wakes is hibernating, so every one is planned. `rollout.Managed` (`internal/rollout/policy.go:161`) is `Adoptable && Hibernate`, and `ActivatorManaged` requires `Hibernate`.
- A planned wake starts through `runPlanned` (`wakeplan.go:388`), then `startPinnedAt` (`swaphold.go:437`), then `StartStaged` (`genbackend.go:230`). The overlap swap's `spawnSuccessor` (`swap.go:398`) uses `StartStaged` too.
- `StartStaged` has no `Runtime == RuntimeRootfsV1` branch. Task 9 added the rootfs dispatch to `Start`, `StartGen` and `StartGenExe` only (`backend_exec.go:1871-1930`).
- For a nested row, `StartStaged` calls `spawnUnitFrom`, whose `nestedGate` (`backend_exec.go:2740`) refuses with `activator: a rootfs instance does not start through a binary unit`. That happens before `rootfsGates`, so C01, C02, C04 and C05, root's digest 403 and every start-time fact are unreachable. It also happens after the wake took the lease and checked for a replica.
- `TestARootfsSwapOrHoldOnARefusingBoxIsARefusal` pins this refusal as intended. No test has a planned wake reach `startRootfs`.
- Seen on every wake: 4.1, 5.3 and 5.4.

**F2 (same cause, the flat arm): a flat rootfs row executes the image file.**
- `StartStaged`'s flat arm calls `spawnChildFrom(g.StagedPath)`. It took the lease, booted fresh, set the row's cgroup, then ran `fork/exec /opt/carlos/versions/w1/witness: permission denied` (5.1).
- RFS-2-C01 never fires. Only root's 0644 staging of the image stops the exec.

**F1 (bootstrap): a fresh `bootstrap -offcloud` box cannot reach its control socket.**
- systemd creates `/run/carlos-control` for `carlos-instance-control.socket` as `root:root 0750`.
- Bootstrap writes `/etc/tmpfiles.d/carlos.conf` (`d /run/carlos-control 0750 root carlos`) but never runs `systemd-tmpfiles --create`.
- So the agent logs `instance control socket /run/carlos-control/control.sock: ... connect: permission denied (nested wakes refuse until the channel answers)` and `layout: ... isolation not ready`. This lasts until a reboot or a manual `systemd-tmpfiles --create /etc/tmpfiles.d/carlos.conf`, which this run did (D3).
- It likely affects every freshly bootstrapped box, fleet BYO boxes included.

**Observations (not findings).**
- O1: `/ready` and `/ready/rootfs` cannot be read with curl. The control service accepts only the agent's MainPID as its peer, and resets any other client.
- O2: on an empty fresh box, `carlos add --hibernate` mints a flat row: no layout intent is recorded and no nested row exists as evidence (`cli.go` `addMintsNested`). The layout pass then refuses to move it (`db is missing`). Re-adding with explicit nested `--socket`/`--db` left a `/data/<host>.env` note in `status --layout`.
- O3: after `remove` and re-`add`, the row's `version` stayed empty while the live link already named w1. Every wake answered `no build is installed for this instance yet`, and root's adopt pass did not stamp the row. Promoting w3 and then w1 fixed it (D4).
- O4: a TCP connect to an address the slice denies times out. It does not return EPERM.
- O5: `systemctl set-property --runtime <slice> IPAddressAllow=` leaves an empty drop-in rather than none.
- O6: a wake onto a tampered staged image was not refused by the planner (F3's refusal came first). This is unverified either way.
- O7: once w1 shipped with `--hibernate`, every later ship needed `--hibernate`.
- O8: `ok` probe lines carry no detail.
- #411 and #413 were not hit.

**Deviations.**
- D1: box blocks ran as `ssm send-command` scripts that began with the preamble, with output to `s3://carlos-dev-640012953448/root-runner/r10w-20261026T1039/ssm/` (run plan section 5 item 9).
- D2: the box was bootstrapped the normal way from the dev release (P2):
  - the v0.28.18 binary from the GitHub release, sha256 checked;
  - `host.env` per the fleet contract plus `CARLOS_SWAP=overlap`, with the default system channel (stable, v0.28.18) and no `CARLOS_SYSTEM_CHANNEL`;
  - credentials and `host.env` in a tar fetched by the instance role over SigV4 from the run prefix, so no secret or URL went into a send-command; the object was deleted right after;
  - `jq`, `sqlite3` and `squashfs-tools` installed from the image's https mirrors.
- D3: on the box, `systemd-timesyncd` was pointed at 169.254.169.123 (the 443-only SG blocks NTP), and `systemd-tmpfiles --create` was run (F1).
- D4: the witness row was added with `--account-id bab --app witness --channel edge --hibernate` and explicit nested paths (`/run/carlos/instances/<iid>/app.sock`, `/data/instances/<iid>/<host>.db`). Promoting w3 and then w1 restamped it (O3).
- D5: w1 shipped with `--hibernate`, so the row and the release agree that the app hibernates. w2 to w4 needed it too, and w5 was refused at ship.
- D6: 4.8 and 5.5 used stand-in transient units on the box (`r10-cgtest.service`, and `r10-dialer.service` in the witness's slice), because the witness could not run (F3). Both were removed.
- D7 (P1, approved by Paul): two rows on sophie-knitting (`--account-id bab --app witness --channel r10-proxy`, for `witness.` and `flatchk.dev.carlosframework.com`), then `apps place --target fleet/r10w`. Both were removed at teardown.

## The witness, in short

`rootfswitness` is a static arm64 Go program. Built with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64`.

- No arguments: serves HTTP on `$CARLOS_SOCKET` (exits 1 with a line on stderr when it is unset). `GET /` answers `ok`. `GET /facts` answers JSON, below. SIGTERM drains and exits 0.
- `worker`: logs `rootfswitness worker: started`, then `alive` every 10 s, then `stopping` on SIGTERM and exits 0. It opens no socket.
- `make-oci <src-dir> <dst-dir>`: run on the workstation. Writes an OCI image layout of `src-dir` as one layer whose root entry `./` has mode `01777`, with config `WorkingDir` `/app`.

`/facts` fields: `pid`, `uid`, `cwd`, `argv`, `exe` (the resolved `/proc/self/exe`), `root_fstype`, `root_mode` (octal, set-id and sticky bits included: `0755`, `01777`), `mounts` (the raw `/proc/self/mountinfo` lines), `carlos_env` (`CARLOS_SOCKET`, `CARLOS_DB`, `CARLOS_HOST`), `db_dir_writable`, `root_writable`, `etc_carlos_readable`, `secret_readable`, `setid_mode`, `resolved` (the address a lookup of `example.com` returned, or `error: ...`), `wx_mmap` (null, or the error of an `mmap(PROT_READ|PROT_WRITE|PROT_EXEC)`), `dial_targets`, `try` (only with `?try=`), and `errs` (the reason behind each false or failed fact, so ENOENT can be told from EACCES).

The one thing it does on request is `GET /facts?try=<addr:port>`: a 2 s TCP connect, and only to an address listed in its `WITNESS_DIAL` environment variable (comma-separated `host:port`, set in the processes file by the operator). Any other address is answered with `err: "not in WITNESS_DIAL: not dialled"` and no connect. `try.err` is `null` when the connect succeeded. In a URL, write the address percent-encoded where needed (`curl -G --data-urlencode 'try=[2001:db8::10]:9999'`).

## Step 1: Task 4, `systemd-analyze verify` (preflight 1.9)

Recorded by Task 4 on DOCS-T1 (Debian 13, systemd 257.13-1~deb13u1), unprivileged, sandbox off. The only output is the platform binary being absent on that machine, once per `Exec*=`, identical for the untouched binary units. systemd 257 parsed every directive, `RootImageOptions=`, `MountAPIVFS=`, `ProtectControlGroups=strict`, the `/dev/pts` tmpfs and the three-way probe bind included.

```
$ for u in carlos-instance-rootfs@ carlos-instance-rootfs-gen@ carlos-instance-rootfs-worker@ carlos-instance-rootfs-cmd@ carlos-instance-rootfs-probe carlos-instance@ carlos-instance-probe; do echo "== $u"; systemd-analyze verify --recursive-errors=no internal/host/units/$u.service; echo "exit=$?"; done
== carlos-instance-rootfs@
carlos-instance-rootfs@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
carlos-instance-rootfs@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance-rootfs-gen@
carlos-instance-rootfs-gen@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
carlos-instance-rootfs-gen@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance-rootfs-worker@
carlos-instance-rootfs-worker@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
carlos-instance-rootfs-worker@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance-rootfs-cmd@
carlos-instance-rootfs-cmd@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
carlos-instance-rootfs-cmd@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance-rootfs-probe
carlos-instance-rootfs-probe.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance@
carlos-instance@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
carlos-instance@test_instance.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
== carlos-instance-probe
carlos-instance-probe.service: Command /opt/carlos/carlos is not executable: No such file or directory
exit=1
```

On the dev box, where `/opt/carlos/carlos` exists, the same verify is run in Step 3 (check 3.2): it should print no error about these units.

Verdict (the recorded output above is Task 4's; the box's own run is check 3.2): pass. Task 4's record stands; the box's own verify (3.2) printed nothing for all five templates.

## The box preamble (paste at the top of every box session)

The run spans many SSM sessions over up to 24 h. A reopened session knows nothing: it has not confirmed which box it is on, and it has lost `$host`, `$u`, `$slice` and `$img`. So every box session, without exception (Steps 2.1, 3, 4, 5 and 6.1), opens like this.

Open the session from the workstation:

```bash
aws ssm start-session --profile kass --region eu-west-1 --target <r10-id>
```

Then paste this block, whole, as the first thing in the session (fill in the four `<...>` values from the run record once; they do not change):

Paste one block at a time, everywhere in this checklist, and read its output before pasting the next. A block pasted on top of a failing one hides which line failed, and the guard that opens a state-changing block ends the shell when the preamble was skipped: the lines pasted after it in the same paste would not run, and the ones in the next paste would, in a fresh unconfirmed shell.

```bash
R10=<r10-id>
tok=$(curl -s -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)
now_id=$(curl -s -H "X-aws-ec2-metadata-token: $tok" http://169.254.169.254/latest/meta-data/instance-id)
if [ "$now_id" != "$R10" ]; then echo "WRONG BOX: this is '$now_id', the run is on $R10. Stopping." >&2; exit 1; fi
acct=<acct>
host=witness.<dev apps domain>
if [ ${#host} -le 40 ]; then iid=$host; else iid="_${host:0:22}-$(printf %s "$host" | sha256sum | cut -c1-16)"; fi   # provision.InstanceID, MaxInstanceID 40
esc=$(systemd-escape "$iid")
u="carlos-instance-rootfs@${esc}.service"                    # the witness's run unit
slice="carlos-instances-${esc}.slice"                        # its host slice
img=/opt/carlos/versions/w1/$acct/witness                    # VersionPath of w1 once staged (3.0 gives the ops account form)
A=<the box private IPv4 from 2.2>
echo "$iid"; echo "$u"; echo "$slice"; echo "$img"
BOX_CONFIRMED=$R10; echo "box confirmed: $BOX_CONFIRMED"      # set last, and only here, after the id check passed
```

If the instance id differs, the block ends the session with `exit 1` before any other command runs. **Stop and tell Paul.** It is the check that keeps these steps off sophie-knitting (`i-05498eada6f0afd23`), leo-climbing (`i-046c7fe43620944bc`), dennis-stenciling (`i-009d593f451cfd562`) and every other box. (If a session shows an empty `now_id` the metadata call failed; that also fails the check. Do not proceed by hand.)

The variables are why no box command names a unit by a glob: `"$u"` and `"$slice"` are this host's own, and every `systemctl`, `journalctl` and `ls /sys/fs/cgroup` below quotes them. The unit is escaped with `systemd-escape` because the platform's own escape turns `-` into `\x2d` as well.

**The guard.** Every box block that changes state (stops, starts or restarts a unit, writes or removes a file, changes a row, an address or a mount, installs a package, kills a process) has this as its first line:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
```

`BOX_CONFIRMED` is set in one place only, the last line of the preamble, after the instance-id check passed. In a shell that skipped the preamble the guard ends the shell with `exit 1`, so the lines pasted after it do not run. (The `: "${BOX_CONFIRMED:?...}"` form is not used: in an interactive shell, as an SSM session is, it prints its error and the next lines still run.) Read-only blocks keep only the "Box shell" line above them.

## Step 2: Build the image directories and ship them (operator, workstation)

### 2.0 Confirm the target (before any other command)

The two CLI verbs that show where a command would go are `carlos auth whoami` (the console and identity of the credential it picks) and `carlos auth default` (the configured default console, which is config only: it ignores `--console` and `CARLOS_CONSOLE`). Check both, and the environment, and the AWS account and the box's tags:

```bash
env | grep -E '^CARLOS_(CONSOLE|SERVICE_TOKEN|DESTINATION)=' | sed 's/=.*TOKEN.*/=<set>/'     # note any; the explicit --console below overrides CARLOS_CONSOLE
carlos auth default
carlos auth whoami --console https://platform.dev.carlosframework.com        # expect: <your address> at https://platform.dev.carlosframework.com
aws sts get-caller-identity --profile kass --region eu-west-1                  # the dev account id of the run record
aws ec2 describe-instances --profile kass --region eu-west-1 --instance-ids <r10-id> \
  --query 'Reservations[].Instances[].[InstanceId,State.Name,LaunchTime,Tags]' --output json
```

Expected: `whoami` ends `at https://platform.dev.carlosframework.com`. If it names `console.carloku.com` or any other console, or says it is not logged in (then `carlos auth login --console https://platform.dev.carlosframework.com`), stop. `carlos auth default` may print another console: that only matters for commands without `--console`, and there are none below; record it. The instance exists, is `running`, and carries the `ttl` and `expires` tags. If the tags are missing, add them now (`aws ec2 create-tags --profile kass --region eu-west-1 --resources <r10-id> --tags Key=ttl,Value=24h Key=expires,Value=<launch time + 24 h, UTC>`) and record that.

Result:

```
env | grep CARLOS_(CONSOLE|SERVICE_TOKEN|DESTINATION)   -> nothing set
carlos auth default -> https://console.carloku.com (from /home/paulca/.carlos/config); every command below carried --console
carlos auth whoami --console https://platform.dev.carlosframework.com -> paul@keymail.dev at https://platform.dev.carlosframework.com (expires 2027-01-11T13:48:32Z, accounts: ops (bab))
aws sts get-caller-identity --profile kass -> 640012953448  arn:aws:iam::640012953448:user/remote-agent
describe-instances i-0bd176d779f8d0c2f -> running, LaunchTime 2026-10-26T10:40:13Z,
  tags purpose=rootfs-apps-r10, ttl=24h, expires=2026-10-27T10:39Z, Name=carlos-r10w-box
```

Verdict (stop if anything names another console, account or instance): pass. The `expires` tag is the tofu plan time plus 24 h, 74 s earlier than launch plus 24 h (the stricter side), so it was not re-tagged.

### 2.1 Confirm the box (before any box command, including 2.2)

Open a session and paste the box preamble (above). The first line of its output must read `box confirmed: <r10-id>`.

Result (the `box confirmed` line, `$iid`, `$u`, `$slice`):

```
preamble: iid=witness.dev.carlosframework.com u=carlos-instance-rootfs@witness.dev.carlosframework.com.service slice=carlos-instances-witness.dev.carlosframework.com.slice img=/opt/carlos/versions/w1/witness
box confirmed: i-0bd176d779f8d0c2f
```

Verdict (stop if the session ended with WRONG BOX): pass. Every box block of this run (deviation D1) was one `ssm send-command` script that began with the preamble, and every one printed `box confirmed: i-0bd176d779f8d0c2f`.

### 2.2 The box's addresses

In that confirmed session (or a new one that started with the preamble), read the box's private IPv4 as root. It goes into the witness's `WITNESS_DIAL` before anything is shipped, and into `A=` of the preamble from then on:

```bash
ip -4 -o addr show scope global | awk '{print $2, $4}'        # the box's private IPv4 and its interface
ip -6 addr show scope global                                    # expect nothing on the dev account (no IPv6 subnets)
```

Result:

```
ens5 172.31.5.223/20
(ip -6 addr show scope global: nothing)
scratch=/home/paulca/.cache/tmp/claude-1001/r10w-20261026T1039/scratch.DSJi8X
DIAL=172.31.5.223:22,198.51.100.10:9999,[2001:db8::10]:9999
grep -c lnk: processes-dotdot.json:1, processes-dotdot-missing.json:1
ship w1 (with --hibernate, deviation D5): built the rootfs image: 13.4MB, 5 files. / shipped witness w1
promote w1 edge: promoted witness w1 -> edge
make-oci: blobs index.json oci-layout
ship w3 without --hibernate: "witness's rootfs releases hibernate (w1 is one), so this release must too. ship it with --hibernate, or use a new app"
ship w3 --hibernate: "too many uploads - try again in 41s" (twice), then: shipped witness w3
```

Then on a workstation with the Plan 1 CLI (`carlos` from this branch), with `A` set to the private IPv4 and `<acct>`, `<fleet>` known:

```bash
scratch=$(mktemp -d)            # under $TMPDIR; removed by name at the end
echo "$scratch"                 # write it in the Result line: step 6 removes exactly this
A=<the box private IPv4>
DIAL="$A:22,198.51.100.10:9999,[2001:db8::10]:9999"   # the box's sshd, then the two stand-in addresses of check 5.5

mkdir -p $scratch/root/app/sub/bin $scratch/root/app/sub/deeper $scratch/root/etc
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o $scratch/root/app/witness ./cmd/rootfswitness
cp $scratch/root/app/witness $scratch/root/app/sub/bin/witness       # for the ".." after a symlink check (5.8)
ln -s sub/deeper $scratch/root/app/lnk                                # /app/lnk -> /app/sub/deeper
: > $scratch/root/etc/resolv.conf
printf 'not for others\n' > $scratch/root/app/secret && chmod 0600 $scratch/root/app/secret   # Plan 1 widens it to o+r
cp $scratch/root/app/witness $scratch/root/app/setid && chmod 04755 $scratch/root/app/setid     # Plan 1 clears the set-id bit

cat > $scratch/processes.json <<JSON
{"web":{"command":["/app/witness"],"env":{"WITNESS_DIAL":"$DIAL"}},
 "jobs":{"command":["/app/witness","worker"]}}
JSON
# The two crafted commands of check 5.8 (".." after a symlink):
sed 's#"/app/witness"\]#"/app/lnk/../bin/witness"]#' $scratch/processes.json > $scratch/processes-dotdot.json
sed 's#"/app/witness"\]#"/app/lnk/../../app/witness"]#' $scratch/processes.json > $scratch/processes-dotdot-missing.json
grep -c 'lnk' $scratch/processes-dotdot.json $scratch/processes-dotdot-missing.json    # expect 1 and 1

carlos ship --console https://platform.dev.carlosframework.com --account <acct> --app witness --version w1 --rootfs $scratch/root --processes $scratch/processes.json     # workstation
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w1 edge     # workstation
# The OCI form with a 01777 root (Plan 1 carry-forward):
go run ./cmd/rootfswitness make-oci $scratch/root $scratch/oci
carlos ship --console https://platform.dev.carlosframework.com --account <acct> --app witness --version w3 --rootfs $scratch/oci --processes $scratch/processes.json     # workstation
```

`carlos ship` adds the mount points and the empty `/etc/resolv.conf` itself (Plan 1 deviation 8), so the `etc/resolv.conf` line only makes the directory's shape explicit. The later versions (`w2` with `--jit`, `w4`, `w5`) are shipped at the checks that need them, from the same `$scratch/root`. (`carlos promote` takes the version and channel as positional words: `promote --app <a> <version> [channel]`.)

Expected: the bucket holds `apps/<acct>/witness/releases/w1/rootfs.squashfs` and a manifest with `kind: rootfs` and no `linux-arm64` artifact; the same for `w3`.

```bash
aws s3 ls --profile kass --region eu-west-1 s3://<dev bucket>/apps/<acct>/witness/releases/w1/
aws s3 ls --profile kass --region eu-west-1 s3://<dev bucket>/apps/<acct>/witness/releases/w3/
```

Result:

```
releases/w1/: manifest.json 654, rootfs.squashfs 14004224
releases/w3/: manifest.json 712, rootfs.squashfs 14004224
w1 manifest: {"kind":"rootfs","artifacts":["rootfs-linux-arm64"],"jit":null,"hibernate":true}
w3 manifest: {"kind":"rootfs","artifacts":["rootfs-linux-arm64"],"hibernate":true}
```

Verdict: pass. Both are `kind: rootfs` with only the `rootfs-linux-arm64` artifact.

## Step 3: Box facts before the instance (operator, on the box as root)

### 3.0 The box preamble, in use

Every box session in this step starts with the box preamble (defined before Step 2, run once in 2.1). A reopened session has none of its variables and has not confirmed the box: paste the preamble again before the first box command, every time. The box blocks below that change state begin with the guard line defined with the preamble, which ends the shell if the preamble was skipped.

`release.VersionPath(optDir, acct, ver, app)` is `<opt>/versions/<ver>/<acct>/<app>`, except that the ops account (`bab`, or an empty account) has no account level: `<opt>/versions/<ver>/<app>`. The preamble sets `img` to the first form; use whichever form the staged file is at (`ls /opt/carlos/versions/w1`) and fix `img` in the preamble you paste from then on.

With this branch's binary installed at `/opt/carlos/carlos` and the control service restarted:

### 3.1 Kernel, systemd, squashfs

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
grep -w squashfs /proc/filesystems || modprobe squashfs && grep -w squashfs /proc/filesystems
systemctl --version | head -1                        # expect systemd 257
uname -r                                              # record the kernel
```

Expected: `squashfs` listed; systemd 257.

Result:

```
	squashfs        (already in /proc/filesystems; no modprobe needed)
systemd 257 (257.13-1~deb13u1)
6.12.96+deb13-cloud-arm64
```

Verdict: pass.

### 3.2 `systemd-analyze verify` on the box

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
for tpl in carlos-instance-rootfs@ carlos-instance-rootfs-gen@ carlos-instance-rootfs-worker@ carlos-instance-rootfs-cmd@ carlos-instance-rootfs-probe; do
  echo "== $tpl"; systemd-analyze verify /etc/systemd/system/$tpl.service   # or wherever bootstrap installs them
done
```

Expected: no error about these units (the binary exists here, so Task 4's "not executable" lines are gone).

Result:

```
== carlos-instance-rootfs@          exit=0 (no output)
== carlos-instance-rootfs-gen@      exit=0 (no output)
== carlos-instance-rootfs-worker@   exit=0 (no output)
== carlos-instance-rootfs-cmd@      exit=0 (no output)
== carlos-instance-rootfs-probe     exit=0 (no output)
```

Verdict: pass.

### 3.3 `/opt/carlos/carlos` is a regular file

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
stat -c '%F %n' /opt/carlos/carlos          # expect: regular file /opt/carlos/carlos
readlink /opt/carlos/carlos || echo 'not a symlink'
ls -ld /opt/carlos/carlos
```

Expected: `regular file`, `not a symlink`. A symlink into `/opt/carlos/versions` would put the version store in the probe's bind (Task 7 concern) and fail `mounts-allowlisted`.

Result:

```
regular file /opt/carlos/carlos
not a symlink
-rwxr-xr-x 1 root root 51839138 Oct 26 10:42 /opt/carlos/carlos
sha256 a76862ff24c83988b5522534c9a32ac4071bdf770a73dc6d62cb881405c705a3 (the v0.28.18 release's linux-arm64)
```

Verdict: pass.

### 3.4 The rootfs probe, line by line

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
systemctl status carlos-instance-rootfs-probe.service --no-pager          # inactive (dead), last run succeeded
cat /run/carlos-control/rootfs-probe.out | jq .
jq -c '.lines[] | select(.check as $c | ["root-image","mounts-allowlisted","cgroup-strict","mdwe","cpu-limits","io-weight","box-addr"] | index($c))' /run/carlos-control/rootfs-probe.out
curl -s --unix-socket /run/carlos-control/control.sock http://x/ready/rootfs -o /dev/null -w '%{http_code}\n'   # as root; expect 204
```

Expected: the report has `ready: true` and every line `ok`, except:
- `io-weight` may be `ok` or `unverified` (Task 7 deviation 3: `io.cost.qos` lives at the real root, outside the cgroup namespace). `unverified` does not block readiness.
- `cgroup-strict` is `ok` with an EACCES detail (the `cgroup.procs` write test answers EACCES as carlos; deviation 2).
- `mdwe` is `ok` with an EACCES detail (kernel `PR_SET_MDWE` on 6.3+; deviation 1). EPERM is the seccomp fallback and also passes.
- `cpu-limits` is `ok` reading `0::/` from `/proc/self/cgroup` (deviation 3).
- `mounts-allowlisted` is `ok`. If it fails, its detail names the mount point it did not expect: record the full mountinfo line and stop. The allowlist was derived from systemd 257's namespace code and never observed (Task 7 concern).
- `root-image` is `ok`. If it fails with `ext4`, `RootImage=` did not take: `journalctl -u carlos-instance-rootfs-probe` for the dissect error, and whether the `image` symlink is followed (the fallback is a per-start drop-in carrying `RootImage=` with the real path, as the gen template does; record which). If `cgroup-strict` fails with the listing populated, systemd ignored `strict`: record the systemd version and stop.

`/ready/rootfs` answers 204.

Result (paste the seven lines, each `check verdict detail`):

```
carlos-instance-rootfs-probe.service: inactive (dead); last run 10:45:45 to 10:45:49, "Deactivated successfully", "Finished"
rootfs-probe.out: {"ready":true}, 31 lines
root-image ok
mounts-allowlisted ok
cgroup-strict ok
mdwe ok
cpu-limits ok
io-weight unverified weights are set, but no disk here has io.cost or BFQ to enforce them
box-addr ok
the other 24 lines: ok, except imds-v6 unverified (no route to the address; deny not exercised)
  and private-v6 unverified (no route to fd00::1, fec0::1, 64:ff9b::a00:1; deny not exercised)
curl --unix-socket .../control.sock http://x/ready/rootfs as root: 000 (Recv failure: Connection reset by peer); as carlos: 000
status snapshot (fleets/r10w/status/boxes/box-1.json): "rootfs_ready": true, layout mode nested, default true
```

Verdict: pass for the probe: `ready: true`, every listed line `ok`, `io-weight` `unverified` (allowed). Two checklist defects, not failures: (1) `ok` lines carry no `detail` in this build, so the EACCES/EPERM details of `cgroup-strict` and `mdwe` and `cpu-limits`'s `0::/` reading cannot be read from the report; (2) the `curl /ready/rootfs` line cannot work, because the control service accepts only the agent's own MainPID as its peer (`instancectl.AuthenticatePeerTuple`), so readiness was read from the report and the status snapshot instead (observation O1). Fallback 1: `RootImage=` through the `image` symlink was followed (no drop-in needed). Fallback 2: `strict` was honoured (and 5.3's first shape shows the line failing once it is replaced).

### 3.5 The binary probe and `/ready` after the upgrade

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
jq -c '.lines[] | select(.check=="mdwe" or .check=="box-addr")' /run/carlos-control/probe.out
curl -s --unix-socket /run/carlos-control/control.sock http://x/ready -o /dev/null -w '%{http_code}\n'   # expect 204
```

Expected: `mdwe` ok (EACCES or EPERM) and `box-addr` ok in the binary probe; `/ready` still answers 204 (an upgrade that left nested binary instances unwakeable would show 503 here).

Result:

```
{"check":"mdwe","verdict":"ok"}
{"check":"box-addr","verdict":"ok"}
probe.out: {"ready":true}, 27 lines, all ok except imds-v6, private-v6 and io-weight unverified
/ready over the socket: 000 (the same peer check as 3.4)
```

Verdict: pass for the probe lines. `/ready` is not readable with curl (O1). This was a fresh box with no binary instances (run plan section 5 item 6), so "after the upgrade" proves nothing extra here.

### 3.6 Box addresses and the slice deny (Task 7a; baseline before the stand-ins)

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
systemctl show -p IPAddressDeny --value carlos-instances.slice
cat /run/carlos-control/exe/_probe/box-addrs
ls /run/systemd/system.control/carlos-instances.slice.d/
systemctl show -p IPAddressAllow --value carlos-instances.slice
sha256sum /run/systemd/system.control/carlos-instances.slice.d/*IPAddressAllow*     # for 5.5: this must not change
```

Expected: the deny lists the box's interface addresses (its private IPv4 and, if it has one, its global IPv6) and nothing else; `box-addrs` lists the same addresses; the resolver allow is a separate drop-in (`50-IPAddressAllow.conf` beside `50-IPAddressDeny.conf`). Both probe reports carry `box-addr ok` and `mdwe ok` (3.4, 3.5).

Result:

```
IPAddressDeny: ::1/128 172.31.5.223/32 127.0.0.0/8 fe80::ff:c0ff:fe59:fc83/128
box-addrs: 172.31.5.223
drop-ins: 50-IPAddressAllow.conf 50-IPAddressDeny.conf
IPAddressAllow: 172.31.0.2/32
710f9ddadd04a5c140719558467d17dd4708f48ec676cca79d4a453febdbafbe  /run/systemd/system.control/carlos-instances.slice.d/50-IPAddressAllow.conf
```

Verdict: pass. The deny lists every interface address: the private IPv4 plus loopback and ens5's link-local, the same shape leo showed in the v0.28.18 roll. `box-addrs` lists the global one. The resolver allow is its own drop-in. Both probes report `box-addr ok` and `mdwe ok`.

### 3.7 The Plan 1 image carry-forwards

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

Once `w1` is staged at `$img` (Step 4 stages it at the first wake, so run these after 4.2). Record each verdict (preflight 6.7, 6.8, 6.9).

**Kernel mount** (Plan 1 Task 6 moved this here). The probe's `root-image ok` line (3.4) is the first proof; then by hand:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
mkdir -p /run/w1chk
mount -t squashfs -o loop,ro "$img" /run/w1chk; rc=$?; echo "mount=$rc"
if [ $rc -eq 0 ]; then
  ls -la /run/w1chk /run/w1chk/app; echo "ls=$?"        # a failed ls does not stop the shell ...
  umount /run/w1chk && echo unmounted                    # ... and the unmount below is explicit, not a trap
fi
if mountpoint -q /run/w1chk; then echo "STILL MOUNTED: umount /run/w1chk by hand, then rmdir it"; else rmdir /run/w1chk && echo 'dir removed'; fi   # also removes the empty dir after a failed mount
```

Result:

```
ls /opt/carlos/versions/w1 -> witness  witness.manifest.json      (ops form: img=/opt/carlos/versions/w1/witness)
mount=0
/run/w1chk: app data dev etc opt proc run sys tmp (root drwxr-xr-x root root)
/run/w1chk/app: lnk -> sub/deeper, secret (-rw----r--), setid (-rwxr-xr-x), sub, witness (-rwxrwxr-x)
ls=0
unmounted
dir removed
```

Verdict: pass.

**4 KiB padding.**

```bash
stat -c %s "$img"
echo $(( $(stat -c %s "$img") % 4096 ))      # expect 0; and the loop mount above succeeded
```

Result:

```
14004224
0
```

Verdict: pass.

**unsquashfs comparison.** First install the tool on the box (a small package, inside R10's scope):

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
apt-get install -y squashfs-tools
```

Then either run the test that was skipped on DOCS-T1 (which has no unsquashfs): cross-build it on the workstation (`GOOS=linux GOARCH=arm64 go test -c -o rootfsimage.test ./internal/rootfsimage`), put it in `/root/rsfi/` on the box (with `internal/rootfsimage/testdata` beside it if the test reads any; how it gets there is the operator's choice, inside R10's scope), and:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
cd /root/rsfi && ./rootfsimage.test -test.run TestSquashfsMatchesUnsquashfs -test.v; cd /
rm -r /root/rsfi                                      # exact name; the only directory this check makes
```

Or compare listings (read-only):

```bash
unsquashfs -lln "$img"          # compare with the source tree's listing, normalised as Plan 1 normalises:
find $scratch/root -printf '%M %u/%g %s %P\n'      # on the workstation
```

Result:

```
rootfsimage.test cross-built from main ddf3b929, fetched on the box with the instance role from s3://carlos-dev-640012953448/root-runner/r10w-20261026T1039/
=== RUN   TestSquashfsMatchesUnsquashfs
--- PASS: TestSquashfsMatchesUnsquashfs (0.02s)
PASS
/root/rsfi removed
```

Verdict: pass.

**Ship-time normalisation, seen on the box.** In `unsquashfs -lln "$img"` every entry is `0/0`, `app/secret` is `-rw-r--r--`, `app/setid` is `-rwxr-xr-x` (no `s`), and `/` is `drwxr-xr-x`.

Result:

```
drwxr-xr-x 0/0   116 squashfs-root
drwxrwxr-x 0/0    79 squashfs-root/app
lrwxrwxrwx 0/0    10 squashfs-root/app/lnk -> sub/deeper
-rw----r-- 0/0    15 squashfs-root/app/secret
-rwxr-xr-x 0/0 8360892 squashfs-root/app/setid
-rwxrwxr-x 0/0 8360892 squashfs-root/app/witness
(every entry 0/0; mount points data dev opt opt/carlos proc run run/carlos sys drwxr-xr-x, tmp drwxrwxrwt, etc/resolv.conf added)
```

Verdict: pass on substance: owners 0/0, set-id bit cleared, `/` 0755, and `app/secret` widened by `o+r` (0600 to 0604), which is Plan 1's rule. The checklist's `-rw-r--r--` expected a group bit that Plan 1 does not add.

## Step 4: Create a rootfs row and wake it (operator)

Plan 3 owns minting `Runtime` from a record, so for this witness the row is written by hand on the dev box. `carlos add`, `remove` and `route` work on the box's own registry and take no `--console`. The agent is `carlos-edge.service` on this box, stopped and restarted around the registry write. Record the exact host and the add command that worked (add `--db`/`--socket` if `add --help` says the nested layout needs them). The row must be nested (`carlos status --layout` says `nested`) and hibernate-flagged.

**Box shell:** paste the box preamble first.

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl stop carlos-edge.service
runuser -u carlos -- /opt/carlos/carlos add --kind instance --account <acct> --hibernate "$host"
runuser -u carlos -- sqlite3 /data/registry.db "UPDATE routes SET runtime='rootfs-v1' WHERE host='$host'"
systemctl start carlos-edge.service
```

Where each command runs: `carlos logs`, `carlos status --layout`, `carlos ship` and `carlos promote` go through the dev console from the workstation (each with the explicit `--console` and `--account`); `systemctl`, `journalctl`, `jq` of `/run/carlos-control/...`, `/opt/carlos/carlos add|remove` and `sqlite3` run in the box shell (opened with the box preamble, which confirms the box); `curl https://witness.<dev apps domain>/...` runs anywhere. `"$u"`, `"$slice"`, `$iid`, `$esc`, `$host` and `$img` are the box-shell variables set by the box preamble.

### 4.1 The RunAgent wiring: a wake before the owner record exists refuses with RFS-2-C04

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

Do this before the owner record is written. (This is Task 8's carry: `RunAgent`'s ownership wiring has no unit test, and this is its proof.)

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://witness.<dev apps domain>/
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app witness --since 30m -n 40     # workstation
systemctl is-active "$u"                                                  # expect inactive: no unit started
```

Expected: the wake is refused with RFS-2-C04, `this fleet box cannot confirm which account owns its fleet, so it will not start a rootfs instance`, in `carlos logs`; no rootfs unit started.

Result (record the line):

```
10:53:32 curl https://witness.dev.carlosframework.com/ -> 503 "instance failed to wake"
carlos logs: 2026-10-26 10:53:33 [platform] witness.dev.carlosframework.com  wake failed: start witness.dev.carlosframework.com: witness.dev.carlosframework.com: activator: a rootfs instance does not start through a binary unit
box journal: lease: witness.dev.carlosframework.com: acquired in 47ms
             activator: no replica for witness.dev.carlosframework.com in s3://carlos-r10w-fleet-640012953448/witness.dev.carlosframework.com - booting fresh
             activator: wake witness.dev.carlosframework.com: start ...: activator: a rootfs instance does not start through a binary unit
systemctl is-active "$u" -> inactive
```

Verdict: fail (finding F3). Nothing started (fail closed), but the refusal is not RFS-2-C04: the wake never reaches `rootfsGates`, so the RunAgent ownership wiring is not exercised.

### 4.2 The owner record is written by hand; the wake is admitted

Plan 4, which writes the record for real, has not merged. Write a JSON `release.FleetOwner{Fleet, Account}` for the witness's fleet and account at `release.FleetOwnerKey(acct, fleet)` (`accounts/<acct>/fleets/<fleet>.json`) in the dev deployment's bucket. It is deleted at cleanup (Step 6).

First list the key. If a record already exists, **stop**: it is somebody's real record (do not overwrite or delete it); tell Paul.

```bash
aws s3 ls --profile kass --region eu-west-1 s3://<dev bucket>/accounts/<acct>/fleets/<fleet>.json     # expect no output; any line: stop
```

Only if that printed nothing:

```bash
printf '{"fleet":"<fleet>","account":"<acct>"}\n' > "$scratch/owner.json"
aws s3 cp --profile kass --region eu-west-1 "$scratch/owner.json" s3://<dev bucket>/accounts/<acct>/fleets/<fleet>.json
curl -s https://witness.<dev apps domain>/            # expect ok
```

Expected: `ok`. If it still refuses with RFS-2-C04 and the record is correct, restart the agent once and retry; record whether the restart was needed (that tells Plan 4 whether the lookup caches a miss). In the box shell (box preamble first):

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl restart carlos-edge.service
curl -s https://witness.<dev apps domain>/            # expect ok
```

Result: not run. No owner record was written: `aws s3 ls .../accounts/bab/fleets/r10w.json` printed nothing at the start and at teardown.

Verdict: not run, blocked by F3. No wake reaches the ownership check, so a hand-written record would prove nothing.

### 4.3 What the instance sees

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
curl -s https://witness.<dev apps domain>/facts | jq .
systemctl status "$u" --no-pager
systemctl show -p Slice,ControlGroup,RootImage "$u"
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app witness --since 30m -n 40     # workstation
carlos status --layout --console https://platform.dev.carlosframework.com     # workstation
```

Expected in `/facts`:
- `root_fstype: squashfs`; `root_mode` is `0755`; `uid` is the box's carlos uid; `cwd` is `/data/instances/<iid>`; `argv` `["/app/witness"]`; `exe` `/app/witness`.
- `carlos_env` carries all three.
- `db_dir_writable: true`; `root_writable: false`; `etc_carlos_readable: false`.
- `secret_readable: true` (the 0600 file was widened at ship); `setid_mode` has no set-id bit (`0755`).
- `mounts` lists nothing under `/opt/carlos/versions`, `/opt/carlos/live` or another instance.
- `resolved` is an address. Review Focus 5: if it is `error: ... address family not supported ...`, record it and open the follow-up named there.

`systemctl show` reports the host slice and `RootImage=/run/carlos-control/exe/<iid>/rootfs/run/image`. `carlos status --layout` says `nested`, and the box's status snapshot has `rootfs_ready: true`.

Result: not run: no rootfs instance can start (F3). What could be read: the status snapshot has `rootfs_ready: true`, and `carlos status --layout` lists `box-1 (nested by default)  witness.dev.carlosframework.com  nested` with the stale-env note of observation O2.

Verdict: not run (F3).

### 4.4 `/home`, `/root`, `/run/user` show systemd's inaccessible node

```bash
curl -s https://witness.<dev apps domain>/facts | jq -r '.mounts[]' | grep -E ' /(home|root|run/user) '
```

Expected: three lines, each with root `/systemd/inaccessible/dir`, per-mount option `ro`, and filesystem type `tmpfs`, for example `... /systemd/inaccessible/dir /home ro,nosuid,nodev,noexec,relatime ... - tmpfs tmpfs ...` (observed that way on DOCS-T1, systemd 257.13). A directory mounted there that is not this node is a failure (Task 7 fix 1). Record the actual lines for all three.

Result (paste the three mountinfo lines): not run (F3).

Verdict: not run (F3). The probe's `mounts-allowlisted ok` (3.4) is the only evidence of the namespace's mount set on this box.

### 4.5 The rootfs templates set no `PrivateUsers=`, and `realRootLaunchOwned` passes for a real start

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
for tpl in 'carlos-instance-rootfs@.service' 'carlos-instance-rootfs-gen@.service' 'carlos-instance-rootfs-worker@.service' 'carlos-instance-rootfs-cmd@.service' carlos-instance-rootfs-probe.service; do
  echo "== $tpl"; systemctl cat "$tpl" | grep -nE '^[[:space:]]*PrivateUsers' || echo 'no PrivateUsers='
done      # the loop variable is tpl, so $u (the witness's unit) is still set below
systemctl show -p PrivateUsers --value "$u"     # expect no
systemctl is-active "$u"                         # expect active
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app witness --since 2h -n 500 --grep 'rootfs launch refused' || true      # the refusal goes to the run log, not the journal; expect no lines
journalctl -b --no-pager -u "$u" | grep -ci 'rootfs launch refused'                    # also 0 in the unit's journal
```

Expected: no uncommented `PrivateUsers=` in any template; `PrivateUsers` reads `no`; the unit is active (the witness started, so the trampoline's `realRootLaunchOwned` accepted root's launch file as root-owned and not world-writable); no `rootfs launch refused` line in the run log (`carlos logs`) or the unit's journal.

Result:

```
== carlos-instance-rootfs@.service          no PrivateUsers=
== carlos-instance-rootfs-gen@.service      no PrivateUsers=
== carlos-instance-rootfs-worker@.service   no PrivateUsers=
== carlos-instance-rootfs-cmd@.service      no PrivateUsers=
== carlos-instance-rootfs-probe.service     no PrivateUsers=
systemctl show -p PrivateUsers --value "$u" -> no
systemctl is-active "$u" -> inactive
journalctl -b -u "$u" | grep -ci 'rootfs launch refused' -> 0
```

Verdict: the template half passes. The `realRootLaunchOwned` half is not run (F3: no real start). The probe's `launch-root-owned ok` line is the only evidence for it.

### 4.6 The worker mode

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
systemctl list-units --all --no-legend --plain | grep -F -- "carlos-instance-rootfs-worker@${esc}"     # no glob: a fixed-string match on this host's escaped id
w=$(systemctl list-units --all --no-legend --plain | grep -F -- "carlos-instance-rootfs-worker@${esc}" | awk '{print $1}'); echo "$w"
# use $w only when it is exactly one unit name whose instance part is this host's id (plus any worker or generation suffix)
journalctl -u "$w" --no-pager | tail
```

Expected, if this build has a start path for the `jobs` process (Plan 3 owns worker supervision; Plan 2 does not): `rootfswitness worker: started`, then `alive` lines; on stop `stopping` and `systemctl show -p ExecMainStatus` of 0. If nothing starts it, record "not run: no worker start path in Plan 2".

Result: not run: no worker start path in Plan 2 (Plan 3 owns it), and no web process could start either (F3).

Verdict: not run.

### 4.7 The 01777 OCI root (preflight 6.10)

```bash
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w3 edge     # workstation
curl -s https://witness.<dev apps domain>/facts | jq '{root_mode, root_writable, db_dir_writable, root_fstype}'
curl -s https://witness.<dev apps domain>/            # still ok
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w1 edge     # workstation
```

Expected after the swap: `root_mode` is `0755` (forced at ship; the sticky world-writable root is gone), the witness still serves (carlos traverses `/`), `root_writable: false`, `db_dir_writable: true` (the app writes only to its data dir and `/tmp`). Also confirm the squashfs of `w3` lists `/` as `drwxr-xr-x` (`unsquashfs -lln "$img"` with `img` set to w3's staged path, as in 3.7).

Result:

```
w3 shipped from the make-oci layout (with --hibernate); staged at /opt/carlos/versions/w3/witness
unsquashfs -lln /opt/carlos/versions/w3/witness | head -1 -> drwxr-xr-x 0/0 116 2026-10-26 10:48 squashfs-root
promote w3 edge then w1 edge ran at 10:53 (also used to restamp the row, D4); no instance ran, so /facts was not read
```

Verdict: the image half passes (the 01777 root is forced to 0755). The running half is not run (F3).

### 4.8 `ControlGroup` is empty for a stopped rootfs unit only after the cgroup is removed

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

Task 9's `unitEvents` assumes systemd reports an empty `ControlGroup` only once it has removed the group. Watch both during a stop. `now` is read before the directory test, so an empty `now` with the directory still present is a real violation, not a race.

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl is-active "$u"                     # must be active; wake the witness first if not
cg=$(systemctl show -p ControlGroup --value "$u"); echo "cg=$cg"
ls -d "/sys/fs/cgroup$cg"
systemctl stop --no-block "$u"
for i in $(seq 1 100); do
  now=$(systemctl show -p ControlGroup --value "$u")
  [ -d "/sys/fs/cgroup$cg" ] && dir=present || dir=gone
  echo "$i ControlGroup='$now' dir=$dir"
  sleep 0.1
done | uniq -f1 -c
```

Expected: `ControlGroup='<cg>' dir=present` while it stops, then `ControlGroup='' dir=gone`. Never `ControlGroup='' dir=present`. `"$u"` is the witness's own unit from the box preamble, never a glob.

Optional, only if the stop was too fast to show the middle: wake the witness again (one request), then hold a `sleep 30` inside the unit's namespaces and cgroup so the stop has something to wait on, and repeat the loop above in the same shell. If this step is skipped, record that the sequence was too short to show the race, with the lines seen.

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl is-active "$u"                     # must be active again
pid=$(systemctl show -p MainPID --value "$u"); cg=$(systemctl show -p ControlGroup --value "$u"); echo "pid=$pid cg=$cg"
# A subshell joins the unit's cgroup first, then execs nsenter, whose -p forks the sleep as a child: the child inherits the
# cgroup it was forked in. ($! would name the launcher, and a sleep forked before a move would stay in this shell's cgroup.)
( echo $BASHPID > "/sys/fs/cgroup$cg/cgroup.procs" && exec nsenter -t "$pid" -m -p -C -- sleep 30 ) &
sleep 1
for q in $(cat "/sys/fs/cgroup$cg/cgroup.procs"); do echo "$q $(cat /proc/$q/cgroup) $(tr "\0" " " < /proc/$q/cmdline)"; done   # the witness and a "sleep 30", both 0::$cg
```

Only once the listing shows a `sleep 30` line with `0::$cg`, paste the loop block above once more (its own guard line first) and record the second sequence. If the sleep is not in the cgroup, record that instead; do not move pids by hand.

Result:

```
The witness unit never ran (F3). Stand-in on the same box and systemd 257.13 (deviation D6):
a transient r10-cgtest.service (KillMode=control-group; a shell that sleeps 3 s on SIGTERM), cg=/system.slice/r10-cgtest.service, 2 procs,
stopped with --no-block and sampled every 0.1 s (uniq -f1 -c):
     25 1 ControlGroup='/system.slice/r10-cgtest.service' state=deactivating dir=present
     35 26 ControlGroup='' state=inactive dir=gone
afterwards: inactive; "Unit r10-cgtest.service could not be found."
```

Verdict: pass for systemd's behaviour: across a 2.5 s stop, `ControlGroup` stayed set while the directory existed and was empty only once it was gone; never `''` with `dir=present`. This supports R-b's premise on 257.13. Not run on the rootfs unit itself (F3). The optional nsenter step was not run.

(The next request wakes the witness again.)

## Step 5: The refusals, from the box side (operator)

Each with the console check bypassed (the row exists already).

### 5.1 RFS-2-C01: a flat row

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

Create a flat test row, `flatchk.<dev apps domain>` (record the exact host in the run record; Step 6.1 removes it by name), with the agent stopped:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl stop carlos-edge.service
runuser -u carlos -- /opt/carlos/carlos add --kind instance --account <acct> --hibernate flatchk.<dev apps domain>
runuser -u carlos -- sqlite3 /data/registry.db "UPDATE routes SET runtime='rootfs-v1' WHERE host='flatchk.<dev apps domain>'"
systemctl start carlos-edge.service
curl -s -o /dev/null -w '%{http_code}\n' https://flatchk.<dev apps domain>/
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app flatchk --since 10m -n 40     # workstation
systemctl is-active "carlos-instance-rootfs@$(systemd-escape flatchk.<dev apps domain>).service"      # expect inactive
```

Expected: `carlos logs` (or the response body) shows RFS-2-C01's text (`rootfs instances need nested isolation, and this box does not have it yet`) and no unit started. Leave the row for now; 6.1 removes it. If `carlos logs --app flatchk` finds no app, read the refusal from the response body or `journalctl -u carlos-edge.service --since -10m` and record where it appeared.

Result:

```
row (run plan section 5 item 3): flatchk.dev.carlosframework.com|witness|edge|1|rootfs-v1|/run/carlos/flatchk.dev.carlosframework.com.sock|/data/flatchk.dev.carlosframework.com.db
three requests: 503 503 503
journal, each time:
  lease: flatchk.dev.carlosframework.com: acquired in 41ms
  activator: no replica for flatchk.dev.carlosframework.com in s3://carlos-r10w-fleet-640012953448/flatchk.dev.carlosframework.com - booting fresh
  cgroup: flatchk.dev.carlosframework.com: parent memory.max=1024M / memory.max=1024M memory.high=921M
  activator: wake flatchk.dev.carlosframework.com: start flatchk.dev.carlosframework.com: fork/exec /opt/carlos/versions/w1/witness: permission denied
carlos-instance-rootfs@flatchk.dev.carlosframework.com.service: inactive
the same at 10:50:46 for the witness row while it was still flat (carlos logs): wake failed: start witness.dev.carlosframework.com: fork/exec witness: permission denied
```

Verdict: fail (finding F2). No RFS-2-C01. The flat rootfs row took the lease, booted fresh, set its cgroup, then exec'd the squashfs image as a flat binary. Only the image's 0644 mode stopped it.

### 5.2 RFS-2-C05: ownership by another account

Rewrite the hand-written owner record to name another account. Expected: the next wake refuses with RFS-2-C05 (`this instance belongs to an account that does not own this fleet`). Restore the record. (RFS-2-C03, a shared platform box, is covered by Task 8's table only: this approval is for the one fleet box.)

Result: not run. The ownership check is never reached (F3), and no owner record was written.

Verdict: not run (F3).

### 5.3 RFS-2-C02: the probe broken two ways

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

Break the rootfs probe with a runtime drop-in on `carlos-instance-rootfs-probe.service` that sets `ProtectControlGroups=yes` (so the cgroup view is no longer the unit's own):

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
mkdir -p /run/systemd/system/carlos-instance-rootfs-probe.service.d
printf '[Service]\nProtectControlGroups=yes\n' > /run/systemd/system/carlos-instance-rootfs-probe.service.d/90-break.conf
systemctl daemon-reload && systemctl restart carlos-instance-control.service
jq -c '.lines[] | select(.check=="cgroup-strict")' /run/carlos-control/rootfs-probe.out
```

Expected: the `cgroup-strict` line fails, `rootfs_ready` is false in the status snapshot, and a wake of the witness refuses with RFS-2-C02 naming `cgroup-strict`. Then remove the drop-in and confirm ready again:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
rm /run/systemd/system/carlos-instance-rootfs-probe.service.d/90-break.conf
rmdir /run/systemd/system/carlos-instance-rootfs-probe.service.d
systemctl daemon-reload && systemctl restart carlos-instance-control.service
sleep 5; curl -s --unix-socket /run/carlos-control/control.sock http://x/ready/rootfs -o /dev/null -w '%{http_code}\n'     # 204 again (retry for a few seconds)
```

Then the other failure shape: a drop-in adding `TemporaryFileSystem=/var/lib:ro`, a mount point the probe image lacks, makes the probe unit fail to start and the verdict `rootfs-probe-unit fail`; same refusal.

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
mkdir -p /run/systemd/system/carlos-instance-rootfs-probe.service.d
printf '[Service]\nTemporaryFileSystem=/var/lib:ro\n' > /run/systemd/system/carlos-instance-rootfs-probe.service.d/90-break.conf
systemctl daemon-reload && systemctl restart carlos-instance-control.service
sleep 5; jq -c '.lines[] | select(.check=="rootfs-probe-unit")' /run/carlos-control/rootfs-probe.out
```

Recover the same way as after the first shape (the block above that removes `90-break.conf`, runs `daemon-reload`, restarts the control service and expects 204).

Result (both shapes):

```
shape 1, ProtectControlGroups=yes:
  instance-control: rootfs probe: cgroup-strict fail /proc/self/cgroup reads "0::/carlos.slice/carlos-instances.slice/carlos-instance-rootfs-probe.service", want 0::/; /sys/fs/cgroup lists carlos.slice; /sys/fs/cgroup lists system.slice; /sys/fs/cgroup lists user.slice
  wake: 503; activator: wake witness.dev.carlosframework.com: start ...: activator: a rootfs instance does not start through a binary unit
  recovered: drop-in dir gone, rootfs probe {"ready":true}
shape 2, TemporaryFileSystem=/var/lib:ro:
  carlos-instance-rootfs-probe.service: failed (Result: exit-code), status=226/NAMESPACE
  instance-control: rootfs probe: rootfs-probe-unit fail Job for carlos-instance-rootfs-probe.service failed because the control process exited with error code. ... exit status 1
  wake: 503, the same F3 refusal
  recovered: both probes {"ready":true}; not-ok only imds-v6, private-v6, io-weight
```

Verdict: the probe half passes: both shapes fail the probe as designed, and it recovers. The refusal half fails: the wake refused with F3's text, not RFS-2-C02. `rootfs_ready: false` in the snapshot was not seen: the snapshot is written every 5 min and each break lasted about 15 s.

### 5.4 Tamper: the staged image changed

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

The original goes aside at a fixed name outside the version store, `/root/w1-image.orig`, with its mode and owner recorded; another file is copied over the staged image; the original is put back.

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
stat -c '%a %U:%G' "$img"                                  # record: restore with exactly this
cp -p "$img" /root/w1-image.orig
cp /etc/hostname "$img"                                    # any other file; the image is now wrong
systemctl stop "$u"                                        # hibernate it, so the next request wakes it from the tampered image
# request the host: the wake must refuse
curl -s -o /dev/null -w '%{http_code}\n' https://witness.<dev apps domain>/
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app witness --since 10m -n 40     # workstation
cp -p /root/w1-image.orig "$img" && chown root:root "$img" && chmod 0644 "$img"         # 0644 is the mode root stages an image with (Task 3); the stat line above must have shown 644 root:root
sha256sum "$img" /root/w1-image.orig                       # equal
rm /root/w1-image.orig                                      # the one scratch file this check made
curl -s https://witness.<dev apps domain>/                  # expect ok
```

Expected: the wake refuses with root's 403 (`digest`) in `carlos logs`; after the restore the next wake serves `ok` and the two hashes match.

Result:

```
stat: 644 root:root; sha256 9556e977732b0194b5eb6c7c492a43dd617d181b061c9ce416bb209a2007e5de
/etc/hostname copied over $img; systemctl stop $u (already inactive)
wake: 503; lease acquired; booting fresh; start ...: activator: a rootfs instance does not start through a binary unit
restored: both sha256 9556e977...e5de; /root/w1-image.orig: No such file or directory
next wake: 503, the same F3 refusal
```

Verdict: not run in substance (F3). The tampered image reached the spawn and was refused for F3's reason before root's digest check, so the 403 was not seen. The wake planner did not refuse the tampered file either (observation O6).

### 5.5 The box's own addresses (Task 7a, #367)

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

**Precondition (read before running 5.5).** The deny on `carlos-instances.slice` lists the box's interface addresses, and it only changes anything for an address that is global IPv6 or a public IPv4 sitting on an interface. The dev account has no IPv6 subnets and EC2 public IPv4 is NAT'd, so this box will have neither: `ip -6 addr show scope global` prints nothing and the interface holds only the private IPv4. So 5.5a covers the private IPv4 only, and 5.5b to 5.5d create stand-in addresses on a dummy interface (an on-box change only, inside the approved scope) and remove them at the end. A real global IPv6, or a public IPv4 on an interface, would be a stronger proof; if the box happens to have one, add it to `WITNESS_DIAL` and repeat 5.5a for it.

**5.5a The private IPv4.** With `A` the box's private IPv4, and sshd listening on all addresses:

```bash
curl -s -G "https://witness.<dev apps domain>/facts" --data-urlencode "try=$A:22" | jq .try
```

Expected: `err` is an `operation not permitted` error (EPERM from the BPF filter), never `connection refused` and never `null` (a connect).

Result:

```
The witness never ran (F3). Stand-in (D6): /run/r10-dialer.py as a transient r10-dialer.service in carlos-instances-witness.dev.carlosframework.com.slice
(User=nobody; ControlGroup /carlos.slice/carlos-instances.slice/carlos-instances-witness.dev.carlosframework.com.slice/r10-dialer.service;
no IPAddressDeny or IPAddressAllow of its own), one TCP connect per target per round, 2 s timeout. sshd listens on 0.0.0.0:22.
every round: 172.31.5.223:22=timeout
```

Verdict: pass for the slice deny with a stand-in process: never a connect, never refused. The answer is a timeout, not EPERM. A TCP connect does not report the cgroup egress drop; it retransmits until the timeout (observation O4), so the checklist's EPERM expectation does not hold for TCP.

**5.5b The stand-in addresses: deny reaches running children, resolver allow untouched.** TEST-NET-2 and the IPv6 documentation range; neither is in the template's own `IPAddressDeny`. Record the allow drop-in first:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl show -p IPAddressAllow --value carlos-instances.slice
sha256sum /run/systemd/system.control/carlos-instances.slice.d/*IPAddressAllow* | tee /root/allow.before     # reads a glob, writes /root/allow.before; removed at cleanup
ls /run/systemd/system.control/carlos-instances.slice.d/
```

As root, create the addresses and one listener on each (on the dev box only):

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
ip link add carlosdummy0 type dummy && ip link set carlosdummy0 up
ip addr add 198.51.100.10/32 dev carlosdummy0 && ip -6 addr add 2001:db8::10/128 dev carlosdummy0
d=$(mktemp -d); echo "$d" > /root/stub-dir; cd "$d"          # an empty directory, so the listing exposes nothing
nohup python3 -m http.server --bind 198.51.100.10 9999 >/dev/null 2>&1 & echo $! > /root/stub-v4.pid
nohup python3 -m http.server --bind 2001:db8::10 9999 >/dev/null 2>&1 & echo $! > /root/stub-v6.pid
sleep 1; ss -ltnp | grep ':9999'                              # two listeners, each on its own stand-in address, none on a wildcard
curl -s -o /dev/null -w '%{http_code}\n' http://198.51.100.10:9999/ ; curl -s -g -o /dev/null -w '%{http_code}\n' 'http://[2001:db8::10]:9999/'   # from the box: both 200 (the listeners work)
```

Each listener is bound to exactly one stand-in address and has its own pid file (`/root/stub-v4.pid`, `/root/stub-v6.pid`), so cleanup can stop each by pid. Neither listens on a wildcard address.

Wait one deny refresh (10 s) or restart the control service, then wait for `/ready/rootfs` 204:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
sleep 15                                                      # one deny refresh (10 s), or instead:
# systemctl restart carlos-instance-control.service; sleep 10  # (uncomment to restart the control service)
curl -s --unix-socket /run/carlos-control/control.sock http://x/ready/rootfs -o /dev/null -w '%{http_code}\n'    # 204
```

Then check, with the witness still running (no rewake: the deny must reach a running child):

```bash
systemctl show -p IPAddressDeny --value carlos-instances.slice            # includes 198.51.100.10 and 2001:db8::10
for t in '198.51.100.10:9999' '[2001:db8::10]:9999'; do
  curl -s -G "https://witness.<dev apps domain>/facts" --data-urlencode "try=$t" | jq -c .try
done                                                                      # both refused (expect operation not permitted); never null
curl -s -o /dev/null -w '%{http_code}\n' http://198.51.100.10:9999/ ; curl -s -g -o /dev/null -w '%{http_code}\n' 'http://[2001:db8::10]:9999/'   # from the box: both still 200
systemctl show -p IPAddressAllow --value carlos-instances.slice
sha256sum /run/systemd/system.control/carlos-instances.slice.d/*IPAddressAllow* | diff - /root/allow.before && echo allow-unchanged
ls /run/systemd/system.control/carlos-instances.slice.d/
jq -c '.lines[] | select(.check=="box-addr")' /run/carlos-control/probe.out /run/carlos-control/rootfs-probe.out
cat /run/carlos-control/exe/_probe/box-addrs
```

Expected: the deny lists both stand-ins; from inside the witness both answers are `operation not permitted` (or another refusal or unreachable, never a connect; record the exact text); from the box both answer; the resolver `IPAddressAllow` value, its drop-in and its hash are unchanged, and the drop-in directory lists the same files as before; the binary probe and the rootfs probe both report `box-addr ok`; `box-addrs` lists the stand-ins too.

Result:

```
stand-ins added 11:03:27; listeners 198.51.100.10:9999 (pid 3740) and [2001:db8::10]:9999 (pid 3741), none on a wildcard; box curl: 200 and 200
dialer log (one process, MainPID 3701, NRestarts=0, started before the stand-ins):
  11:03:27 172.31.5.223:22=timeout 198.51.100.10:9999=timeout 2001:db8::10:9999=ENETUNREACH
  11:03:31 172.31.5.223:22=timeout 198.51.100.10:9999=connected 2001:db8::10:9999=connected
  11:03:35 172.31.5.223:22=timeout 198.51.100.10:9999=connected 2001:db8::10:9999=connected
  11:03:43 172.31.5.223:22=timeout 198.51.100.10:9999=timeout 2001:db8::10:9999=timeout
IPAddressDeny: 2001:db8::10/128 fe80::ccd1:a3ff:fed8:790a/128 172.31.5.223/32 127.0.0.0/8 fe80::ff:c0ff:fe59:fc83/128 198.51.100.10/32 ::1/128
box curl after: 200 and 200
IPAddressAllow: 172.31.0.2/32; allow-unchanged; drop-ins: 50-IPAddressAllow.conf 50-IPAddressDeny.conf
box-addr ok in probe.out and rootfs-probe.out
box-addrs before a control restart: 172.31.5.223; after `systemctl restart carlos-instance-control`: 172.31.5.223 198.51.100.10 2001:db8::10 (both probes ready, box-addr ok)
```

Verdict: pass with a stand-in process. The deny reached a running child within one refresh: the same process connected at 11:03:31 and 11:03:35, and was denied from 11:03:43. The resolver allow, its drop-in and its hash are unchanged, and both probes report `box-addr ok`. `box-addrs` is written by the probe run, so it listed the stand-ins only after a control restart. The deny also took carlosdummy0's own link-local address.

**5.5c The hazard #328 drops box addresses for (allow beats deny), by hand.** With `$slice` from the box preamble (confirm it with `systemctl show -p Slice --value "$u"`), and `G` the IPv6 stand-in:

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
systemctl set-property --runtime "$slice" IPAddressAllow=2001:db8::10/128
curl -s -G "https://witness.<dev apps domain>/facts" --data-urlencode 'try=[2001:db8::10]:9999' | jq -c .try      # it now CONNECTS: err null
systemctl set-property --runtime "$slice" IPAddressAllow=
ls /run/systemd/system.control/ | grep -F "$slice" || echo "no runtime drop-in left on $slice"
curl -s -G "https://witness.<dev apps domain>/facts" --data-urlencode 'try=[2001:db8::10]:9999' | jq -c .try      # EPERM again
```

Expected: refused (5.5b), then connects (allow beats deny across the merged lists), then refused again. Record all three answers: they are the systemd evidence for #328's rule that an allow never contains a box address (P2 T2's `isLocal` drop; preflight 7.8).

Result (all three answers):

```
before (5.5b): 2001:db8::10:9999=timeout
IPAddressAllow=2001:db8::10/128 on the witness slice at 11:04:19 -> 11:04:21 and 11:04:27: 2001:db8::10:9999=connected
IPAddressAllow= at 11:04:28 -> 11:04:35: 2001:db8::10:9999=timeout
the "no runtime drop-in" grep matched carlos-instances-witness.dev.carlosframework.com.slice.d, holding 50-IPAddressAllow.conf with an empty IPAddressAllow= (removed by hand in 5.5d)
```

Verdict: pass: refused, then connects, then refused. Allow beats deny across the merged lists, which is the systemd evidence for #328's rule. `set-property IPAddressAllow=` leaves an empty runtime drop-in rather than none (observation O5).

**5.5d Remove the stand-ins** (also in Step 6, in case the checks stop early):

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
kill "$(cat /root/stub-v4.pid)" "$(cat /root/stub-v6.pid)"; rm /root/stub-v4.pid /root/stub-v6.pid /root/allow.before
rmdir "$(cat /root/stub-dir)" && rm /root/stub-dir
ss -ltn | grep ':9999' || echo 'no listener on 9999'
ip link del carlosdummy0
ip addr show carlosdummy0 2>&1 | head -1          # expect: Device "carlosdummy0" does not exist
```

After one deny refresh (about 10 s) `systemctl show -p IPAddressDeny --value carlos-instances.slice` is back to the box's real addresses, and `/ready/rootfs` is 204.

Result:

```
dialer stopped (inactive); /run/r10-dialer.py and /root/r10-dialer.py removed
listeners killed; /root/stub-v4.pid /root/stub-v6.pid /root/allow.before removed; stub dir and /root/stub-dir removed
no listener on 9999
Device "carlosdummy0" does not exist.
the empty slice drop-in removed, daemon-reload: no runtime drop-in left on carlos-instances-witness.dev.carlosframework.com.slice
IPAddressDeny after 15 s: 172.31.5.223/32 127.0.0.0/8 fe80::ff:c0ff:fe59:fc83/128 ::1/128 127.0.0.1/32
after a control restart: box-addrs 172.31.5.223; both probes {"ready":true}
```

Verdict: pass. The deny is back to the box's own addresses (127.0.0.1/32 now appears beside 127.0.0.0/8, which is harmless).

### 5.6 The JIT opt-in (R11, C10)

Three box blocks and two workstation blocks, in this order; each box block is read-only.

**Box shell (before the swap):** paste the box preamble first (a reopened session has not confirmed the box).

```bash
curl -s https://witness.<dev apps domain>/facts | jq '.wx_mmap'
systemctl show -p MemoryDenyWriteExecute --value "$u"     # yes
```

**Workstation:** ship `w2` with the jit flag and promote it.

```bash
carlos ship --console https://platform.dev.carlosframework.com --account <acct> --app witness --version w2 --rootfs $scratch/root --processes $scratch/processes.json --jit     # Plan 1's flag for "jit": true
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w2 edge
```

**Box shell (after the swap to w2):** paste the box preamble first if the session was reopened.

```bash
curl -s https://witness.<dev apps domain>/facts | jq '.wx_mmap'
systemctl show -p MemoryDenyWriteExecute --value "$u"
ls "/run/systemd/system/${u}.d/50-carlos-jit.conf"
jq -c '.lines[] | select(.check=="mdwe")' /run/carlos-control/rootfs-probe.out
```

**Workstation:** promote `w1` back.

```bash
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w1 edge
```

**Box shell (after the swap back to w1):** paste the box preamble first if the session was reopened.

```bash
ls "/run/systemd/system/${u}.d/50-carlos-jit.conf"     # gone
systemctl show -p MemoryDenyWriteExecute --value "$u"     # yes again
```

Expected: on the non-jit witness `wx_mmap` is an EACCES (or EPERM) error and `show` prints `yes`. After the swap to `w2`: `wx_mmap` is `null`, `show` prints `no`, and `/run/systemd/system/${u}.d/50-carlos-jit.conf` exists. The probe's `mdwe` line is still `ok` (the probe never gets the drop-in). After promoting `w1` back: the drop-in is gone and `show` prints `yes` again.

Result:

```
w2 shipped with --jit (and --hibernate): manifest "jit": true; w1's manifest "jit": null
not promoted: no instance can run (F3), so wx_mmap, MemoryDenyWriteExecute and 50-carlos-jit.conf could not be observed
rootfs probe mdwe ok throughout
```

Verdict: not run (F3). The ship half passes.

### 5.7 (Folded into 5.5)

The slice-deny and `box-addr` checks that the brief placed in Step 3 are run in 3.6 (baseline) and 5.5b (with addresses that make the deny matter).

### 5.8 A command path with `..` after a symlink resolves inside the image root

Plan 1 carry-forward: the box resolves commands exactly like `rootfsimage.resolve` (raw components in order, `..` applied after the symlinks before it, clamped at the root, ENOENT past a missing component). In the image, `/app/lnk` is a symlink to `sub/deeper`, so `/app/lnk/..` is `/app/sub`, not `/app`.

```bash
# Positive: only the kernel's reading finds the file. Cleaned lexically the path would be /app/bin/witness, which does not exist.
carlos ship --console https://platform.dev.carlosframework.com --account <acct> --app witness --version w4 --rootfs $scratch/root --processes $scratch/processes-dotdot.json     # workstation
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w4 edge     # workstation
curl -s https://witness.<dev apps domain>/facts | jq '{argv, exe, root_fstype}'
# Negative: /app/lnk/../../app/witness cleans to /app/witness (exists) but resolves to /app/app/witness (does not).
carlos ship --console https://platform.dev.carlosframework.com --account <acct> --app witness --version w5 --rootfs $scratch/root --processes $scratch/processes-dotdot-missing.json     # workstation
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w5 edge     # workstation
curl -s -o /dev/null -w '%{http_code}\n' https://witness.<dev apps domain>/
carlos logs --console https://platform.dev.carlosframework.com --account <acct> --app witness --since 30m -n 40     # workstation
carlos promote --console https://platform.dev.carlosframework.com --account <acct> --app witness w1 edge     # workstation
```

Expected: `argv[0]` is `/app/lnk/../bin/witness` and `exe` is `/app/sub/bin/witness` (the file resolved inside the image root, not the box's filesystem and not the lexically cleaned path). For `w5` the process does not start (the box refuses a command that resolves to a missing file; the wake fails rather than running `/app/witness`); record the refusal text.

Result:

```
w4 (/app/lnk/../bin/witness) shipped; manifest web command ["/app/lnk/../bin/witness"]
w5 refused at ship: the web process runs /app/lnk/../../app/witness, which the image does not have. commands are looked up in the process's PATH, or from its working_dir when they contain a slash
neither promoted (F3)
```

Verdict: the ship side passes: the CLI resolves `..` after a symlink the way the kernel does, accepting w4 and refusing w5. The box half is not run (F3).

## Step 6: Clean up and record (operator)

Do this at the end of the run, and in any case before the `expires` tag time (24 h after launch). Each command names its target exactly; no globs, no pattern deletes. Record each command's output under "Cleanup record".

### 6.1 On the box

**Box shell:** paste the box preamble first (a reopened session has not confirmed the box).

```bash
[ -n "$BOX_CONFIRMED" ] || { echo 'paste the box preamble first' >&2; exit 1; }
# Stand-ins of 5.5, if 5.5d did not run:
[ -f /root/stub-v4.pid ] && kill "$(cat /root/stub-v4.pid)"; [ -f /root/stub-v6.pid ] && kill "$(cat /root/stub-v6.pid)"
rm -f /root/stub-v4.pid /root/stub-v6.pid /root/allow.before
[ -d /root/rsfi ] && rm -r /root/rsfi                                                   # 3.7, if left
[ -f /root/stub-dir ] && rmdir "$(cat /root/stub-dir)" && rm /root/stub-dir
ip link del carlosdummy0 2>/dev/null; ip addr show carlosdummy0 2>&1 | head -1       # expect: Device "carlosdummy0" does not exist
# The runtime allow of 5.5c (idempotent):
systemctl set-property --runtime "$slice" IPAddressAllow=
# The break drop-in of 5.3, by name:
rm -f /run/systemd/system/carlos-instance-rootfs-probe.service.d/90-break.conf
rmdir /run/systemd/system/carlos-instance-rootfs-probe.service.d 2>/dev/null
systemctl daemon-reload && systemctl restart carlos-instance-control.service
curl -s --unix-socket /run/carlos-control/control.sock http://x/ready/rootfs -o /dev/null -w '%{http_code}\n'   # 204 again
# The tamper original of 5.4 (already removed there; confirm):
ls /root/w1-image.orig 2>&1 | head -1                                               # expect: No such file or directory
# The rows, by host (the agent stopped around the registry write, as when they were added):
systemctl stop carlos-edge.service
runuser -u carlos -- /opt/carlos/carlos remove "$host"
runuser -u carlos -- /opt/carlos/carlos remove flatchk.<dev apps domain>             # the flat test row of 5.1
systemctl start carlos-edge.service
runuser -u carlos -- sqlite3 /data/registry.db "SELECT host FROM routes WHERE host IN ('$host','flatchk.<dev apps domain>')"   # expect no rows
systemctl is-active "$u"                                                            # expect inactive
```

`carlos remove <host>` stops routing the host and never touches its database (the data directory under `/data/instances/$iid` is left on the box, which is terminated below). Staged copies of `w1` to `w5` under `/opt/carlos/versions` are swept by root (`sweepStagedVersions`) once nothing pins them; the box is terminated anyway, so they are not removed by hand.

### 6.2 In the dev deployment's bucket (workstation)

```bash
for v in w1 w2 w3 w4 w5; do
  aws s3 rm --recursive --profile kass --region eu-west-1 s3://<dev bucket>/apps/<acct>/witness/releases/$v/
done
aws s3 rm --profile kass --region eu-west-1 s3://<dev bucket>/apps/<acct>/witness/channels/edge.json
aws s3 rm --profile kass --region eu-west-1 s3://<dev bucket>/accounts/<acct>/fleets/<fleet>.json      # the hand-written owner record of 4.2
aws s3 ls --recursive --profile kass --region eu-west-1 s3://<dev bucket>/apps/<acct>/witness/        # expect nothing
aws s3 ls --profile kass --region eu-west-1 s3://<dev bucket>/accounts/<acct>/fleets/<fleet>.json     # expect nothing
```

Expected: the last two print nothing. If the first lists more objects (a ledger or a skipped channel pointer), record their keys and ask before deleting them. The `<fleet>` owner record is only the one written in 4.2; if the fleet already had a real record before this run, do not delete it (restore the original if 5.2 changed it).

### 6.3 The workstation scratch

```bash
rm -rf "$scratch"      # the exact name mktemp printed (the Step 2 Result line)
```

### 6.4 Tear down the box, its store bucket and IAM user (stop condition)

The box is torn down at the end of this run, and in any case no later than 24 h after launch (the `expires` tag). If Plan 4 Task 11 is using it inside that window, write that in the run record ("Teardown owner") with its deadline and stop here; the stop condition is then Plan 4 Task 11's. Otherwise, from the workstation, with the ids of the run record:

```bash
aws ec2 terminate-instances --profile kass --region eu-west-1 --instance-ids <r10-id>
aws ec2 wait instance-terminated --profile kass --region eu-west-1 --instance-ids <r10-id>
aws s3 rb --force --profile kass --region eu-west-1 s3://<box bucket>
for k in $(aws iam list-access-keys --profile kass --user-name <box iam user> --query 'AccessKeyMetadata[].AccessKeyId' --output text); do
  aws iam delete-access-key --profile kass --user-name <box iam user> --access-key-id "$k"
done
for pol in $(aws iam list-user-policies --profile kass --user-name <box iam user> --query 'PolicyNames[]' --output text); do
  aws iam delete-user-policy --profile kass --user-name <box iam user> --policy-name "$pol"
done
aws iam delete-user --profile kass --user-name <box iam user>
aws ec2 describe-instances --profile kass --region eu-west-1 --instance-ids <r10-id> --query 'Reservations[].Instances[].State.Name' --output text   # expect: terminated
aws s3api head-bucket --profile kass --bucket <box bucket> 2>&1 | head -1        # expect: not found
aws iam get-user --profile kass --user-name <box iam user> 2>&1 | head -1        # expect: NoSuchEntity
```

Any attached managed policies on the user (`aws iam list-attached-user-policies`) are detached first; the fleet token the box held is revoked through the dev console the way Plan 4 Task 11 revokes it, or recorded as left for it. Only `<r10-id>` is ever named in a terminate command.

Cleanup record (each command's output, and the time the box was terminated against the `expires` tag):

```
6.1 box (11:06Z): stand-ins already gone (Device "carlosdummy0" does not exist); no runtime drop-in on the witness slice;
    probe drop-in dir gone; control restarted, rootfs probe {"ready":true}; /root/w1-image.orig: No such file or directory;
    r10-dialer and r10-cgtest inactive; carlos remove witness.dev.carlosframework.com / flatchk.dev.carlosframework.com:
    "removed" x2; routes query empty; "$u" inactive
sophie-knitting i-05498eada6f0afd23 (P1, 11:07Z): carlos remove witness.dev.carlosframework.com / flatchk.dev.carlosframework.com:
    "removed" x2; routes query empty
console: fleets detach-box r10w box-1 -> "detached r10w/box-1 - its next dial-in is refused and any live channel is closed"
6.2 dev bucket: releases/w1 w2 w3 w4 removed (w5 never existed), channels/edge.json removed; accounts/bab/fleets/r10w.json
    never written (ls empty); apps delete witness -> "trashed witness. It is purged in 29d, at 2026-11-25 11:07 UTC"
    left under apps/bab/witness/ for the purge: kind.json, pipeline.json, logs/sophie-knitting/** and logs/frances-cartography/**
    removed by exact prefix: fleets/r10w/ (bindings x2, metrics, status/boxes/box-1.json, usage) and
    root-runner/r10w-20261026T1039/ (ssm outputs, rootfsimage.test; etc.tar already removed at 10:43Z); both now list empty
6.4 box bucket: 80 versions/markers deleted (build-state.json and lock.json of both hosts), then
    tofu destroy: "Destroy complete! Resources: 10 destroyed." (instance, SG, bucket + 4 configs, IAM user + key + policy)
verify 11:08:52Z: describe-instances i-0bd176d779f8d0c2f -> terminated; head-bucket carlos-r10w-fleet-640012953448 -> 404;
    iam get-user carlos-remote-host-r10w -> NoSuchEntity; SG carlos-r10w-box -> none; no live instance tagged purpose=rootfs-apps-r10
terminated ~11:08Z, 23.5 h before expires=2026-10-27T10:39Z
6.3 workstation: the scratch directory (scratch.DSJi8X), the tofu state, secrets and builds under
    /home/paulca/.cache/tmp/claude-1001/r10w-20261026T1039 removed after this record was written
residue: fleet r10w and detached box-1 in the dev registry (no delete verb); app witness in trash until 2026-11-25;
    sophie's ACME certificates for the two hosts; noncurrent versions of the removed dev-bucket keys (versioned bucket);
    SSM command history (no secrets)
```


## Summary to fill in

| Item | Value |
| --- | --- |
| systemd version | 257 (257.13-1~deb13u1) |
| kernel | 6.12.96+deb13-cloud-arm64 |
| Fallback 1: symlinked `RootImage=` followed? (or the per-start drop-in used) | Followed by the probe unit (`root-image ok`); never tried for an instance (F3) |
| Fallback 2: `ProtectControlGroups=strict` honoured? | Yes (`cgroup-strict ok`; fails with `=yes`, 5.3) |
| Carry-forward: kernel mount of a `WriteSquashfs` image | Pass |
| Carry-forward: 4 KiB padding mounts | Pass (14004224, mod 4096 = 0) |
| Carry-forward: `unsquashfs` matches (`TestSquashfsMatchesUnsquashfs` or the listing) | Pass (test PASS on the box) |
| Carry-forward: ship-time normalisation seen on the box | Pass (0/0, setid 0755, `/` 0755, secret 0604) |
| Carry-forward: 01777 OCI root forced to 0755 and fine | Image half pass; running half not run (F3) |
| `mounts-allowlisted`, `cgroup-strict`, `mdwe`, `cpu-limits`, `io-weight` real lines | ok, ok, ok, ok, unverified (no io.cost or BFQ); ok lines carry no detail |
| Binary probe `mdwe` and `box-addr`; `/ready` 204 | ok, ok; `/ready` not readable by curl (O1), report `ready: true` |
| `/home`, `/root`, `/run/user` mountinfo lines | Not run (F3) |
| `/opt/carlos/carlos` regular file | Pass |
| No `PrivateUsers=`; `realRootLaunchOwned` passes | No `PrivateUsers=` in any template: pass; `realRootLaunchOwned` not run (F3) |
| `..` after a symlink | Ship side pass (w4 accepted, w5 refused); box side not run (F3) |
| `ControlGroup` empty only after cgroup removal | Pass on a stand-in unit (25 present/set, then 35 gone/empty, never empty with the dir present); not on the rootfs unit (F3) |
| Slice deny reaches running children; resolver allow untouched; allow-beats-deny | Pass on a stand-in process in the witness's slice: connected, then denied within one refresh with the same PID; allow unchanged; allow beats deny. Denials are TCP timeouts, not EPERM (O4) |
| RunAgent wiring: C04 before the record, admitted after | Fail: the wake refused with F3's text, never C04; admission not run |
| Refusals C01, C02 (two shapes), C05, 403 digest | C01 fail (F2: the flat row exec'd the image); C02 probe half pass (cgroup-strict fail, rootfs-probe-unit fail), refusal fail (F3); C05 and 403 not run (F3) |
| JIT opt-in | Not run (F3); w2's manifest carries `jit: true` |
| Anything not run, and why | 4.2, 4.3, 4.4, 4.6, 5.2, 5.4, 5.6 box half, 5.8 box half, the running halves of 4.5, 4.7 and 4.8: all blocked by F3, because no rootfs instance can start. 4.6 also has no worker start path in Plan 2. |
