# `carlos system group`: the roll tool as a carlos verb (design, rev 3.1, 2026-11-09)

**Asked by:** Paul, 2026-11-09, via agent manager 8a3d302: a spec for porting
`scripts/region-group-roll.py` into the `carlos` binary.
**Status:** APPROVED by Paul 2026-11-09 (via agent manager 8a3d302), rev 3.1, as recommended on all of §13: Q1 accept the claim cut (serialize as the script does), Q2 Go parity witnesses W1, W2 and W4, Q3 refuse Windows; no fourth review round for the two round-3 fixes, which the build's branch review checks. Parity fixtures for the floor: the 29 signed pointer fixtures and round 2's four escaped-timestamp cases on parked branch `held-floor-sha-map` (`scripts/testdata/router-pointer-diff`, `scripts/witness-pointer/diff_test.go`).
**Review budget:** at most three Astra rounds on this spec and three on its plan
(AGENTS.md stopping rules). A round with no P1 ends the review. A fault family
found twice is cut or turned into an invariant, not fixed a third time.

Line citations are to `origin/main` at `eed714da` unless they name a branch.

**Rev 3.1 (Astra round 3, final, `~/.cache/group-roll-go/ASTRA-R3.md`: NOT READY on one
spec P1).** No fourth round. The one P1, switching tools on a group with a `status`
that cannot see the script's divergence flag, is cut as the reviewer proposed:
each group switches once, through a migration check run as root on the operator
host (§11 step 5). This fix has not been reviewed.

**Rev 3 (Astra round 2, `~/.cache/group-roll-go/ASTRA-R2.md`, 4 spec P1).** Three
families came back a second time, so under stopping rule 2 nothing was fixed a
third time. The claim, source of the ownership and divergence families and of
the `cancel-drain` gap, is **cut**: the verb keeps the script's model, one
operator machine and account per deployment with local state, a local lock and a
local divergence flag (§8). Session identity is an **up-front refusal**: profiles
whose caller can differ between two resolutions are refused (§4). New in this
round and fixed once: the session token goes to the plugin through its
environment, never argv (§5.3).

**Rev 2 (Astra round 1, `~/.cache/group-roll-go/ASTRA-R1.md`, 4 spec P1).** The
claim drew three P1s from one cause, a shared object with too many jobs and an
escape hatch. It is now narrower: no forced release, ownership bound to a token
and the machine, divergence carried in the claim, absence read from a listing
(§8). Credentials now isolate the environment rather than trust SDK options (§4).
The plugin gets the profile and resolved endpoint (§5.3). Retirement migrates the
fault harness's imports first (§11). Journals use separate file names (V3, V4).
§6 states the recovery rules it left implicit.

## 1. Why

The roll tool is the only way to roll, replace, resize or scale in a group
member without dropping requests (region HA spec §25). Today it is:

- about 2,400 lines of Python (`scripts/region-group-roll.py`) plus a 200-line
  probe (`scripts/region-group-probe.py`), copied onto the operator host from a
  git ref;
- outside the census (`AGENTS.md:316-318`: `scripts/` is out), so the code that
  enters Standby, terminates members and stops edges is the least reviewed code
  on the path;
- AWS-only in its structure: it shells out to the `aws` CLI and the Session
  Manager plugin, and its decider speaks Auto Scaling lifecycle states;
- demanding on the host: euid 0, a root-owned 0700 state directory, `/root/.cache`,
  python3, the AWS CLI v2, the Session Manager plugin and, since branch
  `held-floor-sha-map`, `python3-cryptography`
  (`~/.cache/region-ha-held/REPORT.md`, witness window 1).

Only half the CI runs it: `TestRegionGroupHeldPythonGuards`
(`internal/provision/region_group_guards_test.go:218`) runs the held and
document tests; the roll, probe and fault suites run in no CI job.

## 2. What this spec decides

| # | Decision | Section |
|---|---|---|
| D1 | Verb shape: `carlos system group <verb>`, one leaf per Python subcommand, plus `probe`. | §3 |
| D2 | Where it runs: one operator machine and account per deployment (Linux or macOS), never as root, never on a carlos box, never through the console. | §4 |
| D3 | What it needs: an AWS profile with the existing operator policy (plus two statements), and the Session Manager plugin. No root, no python, no AWS CLI, no cryptography package. | §4 |
| D4 | A provider-neutral engine (`internal/grouproll`) with an AWS adapter (`internal/grouprollaws`). | §5 |
| D5 | Exact behaviour parity, with the deliberate deviations listed in one table. | §6, §7 |
| D6 | Serialization stays the script's: one machine and account per deployment, a local lock; no shared claim (cut in rev 3). | §8 |
| D7 | The floor reads signed release records through `internal/release`; no SHA or version is guessed. | §9 |
| D8 | Parity proof: golden decider fixtures, a Go port of the seeded simulation and mutations, byte-identical remote commands, and a test-by-test parity ledger. | §10 |
| D9 | Rollout: W1-W5 run with the Python tool as planned; the Go verb then repeats W1, W2 and W4 on dev; then the script is deleted. | §11 |
| D10 | W6 (fixed-edge restart gap) is a separate small spec. | §12 |

## 3. Verb shape (D1)

The operator verb sits under the existing operator branch `carlos system group`
(`system_roles.go:123`, which today holds only `group role`). It is not the box
verb `carlos system group-maintenance` (`system.go:62`), which stays as it is:
the new verb calls it over Session Manager exactly as the script does.

```
carlos system group plan         --config F --member I --to-sha256 S
carlos system group roll         --config F --member I --to-sha256 S [--transaction T]
carlos system group replace      --config F --member I [--transaction T]
carlos system group remove       --config F --member I [--transaction T]
carlos system group rollback     --config F --member I --transaction T
carlos system group resume       --config F --transaction T
carlos system group return       --config F --transaction T
carlos system group status       --config F --transaction T
carlos system group abandon      --config F --transaction T
carlos system group close-lost   --config F --transaction T
carlos system group cancel-drain --config F --member I --transaction T
carlos system group probe start      --config F --member I
carlos system group probe resume     --config F --transaction T
carlos system group probe status     --config F --transaction T
carlos system group probe abandon    --config F --transaction T
carlos system group probe close-lost --config F --transaction T
```

Every verb takes `--attended-by NAME` as the script does (required when stdin is
not a terminal). Flags only; positional arguments are refused, so the
flags-after-positionals trap of `cli-default-console-flagship` cannot arise.

- **No console, no default deployment.** `--config` is required. The verb never
  opens a console session, never reads the CLI's saved login, and never falls
  back to `console.carloku.com`. The deployment, account, region and group come
  only from the config file, and every AWS read is checked against them as
  today (`snapshot`, `region-group-roll.py:1216-1225`).
- **The config file is the script's config file.** The same JSON keys, the same
  validation (`validate_config`, `:506-545`, plus the `held-floor-sha-map`
  keys `release_public_key`, `release_channels`, `release_platform`), so one file
  serves both tools during the overlap (§11). Two keys are added after the
  overlap (held floor capability, 2026-11-10, region HA spec §25.9), which
  the superseded script refuses: `fixed_boxes`, a list of the fixed box
  references that may forward to a member, and `no_fixed_boxes`, a
  boolean. The floor needs exactly one of a non-empty `fixed_boxes` and
  `"no_fixed_boxes": true`; neither or both refuses the transaction.
- **Exit codes and output** follow the script: 0 on success, 1 on a refusal with
  `Refused: <reason>` on stderr, phase lines `phase: detail` on stdout, the JSON
  drain summary line, and `status` printing the saved transaction as one JSON
  object. The operator strings are the script's `TEXT` table, ported verbatim
  into one Go table; they go through copy review once, in the plan's copy task,
  before the release that ships the verb (the script's copy pass was never run:
  "the controller owns the final copy pass", `:100`).

## 4. Where it runs and what it needs (D2, D3)

**One operator machine and account per deployment, never root.** The verb refuses `euid == 0` up front.
Reasons:
- root is not needed: the script needed root only because its shared state
  directory had to be tamper-proof against the other operators on one host
  (`State.__init__`, `:615-640`). A dedicated, unprivileged operator account
  whose 0700 state directory nobody else can write gives the same guarantee
  without root (§8);
- `internal/rootaws` refuses shared profiles to root (`config.go:52-53`), and
  this verb is profile-driven, so root would need a second credential path;
- it keeps the census disposition simple: root on a box never runs this code.

**Never on a carlos box.** The verb refuses when `/etc/carlos/host.env` exists or
the process runs under the `carlos` user. A box's role has no Auto Scaling
write right (§12.2 of the region HA spec), and the tool must never be the box it
is maintaining.

**Not the console.** Running it in the console would put Auto Scaling, EC2 and
Session Manager write rights on the console's role, make an attended operation
unattended, and couple the flagship console to every region's maintenance.
A console button can come later by calling the same engine with an adapter
that runs in a separate operator context; it is not in this spec.

**Platforms.** linux/amd64, linux/arm64, darwin/arm64, darwin/amd64. On Windows
every verb refuses ("not supported on this system"): the session transport needs
a pseudo-terminal (§5.3). Files that use Linux or Darwin calls carry build tags
with a `_other.go` sibling, per the cross-compile gate.

**What it needs on the machine:**
1. **An AWS profile** named in the config's `profile` key, carrying the operator
   policy output `group_operator_policy_json` (`infra/modules/region-host/group_operator.tf`)
   plus `held-floor-sha-map`'s `ReadReleasePointers` (§9). SDK options alone do not isolate it: `LoadDefaultConfig` still reads
   `AWS_ENDPOINT_URL*` and a profile's `endpoint_url`, and a profile with
   `credential_source = Environment` reads ambient keys. So the verb isolates the
   process instead. At entry, before any goroutine starts, it rebuilds its
   environment from an allow-list: `HOME`, `PATH`, `TMPDIR`, `TERM`, `LANG`, `LC_*`,
   `USER`, `AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE`, `AWS_CA_BUNDLE`. (The
   state directory and the two file paths are resolved before the rebuild and passed
   explicitly to every loader, so validation and loading read the same files.) It then
   sets `AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true` (honoured by the SDK,
   `config/env_config.go:75`, and by the plugin's SDK), `AWS_EC2_METADATA_DISABLED=true`
   and `AWS_PROFILE` to the config's profile. Everything else, including ambient
   keys, `AWS_DEFAULT_PROFILE`, container and web-identity variables and endpoint
   overrides, is gone for the SDK and for the plugin it starts.

   **Stable caller identity, refused up front otherwise.** The policy's `OwnSessions`
   statement matches `aws:userid` exactly, and the plugin resolves the profile again
   for reconnect and `TerminateSession`, so the verb accepts only profiles whose caller
   is the same on every resolution. It walks the whole `source_profile` chain and
   accepts exactly: static keys; an SSO profile; an assume-role link that names
   `role_session_name`, over a source that is itself accepted. It refuses
   `credential_source` (any value), `credential_process`, web identity, and an
   assume-role link without `role_session_name` (the SDK would name the session by
   timestamp, so two resolutions give two callers). At start it calls
   `sts:GetCallerIdentity` and journals the `UserId`. The script has the same exposure
   through the CLI; this is a refusal the script lacks, recorded as V9. This matches what the script does to the CLI (`invoke`,
   `:786-797`) and closes the profile-file endpoint the script left open.
2. **The Session Manager plugin** (`session-manager-plugin`) on `PATH`. This is the
   one external program, and it belongs to the AWS adapter. §5.3 says why it
   stays.
3. Nothing else: no python, no AWS CLI, no `python3-cryptography`, no `/root/.cache`,
   no `/var/lib/carlos-group-roll`.

## 5. The provider boundary (D4)

### 5.1 Core and adapters

| Core (`internal/grouproll`, imports no AWS SDK) | AWS adapter (`internal/grouprollaws`) |
|---|---|
| The journal, the local lock, the transaction lifecycle (create, load, finish) | Describe the group: members and their lifecycle states, health, minimum, desired, maximum, launch template, target groups, tags |
| | Target health in each target group |
| `Classify` (the script's `classify()`) and `TerminateDecision` (`terminate_decision()`) | Lower or raise minimum; raise desired (H4: never lower) |
| Preflight shape rules, readiness, identity, permit and process checks over box status | Park a member: `EnterStandby` with decrement; unpark: `ExitStandby` |
| The floor: every present edges file's `ha_handover` (no age test; region HA §25.9), the pinned and the prepared release (§9) | Terminate a parked member without decrement |
| The drain, the H5 pre-action check, the lock sweep (S3-compatible reads of the data bucket) | Scaling activities for one member, classified enter, exit or terminate |
| The depart watch and its reports | The lifecycle hook description; whether a member is online for sessions; whether an instance is gone |
| The box-verb protocol: the framed remote command and parsing its output | Running one framed remote command on one member (Session Manager) |
| All operator text | The release the pinned launch template boots (user data `CARLOS_RELEASE`) |

The engine talks to two interfaces, `Group` (the right column's provider calls,
in provider-neutral terms; membership of one member, as the probe reads it, is a
separate call from whether an instance still exists) and `Box` (run one box verb
on one member and return its framed output, reporting each session id to the
engine as it opens so it is journaled, and cancel a session by id after a cut). Object-store reads (edges files, locks, release pointers) are core and go through `release.Store`, so MinIO works as it does
everywhere else.

### 5.2 Provider-neutral member phases

The script's decider reads raw Auto Scaling states. The core instead reads a
`Phase`, and the adapter maps each Auto Scaling `LifecycleState` to exactly one:

| Phase | Auto Scaling states | Where `classify` distinguishes it |
|---|---|---|
| `Serving` | `InService` | everywhere |
| `Parking` | `EnteringStandby` | Standby waits |
| `Parked` | `Standby` | Standby branches |
| `Returning` | `Pending`, `PreInService`, `Pending:Proceed` | wait (`:350-351`); all three are always treated alike |
| `ReturnHeld` | `Pending:Wait` | provider divergence (`:281-282`) |
| `Leaving` | every `Terminat*` state | lost member (`:286`, `:396`) |
| `Absent` | not in the group | lost member |
| `Unknown` | anything else (warm pools, detach, and so on) | `unknown_phase` failure (`:288-290`) |

The table is total and lossless for every distinction `classify()` and
`terminate_decision()` make; the golden fixtures (§10.1) carry raw states and go
through the adapter's mapping before the Go decider, so a lossy mapping fails them.
The journal records the raw provider state beside the phase, for operators.

### 5.3 The Session Manager transport

The adapter calls `ssm:StartSession` itself through the SDK with the approved
document and the framed command, then runs `session-manager-plugin` with the
returned session, the request, the region, the config's profile and the SSM
endpoint the SDK resolved for that region and partition, as the AWS CLI does
(`awscli/customizations/sessionmanager.py`). The StartSession response holds the
session's `TokenValue`, so it never goes in argv: the verb passes it in the plugin's
environment variable `AWS_SSM_START_SESSION_RESPONSE` and puts only that name in
argv, as current CLIs do, and refuses a plugin whose `--version` is below the version
that CLI checks for that handoff (the plan pins the number from that file). The token
is never logged or journaled. With §4's stable identity, the plugin's own calls
(reconnect, `TerminateSession`) run as the journaled caller. It runs on a pseudo-terminal,
reading output until the frame or the bound. It keeps the script's behaviour
(`session_output`, `:733-784`): a 4 MiB output cap, session-id capture for
`TerminateSession` after a cut, the plugin's process group killed at the bound,
and the per-verb local bounds (`SESSION_TIMEOUTS`, `:228-230`).

Considered and rejected:
- **Run Command (`ssm:SendCommand`).** No plugin, and a command id that survives a
  client cut. But it needs a new Command-type document, new IAM and a census
  change; `GetCommandInvocation` truncates output at 24,000 characters, which a
  drain report moving a few hundred hosts exceeds (its `moved` list,
  `internal/host/hadrain.go:124-146`); and the interruption behaviour the cards
  verified live is the session transport's. A transport change is its own spec.
- **Speaking the session protocol in Go.** The data-channel protocol is
  undocumented; reimplementing it to drop one AWS binary is not worth the risk.

The pseudo-terminal is opened with `golang.org/x/sys/unix` (already in `go.mod`):
`/dev/ptmx` with `TIOCSPTLCK` on Linux, `posix_openpt` semantics on Darwin.

### 5.4 What a deployment without AWS gets

A group is AWS-only today (H26; region HA spec §12.5), so every verb refuses
on a config without an AWS group ARN, naming the missing adapter. A future
provider implements `Group` and `Box`; the engine, the deciders, the simulation
and the parity ledger run unchanged against its fake. A self-hosted fleet on AWS
(Tito) uses the AWS adapter with its own profile and config.

Enforcement: the new core files go into `regionHACoreFiles`
(`region_ha_boundary_test.go:21-44`) so `TestRegionHACoreImportsNoAWS` covers
them, and a test runs `plan`, `roll`, `replace` and `remove` end to end against
the fake provider with no AWS configuration in the environment.

## 6. Behaviour parity (D5)

The Go verb does what the script does, decision for decision. In particular:

- **One serialized transaction per group.** The group directory is keyed by
  `sha256(group_arn)[:32]` (`:627`); one `active-v2.json` names the open transaction;
  a non-blocking exclusive lock guards every writing verb (`State.lock`, `:642-654`);
  `status` stays lock-free and read-only.
- **The journal.** Append-only, one fsynced JSON object per line, hash-chained
  (`seq`, `previous`, `hash`), refusing on any gap, duplicate key, non-finite
  number or bad hash (`Journal`, `:566-611`). Every provider call writes an
  `intent` before it and a `response` or `error` after it, with `dispatched`
  evidence (`Operator.call`, `:1170-1211`). Rows keep the script's kinds and fields.
- **One decider each.** `Classify` owns every return and resume decision and
  `TerminateDecision` every post-intent terminate decision; the engine only
  executes their decisions. Only the return executor sends `ExitStandby`.
- **Fail closed.** No `CompleteLifecycleAction`, no `ABANDON`, never raises desired
  except the replace's final restore, never restores minimum in a hold, never
  replays a consumed box action, never terminates except a drained, edge-stopped,
  lock-free parked member. `Pending:Wait` after `ExitStandby` writes
  `provider-divergence.json`, alerts and blocks further rolls. A terminated or
  replaced member is FAIL.
- **H4.** Desired is lowered only by the member's own `EnterStandby` with decrement
  (`Operator.call`, `:1171-1174`; the adapter's own guard, `:953`), terminate runs
  only with `decrement=false` against a `Standby` member when `desired == minimum`
  (`:1033-1036`), and raising desired is bounded by `desired <= value <= maximum`
  (`:1045-1046`).
- **Drain first and the r2 uncertain-drain cut.** After a failed drain the member
  leaves Standby only when its status proves no move of this transaction runs
  (`refuse_while_moving`, `:1819-1838`); unknown status keeps it in Standby for
  `cancel-drain` then `return`. Three drain sessions per transaction; exit 124 is
  uncertain; a rerun joins the move.
- **H5 and the retained fence.** Immediately before the action: the lock sweep, the
  fence of this transaction, the drain of this transaction finished `ok`, and the
  incarnation unchanged (`pre_action`, `:2006-2027`). Replace and remove then stop
  `carlos-edge.service`, prove `MainPID=0`, sweep the locks again, and terminate
  (`stop_and_terminate`, `:2169-2182`).
- **The floor and DR-4.** `roll` drains only when the floor holds and says which
  rule applied; under DR-4 it rolls only a member no lock names (V13); `replace`
  and `remove` refuse below the floor; a floor that cannot be read refuses and
  never falls back to DR-4 (§9).
- **The same bounds:** `WAIT` 900 s, `DRAIN_TRIES` 3, `DRAIN_BOUND` 3600 s, edge stop
  120 s, cancel 300 s, `TERMINATE_RETRIES` 2, settle 120 s, pending 600 s, the 5 s
  freshness window on `ExitStandby`, the 60 s readiness age, the 2 s publication
  margin, `EDGES_MAX_AGE` 15 min and `EDGES_SKEW` 60 s.
- **Recovery and closure rules, unchanged.** `abandon` closes only a
  transaction whose journal holds no group write intent and no `permit`,
  `revoke`, `apply`, `rollback`, `drain`, `edge-stop` or `fence-clear` session
  intent and no `exit-intent`, even an unsent one (`:1392-1407`). `close-lost`
  closes only when a fresh group read lacks the member and EC2 shows it
  `terminated` or not found, never on a read error (`:1410-1431`). A return after
  a failed drain closes the transaction with outcome `drain-failed`, prints the
  `cancel-drain` instruction and exits 1, leaving the member fenced and draining
  (`:1849-1858`). Terminate recovery decides from the activity the attempt's
  response named, else from an activity started no earlier than 5 s before the
  latest intent that no earlier attempt owns, with at most two resends per
  invocation (`:377-420`, `:2184-2196`). `rollback` needs this transaction's
  consumed `apply` in Standby and no `exit-intent` or `drain-failed`
  (`:1700-1735`). A cut session is terminated by id before the next box call,
  and the next box operation is a status read (`:1197-1202`, `:1558-1563`).
- **The same remote commands.** The framed command string for every box verb is
  byte-identical to `AWS.remote_command` (`:824-867`), because the session
  document's `allowedPattern` (`infra/modules/region-group-operator-document/tool-pattern.txt`)
  admits exactly those strings. No document change.

**How it fits T1 and DR-5.** Nothing changes in either, and the verb relies on both
as the script does:
- T1 (§9.9) is the backstop, not the mechanism: by the time a replace or remove
  terminates the member, the drain has left no lease naming it and the edge is
  already stopped, so T1's shutdown release has nothing to write. A roll's `apply`
  restarts the edge behind the fence, and T1 orders that stop.
- The DR-4 variant (`ha-graceful-terminate`: deregister a pre-T1 member before
  terminating) is built in: a parked member is deregistered from both target
  groups before anything else runs, and the tool verifies it.
- DR-5 (§7.5) finishes the departure; the watch waits for the member's edges file
  to disappear within `WAIT`. `remove` refuses up front when the survivors would
  leave a pool the member serves without a server (`check_remove`, `:2081-2093`),
  so a planned path never relies on DR-5's unserved discharge.

## 7. Deliberate deviations

Everything not in this table is parity, and the parity ledger (§10.4) holds the
build to it.

| # | Script | Go verb | Why |
|---|---|---|---|
| V1 | euid 0 required; root-owned state with root-owned ancestors | euid 0 refused; state owned by the invoking user, 0700, ancestors not group- or world-writable and owned by root or that user | §4 |
| V2 | All operators share root's state directory on the one operator host | One dedicated unprivileged operator account on one machine per deployment, named on the card | §8 |
| V3 | Journal rows hashed over Python's `json.dumps(sort_keys=True, separators=(",", ":"))`; times are Python floats | Journal format 2: a `"format": 2` header field, times as integer milliseconds, keys sorted, Go's canonical encoding defined in one function and pinned by golden bytes | Byte-identical float and escape formatting across languages is a trap; neither tool reads the other's journals |
| V4 | State in the config's `state_dir` (root-owned): `<tx>.jsonl`, `active.json` | State in the invoking user's `$XDG_STATE_HOME/carlos/group` (default `~/.local/state/carlos/group`), with no override flag, so one account has exactly one state directory; the config's `state_dir` is ignored. Files are `<tx>.v2.jsonl` and `active-v2.json`, and the reader refuses a journal whose header lacks `"format": 2` | The two tools can never share a directory (root versus user ownership) or a file name, so neither can misread the other; the card names one tool per group during the overlap (§11) |
| V5 | SHA mapping verified with `python3-cryptography` (`held-floor-sha-map`) | `release.GetSystemPointer` (`internal/release/systempointer.go:259`), the code boxes use | §9 |
| V6 | Refuses nothing about where it runs, beyond root | Refuses on a carlos box and on Windows | §4 |
| V7 | `region-group-probe.py` is a separate script | `carlos system group probe` | Same engine; probe rules unchanged (read-only status sessions, the member's own `DescribeAutoScalingInstances` row overrides group membership) |
| V8 | The session response goes to the plugin in argv (CLI versions without the environment handoff) | Always the environment handoff, and an older plugin is refused | The token is a session credential (§5.3) |
| V9 | Any profile the CLI accepts | Only profiles with a stable caller identity (§4) | `OwnSessions` needs the same `aws:userid` for the plugin's calls |
| V10 | The depart watch keeps the first replacement it admitted; a different replacement later passes without its own readiness check (`depart_watch`, `:2264-2278`) | The admitted replacement's iid is journaled; any later change to the set of new members is a failed probe (`members`) | Found in the build's Task 9 review (Astra, 2026-11-10); completion must describe the replacement actually admitted |
| V11 | After the terminate check, any `desired` or `minimum` below N is raised again (`:2248-2255`), so an outside reduction after the restore launches capacity | Once a fresh read shows a restore reached N, a later value below N is a failed probe (`desired_changed`); only an unanswered restore is retried | Same review; H4 forbids the tool from raising capacity it already restored |
| V12 | `refuse_while_moving` is skipped once any `exit-intent` exists (`:1828`), though that row is written before dispatch and dispatch can be refused or cut | Before every ExitStandby of a failed drain's member the drain check runs on the status the request acts on, whatever earlier intents exist | Branch review round 1 (Astra P1, 2026-11-10): the r2 cut must hold on resume |
| V13 | Under DR-4, `roll` prints the rule ("Replace only lock-free members") and goes on: Standby, then apply, which restarts the edge with no drain | Under DR-4, `roll` refuses up front when a lock names the member: it runs the lock sweep (`locks_naming_member`) immediately before the first group write and closes `floor-refused` with no group write (`floor_refused`, then `lock_held`; `floor_config` without `data_bucket` or `data_prefix`; a sweep that cannot read refuses too). A resumed process sweeps again before the next write that leads to Standby, whatever intents the journal holds (an intent is written before dispatch); a finding then restores a lowered minimum and closes `lock-refused`. It re-checks immediately before the mutation, after Standby and the permit: a lock or a failed sweep returns the member unchanged, revokes the permit and closes `lock-refused` | Dev W2 2026-11-10 restarted a lease-holding member without a drain (8a3d302 P1) |
| V14 | `aws s3api` follows S3's 301 to the bucket's region, so a deployment bucket in another region than the group reads normally | Each bucket is read through a client on its own region's endpoint, resolved once per process by an unsigned HeadBucket (`x-amz-bucket-region`); an unresolved region, or a 301 after resolution, is Uncertain(`bucket_region`) naming the bucket. A required flag left out prints the verb's usage, status 2 (argparse); given empty, it is refused as before | Flagship step 4 2026-11-10: the US group (us-east-1) reads the eu-west-1 deployment bucket; plan refused every edges read |
| V15 | A box verb that exits non-zero is `remote` ("returned no complete result"), whatever it printed | The verb's last printable line is carried as `remote_said` ("The command on the member failed: <detail>"), non-printables made spaces, at most 512 characters; with nothing printable it stays `remote`. drain keeps its own report parsing | Dev W slot 2026-11-10: prepare's "pointer artifact does not match requested digest" reached the operator as "no complete result" |
| V16 | `plan` reports a missing provider observation as `record` (FileNotFoundError reached check()) | `plan` says `observation`, as preflight does | REPORT follow-up 3; flagship step 4 2026-11-11 |
| V17 | Every provider call is made once (`--cli-read-timeout`, retries 1) | Reads (the describes, caller identity, HeadBucket, S3 GET and list) are retried while AWS throttles them: four calls at most, about 1, 2 and 4 s apart, jittered; any other failure and the last throttle fail closed as before. Writes and box sessions are never retried. Bare `carlos system group`, its -h and an unknown verb print the group's help | Step-3 dev W4 2026-11-10: the group describe refused under ASG throttling (8a3d302) |
| V18 | A request that gets no response is one failed call | A read whose request got no response at all (the SDK's RequestSendError: a reset or EOF on a reused connection, no call in CloudTrail) is retried as a throttle is (V17's budget); a timeout is not, and stays one bound. A failure to get credentials (AssumeRole, SSO), throttled or unanswered, is never retried, so no credential call repeats. Writes and sessions are never retried | G5 release 1, dev, 2026-11-11: the post-prepare group describe failed in 14 ms with no CloudTrail call; resume closed it (8a3d302) |
| V19 | The provider observation names one launch template version; any other pinned version refuses `observation` | The observation carries across a re-pin that changes only user data (§7.1). A launch template version other than the observation's, with the same template id and name, is accepted when the two versions' launch template data are identical once UserData is removed; anything else refuses `observation` as before | G5 release 1, 2026-11-11: every release's re-pin left the next roll needing a pin-back (Paul approved option b, 11-11) |
| V20 | close-lost reads the group and EC2 only | After the group and EC2 checks, close-lost lists `control/edges/` once (journaled, like the floor's listing; a failure refuses and leaves the transaction open). If the member's edges record is still listed it records `edges_published: true` and says so, naming the record. It never deletes it: the boxes' termination recovery retires it once every host naming the member is settled, and a drain does not wait for a member whose departure the box has enrolled | #1192, dev IE 2026-11-17: a member closed with close-lost kept its edges record (its departure was held by a trashed app's host) and the next drain failed waiting on it (8a3d302: report, never delete) |
| V21 | The status read after a revoke (finish_return, and rollback's revoke of a remaining apply permit) is one session; an Uncertain read stops the verb with the transaction open | That read alone is asked once more when it is Uncertain (a session cut at its 15 s bound, a plugin that did not run): status writes nothing on the box, the first session's error stays journaled (with its terminate, when it was cut at its bound with a known session id), and the revoke already answered. A Refusal, or a second Uncertain, stops the verb as before; resume reads it again. Other box sessions stay single-attempt (V17) | Flagship v0.39.0 window 2026-11-19, US move 2 (#1255): one post-revoke status session timed out at 15 s, where 74 others took 0.6 to 2.6 s; the verb refused and one resume closed the move |

Not deviations, recorded so nobody "fixes" them in the port: the drain-rerun
backoff and the TakeHost `wake_timeout` follow-ups from the held build stay
follow-ups; `check-region-group-plan.py` (the tofu plan gate), the fault harness
(`scripts/region-group-fault/`) and the boot witnesses stay Python; the
observation file `provider-observation.json` is still placed by the controller,
not written by `probe`.

### 7.1 The observation across a user-data-only re-pin (V19)

The probe observes one thing: that this group, with this hook, launching
from this template, returns a member from Standby without a lifecycle hook.
A release's re-pin makes a new launch template version that differs from
the old one only in user data (the CARLOS release it boots), so the
observation still describes the group. Rule:

1. The observation is accepted as before when it names the pinned template
   exactly.
2. Otherwise it is accepted only if every other field of the record matches
   (v 1, this group's ARN, this hook, documented_no_hook true), the
   observation's template and the pinned template have the same
   LaunchTemplateId and LaunchTemplateName, and their Versions are
   different version numbers; and
3. both versions are read from the provider (`template_data`, journaled as
   reads like `template_release`) and their launch template data are
   identical once `UserData` is removed: the AMI, the instance type, the
   network interfaces and security groups, the IAM instance profile, the
   metadata options, the block devices, tags and every other field. The
   comparison covers both the SDK's decoded fields and the answer's own
   `launchTemplateData` XML byte for byte, with only its direct `userData`
   child element cut out by its byte span: no canonical form, so a field
   the SDK does not know (and its decoder skips), its whitespace or any
   layout difference refuses. A malformed answer, a second item or a
   second `userData` refuses too; the cost of a false refusal is the
   pin-back, as before. The group's lifecycle hook is checked as before (`hook`),
   and the group ARN ties the record to this group. ASG-level settings
   outside the launch template are not compared, as they never were for
   the exact-template record.
4. Anything else (a different template, a field that differs, a version
   that cannot be read) refuses `observation`, or is the read's own
   Uncertain, as today. Nothing is written: the controller still places
   the record by hand, and the carried acceptance is re-derived on every
   run from the two journaled reads.

`probe start` is unchanged: it still needs a member running the pinned
template, and its record names that version.

## 8. Serialization: one machine and account per deployment (D6)

Rev 2 added a claim object in the deployment bucket so any machine could run the
verb. Two Astra rounds found that a shared claim cannot fence a paused executor,
can lose the divergence block on a failed write, and blocks `cancel-drain` after a
finished failed drain (`~/.cache/group-roll-go/ASTRA-R1.md` 1-2, `ASTRA-R2.md` 1-3).
Under stopping rule 2 it is cut, and the verb keeps the script's model:

- **One operator account on one machine per deployment.** The card names it, as it
  names the operator host today. That account's state directory is the only one: it
  is derived from `XDG_STATE_HOME` or `HOME` with no override flag (V4), owned by the
  account, 0700, ancestors not group- or world-writable.
- **Locally, exactly the script's rules.** One `active-v2.json`, the non-blocking
  exclusive lock on every writing verb, `status` lock-free; `provider-divergence.json`
  in the group directory blocks further rolls until the controller removes it, and
  `close-lost` keeps it (`:1430-1431`); `cancel-drain` acts on a closed failed-drain
  journal or one stopped by `return-refused-moving` (`:2298-2312`).
- **What this leaves, unchanged from today.** Two machines or accounts with configs
  for the same group are not serialized against each other; the card rule is the
  control. The group's own shape is a partial backstop: preflight refuses unless
  `min = desired = max = N` with every member in service and healthy (`:1271-1297`),
  so a second transaction cannot start while another has lowered minimum or parked
  a member.
- **No new IAM, no new object.**

## 9. The floor from signed release records (D7)

The floor (§25.9) compares two releases with `ha_floor`: the one the pinned launch
template boots (replace) and the one a roll leaves running. Both can be pinned by
SHA-256. The verb never guesses a version from a SHA or a SHA from a version:

- **The pinned template's release.** The adapter reads the template's user data
  and returns `CARLOS_RELEASE` exactly as the script does (`template_release`,
  `:1081-1100`). A `vX.Y.Z` value is compared directly
  (`release.ParseReleaseVersion`, `BelowFloor`; `internal/release/layoutintent.go:368,375`).
- **A SHA-256 pin** is mapped through the deployment's signed router pointers,
  `control/system/router/<channel>.json` for each channel in `release_channels`
  (default `stable`), read and verified with `release.GetSystemPointer` under the
  config's `release_public_key`. The SHA must appear under `release_platform`
  (default `linux-arm64`) in exactly one release's `Current` or `History`; that
  release's `version` is compared. No key, an unreadable or unverified pointer, no
  match, two versions, or a version that is not `vX.Y.Z` refuses the transaction
  ("the floor could not be read"); it never falls back to DR-4.
- **`roll --to-sha256`** is mapped the same way when `release_public_key` is set, and
  the mapped release must equal the `version` that `prepare` reports.
- **The operator policy** already gains `ReadReleasePointers` on branch
  `held-floor-sha-map` (`group_operator.tf`); the verb needs nothing more.

The reverse lookup (SHA to release across `Current` and `History`) is new Go code,
a small exported function in `internal/release` beside `GetSystemPointer`, with the
golden pointer from `held-floor-sha-map`'s `scripts/testdata/router-pointer-golden.json`
as its fixture.

**Dependency.** `held-floor-sha-map` is not merged. Stopping rule 4: the plan's floor
task starts only after it merges, and its Python behaviour is then the parity
target. If it changes on review, this section follows it.

## 10. How parity is proven (D8)

### 10.1 Golden decider fixtures

- A recorder, run once from the plan, wraps the script's `classify` and
  `terminate_decision` while the whole Python suite runs (roll, held and probe
  tests, and the seeded simulation at 3,000 seeds). It writes every distinct
  `(facts, decision)` pair, with raw provider states, to
  `internal/grouproll/testdata/golden/{classify,terminate}.jsonl`.
- The Go test maps each case's raw states through the adapter's phase table (§5.2)
  and asserts the Go decider returns the same action, reason and delay.
- The terminate table's exhaustive grid (`test_every_combination`, more than 30,000
  rows, `scripts/region_group_held_test.py:1214`) is ported with its oracle as a
  Go table test.

### 10.2 The seeded simulation and mutations

- The script's seeded return simulation (`Simulation`,
  `scripts/region_group_roll_test.py:2446-2576`: chaos at 12% response loss, up to
  three process deaths at 0.7% per boundary, a hook-or-not provider, the audits)
  is ported to Go against the Go fake provider. It is extended to the depart
  paths (replace and remove: drain failures, cut sessions, terminate activity
  outcomes, the watch), with the H4 and H5 audits: desired never lowered except by
  the member's Standby; no terminate without a finished drain of this transaction,
  a present fence, a stopped edge and an empty lock sweep.
- CI runs 200 seeds; 3,000 seeds run once per implementation revision, as the
  region HA simulation does (`internal/sim/regionha/sim_test.go:15-42`).
- The script's mutations (`test_simulation_mutations` and `test_ten_required_mutations`)
  become Go mutants injected as decider or executor functions, each of which must
  fail the simulation or its named scenario. The depart audits get their own
  mutants: terminate with decrement, terminate before the edge stop, skip the
  second lock sweep, exit Standby on unknown drain status.

### 10.3 Byte-identical remote commands

A golden file holds the script's `remote_command` output for every verb with fixed
nonces and inputs. The Go builder must match it byte for byte, and every Go output
must match `tool-pattern.txt`'s pattern. The document test keeps running in CI
until the script is deleted, and then runs against the Go builder.

### 10.4 The parity ledger

`internal/grouproll/testdata/parity-ledger.tsv` lists every test in
`region_group_roll_test.py`, `region_group_held_test.py` and
`region_group_probe_test.py` (about 200), each mapped to the Go test that covers it
or to a one-line reason it does not apply (for example, root-ownership checks that
V1 replaces). A Go test fails when a Python test name is missing from the ledger
or a named Go test does not exist. This is how "every fault test is ported" is
checked rather than asserted.

### 10.5 Integration

The engine runs end to end in-process against MinIO (edges files, locks, release
pointers) with a fake `Group` and a fake `Box` that runs the real
`group-maintenance` status, drain and fence output shapes. The AWS adapter gets
request-shape tests against the SDK's middleware stack (no network): the exact
operations, the decrement flags and the group name on every write.

## 11. Rollout and retirement (D9)

1. **The script is not used for live rolls** (agent manager 8a3d302, 2026-11-10). W1-W5 (§25.10) wait for the Go verb; the script carries a header saying it is superseded and naming the two watch defects V10 and V11 fix. It is not patched.
2. **Build and merge** the verb (the plan). It is inert: an operator verb nothing
   runs on its own. The census card covers its packages (they are in the root
   binary's dependency closure).
3. **Release.** Paul schedules it. No infra change ships with it.
4. **Dev witnesses with the Go verb**, from the deployment's operator account (not root): W1-W5 on the probe and pass bar of §25.10, plus one probe and one `cancel-drain` after a forced drain failure. They gate DR-4's retirement and stand in for the parity comparison with script runs, which will not happen.
5. **One switch per group, never back.** The script's `status` reads one journal and
   cannot see its `active.json` or `provider-divergence.json` (`saved_status`,
   `:1372-1382`), so it cannot prove a switch safe. Each group therefore switches from
   the script to the Go verb exactly once, as a card step on the operator host, as
   root, holding the script's group lock (`flock` on `<state_dir>/<group hash>/group.lock`):
   the step shows that `active.json` and `provider-divergence.json` are both absent from
   the group's script directory, then renames that directory to `<hash>.retired-<date>`
   for the record. The script would recreate an empty group directory on its next run
   (`State.__init__`, `:627-633`), so the same step also deletes the group's script config
   from the operator host; the script cannot run on the group without it.
   Only then does the Go verb run on that group. A divergence found at the switch goes to
   the controller first. The tools never share state (V4), and no group goes back.
6. **Retire the script.** First, in its own commit, move what the kept tools import from
   it: `scripts/region_group_frames.py` (`:9-12`) and `scripts/region-group-fault/client.py`
   (`:14-15`, `:33-44`) use its text, `remote_command` framing and session transport; those
   pieces move into `region_group_frames.py`, and the fault tests run with the script
   absent. Then one branch deletes `region-group-roll.py`, `region-group-probe.py` and their
   tests, points the document test at the Go builder, updates
   `TestRegionGroupHeldPythonGuards` and every other CI entry that names them, and updates
   the runbook. The parity ledger's Python test inventory is a committed list
   (`testdata/python-tests.txt`), frozen at the port's merge, so the ledger test needs no
   Python file. The golden fixtures stay in Go testdata.

## 12. W6, the fixed-edge restart gap (D10)

W6 found that a fixed edge in the region's target groups fails `lb-health` only after
it has refused traffic, and is marked healthy before it is admitted (26 failed requests
in 24 s on a restart of leo). It is a separate small spec. It is box-side (the edge's
health answer and its stop order on fixed boxes), touches every restart of a fixed box,
not just this tool's paths, and needs its own census and witness; the port is an
operator-side parity change. Folding them together would put an edge behaviour change
inside a "no behaviour change" review. The roll tool's paths are not affected: a group
member is parked and deregistered before its edge stops.

## 13. Open questions for Paul

1. **Cross-machine serialization (§8).** Cut in rev 3 after two rounds in the same
   family; the verb serializes as the script does. Recommended: accept. A shared claim
   would need its own design with executor fencing, out of this port.
2. **Parity witnesses (§11 step 4).** Recommended: W1, W2 and W4 only, not all of W1-W5,
   because the script's runs already prove the box side.
3. **Windows.** Recommended: refuse. Supporting it needs a ConPTY transport for one AWS
   plugin.
