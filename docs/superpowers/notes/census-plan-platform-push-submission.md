# Census approval (planned): platform-push-submission

**This is a pre-build card** (rev 2, after Astra round 1). It is drafted from the plan,
`docs/superpowers/plans/2026-11-20-platform-push-submission.md`, before any
code exists, laid out like a `census-proposal-*.md` card so each task's
reviewer knows what they will verdict. At build time `make census-card` is
the authority on which units changed: the builder adds any unit it names
that this file does not, drops any drafted here that does not change,
writes the CLAIMS file from the "what changed" column, and runs

    make census-propose NAME=platform-push-submission CLAIMS=docs/superpowers/notes/census-claims-platform-push-submission.tsv

after each census-touching task (1, 2, 3, 4 and 5), so every push is green.

Read sites and dispositions below are predictions; the recorded dispositions
of existing units are whatever the chain holds at build time.

The independent reviewer approves or rejects every change; nothing goes to
the census owner (#280, 2026-10-26). The reviewer is from the other family
than the author: Astra for a Claude author.

**What the reviewer is asked to settle, across all tasks.** No change lets
root open, run, query or follow anything it did not before, from a path or
input a tenant, an app or a box agent can create, write or name.

The root-side changes are four, all constants:
- bootstrap's guarded `useradd` for `carlos-pusher`;
- one sysusers line;
- two tmpfiles lines (`/run/carlos-pusher 0750 root carlos`,
  `/etc/carlos-pusher 0750 root carlos-pusher`);
- `carlos-pusher-arm.path` added to `enabledUnits`.

Root never reads the key or the grant file: PID 1 only stats the grant
file's path (`PathExists=`, `ConditionPathExists=`) in a root-owned 0750
directory that only root writes. Only uid `carlos-pusher` reads the files.
Every other change in scope runs as `carlos` (the agent) or as
`carlos-pusher`, and is in scope because it is in the root binary's source.

---

## Task 1: pusher unit, user, socket, peer rule, armed bit

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/units/carlos-pusher.service` `external` | new | (1) | New unit as static user `carlos-pusher`: `ExecStart=/opt/carlos/carlos pusher serve`, `ConditionPathExists=/etc/carlos-pusher/apns.conf`, `EnvironmentFile=-/etc/carlos/host.env` read by PID 1 with the mailer's `UnsetEnvironment` list, `IPAddressDeny=any`, `IPAddressAllow=localhost 17.0.0.0/8` and Apple's IPv6 ranges, the mailer's hardening block, `MemoryMax=128M`. No `ReadWritePaths`, no state directory |
| `internal/host/units/carlos-pusher.socket` `external` | new | (1) | `ListenStream=/run/carlos-pusher/pusher.sock`, `SocketUser=carlos`, `SocketGroup=carlos`, `SocketMode=0600`, `Accept=no`, `ConditionPathExists=/etc/carlos-pusher/apns.conf`. systemd binds it in a root-owned directory. No read added |
| `internal/host/units/carlos-pusher-arm.path` `external` | new | (1) | `PathExists=/etc/carlos-pusher/apns.conf` starts the socket. Root's systemd stats a path in a root-owned 0750 directory |
| the nine `internal/host/units` instance, probe, dbread and demo-build templates naming `-/run/carlos-mailer` `external` | body | unchanged (1) | `InaccessiblePaths=` gains `-/run/carlos-pusher -/etc/carlos-pusher`. Only hides more. (Eleven units in all with the two below; rootfs templates drop the line, as for the mailer) |
| `internal/host/claimunit_template.go`, `internal/host/demo_units/demo.conf` | body | unchanged | The same two paths on their `InaccessiblePaths=` lines |
| `internal/host/bootstrap.go` (`tmpfilesConf`, sysusers conf, `privilegedPlan`, `enabledUnits`) | body | unchanged | Constants: the two tmpfiles lines, the sysusers line, the guarded `useradd`, one `.path` name. Root runs them; no input from a tenant, app or agent |
| `internal/pusher` (`server.go`, `peer.go`) | new | — | Runs as `carlos-pusher`. Peer rule `instancectl.EdgeMainPIDPeer()` inside `Accept`, copied from `internal/mailer` |
| `pusher_cli.go` (package `.`) | new | — | `carlos pusher serve`: takes the systemd socket, refuses without one |
| `internal/host/pusherreport.go`, `internal/host/submissionreport.go`, `internal/host/agent.go` | new / new / body | — | Agent (uid `carlos`) stats the socket and calls `GET /v1/health` with a 2 s timeout. `agent.go`'s existing `MailerArmed` line moves into `reportSubmission` (rev 2, round 1 P1-2): a move, not a new read |
| `internal/status/snapshot.go` | body | — | `PusherArmed bool`, `omitempty`, additive |

## Task 2: key and grant files, provider token

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/pusher` (`config.go`, `token.go`, `owner_*.go`) | new | — | Runs as `carlos-pusher`. Reads `/etc/carlos-pusher/apns.conf` and `AuthKey_<ID>.p8`, refusing any not `0640 root:carlos-pusher`. Signs ES256 JWTs. Root does none of this |

## Task 3: send pipeline to Apple

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/pushsubmit/proto.go` | new | — | Wire types and validation shared by agent and pusher. No I/O |
| `internal/pusher` (`send.go`, `apns.go`, `rate.go`) | new | — | Runs as `carlos-pusher`: policy, then HTTP/2 to Apple over one transport per key. Never logs a token or payload |
| `pusher_cli.go` | body | — | Builds the pipeline |

## Task 4: the verb, `CARLOS_PUSH`, the pause cache

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/pushsubmit` (`verb.go`, `forward.go`) | new | — | Agent (uid `carlos`): `POST /v1/push` on the control socket, bearer, pause, bounds, stamp, forward over `/run/carlos-pusher/pusher.sock` |
| `internal/activator/backend_exec.go` (`controlMount`, `agentOwnedNames`, `agentOwnedVars`), `internal/activator/pushmount.go` | body / new | — | Agent: one more verb mounted under its own condition; `CARLOS_PUSH` agent-owned. Not root |
| `internal/moves/envreport.go` | body | — | `AgentOwnedVars` gains `CARLOS_PUSH` |
| `internal/host/pushpause.go`, `submissionwiring.go`, `agent.go` | new / new / body | — | Agent reads `apps/<acct>/<app>/push/pause.json` through its deploy store. Not root. `runAgent`'s mail wiring block moves unchanged into `wireSubmission` (rev 2, round 1 P1-2), which also wires push |

## Task 5: `carlos push`

| unit | change | read sites | what changed |
|---|---|---|---|
| `push_cli.go` (package `.`) | new | — | `carlos push status|pause|resume`: API mode, run by a person, not root. No read of box state |

`internal/console` (the door, its copy and its routes) is out of scope.

## Envelopes

Re-pinned at build: `.`, `internal/host`, `internal/host/units`,
`internal/activator`, `internal/moves`, `internal/status`; new:
`internal/pusher`, `internal/pushsubmit`.
