# Census approval (planned): platform-mail-submission

**This is a pre-build card.** It is drafted from the plan, `docs/superpowers/plans/2026-11-13-platform-mail-submission.md`, before any code exists. It is laid out like a `census-proposal-*.md` card so each task's reviewer knows what they will verdict.

At build time `make census-card` is the authority on which units changed. The builder reconciles this draft against it: a unit `census-card` names and this file does not is added, with its claim. A unit drafted here that does not change is dropped. The builder then writes the CLAIMS file from the "what changed" column and runs:

    make census-propose NAME=platform-mail-submission CLAIMS=docs/superpowers/notes/census-claims-platform-mail-submission.tsv

That writes the real `census-proposal-platform-mail-submission.md`, its overlay and its chain line, with seals. **Each census-touching task (1, 3, 4, 5, 6 and 8) reruns it under the same NAME with the cumulative CLAIMS file**, so every push of the branch is green.

**Rev 2** (after Fable round 1 on the plan; the base is `origin/main` `8f8207719`, and the build branch must be cut from it or later) makes six changes:
- adds the Task 1 section (round 1 P2-7);
- adds `rt.Provisioned` and the token rule to Task 4's units (P2-2, P2-6);
- replaces Task 5's credentials constructor with `NewS3StoreFromConfig` over `rootaws.LoadStaticConfig` (P2-3);
- adds `CARLOS_DEPLOYMENT_REGION` (P2-3);
- adds the AccessDenied-as-absent read (P2-4);
- drops the `s3:ListBucket` statement from Task 8 (P2-4).

**Rev 3** (after Fable round 2, APPROVED) changes no unit's scope. The mailer's AccessDenied read becomes a `release.Store` wrapper inside `internal/mailer`, already covered by that package's `new` row. The remaining rev 3 changes are in `internal/console`, which is out of scope.

Read sites and dispositions below are predictions. The recorded dispositions of existing units are whatever the chain holds at build time.

Ruling `census-ruling-platform-mail-submission`. The independent reviewer approves or rejects every change below; nothing goes to the census owner (Paul, #280, 2026-10-26). The reviewer is from the other family than the author: Astra for a Claude author.

**What the reviewer is asked to settle, across all tasks.** No change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name.

The root-side changes are three:
- bootstrap's `useradd` for `carlos-mailer`;
- two tmpfiles lines;
- one sysusers line.

All of them are constants. The two directories they create are root-owned. Root never reads the key file: only `carlos-mailer` does.

Every other change in scope runs as `carlos` (the agent) or as `carlos-mailer` (the mailer). Each is in scope because it is in the root binary's source.

---

## Task 1: pause on the sender record (`mail_cli.go` only)

| unit | change | read sites | what changed |
|---|---|---|---|
| `mail_cli.go` (the `carlos email status` printer and its reply type) | body | unchanged | The CLI reads the pause from the reply's new `pause` block (kind, since), and falls back to `provisioned.active` for an older console. Prints a line. API mode only, run by a person, not root. No read of box state |

Envelopes re-pinned: `.`.

## Task 3: mailer unit, user, socket, peer rule

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/units/carlos-mailer.service` `external` | new | (1) | New unit, run as static user `carlos-mailer`: `ExecStart=/opt/carlos/carlos mailer serve`. `ConditionPathExists=/etc/carlos-mailer/keys`. `EnvironmentFile=-/etc/carlos/host.env`, read by PID 1, with `UnsetEnvironment=CARLOS_SECRETS_KEY`. `AWS_EC2_METADATA_DISABLED=true`. `IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128`. `StateDirectory=carlos-mailer` 0700. The relay's hardening block. No ReadWritePaths on /data, /run/carlos or /etc. Not root; reads nothing root owns except the key file it is the group of |
| `internal/host/units/carlos-mailer.socket` `external` | new | (1) | New socket: `ListenStream=/run/carlos-mailer/mailer.sock`, `SocketUser=carlos`, `SocketGroup=carlos`, `SocketMode=0600`, `Accept=no`, `ConditionPathExists=/etc/carlos-mailer/keys`. systemd (root) binds it in a root-owned directory, as `carlos-instance-control.socket` does in /run/carlos-control. No read added |
| `internal/host/units/carlos-mailer-arm.path` `external` | new | (1) | New path unit: `PathExists=/etc/carlos-mailer/keys` starts `carlos-mailer.socket`. Armed by bootstrap like every `.path`. Root's systemd stats a path in a root-owned 0750 directory that only root and the operator write |
| `internal/host/units/carlos-instance@.service` `external` | body | unchanged (1) | `InaccessiblePaths=` gains `-/run/carlos-mailer -/etc/carlos-mailer` (optional, so a box before tmpfiles ran still starts the unit). Only hides more |
| `internal/host/units/carlos-instance-cmd@.service` `external` | body | unchanged (1) | The same line. Kept equal to the seed template (`TestCmdTemplateEqualsSeedOutsideTheNamedLines`) |
| `internal/host/units/carlos-instance-gen@.service` `external` | body | unchanged (1) | The same line |
| `internal/host/units/carlos-instance-seed@.service` `external` | body | unchanged (1) | The same line |
| `internal/host/units/carlos-instance-sidecar@.service` `external` | body | unchanged (1) | The same line |
| `internal/host/units/carlos-instance-tty@.service` `external` | body | unchanged (1) | The same line |
| `internal/host/units/carlos-instance-probe.service` `external` | body | unchanged (1) | The same line |
| `internal/host/units/carlos-dbread@.service` `external` | body | unchanged (1) | The same line (already `-`-prefixed style) |
| `internal/host/units/carlos-demo-build@.service` `external` | body | unchanged (1) | The same line |
| `internal/host/bootstrap.go` `const tmpfilesConf` | body | unchanged | Two lines: `d /run/carlos-mailer 0750 root carlos -` and `d /etc/carlos-mailer 0750 root carlos-mailer -`. Root creates two root-owned directories. Constant text; no input. No read added |
| `internal/host/bootstrap.go` `privilegedPlan` | body | unchanged | One more argv: `useradd --system --user-group --no-create-home --shell /usr/sbin/nologin carlos-mailer`, behind the same "user exists" guard as `carlos`. Constant argv; no input. No read added |
| `internal/host/bootstrap.go` `bootstrapWithGroup` | body | unchanged | The sysusers snippet gains `u carlos-mailer - "CARLOS mailer" - /usr/sbin/nologin` before the group line. Constant text. No read added |
| `internal/instancectl/peer_linux.go` `EdgeMainPIDPeer` | new | (0) | Exported constructor that returns `productionPeerOK()`. The existing peer code's bodies do not change. Runs in the mailer (uid `carlos-mailer`), not root |
| `internal/status/snapshot.go` `type Metrics` (the private block) | body | unchanged | One additive field, `MailerArmed bool`. Declaration only |
| the snapshot builder that fills `Metrics` | body | +1 stat, +1 dial | The agent (uid `carlos`) stats `/run/carlos-mailer/mailer.sock` and calls `GET /v1/health` on it with a 2 s timeout, to report `MailerArmed`. It never touches `/etc/carlos-mailer`, which it cannot traverse. Agent, not root; the mailer's peer rule admits the agent's main pid |
| `mailer_cli.go` `runMailerServe` | new | (0) | Box verb `carlos mailer serve`. Takes the socket from `LISTEN_FDS` and serves `internal/mailer` with the peer rule. Not root |
| the command registry node for `mailer serve` | body | unchanged | One `clireg` node, box audience |
| `internal/mailer/server.go`, `internal/mailer/peer.go` (every unit) | new | (0) | New package: `Serve` with peer-vetted `Accept`, `/v1/health`. Not root |

Envelopes re-pinned: `internal/host/units`, `internal/host`, `internal/instancectl`, `internal/status`, `.`. New envelope: `internal/mailer`.

## Task 4: the verb at both bind sites, `CARLOS_MAIL` agent-owned

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/backend_exec.go` `type ExecBackend` | body | unchanged | Two fields: `Mail mailsubmit.Forwarder` and `MailSwitch func(acct, app string) bool`. Declaration only |
| `internal/activator/backend_exec.go` `var agentOwnedNames` | body | unchanged | Gains `"CARLOS_MAIL"` |
| `internal/activator/backend_exec.go` `ExecBackend.agentOwnedVars` | body | +whole:Route | Sets `CARLOS_MAIL=submit` when `haveControl`, `rt.Provisioned`, `Mail != nil` and `MailSwitch(account, app)`; an unprovisioned route of a switched app is logged once and never told to submit. Strips it otherwise, including a tenant-supplied value from fileEnv. Reads `rt.App` and `RouteAccount(rt)`; the switch comes from the agent's cache of the console-written sender record. Only narrows what a tenant can set |
| `internal/activator/backend_exec.go` `seedVars` | body | unchanged | Also strips `CARLOS_MAIL` |
| `internal/activator/backend_exec.go` `ExecBackend.spawnChildFrom` | body | unchanged | The inline mount becomes `b.controlMount(rt, tokenReader, n)` |
| `internal/activator/backend_exec.go` `ExecBackend.controlMount` | new | +whole:Route | One mount composer for both bind sites. Timers and updates as today; `mailsubmit.Mount` under its own condition, `Mail != nil` |
| `internal/activator/prepare.go` `ExecBackend.listenControl` | body | unchanged | Calls `controlMount`, the same as the flat site |
| `internal/moves/envreport.go` `var AgentOwnedVars` | body | unchanged | Gains `"CARLOS_MAIL"`. Paired with `agentOwnedNames` by test |
| `internal/mailsubmit/*` (every unit) | new | (0) | New package. `Mount` (`POST /v1/mail`: bearer by the existing verbs' rule, where an empty or unreadable token refuses everything and the compare is constant-time over SHA-256; size and shape checks; stamps account, app and host from the route, never the body) and `SocketForwarder` (HTTP over `/run/carlos-mailer/mailer.sock`). Agent process |
| `internal/mailwire/*` (every unit) | new | (0) | New package, first in the root binary here. Pure wire types and helpers: `Pause`, `Submission`, `SenderView`, key functions, tag names, `IsMailerCaller`, the tier default cap. No I/O |
| `internal/host/mailswitch.go` (every unit) | new | +1 bucket read | The agent's switch cache. A bounded `Get` of `apps/<acct>/<app>/email/senders/app.json` (console-written), decoded as `mailwire.SenderView`. Agent, not root |
| `internal/host/agent.go` `runAgent` | sites | +registry:App, +whole:Route | Wires `eb.Mail`, `eb.MailSwitch` and the cache's refresh on the serial bump. Task 6 adds `ManifestOf`, the same staged-manifest read as `TierOf`, for the spawn-time log of decision 10: the new sites are its `rt.App` and `RouteAccount(rt)`. Agent, not root |

Envelopes re-pinned: `internal/activator`, `internal/moves`, `internal/host`. New envelopes: `internal/mailsubmit`, `internal/mailwire`.

## Task 5: the mailer's send

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/mailer/{send,policy,hygiene,rate,counter,keys,routes,ses}.go` (every unit) | new | (n) | The mailer (uid `carlos-mailer`) reads its key file, its own state directory and, through its own IAM user, bucket objects by key (sender records, domain records, instance records), with a denied read taken as absent. Absent always refuses. It calls SES `SendEmail`. Every AWS config comes from `rootaws.LoadStaticConfig` with an explicit region (`CARLOS_MAIL_REGION`, `CARLOS_DEPLOYMENT_REGION`); IMDS and shared config are off. Not root |
| `internal/release/store.go` `NewS3StoreFromConfig` | new | (0) | Constructor: an `S3Store` over a caller-built `aws.Config`, with the same client options as `newS3Store`. No read in itself |
| `internal/release/store.go` `newS3Store` | body | unchanged | Its client options (s3compat, checksums) move into one unexported helper that both constructors call. Behaviour unchanged |
| `internal/provision/reconcile.go` `BoxServesRecord` (and `type BoxScope`) | new | +whole:Record | Exported wrapper over the unchanged `inScope`, `ownsRecord` and `everywhereClass`, so the mailer's "on this box" is the reconciler's. Called only by the mailer |
| `internal/hostenv/hostenv.go` `var Optional` | body | unchanged | Gains `CARLOS_MAIL_REGION` and `CARLOS_DEPLOYMENT_REGION`, which select no box authority (AWS regions for the mailer's clients) |
| `mailer_cli.go` `runMailerServe` | body | unchanged | Wires the pipeline; reads host env names listed in the plan |

Envelopes re-pinned: `internal/mailer`, `internal/release`, `internal/provision`, `internal/hostenv`, `.`.

## Task 6: switch-side changes in scope

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/release/release.go` `type Manifest` | body | unchanged | Additive `Mail string` (`json:"mail,omitempty"`), as `Label` is |
| `internal/release/release.go` (the manifest validation that calls `caps.ValidCapabilities`) | body | +whole:Manifest | Refuses a `mail` other than `""` and `"submit"`, on ship and on every read. Only refuses more |
| `cli.go` `runShip` | body | unchanged | `--mail` flag, sent and echo-checked |
| the activator spawn paths (`spawnChildFrom`, `spawnUnitFrom`, the rootfs spawn) | body | +staged manifest | With the switch on and the staged manifest's `Mail != "submit"`, log at error level and emit an instance event once per (host, version). Never refuses. Agent |
| the host adopt pass (where it adopts a channel head) | body | +staged manifest | The same log and event when it adopts an undeclared head for a switched app. **Root** reads a field of a manifest it already reads and logs. No new path, no new authority, no refusal (G7) |
| `mail_cli.go` `runEmailSubmission` and the status printer; the registry node | new and body | (0) | CLI only; API mode |

Envelopes re-pinned: `internal/release`, `internal/activator`, `internal/host`, `.`.

## Task 8: infra

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/region-host/mailer.tf` `external` | new | (1) | `aws_iam_user.mailer`, `carlos-mailer-<region>` at path `/carlos-mailer/`, and `aws_iam_user_policy.mailer` with two statements: `ses:SendRawEmail` on `identity/*` and `configuration-set/carlos-*` in the mail region; `s3:GetObject` on `apps/*/*/email/senders/*`, `apps/*/*/instances/*` and `accounts/*/email/domains/*`. No `s3:ListBucket`, no write. No access key resource (the key is never in state). The host role gains nothing. Nothing a box's root reads. References no sibling script, so `checkRootExecInputs` needs nothing |
| `infra/modules/region-host/variables.tf` `external` | body | unchanged (1) | `variable "mailer"`, an object `{ses_region, ses_account_id, deployment_bucket_region}` defaulting to null, which means no resources |
| `infra/modules/region-host/outputs.tf` `external` | body | unchanged (1) | `output "mailer_user_name"` |
| the module's host.env parameter assembly (group boxes) `external` | body | unchanged (1) | Sets `CARLOS_MAIL_REGION` and `CARLOS_DEPLOYMENT_REGION` from `var.mailer`. A value root writes into host.env from operator input, as every other parameter is |
| `infra/modules/region-host/tests/mailer.tftest.hcl` `external` | new | (1) | Plan-only runs under `mock_provider`: off by default, the exact policy, no access key, no SES on the host role, and the group host.env key. Test-only |

Envelopes re-pinned: `infra/modules/region-host`.

---

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, it compares the change with the unit's recorded disposition and basis. For an envelope, it reads every changed function in the package and what it reaches. It rejects if:
- the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name;
- the change weakens a check, refusal, validation, argument or environment the basis relies on;
- the diff cannot settle either of these.
Otherwise it approves. Each verdict is recorded on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.
